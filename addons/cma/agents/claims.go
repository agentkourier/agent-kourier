package agents

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"time"

	"github.com/agentkourier/agent-kourier/addons/cma/config"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
)

// Whoever may write a managed resource may write any ID into its external name, another team's agent's included. So an
// ID is served through a reference only to the namespace that claims it: the first in which the add-on saw it as the
// external name of a Ready managed resource. The claims are in the add-on's store, so that they outlive a restart and
// the managed resource's Ready condition. Each pass of the loop brings them up to date (Manager.observe):
//
//   - Only the leader writes them. Every replica selects from what the store holds, which it reads again every
//     claimsRefresh, and the leader also at the start of its lead and after each write. A read that fails keeps what was
//     last read, and is tried again at the next tick.
//   - The leader claims an ID that no namespace holds for the one namespace that carries it on a Ready managed resource.
//     A namespace that the operator's allowlist bars from the ID, as it lists the ID for others alone, claims nothing:
//     the ID would be its own once the operator lists it no longer.
//   - An ID that no namespace holds is a tie, and stays nobody's, when the add-on cannot tell which was the first: two
//     that the allowlist does not bar carry it on Ready managed resources in one pass, or two carry it at all in the
//     first pass that has read the kind and the claims: the first since the replica started, its lead started, a call to
//     the store failed, or the kind was not read. What came before that pass was not seen, or no leader could claim for
//     it, and the store holds no tie that an earlier leader saw; so that one of the two is Ready then does not say that
//     it was the first. An ID that a namespace holds is never a tie. A tie lasts for as long as two namespaces carry the
//     ID, Ready or not. While the allowlist bars all but one of them, that one may claim the ID as any other.
//   - The leader writes that a claim's holder still carries the ID, Ready or not, when the last such write is
//     claimTouch old. A claim whose last is older than claimLapse and claimTouch together lapses: its ID has had no
//     carrier in the holder's namespace for at least claimLapse.
//   - What cannot be seen is not gone. A kind's claims lapse only once the leader has read the kind, its informer's
//     calls succeeding, for claimTouch without a break: not while the kind is not installed, is denied or is not synced,
//     and not straight after a time with no leader, when what carries an ID may not be back yet. Those carried then are
//     written as seen first.

// Claims is the registry of the claimed Claude Managed Agents IDs: store.Store.
type Claims interface {
	// Claims returns every claim.
	Claims(ctx context.Context) ([]store.Claim, error)
	// Claim claims id for namespace at now when no namespace holds it, moves the claim's LastSeen to now when namespace
	// does, and returns the holder.
	Claim(ctx context.Context, kind store.ClaimKind, id, namespace string, now time.Time) (string, error)
	// LapseClaims deletes the claims of kind last seen before before, and returns how many.
	LapseClaims(ctx context.Context, kind store.ClaimKind, before time.Time) (int, error)
}

// The registry's waits, which no setting changes.
const (
	// claimLapse is how long an ID stays claimed, at least, once nothing in the holder's namespace carries it.
	claimLapse = 24 * time.Hour
	// claimTouch is how often a carried claim is written as seen, how far past claimLapse a claim may so live, and how
	// long the leader has read a kind before a claim of it may lapse.
	claimTouch = time.Hour
	// claimsRefresh is how often each replica reads the claims again.
	claimsRefresh = time.Minute
	// claimsTimeout cuts each call to the store.
	claimsTimeout = 10 * time.Second
)

// claimKey is a claimed ID: an agent's and an environment's are two.
type claimKey struct {
	kind store.ClaimKind
	id   string
}

// compare orders claimKeys by kind and then ID.
func (k claimKey) compare(o claimKey) int {
	return cmp.Or(cmp.Compare(k.kind, o.kind), cmp.Compare(k.id, o.id))
}

// registry is the claims as the loop knows them.
type registry struct {
	held map[claimKey]store.Claim // as last read
	// current is whether the last call to the store succeeded, so that an ID with no claim in held has none.
	current bool
	failing bool              // a failure was logged, and no pass has ended without one since
	next    time.Time         // when the claims are read again
	ties    map[claimKey]bool // the IDs that are ties (see the top of the file)
	// seen is set for each kind that a pass has read, with the claims current, since the lead started, a call to the
	// store last failed, and the kind was last not read: while it is not set, the next such pass is a first one (tie).
	seen map[store.ClaimKind]bool
	// since is when each kind was first read, its informer's calls succeeding, in an unbroken run of passes of this lead.
	since map[store.ClaimKind]time.Time
}

// startLead makes the next pass read the claims, which another leader may have written since, and take each kind as read
// for the first time, since no leader may have claimed what the replica saw as a standby; and no claim lapse before this
// lead has read its kind for claimTouch.
func (r *registry) startLead() {
	r.next = time.Time{}
	clear(r.seen)
	clear(r.since)
}

// claimsDue reports whether the loop must pass for the claims: a kind is read, and a read of them is due.
func (m *Manager) claimsDue() bool {
	return m.provider.reads() && !m.opts.Timings.Now().Before(m.claims.next)
}

// observe reads the provider's kinds, the claims of their IDs and what check, which is nil on a standby, has read of the
// agents, for one pass, and, on the leader, brings the claims up to date with the kinds. With neither kind read there is
// nothing to claim, and the store is not called.
func (m *Manager) observe(check *checker) references {
	r, allow, now := &m.claims, m.opts.Allowlist.Current(), m.opts.Timings.Now()
	refs := references{agents: m.provider.agents.view(), environments: m.provider.environments.view()}
	for _, v := range refs.views() {
		if v.state != kindRead {
			delete(r.seen, v.kind.claim)
		}
		if _, ok := r.since[v.kind.claim]; !v.live {
			delete(r.since, v.kind.claim)
		} else if !ok {
			r.since[v.kind.claim] = now
		}
	}
	if refs.agents.state == kindRead || refs.environments.state == kindRead {
		ctx, leads := m.ctx, m.defining()
		if leads {
			ctx = m.def.ctx
		}
		if !now.Before(r.next) {
			m.readClaims(ctx, now)
		}
		for _, v := range refs.views() {
			r.tie(v, allow)
		}
		if leads && r.current && m.writeClaims(ctx, refs, allow, now) {
			m.readClaims(ctx, now)
		}
		r.failing = r.failing && !r.current
	}
	refs.held, refs.ties, refs.current, refs.single = r.held, r.ties, r.current, m.opts.LegacyAgent
	if check != nil {
		refs.checks, refs.findings = true, check.findings()
	}
	return refs
}

// readClaims reads the claims from the store. A failure keeps the last ones read.
func (m *Manager) readClaims(ctx context.Context, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, claimsTimeout)
	defer cancel()
	list, err := m.opts.Claims.Claims(ctx)
	if err != nil {
		m.claimsFailed(now, "read the claims of Claude Managed Agents IDs; those last read are kept, and the read is tried again", err)
		return
	}
	held := make(map[claimKey]store.Claim, len(list))
	for _, c := range list {
		held[claimKey{c.Kind, c.ID}] = c
	}
	m.claims.held, m.claims.current, m.claims.next = held, true, now.Add(claimsRefresh)
}

// claimsFailed records a call to the store that failed: the next tick reads the claims again, and then writes what is
// due, taking each kind as read for the first time, since nothing was claimed meanwhile. It is logged once until a pass
// ends without a failure.
func (m *Manager) claimsFailed(now time.Time, what string, err error) {
	if !m.claims.failing {
		m.log.Warn(what, "retry", m.opts.Timings.Retry, "error", err)
	}
	m.claims.failing, m.claims.current, m.claims.next = true, false, now
	clear(m.claims.seen)
}

// carriage is how a namespace's objects carry an ID: ready when one that is not being deleted is Ready, and barred when
// the operator's allowlist lists the ID for others alone. An object being deleted carries its ID until it is gone.
type carriage struct{ ready, barred bool }

// carriers are the namespaces whose objects in v carry each ID, each with how.
func (v kindView) carriers(allow config.Entries) map[string]map[string]carriage {
	out := map[string]map[string]carriage{}
	for _, obj := range v.objects {
		if obj.id == "" {
			continue
		}
		if out[obj.id] == nil {
			out[obj.id] = map[string]carriage{}
		}
		c := out[obj.id][obj.namespace]
		c.ready = c.ready || obj.ready && !obj.deleting
		c.barred = v.kind.othersAlone(allow, obj.namespace, obj.id)
		out[obj.id][obj.namespace] = c
	}
	return out
}

// contenders counts the namespaces of carriers, an ID's, that the allowlist does not bar, and returns those of them that
// may claim it now: the ready ones, sorted.
func contenders(carriers map[string]carriage) (n int, claimants []string) {
	for _, ns := range slices.Sorted(maps.Keys(carriers)) {
		switch c := carriers[ns]; {
		case c.barred:
		case c.ready:
			claimants = append(claimants, ns)
			n++
		default:
			n++
		}
	}
	return n, claimants
}

// tie records the IDs of v that are ties (see the top of the file), and forgets those that are no more. It changes
// nothing while the claims are not current: an ID may then have a holder that held does not show.
func (r *registry) tie(v kindView, allow config.Entries) {
	if v.state != kindRead || !r.current {
		return
	}
	kind, carriers := v.kind.claim, v.carriers(allow)
	maps.DeleteFunc(r.ties, func(key claimKey, _ bool) bool {
		_, held := r.held[key]
		return key.kind == kind && (held || len(carriers[key.id]) < 2)
	})
	for id, by := range carriers {
		key := claimKey{kind, id}
		_, held := r.held[key]
		_, claimants := contenders(by)
		if !held && (len(claimants) > 1 || !r.seen[kind] && len(by) > 1) {
			r.ties[key] = true
		}
	}
	r.seen[kind] = true
}

// writeClaims is the leader's: for each kind read, it claims each ID that no namespace holds and one may claim, and
// writes each claim its holder carries as seen when that is due; then it lets lapse the claims long without a carrier
// (see the top of the file). It reports whether it wrote, and so whether the claims must be read again. The first
// failure ends it, so that no claim lapses in a pass that could not write one as seen.
func (m *Manager) writeClaims(ctx context.Context, refs references, allow config.Entries, now time.Time) bool {
	wrote := false
	write := func(f func(context.Context) error) bool {
		ctx, cancel := context.WithTimeout(ctx, claimsTimeout)
		defer cancel()
		if err := f(ctx); err != nil {
			m.claimsFailed(now, "write the claims of Claude Managed Agents IDs; the write is tried again", err)
			return false
		}
		wrote = true
		return true
	}
	for _, v := range refs.views() {
		if v.state != kindRead {
			continue
		}
		carriers := v.carriers(allow)
		for _, id := range slices.Sorted(maps.Keys(carriers)) {
			namespace := m.claims.due(claimKey{v.kind.claim, id}, carriers[id], now)
			if namespace != "" && !write(func(ctx context.Context) error {
				_, err := m.opts.Claims.Claim(ctx, v.kind.claim, id, namespace, now)
				return err
			}) {
				return false
			}
		}
	}
	before := now.Add(-claimLapse - claimTouch)
	for _, v := range refs.views() {
		if !m.claims.lapses(v.kind.claim, before, now) {
			continue
		}
		if !write(func(ctx context.Context) error {
			n, err := m.opts.Claims.LapseClaims(ctx, v.kind.claim, before)
			if n > 0 {
				m.log.Info("claims of IDs that nothing carries any more lapsed", "kind", v.kind.name, "claims", n)
			}
			return err
		}) {
			return false
		}
	}
	return wrote
}

// due is the namespace whose claim of key, which carriers carry, is to be written at now: the holder's, once claimTouch
// has passed since it was last written as seen, or, when no namespace holds it, that of the one namespace that may claim
// it, unless it is a tie between that one and another that the allowlist does not bar. It is "" when none is.
func (r *registry) due(key claimKey, carriers map[string]carriage, now time.Time) string {
	if c, held := r.held[key]; held {
		if _, carried := carriers[c.Namespace]; carried && now.Sub(c.LastSeen) >= claimTouch {
			return c.Namespace
		}
		return ""
	}
	if n, claimants := contenders(carriers); len(claimants) == 1 && (n == 1 || !r.ties[key]) {
		return claimants[0]
	}
	return ""
}

// lapses reports whether a claim of kind was last seen before before, once the leader has read the kind for claimTouch
// without a break.
func (r *registry) lapses(kind store.ClaimKind, before, now time.Time) bool {
	if since, ok := r.since[kind]; !ok || now.Sub(since) < claimTouch {
		return false
	}
	for key, c := range r.held {
		if key.kind == kind && c.LastSeen.Before(before) {
			return true
		}
	}
	return false
}

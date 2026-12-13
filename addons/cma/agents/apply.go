// Package agents serves the ClaudeManagedAgents of a cluster as agents of the CMA add-on, each at its own path under
// the kit's runtime.AgentsPath, behind its own token digests, while the add-on runs.
//
// Every replica runs a Manager: an informer on ClaudeManagedAgents in every namespace (watch.go), the served set it
// makes of them with the operator's allowlist and CMA_MAX_AGENTS (served.go), and a dispatcher that routes each
// request under AgentsPath to its agent's endpoint, or answers 404. Each change of an object, by uid and generation, or
// of the allowlist recomputes the served set, and the difference is applied in order on one goroutine (apply.go): an
// agent added gets an endpoint, which it keeps for its life; a change of digests is the endpoint's (SetDigests); one
// removed, or re-made under its name, leaves the dispatcher and has its endpoint closed. Only the leader acts on the
// add-on's executor (Owners): it serves each agent, restores its sessions before the agent is routed, swaps an agent's
// creator when its vaults change, retires its sessions when its agent or environment does, lets go of everything an
// agent removed has, and lets go of what is left of it again (Owners.Purge) before it serves the same object accepted
// again, which so adopts none of its sessions. An object made again under its name has another uid, and so is another
// owner (OwnerOf), which starts clean. A standby only keeps its dispatcher, so that it serves at once if it takes over;
// a standby forwards every request to the leader meanwhile. Only the leader writes each object's status (status.go).
//
// An object may define its agent (spec.agent) rather than name it: the leader then makes the agent in the Managed
// Agents workspace, keeps it as the object says, serves the object on its ID, and archives it once no object defines it
// (define.go).
//
// An object may also reference its agent, and its environment, as managed resources of the provider that Crossplane runs
// (provider.go): it is served on the IDs they carry (references.go), each while its namespace claims it (claims.go), and
// while the agent, as the leader last read it in the workspace, is within the operator's bounds (check.go). An ID that
// changes is served from the next pass, as a change of the spec's is, once the new agent has been read.
//
// Nothing here reads a Secret: a ClaudeManagedAgent holds the digests of its callers' tokens, never a token.
package agents

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/agentkourier/agent-kourier/addons/cma/config"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
)

// Owners is what the leader serves agents through: the add-on's executor, whose owner calls each take its own lock, so
// that no two overlap. The Manager makes them from its one goroutine, and only once it leads.
type Owners interface {
	// Serve serves agent: a new one from now on, or a served one's sessions created from now on, on its vaults, and
	// its turns started from now on, under its turn limits. It changes nothing in the store.
	Serve(agent Agent)
	// Restore reconciles every agent served with the sessions in CMA, and lets go of the stored contexts of every
	// agent that is not, at a takeover once the informer has synced.
	Restore(ctx context.Context) error
	// RestoreAgents reconciles the agents named, and the single agent with them when legacy is set, and no other.
	RestoreAgents(ctx context.Context, legacy bool, agents ...Agent) error
	// Remove stops serving agent and lets go of everything it has: its running turns fail, its sessions are archived.
	Remove(ctx context.Context, agent Agent) error
	// Retire serves agent, whose agent or environment changed, and lets go of its sessions on the old ones.
	Retire(ctx context.Context, agent Agent) error
	// Purge archives every session CMA lists for agent's owner, and forgets each of its stored contexts, before an
	// agent removed during the lead and accepted again with the same uid (the same owner) is served: it adopts none of
	// them. The owner must not be served. It fails while a session of the owner is held (a turn of it runs, its creation, or the
	// upkeep's release of it), and when a session fails to archive; the agent is served once a later try succeeds.
	Purge(ctx context.Context, agent Agent) error
}

// endpoint is an agent's endpoint, runtime.AgentEndpoint: its caller check, its card and its A2A server.
type endpoint interface {
	http.Handler
	SetDigests(auth.Digests)
	Close()
}

// Timings are the Manager's waits. A zero field is its default; a test's are shorter.
type Timings struct {
	// SyncWait bounds how long Restore waits for the informers' first sync: DefaultSyncWait.
	SyncWait time.Duration
	// Probe is how often the provider's CRDs are looked for: DefaultProbeInterval.
	Probe time.Duration
	// Retry is how often an agent the leader could not restore or build an endpoint for is tried again: retryInterval.
	Retry time.Duration
	// StatusGap, StatusTick and StatusTimeout are the status writer's (see statusWriter): statusGap, statusTick and
	// statusTimeout.
	StatusGap, StatusTick, StatusTimeout time.Duration
	// Resync is how often the leader writes each agent definition again, and reads each referenced agent again:
	// DefaultResync. SweepGap is the least time between the two sweeps that must agree before an agent is archived, and
	// between the two answers of 404 before a referenced one counts as gone: DefaultSweepGap (define.go, check.go).
	Resync, SweepGap time.Duration
	// Now is the clock of the status writer, of the agent definitions, of the claims and of the referenced agents' reads:
	// time.Now.
	Now func() time.Time
}

// DefaultSyncWait is how long a takeover waits for the informer's first sync before it restores the single agent
// alone; each ClaudeManagedAgent is then restored once the informer has it, before its path is routed. While an object
// references one of the provider's, the same wait covers the provider's kinds, and then the first read of each agent
// referenced; past it the objects that need them are those left for later.
const DefaultSyncWait = 30 * time.Second

// retryInterval is how often the leader tries again an agent whose restore failed, or whose endpoint could not be
// built.
const retryInterval = 10 * time.Second

// Options is what a Manager is made of. Client, Allowlist, Claims, Owners, OwnerOf, Workspace, PublicBase and MaxAgents
// are required.
type Options struct {
	// Client reads ClaudeManagedAgents and the provider's two kinds, and writes the status of the first: the dynamic
	// client of the add-on's ServiceAccount.
	Client dynamic.Interface
	// Allowlist is the operator's allowlist (CMA_ALLOWLIST_FILE). The Manager re-reads it (Allowlist.Watch).
	Allowlist *config.Allowlist
	// Claims is the registry of the IDs that the provider's objects carry, in the add-on's store.
	Claims Claims
	// Legacy is set when the add-on serves the single agent too, which takes the first of MaxAgents' places; LegacyAgent
	// is then its agent's ID, which an object may reference only if its namespace's agentIds list it.
	Legacy      bool
	LegacyAgent string
	// MaxAgents is CMA_MAX_AGENTS: the most agents served, the single agent included.
	MaxAgents int
	// PublicBase is PUBLIC_URL without its /a2a: an agent's URL is PublicBase, AgentsPath and <namespace>/<name>.
	PublicBase string
	// Card is what every agent's card says beside its name, which is <namespace>/<name>.
	Card runtime.Card
	// Owners is the add-on's executor.
	Owners Owners
	// OwnerOf is the store owner of an agent, which its endpoint's requests run as. It names the object's uid, so that
	// an object made again under its name is another owner.
	OwnerOf func(Agent) string
	// Workspace is the Managed Agents workspace's agents, which the leader makes, writes and archives for the objects
	// that define their agent, and reads for those that reference one.
	Workspace Workspace
	// Refused, if set, is told of each request an agent's endpoint refuses, with the agent's owner.
	Refused func(owner string, reason auth.Reason)
	// Wrote, if set, is told of each write to the workspace's agents: op is WriteCreate, WriteUpdate or WriteArchive,
	// and outcome OutcomeOK, OutcomeRefused (the workspace refused it) or OutcomeError.
	Wrote func(op, outcome string)
	// Foreign, if set, is told at each listing of the workspace how many agents carry an owner tag and another
	// install's: agents another cluster made, or this one's before its CRD was made again.
	Foreign func(n int)
	// Log receives what the Manager does. Nil is slog.Default().
	Log *slog.Logger
	// Timings are the Manager's waits.
	Timings Timings
}

// Manager serves the ClaudeManagedAgents (see the package comment). Make it with New, Start it in the backend's
// Build, Mount it in MountAgents, call Restore at the takeover and RunLeader while leading, and Close it.
type Manager struct {
	opts Options
	log  *slog.Logger

	ctx    context.Context // the Manager's life, from New to Close
	cancel context.CancelFunc
	wg     sync.WaitGroup

	watch    *watcher
	provider *provider
	wake     chan struct{} // a change the loop has not seen
	reqs     chan func()   // work for the loop: a takeover, a deposition
	build    func(runtime.EndpointSpec) (endpoint, error)

	routes      atomic.Pointer[map[string]endpoint] // the dispatcher's, by key
	snap        atomic.Pointer[snapshot]            // what the loop last made, for the status writer and the gauge
	statusWake  chan struct{}
	allowEpoch  atomic.Uint64 // counts the allowlist's changes
	mountedOnce sync.Once

	// The loop's own.
	entries map[string]*entry
	claims  registry
	// lead is the context of this replica's lead, from the end of its takeover to its deposition, and nil otherwise:
	// while it has not ended the loop acts on the executor, with it (leading).
	lead context.Context
	// removed are the agents removed during the lead, by key, with their uids: one accepted again under its key with
	// the same uid (the allowlist allowed it again, or its spec turned valid again) is the same owner, and is purged
	// before it is served. One made again under its key has another uid, and so is another owner, with nothing to
	// purge. Neither covers a takeover: the restore that starts a lead lets go of what an owner not served has, but
	// for the sessions CMA lists of an owner the store holds no context of at all (a crash between creating a session
	// and storing it leaves one, and so does a failed archive of one by a restore or a purge), which stay unarchived
	// (Restore).
	removed   map[string]types.UID
	lastFP    string
	lastEpoch uint64
	retry     bool // something failed that a later pass must try again
	// install is the CRD's uid, which Start reads before the loop starts: "" when its probe was inconclusive.
	install string
	// def is the agent definitions' state from the start of a takeover to the deposition, and nil otherwise
	// (define.go).
	def *definer
	// check reads the agents that objects reference, from the start of a takeover to the deposition, and is nil otherwise
	// (check.go).
	check *checker
}

// entry is an agent of the served set, as the loop keeps it.
type entry struct {
	agent    Agent
	endpoint endpoint
	owned    bool // the executor serves it (Owners.Serve): the leader's alone
	routed   bool // the dispatcher routes to it
	parked   bool // the executor still serves it, with its sessions restored, while the dispatcher does not route to it
}

// New is a Manager of opts, which does nothing until it is started.
func New(opts Options) (*Manager, error) {
	switch {
	case opts.Client == nil || opts.Allowlist == nil || opts.Claims == nil || opts.Owners == nil || opts.OwnerOf == nil || opts.Workspace == nil:
		return nil, errors.New("agents: Options.Client, Allowlist, Claims, Owners, OwnerOf and Workspace are required")
	case opts.MaxAgents < 1 || opts.PublicBase == "":
		return nil, errors.New("agents: Options.MaxAgents and PublicBase are required")
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	t := &opts.Timings
	t.SyncWait = cmpOr(t.SyncWait, DefaultSyncWait)
	t.Probe = cmpOr(t.Probe, DefaultProbeInterval)
	t.Retry = cmpOr(t.Retry, retryInterval)
	t.Resync = cmpOr(t.Resync, DefaultResync)
	t.SweepGap = cmpOr(t.SweepGap, DefaultSweepGap)
	if t.Now == nil {
		t.Now = time.Now
	}
	m := &Manager{opts: opts, log: opts.Log, wake: make(chan struct{}, 1), reqs: make(chan func()), statusWake: make(chan struct{}, 1),
		entries: map[string]*entry{}, removed: map[string]types.UID{},
		claims: registry{ties: map[claimKey]bool{}, seen: map[store.ClaimKind]bool{}, since: map[store.ClaimKind]time.Time{}}}
	m.provider = newProvider(opts.Client, m.nudge, m.log)
	m.ctx, m.cancel = context.WithCancel(context.Background())
	m.routes.Store(&map[string]endpoint{})
	return m, nil
}

func cmpOr(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Start probes the API server (it fails, with ErrCRDsAbsent or ErrAccessDenied, when the CRD is not installed or the
// add-on may not read ClaudeManagedAgents), then starts the informer, the probes of the provider's kinds, whose absence
// is no failure, and the re-read of the allowlist. It does not wait for an informer to sync. On an error nothing runs,
// but Close must still be called.
func (m *Manager) Start(ctx context.Context) error {
	install, err := probe(ctx, m.opts.Client)
	if err != nil {
		if !errors.Is(err, errProbeInconclusive) {
			return err
		}
		m.log.Warn("the API server did not answer at start; ClaudeManagedAgents are served once it does", "error", err)
	}
	m.install = install
	m.watch = startWatch(m.opts.Client, watchSpec{gvr: GVR, transform: slim,
		failed: "the ClaudeManagedAgent informer cannot list or watch; the agents last read are kept"}, m.nudge, m.log, m.ctx.Done())
	m.wg.Go(func() { m.watch.whenSynced(m.ctx, m.nudge) })
	m.wg.Go(func() { m.provider.run(m.ctx, m.opts.Timings.Probe, m.opts.Timings.Retry) })
	m.wg.Go(func() { m.opts.Allowlist.Watch(m.ctx, config.AllowlistReloadInterval, m.log) })
	m.wg.Go(func() {
		for {
			changed := m.opts.Allowlist.Changed()
			select {
			case <-m.ctx.Done():
				return
			case <-changed:
				m.allowEpoch.Add(1)
				m.nudge()
			}
		}
	})
	return nil
}

// Mount routes AgentsPath to the dispatcher with mount, keeps build to make each agent's endpoint, and starts the
// loop that applies the served set. It is runtime.AgentEndpoints' MountAgents, which the runtime calls once.
func (m *Manager) Mount(mount func(prefix string, h http.Handler), build func(runtime.EndpointSpec) (*runtime.AgentEndpoint, error)) {
	m.mountedOnce.Do(func() {
		m.mount(mount, func(spec runtime.EndpointSpec) (endpoint, error) {
			ep, err := build(spec)
			if err != nil {
				return nil, err
			}
			return ep, nil
		})
	})
}

func (m *Manager) mount(mount func(prefix string, h http.Handler), build func(runtime.EndpointSpec) (endpoint, error)) {
	m.build = build
	mount(runtime.AgentsPath, http.HandlerFunc(m.dispatch))
	m.wg.Go(m.loop)
}

// dispatch routes a request under AgentsPath to the endpoint of the agent its path names, /a2a/agents/<namespace>/
// <name>, which answers its path and its card's; any other path, and one of an agent not served, answers 404.
func (m *Manager) dispatch(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, runtime.AgentsPath)
	namespace, rest, _ := strings.Cut(rest, "/")
	name, _, _ := strings.Cut(rest, "/")
	ep := (*m.routes.Load())[namespace+"/"+name]
	if ep == nil {
		http.NotFound(w, r)
		return
	}
	ep.ServeHTTP(w, r)
}

// Restore is the takeover's (runtime.Restorer): it waits for the informer's first sync, up to SyncWait, then serves
// every agent of the served set on the executor and restores them all (Owners.Restore). If the informer has not
// synced by then it restores the single agent alone, if there is one, and each ClaudeManagedAgent is served and restored
// once the informer has it, before its path is routed. So does a synced takeover whose first listing of the workspace
// fails while the cache holds an object that defines its agent: it restores the agents it serves alone (the single
// agent, and the ClaudeManagedAgents that name theirs), and each defined agent is served and restored once a listing
// succeeds. And so does one that holds an object back since its references cannot be read: the provider's kinds did not
// sync within the same wait, are denied or unserved, the claims could not be read, or no read of the agent in the
// workspace, which is waited for next (waitRead), has told what it is yet. A reference that does not resolve for another
// reason (the managed resource, or the provider's CRD, is gone) holds nothing back: its object is not served, and its
// sessions are let go of. From then on the loop acts on the executor, with ctx, the lead's context, until it ends.
//
// Such a partial restore leaves two things undone that a full one does, and nothing does them later in the lead. The
// sessions of the turns a restart cut off are interrupted at the takeover (runtime.Interrupter) only for the agents
// restored then: a ClaudeManagedAgent restored later has its cut-off turns failed, but its session is not interrupted,
// and runs on until it idles. And the stored contexts of a ClaudeManagedAgent deleted while no replica led are not let
// go of by any restore: the upkeep archives and forgets each once it has been idle for SESSION_IDLE_TTL.
//
// An object made again under its name, while no replica led, has another uid, and so is another owner: the restore
// lets go of the old owner's stored contexts, and of every session CMA lists for it, as of any owner not served. When
// the store holds no context of the old owner, the sessions CMA lists for it stay unarchived, as for any owner the
// store does not know. Such a session, which CMA lists and the store does not hold, comes of a crash between creating
// a session and storing it, or of a failed archive of one by an earlier restore of an owner not served, or by a purge
// that did not succeed before its lead ended. The purge of an agent accepted again (removed) covers the same uid within
// a lead.
func (m *Manager) Restore(ctx context.Context) error {
	waiting, cancel := context.WithTimeout(ctx, m.opts.Timings.SyncWait)
	defer cancel()
	settled := m.waitSettled(waiting)
	synced := m.watch.synced()
	check := m.newChecker(ctx)
	read := !settled || m.waitRead(waiting, check)
	if err := ctx.Err(); err != nil {
		return err
	}
	if !read {
		m.log.Warn("the agents referenced were not all read in the workspace in time; restoring the others, and each of those once it is read",
			"sync_wait", m.opts.Timings.SyncWait)
	}
	switch {
	case !synced:
		m.log.Warn("the ClaudeManagedAgents did not sync in time; restoring the single agent alone, and each ClaudeManagedAgent once it is read",
			"sync_wait", m.opts.Timings.SyncWait)
	case !settled:
		m.log.Warn("the provider's kinds were not read in time; restoring the agents that reference none of their objects, and the others once they are read",
			"sync_wait", m.opts.Timings.SyncWait)
	}
	done := make(chan error, 1)
	if !m.do(ctx, func() { done <- m.takeOver(ctx, synced, check) }) {
		return errors.Join(ctx.Err(), errors.New("agents: the manager stopped before the takeover"))
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitSettled waits until the objects' references can be resolved, or ctx ends, and reports whether they can: the informer
// has synced, and so have the provider's, or their kinds are known not to be readable, unless no object references one.
func (m *Manager) waitSettled(ctx context.Context) bool {
	settled := func() bool {
		return m.watch.synced() && (m.provider.settled() || !anyReference(m.watch.list()))
	}
	for !settled() {
		select {
		case <-ctx.Done():
			return settled()
		case <-time.After(20 * time.Millisecond):
		}
	}
	return true
}

// waitRead has check read the agents that the takeover needs read, those of the objects it would serve, and waits until
// each read has ended, well or not, or ctx ends. It reports whether they all have. The places that the agents it finds
// refused leave free are another's, whose agent it then reads too. Nothing is applied: the loop is still a standby's.
func (m *Manager) waitRead(ctx context.Context, check *checker) bool {
	m.do(ctx, func() { m.claims.next = time.Time{} }) // the last leader may have claimed an ID since the last read
	for {
		surveyed := make(chan bool, 1)
		//nolint:contextcheck // the claims are read on the Manager's context, as in every pass of the loop
		if !m.do(ctx, func() { surveyed <- m.survey(check) }) {
			return false
		}
		select {
		case waits := <-surveyed:
			if !waits {
				return true
			}
		case <-ctx.Done():
			return false
		}
		for check.pending() {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
}

// survey has check read what the served set needs read, as the takeover's first pass would make the set, and applies
// nothing. It reports whether a first read had yet to end when it looked, and so whether the set may differ once it has.
func (m *Manager) survey(check *checker) bool {
	objs, refs := m.watch.list(), m.observe(check)
	sel := selectServed(objs, m.opts.Allowlist.Current(), refs, m.opts.Legacy, m.opts.MaxAgents, m.holding(objs, false))
	check.want(sel.reads, sel.again)
	return sel.unread(refs.findings)
}

// do hands f to the loop, and reports whether the loop took it before ctx or the Manager ended.
func (m *Manager) do(ctx context.Context, f func()) bool {
	select {
	case m.reqs <- f:
		return true
	case <-ctx.Done():
	case <-m.ctx.Done():
	}
	return false
}

// RunLeader writes the agents' status while this replica leads (runtime.LeaderWorker), until ctx ends; from then on
// the loop no longer acts on the executor.
func (m *Manager) RunLeader(ctx context.Context) {
	// ctx has ended by then; the hand-off waits for the loop, or for the Manager to close.
	defer m.do(context.WithoutCancel(ctx), m.depose)
	w := newStatusWriter(m.opts.Client, m.watch.get, m.snap.Load, m.statusWake, m.opts.Timings, m.log)
	w.run(ctx)
}

// Close stops the loop, the informers and the re-read of the allowlist, and waits for them. The endpoints stay as they
// are: the runtime stops serving first.
func (m *Manager) Close() {
	m.cancel()
	m.wg.Wait()
	if m.watch != nil {
		m.watch.shutdown()
	}
}

// States counts the agents by state, for the agents gauge: served (the single agent, when there is one, and each
// ClaudeManagedAgent routed), pending (accepted, and not yet routed: the leader has not restored it, or not yet made
// the agent it defines), and one state for each reason of refusal (invalid_spec, id_not_allowed, id_claimed,
// reference_not_ready, agent_limit_reached).
func (m *Manager) States() map[string]int {
	out := map[string]int{StateServed: 0, StatePending: 0}
	for _, state := range stateOf {
		out[state] = 0
	}
	if m.opts.Legacy {
		out[StateServed]++
	}
	s := m.snap.Load()
	if s == nil {
		return out
	}
	for _, v := range s.verdicts {
		switch {
		case v.reason == "" && s.routed[v.key()]:
			out[StateServed]++
		case v.reason == "":
			out[StatePending]++
		default:
			out[stateOf[v.reason]]++
		}
	}
	return out
}

// The states of the agents gauge (States).
const (
	StateServed            = "served"
	StatePending           = "pending"
	StateInvalidSpec       = "invalid_spec"
	StateIDNotAllowed      = "id_not_allowed"
	StateIDClaimed         = "id_claimed"
	StateReferenceNotReady = "reference_not_ready"
	StateAgentLimitReached = "agent_limit_reached"
)

var stateOf = map[string]string{ReasonInvalidSpec: StateInvalidSpec, ReasonIDNotAllowed: StateIDNotAllowed,
	ReasonIDClaimed: StateIDClaimed, ReasonReferenceNotReady: StateReferenceNotReady, ReasonAgentLimitReached: StateAgentLimitReached}

// nudge tells the loop that something it reads may have changed. It never blocks.
func (m *Manager) nudge() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// loop applies the served set at each change, does the work Restore and RunLeader hand it, reads the claims again when
// that is due, and tries again what failed, until the Manager is closed.
func (m *Manager) loop() {
	tick := time.NewTicker(m.opts.Timings.Retry)
	defer tick.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-m.wake:
			m.pass(false)
		case f := <-m.reqs:
			f()
		case <-tick.C:
			if m.check != nil {
				m.check.start()
			}
			switch {
			case m.retry || m.definitionsDue():
				m.pass(true)
			case m.claimsDue():
				m.pass(false)
			}
		}
	}
}

// takeOver serves every agent of the served set on the executor and restores them, with lead, the context of the lead
// that the takeover starts; or, when the informer has not synced, restores the single agent alone. The served set is
// applied first, as a standby applies it, before m.lead is set: so its places are those the Accepted conditions of the
// last leader say (holding), not this replica's own as a standby. Its agents are routed before they are served and restored, which is safe,
// as no request reaches an agent's endpoint before the takeover is done (the kit's router serves locally only once
// its status is serving, which the runtime sets after Restore returns). From then on the loop acts on the executor
// with lead, until lead ends or the lead is deposed.
func (m *Manager) takeOver(lead context.Context, synced bool, check *checker) error {
	// The agent definitions are the lead's from its first pass: a defined agent is served on its agent's ID. So is the
	// check of the referenced agents: none is served that check has not read.
	m.def, m.check = newDefiner(lead, m.install), check
	m.claims.startLead()
	if synced {
		m.pass(true) //nolint:contextcheck // the pass's workspace calls run on lead, which m.def holds, as every later pass's do
	}
	var agents []Agent
	for _, key := range slices.Sorted(maps.Keys(m.entries)) {
		e := m.entries[key]
		m.opts.Owners.Serve(e.agent)
		e.owned = true
		agents = append(agents, e.agent)
	}
	// Restore lets go of the owners it does not serve. Until a listing succeeds, the defined agents are not served, so a
	// cache that holds one is restored as an unsynced one is: the agents served alone, the others' sessions kept for
	// the pass that serves them. So is one that holds an object whose references cannot be read now.
	var err error
	switch {
	case synced && (m.def.listed || len(m.def.defining) == 0) && !m.holdsBack():
		err = m.opts.Owners.Restore(lead)
	case len(agents) > 0 || m.opts.Legacy:
		err = m.opts.Owners.RestoreAgents(lead, m.opts.Legacy, agents...)
	}
	if err != nil {
		m.def, m.check = nil, nil
		return err
	}
	m.lead = lead
	for _, e := range m.entries {
		m.route(e)
	}
	m.publish(nil)
	return nil
}

// holdsBack reports whether the last pass refused an object only since something could not be read (verdict.held).
func (m *Manager) holdsBack() bool {
	s := m.snap.Load()
	if s == nil {
		return false
	}
	for _, v := range s.verdicts {
		if v.held {
			return true
		}
	}
	return false
}

// leading reports whether the loop acts on the executor: the takeover is done, and the lead has not ended. It is
// checked before each owner call, so that a pass stops acting on the executor as soon as the lead ends.
func (m *Manager) leading() bool { return m.lead != nil && m.lead.Err() == nil }

// pass recomputes the served set and applies what changed, unless nothing it reads has changed since the last pass,
// no definition's work is due, and force is unset; the claims are brought up to date first either way (observe). It does
// nothing while the informer has not synced: an empty cache would read as every agent removed. It writes at most one
// update of a defined agent, after it has applied the served set, and, after a pass that wrote one, nudges the loop for
// the next if more are due. So a change of the cache or the allowlist (a revoked digest, an object deleted) waits for the
// pass in flight (its creates, at most one update, and its sweep), not for a whole resync. A due create or sweep with no
// update waits for the ticker.
func (m *Manager) pass(force bool) {
	if m.watch == nil || !m.watch.synced() {
		return
	}
	objs, refs := m.watch.list(), m.observe(m.check)
	fp, epoch := fingerprint(objs, refs), m.allowEpoch.Load()
	if !force && fp == m.lastFP && epoch == m.lastEpoch && !m.definitionsDue() {
		return
	}
	// A takeover's first pass runs before m.lead is set, so it goes by the conditions the last leader wrote (holding).
	sel := selectServed(objs, m.opts.Allowlist.Current(), refs, m.opts.Legacy, m.opts.MaxAgents, m.holding(objs, m.leading()))
	if m.check != nil {
		m.check.want(m.reads(sel), sel.again)
	}
	m.lastFP, m.lastEpoch, m.retry = fp, epoch, false
	defining := m.defining()
	if defining {
		m.define(&sel, objs)
	}
	m.apply(sel)
	m.publish(&sel)
	if defining && m.defining() {
		updated := m.updateAgents(sel)
		if updated {
			m.publish(&sel)
		}
		m.sweep()
		m.schedule(sel)
		if updated && m.definitionsDue() {
			m.nudge()
		}
	}
}

// reads are the IDs of the agents to read for sel: its own, and that of each referenced agent whose sessions are kept
// though its object waits for another to be read, so that what mayKeep goes by is as new as for an agent served.
func (m *Manager) reads(sel selection) map[string]bool {
	for key, e := range m.entries {
		if v := sel.verdicts[key]; v.held && v.uid == e.agent.UID && e.owned && e.agent.Referenced {
			sel.reads[e.agent.AgentID] = true
		}
	}
	return sel.reads
}

// holding are the objects of objs that hold a place in the served set, or wait for a reference in what may have been
// one (seat.waiting), by key. A place is the object's (its uid's), whatever its spec has turned into since: a new spec
// is decided as any is, and an object refused frees its place. So an Accepted condition that describes an older
// generation counts as one that describes the current one: the leader that wrote it kept the object's place across the
// change, as long as it stayed accepted. An object refused only since its references, or the agent behind one, cannot
// be read, or give an ID that is not Ready yet, keeps the place it held (verdict.placed), for as long as this replica
// leads. A condition cannot say that: ReferenceNotReady is written for an object with a place and for one without. So
// the next leader takes such an object for one that waits, and gives it a place before any that holds none
// (selectServed).
//
// Two sources say who holds a place: this replica's last selection, and the Accepted condition the leader wrote, True
// for an object it served. The leader (leading) goes by its own selection first, which is the newest, and by the
// condition only for an object it has not decided: after a restart, or one it has not seen under this uid. A standby
// goes by the condition first, and by its own selection only for an object that has none: each replica reads the
// cluster and its own allowlist file at its own times, so a standby's selection may have given a place to another agent
// than the leader did, and the takeover, whose first pass runs before the lead begins, must keep the leader's. The
// window left is a condition not written yet, or a stale one: a leader writes a change at most every status gap, and a
// standby that takes over before it lands decides that object by its own selection, or a stale condition.
func (m *Manager) holding(objs []*unstructured.Unstructured, leading bool) map[string]seat {
	var last map[string]verdict
	if s := m.snap.Load(); s != nil {
		last = s.verdicts
	}
	out := map[string]seat{}
	for _, obj := range objs {
		key, uid := obj.GetNamespace()+"/"+obj.GetName(), obj.GetUID()
		v, decided := last[key]
		decided = decided && v.uid == uid
		c, written := byType(currentStatus(obj).conditions)[ConditionAccepted]
		switch {
		case decided && (leading || !written):
			if v.reason == "" || v.placed {
				out[key] = seat{uid: uid}
			}
		case !written:
		case c.Status == metav1.ConditionTrue:
			out[key] = seat{uid: uid}
		case c.Reason == ReasonReferenceNotReady:
			out[key] = seat{uid: uid, waiting: true}
		}
	}
	return out
}

// apply makes the entries the served set sel: first it applies each change of digests of an agent still served, then
// it removes each agent no longer served, or re-made under its name (another uid), then it updates each one still
// served and adds each new one. An agent that the leader serves, and whose object is refused only since its references,
// or the agent behind one, cannot be read now (verdict.held), is not removed but parked (park), until it is accepted
// again or refused for another reason, or its namespace may no longer use what it was served on (references.mayKeep).
// The leader restores the agents it adds, in one listing, before it routes them; one accepted again after its removal
// during the lead, with the same uid, is purged before it is served. So the path of an object made again under its name
// never routes to the old one's owner: the old one is unrouted and removed before the new one is served.
func (m *Manager) apply(sel selection) {
	for key, e := range m.entries {
		if a, ok := sel.served[key]; ok && a.UID == e.agent.UID && !slices.Equal(a.Digests, e.agent.Digests) {
			e.endpoint.SetDigests(digestSet(a.Digests))
			e.agent.Digests = a.Digests
			m.log.Info("an agent's caller digests changed", "agent", key, "digests", len(a.Digests))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(m.entries)) {
		e := m.entries[key]
		if a, ok := sel.served[key]; ok && a.UID == e.agent.UID {
			continue
		}
		if v := sel.verdicts[key]; v.held && v.uid == e.agent.UID && e.owned && sel.mayKeep(e.agent) {
			m.park(e)
			continue
		}
		m.remove(key, e)
	}
	var restore []*entry
	for _, key := range slices.Sorted(maps.Keys(sel.served)) {
		a := sel.served[key]
		e, ok := m.entries[key]
		switch {
		case ok:
			m.update(e, a)
		default:
			if e = m.add(a); e == nil {
				continue
			}
		}
		if !e.routed {
			if e.parked || !m.leading() {
				m.route(e)
				continue
			}
			restore = append(restore, e)
		}
	}
	m.restore(restore)
}

// restore serves the agents of restore on the executor, purging first each one removed during the lead and accepted
// again with the same uid, restores them in one listing, and routes them. An agent whose purge, or the restore, fails
// is not routed until a later try succeeds.
func (m *Manager) restore(restore []*entry) {
	agents := make([]Agent, 0, len(restore))
	ready := restore[:0:0]
	for _, e := range restore {
		key := e.agent.Key()
		if uid, ok := m.removed[key]; ok && uid != e.agent.UID {
			delete(m.removed, key) // another object, and so another owner: nothing of the one removed is its
		}
		if _, ok := m.removed[key]; ok && !e.owned {
			if !m.leading() {
				return
			}
			if err := m.opts.Owners.Purge(m.lead, e.agent); err != nil {
				m.log.Warn("let go of the sessions of the agent removed under the name of one added; it is not routed until a later try succeeds",
					"agent", key, "retry", m.opts.Timings.Retry, "error", err)
				m.retry = true
				continue
			}
			delete(m.removed, key)
		}
		if !e.owned {
			if !m.leading() {
				return
			}
			m.opts.Owners.Serve(e.agent)
			e.owned = true
		}
		agents = append(agents, e.agent)
		ready = append(ready, e)
	}
	if len(ready) == 0 || !m.leading() {
		return
	}
	if err := m.opts.Owners.RestoreAgents(m.lead, false, agents...); err != nil {
		m.log.Warn("restore the sessions of agents added; they are not routed until a later try succeeds", "agents", len(agents),
			"retry", m.opts.Timings.Retry, "error", err)
		m.retry = true
		return
	}
	for _, e := range ready {
		m.route(e)
	}
}

// add makes the endpoint of a, which a keeps while it is served, and its entry. A failure is logged and tried again.
func (m *Manager) add(a Agent) *entry {
	owner := m.opts.OwnerOf(a)
	spec := runtime.EndpointSpec{Path: runtime.AgentsPath + a.Key(), PublicURL: m.url(a.Key()), Caller: owner,
		Card: runtime.Card{Name: a.Key(), Description: m.opts.Card.Description, Extensions: m.opts.Card.Extensions}}
	if refused := m.opts.Refused; refused != nil {
		spec.Refused = func(reason auth.Reason) { refused(owner, reason) }
	}
	ep, err := m.build(spec)
	if err != nil {
		m.log.Error("make the endpoint of an agent; it is tried again", "agent", a.Key(), "error", err)
		m.retry = true
		return nil
	}
	ep.SetDigests(digestSet(a.Digests))
	e := &entry{agent: a, endpoint: ep}
	m.entries[a.Key()] = e
	m.log.Info("serving an agent", "agent", a.Key(), "url", spec.PublicURL)
	return e
}

// update applies to e, on the leader, what changed in a, the same object's newer spec, beside its digests (apply):
// its vaults (the creator of its new sessions) or its turn limits, which its turns read as each starts, or its agent or
// environment, or the ID that its reference to one resolves to (a retirement). A turn already running keeps the limits it
// started with.
func (m *Manager) update(e *entry, a Agent) {
	if e.owned && m.leading() {
		switch {
		case a.AgentID != e.agent.AgentID || a.EnvironmentID != e.agent.EnvironmentID:
			if err := m.opts.Owners.Retire(m.lead, a); err != nil {
				m.log.Warn("retire an agent's sessions", "agent", a.Key(), "error", err)
			}
		case !slices.Equal(a.VaultIDs, e.agent.VaultIDs) || a.Limits != e.agent.Limits:
			m.opts.Owners.Serve(a)
		}
	}
	e.agent = a
}

// remove takes e out of the dispatcher, so that no new request reaches it, and closes its endpoint, which frees its
// caller; then, on the leader, lets go of everything it has (its running turns
// fail), and remembers its key for the lead (removed).
func (m *Manager) remove(key string, e *entry) {
	m.unroute(key)
	e.endpoint.Close()
	delete(m.entries, key)
	if m.leading() {
		m.removed[key] = e.agent.UID
		if e.owned {
			if err := m.opts.Owners.Remove(m.lead, e.agent); err != nil {
				m.log.Warn("let go of a removed agent's sessions", "agent", key, "error", err)
			}
		}
	}
	m.log.Info("stopped serving an agent", "agent", key)
}

// park takes e out of the dispatcher, so that no new request reaches it, and keeps the rest: its endpoint, its sessions
// and its running turns. One not routed yet, since its restore failed, stays as it is, and is restored before it is
// routed.
func (m *Manager) park(e *entry) {
	if !e.routed {
		return
	}
	m.unroute(e.agent.Key())
	e.routed, e.parked = false, true
	m.log.Info("stopped serving an agent whose references, or whose agent in the workspace, cannot be read; its sessions are kept", "agent", e.agent.Key())
}

// route puts e into the dispatcher.
func (m *Manager) route(e *entry) {
	if e.routed {
		return
	}
	e.routed, e.parked = true, false
	m.swap(func(routes map[string]endpoint) { routes[e.agent.Key()] = e.endpoint })
}

func (m *Manager) unroute(key string) {
	m.swap(func(routes map[string]endpoint) { delete(routes, key) })
}

// swap replaces the dispatcher's map with a copy that change has changed.
func (m *Manager) swap(change func(map[string]endpoint)) {
	routes := maps.Clone(*m.routes.Load())
	change(routes)
	m.routes.Store(&routes)
}

// url is the agent key's public URL.
func (m *Manager) url(key string) string { return m.opts.PublicBase + runtime.AgentsPath + key }

// snapshot is what the loop last made: the verdict of each object, which agents are routed, and, on the leader, the
// agent each accepted object is served on, for the status writer and the gauge. It does not change once published.
type snapshot struct {
	verdicts map[string]verdict
	routed   map[string]bool
	agents   map[string]agentStatus // by key, for the accepted objects; nil on a standby
	url      func(key string) string
}

// agentStatus is what the status says of the agent an accepted object is served on.
type agentStatus struct {
	// id is the agent's ID: the spec's, the one its reference resolves to, or the one the leader made for the
	// definition; "" while it has none.
	id string
	// environmentID is the environment the agent is served in: the spec's, or the one its reference resolves to.
	environmentID string
	// version is the defined agent's version, as the last write or listing gave it; 0 for any other agent.
	version int64
	// defined is set for an agent the spec defines, which alone has a Synced condition: syncReason and syncMessage.
	defined                 bool
	syncReason, syncMessage string
}

// publish publishes the verdicts of sel, or the last ones when sel is nil, with the routes as they are now, and wakes
// the status writer.
func (m *Manager) publish(sel *selection) {
	s := &snapshot{routed: map[string]bool{}, url: m.url}
	switch {
	case sel != nil:
		s.verdicts = sel.verdicts
	case m.snap.Load() != nil:
		s.verdicts = m.snap.Load().verdicts
	}
	for key, e := range m.entries {
		if e.routed {
			s.routed[key] = true
		}
	}
	if m.def != nil {
		s.agents = m.agentStatuses(s.verdicts)
	}
	m.snap.Store(s)
	select {
	case m.statusWake <- struct{}{}:
	default:
	}
}

// agentStatuses are the agents the accepted objects of verdicts are served on, as the leader knows them.
func (m *Manager) agentStatuses(verdicts map[string]verdict) map[string]agentStatus {
	out := map[string]agentStatus{}
	for key, v := range verdicts {
		if v.reason != "" || v.agent == nil {
			continue
		}
		def := v.agent.Definition
		if def == nil {
			out[key] = agentStatus{id: v.agent.AgentID, environmentID: v.agent.EnvironmentID}
			continue
		}
		as := agentStatus{environmentID: v.agent.EnvironmentID, defined: true, syncReason: ReasonPending, syncMessage: syncPendingText}
		wa, indexed := m.def.index[def.Owner]
		if indexed {
			as.id, as.version = wa.ID, wa.Version
		}
		switch st := m.def.keys[def.Owner]; {
		case st == nil:
		case st.reason != "":
			as.syncReason, as.syncMessage = st.reason, st.message
		case indexed && st.generation == v.generation: // an owner whose agent is gone (404) is Pending until made again
			as.syncReason, as.syncMessage = ReasonSynced, syncedText
		}
		out[key] = as
	}
	return out
}

// digestSet is the set of digests, each sha256: and 64 lower-case hex digits, as Validate has checked.
func digestSet(digests []string) auth.Digests {
	ds := make([]auth.Digest, 0, len(digests))
	for _, s := range digests {
		if d, err := auth.ParseDigest(s); err == nil {
			ds = append(ds, d)
		}
	}
	return auth.NewDigests(ds...)
}

// depose is the end of the lead: the loop no longer acts on the executor, and a later takeover serves every agent
// anew.
func (m *Manager) depose() {
	m.lead = nil
	m.def, m.check = nil, nil
	clear(m.removed)
	for _, e := range m.entries {
		e.owned = false
	}
	m.publish(nil)
}

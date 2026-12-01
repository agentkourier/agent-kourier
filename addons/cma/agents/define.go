package agents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
)

// The agents that ClaudeManagedAgents define (spec.agent) are the leader's to make, keep and archive, on the loop
// goroutine, with the lead's context:
//
//   - Install. The agents the add-on makes carry two tags: kourier_owner, the object's "<namespace>/<name>/<uid>", and
//     kourier_install, the UID of the ClaudeManagedAgent CRD, which the probe reads at start (and the leader reads again
//     when the probe could not). Only an agent tagged with this install is ever read as the add-on's. Without the
//     install, nothing is written and nothing is archived.
//   - Index. The leader lists the workspace once it leads, and at each sweep, and indexes its install's agents by owner.
//     An owner keeps the agent it is served on, whatever a listing says; one that has none takes the newest of its
//     agents by creation (several: a create whose answer was lost, and made again), and the others are left to the
//     sweep. An owner loses its agent only when the workspace answers an update 404, when the sweep archives it, or when
//     two listings at least SweepGap apart do not list it (archived in the console): it then gets a new agent, and the
//     sessions on the old one are retired. Until a listing succeeds nothing is written, and no defined agent is served.
//   - Writes. An accepted object that defines its agent is written to the workspace: a create when its owner has no
//     agent, an update when its generation changed since the last write, or Resync after it, so that an edit made
//     elsewhere is overwritten. Creates run before the pass applies the served set, and updates after it, one per pass,
//     so that a removal waits for at most one update. It is served once it has an agent, on that agent's ID; a failed update leaves it served
//     on the version it has. A failed write is tried again after writeBackoff, then twice as long each time, up to
//     writeBackoffCap, or at once for a new generation. One the Workspace could not even send (a definition it cannot
//     write) is tried again only for a new generation. An object refused (its spec, the allowlist, the cap) is not
//     written, and its agent is kept.
//   - Sweeps. The leader archives an agent of its install when, on two sweeps at least SweepGap apart, its owner is not
//     an object of the synced cache that defines an agent, or its owner is served on another agent. A sweep runs at the
//     takeover, in a pass after an object that defined an agent is gone or no longer defines one, every Resync, and
//     SweepGap after an agent first became a candidate or first went unlisted. An archive is final, and is not sent once
//     the lead has ended; one that fails is tried at the next sweep.
//     The sessions of an agent swept are already let go of: the object's removal did it (Owners.Remove), or the
//     takeover's restore, for an owner not served.
//
// A standby calls no workspace: it serves a defined agent's endpoint, whose requests it forwards to the leader, with no
// agent ID.

// The defaults of Timings' definition fields, and the waits that no setting changes.
const (
	// DefaultResync is how often the leader writes each definition again, whether or not it changed.
	DefaultResync = 5 * time.Minute
	// DefaultSweepGap is the least time between the two sweeps that must agree before an agent is archived.
	DefaultSweepGap = 60 * time.Second
	// writeBackoff and writeBackoffCap bound the wait before a failed write, a listing or a read of the CRD is tried
	// again: the first, then twice as long each time, up to the cap.
	writeBackoff    = 10 * time.Second
	writeBackoffCap = 5 * time.Minute
	// workspaceTimeout cuts each call to the workspace.
	workspaceTimeout = 10 * time.Second
	// maxAgentName is the most bytes of an agent's name: the most spec.agent.name may have (v1alpha1), and so the cut
	// of the name the add-on gives an agent that names none.
	maxAgentName = 256
)

// The reasons of the Synced condition, which only an agent that the spec defines has. Synced is True when the agent in
// the workspace holds the object's generation.
const (
	ConditionSynced = "Synced"
	// ReasonSynced: the agent holds the object's generation.
	ReasonSynced = "Synced"
	// ReasonAgentRefused: the workspace refused the last write, or the add-on could not make one of the definition.
	ReasonAgentRefused = "AgentRefused"
	// ReasonWorkspaceError: the last write failed; it is tried again.
	ReasonWorkspaceError = "WorkspaceError"
)

// The messages of Synced. None quotes the definition or the workspace's answer.
const (
	syncedText      = "The agent in the workspace holds this generation of spec.agent."
	syncPendingText = "The add-on has not yet written this generation of spec.agent to the workspace."
	refusedText     = "The workspace refused the agent definition (HTTP %d)."
	refusedTypeText = "The workspace refused the agent definition (HTTP %d, %s)."
	cannotWriteText = "The add-on cannot write this agent definition."
	retryingText    = "The workspace call failed; the add-on tries again."
)

// The ops and outcomes that Options.Wrote is told of.
const (
	WriteCreate  = "create"
	WriteUpdate  = "update"
	WriteArchive = "archive"

	OutcomeOK      = "ok"
	OutcomeRefused = "refused"
	OutcomeError   = "error"
)

// errorType is a WorkspaceError's Type as a Synced message may show it: the shape the Workspace promises, checked
// again here, so that no text of the workspace's answer reaches a status.
var errorType = regexp.MustCompile(`^[a-z_]{1,64}$`)

// definer is what the leader keeps of the agents it defines, for its lead.
type definer struct {
	ctx     context.Context // the lead's: its end stops every call
	install string          // the CRD's UID; "" until it is read

	listed  bool      // a listing has succeeded in this lead
	tries   int       // listings, or reads of the CRD, failed in a row
	retryAt time.Time // when a failed listing, or read of the CRD, is tried again
	fresh   bool      // the workspace was listed in this pass

	index map[string]WorkspaceAgent // by owner tag: the agent each owner is served on
	ours  map[string]WorkspaceAgent // by ID: every agent of the install, the index's included

	keys map[string]*written // by owner tag

	candidates map[string]time.Time // by agent ID: when it became a candidate, in an unbroken run of sweeps
	missing    map[string]time.Time // by agent ID, of the index's: when a listing first did not list it, in a run
	sweptAt    time.Time            // the last sweep; zero before the first
	sweepNow   bool                 // an object that defined an agent is gone, or defines none any more
	defining   map[string]bool      // the owner tags of the objects that define an agent, at the last pass

	next time.Time // when the loop must pass again for a write, a listing or a sweep, if due is set
	due  bool
}

// written is what the leader knows of one owner's writes.
type written struct {
	generation int64     // the generation the agent holds, from the last write that succeeded; 0 before one
	at         time.Time // when the last write succeeded
	tried      int64     // the generation of the last write tried
	failures   int       // writes of tried that failed in a row
	retryAt    time.Time // when a failed write of tried may be tried again
	held       bool      // the last write could not be sent: tried again only for another generation
	// reason and message are the Synced condition's after the last write failed; "" once one succeeds.
	reason, message string
}

func newDefiner(ctx context.Context, install string) *definer {
	return &definer{ctx: ctx, install: install, index: map[string]WorkspaceAgent{}, ours: map[string]WorkspaceAgent{},
		keys: map[string]*written{}, candidates: map[string]time.Time{}, missing: map[string]time.Time{},
		defining: map[string]bool{}}
}

// tagOf is the kourier_owner tag of the object namespace/name with uid.
func tagOf(namespace, name string, uid types.UID) string {
	return namespace + "/" + name + "/" + string(uid)
}

// definitionOf is d as the add-on writes it, for the object namespace/name with uid: every list and pointer copied, the
// name defaulted to "<namespace>/<name>" cut to maxAgentName bytes (both are ASCII), and the Owner tag set. The Install
// tag is the leader's to set.
func definitionOf(namespace, name string, uid types.UID, d *v1alpha1.AgentDefinition) *Definition {
	def := &Definition{Name: d.Name, Description: d.Description, System: d.System, Owner: tagOf(namespace, name, uid)}
	if def.Name == "" {
		def.Name = namespace + "/" + name
		def.Name = def.Name[:min(len(def.Name), maxAgentName)]
	}
	if m := d.Model; m != nil {
		def.Model = Model{ID: m.ID, Effort: m.Effort, Speed: m.Speed}
	}
	for _, s := range d.MCPServers {
		def.MCPServers = append(def.MCPServers, MCPServer{Name: s.Name, URL: s.URL})
	}
	for _, t := range d.Tools {
		tool := Tool{Type: t.Type, MCPServerName: t.MCPServerName}
		if dc := t.DefaultConfig; dc != nil {
			tool.DefaultConfig = &ToolDefaults{Enabled: copyBool(dc.Enabled), PermissionPolicy: copyPolicy(dc.PermissionPolicy)}
		}
		for _, c := range t.Configs {
			tool.Configs = append(tool.Configs, ToolConfig{Name: c.Name, Enabled: copyBool(c.Enabled),
				PermissionPolicy: copyPolicy(c.PermissionPolicy), AllowedDomains: slices.Clone(c.AllowedDomains),
				BlockedDomains: slices.Clone(c.BlockedDomains)})
		}
		def.Tools = append(def.Tools, tool)
	}
	return def
}

func copyBool(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

func copyPolicy(p *v1alpha1.PermissionPolicy) *PermissionPolicy {
	if p == nil {
		return nil
	}
	return &PermissionPolicy{Type: p.Type}
}

// defining reports whether the loop acts on the workspace: a takeover has begun, and its lead has not ended.
func (m *Manager) defining() bool { return m.def != nil && m.def.ctx.Err() == nil }

// define makes the agent of each defined agent of sel that is served and has none, as the package's lifecycle says, and
// serves each on its agent's ID: one that has no agent yet is left out of sel's served agents, and its verdict stays
// accepted. objs are the cache's objects, read for the sweep. Updates wait for updateAgents, after the pass applies sel.
func (m *Manager) define(sel *selection, objs []*unstructured.Unstructured) {
	d, now := m.def, m.opts.Timings.Now()
	d.fresh = false
	live := definingTags(objs)
	for tag := range d.defining {
		if !live[tag] {
			d.sweepNow = true
		}
	}
	d.defining = live
	ready := m.ready(now)
	for _, key := range slices.Sorted(maps.Keys(sel.served)) {
		a := sel.served[key]
		if a.Definition == nil {
			continue
		}
		if _, ok := d.index[a.Definition.Owner]; ready && !ok {
			m.write(a, now)
		}
		if wa, ok := d.index[a.Definition.Owner]; ok {
			a.AgentID = wa.ID
			sel.served[key] = a
			continue
		}
		delete(sel.served, key)
	}
}

// updateAgents writes, after the pass has applied sel, the first defined agent of sel, by key, that is served on an
// agent and whose update is due: one update per pass, so that the loop applies each change that comes between two.
// It reports whether it wrote one.
func (m *Manager) updateAgents(sel selection) bool {
	d, now := m.def, m.opts.Timings.Now()
	if !d.listed {
		return false
	}
	for _, key := range slices.Sorted(maps.Keys(sel.served)) {
		a := sel.served[key]
		if a.Definition == nil || d.ctx.Err() != nil {
			continue
		}
		if _, ok := d.index[a.Definition.Owner]; ok && m.write(a, now) {
			return true
		}
	}
	return false
}

// definingTags are the owner tags of the objects of objs that define an agent, whatever else their spec holds, and
// whether or not they are accepted: an object refused by the allowlist or the cap keeps its agent.
func definingTags(objs []*unstructured.Unstructured) map[string]bool {
	out := map[string]bool{}
	for _, obj := range objs {
		if agent, ok, _ := unstructured.NestedFieldNoCopy(obj.Object, "spec", "agent"); ok && agent != nil {
			out[tagOf(obj.GetNamespace(), obj.GetName(), obj.GetUID())] = true
		}
	}
	return out
}

// ready reports whether the leader knows its install and has listed the workspace in this lead: it reads the CRD, and
// lists, when it has not yet and a try is due.
func (m *Manager) ready(now time.Time) bool {
	d := m.def
	if d.listed {
		return true
	}
	if now.Before(d.retryAt) {
		return false
	}
	if d.install == "" {
		uid, err := crdUID(d.ctx, m.opts.Client)
		if err == nil && uid == "" {
			err = errors.New("the CRD has no uid")
		}
		if err != nil {
			m.failedList(now, "read the ClaudeManagedAgent CRD for the install's ID; no agent definition is written until it is read", err)
			return false
		}
		d.install = uid
	}
	if err := m.refresh(now); err != nil {
		m.failedList(now, "list the workspace's agents; no agent definition is written until a listing succeeds", err)
		return false
	}
	return true
}

// failedList records a failed listing, or read of the CRD, and when to try again.
func (m *Manager) failedList(now time.Time, what string, err error) {
	d := m.def
	d.tries++
	d.retryAt = now.Add(doubling(writeBackoff, writeBackoffCap, d.tries))
	m.log.Warn(what, "retry", d.retryAt.Sub(now), "error", err)
}

// refresh lists the workspace at now, and indexes its install's agents by owner: an owner keeps the agent it is served
// on, or takes the newest when it has none. An agent of the index that two listings at least SweepGap apart did not
// list is dropped, with its owner's writes, so that the owner gets a new agent. It counts the agents tagged with an
// owner and another install.
func (m *Manager) refresh(now time.Time) error {
	d := m.def
	ctx, cancel := context.WithTimeout(d.ctx, workspaceTimeout)
	defer cancel()
	list, err := m.opts.Workspace.List(ctx)
	if err != nil {
		return err
	}
	d.listed, d.fresh, d.tries, d.retryAt = true, true, 0, time.Time{}
	ours, byOwner, foreign := map[string]WorkspaceAgent{}, map[string][]WorkspaceAgent{}, 0
	for _, wa := range list {
		switch {
		case wa.Install == d.install && wa.Owner != "":
			ours[wa.ID] = wa
			byOwner[wa.Owner] = append(byOwner[wa.Owner], wa)
		case wa.Owner != "":
			foreign++
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(d.index)) {
		wa := d.index[owner]
		if _, ok := ours[wa.ID]; ok {
			delete(d.missing, wa.ID)
			continue
		}
		first, ok := d.missing[wa.ID]
		if !ok {
			d.missing[wa.ID] = now
			continue
		}
		if now.Sub(first) < m.opts.Timings.SweepGap {
			continue
		}
		m.log.Warn("the workspace no longer lists an agent the add-on made; it makes another", "owner", owner, "id", wa.ID)
		delete(d.index, owner)
		delete(d.keys, owner)
		delete(d.missing, wa.ID)
		delete(d.candidates, wa.ID)
	}
	for owner, was := range byOwner {
		if _, ok := d.index[owner]; ok {
			continue
		}
		d.index[owner] = slices.MaxFunc(was, func(a, b WorkspaceAgent) int {
			return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.ID, b.ID))
		})
	}
	// An agent the index serves stays the index's, listed or not: a listing that lags a create, or skips an agent once,
	// must not make another.
	for _, wa := range d.index {
		ours[wa.ID] = wa
	}
	d.ours = ours
	if f := m.opts.Foreign; f != nil {
		f(foreign)
	}
	return nil
}

// write writes a's definition to the workspace when it is due: a create when a's owner has no agent, an update when
// a's generation is not the one written or Resync has passed since the last write, unless a failed write of the same
// generation waits. It reports whether it called the workspace.
func (m *Manager) write(a Agent, now time.Time) bool {
	d := m.def
	owner := a.Definition.Owner
	st := d.keys[owner]
	if st == nil {
		st = &written{}
		d.keys[owner] = st
	}
	wa, indexed := d.index[owner]
	if indexed && st.generation == a.Generation && now.Sub(st.at) < m.opts.Timings.Resync {
		return false
	}
	if st.tried == a.Generation && (st.held || now.Before(st.retryAt)) {
		return false
	}
	if st.tried != a.Generation {
		st.tried, st.failures, st.held = a.Generation, 0, false
	}
	def := *a.Definition
	def.Install = d.install
	op := WriteCreate
	ctx, cancel := context.WithTimeout(d.ctx, workspaceTimeout)
	var got WorkspaceAgent
	var err error
	if indexed {
		op = WriteUpdate
		got, err = m.opts.Workspace.Update(ctx, wa.ID, def)
	} else {
		got, err = m.opts.Workspace.Create(ctx, def)
	}
	cancel()
	var wsErr *WorkspaceError
	switch {
	case err == nil:
		d.index[owner], d.ours[got.ID] = got, got
		st.generation, st.at, st.failures, st.held, st.reason, st.message = a.Generation, now, 0, false, "", ""
		m.wrote(op, OutcomeOK)
		if !indexed {
			m.log.Info("made an agent in the workspace", "agent", a.Key(), "id", got.ID)
		}
	case indexed && errors.As(err, &wsErr) && wsErr.Status == http.StatusNotFound:
		// Deleted outside the add-on: the owner gets a new agent, in the next pass, which schedule makes due at once.
		m.wrote(op, OutcomeRefused)
		m.log.Warn("the workspace no longer holds an agent the add-on made; it makes another", "agent", a.Key(), "id", wa.ID)
		delete(d.index, owner)
		delete(d.ours, wa.ID)
		delete(d.candidates, wa.ID)
		delete(d.missing, wa.ID)
		st.tried = 0
	case errors.As(err, &wsErr):
		st.failures++
		st.retryAt = now.Add(doubling(writeBackoff, writeBackoffCap, st.failures))
		st.reason, st.message = ReasonWorkspaceError, retryingText
		outcome := OutcomeError
		if wsErr.Refused {
			outcome = OutcomeRefused
			st.reason, st.message = ReasonAgentRefused, fmt.Sprintf(refusedText, wsErr.Status)
			if errorType.MatchString(wsErr.Type) {
				st.message = fmt.Sprintf(refusedTypeText, wsErr.Status, wsErr.Type)
			}
		}
		m.wrote(op, outcome)
		if st.failures == 1 {
			m.log.Warn("an agent definition write failed; it is tried again with a growing wait, and this is said once until one succeeds",
				"agent", a.Key(), "op", op, "error", err)
		}
	default:
		st.held, st.reason, st.message = true, ReasonAgentRefused, cannotWriteText
		m.wrote(op, OutcomeError)
		m.log.Error("the add-on cannot write an agent definition; it is tried again once the object's generation changes",
			"agent", a.Key(), "op", op, "error", err)
	}
	return true
}

func (m *Manager) wrote(op, outcome string) {
	if f := m.opts.Wrote; f != nil {
		f(op, outcome)
	}
}

// sweep archives the agents of the install that two sweeps SweepGap apart found candidates (see the package's
// lifecycle), when a sweep is due. It never runs before the cache has synced, or without the install.
func (m *Manager) sweep() {
	d, now := m.def, m.opts.Timings.Now()
	if !d.listed || d.install == "" || m.watch == nil || !m.watch.synced() || !m.sweepDue(now) {
		return
	}
	if !d.fresh {
		if err := m.refresh(now); err != nil {
			m.failedList(now, "list the workspace's agents for a sweep", err)
			return
		}
	}
	d.sweepNow, d.sweptAt = false, now
	candidates := map[string]time.Time{}
	for _, id := range slices.Sorted(maps.Keys(d.ours)) {
		wa := d.ours[id]
		if chosen, ok := d.index[wa.Owner]; d.defining[wa.Owner] && ok && chosen.ID == id {
			continue
		}
		first, seen := d.candidates[id]
		if !seen {
			candidates[id] = now
			continue
		}
		if now.Sub(first) < m.opts.Timings.SweepGap {
			candidates[id] = first
			continue
		}
		if d.ctx.Err() != nil {
			return // the lead has ended: no archive, which is final, is sent for it
		}
		ctx, cancel := context.WithTimeout(d.ctx, workspaceTimeout)
		err := m.opts.Workspace.Archive(ctx, id)
		cancel()
		if err != nil {
			candidates[id] = first
			outcome := OutcomeError
			if wsErr := (*WorkspaceError)(nil); errors.As(err, &wsErr) && wsErr.Refused {
				outcome = OutcomeRefused
			}
			m.wrote(WriteArchive, outcome)
			m.log.Warn("archive an agent the add-on made that no object defines; it is tried at the next sweep", "id", id, "error", err)
			continue
		}
		m.wrote(WriteArchive, OutcomeOK)
		m.log.Info("archived an agent the add-on made that no object defines", "id", id, "owner", wa.Owner)
		delete(d.ours, id)
		if chosen, ok := d.index[wa.Owner]; ok && chosen.ID == id {
			delete(d.index, wa.Owner)
			delete(d.keys, wa.Owner)
		}
	}
	d.candidates = candidates
}

// sweepDue reports whether a sweep is due at now: none has run in this lead, an object that defined an agent is gone,
// Resync has passed since the last, or SweepGap since a candidate was first found, or an agent of the index first went
// unlisted; and no failed listing waits.
func (m *Manager) sweepDue(now time.Time) bool {
	d := m.def
	if now.Before(d.retryAt) {
		return false
	}
	return d.sweepNow || d.sweptAt.IsZero() || !now.Before(d.sweepAt(m.opts.Timings.Resync, m.opts.Timings.SweepGap))
}

// sweepAt is when the next sweep is due, once one has run: Resync after the last, or SweepGap after the first sighting
// of the oldest candidate, or of the oldest agent of the index that went unlisted, whichever comes first.
func (d *definer) sweepAt(resync, gap time.Duration) time.Time {
	at := d.sweptAt.Add(resync)
	for _, firsts := range []map[string]time.Time{d.candidates, d.missing} {
		for _, first := range firsts {
			if f := first.Add(gap); f.Before(at) {
				at = f
			}
		}
	}
	return at
}

// schedule records when the loop must pass again, for sel's defined agents and the sweep: the earliest of a listing
// due, a failed write's retry, a resync, and a sweep.
func (m *Manager) schedule(sel selection) {
	d, t := m.def, m.opts.Timings
	d.due = false
	at := func(when time.Time) {
		if !d.due || when.Before(d.next) {
			d.next, d.due = when, true
		}
	}
	if !d.listed {
		at(d.retryAt)
		return
	}
	for _, v := range sel.verdicts {
		if v.reason != "" || v.agent == nil || v.agent.Definition == nil {
			continue
		}
		st := d.keys[v.agent.Definition.Owner]
		_, indexed := d.index[v.agent.Definition.Owner]
		switch {
		case st == nil:
			at(time.Time{})
		case st.tried == v.generation && st.held:
		case st.tried == v.generation && st.failures > 0:
			at(st.retryAt)
		case indexed && st.generation == v.generation:
			at(st.at.Add(t.Resync))
		default:
			at(time.Time{})
		}
	}
	sweep := time.Time{}
	if !d.sweptAt.IsZero() && !d.sweepNow {
		sweep = d.sweepAt(t.Resync, t.SweepGap)
	}
	if sweep.Before(d.retryAt) {
		sweep = d.retryAt
	}
	at(sweep)
}

// definitionsDue reports whether the loop must pass for the definitions: a write, a listing or a sweep is due.
func (m *Manager) definitionsDue() bool {
	return m.defining() && m.def.due && !m.opts.Timings.Now().Before(m.def.next)
}

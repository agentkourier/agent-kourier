package adapter

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
)

// Restore loads each context's session from the store and reconciles it with the sessions the adapter made in CMA,
// which carry their context ID in their metadata. It lists the workspace's sessions once and groups them by owner: a
// ClaudeManagedAgent's session carries its owner (ownerMetadataKey); one without an owner is the legacy agent's when it
// runs the legacy agent in its environment, and otherwise none of this adapter's. Each owner the executor serves is
// reconciled with its own sessions alone, on its agent and environment:
//
//   - The stored session stays while CMA still lists it unarchived. CMA's other sessions for the context, which only a
//     crash between creating a session and storing it can leave, are archived.
//   - A context the store lacks, whose session CMA lists, adopts it (the one active last, when there are several; the
//     others are archived), and the store records it.
//   - A stored session that CMA no longer lists (archived, terminated, or on another agent or environment) is
//     forgotten, with the context's tasks: the context's next message starts a new session.
//   - A session the owner has on another agent or environment than the one it is served on is archived as superseded.
//
// The contexts of an owner the executor does not serve (a ClaudeManagedAgent removed while no leader ran) are archived
// and forgotten, with that owner's other listed sessions; a session that fails to archive keeps its context, for the
// upkeep to try again. The sessions of an owner with no stored context are left alone: another install's.
//
// A context the executor already has is left alone, and so is a session being let go of (one a turn of a removed or
// retired owner still holds, or an owner call or the upkeep is archiving): its holder archives it and forgets its
// context, and the restore neither adopts it nor archives it. The runtime calls it when this replica takes over as
// the leader, before it fails the turns a restart cut off and serves (runtime.Restorer); it fails, and stops the
// takeover, when the store or CMA cannot be read, or a change cannot be stored. It waits for any other owner call to return first, and
// reconciles the owners served when it runs, which the caller serves before it (RemoveOwner).
func (e *Executor) Restore(ctx context.Context) error {
	e.owners.Lock()
	defer e.owners.Unlock()
	return e.restore(ctx, nil)
}

// RestoreOwners reconciles the owners named, those of them the executor serves, as Restore does, and nothing else: the
// sessions and stored contexts of every other owner, served or not, are left as they are. It is the restore of an
// owner that the leader serves after its takeover, before any request reaches it, or of the owners it could name at
// the takeover. An unserved owner's contexts are let go of by a whole Restore, or by the upkeep once they are idle
// (ReleaseContext). It lists the workspace's sessions once, and fails as Restore does. It waits for any other owner
// call to return first.
func (e *Executor) RestoreOwners(ctx context.Context, owners ...string) error {
	e.owners.Lock()
	defer e.owners.Unlock()
	only := make(map[string]bool, len(owners))
	for _, owner := range owners {
		only[owner] = true
	}
	return e.restore(ctx, only)
}

// restore is Restore over the owners in only, or over every owner when only is nil: then the stored contexts of the
// owners not served are let go of too. The caller holds the owner lock.
func (e *Executor) restore(ctx context.Context, only map[string]bool) error {
	stored, err := e.Store.Sessions(ctx)
	if err != nil {
		return fmt.Errorf("read the stored sessions: %w", err)
	}
	infos, err := e.Sessions.AllSessions(ctx)
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}
	served := e.served()
	if only != nil {
		maps.DeleteFunc(served, func(owner string, _ Agent) bool { return !only[owner] })
	}
	leaving := e.leavingIDs()
	known := map[string][]store.Session{}
	for _, s := range stored {
		if (only == nil || only[s.Owner]) && !leaving[s.SessionID] {
			known[s.Owner] = append(known[s.Owner], s)
		}
	}
	listed := map[string][]SessionInfo{}
	var superseded []SessionInfo
	for _, info := range infos {
		if leaving[info.ID] {
			continue // its holder lets it go: a turn, an owner call or the upkeep
		}
		owner := info.Owner
		if owner == "" {
			legacy, ok := served[auth.Caller]
			if !ok || info.AgentID != legacy.AgentID || info.EnvironmentID != legacy.EnvironmentID {
				continue // another install's, or an earlier release's of an agent this one does not run
			}
			owner = auth.Caller
		}
		if only != nil && !only[owner] {
			continue
		}
		if agent, ok := served[owner]; ok && (info.AgentID != agent.AgentID || info.EnvironmentID != agent.EnvironmentID) {
			superseded = append(superseded, info)
			continue
		}
		listed[owner] = append(listed[owner], info)
	}
	now := e.clock()
	var total restoreCount
	for owner := range served {
		n, err := e.restoreOwner(ctx, owner, known[owner], listed[owner], now)
		if err != nil {
			return err
		}
		total.add(n)
	}
	for owner, contexts := range known {
		if _, ok := served[owner]; ok || only != nil {
			continue
		}
		n, err := e.restoreUnserved(ctx, owner, contexts, listed[owner], now)
		if err != nil {
			return err
		}
		total.removed += n
	}
	for _, info := range superseded {
		e.archive(ctx, info.Owner, info.ID, ArchiveSuperseded)
	}
	e.logger().Info("restored sessions", "agents", len(served), "contexts", total.contexts, "adopted", total.adopted,
		"forgotten", total.forgotten, "superseded", total.superseded+len(superseded), "removed", total.removed)
	return nil
}

// leavingIDs are the sessions being let go of now (e.leaving), which a restore leaves to their holders: it neither
// adopts nor archives them, and keeps or forgets none of their contexts.
func (e *Executor) leavingIDs() map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]bool, len(e.leaving))
	for id := range e.leaving {
		out[id] = true
	}
	return out
}

// restoreCount is what a restore did.
type restoreCount struct{ contexts, adopted, forgotten, superseded, removed int }

func (c *restoreCount) add(o restoreCount) {
	c.contexts += o.contexts
	c.adopted += o.adopted
	c.forgotten += o.forgotten
	c.superseded += o.superseded
	c.removed += o.removed
}

// restoreOwner reconciles a served owner's stored sessions, known, with the sessions CMA lists for it on its agent and
// environment, listed (Restore).
func (e *Executor) restoreOwner(ctx context.Context, owner string, known []store.Session, listed []SessionInfo, now time.Time) (restoreCount, error) {
	byContext := map[string][]SessionInfo{}
	for _, info := range listed {
		byContext[info.ContextID] = append(byContext[info.ContextID], info)
	}
	stored := map[string]store.Session{}
	for _, s := range known {
		stored[s.ContextID] = s
	}
	keep := map[string]store.Session{}
	adopted := map[string]bool{}
	var superseded []string
	for contextID, list := range byContext {
		chosen := -1
		if s, ok := stored[contextID]; ok {
			for i, info := range list {
				if info.ID == s.SessionID {
					chosen = i
				}
			}
		}
		if chosen < 0 {
			adopted[contextID] = true
			chosen = 0
			for i, info := range list {
				if info.LastActive.After(list[chosen].LastActive) {
					chosen = i
				}
			}
		}
		for i, info := range list {
			if i != chosen {
				superseded = append(superseded, info.ID)
			}
		}
		last := list[chosen].LastActive
		if s, ok := stored[contextID]; ok && !adopted[contextID] {
			last = s.LastActive
		}
		if last.IsZero() { // no activity time: the idle clock starts now rather than archiving at once
			last = now
		}
		keep[contextID] = store.Session{Owner: owner, ContextID: contextID, SessionID: list[chosen].ID, LastActive: last}
	}

	e.mu.Lock()
	if e.sessions == nil {
		e.sessions = map[sessionKey]*contextSession{}
	}
	var add []store.Session
	for contextID, s := range keep {
		key := sessionKey{owner, contextID}
		if _, ok := e.sessions[key]; !ok {
			e.sessions[key] = &contextSession{id: s.SessionID, lastActive: s.LastActive}
			add = append(add, s)
		}
	}
	e.mu.Unlock()

	n := restoreCount{contexts: len(add), superseded: len(superseded)}
	for _, s := range add {
		if !adopted[s.ContextID] {
			continue
		}
		if err := e.Store.PutSession(ctx, s); err != nil {
			return n, fmt.Errorf("store an adopted session: %w", err)
		}
		n.adopted++
	}
	for contextID, s := range stored {
		if _, ok := keep[contextID]; ok {
			continue
		}
		e.logger().Info("forgetting a context whose session CMA no longer lists", "agent", agentLabel(owner), "context", contextID,
			"session", s.SessionID)
		if err := e.Store.ForgetSession(ctx, owner, contextID, s.SessionID, now); err != nil {
			return n, fmt.Errorf("forget context %s: %w", contextID, err)
		}
		e.Metrics.SessionArchived(owner, ArchiveGone)
		n.forgotten++
	}
	for _, id := range superseded {
		e.archive(ctx, owner, id, ArchiveSuperseded)
	}
	return n, nil
}

// restoreUnserved archives the sessions of an owner the executor does not serve, the stored ones and the listed ones,
// and forgets each stored context whose session it archived. It returns how many it archived. A session that fails to
// archive is logged, and keeps its context for the upkeep to release; a forget that fails stops it.
func (e *Executor) restoreUnserved(ctx context.Context, owner string, known []store.Session, listed []SessionInfo, now time.Time) (int, error) {
	archived := map[string]bool{}
	for _, s := range known {
		if !archived[s.SessionID] && !e.archive(ctx, owner, s.SessionID, ArchiveRemoved) {
			continue
		}
		archived[s.SessionID] = true
		if err := e.Store.ForgetSession(ctx, owner, s.ContextID, s.SessionID, now); err != nil {
			return len(archived), fmt.Errorf("forget context %s of agent %s: %w", s.ContextID, agentLabel(owner), err)
		}
	}
	for _, info := range listed {
		if !archived[info.ID] && e.archive(ctx, owner, info.ID, ArchiveRemoved) {
			archived[info.ID] = true
		}
	}
	return len(archived), nil
}

// archive archives an owner's session and counts it under reason, or logs why it could not, and reports whether it
// did.
func (e *Executor) archive(ctx context.Context, owner, session string, reason ArchiveReason) bool {
	if err := e.Sessions.Archive(ctx, session); err != nil {
		e.logger().Warn("archive a "+string(reason)+" session", "agent", agentLabel(owner), "session", session, "error", err)
		return false
	}
	e.Metrics.SessionArchived(owner, reason)
	return true
}

// letGo archives the session of an owner's context that left the map when a turn of it ended, or its creation did, and
// forgets the context once it has, without its tasks: a2a-go may still be writing the task of the turn that just
// ended, which keeps it until TASK_RETENTION. The tasks the context paused before the session was let go of went at the
// owner call (forgetPaused); the ended turn's own task, if it paused, is Cleanup's. A session that fails to archive
// keeps its context in the store: a removed owner's for the upkeep or the next restore to release, a retired owner's
// until the context's next turn records its new session (the next restore archives the old one as superseded).
func (e *Executor) letGo(ctx context.Context, key sessionKey, session string, reason ArchiveReason) {
	if !e.archive(ctx, key.owner, session, reason) {
		return
	}
	if err := e.Store.ForgetSession(ctx, key.owner, key.contextID, session, time.Unix(0, 0)); err != nil {
		e.logger().Warn("forget the context of an archived session", "agent", agentLabel(key.owner), "context", key.contextID,
			"session", session, "error", err)
	}
}

// forget forgets an owner's context whose session ref an owner call archived, and the context's tasks last written
// before cutoff. While a turn still runs in the context, on a session let go of earlier, the tasks stay until
// TASK_RETENTION, for that turn, whose next write would otherwise find no task; forgetPaused took those paused on a
// question.
func (e *Executor) forget(ctx context.Context, owner, contextID, ref string, turnRuns bool, cutoff time.Time) error {
	if turnRuns {
		cutoff = time.Unix(0, 0)
	}
	if err := e.Store.ForgetSession(ctx, owner, contextID, ref, cutoff); err != nil {
		return fmt.Errorf("forget context %s: %w", contextID, err)
	}
	return nil
}

// forgetPaused forgets, at an owner call that lets go of every session of owner, the owner's tasks paused on a question
// before cutoff, whichever session they paused in, but those in keep: the answers that already run in their sessions,
// whose turns end there. A turn that pauses in a session the call lets go of, before or after cutoff, has its task
// forgotten by Cleanup (letGoExecutions). An answer that has no session yet finds none, and fails its task, or finds it
// forgotten (errPausedSessionGone). The context's next turn runs in a new session, which has no call for an answer to
// decide, so an answer must find no task.
func (e *Executor) forgetPaused(ctx context.Context, owner string, cutoff time.Time, keep []a2a.TaskID) error {
	return e.Store.ForgetPausedBefore(ctx, owner, cutoff, keep...)
}

// unleave ends the leaving records an owner call made for the idle sessions it archives, once each archive has
// returned. No turn can join such a session, out of the map, and no other owner call can mark it while this one runs.
func (e *Executor) unleave(sessions map[string]*contextSession) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, cs := range sessions {
		if cs != nil {
			delete(e.leaving, cs.id)
		}
	}
}

// Interrupted sends user.interrupt to the session of each context whose task the runtime's settlement failed, so that
// a session the cut-off turn left running stops (runtime.Interrupter), and counts each task under its owner's turns as
// interrupted. It is best effort: a failure is logged, and the takeover goes on.
func (e *Executor) Interrupted(ctx context.Context, settled kitstore.Settlement) {
	contexts := map[sessionKey]bool{}
	note := func(info a2a.TaskInfo) {
		owner := settled.Owners[info.TaskID]
		if owner == "" {
			owner = auth.Caller // a task stored before the store named its owner
		}
		contexts[sessionKey{owner, info.ContextID}] = true
		e.Metrics.Turn(owner, telemetry.TurnInterrupted)
	}
	for _, task := range settled.Failed {
		note(a2a.TaskInfo{TaskID: task.ID, ContextID: task.ContextID})
	}
	for _, info := range settled.Unreadable {
		note(info)
	}
	for key := range contexts {
		e.mu.Lock()
		cs, ok := e.sessions[key]
		e.mu.Unlock()
		if !ok {
			continue
		}
		if err := e.Sessions.Send(ctx, cs.id, Outbound{Interrupt: true}); err != nil {
			e.logger().Warn("interrupt the session of an interrupted task", "context", key.contextID, "session", cs.id, "error", err)
		}
	}
}

// ReleaseContext archives the session of a context the runtime's upkeep found idle past SESSION_IDLE_TTL, with no task
// running (runtime.ContextReleaser); the upkeep then forgets the context with its tasks from before. The session is the
// stored one, c.Ref, or, for a context whose session the store missed (a failed PutSession), the one in the map. A
// context with no session has nothing to archive, and is forgotten. The context of an owner the executor does not serve
// (one whose removal failed to archive it) is released the same way, through the workspace's client, and its archive
// counted as removed.
//
// The listing can be stale by the time the release runs, so the decision is taken again under e.mu: a context whose
// session is being created, whose session in the map a turn holds, or whose session to archive a turn started or ended
// in after the activity the listing read (c.LastActive) is refused with runtime.ErrContextBusy. The last of these has
// its activity written to the store again, in case the turn's own write of it failed. A stored session that is not the
// map's is not archived: the map's is recorded in the store instead, for the next sweep to judge by its own activity
// (which TouchSession could not store under the other session), and the release fails. A session that fails to archive
// goes back in the map for the next sweep, unless the context has started a new one, which the store keeps, or the
// owner was removed, served again or retired while it archived: then the store keeps the context, recorded with the
// session if the store missed it. While it archives the session is recorded as leaving, so that a removal leaves it to
// the release, which counts it removed.
func (e *Executor) ReleaseContext(ctx context.Context, c kitstore.Context) error {
	key := sessionKey{c.Owner, c.ContextID}
	e.mu.Lock()
	if _, creating := e.creating[key]; creating {
		e.mu.Unlock()
		return fmt.Errorf("context %s: a session is being created: %w", c.ContextID, runtime.ErrContextBusy)
	}
	entry := e.agents[c.Owner]
	var generation int
	if entry != nil {
		generation = entry.generation
	}
	cs, mapped := e.sessions[key]
	if mapped && cs.turns > 0 {
		e.mu.Unlock()
		return fmt.Errorf("context %s: a turn runs in session %s: %w", c.ContextID, cs.id, runtime.ErrContextBusy)
	}
	id := c.Ref
	if id == "" && mapped {
		id = cs.id
	}
	if _, leaving := e.leaving[id]; leaving && id != "" {
		e.mu.Unlock()
		return fmt.Errorf("context %s: session %s is being let go of: %w", c.ContextID, id, runtime.ErrContextBusy)
	}
	if mapped && cs.id == id && cs.lastActive.After(c.LastActive) {
		at := cs.lastActive
		e.mu.Unlock()
		// The activity is written again: a write of it that failed would leave the store behind the map, and every
		// sweep refused, for good. A row that names no session (its PutSession failed) is given the map's.
		var err error
		if c.Ref == "" {
			err = e.Store.PutSession(ctx, store.Session{Owner: c.Owner, ContextID: c.ContextID, SessionID: id, LastActive: at})
		} else {
			err = e.Store.TouchSession(ctx, c.Owner, c.ContextID, id, at)
		}
		if err != nil {
			// Not busy, so that the upkeep logs it at WARN: the store is failing.
			return fmt.Errorf("context %s: session %s was active since the listing: store its activity: %w", c.ContextID, id, err)
		}
		return fmt.Errorf("context %s: session %s was active since the listing: %w", c.ContextID, id, runtime.ErrContextBusy)
	}
	if mapped && cs.id != id {
		s := store.Session{Owner: c.Owner, ContextID: c.ContextID, SessionID: cs.id, LastActive: cs.lastActive}
		e.mu.Unlock()
		if err := e.Store.PutSession(ctx, s); err != nil {
			return fmt.Errorf("context %s: the store names session %s, not %s: record it: %w", c.ContextID, id, s.SessionID, err)
		}
		return fmt.Errorf("context %s: the store named session %s, not %s, and now names %s", c.ContextID, id, s.SessionID, s.SessionID)
	}
	if id == "" {
		if mapped {
			delete(e.sessions, key)
		}
		e.mu.Unlock()
		return nil
	}
	if mapped {
		delete(e.sessions, key)
	} else {
		cs = &contextSession{id: id}
	}
	// Recorded while it archives, so that a removal leaves the session to this release.
	e.leave(key, cs)
	e.mu.Unlock()
	err := e.Sessions.Archive(ctx, id)
	e.mu.Lock()
	delete(e.leaving, id)
	// The owner, as the release found it: not removed, served again, nor retired since.
	same := entry != nil && e.agents[c.Owner] == entry && entry.generation == generation
	put := false
	if _, started := e.sessions[key]; err != nil && mapped && !started {
		if same {
			e.sessions[key] = cs
		} else {
			// The store named no session, and no turn has started a new one that the store names instead.
			put = c.Ref == ""
		}
	}
	reason := ArchiveIdle
	if e.agents[c.Owner] == nil || e.agents[c.Owner] != entry {
		reason = ArchiveRemoved
	}
	e.mu.Unlock()
	if err != nil {
		if put {
			// Recorded, so that the upkeep finds the session of an owner it was let go of for, which the map no
			// longer holds.
			s := store.Session{Owner: c.Owner, ContextID: c.ContextID, SessionID: id, LastActive: cs.lastActive}
			if perr := e.Store.PutSession(ctx, s); perr != nil {
				err = errors.Join(err, fmt.Errorf("record the session: %w", perr))
			}
		}
		return fmt.Errorf("archive session %s: %w", id, err)
	}
	e.logger().Info("archived an idle session", "agent", agentLabel(c.Owner), "session", id, "context", c.ContextID, "idle_ttl", e.IdleTTL)
	e.Metrics.SessionArchived(c.Owner, reason)
	return nil
}

// RemoveOwner stops serving owner, on the leader, and lets go of everything the owner has: from now on no request of it
// creates a session (AdmitMessage, and a turn already past it, find no owner), each turn of it running here ends failed
// with fixed text, and each of its sessions is archived and its context forgotten with its tasks. The owner's tasks
// paused on a question are forgotten at once, whatever becomes of their sessions, so that an answer to one finds no
// task, but those whose answers already run in their sessions; a turn that pauses in a session the removal lets go of
// has its task forgotten once a2a-go has stored the pause. A session a turn still holds, one a retirement or an earlier
// removal let go of too, is archived when that turn ends, and its context forgotten, keeping the turn's task until
// TASK_RETENTION; a context whose session is being created, when the creation ends; a session the upkeep is releasing,
// by that release. Every stored context of the owner is released, those with no session too. The tasks forgotten are
// those last written before the removal; in a context a turn still runs in, only those paused on a question, and the
// others stay until TASK_RETENTION. Other owners are untouched. A session that fails to archive keeps its context in
// the store, recorded there if the store missed it, for the upkeep (ReleaseContext) or the next restore to archive; the
// error names how many failed. An error reading or writing the store is returned too. While it archives a session, the
// upkeep's release of the session's context is refused as busy.
//
// ServeOwner, RemoveOwner, RetireOwner and Restore never overlap: each holds the executor's owner lock while it runs,
// so a call made during another waits for it to return. Turns, Cancel and the upkeep run alongside them. The order of
// the calls is the caller's: Restore reconciles the owners served when it runs, so the caller serves them first.
func (e *Executor) RemoveOwner(ctx context.Context, owner string) error {
	e.owners.Lock()
	defer e.owners.Unlock()
	e.mu.Lock()
	// The tasks forgotten are those written before now: the owner is served no more, and runs no new turn.
	cutoff := e.clock()
	keep := e.letGoExecutions(owner)
	delete(e.agents, owner)
	for _, turn := range e.running {
		if turn.owner == owner {
			turn.stop()
		}
	}
	held := map[string]bool{}              // sessions a turn holds, or the upkeep releases: that turn, or release, lets them go
	running := map[string]bool{}           // context IDs a turn runs in: their tasks stay until TASK_RETENTION
	creating := map[string]bool{}          // context IDs whose session is being created: the creation lets it go
	mapped := map[string]*contextSession{} // the map's other sessions of the owner, taken out of it
	for id, l := range e.leaving {
		if l.key.owner == owner {
			l.cs.removed = true
			held[id] = true
			if l.cs.turns > 0 {
				running[l.key.contextID] = true
			}
		}
	}
	for key, cs := range e.sessions {
		if key.owner != owner {
			continue
		}
		delete(e.sessions, key)
		e.leave(key, cs)
		if cs.turns > 0 {
			cs.removed = true
			held[cs.id] = true
			running[key.contextID] = true
			continue
		}
		mapped[key.contextID] = cs
	}
	for key := range e.creating {
		if key.owner == owner {
			creating[key.contextID] = true
		}
	}
	e.mu.Unlock()
	var errs []error
	if err := e.forgetPaused(ctx, owner, cutoff, keep); err != nil {
		errs = append(errs, err)
	}
	contexts, err := e.Store.Contexts(ctx)
	if err != nil {
		e.unleave(mapped)
		errs = append(errs, fmt.Errorf("read the stored contexts: %w", err))
		return fmt.Errorf("remove agent %s: %w", agentLabel(owner), errors.Join(errs...))
	}
	refs := map[string]string{} // context ID -> its stored session, or "" for none
	for _, c := range contexts {
		if c.Owner == owner && !creating[c.ContextID] && !held[c.Ref] {
			refs[c.ContextID] = c.Ref
		}
	}
	// The session to archive is the map's, where the map had one: a stored one that differs was let go of already
	// (ReleaseContext).
	release := map[string]string{}
	for contextID, ref := range refs {
		release[contextID] = ref
	}
	for contextID, cs := range mapped {
		release[contextID] = cs.id
	}
	// A stored session the map did not have is recorded as leaving too, unless the upkeep has started to release it.
	e.mu.Lock()
	for contextID, session := range release {
		if _, ok := mapped[contextID]; ok || session == "" {
			continue
		}
		if _, releasing := e.leaving[session]; releasing {
			delete(release, contextID)
			held[session] = true
			continue
		}
		cs := &contextSession{id: session}
		e.leave(sessionKey{owner, contextID}, cs)
		mapped[contextID] = cs
	}
	e.mu.Unlock()
	archived, failed := 0, 0
	for contextID, session := range release {
		ref, stored := refs[contextID]
		if session != "" {
			ok := e.archive(ctx, owner, session, ArchiveRemoved)
			e.unleave(map[string]*contextSession{contextID: mapped[contextID]})
			if !ok {
				failed++
				if ref != session {
					// Recorded, so that the upkeep finds the session to archive.
					s := store.Session{Owner: owner, ContextID: contextID, SessionID: session, LastActive: mapped[contextID].lastActive}
					if err := e.Store.PutSession(ctx, s); err != nil {
						errs = append(errs, fmt.Errorf("record context %s's session: %w", contextID, err))
					}
				}
				continue
			}
			archived++
		}
		if stored {
			if err := e.forget(ctx, owner, contextID, ref, running[contextID], cutoff); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if failed > 0 {
		errs = append(errs, fmt.Errorf("%d sessions failed to archive, and keep their contexts for the upkeep", failed))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("remove agent %s: %w", agentLabel(owner), err)
	}
	e.logger().Info("removed an agent", "agent", agentLabel(owner), "archived", archived, "held", len(held), "creating", len(creating))
	return nil
}

// ErrOwnerBusy is what PurgeOwner fails with while a session of the owner is still held: a turn of it runs, its
// creation, or the upkeep's release of it. The holder lets the session go; the caller tries again later.
var ErrOwnerBusy = errors.New("a session of the agent is still being let go of")

// PurgeOwner archives every session CMA lists for owner, and forgets each of the owner's stored contexts with its
// tasks, those paused on a question included; a context whose stored session CMA no longer lists (archived, or gone)
// is forgotten without an archive, and counted as gone, as the restore of a served owner does. It is for an owner the
// executor does not serve, before it is served again: a ClaudeManagedAgent removed and then accepted again with the
// same uid (the allowlist allowed it again, or its spec turned valid again) adopts none of the sessions its removal may
// have left (a session that failed to archive, or one a turn held). It fails, and archives nothing, when the owner is served or a
// session of it is held (ErrOwnerBusy); it fails too when a session fails to archive, which keeps its context, and when
// the store or CMA cannot be read or written. It holds the owner lock, as RemoveOwner does; while it archives a
// session, the upkeep's release of the session's context is refused as busy.
func (e *Executor) PurgeOwner(ctx context.Context, owner string) error {
	e.owners.Lock()
	defer e.owners.Unlock()
	cutoff := e.clock()
	contexts, err := e.Store.Contexts(ctx)
	if err != nil {
		return fmt.Errorf("purge agent %s: read the stored contexts: %w", agentLabel(owner), err)
	}
	infos, err := e.Sessions.AllSessions(ctx)
	if err != nil {
		return fmt.Errorf("purge agent %s: list sessions: %w", agentLabel(owner), err)
	}
	archive := map[string]*contextSession{} // the owner's listed sessions, by ID, each recorded while it archives
	keys := map[string]sessionKey{}
	for _, info := range infos {
		if info.Owner == owner {
			archive[info.ID], keys[info.ID] = &contextSession{id: info.ID}, sessionKey{owner, info.ContextID}
		}
	}
	e.mu.Lock()
	if busy := e.ownerBusy(owner); busy != nil {
		e.mu.Unlock()
		return fmt.Errorf("purge agent %s: %w", agentLabel(owner), busy)
	}
	for id, cs := range archive {
		e.leave(keys[id], cs)
	}
	e.mu.Unlock()
	var errs []error
	if err := e.forgetPaused(ctx, owner, cutoff, nil); err != nil {
		errs = append(errs, err)
	}
	archived, failed := map[string]bool{}, 0
	for id, cs := range archive {
		archived[id] = e.archive(ctx, owner, id, ArchiveRemoved)
		e.unleave(map[string]*contextSession{id: cs})
		if !archived[id] {
			failed++
		}
	}
	forgotten := 0
	for _, c := range contexts {
		if c.Owner != owner {
			continue
		}
		_, listed := archive[c.Ref]
		if listed && !archived[c.Ref] {
			continue // kept, for a later purge or the upkeep
		}
		if err := e.forget(ctx, owner, c.ContextID, c.Ref, false, cutoff); err != nil {
			errs = append(errs, err)
			continue
		}
		if c.Ref != "" && !listed {
			e.Metrics.SessionArchived(owner, ArchiveGone)
		}
		forgotten++
	}
	if failed > 0 {
		errs = append(errs, fmt.Errorf("%d sessions failed to archive", failed))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("purge agent %s: %w", agentLabel(owner), err)
	}
	e.logger().Info("let go of what a removed agent left before it is served again", "agent", agentLabel(owner),
		"archived", len(archive), "contexts", forgotten)
	return nil
}

// ownerBusy is why owner cannot be purged now, or nil: it is served, or a session of it is held (in the map, being
// created, or being let go of). The caller holds e.mu.
func (e *Executor) ownerBusy(owner string) error {
	if _, ok := e.agents[owner]; ok {
		return errors.New("the agent is served")
	}
	for _, l := range e.leaving {
		if l.key.owner == owner {
			return fmt.Errorf("session %s: %w", l.cs.id, ErrOwnerBusy)
		}
	}
	for key, cs := range e.sessions {
		if key.owner == owner {
			return fmt.Errorf("session %s: %w", cs.id, ErrOwnerBusy)
		}
	}
	for key := range e.creating {
		if key.owner == owner {
			return fmt.Errorf("context %s: a session is being created: %w", key.contextID, ErrOwnerBusy)
		}
	}
	return nil
}

// RetireOwner serves owner, on the leader, on agent, whose agent or environment differs from the one it ran on, and
// lets go of its sessions on the old one: each session no turn holds is archived at once, and its context forgotten
// with its tasks; each session a turn holds is archived when its last turn ends, keeping the task that turn ran, unless
// it paused on a question. The owner's tasks paused on a question are forgotten at once, whatever becomes of their
// sessions, so that an answer to one finds no task, but those whose answers already run in their sessions; a turn that
// pauses in a session the retirement lets go of has its task forgotten once a2a-go has stored the pause. The context's
// next turn then starts a new session on agent, under the same A2A context ID, and so does a turn that starts while the
// old session's turns still run. A session that fails to archive is logged, and its context's next turn starts a new
// session all the same; the next restore archives the old one as superseded. The tasks forgotten are those last written
// before the retirement; in a context a turn still runs in, only those paused on a question, and the others stay until
// TASK_RETENTION. A context that fails to be forgotten does not stop the others: the error names each. While it
// archives a session, the upkeep's release of the session's context is refused as busy. See RemoveOwner for how the
// owner calls are made.
func (e *Executor) RetireOwner(ctx context.Context, owner string, agent Agent) error {
	e.owners.Lock()
	defer e.owners.Unlock()
	e.mu.Lock()
	entry := e.agents[owner]
	if entry == nil {
		e.mu.Unlock()
		return fmt.Errorf("retire agent %s: %w", agentLabel(owner), ErrAgentNotServed)
	}
	// The tasks forgotten are those written before now: a turn that starts from here on runs in a new session.
	cutoff := e.clock()
	keep := e.letGoExecutions(owner)
	entry.agent = agent
	entry.generation++
	idle := map[sessionKey]*contextSession{}
	retiring := 0
	for key, cs := range e.sessions {
		if key.owner != owner {
			continue
		}
		delete(e.sessions, key)
		e.leave(key, cs)
		if cs.turns > 0 {
			cs.retired = true
			retiring++
			continue
		}
		idle[key] = cs
	}
	running := map[string]bool{} // context IDs a turn runs in, on a session let go of: their tasks stay
	for _, l := range e.leaving {
		if l.key.owner == owner && l.cs.turns > 0 {
			running[l.key.contextID] = true
		}
	}
	e.mu.Unlock()
	archived := 0
	var errs []error
	if err := e.forgetPaused(ctx, owner, cutoff, keep); err != nil {
		errs = append(errs, err)
	}
	for key, cs := range idle {
		ok := e.archive(ctx, owner, cs.id, ArchiveRetired)
		e.unleave(map[string]*contextSession{key.contextID: cs})
		if !ok {
			continue
		}
		archived++
		if err := e.forget(ctx, owner, key.contextID, cs.id, running[key.contextID], cutoff); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("retire agent %s: %w", agentLabel(owner), err)
	}
	e.logger().Info("retired an agent's sessions", "agent", agentLabel(owner), "archived", archived, "running", retiring)
	return nil
}

// ValidateMessage refuses, with a2a.ErrInvalidParams and before any turn (runtime.MessageValidator), a message the
// adapter cannot send to a session: a new message with a part other than text and data, or with no text, and an answer
// to a task paused on tool approvals that does not decide each of its calls once, in a tool_approval_response. Plain
// text never decides a call. Refused here, a new message is no turn and a paused task stays paused: Execute's error
// would count a failed turn, and fail the task, whose session would then wait on the calls for good.
func (e *Executor) ValidateMessage(_ context.Context, msg *a2a.Message, paused *a2a.Task) error {
	_, _, err := e.outbound(&a2asrv.ExecutorContext{Message: msg, StoredTask: paused})
	return err
}

// FailedOutcome names a failed turn whose status message carries a code (runtime.TurnClassifier): timeout with the
// limit timeout, a turn that ran past its time limit, is turnTimeLimitReached; timeout alone, a turn that waited too long
// for a sandbox tool's result or for the session to resume after a requires_action idle that came straight after it, is
// turnTimeout; budget, a turn whose session reached its budget, is turnBudgetReached. Any other failed turn is the
// runtime's failed.
func (e *Executor) FailedOutcome(status a2a.TaskStatus) telemetry.TurnOutcome {
	if status.Message == nil {
		return ""
	}
	md := status.Message.Metadata
	switch md[codeKey] {
	case codeTimeout:
		if md[limitKey] == limitTimeout {
			return turnTimeLimitReached
		}
		return turnTimeout
	case codeBudget:
		return turnBudgetReached
	}
	return ""
}

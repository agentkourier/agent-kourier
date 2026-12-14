package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
)

// HITLExtension is kagent's human-in-the-loop A2A extension. Agent Kourier's a2a dialect reads a pause marked with it
// as a structured question or tool approval, and answers with it.
const HITLExtension = "https://kagent.dev/extensions/hitl/v1"

// DefaultKeepalive is how long the adapter lets a turn go without an event before it sends a working update. Agent
// Kourier cuts a stream that is silent for 5 minutes, and a self-hosted sandbox can be silent longer than that while
// it moves a session to a new pod.
const DefaultKeepalive = 60 * time.Second

// abandonWait bounds how long a turn waits, after it lifts the budget of a session that may have left work at it
// (abandon), for the session to settle: to show it had nothing left, or to resume the work and stop at the turn's
// interrupt. Past it the turn fails, with abandonTimeoutText, and sends no message. No setting changes it. It covers a
// model request that the interrupt lets end, and stays well under the 5 minutes after which Agent Kourier cuts a
// silent stream: the turn sends no update while it waits.
const abandonWait = 60 * time.Second

// DefaultMaxRunningTurns is how many turns of one agent run at once when Executor.MaxRunningTurns is not set. A message
// that would start one more is answered busy (A2A -32004). Agent Kourier keeps a new message's turn queued and sends it
// again after a backoff; it does not send an answer to a paused task again, but reopens the pause and tells the thread
// that the agent was busy, so that the person answers again.
const DefaultMaxRunningTurns = 8

// ErrAgentNotServed is what a message, or a turn, of an owner the executor does not serve fails with: one that reached
// the executor after its agent was removed.
var ErrAgentNotServed = errors.New("the agent is not served")

// errPausedSessionGone is acquire's refusal of an answer to a paused task when the context's session is gone from the
// map: the task paused in a session that was let go of, and a new session has no call for the answer to decide.
// Execute then fails the task with pausedSessionGoneText.
var errPausedSessionGone = errors.New("the session the task paused in was let go of")

// Executor runs A2A tasks as turns of Managed Agents sessions, as the kit's runtime runs a backend (package runtime):
// the runtime counts and traces each Execute as a turn, replays a resent message, and keeps the tasks. Each agent it
// serves is a store owner, the caller its requests run as (ServeOwner): the legacy agent is auth.Caller. One A2A
// context of an owner is one session of the owner's agent, created on the context's first message with the context ID
// in its metadata. The context-to-session map is kept in Store, with a copy in memory, both by owner and context ID, so
// that two owners' contexts with one ID are two sessions. The runtime calls the executor's hooks: Restore when this
// replica takes over as the leader, to reconcile the map with CMA; Interrupted once it has failed the turns a restart
// cut off; ValidateMessage before a message's turn runs; AdmitMessage to bound each owner's running turns;
// ReleaseContext for each context idle past SESSION_IDLE_TTL; FailedOutcome to name a timed-out turn; Cleanup once a
// turn's last event is stored.
//
// The owner calls, ServeOwner, RemoveOwner, RetireOwner and Restore, never overlap: each holds the executor's owner
// lock for its whole run, and one made during another waits for it. Turns, Cancel and the upkeep run alongside them,
// and do not take that lock, so an owner call of one agent never holds up another agent's turns. The order of the
// calls is the caller's: Restore reconciles the owners served when it runs.
type Executor struct {
	// Sessions is the workspace's Managed Agents API, which streams, sends to and archives every owner's sessions, and
	// lists them all at a restore. Each owner's sessions are created by its own Creator (ServeOwner).
	Sessions Sessions
	// Store keeps each context's session across a restart. Required.
	Store Store
	// MaxRunningTurns is how many turns of one owner run at once; a message past it is answered busy. Zero is
	// DefaultMaxRunningTurns.
	MaxRunningTurns int
	// Keepalive is the silence after which a working update is sent. Zero is DefaultKeepalive.
	Keepalive time.Duration
	// IdleTTL is SESSION_IDLE_TTL, which the log line of an idle session's archive names. The runtime's upkeep decides
	// when a context is idle.
	IdleTTL time.Duration
	// ToolResultTimeout is how long a turn waits, with no session event, for the result of a tool call the session
	// runs in its sandbox (one the agent may run, or one a person approved), or for the session to resume after an
	// ignored requires_action idle naming only sandbox calls whose results already arrived. Past it the adapter
	// interrupts the session and fails the turn: a sandbox that cannot start sends nothing at all. A tool that runs
	// silently for longer is cut off the same way. Zero waits for ever.
	ToolResultTimeout time.Duration
	// Log receives what the adapter cannot tell the client. Nil is slog.Default().
	Log *slog.Logger
	// Metrics counts the sessions let go of, and each owner's turns. Nil records nothing. Wrap the Backend in Observe to
	// time and trace the calls to the API.
	Metrics *Metrics

	now func() time.Time // nil is time.Now
	// abandonBound bounds the wait of abandon; zero is abandonWait.
	abandonBound time.Duration
	// stopping reports the add-on's stop on a signal: once it returns an error, the add-on is stopping. Nil never stops.
	stopping func() error
	mu       sync.Mutex
	agents   map[string]*agentEntry         // the owners served, by owner
	sessions map[sessionKey]*contextSession // Store's map, plus the turns running here
	creating map[sessionKey]chan struct{}   // a session being created, closed once that is over
	running  map[a2a.TaskID]*runningTurn    // the turns running here, by task
	leaving  map[string]leavingSession      // sessions out of the map that a turn, an owner call or the upkeep lets go of, by ID
	// executions are the turns Execute started, by execution, until a2a-go cleans each up: a2a-go stores an
	// execution's last event after Execute has returned. They are keyed by the execution, not the task: a2a-go cleans
	// up a cancel of the task too, on an ExecutorContext of its own, and may do so before the execution's pause is
	// stored.
	executions map[*a2asrv.ExecutorContext]*runningTurn
	// owners is held for the whole of each owner call (ServeOwner, RemoveOwner, RetireOwner, Restore), so that no two
	// overlap. It is taken before mu, never while mu is held.
	owners sync.Mutex
}

// Agent is an owner's CMA agent: the agent and environment its sessions run, what creates them, and the limits of each
// of their turns.
type Agent struct {
	// AgentID and EnvironmentID name the agent and the environment. A restore keeps an owner's sessions only when they
	// run these: a session the owner has on another agent or environment is archived as superseded.
	AgentID, EnvironmentID string
	// Creator creates the owner's sessions, with its vaults.
	Creator Creator
	// Limits bound each turn of the owner's sessions: a turn reads them as it starts. A spend limit creates each new
	// session with a budget of that amount, and sets an existing one's to what it has consumed plus that amount before
	// each later turn, abandoning any work an earlier turn left at the budget (abandon), as a removed limit's removal
	// of the budget does; a time limit interrupts a turn that runs longer. The legacy agent has none.
	Limits agents.TurnLimits
}

// agentEntry is a served owner. A removed owner has none: a request of it that is already past the routing finds no
// entry, and runs nothing.
type agentEntry struct {
	agent Agent
	// generation counts the owner's retirements: a session created under an earlier one runs a retired agent.
	generation int
	// admitted counts the messages AdmitMessage let through whose turns have not been cleaned up.
	admitted int
}

// sessionKey names an owner's context.
type sessionKey struct{ owner, contextID string }

// contextSession is a context's session and its activity.
type contextSession struct {
	id         string
	lastActive time.Time // when a turn of it last started or ended, as TouchSession stored it
	turns      int       // turns running now; a session with one is never archived
	// budget is what the executor knows of the session's budget: unknown for a session it did not create, until a turn
	// reads it.
	budget budgetState
	// pending is what the executor knows of the work the session's last turn left: unknown for a session it did not
	// create, until a turn of it ends with the session settled.
	pending pendingState
	// removed and retired are set when the owner was removed, or its agent or environment changed, while a turn ran in
	// the session, or while CMA created it. Such a session is out of the map, so that no other turn joins it, even one
	// of the owner served again: the turns that hold it archive it when the last of them ends, and the context's next
	// turn starts a new one.
	removed, retired bool
	// untold is set on a session the executor created until a message has reached it: that message carries the limits
	// note (limitsNote). A session restored, or found in the store, is told already. Guarded by the executor's mu.
	untold bool
}

// budgetState is what the executor knows of a session's budget.
type budgetState int

const (
	budgetUnknown budgetState = iota // a session restored, or found in the store
	budgetNone                       // created without a budget, or its budget removed: it never takes one again
	budgetSet                        // created with a budget, or read with one
)

// pendingState is what the executor knows of the work a session's last turn left for CMA to resume. CMA resumes the
// work of a turn that reached the session's budget in the middle of it, between two model requests, by itself as soon
// as a raise lifts the cap, and it would lead the next turn's reply (abandon). The session-level idle of such a turn
// cannot tell it from one that reached the budget as it ended: both say budget_reached. The thread-level idle can: it
// says budget_reached for the first and end_turn for the second (seen live, 2026-12-10).
//
// Only a stop at the budget leaves work that a lift resumes. A turn that ended with retries_exhausted may leave work
// too, which the next message resumed before CMA took that message, the one time it was seen (2026-12-14), but it is
// marked pendingNone: abandon would wait for the session to run before the message is sent, and nothing is known to make
// it run then. The session seen ran once more by itself, 0.7 s after it had stopped, and then stayed idle for twelve
// hours, until a message came. So the next turn sends its message at once.
//
// The mark is kept in memory alone. A session restored after a restart has it unknown, and so does one whose last turn
// did not see the session settle; the next turn takes the safe path (abandon), which waits only when the session's
// spend shows it at its cap, and interrupts only work that resumes. Keeping the mark in the store would need a
// migration of both stores for that, and a restart that cut a turn off would lose its mark all the same.
type pendingState int

const (
	pendingUnknown pendingState = iota // restored, found in the store, or its last turn ended before the session settled
	pendingNone                        // created here, or its last turn here ended with nothing left for a lift to resume
	pendingWork                        // its last turn stopped at the budget in the middle of its work
)

// runningTurn is a turn running here.
type runningTurn struct {
	owner string
	// resume is set for an answer to a paused task, which only the session the task paused in can take (acquire).
	resume bool
	// canceled is set by Cancel before it interrupts the session.
	canceled atomic.Bool
	// abort is closed when the owner is removed: the turn ends failed.
	abort     chan struct{}
	abortOnce sync.Once
	// session is the session the turn holds, once acquire has given it one; Cancel interrupts it. Guarded by the
	// executor's mu.
	session *contextSession
	// letGo is set when the turn's session is let go of (an owner call, or a retirement during its creation): Cleanup
	// forgets the task if the turn paused it. Guarded by the executor's mu.
	letGo bool
	// limits are the owner's turn limits as acquire found them, and fresh is set when acquire created the turn's
	// session, with the budget the limits give. Written by acquire, under the executor's mu, before the turn reads them.
	limits agents.TurnLimits
	fresh  bool
}

func (r *runningTurn) stop() { r.abortOnce.Do(func() { close(r.abort) }) }

// hold records the session the turn was counted on, the owner's limits it runs under, and whether the session is new.
// The caller holds the executor's mu; a nil turn holds none.
func (r *runningTurn) hold(cs *contextSession, limits agents.TurnLimits, fresh bool) {
	if r != nil {
		r.session, r.limits, r.fresh = cs, limits, fresh
	}
}

// agentRemovedText is the status message of a turn its agent's removal ended. It is fixed, and names nothing the
// caller sent.
const agentRemovedText = "The agent was removed from the adapter, so the adapter ended this turn."

// pausedSessionGoneText is the status message of a task whose answer came after its session was let go of. It is
// fixed, and names nothing the caller sent.
const pausedSessionGoneText = "The agent's session for this task has ended, so the adapter could not take the answer."

// attrAgent is the turn span's attribute that names its agent (agentLabel).
const attrAgent = "agentkourier.cma.agent"

// The status metadata of a turn the adapter fails on a limit. codeKey's value is what Agent Kourier reads to choose its
// notice (codeTimeout selects its timeout notice), and what FailedOutcome reads to name the turn's outcome. limitKey,
// beside codeTimeout, marks a turn that ran past its agent's time limit rather than one that stalled.
const (
	codeKey      = "code"
	codeTimeout  = "timeout"
	codeBudget   = "budget"
	limitKey     = "limit"
	limitTimeout = "timeout"
)

var (
	_ a2asrv.AgentExecutor     = (*Executor)(nil)
	_ runtime.Restorer         = (*Executor)(nil)
	_ runtime.Interrupter      = (*Executor)(nil)
	_ runtime.MessageValidator = (*Executor)(nil)
	_ runtime.MessageAdmission = (*Executor)(nil)
	_ runtime.ContextReleaser  = (*Executor)(nil)
	_ runtime.TurnClassifier   = (*Executor)(nil)

	_ a2asrv.AgentExecutionCleaner = (*Executor)(nil)
)

// ManagedOwner is the store owner of the ClaudeManagedAgent name in namespace whose uid is uid:
// claudemanagedagent:<namespace>/<name>/<uid>. An object made again under its name has another uid, and so is another
// owner, which has none of the old one's sessions, contexts or tasks. The owner is a session's a2a_owner metadata
// value: the longest Kubernetes allows (63, 253 and 36 characters) is 373 characters, within the 512 the Managed Agents
// API allows a metadata value (the SDK's BetaSessionNewParams.Metadata).
func ManagedOwner(namespace, name, uid string) string {
	return managedOwnerPrefix + namespace + "/" + name + "/" + uid
}

const managedOwnerPrefix = "claudemanagedagent:"

// agentLabel is the agent label of owner's metrics: legacy for auth.Caller, and <namespace>/<name> for a
// ClaudeManagedAgent, whatever its uid. A Kubernetes name has no /, so the uid is what follows the second.
func agentLabel(owner string) string {
	if owner == auth.Caller {
		return "legacy"
	}
	if name, ok := strings.CutPrefix(owner, managedOwnerPrefix); ok {
		if strings.Count(name, "/") == 2 {
			name = name[:strings.LastIndex(name, "/")]
		}
		return name
	}
	return owner
}

// ServeOwner serves owner's turns on agent: a new owner from now on, and a served one's sessions created from now on
// (a change of its vaults), while its existing sessions keep running. A change of its agent or environment is
// RetireOwner's. It changes nothing in the store, so a standby may call it too. It waits for any other owner call to
// return first (RemoveOwner).
func (e *Executor) ServeOwner(owner string, agent Agent) {
	e.owners.Lock()
	defer e.owners.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.agents == nil {
		e.agents = map[string]*agentEntry{}
	}
	if entry, ok := e.agents[owner]; ok {
		entry.agent = agent
		return
	}
	e.agents[owner] = &agentEntry{agent: agent}
}

// served are the owners served now, with their agents.
func (e *Executor) served() map[string]Agent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]Agent, len(e.agents))
	for owner, entry := range e.agents {
		out[owner] = entry.agent
	}
	return out
}

// userOwner is the owner a call runs as: its authenticated caller.
func userOwner(u *a2asrv.User) (string, error) {
	if u == nil || !u.Authenticated || u.Name == "" {
		return "", a2a.ErrUnauthenticated
	}
	return u.Name, nil
}

// AdmitMessage admits a message whose turn would run fewer than MaxRunningTurns of its owner's turns at once
// (runtime.MessageAdmission): one past it is refused with runtime.ErrBusy, which the kit answers -32004, and counted
// busy. Each owner's turns count apart, so one owner at its bound holds back no other. The kit releases the turn's
// place once the turn is cleaned up, or when the message ends before one starts. A message of an owner the executor
// does not serve is refused with ErrAgentNotServed.
func (e *Executor) AdmitMessage(ctx context.Context, _ *a2a.Message) (func(), error) {
	var user *a2asrv.User
	if callCtx, ok := a2asrv.CallContextFrom(ctx); ok {
		user = callCtx.User
	}
	owner, err := userOwner(user)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	entry := e.agents[owner]
	if entry == nil {
		return nil, ErrAgentNotServed
	}
	if entry.admitted >= e.maxRunningTurns() {
		e.Metrics.Busy(owner)
		return nil, runtime.ErrBusy
	}
	entry.admitted++
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Lock()
			defer e.mu.Unlock()
			entry.admitted--
		})
	}, nil
}

func (e *Executor) maxRunningTurns() int {
	if e.MaxRunningTurns > 0 {
		return e.MaxRunningTurns
	}
	return DefaultMaxRunningTurns
}

// Execute sends the message, or the answer to a paused task, to the context's session and translates the session's
// events into A2A events until the turn ends or pauses. The turn runs as its caller's owner, and is counted under its
// agent.
func (e *Executor) Execute(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		owner, err := userOwner(ec.User)
		if err != nil {
			yield(nil, err)
			return
		}
		trace.SpanFromContext(ctx).SetAttributes(attribute.String(attrAgent, agentLabel(owner)))
		turn := e.startTurn(ec, owner)
		defer e.endTurn(ec.TaskID, turn)
		var o turnOutcome
		defer func() { o.count(ctx, e, owner, turn.canceled.Load()) }()
		yield = o.pass(yield)
		out, known, err := e.outbound(ec)
		if err != nil {
			yield(nil, err)
			return
		}
		key := sessionKey{owner, ec.ContextID}
		cs, err := e.acquire(ctx, turn, owner, ec.ContextID)
		if errors.Is(err, errPausedSessionGone) {
			// Failed, not an error: an error would leave the task paused, for every answer to fail on again.
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed,
				a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, a2a.NewTextPart(pausedSessionGoneText))), nil)
			return
		}
		if err != nil {
			yield(nil, fmt.Errorf("start session: %w", err))
			return
		}
		defer e.release(ctx, key, cs)
		session := cs.id
		// A new message to a session whose last turn may have left work at its budget abandons that work first, once
		// the turn has raised or removed the budget. The answer to a paused task never does: the work it resumes is the
		// call it answers.
		abandoning := !turn.fresh && !turn.resume && e.mayHaveLeftWork(cs)
		var stream EventStream
		if abandoning {
			// Open before the raise: the stream delivers only what happens after it opens, and CMA resumes the work as
			// soon as the raise lifts the cap.
			if stream, err = e.Sessions.Stream(ctx, session); err != nil {
				yield(nil, fmt.Errorf("open session stream: %w", err))
				return
			}
			defer func() { _ = stream.Close() }()
		}
		if !turn.fresh {
			lifted, text, err := e.budgetTurn(ctx, owner, cs, turn.limits.MaxListCostCents)
			if err != nil {
				// An answer to a paused task whose budget could not be read or written stays paused, as a Stream or Send
				// error leaves it, so that the person can answer again: failing it would drop the answer, with the session
				// still waiting on it. A budget the API refused twice would refuse every answer again, so it fails the task.
				// The caller gets the fixed text; the error, which is the API's, is logged.
				if text != budgetRefusedText && ec.StoredTask != nil && ec.StoredTask.Status.State == a2a.TaskStateInputRequired {
					e.logger().Warn("apply the agent's spend limit to an answer; the task stays paused", "agent",
						agentLabel(owner), "session", session, "task", ec.TaskID, "error", err)
					yield(nil, errors.New(text))
					return
				}
				e.logger().Warn("apply the agent's spend limit to a turn; the turn fails", "agent", agentLabel(owner),
					"session", session, "task", ec.TaskID, "error", err)
				// A new task exists only once submitted: its first event must be the task.
				if ec.StoredTask == nil && !yield(a2a.NewSubmittedTask(ec, ec.Message), nil) {
					return
				}
				yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed,
					a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, a2a.NewTextPart(text))), nil)
				return
			}
			// Only a session at its cap can have left work, and only a raise or a removal lets CMA resume it.
			abandoning = abandoning && lifted
		}
		e.mu.Lock()
		untold := cs.untold
		e.mu.Unlock()
		if untold {
			out = withLimitsNote(out, limitsNote(turn.limits, e.ToolResultTimeout))
		}
		if stream == nil {
			// Open the stream before sending: it delivers only what happens after it opens.
			if stream, err = e.Sessions.Stream(ctx, session); err != nil {
				yield(nil, fmt.Errorf("open session stream: %w", err))
				return
			}
			defer func() { _ = stream.Close() }()
		}
		events := readEvents(stream)
		defer events.close()
		if abandoning && !e.abandon(ctx, ec, cs, turn, events, yield) {
			return
		}
		if err := e.Sessions.Send(ctx, session, out...); err != nil {
			if abandoning {
				// The task exists already (abandon): it fails, with the error logged.
				e.logger().Warn("send a message after abandoning the session's work", "agent", agentLabel(owner),
					"session", session, "task", ec.TaskID, "error", err)
				yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed,
					a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, a2a.NewTextPart(unsentText))), nil)
				return
			}
			yield(nil, fmt.Errorf("send to session: %w", err))
			return
		}
		if untold {
			e.mu.Lock()
			cs.untold = false
			e.mu.Unlock()
		}
		if !abandoning {
			if ec.StoredTask == nil && !yield(a2a.NewSubmittedTask(ec, ec.Message), nil) {
				return
			}
			if !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil), nil) {
				return
			}
		}
		t := &turnState{ec: ec, session: session, names: known, asks: map[string]Event{}, running: map[string]bool{},
			sandbox: map[string]bool{}, canceled: &turn.canceled, abort: turn.abort, limit: turn.limits.Timeout,
			log: e.logger().With("session", session, "task", ec.TaskID)}
		for _, o := range out {
			if c := o.Confirmation; c != nil && c.Allow {
				t.running[c.ToolUseID] = true
				t.sandbox[c.ToolUseID] = true
			}
			if o.Message != nil {
				t.awaitEcho = true
			}
		}
		e.follow(ctx, events, t, yield)
		e.setPending(cs, t.pending)
	}
}

// mayHaveLeftWork reports whether cs's last turn may have left work at its budget: the executor does not know that it
// left none, nor that the session has no budget.
func (e *Executor) mayHaveLeftWork(cs *contextSession) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return cs.pending != pendingNone && cs.budget != budgetNone
}

// setPending records what the work cs's last turn left.
func (e *Executor) setPending(cs *contextSession, p pendingState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	cs.pending = p
}

func (e *Executor) abandonTimeout() time.Duration {
	if e.abandonBound > 0 {
		return e.abandonBound
	}
	return abandonWait
}

// abandon drops the work that cs, the session of the turn of ec, may have left when an earlier turn stopped at its
// budget (pendingState), once the turn has lifted the cap and before its message is sent. CMA resumes such work by
// itself after a raise or a removal, with no message, and would take the message only after it: its output would lead
// the reply, and its tool calls and approvals would spend the turn's time and budget. The work's turn has already told
// its thread that it stopped, so the work is abandoned.
//
// What CMA does after a lift was seen live (2026-12-10). With work left, it resumes it 300 to 400 ms after the update
// answers, with a session.status_running. With none, it sends a stray session.status_idle about 330 ms after, and no
// running. A user.interrupt reaches the work only once it runs: one sent at the cap, or after the lift but before the
// resumed running, is taken and dropped, never echoed, and the work then runs to its end. One sent after the running is
// echoed, and the session idles 157 ms later, with end_turn: no stop reason of its own.
//
// So abandon waits, on events (the stream opened before the lift), for the first of a status_running and a
// status_idle. An idle first means nothing was left, and the turn goes on. A running first is the work resuming:
// abandon sends user.interrupt then, and waits for the session's next status_idle. That idle ends the wait whether or
// not the interrupt's echo came before it, because the work may end on its own before the interrupt reaches it, and an
// interrupt that reaches no running work is dropped without an echo: waiting for the echo then would fail a turn that
// has nothing left. Two stop reasons are not that idle. budget_reached, before the running, was on its way before the
// lift, and is ignored; after it, the resumed work has used up the raised budget, and the turn fails at once with
// abandonBudgetText and the budget's code, the mark saying work is left. requires_action, after the running, is the work
// pausing on a tool call before the interrupt reached it, and abandon interrupts it again when it runs again. The whole
// wait is bounded by abandonTimeout; past it the turn fails with abandonTimeoutText. Once the wait ends with the session
// settled, or the bound has passed, the mark is cleared, so that a session that never settles fails one turn, not each.
// Any other failure (an interrupt that cannot be sent, a stream that ends, a cancel) leaves the mark unknown: the
// lift has undone the stop, and the next turn waits only if the spend the API reports shows the session at its cap
// again. The wait is not part of the turn's time limit, which starts once the message is sent (follow).
//
// The task is submitted and working before the wait: the turn's A2A stream starts with its first event, Agent Kourier
// fails a call whose answer has not started within 30 seconds, and a cancel during the wait finds the task. A cancel
// wins over whatever ends the wait. abandon reports whether the turn goes on to send its message; when it does not, it
// has yielded the turn's end.
func (e *Executor) abandon(ctx context.Context, ec *a2asrv.ExecutorContext, cs *contextSession, turn *runningTurn,
	events *sessionEvents, yield func(a2a.Event, error) bool) bool {
	// The budget is lifted: whatever the session had left may run now, so until the wait ends, the mark says unknown,
	// and a turn that fails here leaves the next one to the spend the API reports (budgetTurn), not to a stop at the
	// budget that the lift has undone.
	// Set before the first yield: a turn that ends there must not leave the next one to raise the budget from the old one
	// again.
	e.setPending(cs, pendingUnknown)
	if ec.StoredTask == nil && !yield(a2a.NewSubmittedTask(ec, ec.Message), nil) {
		return false
	}
	if !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil), nil) {
		return false
	}
	// endWith yields the turn's end, failed with text and metadata, before its message is sent. After a cancel, which
	// interrupted the session and answered the task canceled, the turn ends canceled.
	endWith := func(text string, metadata map[string]any) bool {
		if turn.canceled.Load() {
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCanceled, nil), nil)
			return false
		}
		msg := a2a.NewMessageForTask(a2a.MessageRoleAgent, ec, a2a.NewTextPart(text))
		msg.Metadata = metadata
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed, msg), nil)
		return false
	}
	end := func(text string) bool { return endWith(text, nil) }
	log := e.logger().With("agent", agentLabel(turn.owner), "session", cs.id, "task", ec.TaskID)
	bound := e.abandonTimeout()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	// resumed is set once the work runs again; interrupted while the turn's interrupt is out for the running it saw.
	resumed, interrupted := false, false
	for settled := false; !settled; {
		select {
		case <-ctx.Done():
			return false
		case <-turn.abort:
			return end(agentRemovedText)
		case <-timer.C:
			log.Warn("the session did not settle after its budget was lifted; the turn fails", "bound", bound, "resumed", resumed)
			e.setPending(cs, pendingNone)
			return end(fmt.Sprintf(abandonTimeoutText, bound))
		case ev, ok := <-events.c:
			if !ok {
				log.Warn("session stream ended while waiting for the session to settle after its budget was lifted",
					"error", events.err())
				return end("The connection to the agent's session was lost.")
			}
			switch ev.Type {
			case evStatusRunning:
				if interrupted {
					continue
				}
				resumed, interrupted = true, true
				log.Info("the session resumed work it had left at its budget; interrupting it before sending the message")
				if err := e.Sessions.Send(ctx, cs.id, Outbound{Interrupt: true}); err != nil {
					log.Warn("interrupt the work the session left at its budget; the turn fails", "error", err)
					return end(interruptUnsentText)
				}
			case evStatusIdle:
				switch {
				case ev.StopReason != nil && ev.StopReason.Type == stopBudgetReached:
					if !resumed {
						continue // on its way before the lift: the session has not settled since
					}
					// The stream is ordered, so after the running this is the resumed work reaching the raised budget
					// before the interrupt stopped it. A session at its budget takes no message and no interrupt, so no
					// other idle comes. The work may have stopped in the middle again: the next turn abandons it.
					log.Warn("the resumed work reached the raised budget before the interrupt stopped it; the turn fails")
					e.setPending(cs, pendingWork)
					return endWith(abandonBudgetText, map[string]any{codeKey: codeBudget})
				case resumed && ev.StopReason != nil && ev.StopReason.Type == stopRequiresAction:
					// The resumed work paused on a tool call before the interrupt reached it: a sandbox call, on a
					// self-hosted environment, or an approval. An interrupt that reaches no running work is dropped, so
					// the session has not settled: when the work runs again, the turn interrupts it again. One that
					// waits on a person never runs again, and the wait ends at its bound.
					interrupted = false
				default:
					settled = true
				}
			case evStatusTerminated:
				return end("The agent's session ended.")
			}
		}
	}
	e.setPending(cs, pendingNone)
	if turn.canceled.Load() {
		return end("") // the message is not sent
	}
	return true
}

// The status messages of a turn that abandon ends, or that fails to send its message after it. Each is fixed, and
// names nothing the caller sent.
const (
	interruptUnsentText = "The adapter could not interrupt the work the session had left when it reached its budget, " +
		"so it did not send the message."
	abandonBudgetText = "The work the session had left when it reached its budget resumed, and used up the new budget " +
		"before the adapter could stop it, so the adapter did not send the message."
	unsentText = "The adapter could not send the message to the agent's session."
)

// abandonTimeoutText is the status message of a turn whose session did not settle within abandon's bound, with the
// bound. It names nothing the caller sent.
const abandonTimeoutText = "The session did not settle within %s after the adapter lifted its budget, so the adapter " +
	"did not send the message."

// The status messages of a turn that fails because its owner's spend limit cannot be applied to its session. Each is
// fixed, and names nothing the caller sent.
const (
	spendUnreadText   = "The adapter could not read the session's spend, so it did not start the turn."
	budgetUnsetText   = "The adapter could not set the session's budget for this turn, so it did not start the turn."
	budgetRefusedText = "Claude Managed Agents refused the session's budget for this turn, so the adapter did not start the turn."
)

// budgetTurn readies the budget of cs, a session of owner that the turn about to start did not create, for perTurn, the
// owner's spend limit in US cents (0 for none):
//
//   - With a limit, it sets the session's budget to the list cost the session has consumed plus perTurn, so that each
//     turn may spend perTurn, whatever the turns before it spent; while the API does not report the consumed cost, or
//     reports less than the budget after the last turn here stopped at it (pendingWork), to the session's budget plus
//     perTurn. If the API refuses that, it does not read the reason from the error but
//     reads the session again: a session that has no budget now is the case below; otherwise (the consumed cost it
//     reported may have been behind) it tries once more, with the larger of the budget and the consumed cost that read
//     reports, plus perTurn, and a second refusal or failure fails the turn.
//   - A session with no budget (one created before the limit was set, or whose budget was removed, even between the
//     read and the set) cannot take one: its turn runs with no spend ceiling, logged at WARN and counted
//     (Metrics.UncappedTurn). Once the executor knows that a session has none, it reads the session no more.
//   - Without a limit, it removes the budget of a session that has one, so that the session's spend is not capped by a
//     limit the agent no longer has. A failure of that is logged, and the turn runs on the budget the session has.
//
// It reports whether it lifted a cap the session may have stopped at: whether it raised or removed a budget that the
// session may have reached, as the read before the write shows it (Spend.reached), or as the session's last turn here
// did (pendingWork). It returns an error, and the fixed text to fail the turn with, only for a limit it could not
// apply.
func (e *Executor) budgetTurn(ctx context.Context, owner string, cs *contextSession, perTurn int64) (lifted bool, text string, err error) {
	e.mu.Lock()
	known, pending := cs.budget, cs.pending
	e.mu.Unlock()
	// atCap is whether the session may be at its budget before the write. The consumed cost the API reports may lag
	// behind, so a session whose last turn here stopped at the budget counts as at it whatever the read says.
	atCap := func(s Spend) bool { return pending == pendingWork || s.reached() }
	log := e.logger().With("agent", agentLabel(owner), "session", cs.id)
	if known == budgetNone {
		if perTurn > 0 {
			e.uncapped(log, owner)
		}
		return false, "", nil
	}
	spend, err := e.Sessions.Spend(ctx, cs.id)
	switch {
	case err != nil && perTurn == 0:
		log.Warn("read the spend of a session to remove its budget; the turn runs on the budget it has", "error", err)
		return false, "", nil
	case err != nil:
		return false, spendUnreadText, fmt.Errorf("read the session's spend: %w", err)
	case spend.Ceiling == nil:
		e.knowBudget(cs, budgetNone)
		if perTurn > 0 {
			e.uncapped(log, owner)
		}
		return false, "", nil
	case perTurn == 0:
		if err := e.Sessions.SetBudget(ctx, cs.id, nil); err != nil {
			e.knowBudget(cs, budgetSet)
			log.Warn("remove the budget of a session whose agent has no spend limit; the turn runs on the budget it has", "error", err)
			return false, "", nil
		}
		e.knowBudget(cs, budgetNone)
		log.Info("removed the budget of a session whose agent has no spend limit")
		return atCap(spend), "", nil
	}
	e.knowBudget(cs, budgetSet)
	base := *spend.Ceiling
	// A session whose last turn here stopped at its budget has consumed at least that, whatever a late report says: from
	// less, the raise might not lift the cap. A raise that took effect but whose answer was lost keeps the mark, so the
	// next turn raises from the raised budget: it may spend more than perTurn, and still waits for the left work.
	if spend.Consumed != nil && (pending != pendingWork || *spend.Consumed > base) {
		base = *spend.Consumed
	}
	ceiling := base + perTurn
	if ceiling == *spend.Ceiling {
		return false, "", nil
	}
	err = e.Sessions.SetBudget(ctx, cs.id, &ceiling)
	if !errors.Is(err, ErrBudgetRefused) {
		if err != nil {
			return false, budgetUnsetText, fmt.Errorf("set the session's budget: %w", err)
		}
		return atCap(spend), "", nil
	}
	// The adapter does not read the reason from the error (the refusal seen live gave it only in prose), so the session
	// tells which: its budget was removed since the read, or the consumed cost the API reported was behind the one it
	// checks.
	again, rerr := e.Sessions.Spend(ctx, cs.id)
	switch {
	case rerr != nil:
		return false, spendUnreadText, fmt.Errorf("read the session's spend again after a refused budget (%w): %w", err, rerr)
	case again.Ceiling == nil:
		// Removed since the read, elsewhere: the session never takes one again.
		e.knowBudget(cs, budgetNone)
		e.uncapped(log, owner)
		return false, "", nil
	}
	retry := *again.Ceiling
	if again.Consumed != nil {
		retry = max(retry, *again.Consumed)
	}
	retry += perTurn
	switch err := e.Sessions.SetBudget(ctx, cs.id, &retry); {
	case errors.Is(err, ErrBudgetRefused):
		return false, budgetRefusedText, fmt.Errorf("set the session's budget a second time: %w", err)
	case err != nil:
		return false, budgetUnsetText, fmt.Errorf("set the session's budget a second time: %w", err)
	}
	return atCap(spend) || atCap(again), "", nil
}

// knowBudget records what the executor has learned of cs's budget.
func (e *Executor) knowBudget(cs *contextSession, state budgetState) {
	e.mu.Lock()
	defer e.mu.Unlock()
	cs.budget = state
}

// uncapped logs and counts a turn of owner that runs with no spend ceiling although its agent has a spend limit.
func (e *Executor) uncapped(log *slog.Logger, owner string) {
	log.Warn("the session has no budget, so this turn runs with no spend ceiling: Claude Managed Agents takes a budget only when a session is created")
	e.Metrics.UncappedTurn(owner)
}

// startTurn registers the turn of ec, an execution of owner, which Cancel can mark canceled and RemoveOwner abort, and
// which stays among the executions until Cleanup.
func (e *Executor) startTurn(ec *a2asrv.ExecutorContext, owner string) *runningTurn {
	resume := ec.StoredTask != nil && ec.StoredTask.Status.State == a2a.TaskStateInputRequired
	turn := &runningTurn{owner: owner, resume: resume, abort: make(chan struct{})}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running == nil {
		e.running = map[a2a.TaskID]*runningTurn{}
	}
	e.running[ec.TaskID] = turn
	if e.executions == nil {
		e.executions = map[*a2asrv.ExecutorContext]*runningTurn{}
	}
	e.executions[ec] = turn
	return turn
}

// endTurn forgets a turn startTurn registered.
func (e *Executor) endTurn(task a2a.TaskID, turn *runningTurn) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.running[task] == turn {
		delete(e.running, task)
	}
}

// turnOutcome follows what a turn yields, to count it under its agent as the kit's runtime counts every turn under
// agentkourier_cma_turns_total: a cancel wins, a turn that settled or paused is its state, a failed one is
// FailedOutcome's to name, one that ended on an error failed, and one whose consumer stopped, or whose context ended,
// before it settled was canceled. A turn the add-on's stop cut short is not counted, but for one that completed or
// paused: the next leader counts it interrupted. The kit drops such a turn once its turns' lifetime has ended, after
// the drain; the executor sees a stop on a signal from its start (Executor.stopping), so it drops only a turn whose own
// context ended too, as the end of that lifetime ends each turn's. The two differ for a turn whose context ended
// otherwise during the drain, which the kit counts canceled and this does not count, and when the add-on stops because
// its server failed: no signal came, so the turns that the end of the lifetime cuts are counted canceled here, and the
// kit does not count them.
type turnOutcome struct {
	state            a2a.TaskState
	status           a2a.TaskStatus
	errored, stopped bool
}

func (o *turnOutcome) pass(yield func(a2a.Event, error) bool) func(a2a.Event, error) bool {
	return func(ev a2a.Event, err error) bool {
		if err != nil {
			o.errored = true
		}
		switch v := ev.(type) {
		case *a2a.TaskStatusUpdateEvent:
			o.state, o.status = v.Status.State, v.Status
		case *a2a.Task:
			o.state, o.status = v.Status.State, v.Status
		}
		if !yield(ev, err) {
			o.stopped = true
			return false
		}
		return true
	}
}

func (o *turnOutcome) count(ctx context.Context, e *Executor, owner string, canceled bool) {
	got := o.of(ctx, e, canceled)
	if ctx.Err() != nil && e.isStopping() && got != telemetry.TurnCompleted && got != telemetry.TurnInputRequired {
		return
	}
	e.Metrics.Turn(owner, got)
}

// of is how the turn ended, by the kit's rule.
func (o *turnOutcome) of(ctx context.Context, e *Executor, canceled bool) telemetry.TurnOutcome {
	switch {
	case canceled, o.state == a2a.TaskStateCanceled:
		return telemetry.TurnCanceled
	case o.state == a2a.TaskStateCompleted && !o.errored:
		return telemetry.TurnCompleted
	case o.state == a2a.TaskStateInputRequired && !o.errored:
		return telemetry.TurnInputRequired
	case o.state == a2a.TaskStateFailed:
		if named := e.FailedOutcome(o.status); named != "" {
			return named
		}
		return telemetry.TurnFailed
	case o.errored:
		return telemetry.TurnFailed
	case o.stopped || ctx.Err() != nil:
		return telemetry.TurnCanceled
	}
	return telemetry.TurnFailed
}

func (e *Executor) isStopping() bool { return e.stopping != nil && e.stopping() != nil }

// Contexts is how many contexts have a session in the executor's map, for the sessions gauge.
func (e *Executor) Contexts() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.sessions)
}

// agentContexts is how many contexts of each owner have a session in the executor's map, by agent label: each owner
// served, with none too, and each other owner the map still has.
func (e *Executor) agentContexts() map[string]int {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := map[string]int{}
	for owner := range e.agents {
		out[agentLabel(owner)] = 0
	}
	for key := range e.sessions {
		out[agentLabel(key.owner)]++
	}
	return out
}

// servedCount is how many owners the executor serves, for the agents gauge.
func (e *Executor) servedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.agents)
}

// Cancel interrupts the session of the task's turn, or the context's mapped session when no turn of the task runs here.
// The session stops at its next safe point.
func (e *Executor) Cancel(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		owner, err := userOwner(ec.User)
		if err != nil {
			yield(nil, err)
			return
		}
		e.mu.Lock()
		cs, ok := e.sessions[sessionKey{owner, ec.ContextID}]
		if turn := e.running[ec.TaskID]; turn != nil && turn.owner == owner {
			turn.canceled.Store(true)
			if turn.session != nil {
				cs, ok = turn.session, true // the turn's own, which a removal or retirement took out of the map
			}
		}
		e.mu.Unlock()
		if ok {
			if err := e.Sessions.Send(ctx, cs.id, Outbound{Interrupt: true}); err != nil {
				yield(nil, fmt.Errorf("interrupt session: %w", err))
				return
			}
		}
		yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateCanceled, nil), nil)
	}
}

func (e *Executor) logger() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}

func (e *Executor) keepalive() time.Duration {
	if e.Keepalive > 0 {
		return e.Keepalive
	}
	return DefaultKeepalive
}

// acquire returns the owner's context's session, creating and storing it on first use, and counts a turn on it until
// release. A session it fails to store is still used: Restore finds it again by its metadata after a restart. An owner
// the executor does not serve (one removed since its message was admitted) gets ErrAgentNotServed, and no session. A
// session removed or retired from under its turns is never given out: it has left the map. An answer to a paused task
// (turn.resume) joins the context's session in the map, or gets errPausedSessionGone, and never waits for or creates
// one. The session is turn's, for Cancel, from the moment it is counted; turn is nil for none.
//
// The creation runs outside e.mu, so a slow CreateSession holds back no other context. Another turn of the same
// context waits for it, and finds the session in the map and the store; if the creation failed, the turn tries one
// of its own.
func (e *Executor) acquire(ctx context.Context, turn *runningTurn, owner, contextID string) (*contextSession, error) {
	key := sessionKey{owner, contextID}
	for {
		e.mu.Lock()
		entry := e.agents[owner]
		if entry == nil {
			e.mu.Unlock()
			return nil, ErrAgentNotServed
		}
		if cs, ok := e.sessions[key]; ok {
			cs.turns++
			turn.hold(cs, entry.agent.Limits, false)
			cs.lastActive = e.clock()
			at := cs.lastActive
			e.mu.Unlock()
			e.touch(ctx, key, cs.id, at)
			return cs, nil
		}
		if turn != nil && turn.resume {
			e.mu.Unlock()
			return nil, errPausedSessionGone
		}
		if pending, ok := e.creating[key]; ok {
			e.mu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		done := make(chan struct{})
		if e.creating == nil {
			e.creating = map[sessionKey]chan struct{}{}
		}
		e.creating[key] = done
		agent, generation := entry.agent, entry.generation
		e.mu.Unlock()
		return e.create(ctx, turn, key, entry, agent, generation, done)
	}
}

// create makes the owner's context's session with agent's creator, with the budget of agent's spend limit, stores it, and
// puts it in the map with one turn counted.
// done, the context's entry in e.creating, is closed once the map has the session or the creation has failed. A session
// whose owner was removed while CMA created it (and perhaps served again since) is archived and forgotten instead, and
// the turn gets ErrAgentNotServed; one whose owner was retired meanwhile is marked retired and kept out of the map, for
// its turn's end to archive.
func (e *Executor) create(ctx context.Context, turn *runningTurn, key sessionKey, entry *agentEntry, agent Agent, generation int, done chan struct{}) (*contextSession, error) {
	defer close(done)
	var budget *int64
	state := budgetNone
	if c := agent.Limits.MaxListCostCents; c > 0 {
		budget, state = &c, budgetSet
	}
	id, err := agent.Creator.CreateSession(ctx, "A2A context "+key.contextID, e.sessionMetadata(key), budget)
	if err != nil {
		e.mu.Lock()
		delete(e.creating, key)
		e.mu.Unlock()
		return nil, err
	}
	cs := &contextSession{id: id, lastActive: e.clock(), turns: 1, budget: state, pending: pendingNone, untold: true}
	// Stored before the map has it, so that no other turn of the context can run before the store knows its session.
	if err := e.Store.PutSession(ctx, store.Session{Owner: key.owner, ContextID: key.contextID, SessionID: id, LastActive: cs.lastActive}); err != nil {
		e.logger().Warn("store a new session", "agent", agentLabel(key.owner), "context", key.contextID, "session", id, "error", err)
	}
	e.mu.Lock()
	delete(e.creating, key)
	removed := e.agents[key.owner] != entry
	if !removed {
		turn.hold(cs, agent.Limits, true)
		cs.retired = entry.generation != generation
		if cs.retired {
			if turn != nil {
				turn.letGo = true
			}
			e.leave(key, cs)
		} else {
			if e.sessions == nil {
				e.sessions = map[sessionKey]*contextSession{}
			}
			e.sessions[key] = cs
		}
	}
	e.mu.Unlock()
	if removed {
		e.letGo(context.WithoutCancel(ctx), key, id, ArchiveRemoved)
		return nil, ErrAgentNotServed
	}
	return cs, nil
}

// sessionMetadata is the metadata of the owner's context's new session: the context ID, and the owner of any agent but
// the legacy one (ownerMetadataKey).
func (e *Executor) sessionMetadata(key sessionKey) map[string]string {
	md := map[string]string{contextMetadataKey: key.contextID}
	if key.owner != auth.Caller {
		md[ownerMetadataKey] = key.owner
	}
	return md
}

// release ends a turn that acquire counted on cs, the session of key. The last turn of a session whose owner was
// removed, or retired, while it ran archives it and forgets the context, if the store still names the session. A
// session the map no longer holds otherwise (a restore rebuilt the map) has its activity left as it is.
func (e *Executor) release(ctx context.Context, key sessionKey, cs *contextSession) {
	e.mu.Lock()
	cs.turns--
	cs.lastActive = e.clock()
	at := cs.lastActive
	var reason ArchiveReason
	if cs.turns == 0 {
		switch {
		case cs.removed:
			reason = ArchiveRemoved
		case cs.retired:
			reason = ArchiveRetired
		}
		if reason != "" {
			delete(e.leaving, cs.id)
		}
	}
	mapped := e.sessions[key] == cs
	e.mu.Unlock()
	switch {
	case reason != "":
		e.letGo(context.WithoutCancel(ctx), key, cs.id, reason)
	case mapped:
		e.touch(context.WithoutCancel(ctx), key, cs.id, at)
	}
}

// letGoExecutions marks each execution of owner whose turn holds, or held, a session, all of which the owner call
// lets go of, for Cleanup to forget its task if the turn paused it, and lists the tasks of those that answer a paused
// task: each resumes in its own session, so the call keeps its task. A turn that holds no session yet gets a new one,
// or none. The caller holds e.mu.
func (e *Executor) letGoExecutions(owner string) (resuming []a2a.TaskID) {
	for ec, turn := range e.executions {
		if turn.owner != owner || turn.session == nil {
			continue
		}
		turn.letGo = true
		if turn.resume {
			resuming = append(resuming, ec.TaskID)
		}
	}
	return resuming
}

// Cleanup runs once a2a-go has stored what an execution, or a cancel, yielded last (a2asrv.AgentExecutionCleaner), and
// ends the execution's record as it reads it: an owner call from then on finds the task as stored, and keeps none of
// it. The task of an execution whose session was let go of is forgotten if its result paused it on a question: its
// session is archived, so an answer to it must find no task. Forgetting it before then would fail a2a-go's write of the
// pause. A cancel's cleanup, on an ExecutorContext of its own, forgets nothing.
func (e *Executor) Cleanup(ctx context.Context, ec *a2asrv.ExecutorContext, result a2a.SendMessageResult, _ error) {
	e.mu.Lock()
	turn := e.executions[ec]
	delete(e.executions, ec)
	letGo := turn != nil && turn.letGo
	e.mu.Unlock()
	if task, paused := result.(*a2a.Task); !letGo || !paused || task.Status.State != a2a.TaskStateInputRequired {
		return
	}
	if err := e.Store.ForgetPausedTask(context.WithoutCancel(ctx), turn.owner, ec.TaskID); err != nil {
		e.logger().Warn("forget the paused task of an archived session", "agent", agentLabel(turn.owner), "task", ec.TaskID, "error", err)
	}
}

// leavingSession is a session its turns hold and the map no longer does, and the context it is of.
type leavingSession struct {
	key sessionKey
	cs  *contextSession
}

// leave records cs, the session of key, which the map no longer holds, while a turn, an owner call or the upkeep lets
// go of it: the upkeep must not archive it then, nor a removal, which leaves it to whatever holds it. The caller holds
// e.mu.
func (e *Executor) leave(key sessionKey, cs *contextSession) {
	if e.leaving == nil {
		e.leaving = map[string]leavingSession{}
	}
	e.leaving[cs.id] = leavingSession{key: key, cs: cs}
}

// touch stores a session's last activity, which the runtime's upkeep counts the idle time from.
func (e *Executor) touch(ctx context.Context, key sessionKey, session string, at time.Time) {
	if err := e.Store.TouchSession(ctx, key.owner, key.contextID, session, at); err != nil {
		e.logger().Warn("store a session's activity", "agent", agentLabel(key.owner), "context", key.contextID, "session", session, "error", err)
	}
}

func (e *Executor) clock() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

// outbound returns what to send for the request: the decisions of a tool approval when the task is paused on one,
// and otherwise the message's text. known names the tools of the pause, so their results render with a name.
func (e *Executor) outbound(ec *a2asrv.ExecutorContext) (out []Outbound, known map[string]string, err error) {
	known = map[string]string{}
	if ec.Message == nil {
		return nil, nil, a2a.ErrInvalidParams
	}
	if task := ec.StoredTask; task != nil && task.Status.State == a2a.TaskStateInputRequired {
		pending, err := pendingTools(task)
		if err != nil {
			return nil, nil, err
		}
		decisions, err := approvals(ec.Message)
		if err != nil {
			return nil, nil, err
		}
		if len(decisions) != len(pending) {
			return nil, nil, fmt.Errorf("%w: %d of %d tool calls decided", a2a.ErrInvalidParams, len(decisions), len(pending))
		}
		for _, p := range pending {
			d, ok := decisions[p.ID]
			if !ok {
				return nil, nil, fmt.Errorf("%w: a pending tool call is not decided", a2a.ErrInvalidParams)
			}
			c := &Confirmation{ToolUseID: p.ID, Allow: d.Approved}
			if !d.Approved {
				c.DenyMessage = d.Reason
			}
			out = append(out, Outbound{Confirmation: c})
			known[p.ID] = p.Name
		}
		return out, known, nil
	}
	var text []string
	for _, p := range ec.Message.Parts {
		switch c := p.Content.(type) {
		case a2a.Text:
			text = append(text, string(c))
		case a2a.Data:
			raw, err := json.Marshal(c.Value)
			if err != nil {
				return nil, nil, a2a.ErrInvalidParams
			}
			text = append(text, string(raw))
		default:
			return nil, nil, fmt.Errorf("%w: only text and data parts are supported", a2a.ErrInvalidParams)
		}
	}
	msg := strings.TrimSpace(strings.Join(text, "\n"))
	if msg == "" {
		return nil, nil, fmt.Errorf("%w: empty message", a2a.ErrInvalidParams)
	}
	return []Outbound{UserMessage(msg)}, known, nil
}

// limitsNote is the line that tells the agent the limits the adapter holds each turn of its session to: limits, the
// agent's turn limits, and stall, ToolResultTimeout (0 for none). It goes in the session's first user message. It is ""
// for an agent with no turn limit: the stall timeout, which every agent has, mostly ends a turn whose sandbox never
// started, which the agent cannot help, so it adds no line to the prompt of an agent whose owner set no limit.
func limitsNote(limits agents.TurnLimits, stall time.Duration) string {
	var ends []string
	if limits.Timeout > 0 {
		ends = append(ends, "runs longer than "+shortDuration(limits.Timeout))
	}
	if c := limits.MaxListCostCents; c > 0 {
		ends = append(ends, fmt.Sprintf("spends $%d.%02d at list price", c/100, c%100))
	}
	if len(ends) == 0 {
		return ""
	}
	if stall > 0 {
		ends = append(ends, "waits more than "+shortDuration(stall)+" for one sandbox command to return")
	}
	list := ends[0]
	switch n := len(ends); {
	case n == 2:
		list += " or " + ends[1]
	case n > 2:
		list = strings.Join(ends[:n-1], ", ") + ", or " + ends[n-1]
	}
	return "Each turn ends if it " + list + ". Before a limit is reached, put what you have found in your " +
		"reply and say what is left undone."
}

// withLimitsNote returns out with note after its message's text, a blank line between, or out as it is when note is
// "". out is the first send to reach an untold session: one message, never the answer to a pause, since a session
// that paused has taken a message.
func withLimitsNote(out []Outbound, note string) []Outbound {
	if note == "" {
		return out
	}
	for i, o := range out {
		if o.Message != nil {
			out[i] = UserMessage(*o.Message + "\n\n" + note)
		}
	}
	return out
}

// shortDuration writes d as Go does, without its zero minutes and seconds: 1h, 1h30m, 10m, 1m30s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// turnState is what one turn has seen of the session.
type turnState struct {
	ec                 *a2asrv.ExecutorContext
	session            string
	started            bool              // the session has run since the send; an idle before that is stale
	names              map[string]string // tool-use event ID -> tool name
	asks               map[string]Event  // tool uses waiting on a person, by event ID
	running            map[string]bool   // tool uses the session runs, waiting on their result, by event ID
	sandbox            map[string]bool   // tool uses the sandbox runs this turn, kept after their results: a later idle may still name them
	resuming           bool              // an ignored requires_action idle is awaiting the session to resume; keeps stall timer armed
	resumedSinceResult bool              // status_running arrived after the last tool result, so a trailing idle does not re-arm resuming
	// awaitEcho is set, for a turn that sends a user.message, until the stream delivers that message's echo: every
	// event before it is another's, and is not translated (translate).
	awaitEcho bool
	// threadIdled and threadAtBudget record the thread idles since the session last ran: whether one came, and whether
	// one said budget_reached.
	threadIdled, threadAtBudget bool
	// pending is what the turn leaves for CMA to resume (pendingState), once it ends: unknown until the session settles
	// with an idle or ends, which translate records.
	pending pendingState
	// canceled is set by Cancel before it interrupts the session; nil reads as not canceled.
	canceled *atomic.Bool
	// abort is closed when the owner is removed; nil never is.
	abort <-chan struct{}
	// limit is the owner's time limit of a turn: past it, the adapter interrupts the session and fails the turn. Zero
	// is none.
	limit time.Duration
	log   *slog.Logger
}

// sessionEvents reads a session's stream on a goroutine of its own, so that a turn can wait on its events and on timers
// at once.
type sessionEvents struct {
	stream EventStream
	// c delivers the stream's events, and is closed once the stream ends.
	c    chan Event
	stop chan struct{}
}

// readEvents starts reading stream. The caller closes the reader before it closes the stream.
func readEvents(stream EventStream) *sessionEvents {
	s := &sessionEvents{stream: stream, c: make(chan Event), stop: make(chan struct{})}
	go func() {
		defer close(s.c)
		for stream.Next() {
			select {
			case s.c <- stream.Current():
			case <-s.stop:
				return
			}
		}
	}()
	return s
}

// err is the error that ended the stream, once c is closed; one that ended cleanly ended before the turn did.
func (s *sessionEvents) err() error {
	if err := s.stream.Err(); err != nil {
		return err
	}
	return errors.New("session stream ended before the turn did")
}

func (s *sessionEvents) close() { close(s.stop) }

// follow translates the session's events until the turn settles, sending a working update after each silence of
// keepalive.
func (e *Executor) follow(ctx context.Context, events *sessionEvents, t *turnState, yield func(a2a.Event, error) bool) {
	tick := time.NewTicker(e.keepalive())
	defer tick.Stop()
	// stall fires ToolResultTimeout after the last event; it ends the turn while a sandbox tool result is awaited or
	// an ignored trailing requires_action idle is waiting for the session to resume.
	var stall <-chan time.Time
	var stallTimer *time.Timer
	if e.ToolResultTimeout > 0 {
		stallTimer = time.NewTimer(e.ToolResultTimeout)
		defer stallTimer.Stop()
		stall = stallTimer.C
	}
	// deadline fires t.limit after the turn started following its session; no event resets it.
	var deadline <-chan time.Time
	if t.limit > 0 {
		limit := time.NewTimer(t.limit)
		defer limit.Stop()
		deadline = limit.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.abort:
			t.log.Info("the agent was removed; ending its turn")
			if err := e.Sessions.Send(context.WithoutCancel(ctx), t.session, Outbound{Interrupt: true}); err != nil {
				t.log.Warn("interrupt the session of a removed agent", "error", err)
			}
			yield(t.status(a2a.TaskStateFailed, agentRemovedText), nil)
			return
		case <-tick.C:
			if !yield(a2a.NewStatusUpdateEvent(t.ec, a2a.TaskStateWorking, nil), nil) {
				return
			}
		case <-deadline:
			t.log.Warn("the turn ran past its time limit; interrupting the session", "limit", t.limit)
			if err := e.Sessions.Send(context.WithoutCancel(ctx), t.session, Outbound{Interrupt: true}); err != nil {
				t.log.Warn("interrupt a session past its turn's time limit", "error", err)
			}
			failed := t.status(a2a.TaskStateFailed, fmt.Sprintf("The agent ran past its turn limit of %s, so the adapter interrupted it.", t.limit))
			// The code selects Agent Kourier's timeout notice, as a stall's does; the limit tells the two apart in the metrics.
			failed.Status.Message.Metadata = map[string]any{codeKey: codeTimeout, limitKey: limitTimeout}
			yield(failed, nil)
			return
		case <-stall:
			if len(t.running) == 0 && !t.resuming {
				stallTimer.Reset(e.ToolResultTimeout)
				continue
			}
			var msg string
			if len(t.running) == 0 {
				t.log.Warn("session did not resume after sandbox tool results; interrupting the session", "timeout", e.ToolResultTimeout)
				msg = fmt.Sprintf("The session did not resume for %s after its sandbox tool results arrived, "+
					"so the adapter interrupted it.", e.ToolResultTimeout)
			} else {
				t.log.Warn("no tool result; interrupting the session", "timeout", e.ToolResultTimeout, "tool_uses", len(t.running))
				msg = fmt.Sprintf("No result from the agent's sandbox for %s, so the adapter "+
					"interrupted the session. The sandbox may not have started: check the environment's capacity.", e.ToolResultTimeout)
			}
			if err := e.Sessions.Send(context.WithoutCancel(ctx), t.session, Outbound{Interrupt: true}); err != nil {
				t.log.Warn("interrupt a stalled session", "error", err)
			}
			failed := t.status(a2a.TaskStateFailed, msg)
			// Agent Kourier shows a backend's failure only as a fixed notice; this code selects its timeout notice.
			failed.Status.Message.Metadata = map[string]any{codeKey: codeTimeout}
			yield(failed, nil)
			return
		case ev, ok := <-events.c:
			if !ok {
				t.log.Warn("session stream ended", "error", events.err())
				yield(t.status(a2a.TaskStateFailed, "The connection to the agent's session was lost."), nil)
				return
			}
			tick.Reset(e.keepalive())
			if stallTimer != nil {
				stallTimer.Reset(e.ToolResultTimeout)
			}
			out, done := t.translate(ev)
			for _, o := range out {
				if !yield(o, nil) {
					return
				}
			}
			if done {
				return
			}
		}
	}
}

// translate returns the A2A events for one session event, and whether the turn has ended or paused.
//
// A turn that sends a user.message translates only from that message's echo on (awaitEcho). Whatever the stream
// delivers before it is another's: an idle from before the message, such as the stray end_turn idle that a raise of a
// session stopped at its budget brings, or the output of work CMA resumed before taking the message. The echo is
// matched by its type and its order, the first user.message the stream delivers, not by its event ID: Sessions.Send
// returns no ID, the IDs of the API's answer to a send have not been checked against the stream's, and only a client
// sends a user.message; the stream opens before the send and delivers only later events, and Agent Kourier sends a
// context one message at a time (internal/session/accept.go), which the adapter does not enforce for other clients.
// Nor is it matched by its text, which the API could normalize: a turn that never saw its echo would wait until
// its stream closed. A session.error and a session's end pass before the echo too, so that the turn logs the first and
// ends on the second, and so does an idle that says the session has stopped without taking the message (stopsUntaken),
// on which the turn ends as it would after the echo. A turn that answers a paused task sends no user.message, and is
// not gated: it resumes a session paused on the call it answers, with nothing before it.
func (t *turnState) translate(ev Event) ([]a2a.Event, bool) {
	if t.awaitEcho {
		switch ev.Type {
		case evUserMessage:
			t.awaitEcho = false
			t.ran() // the session has taken the message: what follows is the turn's
			return nil, false
		case evStatusIdle:
			if !t.started || ev.StopReason == nil {
				return nil, false
			}
			if t.canceled != nil && t.canceled.Load() {
				// As after the echo, but the mark stays unknown: the idle may not be the interrupt's.
				return []a2a.Event{a2a.NewStatusUpdateEvent(t.ec, a2a.TaskStateCanceled, nil)}, true
			}
			if !stopsUntaken(ev.StopReason) {
				return nil, false
			}
		case evSessionError, evStatusTerminated, evStatusRunning, evThreadStatusIdle:
		default:
			return nil, false
		}
	}
	switch ev.Type {
	case evStatusRunning:
		t.ran()
	case evThreadStatusIdle:
		t.threadIdled = true
		if ev.StopReason != nil && ev.StopReason.Type == stopBudgetReached {
			t.threadAtBudget = true
		}
	case evAgentMessage:
		t.started = true
		t.resuming = false
		if text := blocksText(ev.Content); text != "" {
			return []a2a.Event{a2a.NewArtifactEvent(t.ec, a2a.NewTextPart(text))}, false
		}
	case evAgentToolUse, evAgentMCPToolUse:
		t.started = true
		t.resuming = false
		t.names[ev.ID] = ev.Name
		switch {
		case ev.EvaluatedPermission == permissionAsk:
			t.asks[ev.ID] = ev
		case ev.EvaluatedPermission != permissionDeny && ev.Type == evAgentToolUse:
			t.running[ev.ID] = true // a built-in tool, run in the sandbox; an MCP tool runs elsewhere
			t.sandbox[ev.ID] = true
		}
		return []a2a.Event{a2a.NewArtifactEvent(t.ec, functionCall(ev))}, false
	case evAgentToolResult, evUserToolResult, evAgentMCPResult:
		id := ev.ToolUseID
		if ev.Type == evAgentMCPResult {
			id = ev.MCPToolUseID
		}
		delete(t.asks, id)
		delete(t.running, id)
		t.resumedSinceResult = false
		return []a2a.Event{a2a.NewArtifactEvent(t.ec, functionResponse(id, t.names[id], ev))}, false
	case evSessionError:
		if ev.Error != nil {
			t.log.Warn("session error", "type", ev.Error.Type, "message", ev.Error.Message)
		}
	case evStatusTerminated:
		t.pending = pendingNone // the session takes no turn again
		return []a2a.Event{t.status(a2a.TaskStateFailed, "The agent's session ended.")}, true
	case evStatusIdle:
		if !t.started || ev.StopReason == nil {
			return nil, false
		}
		// After a cancel, the session idles because of its interrupt: the turn ends canceled, whichever of this update
		// and the cancel's own reaches the task first, so the cancel never loses to a completion it caused.
		if t.canceled != nil && t.canceled.Load() {
			t.pending = pendingNone
			return []a2a.Event{a2a.NewStatusUpdateEvent(t.ec, a2a.TaskStateCanceled, nil)}, true
		}
		switch ev.StopReason.Type {
		case stopEndTurn:
			t.pending = pendingNone
			return []a2a.Event{a2a.NewStatusUpdateEvent(t.ec, a2a.TaskStateCompleted, nil)}, true
		case stopRequiresAction:
			// On a self-hosted environment the session also idles on the calls its sandbox runs, until the worker
			// posts their results: those are waits, not questions for a person. In multi-agent sessions a trailing
			// idle can still name a sandbox call whose tool result just arrived on the stream, so match every
			// sandbox call of the turn, not only those still in running.
			var ask []string
			for _, id := range ev.StopReason.EventIDs {
				if !t.sandbox[id] {
					ask = append(ask, id)
				}
			}
			if len(ask) == 0 && len(ev.StopReason.EventIDs) > 0 {
				if !t.resumedSinceResult {
					t.resuming = true
				}
				return nil, false
			}
			// The session waits on the caller: its next turn answers the pause, or a new message, with nothing left.
			t.pending = pendingNone
			pause, err := t.approvalRequest(ask)
			if err != nil {
				t.log.Warn("unanswerable pause", "reason", err)
				return []a2a.Event{t.status(a2a.TaskStateFailed, "The agent is waiting on an action this adapter cannot answer.")}, true
			}
			return []a2a.Event{pause}, true
		default:
			failed := t.status(a2a.TaskStateFailed, "The agent stopped: "+ev.StopReason.Type+".")
			t.pending = pendingNone
			if ev.StopReason.Type == stopBudgetReached {
				// The session reached its budget: the turn's spend limit. The code names it for the metrics.
				failed.Status.Message.Metadata = map[string]any{codeKey: codeBudget}
				// Work is left unless a thread idle said the turn had ended; with no thread idle the adapter cannot tell,
				// and takes the safe path.
				if t.threadAtBudget || !t.threadIdled {
					t.pending = pendingWork
				}
			}
			return []a2a.Event{failed}, true
		}
	}
	return nil, false
}

// stopsUntaken reports whether an idle before the echo, for reason, ends the turn: whether the session has stopped with
// the message in its queue. A turn that ignored such an idle would wait until its stream closed, which took about ten
// minutes the one time it was seen (2026-12-14), and then fail with a text about the connection.
//
// translate asks it only for an idle after a status_running on this stream. The stream opens before the send, so an
// idle with no running before it may be from before the message, and the session then runs and takes the message.
//
//   - end_turn does not: earlier work ended, or a raise of the budget brought the idle, and the message comes next.
//   - requires_action does not, whoever the call is for: the turn cannot tell a call that an earlier turn left to the
//     sandbox, after whose result the session goes on, from one that waits on a person.
//   - retries_exhausted does: the session stays idle and keeps the message for a later turn (seen live, 2026-12-14, and
//     documented by the SDK v2.21.0).
//   - budget_reached does: the next turn raises the budget.
//   - refusal, and a reason the adapter does not know, do, as after the echo: they are not known to go on.
func stopsUntaken(reason *StopReason) bool {
	return reason.Type != stopEndTurn && reason.Type != stopRequiresAction
}

// ran records that the session runs: a status_running, or the echo of the turn's message.
func (t *turnState) ran() {
	t.started = true
	t.resuming = false
	t.resumedSinceResult = true
	t.threadIdled, t.threadAtBudget = false, false
}

// status is a status update with an agent message.
func (t *turnState) status(state a2a.TaskState, text string) *a2a.TaskStatusUpdateEvent {
	return a2a.NewStatusUpdateEvent(t.ec, state, a2a.NewMessageForTask(a2a.MessageRoleAgent, t.ec, a2a.NewTextPart(text)))
}

// hitlTool is a tool call in a HITL tool_approval_request.
type hitlTool struct {
	ID     string         `json:"id"`
	CallID string         `json:"call_id"`
	Name   string         `json:"name"`
	Args   map[string]any `json:"args"`
}

// approvalRequest is the input-required update for the tool calls the session waits on. Each must be a tool use this
// turn saw ask for a decision; anything else (a custom tool, a call from before the stream opened) cannot be answered.
func (t *turnState) approvalRequest(ids []string) (*a2a.TaskStatusUpdateEvent, error) {
	if len(ids) == 0 {
		return nil, errors.New("requires_action names no events")
	}
	tools := make([]hitlTool, 0, len(ids))
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		ev, ok := t.asks[id]
		if !ok {
			return nil, fmt.Errorf("event %s is not a tool call waiting on approval", id)
		}
		tools = append(tools, hitlTool{ID: ev.ID, CallID: ev.ID, Name: ev.Name, Args: inputArgs(ev.Input)})
		names = append(names, ev.Name)
	}
	msg := a2a.NewMessageForTask(a2a.MessageRoleAgent, t.ec, a2a.NewTextPart("Approve "+strings.Join(names, ", ")+"?"))
	msg.Extensions = []string{HITLExtension}
	payload, err := toMap(map[string]any{"type": "tool_approval_request", "tools": tools})
	if err != nil {
		return nil, err
	}
	msg.Metadata = map[string]any{HITLExtension: payload}
	return a2a.NewStatusUpdateEvent(t.ec, a2a.TaskStateInputRequired, msg), nil
}

// pendingTools reads the tool calls a paused task asked about from its status message.
func pendingTools(task *a2a.Task) ([]hitlTool, error) {
	msg := task.Status.Message
	if msg == nil {
		return nil, fmt.Errorf("%w: paused task has no request", a2a.ErrInvalidParams)
	}
	var req struct {
		Type  string     `json:"type"`
		Tools []hitlTool `json:"tools"`
	}
	if err := fromAny(msg.Metadata[HITLExtension], &req); err != nil || req.Type != "tool_approval_request" || len(req.Tools) == 0 {
		return nil, fmt.Errorf("%w: paused task has no tool approval request", a2a.ErrInvalidParams)
	}
	return req.Tools, nil
}

type decision struct {
	Approved bool
	Reason   string
}

// approvals reads a HITL tool_approval_response from the message. Plain text never approves a tool call.
func approvals(msg *a2a.Message) (map[string]decision, error) {
	var resp struct {
		Type      string `json:"type"`
		Approvals []struct {
			ID       string `json:"id"`
			Approved bool   `json:"approved"`
			Reason   string `json:"rejection_reason"`
		} `json:"approvals"`
	}
	if err := fromAny(msg.Metadata[HITLExtension], &resp); err != nil || resp.Type != "tool_approval_response" {
		return nil, fmt.Errorf("%w: a tool approval needs a tool_approval_response", a2a.ErrInvalidParams)
	}
	out := make(map[string]decision, len(resp.Approvals))
	for _, a := range resp.Approvals {
		if _, twice := out[a.ID]; twice || a.ID == "" {
			return nil, fmt.Errorf("%w: a tool call is decided twice or without an id", a2a.ErrInvalidParams)
		}
		out[a.ID] = decision{Approved: a.Approved, Reason: a.Reason}
	}
	return out, nil
}

// functionCall is a tool call as Google ADK's A2A converter writes it, which Agent Kourier renders as a tool call.
func functionCall(ev Event) *a2a.Part {
	p := a2a.NewDataPart(map[string]any{"id": ev.ID, "name": ev.Name, "args": inputArgs(ev.Input)})
	p.Metadata = map[string]any{"adk_type": "function_call"}
	return p
}

// functionResponse is a tool result as ADK writes it. Long output is cut to maxToolResultLength runes.
func functionResponse(id, name string, ev Event) *a2a.Part {
	out := blocksText(ev.Content)
	if r := []rune(out); len(r) > maxToolResultLength {
		out = string(r[:maxToolResultLength]) + "…"
	}
	resp := map[string]any{"output": out}
	if ev.IsError {
		resp["is_error"] = true
	}
	p := a2a.NewDataPart(map[string]any{"id": id, "name": name, "response": resp})
	p.Metadata = map[string]any{"adk_type": "function_response"}
	return p
}

func blocksText(blocks []ContentBlock) string {
	var b strings.Builder
	for _, c := range blocks {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

// inputArgs is a tool's input as an object; input that is not one is kept under "input".
func inputArgs(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil && m != nil {
		return m
	}
	var v any
	_ = json.Unmarshal(raw, &v)
	return map[string]any{"input": v}
}

func toMap(v any) (map[string]any, error) {
	var m map[string]any
	return m, fromAny(v, &m)
}

func fromAny(v any, out any) error {
	if v == nil {
		return errors.New("missing")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

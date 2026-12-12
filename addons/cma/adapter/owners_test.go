package adapter

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"

	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
	kitstore "github.com/agentkourier/agent-kourier/addons/kit/store"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
)

// Two ClaudeManagedAgents' owners, beside the legacy agent's auth.Caller, and one the executor never serves.
var (
	ownerA        = ManagedOwner("team-a", "reviewer", "uid-a")
	ownerB        = ManagedOwner("team-b", "reviewer", "uid-b")
	ownerUnserved = ManagedOwner("team-c", "gone", "uid-c")
)

// testOwnerHeader carries, in these tests, the owner a request runs as.
const testOwnerHeader = "X-Test-Owner"

// byHeader is a caller check that runs each request as the owner its testOwnerHeader names, as an agent's own check
// runs its callers as its owner.
type byHeader struct{}

func (byHeader) Verify(r *http.Request) (string, error) {
	if owner := r.Header.Get(testOwnerHeader); owner != "" {
		return owner, nil
	}
	return "", auth.ErrMissing
}

// asOwner sends each request as an owner.
type asOwner string

func (o asOwner) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(testOwnerHeader, string(o))
	return http.DefaultTransport.RoundTrip(r)
}

// ownersExec is an executor that serves the legacy agent, ownerA on agent_a and ownerB on agent_b, behind byHeader,
// with its store, its telemetry and its clock.
type ownersExec struct {
	*Executor
	st  *store.Store
	tel *telemetry.Telemetry
	clk *clock
	url string
}

func newOwnersExec(t *testing.T, fake *fakeBackend) *ownersExec {
	t.Helper()
	clk := newClock()
	st := newStore(t, clk.now)
	tel := newTelemetry(t, nil)
	exec := legacyExec(fake, &Executor{Store: st, IdleTTL: time.Hour, now: clk.now})
	exec.ServeOwner(ownerA, fake.agent("agent_a", "env_a"))
	exec.ServeOwner(ownerB, fake.agent("agent_b", "env_b"))
	var err error
	if exec.Metrics, err = NewMetrics(tel, exec, nil); err != nil {
		t.Fatal(err)
	}
	return &ownersExec{Executor: exec, st: st, tel: tel, clk: clk, url: serveAs(t, exec, st, tel, byHeader{}, nil)}
}

// client is an A2A client that calls as owner.
func (o *ownersExec) client(t *testing.T, owner string) *a2aclient.Client {
	t.Helper()
	return dial(t, o.url, asOwner(owner))
}

// sessionOf is the session the store names for owner's context, or "".
func (o *ownersExec) sessionOf(t *testing.T, owner, contextID string) string {
	t.Helper()
	all, err := o.st.Sessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.Owner == owner && s.ContextID == contextID {
			return s.SessionID
		}
	}
	return ""
}

// contextsOf are owner's stored contexts, with a session or not, by context ID.
func (o *ownersExec) contextsOf(t *testing.T, owner string) map[string]kitstore.Context {
	t.Helper()
	all, err := o.st.Contexts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]kitstore.Context{}
	for _, c := range all {
		if c.Owner == owner {
			out[c.ContextID] = c
		}
	}
	return out
}

// put stores owner's context's session, seeded in the fake beforehand as the test needs.
func (o *ownersExec) put(t *testing.T, owner, contextID, session string) {
	t.Helper()
	if err := o.st.PutSession(t.Context(), store.Session{Owner: owner, ContextID: contextID, SessionID: session, LastActive: o.clk.now()}); err != nil {
		t.Fatal(err)
	}
}

// waitUntil waits for cond, or fails the test naming what.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %s", what, waitLimit)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// streamed is how a message sent in the background ended: the last status its stream carried, or the error that ended
// it.
type streamed struct {
	status *a2a.TaskStatusUpdateEvent
	err    error
}

// streamAsync sends msg in a goroutine and reports its stream's last status.
func streamAsync(ctx context.Context, h *a2aclient.Client, msg *a2a.Message) <-chan streamed {
	return streamSeen(ctx, h, msg, func(a2a.Event) {})
}

// streamSeen is streamAsync with seen called on each event of the stream.
func streamSeen(ctx context.Context, h *a2aclient.Client, msg *a2a.Message, seen func(a2a.Event)) <-chan streamed {
	done := make(chan streamed, 1)
	go func() {
		var last streamed
		for ev, err := range h.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: msg}) {
			if err != nil {
				last.err = err
				break
			}
			if s, ok := ev.(*a2a.TaskStatusUpdateEvent); ok {
				last.status = s
			}
			seen(ev)
		}
		done <- last
	}()
	return done
}

// holdAsync starts a turn kitScript holds, and returns once the turn has said something, with how its stream ends. By
// then the executor's map has the turn's session and the session has taken the message. The store having the session
// says neither: the executor stores a new session before it maps it, and the fake drops what a test publishes before
// the turn's stream is open.
func holdAsync(ctx context.Context, t *testing.T, h *a2aclient.Client, contextID string) <-chan streamed {
	t.Helper()
	said := make(chan struct{})
	var once sync.Once
	done := streamSeen(ctx, h, userText(contextID, "hold"), func(ev a2a.Event) {
		if _, ok := ev.(*a2a.TaskArtifactUpdateEvent); ok {
			once.Do(func() { close(said) })
		}
	})
	select {
	case <-said:
	case r := <-done:
		t.Fatalf("%s's held turn ended %v (status %+v) before it said anything", contextID, r.err, r.status)
	case <-time.After(waitLimit):
		t.Fatalf("%s's held turn said nothing within %s", contextID, waitLimit)
	}
	return done
}

func ended(t *testing.T, done <-chan streamed, what string) streamed {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(waitLimit):
		t.Fatalf("%s did not end within %s", what, waitLimit)
	}
	return streamed{}
}

// turnsOf is how many turns run here for owner.
func (e *Executor) turnsOf(owner string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, turn := range e.running {
		if turn.owner == owner {
			n++
		}
	}
	return n
}

// Two owners' contexts with one context ID are two sessions, each of its owner's agent: neither owner's turn reaches
// the other's session, and neither sees the other's task. A ClaudeManagedAgent's session carries its owner; the legacy
// agent's carries none, as an earlier release's did.
func TestTwoOwnersWithOneContextIDGetTwoSessions(t *testing.T) {
	fake := newFake(script(say("ok"), idle(stopEndTurn)))
	o := newOwnersExec(t, fake)
	tasks := map[string]*a2a.Task{}
	for _, owner := range []string{auth.Caller, ownerA, ownerB} {
		task, _ := turn(t, o.client(t, owner), userText("shared", "hi"))
		if task.Status.State != a2a.TaskStateCompleted {
			t.Fatalf("%s's turn = %s, want completed", owner, task.Status.State)
		}
		tasks[owner] = task
	}
	if n := fake.sessionCount(); n != 3 {
		t.Fatalf("sessions created = %d, want one per owner", n)
	}
	for owner, want := range map[string]fakeSession{
		auth.Caller: {contextID: "shared", agentID: fakeAgentID, environmentID: fakeEnvironmentID},
		ownerA:      {contextID: "shared", owner: ownerA, agentID: "agent_a", environmentID: "env_a"},
		ownerB:      {contextID: "shared", owner: ownerB, agentID: "agent_b", environmentID: "env_b"},
	} {
		id := o.sessionOf(t, owner, "shared")
		if got := fake.created(t, id); got != want {
			t.Errorf("%s's session %s = %+v, want %+v", owner, id, got, want)
		}
	}
	sessions := map[string]int{}
	for _, s := range fake.sentEvents() {
		sessions[s.session]++
	}
	if len(sessions) != 3 {
		t.Errorf("messages by session = %v, want one in each", sessions)
	}
	if _, err := o.client(t, ownerB).GetTask(t.Context(), &a2a.GetTaskRequest{ID: tasks[ownerA].ID}); err == nil {
		t.Error("ownerB read ownerA's task")
	}
	again, _ := turn(t, o.client(t, ownerA), userText("shared", "again"))
	if again.Status.State != a2a.TaskStateCompleted || fake.sessionCount() != 3 {
		t.Fatalf("ownerA's second turn = %s with %d sessions, want completed in its own session", again.Status.State, fake.sessionCount())
	}
	wantSeries(t, o.tel, map[string]string{
		`agentkourier_cma_agent_turns_total{agent="team-a/reviewer",outcome="completed"}`: "2",
		`agentkourier_cma_agent_turns_total{agent="legacy",outcome="completed"}`:          "1",
		`agentkourier_cma_agent_sessions{agent="team-b/reviewer"}`:                        "1",
		`agentkourier_cma_agents{state="served"}`:                                         "3",
	})
}

// A restore reconciles each owner's contexts with its own sessions alone: an owner whose listing is empty has its
// contexts forgotten, with their tasks, while the others keep theirs.
func TestRestoreForgetsOnlyTheContextsOfTheOwnerWithNoSessions(t *testing.T) {
	fake := newFake(script(say("ok"), idle(stopEndTurn)))
	o := newOwnersExec(t, fake)
	now := o.clk.now()
	fake.seed("sesn_legacy", "c1", now)
	fake.seedAs("sesn_a", "c1", ownerA, "agent_a", "env_a", now)
	o.put(t, auth.Caller, "c1", "sesn_legacy")
	o.put(t, ownerA, "c1", "sesn_a")
	o.put(t, ownerB, "c1", "sesn_b1")
	o.put(t, ownerB, "c2", "sesn_b2")
	for owner, id := range map[string]a2a.TaskID{auth.Caller: "legacy-task", ownerA: "a-task", ownerB: "b-task"} {
		if _, err := o.st.Create(as(t.Context(), owner), &a2a.Task{ID: id, ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}); err != nil {
			t.Fatal(err)
		}
	}
	o.clk.advance(time.Second)
	if err := o.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if got := fake.archivedSessions(); len(got) != 0 {
		t.Errorf("archived %v, want nothing", got)
	}
	if got := o.sessionOf(t, auth.Caller, "c1"); got != "sesn_legacy" {
		t.Errorf("the legacy agent's c1 = %q, want sesn_legacy", got)
	}
	if got := o.sessionOf(t, ownerA, "c1"); got != "sesn_a" {
		t.Errorf("ownerA's c1 = %q, want sesn_a", got)
	}
	if got := o.contextsOf(t, ownerB); len(got) != 0 {
		t.Errorf("ownerB's contexts = %+v, want none", got)
	}
	for owner, id := range map[string]a2a.TaskID{auth.Caller: "legacy-task", ownerA: "a-task", ownerB: "b-task"} {
		_, err := o.st.Get(as(t.Context(), owner), id)
		if kept := owner != ownerB; kept != (err == nil) {
			t.Errorf("%s's task: %v, want kept %v", owner, err, kept)
		}
	}
	if n := o.Contexts(); n != 2 {
		t.Errorf("contexts mapped = %d, want the legacy agent's and ownerA's", n)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-b/reviewer",reason="gone"}`: "2"})
	turn(t, o.client(t, ownerA), userText("c1", "again"))
	if sent := fake.sentEvents(); len(sent) != 1 || sent[0].session != "sesn_a" {
		t.Fatalf("sent = %+v, want ownerA's message in sesn_a", sent)
	}
}

// A session an owner has on another agent or environment than the one it is served on is archived as superseded, and
// the context that stored it is forgotten: its next turn starts a session on the owner's agent.
func TestRestoreArchivesATaggedSessionOnTheWrongAgent(t *testing.T) {
	fake := newFake(script(say("ok"), idle(stopEndTurn)))
	o := newOwnersExec(t, fake)
	fake.seedAs("sesn_old_agent", "c1", ownerA, "agent_old", "env_a", o.clk.now())
	fake.seedAs("sesn_old_env", "c2", ownerA, "agent_a", "env_old", o.clk.now())
	o.put(t, ownerA, "c1", "sesn_old_agent")
	if err := o.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	got := fake.archivedSessions()
	slices.Sort(got)
	if !slices.Equal(got, []string{"sesn_old_agent", "sesn_old_env"}) {
		t.Fatalf("archived %v, want both sessions off ownerA's agent and environment", got)
	}
	if c := o.contextsOf(t, ownerA); len(c) != 0 {
		t.Fatalf("ownerA's contexts = %+v, want c1 forgotten", c)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="superseded"}`: "2"})
	turn(t, o.client(t, ownerA), userText("c1", "again"))
	if s := fake.created(t, o.sessionOf(t, ownerA, "c1")); s.agentID != "agent_a" {
		t.Fatalf("c1's new session = %+v, want one on agent_a", s)
	}
}

// The stored contexts of an owner the executor does not serve are archived, with that owner's other listed sessions,
// and forgotten. The sessions of an owner with no stored context, and a session without an owner on another agent than
// the legacy one, are another install's, and left alone.
func TestRestoreArchivesTheContextsOfAnUnservedOwner(t *testing.T) {
	fake := newFake(nil)
	o := newOwnersExec(t, fake)
	now := o.clk.now()
	fake.seedAs("sesn_c1", "c1", ownerUnserved, "agent_c", "env_c", now)
	fake.seedAs("sesn_c_unstored", "c9", ownerUnserved, "agent_c", "env_c", now)
	fake.seedAs("sesn_other_install", "c1", ManagedOwner("team-d", "elsewhere", "uid-d"), "agent_d", "env_d", now)
	fake.seedAs("sesn_other_legacy", "c1", "", "agent_other", fakeEnvironmentID, now)
	o.put(t, ownerUnserved, "c1", "sesn_c1")
	o.put(t, ownerUnserved, "c2", "sesn_c2_gone") // CMA no longer lists it
	if err := o.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	got := fake.archivedSessions()
	slices.Sort(got)
	if !slices.Equal(got, []string{"sesn_c1", "sesn_c2_gone", "sesn_c_unstored"}) {
		t.Fatalf("archived %v, want the unserved owner's sessions alone", got)
	}
	if c := o.contextsOf(t, ownerUnserved); len(c) != 0 {
		t.Fatalf("the unserved owner's contexts = %+v, want none", c)
	}
	if n := o.Contexts(); n != 0 {
		t.Errorf("contexts mapped = %d, want none", n)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-c/gone",reason="removed"}`: "3"})
}

// A store an earlier release wrote, whose contexts are the legacy agent's and whose sessions carry no owner, restores
// as it did: each context keeps its session, a paused task survives, and its context's next turn runs in its session.
func TestAPreUpgradeStoreRestoresUnchanged(t *testing.T) {
	fake := newFake(approvalScript)
	o := newOwnersExec(t, fake)
	now := o.clk.now()
	fake.seed("sesn_1", "c1", now)
	fake.seed("sesn_2", "c2", now)
	o.put(t, auth.Caller, "c1", "sesn_1")
	o.put(t, auth.Caller, "c2", "sesn_2")
	if _, err := o.st.Create(kourier(t.Context()), &a2a.Task{ID: "paused", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}); err != nil {
		t.Fatal(err)
	}
	before, err := o.st.Sessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	after, err := o.st.Sessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(before, after, func(a, b store.Session) bool {
		return a == b || a.LastActive.Equal(b.LastActive) && a.SessionID == b.SessionID && a.ContextID == b.ContextID && a.Owner == b.Owner
	}) {
		t.Fatalf("stored sessions %+v after the restore, want %+v", after, before)
	}
	if got := fake.archivedSessions(); len(got) != 0 {
		t.Fatalf("archived %v, want nothing", got)
	}
	if _, err := o.st.Get(kourier(t.Context()), "paused"); err != nil {
		t.Fatalf("the paused task: %v, want kept", err)
	}
	turn(t, o.client(t, auth.Caller), userText("c1", "clean up"))
	if sent := fake.sentEvents(); len(sent) != 1 || sent[0].session != "sesn_1" || fake.sessionCount() != 0 {
		t.Fatalf("sent = %+v with %d sessions created, want c1's message in sesn_1", sent, fake.sessionCount())
	}
}

// One owner at its bound of running turns is answered busy, and counted so, while another owner's message is
// admitted; once its turn ends, the first owner's next message is admitted too.
func TestAnOwnerAtItsBoundIsBusyWhileAnotherIsAdmitted(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	o.MaxRunningTurns = 1
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	a := o.client(t, ownerA)
	held := streamAsync(ctx, a, userText("a1", "hold"))
	waitUntil(t, "ownerA's turn to start", func() bool { return len(fake.sentEvents()) == 1 })

	var busy error
	for _, err := range a.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: userText("a2", "hello")}) {
		if err != nil {
			busy = err
		}
	}
	if !errors.Is(busy, a2a.ErrUnsupportedOperation) {
		t.Fatalf("ownerA's second message = %v, want busy (-32004)", busy)
	}
	if done, _ := turn(t, o.client(t, ownerB), userText("b1", "hello")); done.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("ownerB's turn while ownerA is at its bound = %s, want completed", done.Status.State)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_busy_total{agent="team-a/reviewer"}`: "1"})
	if got := series(t, o.tel, `agentkourier_cma_agent_busy_total{agent="team-b/reviewer"}`); got != "" {
		t.Errorf("ownerB busy = %s, want none", got)
	}

	fake.publish(o.sessionOf(t, ownerA, "a1"), idle(stopEndTurn))
	if r := ended(t, held, "ownerA's held turn"); r.err != nil || r.status.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("ownerA's held turn = %+v", r)
	}
	waitUntil(t, "ownerA's place to be released", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return o.agents[ownerA].admitted == 0
	})
	if done, _ := turn(t, a, userText("a2", "hello")); done.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("ownerA's message after its turn ended = %s, want completed", done.Status.State)
	}
}

// RemoveOwner ends the owner's running turn failed, with fixed text, archives each of its sessions (a paused task's at
// once, whose task is then gone) and forgets every stored context of it, one with no session too; another owner's
// running turn completes, and its sessions and contexts stay. The removed owner's next message creates nothing.
func TestRemoveOwnerLetsGoOfEverythingTheOwnerHasAlone(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	a, b := o.client(t, ownerA), o.client(t, ownerB)
	paused, _ := turn(t, a, userText("a-paused", "clean up"))
	if paused.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("ownerA's paused turn = %s", paused.Status.State)
	}
	turn(t, a, userText("a-idle", "hello"))
	if err := o.st.TouchContext(as(t.Context(), ownerA), "a-nosession"); err != nil {
		t.Fatal(err)
	}
	turn(t, b, userText("b-idle", "hello"))
	heldA := holdAsync(ctx, t, a, "a-running")
	heldB := holdAsync(ctx, t, b, "b-running")
	sessionsA := []string{o.sessionOf(t, ownerA, "a-paused"), o.sessionOf(t, ownerA, "a-idle"), o.sessionOf(t, ownerA, "a-running")}
	sessionsB := []string{o.sessionOf(t, ownerB, "b-idle"), o.sessionOf(t, ownerB, "b-running")}
	created := fake.sessionCount()
	o.clk.advance(time.Second) // the store deletes the tasks updated before the removal

	if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
		t.Fatalf("RemoveOwner: %v", err)
	}
	r := ended(t, heldA, "ownerA's running turn")
	if r.err != nil || r.status == nil || r.status.Status.State != a2a.TaskStateFailed || r.status.Status.Message == nil ||
		statusText(&a2a.Task{Status: r.status.Status}) != agentRemovedText {
		t.Fatalf("ownerA's running turn ended %v (status %+v), want failed saying %q", r.err, r.status, agentRemovedText)
	}
	waitUntil(t, "ownerA's contexts to be forgotten", func() bool { return len(o.contextsOf(t, ownerA)) == 0 })
	archived := fake.archivedSessions()
	slices.Sort(archived)
	slices.Sort(sessionsA)
	if !slices.Equal(archived, sessionsA) {
		t.Fatalf("archived %v, want ownerA's sessions %v alone", archived, sessionsA)
	}
	if _, err := o.st.Get(as(t.Context(), ownerA), paused.ID); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Errorf("ownerA's paused task: %v, want it gone", err)
	}

	fake.publish(sessionsB[1], idle(stopEndTurn))
	if r := ended(t, heldB, "ownerB's running turn"); r.err != nil || r.status.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("ownerB's running turn = %+v, want completed", r)
	}
	if c := o.contextsOf(t, ownerB); len(c) != 2 || c["b-idle"].Ref != sessionsB[0] || c["b-running"].Ref != sessionsB[1] {
		t.Fatalf("ownerB's contexts = %+v, want both kept", c)
	}

	for _, err := range a.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: userText("a-new", "hello")}) {
		if err == nil {
			t.Fatal("the removed owner's message was answered")
		}
	}
	if n := fake.sessionCount(); n != created {
		t.Errorf("sessions created = %d after the removal, want %d", n, created)
	}
	if c := o.contextsOf(t, ownerA); len(c) != 0 {
		t.Errorf("ownerA's contexts after its refused message = %+v, want none", c)
	}
	wantSeries(t, o.tel, map[string]string{
		`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="removed"}`: "3",
		`agentkourier_cma_agent_turns_total{agent="team-a/reviewer",outcome="failed"}`:             "1",
		`agentkourier_cma_agents{state="served"}`:                                                  "2",
	})
}

// A request of an owner removed after it was admitted, or while its session was being created, creates nothing that
// outlives it: no session for the first, and the second's session is archived and its context forgotten.
func TestARequestPastDispatchForARemovedOwnerCreatesNothing(t *testing.T) {
	t.Run("admitted", func(t *testing.T) {
		fake := newFake(nil)
		o := newOwnersExec(t, fake)
		release, err := o.AdmitMessage(as(t.Context(), ownerA), userText("c1", "hi"))
		if err != nil {
			t.Fatalf("AdmitMessage: %v", err)
		}
		defer release()
		if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
			t.Fatal(err)
		}
		if _, err := o.acquire(t.Context(), nil, ownerA, "c1"); !errors.Is(err, ErrAgentNotServed) {
			t.Fatalf("acquire = %v, want ErrAgentNotServed", err)
		}
		if _, err := o.AdmitMessage(as(t.Context(), ownerA), userText("c1", "hi")); !errors.Is(err, ErrAgentNotServed) {
			t.Fatalf("AdmitMessage after the removal = %v, want ErrAgentNotServed", err)
		}
		if n := fake.sessionCount(); n != 0 {
			t.Fatalf("sessions created = %d, want none", n)
		}
	})
	t.Run("creating", func(t *testing.T) {
		fake := newFake(nil)
		g := newGate(t)
		holdCreateOf(fake, "c1", g)
		o := newOwnersExec(t, fake)
		done := make(chan error, 1)
		go func() {
			_, err := o.acquire(context.Background(), nil, ownerA, "c1")
			done <- err
		}()
		g.reached(t)
		if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
			t.Fatal(err)
		}
		g.release()
		select {
		case err := <-done:
			if !errors.Is(err, ErrAgentNotServed) {
				t.Fatalf("acquire = %v, want ErrAgentNotServed", err)
			}
		case <-time.After(waitLimit):
			t.Fatal("the acquire did not return")
		}
		if got := fake.archivedSessions(); !slices.Equal(got, []string{"sesn_1"}) {
			t.Fatalf("archived %v, want the session created during the removal", got)
		}
		if c := o.contextsOf(t, ownerA); len(c) != 0 || o.Contexts() != 0 {
			t.Fatalf("ownerA's contexts = %+v, %d mapped; want none", c, o.Contexts())
		}
	})
}

// RetireOwner archives the owner's idle sessions at once, and a running turn's session once that turn ends, keeping
// the task it ran; each context's next turn starts a session on the new agent, under the same context ID. Another
// owner's sessions stay.
func TestRetireOwnerArchivesAfterTheRunningTurnEnds(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	a := o.client(t, ownerA)
	turn(t, a, userText("a-idle", "hello"))
	turn(t, o.client(t, ownerB), userText("b-idle", "hello"))
	held := holdAsync(ctx, t, a, "a-running")
	idleA, runningA, idleB := o.sessionOf(t, ownerA, "a-idle"), o.sessionOf(t, ownerA, "a-running"), o.sessionOf(t, ownerB, "b-idle")

	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatalf("RetireOwner: %v", err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{idleA}) {
		t.Fatalf("archived %v at the retirement, want the idle session %s alone", got, idleA)
	}
	fake.publish(runningA, idle(stopEndTurn))
	r := ended(t, held, "ownerA's running turn")
	if r.err != nil || r.status.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("ownerA's running turn = %+v, want completed", r)
	}
	waitUntil(t, "the running turn's session to be archived", func() bool { return len(fake.archivedSessions()) == 2 })
	if got := fake.archivedSessions(); got[1] != runningA {
		t.Fatalf("archived %v, want %s once its turn ended", got, runningA)
	}
	if _, err := a.GetTask(t.Context(), &a2a.GetTaskRequest{ID: r.status.TaskID}); err != nil {
		t.Errorf("the task the running turn ran: %v, want kept", err)
	}
	for _, contextID := range []string{"a-idle", "a-running"} {
		turn(t, a, userText(contextID, "hello"))
		s := o.sessionOf(t, ownerA, contextID)
		if s == idleA || s == runningA || fake.created(t, s).agentID != "agent_a2" {
			t.Errorf("%s's next session %s = %+v, want a new one on agent_a2", contextID, s, fake.created(t, s))
		}
	}
	if s := o.sessionOf(t, ownerB, "b-idle"); s != idleB {
		t.Errorf("ownerB's session = %s, want %s kept", s, idleB)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="retired"}`: "2"})
}

// A session created while its owner was retired runs the agent it was created on, and is archived when its turn ends.
func TestASessionCreatedDuringARetirementIsRetired(t *testing.T) {
	fake := newFake(nil)
	g := newGate(t)
	holdCreateOf(fake, "c1", g)
	o := newOwnersExec(t, fake)
	done := make(chan sentSession, 1)
	go func() {
		cs, err := o.acquire(context.Background(), nil, ownerA, "c1")
		done <- sentOf(cs, err)
	}()
	g.reached(t)
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	g.release()
	got := acquired(t, done, "the acquire")
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.cs.retired != true {
		t.Fatalf("the session created during the retirement = %+v, want it retired", got.cs)
	}
	if n := o.Contexts(); n != 0 {
		t.Fatalf("%d contexts mapped while the retired session's turn runs, want none", n)
	}
	o.release(t.Context(), sessionKey{ownerA, "c1"}, got.cs)
	if archived := fake.archivedSessions(); !slices.Equal(archived, []string{got.id}) {
		t.Fatalf("archived %v, want %s once its turn ended", archived, got.id)
	}
	if n := o.Contexts(); n != 0 {
		t.Fatalf("%d contexts mapped after the retired session's turn, want none", n)
	}
	next, err := o.acquire(t.Context(), nil, ownerA, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if next.id == got.id || fake.created(t, next.id).agentID != "agent_a2" {
		t.Fatalf("the context's next session %s = %+v, want a new one on agent_a2", next.id, fake.created(t, next.id))
	}
}

// Retiring an owner archives the session of a task paused on an approval at once: the answer then finds no task.
func TestRetiringAnOwnerArchivesAPausedTasksSessionAtOnce(t *testing.T) {
	fake := newFake(approvalScript)
	o := newOwnersExec(t, fake)
	a := o.client(t, ownerA)
	paused, _ := turn(t, a, userText("c1", "clean up"))
	if paused.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want input-required", paused.Status.State)
	}
	session := o.sessionOf(t, ownerA, "c1")
	o.clk.advance(time.Second) // the store deletes the tasks updated before the retirement
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{session}) {
		t.Fatalf("archived %v, want the paused task's session %s", got, session)
	}
	var answer error
	for _, err := range a.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{Message: approvalReply(paused, true, "")}) {
		if err != nil {
			answer = err
		}
	}
	if !errors.Is(answer, a2a.ErrTaskNotFound) {
		t.Fatalf("the answer = %v, want task not found", answer)
	}
}

// The upkeep's release of a context whose owner the executor does not serve archives its session through the
// workspace's client, and lets the upkeep forget it.
func TestReleaseContextOfAnUnknownOwnerArchivesThroughTheWorkspace(t *testing.T) {
	fake := newFake(nil)
	o := newOwnersExec(t, fake)
	fake.seedAs("sesn_c", "c1", ownerUnserved, "agent_c", "env_c", o.clk.now())
	if err := o.ReleaseContext(t.Context(), kitstore.Context{Owner: ownerUnserved, ContextID: "c1", Ref: "sesn_c", LastActive: o.clk.now()}); err != nil {
		t.Fatalf("ReleaseContext: %v", err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{"sesn_c"}) {
		t.Fatalf("archived %v, want sesn_c", got)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-c/gone",reason="removed"}`: "1"})
}

// A session RemoveOwner fails to archive keeps its context in the store, and the removal says so; the upkeep's next
// release of the context archives it through the workspace's client.
func TestAFailedRemovalArchiveIsLeftForTheUpkeep(t *testing.T) {
	fake := newFake(script(say("ok"), idle(stopEndTurn)))
	o := newOwnersExec(t, fake)
	turn(t, o.client(t, ownerA), userText("c1", "hello"))
	session := o.sessionOf(t, ownerA, "c1")
	fake.archiveErr = errors.New("503")
	if err := o.RemoveOwner(t.Context(), ownerA); err == nil {
		t.Fatal("RemoveOwner = nil, want the failed archive named")
	}
	c, ok := o.contextsOf(t, ownerA)["c1"]
	if !ok || c.Ref != session {
		t.Fatalf("ownerA's contexts after a failed archive = %+v, want c1 kept with %s", o.contextsOf(t, ownerA), session)
	}
	if err := o.ReleaseContext(t.Context(), c); err != nil {
		t.Fatalf("the upkeep's release: %v", err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{session}) {
		t.Fatalf("archived %v, want %s", got, session)
	}
}

// An owner removed while its turn's interrupt is still being sent, and served again on another agent before that turn
// ends, gets none of the removed agent's sessions: the old session is archived when the turn ends, and the context's
// next turn, whether it starts before then or after, runs a new session on the new agent. A turn that starts after
// finds the old context forgotten.
func TestAnOwnerServedAgainDuringItsRemovalGetsANewSession(t *testing.T) {
	for _, during := range []bool{false, true} {
		name := "next turn after the abort"
		if during {
			name = "next turn during the abort"
		}
		t.Run(name, func(t *testing.T) {
			fake := newFake(kitScript)
			g := newGate(t)
			fake.beforeSend = func(_ string, events []Outbound) {
				if len(events) == 1 && events[0].Interrupt {
					g.hold()
				}
			}
			o := newOwnersExec(t, fake)
			ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
			defer cancel()
			a := o.client(t, ownerA)
			held := holdAsync(ctx, t, a, "c1")
			old := o.sessionOf(t, ownerA, "c1")

			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatalf("RemoveOwner: %v", err)
			}
			g.reached(t)
			stored := o.contextsOf(t, ownerA)["c1"]
			if err := o.ReleaseContext(t.Context(), stored); !errors.Is(err, runtime.ErrContextBusy) {
				t.Fatalf("the upkeep's release of the held session = %v, want ErrContextBusy", err)
			}
			o.ServeOwner(ownerA, fake.agent("agent_a2", "env_a"))
			if during {
				if task, _ := turn(t, a, userText("c1", "hello")); task.Status.State != a2a.TaskStateCompleted {
					t.Fatalf("the turn during the abort = %s, want completed", task.Status.State)
				}
			}
			g.release()
			if r := ended(t, held, "the aborted turn"); r.err != nil || r.status == nil || r.status.Status.State != a2a.TaskStateFailed {
				t.Fatalf("the aborted turn ended %v (status %+v), want failed", r.err, r.status)
			}
			waitUntil(t, "the old session to be archived", func() bool { return slices.Contains(fake.archivedSessions(), old) })
			if !during {
				waitUntil(t, "the old context to be forgotten", func() bool { _, ok := o.contextsOf(t, ownerA)["c1"]; return !ok })
				if task, _ := turn(t, a, userText("c1", "hello")); task.Status.State != a2a.TaskStateCompleted {
					t.Fatalf("the turn after the abort = %s, want completed", task.Status.State)
				}
			}
			s := o.sessionOf(t, ownerA, "c1")
			if s == "" || s == old || fake.created(t, s).agentID != "agent_a2" {
				t.Fatalf("c1's session = %q, want a new one on agent_a2", s)
			}
			if got := fake.archivedSessions(); !slices.Equal(got, []string{old}) {
				t.Fatalf("archived %v, want the old session %s alone", got, old)
			}
			o.mu.Lock()
			mapped := o.sessions[sessionKey{ownerA, "c1"}]
			o.mu.Unlock()
			if mapped == nil || mapped.id != s {
				t.Fatalf("the map's session of c1 = %+v, want %s", mapped, s)
			}
		})
	}
}

// The task the last turn of a removed or retired owner's session ran outlives the archive of the session, with the
// status the turn ended on, however long after the task's last write the archive comes.
func TestTheLastTurnOfALetGoSessionKeepsItsTask(t *testing.T) {
	for _, tc := range []struct {
		name  string
		letGo func(t *testing.T, o *ownersExec, fake *fakeBackend, session string)
		want  a2a.TaskState
	}{
		{"removed", func(t *testing.T, o *ownersExec, _ *fakeBackend, _ string) {
			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatal(err)
			}
		}, a2a.TaskStateFailed},
		{"retired", func(t *testing.T, o *ownersExec, fake *fakeBackend, session string) {
			if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
				t.Fatal(err)
			}
			fake.publish(session, idle(stopEndTurn))
		}, a2a.TaskStateCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(kitScript)
			o := newOwnersExec(t, fake)
			ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
			defer cancel()
			held := holdAsync(ctx, t, o.client(t, ownerA), "c1")
			session := o.sessionOf(t, ownerA, "c1")
			o.clk.ticking(time.Millisecond) // each later write, and the archive's forget, comes after the one before

			tc.letGo(t, o, fake, session)
			r := ended(t, held, "the held turn")
			if r.err != nil || r.status == nil || r.status.Status.State != tc.want {
				t.Fatalf("the held turn ended %v (status %+v), want %s", r.err, r.status, tc.want)
			}
			waitUntil(t, "the session to be archived", func() bool { return slices.Contains(fake.archivedSessions(), session) })
			waitUntil(t, "the context to be forgotten", func() bool { _, ok := o.contextsOf(t, ownerA)["c1"]; return !ok })
			got, err := o.st.Get(as(t.Context(), ownerA), r.status.TaskID)
			if err != nil {
				t.Fatalf("the turn's task: %v, want it kept", err)
			}
			if got.Task.Status.State != tc.want {
				t.Fatalf("the kept task = %s, want %s", got.Task.Status.State, tc.want)
			}
		})
	}
}

// forgetFails is the executor's store with the forget of one context refused.
type forgetFails struct {
	Store
	contextID string
}

func (f forgetFails) ForgetSession(ctx context.Context, owner, contextID, sessionID string, cutoff time.Time) error {
	if contextID == f.contextID {
		return errors.New("database is locked")
	}
	return f.Store.ForgetSession(ctx, owner, contextID, sessionID, cutoff)
}

// A context RetireOwner fails to forget is named in its error, and every other idle context is still let go of.
func TestRetireOwnerGoesOnPastAFailedForget(t *testing.T) {
	fake := newFake(script(say("ok"), idle(stopEndTurn)))
	o := newOwnersExec(t, fake)
	a := o.client(t, ownerA)
	for _, contextID := range []string{"c1", "c2", "c3"} {
		turn(t, a, userText(contextID, "hello"))
	}
	o.Store = forgetFails{Store: o.st, contextID: "c2"}
	err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a"))
	if err == nil || !strings.Contains(err.Error(), "forget context c2") {
		t.Fatalf("RetireOwner = %v, want the failed forget of c2 named", err)
	}
	if n := len(fake.archivedSessions()); n != 3 {
		t.Fatalf("archived %d sessions, want all 3", n)
	}
	if c := o.contextsOf(t, ownerA); len(c) != 1 || c["c2"].Ref == "" {
		t.Fatalf("ownerA's contexts = %+v, want c2 alone kept", c)
	}
}

// Each agent served is in the sessions gauge, one with no session at 0.
func TestAServedAgentWithNoSessionsIsCountedZero(t *testing.T) {
	o := newOwnersExec(t, newFake(script(say("ok"), idle(stopEndTurn))))
	turn(t, o.client(t, ownerA), userText("c1", "hello"))
	wantSeries(t, o.tel, map[string]string{
		`agentkourier_cma_agent_sessions{agent="team-a/reviewer"}`: "1",
		`agentkourier_cma_agent_sessions{agent="team-b/reviewer"}`: "0",
		`agentkourier_cma_agent_sessions{agent="legacy"}`:          "0",
	})
}

// heldTask starts a turn kitScript holds as owner and returns its task once the turn has said something.
func heldTask(ctx context.Context, t *testing.T, h *a2aclient.Client, contextID string) a2a.TaskID {
	t.Helper()
	for ev, err := range h.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: userText(contextID, "hold")}) {
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := ev.(*a2a.TaskArtifactUpdateEvent); ok {
			return ev.TaskInfo().TaskID
		}
	}
	t.Fatal("the held turn said nothing")
	return ""
}

// A removal that finds a session already out of the map, under a turn of a retirement or an earlier removal, leaves it
// to that turn: the session is archived once, when the turn ends, and never under it.
func TestARemovalLeavesASessionAlreadyLetGoToItsTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before func(t *testing.T, o *ownersExec, fake *fakeBackend, g *gate)
	}{
		{"retired, then removed", func(t *testing.T, o *ownersExec, fake *fakeBackend, _ *gate) {
			if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
				t.Fatal(err)
			}
		}},
		{"removed, served again, then removed", func(t *testing.T, o *ownersExec, fake *fakeBackend, g *gate) {
			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatal(err)
			}
			g.reached(t)
			o.ServeOwner(ownerA, fake.agent("agent_a2", "env_a"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(kitScript)
			g := newGate(t)
			fake.beforeSend = func(_ string, events []Outbound) {
				if len(events) == 1 && events[0].Interrupt {
					g.hold()
				}
			}
			o := newOwnersExec(t, fake)
			ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
			defer cancel()
			held := holdAsync(ctx, t, o.client(t, ownerA), "c1")
			old := o.sessionOf(t, ownerA, "c1")
			tc.before(t, o, fake, g)

			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatalf("RemoveOwner: %v", err)
			}
			g.reached(t)
			if got := fake.archivedSessions(); len(got) != 0 {
				t.Fatalf("archived %v while the turn holds %s, want nothing yet", got, old)
			}
			g.release()
			if r := ended(t, held, "the held turn"); r.err != nil || r.status == nil || r.status.Status.State != a2a.TaskStateFailed {
				t.Fatalf("the held turn ended %v (status %+v), want failed", r.err, r.status)
			}
			waitUntil(t, "the context to be forgotten", func() bool { _, ok := o.contextsOf(t, ownerA)["c1"]; return !ok })
			if got := fake.archivedSessions(); !slices.Equal(got, []string{old}) {
				t.Fatalf("archived %v, want %s once", got, old)
			}
			wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="removed"}`: "1"})
		})
	}
}

// gatedArchive is the workspace's API with each Archive held at a gate.
type gatedArchive struct {
	Sessions
	g *gate
}

func (s gatedArchive) Archive(ctx context.Context, id string) error {
	s.g.hold()
	return s.Sessions.Archive(ctx, id)
}

// A turn of a context that starts while a retirement archives the context's old session (held at the archive, after
// the session left the map) runs in a new session, and keeps its task and the context's new session in the store: the
// forget of the old session takes the tasks from before the old session left the map, and no later.
func TestATurnDuringARetirementKeepsItsTask(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	a := o.client(t, ownerA)
	first, _ := turn(t, a, userText("c1", "hello"))
	old := o.sessionOf(t, ownerA, "c1")
	o.clk.advance(time.Millisecond) // the first turn's task is from before the retirement
	o.clk.ticking(time.Millisecond)
	g := newGate(t)
	o.Sessions = gatedArchive{Sessions: o.Sessions, g: g}
	done := make(chan error, 1)
	go func() { done <- o.RetireOwner(context.Background(), ownerA, fake.agent("agent_a2", "env_a")) }()
	g.reached(t)
	task, _ := turn(t, a, userText("c1", "hello again"))
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("the turn during the retirement = %s, want completed", task.Status.State)
	}
	g.release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetTask(t.Context(), &a2a.GetTaskRequest{ID: task.ID}); err != nil {
		t.Errorf("the task of the turn during the retirement: %v, want kept", err)
	}
	if _, err := a.GetTask(t.Context(), &a2a.GetTaskRequest{ID: first.ID}); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Errorf("the task from before the retirement: %v, want it forgotten", err)
	}
	if s := o.sessionOf(t, ownerA, "c1"); s == "" || s == old || fake.created(t, s).agentID != "agent_a2" {
		t.Errorf("the store's session of c1 = %q, want the new one on agent_a2", s)
	}
}

// Cancel interrupts the session of the task's own turn, one a retirement took out of the map too, and one the turn
// joined.
func TestCancelReachesTheSessionOfARetiredTurn(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	a := o.client(t, ownerA)
	turn(t, a, userText("c1", "hello")) // the cancelled turn joins the context's session
	old := o.sessionOf(t, ownerA, "c1")
	id := heldTask(ctx, t, a, "c1")
	if n := fake.sessionCount(); n != 1 {
		t.Fatalf("sessions created = %d, want the held turn in the first turn's", n)
	}
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.CancelTask(ctx, &a2a.CancelTaskRequest{ID: id}); err != nil {
		t.Fatalf("CancelTask: %v", err)
	}
	if !slices.ContainsFunc(fake.sentEvents(), func(ev sentEvent) bool { return ev.session == old && ev.out.Interrupt }) {
		t.Fatalf("sent %+v, want an interrupt to the retired session %s", fake.sentEvents(), old)
	}
}

// A retirement, or a removal, that lets go of an idle session of a context whose older session a turn still holds
// (a retirement took it out of the map) keeps the task of that turn: its context's tasks stay until TASK_RETENTION.
func TestALetGoKeepsTheTaskOfATurnStillRunningOnTheContext(t *testing.T) {
	for _, tc := range []struct {
		name  string
		letGo func(t *testing.T, o *ownersExec, fake *fakeBackend)
		want  a2a.TaskState
		end   func(fake *fakeBackend, held string, g *gate)
	}{
		{"second retirement", func(t *testing.T, o *ownersExec, fake *fakeBackend) {
			if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a3", "env_a")); err != nil {
				t.Fatal(err)
			}
		}, a2a.TaskStateCompleted, func(fake *fakeBackend, held string, _ *gate) { fake.publish(held, idle(stopEndTurn)) }},
		{"removal", func(t *testing.T, o *ownersExec, _ *fakeBackend) {
			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatal(err)
			}
		}, a2a.TaskStateFailed, func(_ *fakeBackend, _ string, g *gate) { g.release() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(kitScript)
			g := newGate(t) // holds the interrupt of the removal's aborted turn
			fake.beforeSend = func(_ string, events []Outbound) {
				if len(events) == 1 && events[0].Interrupt {
					g.hold()
				}
			}
			o := newOwnersExec(t, fake)
			ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
			defer cancel()
			a := o.client(t, ownerA)
			o.clk.ticking(time.Millisecond)
			id := heldTask(ctx, t, a, "c1")
			held := o.sessionOf(t, ownerA, "c1")
			if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
				t.Fatal(err)
			}
			if second, _ := turn(t, a, userText("c1", "hello")); second.Status.State != a2a.TaskStateCompleted {
				t.Fatalf("the second turn = %s, want completed", second.Status.State)
			}
			idleSession := o.sessionOf(t, ownerA, "c1")
			o.clk.advance(time.Second) // the held turn's task is from well before the let-go

			tc.letGo(t, o, fake)
			if got := fake.archivedSessions(); !slices.Equal(got, []string{idleSession}) {
				t.Fatalf("archived %v, want the idle session %s alone", got, idleSession)
			}
			if _, err := a.GetTask(t.Context(), &a2a.GetTaskRequest{ID: id}); err != nil {
				t.Fatalf("the held turn's task while it runs: %v, want kept", err)
			}
			tc.end(fake, held, g)
			waitUntil(t, "the held turn to end", func() bool { return o.turnsOf(ownerA) == 0 })
			waitUntil(t, "the held session to be archived", func() bool { return slices.Contains(fake.archivedSessions(), held) })
			waitUntil(t, "the held turn's task to settle", func() bool {
				got, err := o.st.Get(as(t.Context(), ownerA), id)
				return err == nil && got.Task.Status.State == tc.want
			})
			if got := fake.archivedSessions(); len(got) != 2 {
				t.Fatalf("archived %v, want each session once", got)
			}
		})
	}
}

// The upkeep's release of a context while the owner is removed archives the session once: the removal leaves it to the
// release, which counts it removed.
func TestARemovalLeavesASessionTheUpkeepIsReleasing(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	turn(t, o.client(t, ownerA), userText("c1", "hello"))
	session := o.sessionOf(t, ownerA, "c1")
	g := newGate(t)
	o.Sessions = gatedArchive{Sessions: o.Sessions, g: g}
	released := make(chan error, 1)
	go func() { released <- o.ReleaseContext(context.Background(), o.contextsOf(t, ownerA)["c1"]) }()
	g.reached(t)
	removed := make(chan error, 1)
	go func() { removed <- o.RemoveOwner(context.Background(), ownerA) }()
	select {
	case err := <-removed:
		if err != nil {
			t.Fatalf("RemoveOwner: %v", err)
		}
	case <-time.After(waitLimit):
		t.Fatal("RemoveOwner waited on the archive of the session the upkeep is releasing")
	}
	g.release()
	if err := <-released; err != nil {
		t.Fatalf("ReleaseContext: %v", err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{session}) {
		t.Fatalf("archived %v, want %s once", got, session)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="removed"}`: "1"})
}

// The upkeep's release of a context that fails to archive while the owner is removed does not put the session back in
// the map: the store keeps the context, for the next release to archive.
func TestAFailedReleaseOfARemovedOwnersSessionIsNotPutBack(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	turn(t, o.client(t, ownerA), userText("c1", "hello"))
	session := o.sessionOf(t, ownerA, "c1")
	g := newGate(t)
	o.Sessions = gatedArchive{Sessions: o.Sessions, g: g}
	fake.archiveErr = errors.New("503")
	released := make(chan error, 1)
	go func() { released <- o.ReleaseContext(context.Background(), o.contextsOf(t, ownerA)["c1"]) }()
	g.reached(t)
	removed := make(chan error, 1)
	go func() { removed <- o.RemoveOwner(context.Background(), ownerA) }()
	select {
	case err := <-removed:
		if err != nil {
			t.Fatalf("RemoveOwner: %v", err)
		}
	case <-time.After(waitLimit):
		t.Fatal("RemoveOwner waited on the archive of the session the upkeep is releasing")
	}
	g.release()
	if err := <-released; err == nil {
		t.Fatal("ReleaseContext = nil, want the failed archive")
	}
	if n := o.Contexts(); n != 0 {
		t.Fatalf("%d contexts mapped after the failed release of a removed owner's session, want none", n)
	}
	c, ok := o.contextsOf(t, ownerA)["c1"]
	if !ok || c.Ref != session {
		t.Fatalf("ownerA's contexts = %+v, want c1 kept with %s", o.contextsOf(t, ownerA), session)
	}
	if err := o.ReleaseContext(t.Context(), c); err != nil {
		t.Fatalf("the next release: %v", err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{session}) {
		t.Fatalf("archived %v, want %s", got, session)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="removed"}`: "1"})
}

// A session the removed owner was creating when it was removed is let go of when the creation ends, after the owner is
// served again too; the context's next turn waits for that, and then runs a new session on the agent served now, which
// the store keeps.
func TestACreationOfARemovedOwnerEndsAfterItIsServedAgain(t *testing.T) {
	fake := newFake(kitScript)
	g := newGate(t)
	holdCreateOf(fake, "c1", g)
	o := newOwnersExec(t, fake)
	first := make(chan sentSession, 1)
	go func() {
		cs, err := o.acquire(context.Background(), nil, ownerA, "c1")
		first <- sentOf(cs, err)
	}()
	g.reached(t)
	if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
		t.Fatal(err)
	}
	o.ServeOwner(ownerA, fake.agent("agent_a2", "env_a"))
	next := make(chan *a2a.Task, 1)
	go func() {
		task, _ := turn(t, o.client(t, ownerA), userText("c1", "hello"))
		next <- task
	}()
	waitUntil(t, "the next turn to start", func() bool { return o.turnsOf(ownerA) == 1 })
	g.release()
	if r := acquired(t, first, "the removed owner's acquire"); !errors.Is(r.err, ErrAgentNotServed) {
		t.Fatalf("the removed owner's acquire = %+v, want ErrAgentNotServed", r)
	}
	var task *a2a.Task
	select {
	case task = <-next:
	case <-time.After(waitLimit):
		t.Fatal("the next turn did not end")
	}
	if task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("the next turn = %s, want completed", task.Status.State)
	}
	s := o.sessionOf(t, ownerA, "c1")
	if s == "" || s == "sesn_1" || fake.created(t, s).agentID != "agent_a2" {
		t.Fatalf("the store's session of c1 = %q, want a new one on agent_a2", s)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{"sesn_1"}) {
		t.Fatalf("archived %v, want the removed owner's sesn_1 alone", got)
	}
}

// firstArchiveHeld holds the first Archive at g, and lets the others through, recording each call.
type firstArchiveHeld struct {
	Sessions
	g     *gate
	mu    *sync.Mutex
	calls *[]string
}

func (s firstArchiveHeld) Archive(ctx context.Context, id string) error {
	s.mu.Lock()
	*s.calls = append(*s.calls, id)
	first := len(*s.calls) == 1
	s.mu.Unlock()
	if first {
		s.g.hold()
	}
	return s.Sessions.Archive(ctx, id)
}

// The upkeep's release of a context whose idle session a removal or a retirement is archiving is refused as busy: the
// session is archived once.
func TestTheUpkeepLeavesAnIdleSessionAnOwnerCallArchives(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(o *ownersExec, fake *fakeBackend) error
	}{
		{"removal", func(o *ownersExec, _ *fakeBackend) error { return o.RemoveOwner(context.Background(), ownerA) }},
		{"retirement", func(o *ownersExec, fake *fakeBackend) error {
			return o.RetireOwner(context.Background(), ownerA, fake.agent("agent_a2", "env_a"))
		}},
		{"removal of a stored session the map lacks", func(o *ownersExec, _ *fakeBackend) error {
			o.mu.Lock()
			delete(o.sessions, sessionKey{ownerA, "c1"})
			o.mu.Unlock()
			return o.RemoveOwner(context.Background(), ownerA)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(kitScript)
			o := newOwnersExec(t, fake)
			turn(t, o.client(t, ownerA), userText("c1", "hello"))
			session := o.sessionOf(t, ownerA, "c1")
			c := o.contextsOf(t, ownerA)["c1"]
			g := newGate(t)
			var mu sync.Mutex
			var calls []string
			o.Sessions = firstArchiveHeld{Sessions: o.Sessions, g: g, mu: &mu, calls: &calls}
			done := make(chan error, 1)
			go func() { done <- tc.call(o, fake) }()
			g.reached(t)
			err := o.ReleaseContext(t.Context(), c)
			g.release()
			if derr := <-done; derr != nil {
				t.Fatalf("the %s: %v", tc.name, derr)
			}
			if !errors.Is(err, runtime.ErrContextBusy) {
				t.Fatalf("the upkeep's release during the %s = %v, want ErrContextBusy", tc.name, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(calls, []string{session}) {
				t.Fatalf("archive calls %v, want %s once", calls, session)
			}
		})
	}
}

// listHeld is the workspace's API with each listing of the sessions held at a gate.
type listHeld struct {
	Sessions
	g *gate
}

func (s listHeld) AllSessions(ctx context.Context) ([]SessionInfo, error) {
	s.g.hold()
	return s.Sessions.AllSessions(ctx)
}

// The owner calls never overlap: one made while a restore runs waits for it to return.
func TestAnOwnerCallWaitsForARestore(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	g := newGate(t)
	o.Sessions = listHeld{Sessions: o.Sessions, g: g}
	restored := make(chan error, 1)
	go func() { restored <- o.Restore(context.Background()) }()
	g.reached(t)
	served := make(chan struct{})
	go func() {
		o.ServeOwner(ownerUnserved, fake.agent("agent_c", "env_c"))
		close(served)
	}()
	select {
	case <-served:
		t.Fatal("ServeOwner returned while the restore ran")
	case <-time.After(100 * time.Millisecond):
	}
	g.release()
	if err := <-restored; err != nil {
		t.Fatalf("Restore: %v", err)
	}
	select {
	case <-served:
	case <-time.After(waitLimit):
		t.Fatal("ServeOwner did not return once the restore had")
	}
}

// The paused task of a session a retirement archives is forgotten, so that its answer finds no task, also while a
// turn runs in the context on an older session, whose own task is kept.
func TestAPausedTaskOfASessionLetGoIsForgottenWhileATurnRuns(t *testing.T) {
	fake := newFake(func(session string, out Outbound) []Event {
		if out.Message != nil && *out.Message == "hold" {
			return kitScript(session, out)
		}
		return approvalScript(session, out)
	})
	o := newOwnersExec(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	a := o.client(t, ownerA)
	o.clk.ticking(time.Millisecond)
	running := heldTask(ctx, t, a, "c1")
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	paused, _ := turn(t, a, userText("c1", "clean up"))
	if paused.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("the second turn = %s, want input-required", paused.Status.State)
	}
	o.clk.advance(time.Second)
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a3", "env_a")); err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetTask(t.Context(), &a2a.GetTaskRequest{ID: running}); err != nil {
		t.Fatalf("the running turn's task: %v, want kept", err)
	}
	var answer error
	for _, err := range a.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{Message: approvalReply(paused, true, "")}) {
		if err != nil {
			answer = err
		}
	}
	if !errors.Is(answer, a2a.ErrTaskNotFound) {
		t.Fatalf("the answer to the paused task of an archived session = %v, want task not found", answer)
	}
}

// A turn that pauses in a session retired while it ran leaves no task once its session is archived at its end: the
// answer finds no task.
func TestATurnThatPausesInARetiredSessionLeavesNoTask(t *testing.T) {
	fake := newFake(approvalScript)
	g := newGate(t)
	fake.beforeSend = func(_ string, events []Outbound) {
		if len(events) == 1 && events[0].Message != nil {
			g.hold()
		}
	}
	o := newOwnersExec(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	a := o.client(t, ownerA)
	held := streamAsync(ctx, a, userText("c1", "clean up"))
	g.reached(t)
	session := o.sessionOf(t, ownerA, "c1")
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	g.release()
	r := ended(t, held, "the turn")
	if r.err != nil || r.status == nil || r.status.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("the turn ended %v (status %+v), want input-required", r.err, r.status)
	}
	waitUntil(t, "the retired session to be archived", func() bool { return slices.Contains(fake.archivedSessions(), session) })
	waitUntil(t, "the paused task to be forgotten", func() bool {
		_, err := o.st.Get(as(t.Context(), ownerA), r.status.TaskID)
		return errors.Is(err, a2a.ErrTaskNotFound)
	})
}

// putFailsOnce is the executor's store with its first PutSession refused.
type putFailsOnce struct {
	Store
	failed *atomic.Bool
}

func (s putFailsOnce) PutSession(ctx context.Context, ss store.Session) error {
	if s.failed.CompareAndSwap(false, true) {
		return errors.New("database is locked")
	}
	return s.Store.PutSession(ctx, ss)
}

// A release whose archive fails while the owner is retired does not put the old agent's session back in the map: the
// context's next turn runs a new session on the agent served now.
func TestAFailedReleaseDuringARetirementIsNotPutBack(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	a := o.client(t, ownerA)
	turn(t, a, userText("c1", "hello"))
	session := o.sessionOf(t, ownerA, "c1")
	g := newGate(t)
	o.Sessions = gatedArchive{Sessions: o.Sessions, g: g}
	fake.archiveErr = errors.New("503")
	released := make(chan error, 1)
	go func() { released <- o.ReleaseContext(context.Background(), o.contextsOf(t, ownerA)["c1"]) }()
	g.reached(t)
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	g.release()
	if err := <-released; err == nil {
		t.Fatal("ReleaseContext = nil, want the failed archive")
	}
	if n := o.Contexts(); n != 0 {
		t.Fatalf("%d contexts mapped after the failed release during the retirement, want none", n)
	}
	turn(t, a, userText("c1", "hello again"))
	if s := o.sessionOf(t, ownerA, "c1"); s == session || fake.created(t, s).agentID != "agent_a2" {
		t.Fatalf("c1's session after the retirement = %s, want a new one on agent_a2", s)
	}
}

// A release whose archive fails while the owner is removed records the session in the store when the store's row named
// none, so that the next release archives it.
func TestAFailedReleaseOfARemovedOwnersUnrecordedSessionIsRecorded(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	o.Store = putFailsOnce{Store: o.st, failed: &atomic.Bool{}}
	turn(t, o.client(t, ownerA), userText("c1", "hello"))
	c, ok := o.contextsOf(t, ownerA)["c1"]
	if !ok || c.Ref != "" {
		t.Fatalf("c1's row = %+v, want it naming no session", c)
	}
	session := fake.sessions[0]
	g := newGate(t)
	o.Sessions = gatedArchive{Sessions: o.Sessions, g: g}
	fake.archiveErr = errors.New("503")
	released := make(chan error, 1)
	go func() { released <- o.ReleaseContext(context.Background(), c) }()
	g.reached(t)
	if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
		t.Fatal(err)
	}
	g.release()
	if err := <-released; err == nil {
		t.Fatal("ReleaseContext = nil, want the failed archive")
	}
	c, ok = o.contextsOf(t, ownerA)["c1"]
	if !ok || c.Ref != session {
		t.Fatalf("ownerA's contexts = %+v, want c1 recorded with %s", o.contextsOf(t, ownerA), session)
	}
	if err := o.ReleaseContext(t.Context(), c); err != nil {
		t.Fatalf("the next release: %v", err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{session}) {
		t.Fatalf("archived %v, want %s", got, session)
	}
}

// A release whose archive fails while the owner is removed, served again and runs a new session on the context leaves
// the store naming the new session, whether or not the store had recorded the old one.
func TestAFailedReleaseLeavesTheSessionANewTurnStarted(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unrecorded bool
	}{{"recorded", false}, {"unrecorded", true}} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(kitScript)
			o := newOwnersExec(t, fake)
			if tc.unrecorded {
				o.Store = putFailsOnce{Store: o.st, failed: &atomic.Bool{}}
			}
			a := o.client(t, ownerA)
			turn(t, a, userText("c1", "hello"))
			c := o.contextsOf(t, ownerA)["c1"]
			if got := c.Ref == ""; got != tc.unrecorded {
				t.Fatalf("c1's row = %+v, want it naming no session: %v", c, tc.unrecorded)
			}
			old := fake.sessions[0]
			g := newGate(t)
			o.Sessions = gatedArchive{Sessions: o.Sessions, g: g}
			fake.archiveErr = errors.New("503")
			released := make(chan error, 1)
			go func() { released <- o.ReleaseContext(context.Background(), c) }()
			g.reached(t)
			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatal(err)
			}
			o.ServeOwner(ownerA, fake.agent("agent_a2", "env_a"))
			turn(t, a, userText("c1", "hello again"))
			current := o.sessionOf(t, ownerA, "c1")
			if current == old {
				t.Fatalf("c1's session after the removal = %s, want a new one", current)
			}
			g.release()
			if err := <-released; err == nil {
				t.Fatal("ReleaseContext = nil, want the failed archive")
			}
			if c := o.contextsOf(t, ownerA)["c1"]; c.Ref != current {
				t.Fatalf("c1's row = %+v, want it naming the new session %s", c, current)
			}
		})
	}
}

// A release of an owner removed and served again while it archives counts the old session removed.
func TestAReleaseAcrossARemovalCountsRemoved(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	turn(t, o.client(t, ownerA), userText("c1", "hello"))
	g := newGate(t)
	o.Sessions = gatedArchive{Sessions: o.Sessions, g: g}
	released := make(chan error, 1)
	go func() { released <- o.ReleaseContext(context.Background(), o.contextsOf(t, ownerA)["c1"]) }()
	g.reached(t)
	if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
		t.Fatal(err)
	}
	o.ServeOwner(ownerA, fake.agent("agent_a2", "env_a"))
	g.release()
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="removed"}`: "1"})
	if got := series(t, o.tel, `agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="idle"}`); got != "" {
		t.Fatalf("counted idle %s, want removed alone", got)
	}
}

// A release whose archive fails across a retirement and then a removal leaves the context in the store, and the next
// release archives the session once, counted removed.
func TestARetirementThenRemovalDuringAFailedReleaseArchivesOnce(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	turn(t, o.client(t, ownerA), userText("c1", "hello"))
	session := o.sessionOf(t, ownerA, "c1")
	g := newGate(t)
	o.Sessions = gatedArchive{Sessions: o.Sessions, g: g}
	fake.archiveErr = errors.New("503")
	released := make(chan error, 1)
	go func() { released <- o.ReleaseContext(context.Background(), o.contextsOf(t, ownerA)["c1"]) }()
	g.reached(t)
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
		t.Fatal(err)
	}
	g.release()
	if err := <-released; err == nil {
		t.Fatal("ReleaseContext = nil, want the failed archive")
	}
	c, ok := o.contextsOf(t, ownerA)["c1"]
	if !ok || c.Ref != session {
		t.Fatalf("ownerA's contexts = %+v, want c1 kept with %s", o.contextsOf(t, ownerA), session)
	}
	if err := o.ReleaseContext(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if got := fake.archivedSessions(); !slices.Equal(got, []string{session}) {
		t.Fatalf("archived %v, want %s once", got, session)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_sessions_archived_total{agent="team-a/reviewer",reason="removed"}`: "1"})
}

// A task paused in a session that another turn holds at its owner's retirement, or removal, is forgotten at once: an
// answer to it finds no task, or no agent, rather than resuming in a session on another agent.
func TestAPausedTaskOfAHeldSessionIsForgottenAtOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		letGo func(t *testing.T, o *ownersExec, fake *fakeBackend)
		end   func(fake *fakeBackend, session string, g *gate)
		// refused reports the answer's error as the one wanted: a removed owner's answer is refused before any task is
		// looked up.
		refused func(error) bool
	}{
		{"retirement", func(t *testing.T, o *ownersExec, fake *fakeBackend) {
			if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
				t.Fatal(err)
			}
		}, func(fake *fakeBackend, session string, _ *gate) { fake.publish(session, idle(stopEndTurn)) },
			func(err error) bool { return errors.Is(err, a2a.ErrTaskNotFound) }},
		{"removal", func(t *testing.T, o *ownersExec, _ *fakeBackend) {
			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatal(err)
			}
		}, func(_ *fakeBackend, _ string, g *gate) { g.release() }, func(err error) bool { return err != nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(func(session string, out Outbound) []Event {
				if out.Message != nil && *out.Message == "hold" {
					return kitScript(session, out)
				}
				return approvalScript(session, out)
			})
			g := newGate(t) // holds the interrupt of the removal's aborted turn
			fake.beforeSend = func(_ string, events []Outbound) {
				if len(events) == 1 && events[0].Interrupt {
					g.hold()
				}
			}
			o := newOwnersExec(t, fake)
			ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
			defer cancel()
			a := o.client(t, ownerA)
			o.clk.ticking(time.Millisecond)
			paused, _ := turn(t, a, userText("c1", "clean up"))
			if paused.Status.State != a2a.TaskStateInputRequired {
				t.Fatalf("the first turn = %s, want input-required", paused.Status.State)
			}
			session := o.sessionOf(t, ownerA, "c1")
			held := streamAsync(ctx, a, userText("c1", "hold"))
			waitUntil(t, "the held turn to start", func() bool { return o.turnsOf(ownerA) == 1 })
			waitUntil(t, "the held turn to reach its session", func() bool {
				return slices.ContainsFunc(fake.sentEvents(), func(ev sentEvent) bool { return ev.out.Message != nil && *ev.out.Message == "hold" })
			})
			tc.letGo(t, o, fake)
			if _, err := o.st.Get(as(t.Context(), ownerA), paused.ID); !errors.Is(err, a2a.ErrTaskNotFound) {
				t.Fatalf("the paused task while the session's turn runs: %v, want task not found", err)
			}
			var answer error
			for _, err := range a.SendStreamingMessage(t.Context(), &a2a.SendMessageRequest{Message: approvalReply(paused, true, "")}) {
				if err != nil {
					answer = err
				}
			}
			if !tc.refused(answer) {
				t.Fatalf("the answer while the session's turn runs = %v, want it refused", answer)
			}
			tc.end(fake, session, g)
			ended(t, held, "the held turn")
			waitUntil(t, "the session to be archived", func() bool { return slices.Contains(fake.archivedSessions(), session) })
		})
	}
}

// An answer to a paused task that runs in its session at its owner's retirement, or removal, keeps its task, which its
// turn settles: completed in the old session, or failed by the removal.
func TestAnAnswerRunningAtAnOwnerCallKeepsItsTask(t *testing.T) {
	for _, tc := range []struct {
		name  string
		letGo func(t *testing.T, o *ownersExec, fake *fakeBackend)
		want  a2a.TaskState
	}{
		{"retirement", func(t *testing.T, o *ownersExec, fake *fakeBackend) {
			if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
				t.Fatal(err)
			}
		}, a2a.TaskStateCompleted},
		{"removal", func(t *testing.T, o *ownersExec, _ *fakeBackend) {
			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatal(err)
			}
		}, a2a.TaskStateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(approvalScript)
			g := newGate(t) // holds the answer's send to its session
			fake.beforeSend = func(_ string, events []Outbound) {
				if len(events) == 1 && events[0].Confirmation != nil {
					g.hold()
				}
			}
			o := newOwnersExec(t, fake)
			ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
			defer cancel()
			a := o.client(t, ownerA)
			o.clk.ticking(time.Millisecond)
			paused, _ := turn(t, a, userText("c1", "clean up"))
			if paused.Status.State != a2a.TaskStateInputRequired {
				t.Fatalf("the first turn = %s, want input-required", paused.Status.State)
			}
			session := o.sessionOf(t, ownerA, "c1")
			answer := streamAsync(ctx, a, approvalReply(paused, true, ""))
			g.reached(t)
			o.clk.advance(time.Second) // the paused task is from well before the owner call
			tc.letGo(t, o, fake)
			if _, err := o.st.Get(as(t.Context(), ownerA), paused.ID); err != nil {
				t.Fatalf("the task an answer resumes at the owner call: %v, want kept", err)
			}
			g.release()
			ended(t, answer, "the answer")
			waitUntil(t, "the answer's task to settle", func() bool {
				got, err := o.st.Get(as(t.Context(), ownerA), paused.ID)
				return err == nil && got.Task.Status.State == tc.want
			})
			waitUntil(t, "the session to be archived", func() bool { return slices.Contains(fake.archivedSessions(), session) })
		})
	}
}

// An answer to a paused task that finds no session of the context in the map, as when its task was read just before an
// owner call let go of the session, fails its task with fixed text without creating a session: a new one has no call
// for it to decide, and a task left paused would fail every answer again.
func TestAnAnswerWithNoSessionCreatesNone(t *testing.T) {
	fake := newFake(approvalScript)
	o := newOwnersExec(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	a := o.client(t, ownerA)
	paused, _ := turn(t, a, userText("c1", "clean up"))
	if paused.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("the first turn = %s, want input-required", paused.Status.State)
	}
	o.mu.Lock()
	delete(o.sessions, sessionKey{ownerA, "c1"})
	o.mu.Unlock()
	r := ended(t, streamAsync(ctx, a, approvalReply(paused, true, "")), "the answer")
	if r.err != nil || r.status == nil || r.status.Status.State != a2a.TaskStateFailed {
		t.Fatalf("the answer ended %v (status %+v), want the task failed", r.err, r.status)
	}
	got, err := o.st.Get(as(t.Context(), ownerA), paused.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Task.Status.State != a2a.TaskStateFailed || got.Task.Status.Message == nil ||
		statusText(got.Task) != pausedSessionGoneText {
		t.Fatalf("the stored task = %s (%+v), want failed with the fixed text", got.Task.Status.State, got.Task.Status.Message)
	}
	if n := len(fake.sessions); n != 1 {
		t.Fatalf("%d sessions created, want the first alone", n)
	}
	if slices.ContainsFunc(fake.sentEvents(), func(ev sentEvent) bool { return ev.out.Confirmation != nil }) {
		t.Fatal("the answer was sent to a session")
	}
}

// The cleanup of a cancel of a task, which a2a-go runs on an ExecutorContext of its own, perhaps before the
// execution's, leaves the paused task of an execution that ended in a session let go of to that execution's cleanup,
// which forgets it only when its result is the pause.
func TestACancelsCleanupLeavesTheExecutionsPausedTask(t *testing.T) {
	fake := newFake(approvalScript)
	o := newOwnersExec(t, fake)
	a := o.client(t, ownerA)
	paused, _ := turn(t, a, userText("c1", "clean up"))
	other, _ := turn(t, a, userText("c2", "clean up"))
	ctx := as(t.Context(), ownerA)
	kept := func(id a2a.TaskID) bool {
		_, err := o.st.Get(ctx, id)
		return err == nil
	}

	letGo := func(ec *a2asrv.ExecutorContext) {
		turn := o.startTurn(ec, ownerA)
		o.endTurn(ec.TaskID, turn)
		o.mu.Lock()
		turn.letGo = true
		o.mu.Unlock()
	}
	execution := &a2asrv.ExecutorContext{TaskID: paused.ID, ContextID: "c1"}
	letGo(execution)
	o.Cleanup(t.Context(), &a2asrv.ExecutorContext{TaskID: paused.ID, ContextID: "c1"}, nil, errors.New("interrupt failed"))
	if !kept(paused.ID) {
		t.Fatal("a cancel's cleanup forgot the execution's paused task")
	}
	o.Cleanup(t.Context(), execution, paused, nil)
	if kept(paused.ID) {
		t.Fatal("the execution's cleanup kept its paused task")
	}

	settled := &a2asrv.ExecutorContext{TaskID: other.ID, ContextID: "c2"}
	letGo(settled)
	o.Cleanup(t.Context(), settled, &a2a.Task{ID: other.ID, ContextID: "c2", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}, nil)
	if !kept(other.ID) {
		t.Fatal("the cleanup of an execution whose result is no pause forgot its task")
	}
}

// pauseWriteHeld is the server's task store with the first write of a paused task held at g: a2a-go's consumer
// stores an execution's last event after Execute has returned.
type pauseWriteHeld struct {
	*store.Store
	g    *gate
	once sync.Once
}

func (s *pauseWriteHeld) Update(ctx context.Context, req *taskstore.UpdateRequest) (taskstore.TaskVersion, error) {
	if req.Task.Status.State == a2a.TaskStateInputRequired {
		s.once.Do(s.g.hold)
	}
	return s.Store.Update(ctx, req)
}

// serveTasksAs serves exec as serveAs does, with a2a-go writing the tasks through st, and its callers named by the
// owner header.
func serveTasksAs(t *testing.T, exec *Executor, st runtime.Store, tel *telemetry.Telemetry) string {
	t.Helper()
	srv := httptest.NewServer(nil)
	t.Cleanup(srv.Close)
	url := srv.URL + runtime.A2APath
	check := &auth.Check{Verifier: byHeader{}, Log: slog.New(slog.DiscardHandler)}
	srv.Config.Handler = telemetry.Extract(Addon("9.9.9-test", API{}).Handler(exec, st, check, url, tel))
	return url
}

// A turn that pauses just before its owner's retirement, or removal, in a context where a turn of a session let go of
// earlier still runs, so that the owner call keeps the context's tasks, and whose pause a2a-go stores after the call,
// leaves no task once a2a-go has cleaned it up: its session is archived, and an answer finds no task.
func TestATurnThatPausesJustBeforeAnOwnerCallLeavesNoTask(t *testing.T) {
	for _, tc := range []struct {
		name  string
		letGo func(t *testing.T, o *ownersExec, fake *fakeBackend)
	}{
		{"retirement", func(t *testing.T, o *ownersExec, fake *fakeBackend) {
			if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a3", "env_a")); err != nil {
				t.Fatal(err)
			}
		}},
		{"removal", func(t *testing.T, o *ownersExec, _ *fakeBackend) {
			if err := o.RemoveOwner(t.Context(), ownerA); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(func(session string, out Outbound) []Event {
				if out.Message != nil && *out.Message == "hold" {
					return kitScript(session, out)
				}
				return approvalScript(session, out)
			})
			o := newOwnersExec(t, fake)
			g := newGate(t)
			url := serveTasksAs(t, o.Executor, &pauseWriteHeld{Store: o.st, g: g}, o.tel)
			ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
			defer cancel()
			o.clk.ticking(time.Millisecond)
			heldTask(ctx, t, o.client(t, ownerA), "c1")
			if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
				t.Fatal(err)
			}
			paused := streamAsync(ctx, dial(t, url, asOwner(ownerA)), userText("c1", "clean up"))
			g.reached(t)
			session := o.sessionOf(t, ownerA, "c1")
			waitUntil(t, "the pausing turn's Execute to return", func() bool { return o.turnsOf(ownerA) == 1 })
			tc.letGo(t, o, fake)
			if !slices.Contains(fake.archivedSessions(), session) {
				t.Fatalf("archived %v, want the paused turn's session %s", fake.archivedSessions(), session)
			}
			g.release()
			r := ended(t, paused, "the pausing turn")
			if r.err != nil || r.status == nil || r.status.Status.State != a2a.TaskStateInputRequired {
				t.Fatalf("the pausing turn ended %v (status %+v), want input-required", r.err, r.status)
			}
			waitUntil(t, "the paused task to be forgotten", func() bool {
				_, err := o.st.Get(as(t.Context(), ownerA), r.status.TaskID)
				return errors.Is(err, a2a.ErrTaskNotFound)
			})
		})
	}
}

// admittedOf counts owner's admitted messages whose turns the kit has not cleaned up: the kit releases each after
// the executor's Cleanup has returned.
func (o *ownersExec) admittedOf(owner string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	if entry := o.agents[owner]; entry != nil {
		return entry.admitted
	}
	return 0
}

// Of two turns of one context in flight at a retirement, before either has a session, the one whose session CMA
// creates across the retirement pauses in a retired session and leaves no task; the other, which then starts a session
// on the new agent, keeps its paused task.
func TestAPauseInASessionCreatedAcrossARetirementIsForgottenAlone(t *testing.T) {
	fake := newFake(approvalScript)
	g := newGate(t)
	holdCreateOf(fake, "c1", g)
	o := newOwnersExec(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	a := o.client(t, ownerA)
	first := streamAsync(ctx, a, userText("c1", "clean up"))
	g.reached(t)
	second := streamAsync(ctx, a, userText("c1", "clean up too"))
	waitUntil(t, "the second turn to start", func() bool { return o.turnsOf(ownerA) == 2 })
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	g.release()
	retired, renewed := ended(t, first, "the first turn"), ended(t, second, "the second turn")
	for _, r := range []streamed{retired, renewed} {
		if r.err != nil || r.status == nil || r.status.Status.State != a2a.TaskStateInputRequired {
			t.Fatalf("a turn ended %v (status %+v), want input-required", r.err, r.status)
		}
	}
	waitUntil(t, "the kit to clean up both turns", func() bool { return o.admittedOf(ownerA) == 0 })
	if _, err := o.st.Get(as(t.Context(), ownerA), retired.status.TaskID); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("the task paused in the retired session: %v, want task not found", err)
	}
	if _, err := o.st.Get(as(t.Context(), ownerA), renewed.status.TaskID); err != nil {
		t.Fatalf("the task paused in the new agent's session: %v, want kept", err)
	}
	if s := o.sessionOf(t, ownerA, "c1"); fake.created(t, s).agentID != "agent_a2" {
		t.Fatalf("c1's session = %s, want one on agent_a2", s)
	}
}

// A turn of another owner that pauses in its session across an owner's retirement keeps its task.
func TestARetirementLeavesAnotherOwnersPauseAlone(t *testing.T) {
	fake := newFake(approvalScript)
	g := newGate(t)
	holdSendOf(fake, "clean up b", g)
	o := newOwnersExec(t, fake)
	ctx, cancel := context.WithTimeout(t.Context(), 4*waitLimit)
	defer cancel()
	other := streamAsync(ctx, o.client(t, ownerB), userText("c1", "clean up b"))
	g.reached(t)
	if err := o.RetireOwner(t.Context(), ownerA, fake.agent("agent_a2", "env_a")); err != nil {
		t.Fatal(err)
	}
	g.release()
	r := ended(t, other, "the other owner's turn")
	if r.err != nil || r.status == nil || r.status.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("the other owner's turn ended %v (status %+v), want input-required", r.err, r.status)
	}
	waitUntil(t, "the kit to clean up the turn", func() bool { return o.admittedOf(ownerB) == 0 })
	if _, err := o.st.Get(as(t.Context(), ownerB), r.status.TaskID); err != nil {
		t.Fatalf("the other owner's paused task: %v, want kept", err)
	}
}

// A ClaudeManagedAgent's task a restart cut off is its owner's: the interrupt reaches that owner's session of the
// context, not another owner's under the same context ID, and the turn is counted under its own agent.
func TestAnInterruptedTurnIsMatchedToItsOwner(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	turn(t, o.client(t, ownerA), userText("c1", "hello"))
	turn(t, o.client(t, ownerB), userText("c1", "hello"))
	sessionA, sessionB := o.sessionOf(t, ownerA, "c1"), o.sessionOf(t, ownerB, "c1")
	cut := &a2a.Task{ID: "cut-off", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateWorking}}
	if _, err := o.st.Create(as(t.Context(), ownerA), cut); err != nil {
		t.Fatal(err)
	}
	settled, err := o.st.SettleInterrupted(t.Context(), "interrupted")
	if err != nil {
		t.Fatal(err)
	}
	if len(settled.Failed) != 1 || settled.Owners[cut.ID] != ownerA {
		t.Fatalf("settled %+v, want the cut-off task failed as ownerA's", settled)
	}
	o.Interrupted(t.Context(), settled)
	interrupted := func(session string) bool {
		return slices.ContainsFunc(fake.sentEvents(), func(ev sentEvent) bool { return ev.session == session && ev.out.Interrupt })
	}
	if !interrupted(sessionA) || interrupted(sessionB) {
		t.Fatalf("interrupted ownerA's session %v and ownerB's %v, want ownerA's alone", interrupted(sessionA), interrupted(sessionB))
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_turns_total{agent="team-a/reviewer",outcome="interrupted"}`: "1"})
	if got := series(t, o.tel, `agentkourier_cma_agent_turns_total{agent="legacy",outcome="interrupted"}`); got != "" {
		t.Fatalf("counted %s interrupted under the legacy agent, want none", got)
	}
}

// A cut-off task the settlement names no owner of, stored before the store recorded owners, is the legacy agent's.
func TestAnInterruptedTurnWithNoOwnerIsTheLegacyAgents(t *testing.T) {
	fake := newFake(kitScript)
	o := newOwnersExec(t, fake)
	turn(t, o.client(t, auth.Caller), userText("c1", "hello"))
	session := o.sessionOf(t, auth.Caller, "c1")
	o.Interrupted(t.Context(), kitstore.Settlement{Failed: []*a2a.Task{{ID: "cut-off", ContextID: "c1"}}})
	if !slices.ContainsFunc(fake.sentEvents(), func(ev sentEvent) bool { return ev.session == session && ev.out.Interrupt }) {
		t.Fatalf("the legacy agent's session %s was not interrupted", session)
	}
	wantSeries(t, o.tel, map[string]string{`agentkourier_cma_agent_turns_total{agent="legacy",outcome="interrupted"}`: "1"})
}

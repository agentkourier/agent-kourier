package adapter

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
)

// calls records the writes that reach a fake Managed Agents API, in order: "update" for a session update, and the
// type of each event sent. A send that refuse, when set, picks, given the writes before it and the types it sends, is
// answered with a 400 and does not reach the fake.
type calls struct {
	next   http.Handler
	mu     sync.Mutex
	seen   []string
	refuse func(before, types []string) bool
}

func (c *calls) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/sessions/") {
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var body struct {
			Events []struct {
				Type string `json:"type"`
			} `json:"events"`
		}
		c.mu.Lock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			if json.Unmarshal(raw, &body) == nil {
				var types []string
				for _, ev := range body.Events {
					types = append(types, ev.Type)
				}
				if c.refuse != nil && c.refuse(c.seen, types) {
					c.mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"refused by the test"}}`)
					return
				}
				c.seen = append(c.seen, types...)
			}
		case !strings.Contains(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/"):
			c.seen = append(c.seen, "update")
		}
		c.mu.Unlock()
	}
	c.next.ServeHTTP(w, r)
}

// writes are the writes recorded so far.
func (c *calls) writes() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen)
}

// overFake is an executor on the SDK over fake, serving the legacy agent's owner with limits, the record of the writes
// that reach the fake, and a client of the executor.
func overFake(t *testing.T, fake *fakecma.Server, limits agents.TurnLimits) (*Executor, *calls, *a2aclient.Client) {
	t.Helper()
	rec := &calls{next: fake}
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	t.Cleanup(fake.Close) // before the server's Close, which waits for the open streams
	sdk := &SDK{Client: clientOf(srv.URL), AgentID: fakeAgentID, EnvironmentID: fakeEnvironmentID}
	st := newStore(t, nil)
	exec := &Executor{Store: st, Keepalive: time.Hour, Sessions: sdk, Log: slog.New(slog.DiscardHandler)}
	exec.ServeOwner(auth.Caller, Agent{AgentID: fakeAgentID, EnvironmentID: fakeEnvironmentID, Creator: sdk, Limits: limits})
	return exec, rec, serve(t, exec, st, nil)
}

// stopsFirst is an agent that stops a session's first message at its budget as stop says, after saying "part one", and
// answers every other event as fakecma.Echo does but for answer, when set, which answers an interrupt instead.
func stopsFirst(stop []fakecma.Event, answer fakecma.Script) fakecma.Script {
	var mu sync.Mutex
	stopped := map[string]bool{}
	return func(ctx context.Context, s fakecma.Session, in fakecma.Received) []fakecma.Event {
		mu.Lock()
		first := in.Type == fakecma.TypeUserMessage && !stopped[s.ID]
		if first {
			stopped[s.ID] = true
		}
		mu.Unlock()
		switch {
		case first:
			return append([]fakecma.Event{fakecma.Running(), fakecma.Say("part one")}, stop...)
		case answer != nil && in.Type == fakecma.TypeUserInterrupt:
			return answer(ctx, s, in)
		}
		return fakecma.Echo(ctx, s, in)
	}
}

// stoppedTurn runs a context's first turn, which the agent stops at the session's budget, and marks the session's
// budget all spent. It returns the failed task and the session.
func stoppedTurn(t *testing.T, fake *fakecma.Server, h *a2aclient.Client) (*a2a.Task, string) {
	t.Helper()
	task, session := stopTurn(t, fake, h)
	fake.SetListCost(session, 2000)
	return task, session
}

// stopTurn is stoppedTurn without the spend: the API reports none for the session.
func stopTurn(t *testing.T, fake *fakecma.Server, h *a2aclient.Client) (*a2a.Task, string) {
	t.Helper()
	task, _ := turn(t, h, userText("", "work"))
	if task.Status.State != a2a.TaskStateFailed || task.Status.Message.Metadata["code"] != "budget" {
		t.Fatalf("the first turn = %s (%q), want failed at the budget", task.Status.State, statusText(task))
	}
	sessions := fake.Sessions()
	if len(sessions) != 1 || !sessions[0].AtBudget {
		t.Fatalf("sessions = %+v, want one, at its budget", sessions)
	}
	return task, sessions[0].ID
}

// interrupts counts the interrupts among writes.
func interrupts(writes []string) int {
	n := 0
	for _, w := range writes {
		if w == fakecma.TypeUserInterrupt {
			n++
		}
	}
	return n
}

// partsText is the text of parts.
func partsText(parts []*a2a.Part) string {
	var b strings.Builder
	for _, p := range parts {
		if s, ok := p.Content.(a2a.Text); ok {
			b.WriteString(string(s))
		}
	}
	return b.String()
}

// heldLeft is work left at a budget that runs, once resumed, until the test ends, unless an interrupt stops it.
func heldLeft(t *testing.T) []fakecma.Event {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	return []fakecma.Event{fakecma.Say("old leftover"), fakecma.Hold(release), fakecma.Say("more old work"),
		fakecma.Idle("end_turn")}
}

// quickLeft is work left at a budget that ends on its own as soon as it resumes.
func quickLeft() []fakecma.Event {
	return []fakecma.Event{fakecma.Say("old leftover"), fakecma.Idle("end_turn")}
}

// answeredAlone checks that task completed with "echo: text", and that none of events carried old work's output.
func answeredAlone(t *testing.T, task *a2a.Task, events []a2a.Event, text string) {
	t.Helper()
	if task.Status.State != a2a.TaskStateCompleted || artifactText(task) != "echo: "+text {
		t.Fatalf("the turn = %s (%q) with %q, want completed with its own answer alone", task.Status.State,
			statusText(task), artifactText(task))
	}
	for _, ev := range events {
		if a, ok := ev.(*a2a.TaskArtifactUpdateEvent); ok && strings.Contains(partsText(a.Artifact.Parts), "old") {
			t.Fatalf("the old work's output reached the turn: %q", partsText(a.Artifact.Parts))
		}
	}
}

// turnResult is how a turn ended: its task and the events its stream carried.
type turnResult struct {
	task   *a2a.Task
	events []a2a.Event
}

// turnInBackground sends msg as turn does, on a goroutine of its own, and returns a function that waits for the turn
// to end and fails the test if it does not within 10 seconds (turn's own bound is 5).
func turnInBackground(t *testing.T, h *a2aclient.Client, msg *a2a.Message) func() turnResult {
	done := make(chan turnResult, 1)
	go func() {
		task, events := turn(t, h, msg)
		done <- turnResult{task, events}
	}()
	return func() turnResult {
		t.Helper()
		select {
		case r := <-done:
			return r
		case <-time.After(10 * time.Second):
			t.Fatal("the turn did not end within 10s")
			return turnResult{}
		}
	}
}

// abandoned is the end of the writes of a turn that abandoned its session's work: the lift of the budget, the
// interrupt once the work resumed, and the message.
var abandoned = []string{"update", fakecma.TypeUserInterrupt, fakecma.TypeUserMessage}

// A turn stopped at the budget in the middle of its work leaves work that CMA resumes by itself once the next turn
// raises the budget. The next turn abandons it: it waits for the work's status_running, interrupts it then, and waits
// for the session to idle before it sends its message, so that its reply holds its own answer alone. The work here runs
// until an interrupt stops it, and CMA drops an interrupt sent before the resumed running (fakecma), so a turn that
// interrupted straight after the raise would wait out its bound and fail. The turn knows the session stopped at its
// budget even when the consumed cost the API reports lags behind it, or is not reported.
func TestAMidWorkBudgetStopIsAbandonedByTheNextTurn(t *testing.T) {
	for _, tc := range []struct {
		name     string
		delay    time.Duration
		listCost int64
		budget   int64 // what the next turn raises the budget to
	}{
		{"resumed as CMA resumes it", fakecma.DefaultResumeDelay, 2000, 4000},
		{"resumed at once", 0, 2000, 4000},
		{"its spend reported behind", fakecma.DefaultResumeDelay, 1900, 4000},
		{"its spend past the budget", fakecma.DefaultResumeDelay, 2100, 4100},
		{"no spend reported", fakecma.DefaultResumeDelay, 0, 4000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakecma.New()
			fake.SetScript(stopsFirst(fakecma.StopAtBudget(heldLeft(t)...), nil))
			fake.SetResumeDelay(tc.delay)
			exec, rec, h := overFake(t, fake, twenty)
			exec.abandonBound = 2 * time.Second
			first, session := stopTurn(t, fake, h)
			if tc.listCost > 0 {
				fake.SetListCost(session, tc.listCost)
			}

			next, events := turn(t, h, userText(first.ContextID, "next"))
			answeredAlone(t, next, events, "next")
			if got, want := rec.writes(), append([]string{fakecma.TypeUserMessage}, abandoned...); !slices.Equal(got, want) {
				t.Fatalf("writes = %q, want %q: the message, then the raise, the interrupt and the next message", got, want)
			}
			s, _ := fake.Session(session)
			if s.AtBudget {
				t.Error("the session is still at its budget")
			}
			if s.Budget == nil || *s.Budget != tc.budget {
				t.Errorf("the budget is %v cents, want %d", s.Budget, tc.budget)
			}
		})
	}
}

// A turn stopped at the budget as it ended leaves nothing: the next turn raises the budget and sends its message, with
// no interrupt, and the stray idle the raise brings, which comes before its message's echo, does not end it.
func TestAnEndOfTurnBudgetStopLeavesTheNextTurnAsItWas(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(stopsFirst(fakecma.EndAtBudget(), nil))
	fake.SetResumeDelay(time.Hour) // the stray idle comes as the next message arrives, on the open stream
	_, rec, h := overFake(t, fake, twenty)
	first, _ := stoppedTurn(t, fake, h)

	next, _ := turn(t, h, userText(first.ContextID, "next"))
	if next.Status.State != a2a.TaskStateCompleted || artifactText(next) != "echo: next" {
		t.Fatalf("the next turn = %s with %q, want completed with its answer", next.Status.State, artifactText(next))
	}
	if got, want := rec.writes(), []string{fakecma.TypeUserMessage, "update", fakecma.TypeUserMessage}; !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q: no interrupt", got, want)
	}
}

// When the session neither resumes work nor idles within the bound after the lift, the turn fails with a text that
// names the step, and sends no message and no interrupt. The mark is cleared, so that the context's next turn sends its
// message as usual.
func TestAnAbandonThatDoesNotSettleFailsTheTurn(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(stopsFirst(fakecma.StopAtBudget(quickLeft()...), nil))
	fake.SetResumeDelay(time.Hour) // the work resumes only when the next event is sent
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = 200 * time.Millisecond
	first, session := stoppedTurn(t, fake, h)

	start := time.Now()
	next, _ := turn(t, h, userText(first.ContextID, "next"))
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the turn took %s, want it cut at the bound", took)
	}
	want := "The session did not settle within 200ms after the adapter lifted its budget, so the adapter did not send " +
		"the message."
	if next.Status.State != a2a.TaskStateFailed || statusText(next) != want {
		t.Fatalf("the next turn = %s (%q), want failed with %q", next.Status.State, statusText(next), want)
	}
	if got, want := rec.writes(), []string{fakecma.TypeUserMessage, "update"}; !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q: no interrupt, no message", got, want)
	}

	fake.SetListCost(session, 2100)
	again, events := turn(t, h, userText(first.ContextID, "again"))
	answeredAlone(t, again, events, "again")
	if n := interrupts(rec.writes()); n != 0 {
		t.Fatalf("%d interrupts, want none: the mark was cleared", n)
	}
}

// Once the work resumed and the turn interrupted it, the turn waits for the session's idle, not for the interrupt's
// echo: the session may not have stopped yet when it echoes. Here the echo comes alone, and the idle only once the test
// publishes it; no message is sent before.
func TestTheAbandonWaitsForTheIdleAfterTheInterrupt(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(func(ctx context.Context, s fakecma.Session, in fakecma.Received) []fakecma.Event {
		if in.Type == fakecma.TypeUserInterrupt {
			return nil // its echo alone
		}
		return fakecma.Echo(ctx, s, in)
	})
	// At its cap by the spend it reports, and restored, so that the next turn takes the safe path; the fake resumes
	// nothing for it, and the test publishes the session's events.
	id := fake.Seed(fakecma.Session{AgentID: fakeAgentID, EnvironmentID: fakeEnvironmentID, Budget: cents(2000),
		ListCost: cents(2000), Metadata: map[string]string{contextMetadataKey: "c1"}})
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = 3 * time.Second
	if err := exec.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	next := turnInBackground(t, h, userText("c1", "next"))
	waitUntil(t, "the raise", func() bool { return slices.Contains(rec.writes(), "update") })
	fake.Publish(id, fakecma.Running(), fakecma.Say("old leftover"))
	waitUntil(t, "the interrupt", func() bool { return slices.Contains(rec.writes(), fakecma.TypeUserInterrupt) })
	time.Sleep(200 * time.Millisecond)
	if writes := rec.writes(); slices.Contains(writes, fakecma.TypeUserMessage) {
		t.Fatalf("writes = %q: the message went before the session idled", writes)
	}
	fake.Publish(id, fakecma.ThreadIdle("end_turn"), fakecma.Idle("end_turn"))
	r := next()
	answeredAlone(t, r.task, r.events, "next")
	if got := rec.writes(); !slices.Equal(got, abandoned) {
		t.Fatalf("writes = %q, want %q", got, abandoned)
	}
}

// Resumed work that pauses on a tool call before the interrupt reaches it (a sandbox call, on a self-hosted
// environment) has not settled: the turn waits, interrupts the work again when it runs again, and sends its message
// only once the session idles for good.
func TestAToolPauseAfterTheResumeDoesNotSettleTheWait(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(func(ctx context.Context, s fakecma.Session, in fakecma.Received) []fakecma.Event {
		if in.Type == fakecma.TypeUserInterrupt {
			return nil // its echo alone
		}
		return fakecma.Echo(ctx, s, in)
	})
	id := fake.Seed(fakecma.Session{AgentID: fakeAgentID, EnvironmentID: fakeEnvironmentID, Budget: cents(2000),
		ListCost: cents(2000), Metadata: map[string]string{contextMetadataKey: "c1"}})
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = 3 * time.Second
	if err := exec.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	next := turnInBackground(t, h, userText("c1", "next"))
	waitUntil(t, "the raise", func() bool { return slices.Contains(rec.writes(), "update") })
	fake.Publish(id, fakecma.Running())
	waitUntil(t, "the interrupt", func() bool { return slices.Contains(rec.writes(), fakecma.TypeUserInterrupt) })
	fake.Publish(id, fakecma.ThreadIdle("requires_action"), fakecma.Idle("requires_action"))
	time.Sleep(200 * time.Millisecond)
	if writes := rec.writes(); slices.Contains(writes, fakecma.TypeUserMessage) {
		t.Fatalf("writes = %q: the message went while the resumed work waited on a tool call", writes)
	}
	fake.Publish(id, fakecma.Running(), fakecma.Say("old leftover"))
	waitUntil(t, "the second interrupt", func() bool {
		n := 0
		for _, w := range rec.writes() {
			if w == fakecma.TypeUserInterrupt {
				n++
			}
		}
		return n == 2
	})
	fake.Publish(id, fakecma.ThreadIdle("end_turn"), fakecma.Idle("end_turn"))
	r := next()
	answeredAlone(t, r.task, r.events, "next")
	want := []string{"update", fakecma.TypeUserInterrupt, fakecma.TypeUserInterrupt, fakecma.TypeUserMessage}
	if got := rec.writes(); !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q", got, want)
	}
}

// Resumed work that reaches the raised budget before the interrupt stops it has settled, at its cap: the turn ends at
// once with the budget's code, not at the wait's bound, and its message is not sent. The work may have stopped in the
// middle again, so the next turn abandons what is left before it sends its message.
func TestResumedWorkThatStopsAtTheNewBudgetEndsTheTurn(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(func(ctx context.Context, s fakecma.Session, in fakecma.Received) []fakecma.Event {
		if in.Type == fakecma.TypeUserInterrupt {
			return nil // a session at its budget ignores it
		}
		return fakecma.Echo(ctx, s, in)
	})
	id := fake.Seed(fakecma.Session{AgentID: fakeAgentID, EnvironmentID: fakeEnvironmentID, Budget: cents(2000),
		ListCost: cents(2000), Metadata: map[string]string{contextMetadataKey: "c1"}})
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = 20 * time.Second // far past the test's own wait: the idle ends the turn, not the bound
	if err := exec.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	count := func(write string) (n int) {
		for _, w := range rec.writes() {
			if w == write {
				n++
			}
		}
		return n
	}
	stopped := turnInBackground(t, h, userText("c1", "next"))
	waitUntil(t, "the raise", func() bool { return count("update") == 1 })
	fake.Publish(id, fakecma.Running())
	waitUntil(t, "the interrupt", func() bool { return count(fakecma.TypeUserInterrupt) == 1 })
	start := time.Now()
	fake.Publish(id, fakecma.ThreadIdle("budget_reached"), fakecma.Idle("budget_reached"))
	r := stopped()
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the turn ended %s after the work stopped at the budget, want at once", took)
	}
	if r.task.Status.State != a2a.TaskStateFailed || r.task.Status.Message.Metadata["code"] != "budget" ||
		statusText(r.task) != abandonBudgetText {
		t.Fatalf("the turn ended %s with %q (%v), want failed with %q and code budget", r.task.Status.State,
			statusText(r.task), r.task.Status.Message.Metadata, abandonBudgetText)
	}
	if n := count(fakecma.TypeUserMessage); n != 0 {
		t.Fatalf("writes = %q: the message went to a session at its budget", rec.writes())
	}

	// The spend the API reports is below the new budget here, as a late report would be: the next turn waits all the same.
	again := turnInBackground(t, h, userText("c1", "again"))
	waitUntil(t, "the second raise", func() bool { return count("update") == 2 })
	fake.Publish(id, fakecma.Running())
	waitUntil(t, "the second interrupt", func() bool { return count(fakecma.TypeUserInterrupt) == 2 })
	fake.Publish(id, fakecma.ThreadIdle("end_turn"), fakecma.Idle("end_turn"))
	r = again()
	answeredAlone(t, r.task, r.events, "again")
}

// A message that cannot be sent once the turn abandoned the work fails the turn; the work is gone all the same, so the
// mark is cleared, and the context's next turn does not wait.
func TestAMessageUnsentAfterAnAbandonClearsTheMark(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(stopsFirst(fakecma.StopAtBudget(heldLeft(t)...), nil))
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = time.Second
	first, session := stoppedTurn(t, fake, h)
	refused := false
	rec.mu.Lock()
	rec.refuse = func(before, types []string) bool {
		if !refused && slices.Contains(before, fakecma.TypeUserInterrupt) && slices.Equal(types, []string{fakecma.TypeUserMessage}) {
			refused = true
			return true
		}
		return false
	}
	rec.mu.Unlock()

	next, _ := turn(t, h, userText(first.ContextID, "next"))
	if next.Status.State != a2a.TaskStateFailed || statusText(next) != unsentText {
		t.Fatalf("the next turn = %s (%q), want failed with %q", next.Status.State, statusText(next), unsentText)
	}
	fake.SetListCost(session, 4000) // at the raised budget: a turn that waited would wait out its bound
	again, events := turn(t, h, userText(first.ContextID, "again"))
	answeredAlone(t, again, events, "again")
	if n := interrupts(rec.writes()); n != 1 {
		t.Fatalf("writes = %q: %d interrupts, want the abandon's alone", rec.writes(), n)
	}
}

// With the agent's spend limit removed after a mid-work stop, the next turn removes the budget, which resumes the work
// as a raise does, and abandons it the same way.
func TestRemovedLimitsAfterAMidWorkStopAbandonTheWork(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(stopsFirst(fakecma.StopAtBudget(heldLeft(t)...), nil))
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = 2 * time.Second
	first, session := stoppedTurn(t, fake, h)
	agent := exec.served()[auth.Caller]
	agent.Limits = agents.TurnLimits{}
	exec.ServeOwner(auth.Caller, agent)

	next, events := turn(t, h, userText(first.ContextID, "next"))
	answeredAlone(t, next, events, "next")
	if got, want := rec.writes(), append([]string{fakecma.TypeUserMessage}, abandoned...); !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q: the removal, the interrupt and the message", got, want)
	}
	if s, _ := fake.Session(session); s.Budget != nil {
		t.Fatalf("the session's budget = %d, want removed", *s.Budget)
	}
}

// A session restored after a restart has no mark: the executor does not know how its last turn ended. Its first turn
// under a spend limit waits after the raise only when the spend the API reports shows the session at its cap, and
// interrupts only work that resumes: a session stopped in the middle of its work answers the next message alone; one at
// its cap with nothing left idles after the raise, and gets no interrupt (one sent to an idle session is echoed and
// followed by nothing, live, so waiting on it would fail the turn); one below its cap, one whose spend the API does not
// report (it has tracked none), and one with no budget are not waited on.
func TestARestoredSessionTakesTheSafePath(t *testing.T) {
	for _, tc := range []struct {
		name       string
		session    func(t *testing.T) fakecma.Session
		interrupts int
	}{
		{"stopped mid-work", func(t *testing.T) fakecma.Session {
			return fakecma.Session{Budget: cents(2000), ListCost: cents(2000), AtBudget: true, Left: heldLeft(t)}
		}, 1},
		{"at its cap with nothing left", func(*testing.T) fakecma.Session {
			return fakecma.Session{Budget: cents(2000), ListCost: cents(2000), AtBudget: true}
		}, 0},
		{"below its cap", func(*testing.T) fakecma.Session {
			return fakecma.Session{Budget: cents(2000), ListCost: cents(100)}
		}, 0},
		{"no spend reported", func(*testing.T) fakecma.Session { return fakecma.Session{Budget: cents(2000)} }, 0},
		{"no budget", func(*testing.T) fakecma.Session { return fakecma.Session{ListCost: cents(100)} }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakecma.New()
			s := tc.session(t)
			s.AgentID, s.EnvironmentID, s.Metadata = fakeAgentID, fakeEnvironmentID, map[string]string{contextMetadataKey: "c1"}
			fake.Seed(s)
			exec, rec, h := overFake(t, fake, twenty)
			exec.abandonBound = 2 * time.Second
			if err := exec.Restore(t.Context()); err != nil {
				t.Fatalf("Restore: %v", err)
			}
			next, events := turn(t, h, userText("c1", "next"))
			answeredAlone(t, next, events, "next")
			writes := rec.writes()
			if n := interrupts(writes); n != tc.interrupts {
				t.Fatalf("writes = %q: %d interrupts, want %d", writes, n, tc.interrupts)
			}
			if tc.interrupts > 0 && !slices.Equal(writes, abandoned) {
				t.Fatalf("writes = %q, want %q", writes, abandoned)
			}
			// The turn ended normally, so the next one sends its message as usual.
			again, _ := turn(t, h, userText("c1", "again"))
			if again.Status.State != a2a.TaskStateCompleted {
				t.Fatalf("the turn after = %s (%q), want completed", again.Status.State, statusText(again))
			}
			if n := interrupts(rec.writes()); n != tc.interrupts {
				t.Fatalf("%d interrupts after a second turn, want %d", n, tc.interrupts)
			}
		})
	}
}

// A turn that ends before the session settles leaves the executor not knowing what the session has left, and the
// context's next turn takes the safe path: here the session is then stopped at its budget with work left, which the
// next turn abandons. The turn's first message runs ("part one") and then, as each case has it, stops at the budget
// with no thread idle to tell a mid-work stop from an end-of-turn one, or is cut off: its stream ends, its context is
// canceled (as a shutdown cancels it), or its time limit passes (whose interrupt may not stop the session).
func TestATurnThatEndsUnsettledLeavesTheSafePath(t *testing.T) {
	limited := agents.TurnLimits{MaxListCostCents: 2000, Timeout: 300 * time.Millisecond}
	for _, tc := range []struct {
		name   string
		limits agents.TurnLimits
		// stop is how the first message's turn ends after "part one"; nil leaves the session running.
		stop []fakecma.Event
		// cut ends the first turn, whose session is id, once it said "part one"; nil lets it end by itself.
		cut func(fake *fakecma.Server, id string, cancel context.CancelFunc)
	}{
		{"a budget idle with no thread idle", twenty, fakecma.StopAtBudget(quickLeft()...)[1:], nil},
		{"a stream that ends", twenty, nil, func(fake *fakecma.Server, id string, _ context.CancelFunc) { fake.EndStreams(id) }},
		{"a canceled context", twenty, nil, func(_ *fakecma.Server, _ string, cancel context.CancelFunc) { cancel() }},
		{"a time limit", limited, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakecma.New()
			first := map[string]bool{}
			var mu sync.Mutex
			fake.SetScript(func(ctx context.Context, s fakecma.Session, in fakecma.Received) []fakecma.Event {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case in.Type == fakecma.TypeUserInterrupt:
					return nil // the time limit's interrupt: its echo alone, and the session runs on
				case in.Type == fakecma.TypeUserMessage && !first[s.ID]:
					first[s.ID] = true
					return append([]fakecma.Event{fakecma.Running(), fakecma.Say("part one")}, tc.stop...)
				}
				return fakecma.Echo(ctx, s, in)
			})
			exec, rec, h := overFake(t, fake, tc.limits)
			exec.abandonBound = 2 * time.Second

			// The executor runs the first turn directly, so that the test holds its context.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			ec := &a2asrv.ExecutorContext{TaskID: "task-1", ContextID: "c1", Message: userText("c1", "work"),
				User: &a2asrv.User{Name: auth.Caller, Authenticated: true}}
			for ev, err := range exec.Execute(ctx, ec) {
				if err != nil {
					break // the canceled context's error
				}
				if a, ok := ev.(*a2a.TaskArtifactUpdateEvent); ok && partsText(a.Artifact.Parts) == "part one" && tc.cut != nil {
					tc.cut(fake, fake.Sessions()[0].ID, cancel)
				}
			}
			id := fake.Sessions()[0].ID
			if tc.stop == nil {
				// Cut off, the session ran on, and stopped at its budget with work left.
				fake.Publish(id, fakecma.StopAtBudget(quickLeft()...)...)
			}
			if s, _ := fake.Session(id); !s.AtBudget {
				t.Fatal("the session is not at its budget")
			}
			fake.SetListCost(id, 2000)
			before := interrupts(rec.writes())

			next, events := turn(t, h, userText("c1", "next"))
			answeredAlone(t, next, events, "next")
			writes := rec.writes()
			if !slices.Equal(writes[len(writes)-3:], abandoned) || interrupts(writes) != before+1 {
				t.Fatalf("writes = %q, want them to end with %q", writes, abandoned)
			}
		})
	}
}

// A turn whose abandon fails after the lift (its interrupt is refused, or its stream ends) leaves the next turn to the
// spend the API reports: the lift undid the stop at the budget, so with the session below its cap again the next turn
// sends its message without a wait.
func TestAFailedAbandonLeavesTheNextTurnToTheSpend(t *testing.T) {
	for _, tc := range []struct {
		name string
		// delay is when the session resumes its work unprompted.
		delay time.Duration
		// refuse refuses the turn's interrupt; endStream ends the session's stream once the turn lifted the budget.
		refuse, endStream bool
		text              string
	}{
		{"an unsent interrupt", fakecma.DefaultResumeDelay, true, false, interruptUnsentText},
		{"a stream that ends", time.Hour, false, true, "The connection to the agent's session was lost."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakecma.New()
			fake.SetScript(stopsFirst(fakecma.StopAtBudget(quickLeft()...), nil))
			fake.SetResumeDelay(tc.delay)
			exec, rec, h := overFake(t, fake, twenty)
			exec.abandonBound = time.Second
			first, session := stoppedTurn(t, fake, h)

			rec.mu.Lock()
			rec.refuse = func(_, types []string) bool {
				return tc.refuse && slices.Equal(types, []string{fakecma.TypeUserInterrupt})
			}
			rec.mu.Unlock()
			result := turnInBackground(t, h, userText(first.ContextID, "next"))
			if tc.endStream {
				waitUntil(t, "the raise", func() bool { return slices.Contains(rec.writes(), "update") })
				fake.EndStreams(session)
			}
			if next := result().task; next.Status.State != a2a.TaskStateFailed || statusText(next) != tc.text {
				t.Fatalf("the next turn = %s (%q), want failed with %q", next.Status.State, statusText(next), tc.text)
			}
			rec.mu.Lock()
			rec.refuse = nil
			rec.mu.Unlock()

			fake.SetListCost(session, 2100) // below the raised budget of 4000
			before := len(rec.writes())
			again, events := turn(t, h, userText(first.ContextID, "again"))
			answeredAlone(t, again, events, "again")
			if got, want := rec.writes()[before:], []string{"update", fakecma.TypeUserMessage}; !slices.Equal(got, want) {
				t.Fatalf("the turn after wrote %q, want %q: no wait, no interrupt", got, want)
			}
		})
	}
}

// A budget_reached idle that was on its way when the turn lifted the budget does not end the wait: the work the
// session resumes after it is still interrupted.
func TestABudgetIdleFromBeforeTheLiftDoesNotSettleTheWait(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(stopsFirst(fakecma.StopAtBudget(heldLeft(t)...), nil))
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = 2 * time.Second
	first, session := stoppedTurn(t, fake, h)

	result := turnInBackground(t, h, userText(first.ContextID, "next"))
	waitUntil(t, "the raise", func() bool { return slices.Contains(rec.writes(), "update") })
	fake.Publish(session, fakecma.Idle("budget_reached")) // before the resume, DefaultResumeDelay after the raise
	r := result()
	answeredAlone(t, r.task, r.events, "next")
	if got, want := rec.writes(), append([]string{fakecma.TypeUserMessage}, abandoned...); !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q", got, want)
	}
}

// A cancel while the turn waits for the abandoned work to stop ends the turn canceled, and its message is not sent.
// The cancel's interrupt, sent before the work resumes, is dropped (fakecma); the turn's own, once it runs, stops it.
func TestACancelWhileAbandoningEndsTheTurn(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(stopsFirst(fakecma.StopAtBudget(heldLeft(t)...), nil))
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = 3 * time.Second
	first, _ := stoppedTurn(t, fake, h)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var id a2a.TaskID
	var last a2a.Event
	for ev, err := range h.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: userText(first.ContextID, "next")}) {
		if err != nil {
			t.Fatalf("stream error: %v", err)
		}
		last = ev
		if s, ok := ev.(*a2a.TaskStatusUpdateEvent); ok && s.Status.State == a2a.TaskStateWorking && id == "" {
			id = s.TaskID
			if _, err := h.CancelTask(ctx, &a2a.CancelTaskRequest{ID: id}); err != nil {
				t.Fatalf("CancelTask: %v", err)
			}
		}
	}
	if s, ok := last.(*a2a.TaskStatusUpdateEvent); !ok || s.Status.State != a2a.TaskStateCanceled {
		t.Fatalf("the turn ended with %+v, want canceled", last)
	}
	for _, w := range rec.writes()[1:] {
		if w == fakecma.TypeUserMessage {
			t.Fatalf("writes = %q: the canceled turn sent its message", rec.writes())
		}
	}
}

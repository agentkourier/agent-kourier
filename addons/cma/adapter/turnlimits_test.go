package adapter

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
)

// limited is an adapter over fake whose one agent, the legacy agent's owner, has limits, observed by tel, with a log
// written to log. It returns the executor and a client.
func limited(t *testing.T, fake *fakeBackend, limits agents.TurnLimits, tel *telemetry.Telemetry, log *syncBuffer) (*Executor, *a2aclient.Client) {
	t.Helper()
	st := newStore(t, nil)
	exec := &Executor{Store: st, Keepalive: time.Hour, Sessions: fake, Log: slog.New(slog.NewTextHandler(log, nil))}
	exec.ServeOwner(auth.Caller, Agent{AgentID: fakeAgentID, EnvironmentID: fakeEnvironmentID, Creator: fake, Limits: limits})
	var err error
	if exec.Metrics, err = NewMetrics(tel, exec, nil); err != nil {
		t.Fatal(err)
	}
	return exec, serve(t, exec, st, tel)
}

// syncBuffer is a log that tests read while turns write to it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// twenty is a spend limit of 20 US dollars a turn.
var twenty = agents.TurnLimits{MaxListCostCents: 2000}

// done is an agent that completes each turn.
var done = script(say("ok"), idle(stopEndTurn))

// onlySession is the one session fake made.
func onlySession(t *testing.T, fake *fakeBackend) string {
	t.Helper()
	if n := fake.sessionCount(); n != 1 {
		t.Fatalf("sessions created = %d, want 1", n)
	}
	return "sesn_1"
}

// The first turn of a context creates its session with a budget of the turn's spend limit, and reads or sets nothing
// else: the budget is the turn's.
func TestANewSessionIsCreatedWithTheTurnBudget(t *testing.T) {
	fake := newFake(done)
	_, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
	if task, _ := turn(t, h, userText("", "go")); task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s (%q), want completed", task.Status.State, statusText(task))
	}
	session := onlySession(t, fake)
	if got := fake.created(t, session).budget; got == nil || *got != 2000 {
		t.Fatalf("the session's budget = %s, want 2000 cents", centsText(got))
	}
	if fake.spendReads != 0 || len(fake.budgetCalls(session)) != 0 {
		t.Fatalf("the first turn read the spend %d times and set the budget %v, want neither", fake.spendReads, fake.budgetCalls(session))
	}
}

// Before each later turn the budget is set to what the session has consumed plus the turn's limit, so each turn may
// spend the limit whatever the turns before it spent; while the API reports no consumed cost, to the budget plus the
// limit. An answer to a paused task is a turn too.
func TestALaterTurnRaisesTheBudget(t *testing.T) {
	fake := newFake(approvalScript)
	_, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
	paused, _ := turn(t, h, userText("", "go"))
	if paused.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("state = %s, want input-required", paused.Status.State)
	}
	session := onlySession(t, fake)

	fake.spent(session, cents(1500), cents(2000))
	if done, _ := turn(t, h, approvalReply(paused, true, "")); done.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("the answer's turn = %s (%q), want completed", done.Status.State, statusText(done))
	}
	fake.spent(session, nil, cents(3500))
	if next, _ := turn(t, h, userText(paused.ContextID, "again")); next.Status.State != a2a.TaskStateInputRequired {
		t.Fatalf("the next turn = %s (%q), want input-required", next.Status.State, statusText(next))
	}
	if got, want := fake.budgetCalls(session), []int64{3500, 5500}; !slices.Equal(got, want) {
		t.Fatalf("budgets set = %v, want %v: consumed plus the limit, then the budget plus the limit", got, want)
	}
	// The budget is set before the turn's message goes out, so that the turn runs under it.
	if sent := fake.sentEvents(); len(sent) != 3 || sent[2].out.Message == nil {
		t.Fatalf("sent = %+v, want the message, the answer and the next message", sent)
	}
}

// A ceiling already at consumed plus the limit is left as it is.
func TestABudgetAlreadyRightIsLeft(t *testing.T) {
	fake := newFake(done)
	_, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
	first, _ := turn(t, h, userText("", "go"))
	session := onlySession(t, fake)
	fake.spent(session, cents(0), cents(2000))
	turn(t, h, userText(first.ContextID, "again"))
	if got := fake.budgetCalls(session); len(got) != 0 {
		t.Fatalf("budgets set = %v, want none", got)
	}
}

// A raise the API refuses (the adapter reads no reason from the error; the consumed cost it reported may have been
// behind) is tried once more, from a second read: the larger of the budget and the consumed cost that read reports,
// plus the limit. A second refusal, a second try that fails, or a second read that fails, fails the turn with a fixed
// text, before its message is sent.
func TestARefusedRaiseIsTriedOnceThenFailsTheTurn(t *testing.T) {
	spentMore := func(_ *fakeBackend, r *fakeSession) { r.consumed = cents(3000) }
	for _, tc := range []struct {
		name              string
		consumed, ceiling int64
		errs              []error
		refused           func(*fakeBackend, *fakeSession)
		budgets           []int64
		state             a2a.TaskState
		text              string
	}{
		{"second try succeeds", 500, 2000, []error{ErrBudgetRefused}, nil, []int64{2500, 4000}, a2a.TaskStateCompleted, ""},
		{"second try refused", 500, 2000, []error{ErrBudgetRefused, ErrBudgetRefused}, nil, []int64{2500, 4000},
			a2a.TaskStateFailed, budgetRefusedText},
		{"second try fails", 500, 2000, []error{ErrBudgetRefused, errors.New("down")}, nil, []int64{2500, 4000},
			a2a.TaskStateFailed, budgetUnsetText},
		// After a turn that reached its budget, the consumed cost may be past it: the second try is from the same read.
		{"consumed past the budget", 2100, 2000, []error{ErrBudgetRefused}, nil, []int64{4100, 4100}, a2a.TaskStateCompleted, ""},
		{"the second read shows more spend", 500, 2000, []error{ErrBudgetRefused}, spentMore, []int64{2500, 5000},
			a2a.TaskStateCompleted, ""},
		{"the second read fails", 500, 2000, []error{ErrBudgetRefused},
			func(f *fakeBackend, _ *fakeSession) { f.spendErr = errors.New("down") }, []int64{2500}, a2a.TaskStateFailed, spendUnreadText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(done)
			_, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
			first, _ := turn(t, h, userText("", "go"))
			session := onlySession(t, fake)
			fake.spent(session, cents(tc.consumed), cents(tc.ceiling))
			fake.mu.Lock()
			fake.budgetErrs, fake.refused = tc.errs, tc.refused
			fake.mu.Unlock()
			next, _ := turn(t, h, userText(first.ContextID, "again"))
			if next.Status.State != tc.state {
				t.Fatalf("state = %s (%q), want %s", next.Status.State, statusText(next), tc.state)
			}
			if got := fake.budgetCalls(session); !slices.Equal(got, tc.budgets) {
				t.Fatalf("budgets set = %v, want %v", got, tc.budgets)
			}
			if tc.state != a2a.TaskStateFailed {
				return
			}
			if got := statusText(next); got != tc.text {
				t.Errorf("status = %q, want %q", got, tc.text)
			}
			if n := len(fake.sentEvents()); n != 1 {
				t.Errorf("sent %d events, want the first turn's alone", n)
			}
		})
	}
}

// A spend that cannot be read, or a budget that cannot be set for a failure that is no refusal, fails a turn under a
// spend limit with a fixed text that names the step, and sends the session nothing: only a refusal reads the session
// again.
func TestABudgetThatCannotBeAppliedFailsTheTurn(t *testing.T) {
	apiDown := errors.New("the API is down: test-token-must-not-show")
	for _, tc := range []struct {
		name  string
		spoil func(*fakeBackend)
		want  string
	}{
		{"spend unread", func(f *fakeBackend) { f.spendErr = apiDown }, spendUnreadText},
		{"budget unset", func(f *fakeBackend) { f.budgetErrs = []error{apiDown} }, budgetUnsetText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(done)
			_, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
			first, _ := turn(t, h, userText("", "go"))
			fake.spent(onlySession(t, fake), cents(100), cents(2000))
			fake.mu.Lock()
			tc.spoil(fake)
			fake.mu.Unlock()
			next, _ := turn(t, h, userText(first.ContextID, "again"))
			if next.Status.State != a2a.TaskStateFailed || statusText(next) != tc.want {
				t.Fatalf("turn = %s (%q), want failed with %q", next.Status.State, statusText(next), tc.want)
			}
			if n := len(fake.sentEvents()); n != 1 {
				t.Errorf("sent %d events, want the first turn's alone", n)
			}
			if fake.spendReads != 1 {
				t.Errorf("spend read %d times, want once", fake.spendReads)
			}
		})
	}
}

// An answer to a paused task whose budget cannot be read or written stays paused, with nothing sent to the session, so
// that the person can answer again; once the API is back, the same answer completes the task. A budget the API refuses
// twice would refuse every answer again, so it fails the task.
func TestABudgetFailureOnAnAnswer(t *testing.T) {
	apiDown := errors.New("the API is down: test-token-must-not-show")
	for _, tc := range []struct {
		name   string
		spoil  func(*fakeBackend)
		paused bool
	}{
		{"spend unread", func(f *fakeBackend) { f.spendErr = apiDown }, true},
		{"budget unset", func(f *fakeBackend) { f.budgetErrs = []error{apiDown} }, true},
		{"refused twice", func(f *fakeBackend) { f.budgetErrs = []error{ErrBudgetRefused, ErrBudgetRefused} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(approvalScript)
			_, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
			paused, _ := turn(t, h, userText("", "go"))
			if paused.Status.State != a2a.TaskStateInputRequired {
				t.Fatalf("state = %s, want input-required", paused.Status.State)
			}
			fake.spent(onlySession(t, fake), cents(100), cents(2000))
			fake.mu.Lock()
			tc.spoil(fake)
			fake.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var streamErr error
			for _, err := range h.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: approvalReply(paused, true, "")}) {
				if err != nil {
					streamErr = err
				}
			}
			for _, s := range fake.sentEvents() {
				if s.out.Confirmation != nil {
					t.Fatal("the answer was sent although its budget was not applied")
				}
			}
			after, err := h.GetTask(ctx, &a2a.GetTaskRequest{ID: paused.ID})
			if err != nil {
				t.Fatalf("GetTask: %v", err)
			}
			if !tc.paused {
				if after.Status.State != a2a.TaskStateFailed || statusText(after) != budgetRefusedText {
					t.Fatalf("task = %s (%q), want failed with %q", after.Status.State, statusText(after), budgetRefusedText)
				}
				return
			}
			if streamErr == nil || after.Status.State != a2a.TaskStateInputRequired {
				t.Fatalf("stream error %v, task %s; want an error and the task still paused", streamErr, after.Status.State)
			}
			if strings.Contains(streamErr.Error(), "test-token-must-not-show") {
				t.Errorf("the caller's error carries the backend's error text: %v", streamErr)
			}
			fake.mu.Lock()
			fake.spendErr = nil
			fake.mu.Unlock()
			if done, _ := turn(t, h, approvalReply(paused, true, "")); done.Status.State != a2a.TaskStateCompleted {
				t.Fatalf("the answer given again = %s (%q), want completed", done.Status.State, statusText(done))
			}
		})
	}
}

// restoredLimited is an adapter under limits whose context c1 maps, after a restore, to the session sesn_r, which has
// budget and has consumed consumed (each nil for none).
func restoredLimited(t *testing.T, limits agents.TurnLimits, budget, consumed *int64) (*fakeBackend, *Executor, *a2aclient.Client, *telemetry.Telemetry, *syncBuffer) {
	t.Helper()
	fake := newFake(done)
	fake.seed("sesn_r", "c1", time.Now())
	fake.spent("sesn_r", consumed, budget)
	tel, log := newTelemetry(t, nil), &syncBuffer{}
	exec, h := limited(t, fake, limits, tel, log)
	if err := exec.Restore(t.Context()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	return fake, exec, h, tel, log
}

// A session with no budget (one created before the agent had a spend limit) cannot take one: its turns run with no
// spend ceiling, each logged at WARN, with the session and no secret, and counted.
func TestASessionWithoutABudgetRunsUncapped(t *testing.T) {
	fake, _, h, tel, log := restoredLimited(t, twenty, nil, cents(700))
	for range 2 {
		if task, _ := turn(t, h, userText("c1", "go")); task.Status.State != a2a.TaskStateCompleted {
			t.Fatalf("state = %s (%q), want completed", task.Status.State, statusText(task))
		}
	}
	if got := fake.budgetCalls("sesn_r"); len(got) != 0 {
		t.Fatalf("budgets set = %v, want none: the API refuses a budget on a session created without one", got)
	}
	wantSeries(t, tel, map[string]string{`agentkourier_cma_uncapped_turns_total{agent="legacy"}`: "2"})
	if got := strings.Count(log.String(), "no spend ceiling"); got != 2 {
		t.Fatalf("log has %d warnings of an uncapped turn, want 2:\n%s", got, log.String())
	}
	if !strings.Contains(log.String(), "session=sesn_r") {
		t.Errorf("the warning does not name the session:\n%s", log.String())
	}
}

// Once a session is known to have no budget, its turns run uncapped without reading it again, so a read that would
// fail does not fail them.
func TestAnUncappedSessionIsNotReadAgain(t *testing.T) {
	fake, _, h, tel, _ := restoredLimited(t, twenty, nil, nil)
	turn(t, h, userText("c1", "go"))
	fake.mu.Lock()
	fake.spendErr = errors.New("down")
	fake.mu.Unlock()
	if task, _ := turn(t, h, userText("c1", "again")); task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("state = %s (%q), want completed", task.Status.State, statusText(task))
	}
	if fake.spendReads != 1 {
		t.Fatalf("spend read %d times, want once, before the first turn", fake.spendReads)
	}
	wantSeries(t, tel, map[string]string{`agentkourier_cma_uncapped_turns_total{agent="legacy"}`: "2"})
}

// A budget the API refuses because the session's budget was removed between the read and the set, elsewhere, runs the
// turn uncapped too, counted: the second read finds no budget. The session is known to have none from then on.
func TestABudgetRemovedElsewhereRunsUncapped(t *testing.T) {
	fake, _, h, tel, log := restoredLimited(t, twenty, cents(2000), cents(100))
	fake.budgetErrs = []error{ErrBudgetRefused}
	fake.refused = func(_ *fakeBackend, r *fakeSession) { r.budget = nil }
	for range 2 {
		if task, _ := turn(t, h, userText("c1", "go")); task.Status.State != a2a.TaskStateCompleted {
			t.Fatalf("state = %s (%q), want completed", task.Status.State, statusText(task))
		}
	}
	if got, want := fake.budgetCalls("sesn_r"), []int64{2100}; !slices.Equal(got, want) {
		t.Fatalf("budgets set = %v, want %v: no second try on a session that has no budget", got, want)
	}
	if fake.spendReads != 2 {
		t.Fatalf("spend read %d times, want twice, both before the first turn", fake.spendReads)
	}
	wantSeries(t, tel, map[string]string{`agentkourier_cma_uncapped_turns_total{agent="legacy"}`: "2"})
	if got := strings.Count(log.String(), "no spend ceiling"); got != 2 {
		t.Fatalf("log has %d warnings of an uncapped turn, want 2:\n%s", got, log.String())
	}
}

// A budgeted session restored under limits gets its raise like any other.
func TestARestoredBudgetedSessionIsRaised(t *testing.T) {
	fake, _, h, _, _ := restoredLimited(t, twenty, cents(2000), cents(1999))
	turn(t, h, userText("c1", "go"))
	if got, want := fake.budgetCalls("sesn_r"), []int64{3999}; !slices.Equal(got, want) {
		t.Fatalf("budgets set = %v, want %v", got, want)
	}
}

// With the spend limit removed, a budgeted session's budget is removed before its next turn, once: the API never lets
// it come back, so the session is known to have none from then on.
func TestRemovedLimitsRemoveTheBudget(t *testing.T) {
	fake, _, h, _, _ := restoredLimited(t, agents.TurnLimits{}, cents(2000), cents(100))
	for range 2 {
		if task, _ := turn(t, h, userText("c1", "go")); task.Status.State != a2a.TaskStateCompleted {
			t.Fatalf("state = %s (%q), want completed", task.Status.State, statusText(task))
		}
	}
	if got, want := fake.budgetCalls("sesn_r"), []int64{-1}; !slices.Equal(got, want) {
		t.Fatalf("budget calls = %v, want one removal", got)
	}
	if fake.spendReads != 1 {
		t.Fatalf("spend read %d times, want once: the removal is known", fake.spendReads)
	}
}

// Without a spend limit, a turn whose budget cannot be read or removed runs on the budget its session has: an agent
// with no limit never fails a turn for one.
func TestNoLimitNeverFailsATurn(t *testing.T) {
	for name, breakIt := range map[string]func(*fakeBackend){
		"spend unread": func(f *fakeBackend) { f.spendErr = errors.New("down") },
		"budget unset": func(f *fakeBackend) { f.budgetErrs = []error{errors.New("down")} },
	} {
		t.Run(name, func(t *testing.T) {
			fake, _, h, _, _ := restoredLimited(t, agents.TurnLimits{}, cents(2000), nil)
			breakIt(fake)
			if task, _ := turn(t, h, userText("c1", "go")); task.Status.State != a2a.TaskStateCompleted {
				t.Fatalf("state = %s (%q), want completed", task.Status.State, statusText(task))
			}
		})
	}
}

// Without limits, an agent's sessions are created as before, with no budget, and its turns read no spend: one created
// by the executor is known to have none.
func TestNoLimitsChangeNothing(t *testing.T) {
	fake := newFake(done)
	_, h := limited(t, fake, agents.TurnLimits{}, newTelemetry(t, nil), &syncBuffer{})
	first, _ := turn(t, h, userText("", "go"))
	turn(t, h, userText(first.ContextID, "again"))
	if got := fake.created(t, onlySession(t, fake)).budget; got != nil {
		t.Fatalf("the session's budget = %s, want none", centsText(got))
	}
	if fake.spendReads != 0 {
		t.Fatalf("spend read %d times, want never", fake.spendReads)
	}
}

// A turn that runs past its time limit is interrupted and fails with the code timeout, which selects Agent Kourier's
// timeout notice, and the limit timeout, which counts the turn time_limit_reached rather than as a stall, even while
// the session sends events: no event resets the limit. The session stays, and its next turn starts as usual.
func TestTurnPastItsLimitIsInterrupted(t *testing.T) {
	fake := newFake(nil)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	fake.respond = func(session string, out Outbound) []Event {
		switch {
		case out.Message != nil && strings.HasPrefix(*out.Message, "busy"): // a fresh session's first message ends with its limits
			go func() {
				for {
					select {
					case <-stop:
						return
					case <-time.After(20 * time.Millisecond):
						fake.publish(session, say("."))
					}
				}
			}()
			return []Event{{Type: evUserMessage, ProcessedAt: processed()}, running()}
		case out.Message != nil:
			return done(session, out)
		case out.Interrupt:
			return []Event{idle(stopEndTurn)}
		}
		return nil
	}
	tel := newTelemetry(t, nil)
	exec, h := limited(t, fake, agents.TurnLimits{Timeout: 200 * time.Millisecond}, tel, &syncBuffer{})
	task, _ := turn(t, h, userText("", "busy"))
	if task.Status.State != a2a.TaskStateFailed {
		t.Fatalf("state = %s, want failed", task.Status.State)
	}
	if msg := statusText(task); msg != "The agent ran past its turn limit of 200ms, so the adapter interrupted it." {
		t.Errorf("status message = %q, want it to name the limit", msg)
	}
	if md := task.Status.Message.Metadata; md["code"] != "timeout" || md["limit"] != "timeout" {
		t.Errorf("status metadata = %v, want the code timeout and the limit timeout", md)
	}
	if !interrupted(fake) {
		t.Error("the session was not interrupted")
	}
	if got := exec.FailedOutcome(task.Status); got != turnTimeLimitReached {
		t.Errorf("outcome = %q, want %q", got, turnTimeLimitReached)
	}
	wantSeries(t, tel, map[string]string{
		`agentkourier_cma_turns_total{outcome="time_limit_reached"}`:                      "1",
		`agentkourier_cma_agent_turns_total{agent="legacy",outcome="time_limit_reached"}`: "1",
	})
	if got := series(t, tel, `agentkourier_cma_turns_total{outcome="timeout"}`); got != "" {
		t.Errorf("turns counted timeout = %s, want none: that outcome is a stall's", got)
	}
	if next, _ := turn(t, h, userText(task.ContextID, "again")); next.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("the next turn = %s (%q), want completed", next.Status.State, statusText(next))
	}
	if n := fake.sessionCount(); n != 1 {
		t.Errorf("sessions created = %d, want the one, kept", n)
	}
}

// A session that reaches its budget fails the turn as any other stop reason does, with the code budget, which counts
// the turn budget_reached.
func TestBudgetReachedFailsTheTurnWithItsCode(t *testing.T) {
	tel := newTelemetry(t, nil)
	fake := newFake(script(say("partial"), idle(stopBudgetReached)))
	exec, h := limited(t, fake, twenty, tel, &syncBuffer{})
	task, _ := turn(t, h, userText("", "go"))
	if task.Status.State != a2a.TaskStateFailed || statusText(task) != "The agent stopped: budget_reached." {
		t.Fatalf("turn = %s (%q), want failed with the stop reason", task.Status.State, statusText(task))
	}
	if code := task.Status.Message.Metadata["code"]; code != "budget" {
		t.Errorf("status metadata code = %v, want budget", code)
	}
	if got := exec.FailedOutcome(task.Status); got != turnBudgetReached {
		t.Errorf("outcome = %q, want %q", got, turnBudgetReached)
	}
	wantSeries(t, tel, map[string]string{
		`agentkourier_cma_turns_total{outcome="budget_reached"}`:                      "1",
		`agentkourier_cma_agent_turns_total{agent="legacy",outcome="budget_reached"}`: "1",
	})
}

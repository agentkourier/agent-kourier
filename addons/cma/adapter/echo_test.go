package adapter

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

func threadIdle(reason string) Event {
	return Event{Type: evThreadStatusIdle, StopReason: &StopReason{Type: reason}}
}

// resumedAndFailed is what a session sends when a message resumes the work of an earlier turn and its model request
// fails for good: the order, and the event types, seen live on 2026-12-14. The message stays in the session's queue, so
// its echo never comes.
func resumedAndFailed() []Event {
	return []Event{
		running(),
		{Type: "session.thread_status_running"},
		{Type: "span.model_request_start"},
		{Type: "span.model_request_end"},
		{Type: evSessionError, Error: &EventError{Type: "billing_error", Message: "no credit"}},
		threadIdle("retries_exhausted"),
		{Type: "session.usage"},
		idle("retries_exhausted"),
	}
}

// byMessage answers the nth user.message (from 0) with answers[n], and any other event with nothing.
func byMessage(answers ...[]Event) func(string, Outbound) []Event {
	var n atomic.Int32
	return func(_ string, out Outbound) []Event {
		if out.Message == nil {
			return nil
		}
		if i := int(n.Add(1)) - 1; i < len(answers) {
			return answers[i]
		}
		return nil
	}
}

// messages are the texts of the messages the fake got, and interrupts how many it got beside them.
func messages(fake *fakeBackend) (texts []string, interrupts int) {
	for _, s := range fake.sentEvents() {
		switch {
		case s.out.Message != nil:
			texts = append(texts, *s.out.Message)
		case s.out.Interrupt:
			interrupts++
		}
	}
	return texts, interrupts
}

// failedWith checks that task failed with text and the status code (nil for none), and shows no output.
func failedWith(t *testing.T, task *a2a.Task, text string, code any) {
	t.Helper()
	if task.Status.State != a2a.TaskStateFailed || statusText(task) != text {
		t.Fatalf("the turn = %s (%q), want failed with %q", task.Status.State, statusText(task), text)
	}
	if got := task.Status.Message.Metadata[codeKey]; got != code {
		t.Errorf("the status code = %v, want %v", got, code)
	}
	if len(task.Artifacts) != 0 {
		t.Errorf("the turn shows %q, want nothing: the output is earlier work's", artifactText(task))
	}
}

// A session that runs after the message is sent, and stops for good before it takes it, ends the turn: no echo of the
// message will come. The handler sets no bound on the wait, and the fake keeps the stream open, so a turn that waited
// for the stream to close would outlast the test's own.
func TestAStopBeforeTheEchoEndsTheTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []Event
		text   string
		code   any
	}{
		{"the retries of earlier work are exhausted", resumedAndFailed(), "The agent stopped: retries_exhausted.", nil},
		{"earlier work reaches the budget", []Event{running(), say("old"), threadIdle(stopBudgetReached), idle(stopBudgetReached)},
			"The agent stopped: budget_reached.", codeBudget},
		{"earlier work is refused", []Event{running(), idle("refusal")}, "The agent stopped: refusal.", nil},
		{"a reason the adapter does not know", []Event{running(), idle("something_new")}, "The agent stopped: something_new.", nil},
		{"an end_turn of other work first", append([]Event{running(), idle(stopEndTurn)}, resumedAndFailed()...),
			"The agent stopped: retries_exhausted.", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(byMessage(queued(tc.events...)))
			task, _ := turn(t, newHandler(t, fake, time.Hour), userText("", "go"))
			failedWith(t, task, tc.text, tc.code)
			if _, n := messages(fake); n != 0 {
				t.Errorf("%d interrupts sent, want none: the session has stopped", n)
			}
		})
	}
}

// An idle before the echo does not end the turn when no status_running came before it, since it may have been on its way
// when the message was sent, whatever its reason; nor an end_turn, after which the session takes the message; nor one
// on a tool call, whoever the call is for.
func TestAnIdleTheSessionGoesOnFromDoesNotEndTheTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []Event
	}{
		{"a stale end_turn", []Event{idle(stopEndTurn)}},
		{"a stale retries_exhausted", []Event{idle("retries_exhausted")}},
		{"a stale budget_reached", []Event{threadIdle(stopBudgetReached), idle(stopBudgetReached)}},
		{"a stale requires_action", []Event{idle(stopRequiresAction, "sevt_before")}},
		{"an idle with no reason", []Event{running(), {Type: evStatusIdle}}},
		{"earlier work that ends", []Event{running(), say("old"), idle(stopEndTurn)}},
		{"earlier work on a tool call", []Event{running(), toolUse("sevt_old", "bash", nil, permissionAsk),
			idle(stopRequiresAction, "sevt_old")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(byMessage(slices.Concat(tc.events, []Event{running(), echoOf("go"), say("answer"), idle(stopEndTurn)})))
			task, _ := turn(t, newHandler(t, fake, time.Hour), userText("", "go"))
			if task.Status.State != a2a.TaskStateCompleted || artifactText(task) != "answer" {
				t.Fatalf("the turn = %s (%q) with %q, want completed with its own answer alone", task.Status.State,
					statusText(task), artifactText(task))
			}
		})
	}
}

// An earlier turn lost its stream with two sandbox calls open. The next turn sees the first call's result, the session
// run, and an idle on the second call, which it did not see made: it waits, and the session goes on and takes its
// message.
func TestACallAnEarlierTurnLeftOpenDoesNotEndTheTurn(t *testing.T) {
	result := func(id string) Event { return Event{Type: evUserToolResult, ToolUseID: id} }
	fake := newFake(byMessage(
		[]Event{running(), toolUse("sevt_x", "bash", nil, permissionAllow), toolUse("sevt_y", "bash", nil, permissionAllow),
			idle(stopRequiresAction, "sevt_x", "sevt_y")},
		[]Event{result("sevt_x"), running(), idle(stopRequiresAction, "sevt_y"), result("sevt_y"), running(), say("old"),
			idle(stopEndTurn), running(), echoOf("two"), say("answer"), idle(stopEndTurn)},
	))
	h := newHandler(t, fake, time.Hour)
	first := turnInBackground(t, h, userText("c1", "one"))
	waitUntil(t, "the first message", func() bool { texts, _ := messages(fake); return len(texts) == 1 })
	fake.endStreams("sesn_1")
	if r := first(); r.task.Status.State != a2a.TaskStateFailed {
		t.Fatalf("the first turn = %s, want failed: its stream ended", r.task.Status.State)
	}
	second, _ := turn(t, h, userText("c1", "two"))
	if second.Status.State != a2a.TaskStateCompleted || artifactText(second) != "answer" {
		t.Fatalf("the second turn = %s (%q) with %q, want completed with its own answer alone", second.Status.State,
			statusText(second), artifactText(second))
	}
}

// A cancel before the echo ends the turn canceled, whatever the idle that its interrupt brings says, and even when that
// idle reaches the turn before the cancel's own update does: the turn must not fail first.
func TestACancelBeforeTheEchoEndsTheTurnCanceled(t *testing.T) {
	for _, reason := range []string{stopEndTurn, stopRequiresAction, "retries_exhausted", stopBudgetReached} {
		t.Run(reason, func(t *testing.T) {
			fake := newFake(byMessage(queued(running(), say("old"))))
			h := newHandler(t, fake, time.Hour)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var id a2a.TaskID
			// The interrupt's Send returns only once the turn has ended, so before Cancel yields its own update.
			fake.beforeSend = func(session string, events []Outbound) {
				if !events[0].Interrupt {
					return
				}
				fake.publish(session, idle(reason))
				for ctx.Err() == nil {
					task, err := h.GetTask(ctx, &a2a.GetTaskRequest{ID: id})
					if err == nil && task.Status.State.Terminal() {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			for ev, err := range h.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: userText("", "go")}) {
				if err != nil {
					t.Fatal(err)
				}
				if s, ok := ev.(*a2a.TaskStatusUpdateEvent); ok && s.Status.State == a2a.TaskStateWorking {
					id = s.TaskID
					break
				}
			}
			waitUntil(t, "the message", func() bool { texts, _ := messages(fake); return len(texts) == 1 })
			task, err := h.CancelTask(ctx, &a2a.CancelTaskRequest{ID: id})
			if err != nil {
				t.Fatalf("CancelTask: %v", err)
			}
			if task.Status.State != a2a.TaskStateCanceled || ctx.Err() != nil {
				t.Fatalf("the task = %s (%v), want canceled by the turn itself", task.Status.State, ctx.Err())
			}
		})
	}
}

// The turn after one that failed before its echo sends its message at once, with no interrupt, and shows nothing of the
// old work it resumes, whether the session reads the earlier message with it or has dropped that message.
func TestTheTurnAfterAStopBeforeTheEchoShowsItsOwnAnswer(t *testing.T) {
	old := []Event{running(), say("old work"), idle(stopEndTurn)}
	for _, tc := range []struct {
		name   string
		answer []Event
	}{
		{"both read in one turn", append(slices.Clone(old), running(), echoOf("one"), echoOf("two"), say("answer two"), idle(stopEndTurn))},
		{"the first dropped", append(slices.Clone(old), running(), echoOf("two"), say("answer two"), idle(stopEndTurn))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newFake(byMessage(queued(resumedAndFailed()...), tc.answer))
			h := newHandler(t, fake, time.Hour)
			first, _ := turn(t, h, userText("", "one"))
			failedWith(t, first, "The agent stopped: retries_exhausted.", nil)

			second, _ := turn(t, h, userText(first.ContextID, "two"))
			if second.Status.State != a2a.TaskStateCompleted || artifactText(second) != "answer two" {
				t.Fatalf("the second turn = %s (%q) with %q, want completed with its own answer alone", second.Status.State,
					statusText(second), artifactText(second))
			}
			if texts, n := messages(fake); n != 0 || !slices.Equal(texts, []string{"one", "two"}) {
				t.Fatalf("messages = %q and %d interrupts, want each message once and no interrupt", texts, n)
			}
		})
	}
}

// While the provider's outage lasts, each turn of the context fails as soon as the session stops. With a spend limit
// too, for a stop before the echo and after it: the turn after it does not wait for left work to resume (abandon),
// since nothing is known to resume such work before a message, and the wait would end only at its bound.
func TestAnOutageFailsEachTurnAtOnce(t *testing.T) {
	afterEcho := append([]Event{running(), echoOf("one")}, resumedAndFailed()[2:]...)
	fake := newFake(byMessage(afterEcho, queued(resumedAndFailed()...), queued(resumedAndFailed()...), queued(resumedAndFailed()...)))
	exec, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
	exec.abandonBound = 3 * time.Second
	first, _ := turn(t, h, userText("", "one"))
	failedWith(t, first, "The agent stopped: retries_exhausted.", nil)
	for i, text := range []string{"two", "three", "four"} {
		fake.spent("sesn_1", cents(int64(2000*(i+1))), cents(int64(2000*(i+1)))) // at its budget by the spend reported
		start := time.Now()
		next, _ := turn(t, h, userText(first.ContextID, text))
		failedWith(t, next, "The agent stopped: retries_exhausted.", nil)
		if took := time.Since(start); took > exec.abandonBound {
			t.Errorf("the turn took %s, want it not to wait", took)
		}
	}
	// The first message carries the limits note.
	if texts, n := messages(fake); n != 0 || len(texts) != 4 || !slices.Equal(texts[1:], []string{"two", "three", "four"}) {
		t.Fatalf("messages = %q and %d interrupts, want each message and no interrupt", texts, n)
	}
}

// Earlier work that stops at the budget in the middle, before the session takes the message, is left for the raise of
// the next turn to resume, as after the echo: the next turn abandons it before it sends its message.
func TestABudgetStopBeforeTheEchoIsAbandonedByTheNextTurn(t *testing.T) {
	fake := newFake(nil)
	answer := byMessage(queued(running(), threadIdle(stopBudgetReached), idle(stopBudgetReached)),
		[]Event{running(), echoOf("one"), echoOf("two"), say("answer two"), idle(stopEndTurn)})
	fake.respond = func(session string, out Outbound) []Event {
		if out.Interrupt {
			return []Event{idle(stopEndTurn)}
		}
		return answer(session, out)
	}
	exec, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
	exec.abandonBound = 3 * time.Second
	first, _ := turn(t, h, userText("", "one"))
	failedWith(t, first, "The agent stopped: budget_reached.", codeBudget)

	next := turnInBackground(t, h, userText(first.ContextID, "two"))
	waitUntil(t, "the raise", func() bool { return len(fake.budgetCalls("sesn_1")) == 1 })
	fake.publish("sesn_1", running(), say("old work"))
	r := next()
	if r.task.Status.State != a2a.TaskStateCompleted || artifactText(r.task) != "answer two" {
		t.Fatalf("the next turn = %s (%q) with %q, want completed with its own answer alone", r.task.Status.State,
			statusText(r.task), artifactText(r.task))
	}
	if !interrupted(fake) || strings.Contains(artifactText(r.task), "old") {
		t.Fatal("the left work was not interrupted")
	}
}

// Earlier work that reaches the budget as it ends, before the session takes the message, leaves nothing for a raise to
// resume: the thread's idle says end_turn. The next turn sends its message without waiting for work to resume.
func TestAnEndOfTurnBudgetStopBeforeTheEchoLeavesNothing(t *testing.T) {
	fake := newFake(byMessage(queued(running(), threadIdle(stopEndTurn), idle(stopBudgetReached)),
		[]Event{running(), echoOf("two"), say("answer two"), idle(stopEndTurn)}))
	exec, h := limited(t, fake, twenty, newTelemetry(t, nil), &syncBuffer{})
	exec.abandonBound = time.Second
	first, _ := turn(t, h, userText("", "one"))
	failedWith(t, first, "The agent stopped: budget_reached.", codeBudget)
	next, _ := turn(t, h, userText(first.ContextID, "two"))
	if next.Status.State != a2a.TaskStateCompleted || artifactText(next) != "answer two" {
		t.Fatalf("the next turn = %s (%q) with %q, want completed", next.Status.State, statusText(next), artifactText(next))
	}
}

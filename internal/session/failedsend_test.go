package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/dialect"
	"github.com/agentkourier/agent-kourier/internal/dialect/generic"
	"github.com/agentkourier/agent-kourier/internal/dialect/kagentv1"
	"github.com/agentkourier/agent-kourier/internal/store"
	"github.com/agentkourier/agent-kourier/internal/testutil"
	"github.com/agentkourier/agent-kourier/test/stubagent"
)

// The tests of this file are of turns whose head row stayed in the queue with no runner and nothing that would start one: the thread heard
// nothing, and a trigger's start held its place in maxConcurrent until a restart.

// errAnswered is what Agent.Send returns for a JSON-RPC -32603 that came before any event, with a text only the agent may know.
var errAnswered = fmt.Errorf("send message: %w", a2a.NewError(a2a.ErrInternalError, "FAKE-ERROR-TEXT: no credit left"))

// waitsPass makes every wait of the manager end at once, with the clock moved on by it, so that a test runs through the default backoff
// and the default SendGiveUp.
func (f *fixture) waitsPass() {
	f.m.cfg.After = func(d time.Duration) <-chan time.Time {
		f.now.Add(int64(d))
		done := make(chan time.Time, 1)
		done <- time.Unix(0, f.now.Load())
		return done
	}
}

// setBindingErr makes every Binding lookup fail with err, or work again when it is nil.
func (f *fixture) setBindingErr(err error) {
	f.amu.Lock()
	defer f.amu.Unlock()
	f.bindingErr = err
}

// setStuck makes every call of the store named call fail with err, or work again when it is nil. setFail fails the next one alone.
func (s *spyStore) setStuck(call string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stuck[call] = err
}

func (s *spyStore) setFail(call string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[call] = err
}

// An agent that answers every send of a first turn with an error, and names no task, has the turn sent again with the same message ID after
// each backoff. The thread is told once that it is tried again, and the third such answer fails the turn: the notice, the report, the
// outcome, the delivered mark, and the next turn of the queue, with nothing to wake the runner.
func TestASendAnsweredWithAnErrorIsGivenUpOnAndTheQueueGoesOn(t *testing.T) {
	f, sink, logs, ends := logged(t)
	f.waitsPass()
	reports := &turnReports{}
	f.m.cfg.OnTurnReport = reports.add
	first, second := inbound("1").MessageID, inbound("2").MessageID
	f.agent.script = func(_ context.Context, n int, h agent.Handler) error {
		f.agent.mu.Lock()
		id := f.agent.msgs[n].ID
		f.agent.mu.Unlock()
		if id == first {
			return errAnswered
		}
		return turn(h, n, a2a.TaskStateCompleted)
	}
	f.agent.sent = make(chan string, 64)
	f.submitTurns("1", "2")
	waitFinal(t, sink) // the second turn
	f.retired(t)

	ids := f.sentIDs()
	if last := len(ids) - 1; ids[last] != second || slices.ContainsFunc(ids[:last], func(id string) bool { return id != first }) {
		t.Errorf("sent %v; want the first turn under one message ID, then the second", ids)
	}
	if _, finds, _ := f.agent.counts(); finds != 0 {
		t.Errorf("%d lookups; want none: a first turn has no context to look in", finds)
	}
	if got := sink.noticesOf(NoticeRetryingAfterError); len(got) != 1 || got[0].MessageRef != "1" {
		t.Errorf("notices that it is tried again = %+v; want one, for turn 1", got)
	}
	if got := sink.noticesOf(NoticeRetrying); len(got) != 0 {
		t.Errorf("notices that the agent cannot be reached = %+v; want none: it answered", got)
	}
	if got := sink.noticesOf(NoticeFailed); len(got) != 1 || got[0].ID != first+"/failed" || got[0].Detail != agentErrorDetail {
		t.Errorf("failed notices = %+v; want one for turn 1, saying %q", got, agentErrorDetail)
	}
	if got := reports.one(t, f, "1"); got.Outcome != TurnAgentError || got.NoticeKind != NoticeFailed || got.NoticeDetail != agentErrorDetail {
		t.Errorf("report = %+v; want outcome %s and the notice of the thread", got, TurnAgentError)
	}
	if got, want := ends.get(), []string{"ns/b1 " + string(TurnAgentError), "ns/b1 " + string(TurnCompleted)}; !slices.Equal(got, want) {
		t.Errorf("outcomes = %v; want %v", got, want)
	}
	end := logs.lines("session turn ended")[0].attrs
	if want := backoffs(2); end["duration_ms"] != want.Milliseconds() || len(ids) != 4 {
		t.Errorf("given up on after %v ms and %d sends; want %d ms and 3", end["duration_ms"], len(ids)-1, want.Milliseconds())
	}
	if !f.queueEmpty() {
		t.Error("a turn is still queued")
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if shown := fmt.Sprintf("%+v %+v", sink.notices, reports.get()); strings.Contains(shown, "FAKE-ERROR-TEXT") {
		t.Errorf("the thread or the report holds the agent's own text: %s", shown)
	}
}

// backoffs is how long the first n waits of a turn that keeps failing take with the default backoff: a second, doubling, up to a minute.
func backoffs(n int) (sum time.Duration) {
	for wait := time.Second; n > 0; n-- {
		sum += wait
		wait = min(2*wait, time.Minute)
	}
	return sum
}

// Three sends of one turn may be answered with an error, whatever came between them: each may have run the turn, and an agent that fails this
// way answers at once, so the 15 minutes would let it run many times. A failure that is no answer keeps the 15 minutes, however many errors
// came before it, and is counted as an agent that could not be reached.
func TestOnlyThreeSendsOfATurnMayBeAnsweredWithAnError(t *testing.T) {
	busy := fmt.Errorf("send message: %w: %w", agent.ErrBusy, a2a.ErrUnsupportedOperation)
	lostStream := fmt.Errorf("send message: %w: connection reset", agent.ErrOutcomeUnknown)
	notSent := fmt.Errorf("send message: %w: connection refused", agent.ErrNotSent)
	for _, tc := range []struct {
		name    string
		cycle   []error // what the sends of the turn are answered with, over and over
		once    []error // and before that, once
		sends   int
		errored int
		want    TurnOutcome
	}{
		{"nothing between", []error{errAnswered}, nil, 3, 3, TurnAgentError},
		{"busy answers between, for longer than SendGiveUp", append([]error{errAnswered}, slices.Repeat([]error{busy}, 24)...), nil, 51, 3, TurnAgentError},
		{"lost streams between", []error{lostStream, errAnswered}, nil, 6, 3, TurnAgentError},
		{"failed connects between", []error{notSent, errAnswered}, nil, 6, 3, TurnAgentError},
		{"lost streams after two errors", []error{lostStream}, []error{errAnswered, errAnswered}, 21, 2, TurnUnreachable},
		{"lost streams alone", []error{lostStream}, nil, 21, 0, TurnUnreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sink, logs, ends := logged(t)
			f.waitsPass()
			f.agent.sent = make(chan string, 256)
			errored := 0 // the runner writes it, and the test reads it once the runner has retired
			f.agent.script = func(ctx context.Context, n int, _ agent.Handler) error {
				if n >= 200 { // never given up on: end the test instead of a loop that has no waits
					<-ctx.Done()
					return ctx.Err()
				}
				err := tc.cycle[max(n-len(tc.once), 0)%len(tc.cycle)]
				if n < len(tc.once) {
					err = tc.once[n]
				}
				if errors.Is(err, errAnswered) {
					errored++
				}
				return err
			}
			if _, err := f.submit(inbound("1")); err != nil {
				t.Fatal(err)
			}
			testutil.Eventually(t, "the turn to end", func() bool { return len(ends.get()) == 1 })
			f.retired(t)
			if sends, _, _ := f.agent.counts(); sends != tc.sends || errored != tc.errored {
				t.Errorf("%d sends, %d of them answered with an error; want %d and %d", sends, errored, tc.sends, tc.errored)
			}
			if got := ends.get(); got[0] != "ns/b1 "+string(tc.want) || !f.queueEmpty() || len(sink.noticesOf(NoticeFailed)) != 1 {
				t.Errorf("outcomes = %v, queue empty %v; want %s, told once, and the turn out of the queue", got, f.queueEmpty(), tc.want)
			}
			if got, want := logs.lines("session turn ended")[0].attrs["duration_ms"], backoffs(tc.sends-1); got != want.Milliseconds() {
				t.Errorf("the turn took %v ms; want %d: the backoffs between its sends", got, want.Milliseconds())
			}
		})
	}
}

// A turn that the agent took, and the store could not record, is never given up on for a lookup that fails. Once a lookup says that the agent
// does not have it, it is sent, and the three answers count for it as for any turn.
func TestATurnNeverGivenUpOnIsStillSentThreeTimesAtMost(t *testing.T) {
	f, sink, _, ends := logged(t)
	f.waitsPass()
	f.agent.sent = make(chan string, 256)
	f.agent.script = func(ctx context.Context, n int, h agent.Handler) error {
		switch {
		case n == 0:
			return turn(h, n, a2a.TaskStateCompleted)
		case n == 1: // taken, and not recorded
			f.st.setStuck("set", errors.New("disk full"))
			defer f.st.setStuck("set", nil)
			return turn(h, n, a2a.TaskStateCompleted)
		case n >= 200:
			<-ctx.Done()
			return ctx.Err()
		}
		return errAnswered
	}
	finds := 0 // the runner alone touches it
	f.agent.find = func(string, string) (*a2a.Task, []a2a.TaskID, error) {
		if finds++; finds == 1 {
			return nil, nil, errors.New("connection refused")
		}
		return nil, nil, nil
	}
	for _, ts := range []string{"1", "2"} {
		if _, err := f.submit(inbound(ts)); err != nil {
			t.Fatal(err)
		}
		waitFinal(t, sink)
		f.retired(t)
	}
	f.m.start(key) // as the next message of the thread does
	testutil.Eventually(t, "the turn to end", func() bool { return len(ends.get()) == 2 })
	f.retired(t)
	if sends, _, _ := f.agent.counts(); sends != 5 || ends.get()[1] != "ns/b1 "+string(TurnAgentError) || !f.queueEmpty() {
		t.Errorf("%d sends, outcomes %v, queue empty %v; want each turn taken once, then three sends answered with an error", sends, ends.get(), f.queueEmpty())
	}
}

// A turn starts with a clock, a backoff and a count of failures of its own, however the turn before it left the queue while it was failing.
func TestATurnDoesNotInheritTheFailuresOfTheOneBeforeIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		leave func(t *testing.T, f *fixture, sink *fakeSink) // called in the wait before turn 1 is gone from the queue
		ends  []string
	}{
		{"its Binding left the config", func(_ *testing.T, f *fixture, sink *fakeSink) {
			sink.onNotice = func(n Notice) { // and is back for the next turn
				if n.Kind == NoticeBindingGone {
					f.setBindingErr(nil)
				}
			}
			f.setBindingErr(ErrUnknownBinding)
		}, []string{"ns/b1 " + string(TurnBindingGone), "ns/b1 " + string(TurnCompleted)}},
		{"something else marked it delivered", func(t *testing.T, f *fixture, _ *fakeSink) {
			if err := f.st.Store.MarkReplyDelivered(t.Context(), inbound("1").MessageID, t0); err != nil {
				t.Error(err)
			}
		}, []string{"ns/b1 " + string(TurnCompleted)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sink, _, ends := logged(t)
			f.waitsPass()
			f.agent.sent = make(chan string, 64)
			first, seconds := inbound("1").MessageID, 0
			f.agent.script = func(_ context.Context, n int, h agent.Handler) error {
				f.agent.mu.Lock()
				id := f.agent.msgs[n].ID
				f.agent.mu.Unlock()
				if id != first {
					seconds++
				}
				if seconds < 2 {
					return fmt.Errorf("%w: connection reset", agent.ErrOutcomeUnknown)
				}
				return turn(h, n, a2a.TaskStateCompleted)
			}
			var waits []time.Duration // the runner alone writes it
			pass := f.m.cfg.After
			f.m.cfg.After = func(d time.Duration) <-chan time.Time {
				if waits = append(waits, d); len(waits) == 18 { // 13 minutes into turn 1's 15
					tc.leave(t, f, sink)
					f.now.Add(int64(3 * time.Minute))
				}
				return pass(d)
			}
			f.submitTurns("1", "2")
			testutil.Eventually(t, "the turns to end", func() bool { return len(ends.get()) == len(tc.ends) })
			f.retired(t)
			if got := ends.get(); !slices.Equal(got, tc.ends) || seconds != 2 || !f.queueEmpty() {
				t.Errorf("outcomes = %v, turn 2 sent %d times; want %v, and turn 2 sent again after its first failure", got, seconds, tc.ends)
			}
			if got := waits[len(waits)-1]; len(waits) != 19 || got != time.Second {
				t.Errorf("%d waits, the last of %v; want one for turn 2, of the first backoff", len(waits), got)
			}
			if got := sink.noticesOf(NoticeRetrying); len(got) != 1 || got[0].MessageRef != "1" {
				t.Errorf("notices that the agent cannot be reached = %+v; want turn 1's alone", got)
			}
		})
	}
}

// In a context the turn may have run in, such a send is looked up before any resend, as any send of unknown outcome is: found, the task is
// followed and nothing is sent again; absent, or on an agent that cannot list tasks (A2A 0.3), it is sent.
func TestASendAnsweredWithAnErrorIsLookedUpBeforeAnyResend(t *testing.T) {
	found := &a2a.Task{ID: "t9", ContextID: "c1"}
	for _, tc := range []struct {
		name string
		task *a2a.Task
		err  error
		want string
	}{
		{"found", found, nil, "[send send find follow]"},
		{"absent", nil, nil, "[send send find send]"},
		{"an agent that cannot list tasks", nil, fmt.Errorf("list: %w", agent.ErrLookupUnsupported), "[send send find send]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			sink := f.live()
			f.waitsPass()
			f.agent.script = func(_ context.Context, n int, h agent.Handler) error {
				if n == 1 {
					return errAnswered
				}
				return turn(h, n, a2a.TaskStateCompleted)
			}
			f.agent.find = func(string, string) (*a2a.Task, []a2a.TaskID, error) { return tc.task, nil, tc.err }
			f.agent.follow = func(_ a2a.TaskID, h agent.Handler) error { return turn(h, 8, a2a.TaskStateCompleted) }
			for _, ts := range []string{"1", "2"} {
				if _, err := f.submit(inbound(ts)); err != nil {
					t.Fatal(err)
				}
				waitFinal(t, sink)
				f.retired(t) // so that no late wake is what sends a turn again
			}
			f.agent.mu.Lock()
			defer f.agent.mu.Unlock()
			if got := fmt.Sprint(f.agent.seq); got != tc.want {
				t.Errorf("calls = %s; want %s", got, tc.want)
			}
			for _, kind := range []NoticeKind{NoticeRetrying, NoticeRetryingAfterError, NoticeFailed} {
				if got := sink.noticesOf(kind); len(got) != 0 {
					t.Errorf("notices = %+v; want none: the first failure is tried again silently", got)
				}
			}
		})
	}
}

// What a turn is given up on with says what the last failure was: an agent whose lookup answers with an error was reached, and one whose
// connection fails was not. A lookup, and a follow of the task it found, send nothing, so they are tried for the 15 minutes whatever they are
// answered with.
func TestTheWordsOfAGiveUpSayWhetherTheAgentAnswered(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lookup  error // of the lookup; nil finds a task, whose follow is answered with an error
		outcome TurnOutcome
		detail  string
	}{
		{"the lookup is answered with an error", fmt.Errorf("list tasks: %w", a2a.NewError(a2a.ErrInternalError, "FAKE-ERROR-TEXT")), TurnAgentError, agentErrorDetail},
		{"the follow of the task found is answered with an error", nil, TurnAgentError, agentErrorDetail},
		{"the lookup cannot reach the agent", errors.New("connection refused"), TurnUnreachable, "the agent could not be reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sink, logs, ends := logged(t)
			f.waitsPass()
			f.agent.script = func(_ context.Context, n int, h agent.Handler) error {
				if n == 1 {
					return errAnswered
				}
				return turn(h, n, a2a.TaskStateCompleted)
			}
			f.agent.find = func(string, string) (*a2a.Task, []a2a.TaskID, error) {
				if tc.lookup != nil {
					return nil, nil, tc.lookup
				}
				return &a2a.Task{ID: "t9", ContextID: "c1"}, nil, nil
			}
			f.agent.follow = func(a2a.TaskID, agent.Handler) error { return errAnswered }
			if _, err := f.submit(inbound("1")); err != nil {
				t.Fatal(err)
			}
			waitFinal(t, sink)
			f.retired(t)
			if _, err := f.submit(inbound("2")); err != nil {
				t.Fatal(err)
			}
			testutil.Eventually(t, "the failed notice", func() bool { return len(sink.noticesOf(NoticeFailed)) == 1 })
			f.retired(t)
			if got := sink.noticesOf(NoticeFailed)[0].Detail; got != tc.detail {
				t.Errorf("detail = %q; want %q", got, tc.detail)
			}
			if got := ends.get(); len(got) != 2 || got[1] != "ns/b1 "+string(tc.outcome) {
				t.Errorf("outcomes = %v; want the second to be %s", got, tc.outcome)
			}
			if sends, _, _ := f.agent.counts(); sends != 2 {
				t.Errorf("%d sends; want each turn once: a lookup that fails lets no resend through", sends)
			}
			if got, want := logs.lines("session turn ended")[1].attrs["duration_ms"], backoffs(20); got != want.Milliseconds() {
				t.Errorf("given up on after %v ms; want %d: the first wait that ends past the 15 minutes is the last", got, want.Milliseconds())
			}
		})
	}
}

// A shutdown that cuts a call of a turn is no failure of the turn, however long its agent has been failing: nobody is told, nothing is
// reported or counted, and the turn stays queued for the process that comes next.
func TestAShutdownThatCutsACallOfAFailingTurnLeavesItQueued(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first error // how the turn's first send fails
		cut   error // what the call that the shutdown cuts returns
		find  bool  // that call is the lookup, and not the next send
	}{
		{"the send", errAnswered, fmt.Errorf("send message: %w", context.Canceled), false},
		{"the connect", fmt.Errorf("%w: connection refused", agent.ErrNotSent), fmt.Errorf("%w: fetch the agent card: %w", agent.ErrNotSent, context.Canceled), false},
		{"the lookup", errAnswered, fmt.Errorf("list tasks: %w", context.Canceled), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sink, _, ends := logged(t)
			f.waitsPass()
			reports := &turnReports{}
			f.m.cfg.OnTurnReport = reports.add
			inCall := make(chan struct{})
			cut := func(done <-chan struct{}) error {
				f.now.Add(int64(16 * time.Minute)) // past SendGiveUp
				close(inCall)
				<-done
				return tc.cut
			}
			f.agent.script = func(ctx context.Context, n int, h agent.Handler) error {
				switch n {
				case 0:
					return turn(h, n, a2a.TaskStateCompleted) // so that turn 2 has a context to be looked up in
				case 1:
					return tc.first
				}
				return cut(ctx.Done())
			}
			f.agent.find = func(string, string) (*a2a.Task, []a2a.TaskID, error) {
				if tc.find {
					return nil, nil, cut(f.m.ctx.Done())
				}
				return nil, nil, nil
			}
			if _, err := f.submit(inbound("1")); err != nil {
				t.Fatal(err)
			}
			waitFinal(t, sink)
			f.retired(t)
			if _, err := f.submit(inbound("2")); err != nil {
				t.Fatal(err)
			}
			select {
			case <-inCall:
			case <-time.After(5 * time.Second):
				t.Fatal("the call that the shutdown cuts was not made")
			}
			if err := f.close(); err != nil {
				t.Fatal(err)
			}
			if got := len(ends.get()) + len(reports.get()); got != 2 {
				t.Errorf("outcomes %v, reports %+v; want turn 1's alone", ends.get(), reports.get())
			}
			if got := append(sink.noticesOf(NoticeFailed), sink.noticesOf(NoticeRetrying)...); len(got) != 0 {
				t.Errorf("notices = %+v; want none", got)
			}
			if next, err := f.st.Store.NextReply(t.Context(), key); err != nil || next.ID != inbound("2").MessageID {
				t.Errorf("queue head = %+v, %v; want turn 2 still queued", next, err)
			}
		})
	}
}

// A process that starts with such a turn, left by a version that did not send it again, takes it up: it is sent, or given up on.
func TestATurnLeftQueuedByAnEarlierVersionIsSentOrGivenUpOnAfterARestart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fails bool
		want  TurnOutcome
	}{
		{"the agent works again", false, TurnCompleted},
		{"the agent still answers with an error", true, TurnAgentError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sink, _, ends := logged(t)
			f.waitsPass()
			f.agent.sent = make(chan string, 64)
			f.agent.script = func(_ context.Context, n int, h agent.Handler) error {
				if tc.fails {
					return errAnswered
				}
				return turn(h, n, a2a.TaskStateCompleted)
			}
			queuedBeforeTheRestart(t, f)
			f.recover(t)
			testutil.Eventually(t, "the turn to end", func() bool { return len(ends.get()) == 1 })
			f.retired(t)
			if got := ends.get(); got[0] != "ns/b1 "+string(tc.want) || !f.queueEmpty() {
				t.Errorf("outcomes = %v, queue empty %v; want %s and the turn out of the queue", got, f.queueEmpty(), tc.want)
			}
			if got := len(sink.noticesOf(NoticeFailed)); (got == 1) != tc.fails {
				t.Errorf("%d failed notices; want one only if it was given up on", got)
			}
		})
	}
}

// A store or a config that cannot be read for a moment does not leave the turn behind: it is tried again after a backoff, with no new message
// in the thread to wake the runner, and with no word to the thread, as any store failure of the runner.
func TestATurnIsTriedAgainWhenItCannotBeReadForAMoment(t *testing.T) {
	boom := errors.New("connection reset by the database")
	for _, tc := range []struct {
		name string
		fail func(f *fixture)
	}{
		{"the queue", func(f *fixture) { f.st.fail["next"] = boom }},
		{"the session", func(f *fixture) { f.st.fail["get"] = boom }},
		{"the Binding", func(f *fixture) {
			f.setBindingErr(boom)
			pass := f.m.cfg.After
			f.m.cfg.After = func(d time.Duration) <-chan time.Time {
				f.setBindingErr(nil)
				return pass(d)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sink, _, ends := logged(t)
			f.waitsPass()
			queuedBeforeTheRestart(t, f)
			tc.fail(f)
			f.m.start(key)
			waitFinal(t, sink)
			f.retired(t)
			if got := ends.get(); len(got) != 1 || got[0] != "ns/b1 completed" || len(sink.noticesOf(NoticeRetrying))+len(sink.noticesOf(NoticeFailed)) != 0 {
				t.Errorf("outcomes = %v; want the turn completed, and the thread told of no failure", got)
			}
		})
	}
}

// A turn that ended without a task, and could not be marked delivered, is marked again after a backoff, and is not sent again: the thread was
// told that it would not be. It is reported and counted once.
func TestAFailedTurnWhoseMarkFailsIsMarkedAgainAndNotSentAgain(t *testing.T) {
	boom := errors.New("delivery write unavailable")
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture)
		want  TurnOutcome
		kind  NoticeKind
		sends int
	}{
		{"a refused identity", func(_ *testing.T, f *fixture) {
			f.agent.script = func(context.Context, int, agent.Handler) error { return agent.ErrForbidden }
		}, TurnForbidden, NoticeFailed, 1},
		{"a Binding that left the config", func(t *testing.T, f *fixture) {
			if err := f.st.UpsertSession(t.Context(), store.Session{Key: key, Binding: "ns/gone", LastActivity: t0}); err != nil {
				t.Fatal(err)
			}
		}, TurnBindingGone, NoticeBindingGone, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sink, _, ends := logged(t)
			reports := &turnReports{}
			f.m.cfg.OnTurnReport = reports.add
			queuedBeforeTheRestart(t, f)
			tc.setup(t, f)
			f.waitsPass()
			var marks atomic.Int32
			f.st.onMark = func(string) { marks.Add(1) }
			f.st.setStuck("mark", boom)
			pass := f.m.cfg.After
			f.m.cfg.After = func(d time.Duration) <-chan time.Time {
				if marks.Load() == 3 { // the store works again after three failures
					f.st.setStuck("mark", nil)
				}
				return pass(d)
			}
			f.m.start(key)
			testutil.Eventually(t, "the turn to leave the queue", f.queueEmpty)
			f.retired(t)
			if sends, _, _ := f.agent.counts(); sends != tc.sends || marks.Load() != 4 {
				t.Errorf("%d sends, %d marks; want %d sends, and the mark tried until it was made", sends, marks.Load(), tc.sends)
			}
			if got := ends.get(); len(got) != 1 || !strings.HasSuffix(got[0], " "+string(tc.want)) {
				t.Errorf("outcomes = %v; want one, %s", got, tc.want)
			}
			if got := reports.get(); len(got) != 1 || got[0].Outcome != tc.want {
				t.Errorf("reports = %+v; want one, %s", got, tc.want)
			}
			if got := sink.noticesOf(tc.kind); len(got) != 1 {
				t.Errorf("%s notices = %+v; want one", tc.kind, got)
			}
			if got, want := f.now.Load()-t0.UnixNano(), int64(7*time.Second); got != want {
				t.Errorf("waited %v; want %v: the backoff doubles", time.Duration(got), time.Duration(want))
			}
		})
	}
}

// A wedged task that a restart found and that cannot be cancelled has no row in the queue to mark: the turn ends all the same, counted, and
// the runner is not left on an error.
func TestARecoveredTaskThatCannotBeCancelledEndsItsTurn(t *testing.T) {
	f, sink, logs, ends := logged(t)
	f.m.cfg.RetryBase, f.m.cfg.RetryMax = time.Millisecond, time.Millisecond
	f.seed("ns/b1", 0)
	f.agent.get = working(t0)
	f.agent.cancelErr = func(int) error { return agent.ErrForbidden }
	f.now.Store(t0.Add(59 * time.Minute).UnixNano())
	f.m.cfg.MaxWorkingAge = 30 * time.Minute
	f.recover(t)
	testutil.Eventually(t, "the failed notice", func() bool { return len(sink.noticesOf(NoticeFailed)) == 1 })
	f.retired(t)
	if got := ends.get(); len(got) != 1 || got[0] != "ns/b1 "+string(TurnUncancellable) {
		t.Errorf("outcomes = %v; want one, %s", got, TurnUncancellable)
	}
	for _, l := range logs.lines("session turn failed") {
		if strings.Contains(fmt.Sprint(l.attrs["error"]), store.ErrNotFound.Error()) {
			t.Errorf("a failure of the mark was logged: %+v; there is no row to mark", l)
		}
	}
}

// A task that lost its stream and cannot be cancelled ends its turn, and the message its stream left is ended with it, also when the turn
// could not be marked delivered at first: the sink is given the turn once more, on a context that is over.
func TestATurnWhoseMarkFailsStillEndsWhatItsLostStreamLeft(t *testing.T) {
	f, sink := wedgedFixture(t, func(f *fixture) {
		f.agent.cancelErr = func(int) error {
			f.st.setFail("mark", errors.New("delivery write unavailable")) // the mark of the turn's end, after the one of its start
			return agent.ErrForbidden
		}
	}, "1")
	f.retired(t)
	if got := sink.noticesOf(NoticeFailed); len(got) != 1 {
		t.Fatalf("failed notices = %+v; want one", got)
	}
	if cause := sink.causeOf(t, 1); errors.Is(cause, ErrTurnContinues) {
		t.Errorf("the sink context of the turn given up on ended with %v; want the turn over", cause)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.refs) != 2 || !sink.refs[1].Recovered || sink.refs[1].MessageID != sink.refs[0].MessageID {
		t.Errorf("sink turns = %+v; want the send's, and a recovered one of the same message", sink.refs)
	}
}

// runsThenFails is an agent that works on each message and then fails, before its first event.
type runsThenFails struct{ runs atomic.Int32 }

func (r *runsThenFails) Execute(context.Context, *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		r.runs.Add(1)
		yield(nil, errors.New("FAKE-ERROR-TEXT: the model call failed"))
	}
}

func (*runsThenFails) Cancel(context.Context, *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(func(a2a.Event, error) bool) {}
}

// The server of the A2A Go SDK stores no task for a message whose executor failed before its first event, and runs the executor again for the
// same message ID: the sends that are answered with an error are the runs of the agent.
func TestAnAgentOnTheStockServerThatFailsBeforeItsFirstEventRunsThreeTimes(t *testing.T) {
	ex := &runsThenFails{}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewStaticAgentCardHandler(&a2a.AgentCard{
		Name: "x", Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: true},
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(srv.URL, a2a.TransportProtocolJSONRPC)},
	}))
	mux.Handle("/", a2asrv.NewJSONRPCHandler(a2asrv.NewHandler(ex)))
	pool := agent.NewPool(generic.New(0), agent.Config{})
	t.Cleanup(pool.Close)
	f, _, _, ends := logged(t)
	f.real = pool.Agent(agent.Target{
		Binding:     "ns/b1",
		Backend:     &v1alpha1.AgentBackend{Spec: v1alpha1.AgentBackendSpec{Dialect: v1alpha1.DialectA2A, URL: srv.URL}},
		Agent:       v1alpha1.AgentRef{Namespace: "n", Name: "x"},
		Credentials: func(context.Context) (dialect.Credentials, error) { return dialect.Credentials{UserID: "u"}, nil },
	})
	f.waitsPass()
	if _, err := f.submit(inbound("1")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, "the turn to end", func() bool { return len(ends.get()) == 1 })
	f.retired(t)
	if got := ends.get(); got[0] != "ns/b1 "+string(TurnAgentError) || ex.runs.Load() != 3 {
		t.Errorf("outcomes = %v, %d runs; want %s after three", got, ex.runs.Load(), TurnAgentError)
	}
}

// The whole path from the wire: an agent that answers the send of a first turn with a JSON-RPC -32603 and names no task, through the real
// client. The turn is sent again by itself and runs once the agent takes it; while it does not, it is given up on in the words of an agent
// that answered.
func TestStubSendAnsweredWithAnInternalErrorIsSentAgainThenGivenUpOn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fails int32
		want  TurnOutcome
	}{
		{"it works at the third send", 2, TurnCompleted},
		{"it never works", 1000, TurnAgentError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := stubagent.NewHandler()
			t.Cleanup(stub.Close)
			var sends atomic.Int32
			srv := httptest.NewServer(failingSends(stub, &sends, tc.fails))
			t.Cleanup(srv.Close)
			stub.Agent("kagent", "test").Next(stubagent.Text("the answer"))
			pool := agent.NewPool(kagentv1.New(0), agent.Config{})
			t.Cleanup(pool.Close)
			f, sink, _, ends := logged(t)
			f.real = pool.Agent(agent.Target{
				Binding: "ns/b1",
				Backend: &v1alpha1.AgentBackend{Spec: v1alpha1.AgentBackendSpec{Dialect: v1alpha1.DialectKagentV1, URL: srv.URL}},
				Agent:   v1alpha1.AgentRef{Namespace: "kagent", Name: "test"},
				Credentials: func(context.Context) (dialect.Credentials, error) {
					return dialect.Credentials{UserID: "agent-kourier"}, nil
				},
			})
			f.waitsPass()
			if _, err := f.submit(inbound("1")); err != nil {
				t.Fatal(err)
			}
			testutil.Eventually(t, "the turn to end", func() bool { return len(ends.get()) == 1 })
			f.retired(t)
			if got := ends.get(); got[0] != "ns/b1 "+string(tc.want) || !f.queueEmpty() {
				t.Errorf("outcomes = %v after %d sends, queue empty %v; want %s", got, sends.Load(), f.queueEmpty(), tc.want)
			}
			if got := sink.noticesOf(NoticeRetryingAfterError); len(got) != 1 {
				t.Errorf("notices that it is tried again = %+v; want one, after the second failure", got)
			}
			if got := sink.noticesOf(NoticeFailed); (len(got) == 1 && got[0].Detail == agentErrorDetail) != (tc.want == TurnAgentError) {
				t.Errorf("failed notices = %+v; want one, saying %q, only if it was given up on", got, agentErrorDetail)
			}
		})
	}
}

// failingSends is next, but for the first n streamed sends, which it answers with a JSON-RPC -32603 and no event. It counts the sends.
func failingSends(next http.Handler, sends *atomic.Int32, n int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(body, &req) == nil && req.Method == "SendStreamingMessage" && sends.Add(1) <= n {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"error\":{\"code\":-32603,\"message\":\"FAKE-ERROR-TEXT\"}}\n\n", req.ID)
			return
		}
		next.ServeHTTP(w, r)
	})
}

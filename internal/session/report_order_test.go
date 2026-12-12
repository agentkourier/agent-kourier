package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/store"
	"github.com/agentkourier/agent-kourier/internal/testutil"
)

// A turn that ends while the manager is closing is still reported: the report is queued on a context the shutdown does not
// cancel, as the end of the session and the mark of the turn delivered are written, so a queue that refuses a cancelled context
// takes it.
func TestATurnThatEndsAfterTheManagerStopsIsStillReported(t *testing.T) {
	f := newFixture(t)
	reports := &turnReports{}
	var refused int
	f.m.cfg.OnTurnReport = func(ctx context.Context, r TurnReport) {
		if ctx.Err() != nil { // what an outbox does with a cancelled context: it queues nothing
			refused++
			return
		}
		reports.add(ctx, r)
	}
	f.m.stop()
	ended := &tstate{key: key, sess: store.Session{Key: key, Binding: "ns/b1"}, r: store.Reply{ID: inbound("1").MessageID, Key: key}}
	f.m.finish(ended, TurnFailed)
	if got := reports.get(); refused != 0 || len(got) != 1 || got[0].TurnID != inbound("1").MessageID || got[0].Outcome != TurnFailed {
		t.Errorf("reports = %+v (%d handed a cancelled context); want the one of turn %s, failed", got, refused, inbound("1").MessageID)
	}
}

// A turn found again after a restart is reported once, by the manager that sees it end, under the turn that began its task and
// not the synthetic row that recovery follows it with (recovered:<task>), with the text of the task as the follow gives it. The
// agent cannot list its tasks (A2A 0.3), so the queued head is taken as not the task's own and is reported as a turn of its own.
func TestARecoveredTurnIsReportedOnceUnderTheTurnThatBeganItsTask(t *testing.T) {
	f := newFixture(t)
	f.live()
	f.m.cfg.RetryBase, f.m.cfg.RetryMax = time.Millisecond, time.Millisecond
	reports := &turnReports{}
	f.m.cfg.OnTurnReport = reports.add
	running := make(chan struct{})
	f.agent.script = func(ctx context.Context, n int, h agent.Handler) error {
		if n > 0 {
			return turn(h, n, a2a.TaskStateCompleted)
		}
		accepted(h, n)
		h(agent.TextEvent{ArtifactID: "a1", Text: "Before the restart."})
		close(running)
		<-ctx.Done() // Agent Kourier goes down; the agent's task does not
		return ctx.Err()
	}
	if _, err := f.submit(inbound("1")); err != nil {
		t.Fatal(err)
	}
	<-running
	testutil.Eventually(t, "the task to be recorded", func() bool { return f.taskID() == "t1" })
	if _, err := f.submit(inbound("2")); err != nil { // queued behind the task, and still queued at the restart
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.m.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got := reports.get(); len(got) != 0 {
		t.Fatalf("reports before the restart = %+v; want none: the turn has not ended", got)
	}

	cfg := f.m.cfg
	cfg.Sink = &fakeSink{finals: make(chan struct{}, 16)}
	m2, err := New(cfg) // Agent Kourier comes back, over the same store and the same agent
	if err != nil {
		t.Fatal(err)
	}
	f.m = m2
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = m2.Close(ctx)
	})
	f.agent.find = func(string, string) (*a2a.Task, []a2a.TaskID, error) {
		return nil, nil, fmt.Errorf("list tasks of context c1: %w", agent.ErrLookupUnsupported)
	}
	f.agent.get = working(t0)
	f.agent.follow = func(_ a2a.TaskID, h agent.Handler) error {
		accepted(h, 0)
		h(agent.TextEvent{ArtifactID: "a1", Text: "Before the restart. And the rest, after it."})
		h(agent.FinalEvent{Task: &a2a.Task{ID: "t1", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}})
		return nil
	}
	f.recover(t)
	got := reports.one(t, f, "1")
	if want := []agent.TextEvent{{ArtifactID: "a1", Text: "Before the restart. And the rest, after it."}}; got.Outcome != TurnCompleted ||
		!slices.Equal(got.Text, want) {
		t.Errorf("report = %s %+v; want completed with the followed text %+v", got.Outcome, got.Text, want)
	}
	for _, r := range reports.get() {
		if r.TurnID != inbound("1").MessageID && r.TurnID != inbound("2").MessageID {
			t.Errorf("a report of turn %q; want only the reports of the recorded turn and of the queued head", r.TurnID)
		}
	}
	if n := len(reports.get()); n != 2 {
		t.Errorf("%d reports; want the recovered turn's and the head's", n)
	}
}

// A turn that fails without a task (fail) or whose reply is too large (tooLarge) is reported before its row is marked delivered,
// so that a crash, or a mark that fails, between the two does not lose the report; finish then reports nothing more. A mark that
// fails leaves the turn queued for a second attempt, whose report is of the same turn, which the outbox takes as the same post.
// (A reply too large after the agent named a task has had its row marked once already, when the task was recorded: tooLarge marks it
// again, and the report comes before that mark.)
func TestAFailedTurnIsReportedBeforeItsRowIsMarkedDelivered(t *testing.T) {
	for _, tc := range []struct {
		name    string
		script  func(context.Context, int, agent.Handler) error
		failing bool
		outcome TurnOutcome
	}{
		{"a refused identity", func(context.Context, int, agent.Handler) error { return agent.ErrForbidden }, false, TurnForbidden},
		{"a refused identity whose mark fails", func(context.Context, int, agent.Handler) error { return agent.ErrForbidden }, true, TurnForbidden},
		{"a reply too large", oversized, false, TurnResponseTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.live()
			f.m.cfg.RetryBase, f.m.cfg.RetryMax = time.Millisecond, time.Millisecond
			f.agent.script = tc.script
			f.agent.get = working(t0)
			if tc.failing {
				f.st.fail["mark"] = errors.New("delivery write unavailable")
			}
			var mu sync.Mutex
			var seq []string // "report <turn> <outcome>" and "mark <row>", in the order they came
			f.st.onMark = func(id string) { mu.Lock(); defer mu.Unlock(); seq = append(seq, "mark "+id) }
			f.m.cfg.OnTurnReport = func(_ context.Context, r TurnReport) {
				mu.Lock()
				defer mu.Unlock()
				seq = append(seq, "report "+r.TurnID+" "+string(r.Outcome))
			}
			if _, err := f.submit(inbound("1")); err != nil {
				t.Fatal(err)
			}
			if tc.failing { // the runner retires on the failed mark, leaving the turn queued; the next wake takes it up again
				f.retired(t)
				f.m.start(key)
			}
			testutil.Eventually(t, "the turn's row to be marked delivered", func() bool {
				_, err := f.raw.NextReply(t.Context(), key)
				return errors.Is(err, store.ErrNotFound)
			})
			f.retired(t)
			mu.Lock()
			defer mu.Unlock()
			id := inbound("1").MessageID
			report := "report " + id + " " + string(tc.outcome)
			first := slices.Index(seq, report)
			if first < 0 || !slices.Contains(seq[first+1:], "mark "+id) {
				t.Errorf("calls = %q; want %q, then the mark of its row", seq, report)
			}
			reports := 0
			for _, s := range seq {
				if strings.HasPrefix(s, "report ") {
					reports++
					if s != report {
						t.Errorf("a report %q; want every report to be %q", s, report)
					}
				}
			}
			if want := map[bool]int{false: 1, true: 2}[tc.failing]; reports != want {
				t.Errorf("calls = %q: %d reports; want %d, one for each attempt that ended the turn (finish adds none)", seq, reports, want)
			}
		})
	}
}

// An answer continues the paused task under a message of its own, so its report holds what the agent said after the answer and
// none of what it said before the pause: the report is of the answer's turn, as the thread shows it. A webhook Binding reaches
// this path when Agent Kourier denies a tool approval for it (the interaction module answers the pause).
func TestAnAnswersReportHoldsOnlyWhatTheAgentSaidAfterIt(t *testing.T) {
	f := newFixture(t)
	sink := f.live()
	reports := &turnReports{}
	f.m.cfg.OnTurnReport = reports.add
	f.agent.script = func(_ context.Context, n int, h agent.Handler) error {
		id := accepted(h, n)
		h(agent.TextEvent{ArtifactID: "a1", Text: "May I restart the api?"})
		h(agent.FinalEvent{Task: &a2a.Task{ID: id, ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired}}})
		return nil
	}
	f.agent.answer = func(_ *a2a.Message, h agent.Handler) error {
		h(agent.StateEvent{TaskID: "t1", ContextID: "c1", State: a2a.TaskStateWorking})
		h(agent.TextEvent{ArtifactID: "a2", Text: "Denied, so I left it running."})
		h(agent.FinalEvent{Task: &a2a.Task{ID: "t1", ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}})
		return nil
	}
	f.agent.get = working(t0)
	if _, err := f.submit(inbound("1")); err != nil {
		t.Fatal(err)
	}
	waitFinal(t, sink)
	testutil.Eventually(t, "the runner to park", func() bool { f.m.mu.Lock(); defer f.m.mu.Unlock(); return f.m.convos[key].parked == "t1" })
	if got := reports.get(); len(got) != 0 {
		t.Fatalf("reports of the paused turn = %+v; want none: a pause is no ending", got)
	}
	if err := f.m.Answer(t.Context(), key, answerMsg("ans-1")); err != nil {
		t.Fatal(err)
	}
	testutil.Eventually(t, "the report of the answer's turn", func() bool { return len(reports.get()) == 1 })
	f.retired(t)
	got := reports.get()
	if want := []agent.TextEvent{{ArtifactID: "a2", Text: "Denied, so I left it running."}}; len(got) != 1 || got[0].TurnID != "ans-1" ||
		got[0].Outcome != TurnCompleted || !slices.Equal(got[0].Text, want) {
		t.Errorf("reports = %+v; want one, of the answer ans-1, completed, with only %+v", got, want)
	}
}

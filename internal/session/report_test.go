package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/testutil"
)

// turnReports records the reports the manager hands to Config.OnTurnReport.
type turnReports struct {
	mu   sync.Mutex
	list []TurnReport
}

func (r *turnReports) add(_ context.Context, tr TurnReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, tr)
}

func (r *turnReports) get() []TurnReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.list)
}

// one waits for the report of the turn of the message ts, and requires it to be the only one of that turn once the manager has
// retired the conversation.
func (r *turnReports) one(t *testing.T, f *fixture, ts string) TurnReport {
	t.Helper()
	of := func() (out []TurnReport) {
		for _, tr := range r.get() {
			if tr.TurnID == inbound(ts).MessageID {
				out = append(out, tr)
			}
		}
		return out
	}
	testutil.Eventually(t, "the report of the turn", func() bool { return len(of()) >= 1 })
	f.retired(t)
	got := of()
	if len(got) != 1 {
		t.Fatalf("reports of turn %s = %+v; want one", ts, got)
	}
	if got[0].Binding != "ns/b1" || got[0].Key != key {
		t.Errorf("report = binding %q, key %+v; want ns/b1 at %+v", got[0].Binding, got[0].Key, key)
	}
	return got[0]
}

// reported is a fixture with real runners whose manager reports each turn's ending to the recorder it returns.
func reported(t *testing.T) (*fixture, *fakeSink, *turnReports) {
	t.Helper()
	f := newFixture(t)
	reports := &turnReports{}
	f.m.cfg.OnTurnReport = reports.add
	return f, f.live(), reports
}

// A turn that completes hands its report the latest text of each artifact, in the order the artifacts first appeared, and no notice:
// what a renderer would show of it.
func TestACompletedTurnReportsItsFinalText(t *testing.T) {
	f, _, reports := reported(t)
	f.agent.script = func(_ context.Context, n int, h agent.Handler) error {
		id := accepted(h, n)
		h(agent.TextEvent{ArtifactID: "a1", Text: "Looking"})
		h(agent.TextEvent{ArtifactID: "a2", Text: "Second part."})
		h(agent.TextEvent{ArtifactID: "a1", Text: "Looking into it: the fix is ready."})
		h(agent.FinalEvent{Task: &a2a.Task{ID: id, ContextID: "c1", Status: a2a.TaskStatus{State: a2a.TaskStateCompleted}}})
		return nil
	}
	if _, err := f.submit(inbound("1")); err != nil {
		t.Fatal(err)
	}
	got := reports.one(t, f, "1")
	want := []agent.TextEvent{{ArtifactID: "a1", Text: "Looking into it: the fix is ready."}, {ArtifactID: "a2", Text: "Second part."}}
	if got.Outcome != TurnCompleted || !slices.Equal(got.Text, want) || got.NoticeKind != "" || got.NoticeDetail != "" {
		t.Errorf("report = %+v; want completed with %+v and no notice", got, want)
	}
}

// A Binding with output none renders nothing (its sink has no handler for the turn), and its report has the final text all the same:
// the runner reads the events before the sink is handed them.
func TestAReportHasTheTextWhenNothingIsRendered(t *testing.T) {
	f, _, reports := reported(t)
	f.output = v1alpha1.OutputNone
	f.m.cfg.Sink = quietSink{}
	f.agent.script = ending(a2a.TaskStateCompleted, "Opened a draft pull request.", "")
	if _, err := f.submit(inbound("1")); err != nil {
		t.Fatal(err)
	}
	got := reports.one(t, f, "1")
	if got.Outcome != TurnCompleted || !slices.Equal(got.Text, []agent.TextEvent{{ArtifactID: "a1", Text: "Opened a draft pull request."}}) {
		t.Errorf("report = %+v; want completed with the agent's text", got)
	}
}

// Each way a turn fails hands its report the outcome and the last notice the thread was told of the ending, with its detail: the
// failure text Agent Kourier already has. The agent's own status text is never part of it.
func TestAFailedTurnReportsTheNoticeOfItsEnding(t *testing.T) {
	t.Run("a task that failed after saying something", func(t *testing.T) {
		f, _, reports := reported(t)
		f.agent.script = ending(a2a.TaskStateFailed, "partial answer", providerError)
		if _, err := f.submit(inbound("1")); err != nil {
			t.Fatal(err)
		}
		got := reports.one(t, f, "1")
		wantDetail := failureDetail(failureAuth, failureReference(key, "t1"))
		if got.Outcome != TurnFailed || got.NoticeKind != NoticeTaskFailed || got.NoticeDetail != wantDetail ||
			!slices.Equal(got.Text, []agent.TextEvent{{ArtifactID: "a1", Text: "partial answer"}}) {
			t.Errorf("report = %+v; want failed, the task-failed notice with %q, and the text said before", got, wantDetail)
		}
	})
	t.Run("an agent that could not be reached", func(t *testing.T) {
		f, _, reports := reported(t)
		f.m.cfg.RetryBase, f.m.cfg.RetryMax = time.Millisecond, time.Millisecond
		f.agent.script = func(_ context.Context, n int, _ agent.Handler) error {
			if n == 1 {
				f.now.Store(t0.Add(16 * time.Minute).UnixNano())
			}
			return fmt.Errorf("%w: the agent is down", agent.ErrNotSent)
		}
		if _, err := f.submit(inbound("1")); err != nil {
			t.Fatal(err)
		}
		got := reports.one(t, f, "1")
		if got.Outcome != TurnUnreachable || got.NoticeKind != NoticeFailed || got.NoticeDetail != "the agent could not be reached" || len(got.Text) != 0 {
			t.Errorf("report = %+v; want unreachable, with the failed notice and no retrying one", got)
		}
	})
	t.Run("a task presumed wedged", func(t *testing.T) {
		reports := &turnReports{}
		f, _ := wedgedFixture(t, func(f *fixture) { f.m.cfg.OnTurnReport = reports.add }, "1")
		got := reports.one(t, f, "1")
		if got.Outcome != TurnWedged || got.NoticeKind != NoticeWedged || got.NoticeDetail != "" {
			t.Errorf("report = %+v; want wedged, with the wedged notice", got)
		}
	})
	t.Run("a session the agent lost", func(t *testing.T) {
		f, _, reports := reported(t)
		f.m.cfg.RetryBase, f.m.cfg.RetryMax = time.Millisecond, time.Millisecond
		f.agent.script = lost(errors.New("connection reset"))
		f.agent.get = func(a2a.TaskID) (*a2a.Task, error) { return nil, a2a.NewError(a2a.ErrTaskNotFound, "gone") }
		if _, err := f.submit(inbound("1")); err != nil {
			t.Fatal(err)
		}
		got := reports.one(t, f, "1")
		if got.Outcome != TurnSessionGone || got.NoticeKind != NoticeSessionGone {
			t.Errorf("report = %+v; want session_gone, with the session-gone notice", got)
		}
	})
	t.Run("a completed task with nothing to show", func(t *testing.T) {
		f, _, reports := reported(t)
		f.agent.script = ending(a2a.TaskStateCompleted, " \u200b ", "")
		if _, err := f.submit(inbound("1")); err != nil {
			t.Fatal(err)
		}
		got := reports.one(t, f, "1")
		if got.Outcome != TurnCompleted || got.NoticeKind != NoticeNoOutput {
			t.Errorf("report = %+v; want completed, with the no-output notice", got)
		}
	})
}

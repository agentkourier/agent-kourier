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

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
)

// calls records the writes that reach a fake Managed Agents API, in order: "update" for a session update, and the
// type of each event sent.
type calls struct {
	next http.Handler
	mu   sync.Mutex
	seen []string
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
				for _, ev := range body.Events {
					c.seen = append(c.seen, ev.Type)
				}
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
	task, _ := turn(t, h, userText("", "work"))
	if task.Status.State != a2a.TaskStateFailed || task.Status.Message.Metadata["code"] != "budget" {
		t.Fatalf("the first turn = %s (%q), want failed at the budget", task.Status.State, statusText(task))
	}
	sessions := fake.Sessions()
	if len(sessions) != 1 || !sessions[0].AtBudget {
		t.Fatalf("sessions = %+v, want one, at its budget", sessions)
	}
	fake.SetListCost(sessions[0].ID, 2000)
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

// A turn stopped at the budget in the middle of its work leaves work that CMA resumes by itself once the next turn
// raises the budget. The next turn abandons it: it interrupts the session after the raise and waits for the session
// to go idle before it sends its message, so that its reply holds its own answer alone, and none of the old work's
// output, whether the old work had started again when the interrupt came or not.
func TestAMidWorkBudgetStopIsAbandonedByTheNextTurn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		left  func(release <-chan struct{}) []fakecma.Event
	}{
		{"before it resumes", time.Hour, func(<-chan struct{}) []fakecma.Event {
			return []fakecma.Event{fakecma.Say("old leftover"), fakecma.Idle("end_turn")}
		}},
		{"while it runs", 0, func(release <-chan struct{}) []fakecma.Event {
			return []fakecma.Event{fakecma.Say("old leftover"), fakecma.Hold(release), fakecma.Say("more old work"),
				fakecma.Idle("end_turn")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			fake := fakecma.New()
			fake.SetScript(stopsFirst(fakecma.StopAtBudget(tc.left(release)...), nil))
			fake.SetResumeDelay(tc.delay)
			_, rec, h := overFake(t, fake, twenty)
			first, session := stoppedTurn(t, fake, h)

			next, events := turn(t, h, userText(first.ContextID, "next"))
			if next.Status.State != a2a.TaskStateCompleted || artifactText(next) != "echo: next" {
				t.Fatalf("the next turn = %s with %q, want completed with its own answer alone", next.Status.State, artifactText(next))
			}
			for _, ev := range events {
				if a, ok := ev.(*a2a.TaskArtifactUpdateEvent); ok && strings.Contains(partsText(a.Artifact.Parts), "old") {
					t.Fatalf("the old work's output reached the next turn: %q", partsText(a.Artifact.Parts))
				}
			}
			writes := rec.writes()
			want := []string{fakecma.TypeUserMessage, "update", fakecma.TypeUserInterrupt, fakecma.TypeUserMessage}
			if !slices.Equal(writes, want) {
				t.Fatalf("writes = %q, want %q: the message, then the raise, the interrupt and the next message", writes, want)
			}
			if s, _ := fake.Session(session); s.AtBudget {
				t.Error("the session is still at its budget")
			}
		})
	}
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

// When the session does not go idle after the interrupt within the bound, the turn fails with a text that names the
// step, and sends no message. The mark is cleared, so that the context's next turn sends its message as usual.
func TestAnAbandonThatDoesNotSettleFailsTheTurn(t *testing.T) {
	fake := fakecma.New()
	never := func(ctx context.Context, _ fakecma.Session, _ fakecma.Received) []fakecma.Event {
		<-ctx.Done() // neither the interrupt's echo nor an idle ever comes
		return nil
	}
	fake.SetScript(stopsFirst(fakecma.StopAtBudget(fakecma.Say("old leftover"), fakecma.Idle("end_turn")), never))
	fake.SetResumeDelay(time.Hour)
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = 200 * time.Millisecond
	first, session := stoppedTurn(t, fake, h)

	start := time.Now()
	next, _ := turn(t, h, userText(first.ContextID, "next"))
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the turn took %s, want it cut at the bound", took)
	}
	want := "The adapter interrupted the work the session had left when it reached its budget, and the session did not " +
		"stop within 200ms, so the adapter did not send the message."
	if next.Status.State != a2a.TaskStateFailed || statusText(next) != want {
		t.Fatalf("the next turn = %s (%q), want failed with %q", next.Status.State, statusText(next), want)
	}
	if got, want := rec.writes(), []string{fakecma.TypeUserMessage, "update", fakecma.TypeUserInterrupt}; !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q: no message", got, want)
	}

	fake.SetListCost(session, 2100)
	again, _ := turn(t, h, userText(first.ContextID, "again"))
	if again.Status.State != a2a.TaskStateCompleted || artifactText(again) != "echo: again" {
		t.Fatalf("the turn after = %s with %q, want completed with its answer", again.Status.State, artifactText(again))
	}
	if n := interrupts(rec.writes()); n != 1 {
		t.Fatalf("%d interrupts, want the first turn's alone: the mark was cleared", n)
	}
}

// With the agent's spend limit removed after a mid-work stop, the next turn removes the budget and sends its message as
// before, with no interrupt; the old work CMA then resumes comes before the message's echo, and does not reach the
// reply.
func TestRemovedLimitsAfterAMidWorkStopDoNotInterrupt(t *testing.T) {
	fake := fakecma.New()
	fake.SetScript(stopsFirst(fakecma.StopAtBudget(fakecma.Say("old leftover"), fakecma.Idle("end_turn")), nil))
	fake.SetResumeDelay(time.Hour)
	exec, rec, h := overFake(t, fake, twenty)
	first, _ := stoppedTurn(t, fake, h)
	agent := exec.served()[auth.Caller]
	agent.Limits = agents.TurnLimits{}
	exec.ServeOwner(auth.Caller, agent)

	next, _ := turn(t, h, userText(first.ContextID, "next"))
	if next.Status.State != a2a.TaskStateCompleted || artifactText(next) != "echo: next" {
		t.Fatalf("the next turn = %s with %q, want completed with its answer alone", next.Status.State, artifactText(next))
	}
	if got, want := rec.writes(), []string{fakecma.TypeUserMessage, "update", fakecma.TypeUserMessage}; !slices.Equal(got, want) {
		t.Fatalf("writes = %q, want %q: the removal, and no interrupt", got, want)
	}
}

// A session restored after a restart has no mark: the executor does not know how its last turn ended. Its first turn
// under a spend limit takes the safe path, abandoning whatever the session may have left, and so a session stopped in
// the middle of its work before the restart answers the next message alone. A session that had nothing left gets the
// interrupt too, and answers as usual. A restored session with no budget is not raised, so it is not interrupted.
func TestARestoredSessionTakesTheSafePath(t *testing.T) {
	for _, tc := range []struct {
		name       string
		session    fakecma.Session
		interrupts int
	}{
		{"stopped mid-work", fakecma.Session{Budget: cents(2000), ListCost: cents(2000), AtBudget: true,
			Left: []fakecma.Event{fakecma.Say("old leftover"), fakecma.Idle("end_turn")}}, 1},
		{"nothing left", fakecma.Session{Budget: cents(2000), ListCost: cents(100)}, 1},
		{"no budget", fakecma.Session{ListCost: cents(100)}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakecma.New()
			fake.SetResumeDelay(time.Hour)
			s := tc.session
			s.AgentID, s.EnvironmentID, s.Metadata = fakeAgentID, fakeEnvironmentID, map[string]string{contextMetadataKey: "c1"}
			fake.Seed(s)
			exec, rec, h := overFake(t, fake, twenty)
			if err := exec.Restore(t.Context()); err != nil {
				t.Fatalf("Restore: %v", err)
			}
			next, _ := turn(t, h, userText("c1", "next"))
			if next.Status.State != a2a.TaskStateCompleted || artifactText(next) != "echo: next" {
				t.Fatalf("the turn = %s with %q, want completed with its answer alone", next.Status.State, artifactText(next))
			}
			writes := rec.writes()
			if n := interrupts(writes); n != tc.interrupts {
				t.Fatalf("writes = %q: %d interrupts, want %d", writes, n, tc.interrupts)
			}
			if tc.interrupts > 0 && slices.Index(writes, "update") > slices.Index(writes, fakecma.TypeUserInterrupt) {
				t.Fatalf("writes = %q, want the interrupt after the raise", writes)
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

// A cancel while the turn waits for the abandoned work to stop ends the turn canceled, and its message is not sent.
func TestACancelWhileAbandoningEndsTheTurn(t *testing.T) {
	fake := fakecma.New()
	never := func(ctx context.Context, _ fakecma.Session, _ fakecma.Received) []fakecma.Event {
		<-ctx.Done()
		return nil
	}
	fake.SetScript(stopsFirst(fakecma.StopAtBudget(fakecma.Say("old leftover"), fakecma.Idle("end_turn")), never))
	fake.SetResumeDelay(time.Hour)
	exec, rec, h := overFake(t, fake, twenty)
	exec.abandonBound = time.Second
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

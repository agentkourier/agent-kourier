package adapter

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
)

// noted is an adapter over fake whose one agent, the legacy agent's owner, has limits, with a stall timeout of stall.
func noted(t *testing.T, fake *fakeBackend, limits agents.TurnLimits, stall time.Duration) *a2aclient.Client {
	t.Helper()
	st := newStore(t, nil)
	exec := &Executor{Store: st, Keepalive: time.Hour, Sessions: fake, ToolResultTimeout: stall,
		Log: slog.New(slog.NewTextHandler(&syncBuffer{}, nil))}
	exec.ServeOwner(auth.Caller, Agent{AgentID: fakeAgentID, EnvironmentID: fakeEnvironmentID, Creator: fake, Limits: limits})
	return serve(t, exec, st, nil)
}

// sentTexts are the user.message texts fake was sent, in order.
func sentTexts(fake *fakeBackend) []string {
	var out []string
	for _, ev := range fake.sentEvents() {
		if ev.out.Message != nil {
			out = append(out, *ev.out.Message)
		}
	}
	return out
}

// The note names each limit the turn runs under, and only those, in the words the agent reads; with no turn limit it is
// empty, whatever the stall timeout.
func TestLimitsNote(t *testing.T) {
	const ask = "Before a limit is reached, put what you have found in your reply and say what is left undone."
	for _, tc := range []struct {
		name   string
		limits agents.TurnLimits
		stall  time.Duration
		want   string
	}{
		{"no limits", agents.TurnLimits{}, 10 * time.Minute, ""},
		{"no limits and no stall timeout", agents.TurnLimits{}, 0, ""},
		{"every limit", agents.TurnLimits{Timeout: time.Hour, MaxListCostCents: 2000}, 10 * time.Minute,
			"Each turn ends if it runs longer than 1h, spends $20.00 at list price, or waits more than 10m for " +
				"one sandbox command to return. " + ask},
		{"a time limit", agents.TurnLimits{Timeout: 90 * time.Minute}, 10 * time.Minute,
			"Each turn ends if it runs longer than 1h30m or waits more than 10m for one sandbox command to return. " + ask},
		{"a spend limit under a dollar", agents.TurnLimits{MaxListCostCents: 50}, 90 * time.Second,
			"Each turn ends if it spends $0.50 at list price or waits more than 1m30s for one sandbox command to return. " + ask},
		{"limits with no stall timeout", agents.TurnLimits{Timeout: 2 * time.Hour, MaxListCostCents: 100}, 0,
			"Each turn ends if it runs longer than 2h or spends $1.00 at list price. " + ask},
		{"a time limit alone", agents.TurnLimits{Timeout: 5 * time.Minute}, 0,
			"Each turn ends if it runs longer than 5m. " + ask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := limitsNote(tc.limits, tc.stall); got != tc.want {
				t.Errorf("limitsNote = %q, want %q", got, tc.want)
			}
		})
	}
}

// A fresh session's first message ends with the note, after a blank line; the session's later turns are sent as they
// came: the session keeps what it was told.
func TestAFreshSessionIsToldItsLimits(t *testing.T) {
	limits := agents.TurnLimits{Timeout: time.Hour, MaxListCostCents: 2000}
	fake := newFake(done)
	h := noted(t, fake, limits, 10*time.Minute)
	first, _ := turn(t, h, userText("", "go"))
	turn(t, h, userText(first.ContextID, "again"))
	sent := sentTexts(fake)
	if want := []string{"go\n\n" + limitsNote(limits, 10*time.Minute), "again"}; len(sent) != 2 || sent[0] != want[0] || sent[1] != want[1] {
		t.Fatalf("sent = %q, want %q", sent, want)
	}
	if !strings.Contains(sent[0], "$20.00") {
		t.Errorf("the first message %q does not name the spend limit", sent[0])
	}
}

// An agent with no turn limit is sent its messages as they came, even on a fresh session: the stall timeout alone,
// which every agent has, adds no note.
func TestNoTurnLimitsAddNoNote(t *testing.T) {
	fake := newFake(done)
	h := noted(t, fake, agents.TurnLimits{}, 10*time.Minute)
	first, _ := turn(t, h, userText("", "go"))
	turn(t, h, userText(first.ContextID, "again"))
	if sent := sentTexts(fake); len(sent) != 2 || sent[0] != "go" || sent[1] != "again" {
		t.Fatalf("sent = %q, want the messages as they came", sent)
	}
}

// A first message that never reached the session leaves the session untold: the context's next turn, which finds the
// session in the map, carries the note, and the turn after it does not.
func TestAFailedFirstSendLeavesTheNoteForTheNextTurn(t *testing.T) {
	limits := agents.TurnLimits{Timeout: time.Hour}
	fake := newFake(done)
	fake.sendErr = errors.New("503")
	h := noted(t, fake, limits, 10*time.Minute)
	for _, err := range h.SendStreamingMessage(context.Background(), &a2a.SendMessageRequest{Message: userText("c1", "lost")}) {
		_ = err
	}
	if n := fake.sessionCount(); n != 1 {
		t.Fatalf("sessions created = %d, want 1 by the failed turn", n)
	}
	fake.mu.Lock()
	fake.sendErr = nil
	fake.mu.Unlock()
	if task, _ := turn(t, h, userText("c1", "go")); task.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("the retry = %s (%q), want completed", task.Status.State, statusText(task))
	}
	turn(t, h, userText("c1", "again"))
	if n := fake.sessionCount(); n != 1 {
		t.Fatalf("sessions created = %d, want the one, kept", n)
	}
	sent := sentTexts(fake)
	if want := []string{"go\n\n" + limitsNote(limits, 10*time.Minute), "again"}; len(sent) != 2 || sent[0] != want[0] || sent[1] != want[1] {
		t.Fatalf("sent = %q, want %q", sent, want)
	}
}

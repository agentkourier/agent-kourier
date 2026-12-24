package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// spender is the agent of a workspace that charges each turn 3 cents of list cost, but the first free turns of each
// session nothing, and, with enforce set, stops a turn with budget_reached before it says anything once the session has
// consumed its budget, as the API documents a session that reaches its budget: so a session whose budget is a cent
// completes the first turn that is charged, past its budget, and stops the next. turns counts the user messages each
// session got.
type spender struct {
	fake    *fakecma.Server
	enforce bool
	free    int

	mu    sync.Mutex
	turns map[string]int
}

func newSpender(fake *fakecma.Server, enforce bool, free int) *spender {
	return &spender{fake: fake, enforce: enforce, free: free, turns: map[string]int{}}
}

func (s *spender) script(_ context.Context, session fakecma.Session, in fakecma.Received) []fakecma.Event {
	if in.Type != fakecma.TypeUserMessage {
		return nil
	}
	s.mu.Lock()
	s.turns[session.ID]++
	n := s.turns[session.ID]
	s.mu.Unlock()
	var spent int64
	if session.ListCost != nil {
		spent = *session.ListCost
	}
	if s.enforce && session.Budget != nil && spent >= *session.Budget {
		return []fakecma.Event{fakecma.Running(), fakecma.Idle("budget_reached")}
	}
	if n > s.free {
		spent += 3
	}
	s.fake.SetListCost(session.ID, spent)
	return []fakecma.Event{fakecma.Running(), fakecma.Say("pong"), fakecma.Idle("end_turn")}
}

// turnsOf is the number of user messages session id got.
func (s *spender) turnsOf(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turns[id]
}

// runBudgetSaying runs the budget scenario against client, as runBudget does, and returns the lines it said.
func runBudgetSaying(t *testing.T, client *anthropic.Client) ([]string, error) {
	t.Helper()
	d, err := newDefiner("budget", getenv(defineVars), client)
	if err != nil {
		t.Fatalf("newDefiner: %v", err)
	}
	var said []string
	d.say = func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }
	return said, d.budget(defineContext(t))
}

// said reports whether a line of lines contains each of parts.
func said(lines []string, parts ...string) bool {
	for _, l := range lines {
		if !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(l, p) }) {
			return true
		}
	}
	return false
}

// The scenario refuses to start, before any call, unless each of the define scenario's variables is set, and names
// those unset.
func TestBudgetNeedsItsVariables(t *testing.T) {
	for _, unset := range defineEnv {
		t.Run(unset, func(t *testing.T) {
			w, client := newWorkspace(t)
			vars := maps.Clone(defineVars)
			delete(vars, unset)
			err := runBudget(defineContext(t), getenv(vars), client)
			if err == nil || !strings.Contains(err.Error(), "the budget scenario needs") || !strings.Contains(err.Error(), "unset: "+unset) {
				t.Fatalf("runBudget = %v, want a refusal naming %s", err, unset)
			}
			if strings.Contains(err.Error(), fakeAPIKey) {
				t.Fatalf("the refusal shows the API key: %v", err)
			}
			if w.requests != 0 {
				t.Fatalf("the workspace got %d requests, want none", w.requests)
			}
		})
	}
}

// Against a workspace that keeps budgets as the add-on relies on, every check passes, and the agent and every session
// the scenario made are archived. While the first session's list cost is under a cent, the scenario runs longer turns,
// at most spendTurns, before it sets a budget at that cost; a cost that stays under a cent is said, and that check
// left out. Each refusal is said with the API's status, error type and message, and never the key.
func TestBudgetPassesAgainstTheFake(t *testing.T) {
	for _, tc := range []struct {
		name       string
		free       int
		firstTurns int
		atConsumed bool
	}{
		{"the first turn costs a cent", 0, 1, true},
		{"the first turns are free", 2, 3, true},
		{"every turn the scenario runs is free", 1 + spendTurns, 1 + spendTurns, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client := newWorkspace(t)
			sp := newSpender(w.fake, true, tc.free)
			w.fake.SetScript(sp.script)
			lines, err := runBudgetSaying(t, client)
			if err != nil {
				t.Fatalf("budget: %v\n%s", err, strings.Join(lines, "\n"))
			}
			sessions := w.fake.Sessions()
			if len(sessions) != 3 {
				t.Fatalf("the workspace has %d sessions, want 3", len(sessions))
			}
			if got := sp.turnsOf(sessions[0].ID); got != tc.firstTurns {
				t.Errorf("the first session got %d turns, want %d", got, tc.firstTurns)
			}
			for _, s := range sessions {
				if !s.Archived {
					t.Errorf("session %s is not archived", s.ID)
				}
			}
			made := w.fake.Agents()
			if len(made) != 1 || !made[0].Archived {
				t.Fatalf("the workspace has agents %+v, want the one the scenario made, archived", made)
			}
			if got := said(lines, "at the consumed cost", "is refused: HTTP 400 invalid_request_error"); got != tc.atConsumed {
				t.Errorf("said a refusal at the consumed cost = %v, want %v:\n%s", got, tc.atConsumed, strings.Join(lines, "\n"))
			}
			if !tc.atConsumed && !said(lines, "not checked", "under a cent") {
				t.Errorf("the scenario did not say it left out the check at the consumed cost:\n%s", strings.Join(lines, "\n"))
			}
			for _, want := range []string{"after a removal", "made without one"} {
				if !said(lines, want, "is refused: HTTP 400 invalid_request_error") {
					t.Errorf("the scenario did not say the refusal %s with its status and type:\n%s", want, strings.Join(lines, "\n"))
				}
			}
			if said(lines, fakeAPIKey) {
				t.Errorf("the scenario said the API key:\n%s", strings.Join(lines, "\n"))
			}
		})
	}
}

// A budget at the consumed cost that the API takes, as a live run saw it do though the SDK documents a refusal, is said
// and does not fail the scenario: the add-on does not depend on that refusal. The checks after it run.
func TestBudgetPassesWhenTheAPITakesABudgetAtTheConsumedCost(t *testing.T) {
	w, client := newWorkspace(t)
	w.fake.SetScript(newSpender(w.fake, true, 0).script)
	w.takeLowBudget = true
	lines, err := runBudgetSaying(t, client)
	if err != nil {
		t.Fatalf("budget: %v\n%s", err, strings.Join(lines, "\n"))
	}
	for _, want := range []string{
		"at the consumed cost (3 cents) is taken, not refused",
		"a removal is taken",
		"a budget after a removal is refused",
		"a budget on a session made without one is refused",
		"stops with budget_reached",
	} {
		if !said(lines, want) {
			t.Errorf("the scenario did not say %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
}

// The scenario fails, and still archives what it made, when the workspace breaks what the add-on relies on: a session
// that does not report the budget it was made with, a budget added to a session whose budget was removed, a refusal
// that is not a 400, or a turn that runs past a budget of a cent. An answer at the consumed cost that is neither taken
// nor a 400 fails the scenario too, but only at the end: the checks after it still run and say what they found.
func TestBudgetFailsWhenTheWorkspaceBreaksTheDocs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(*workspace)
		wants string
		said  []string // lines the scenario still says
	}{
		{"the budget is not kept", func(w *workspace) { w.dropBudget = true }, "reports no budget", nil},
		{"a budget is added after a removal", func(w *workspace) { w.takeLostBudget = true }, "after a removal, want a refusal: the API took it", nil},
		{"a refusal is not a 400", func(w *workspace) { w.refuseAs = http.StatusUnprocessableEntity }, "after a removal, want a refusal", []string{
			"at the consumed cost (3 cents) is not refused with a 400",
		}},
		{"the budget is not enforced", func(w *workspace) { w.fake.SetScript(newSpender(w.fake, false, 0).script) }, "want budget_reached", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client := newWorkspace(t)
			w.fake.SetScript(newSpender(w.fake, true, 0).script)
			tc.set(w)
			lines, err := runBudgetSaying(t, client)
			if err == nil || !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("budget = %v, want a failure with %q", err, tc.wants)
			}
			for _, want := range tc.said {
				if !said(lines, want) {
					t.Errorf("the scenario did not say %q:\n%s", want, strings.Join(lines, "\n"))
				}
			}
			for _, a := range w.fake.Agents() {
				if !a.Archived {
					t.Errorf("agent %s is left unarchived after the failure", a.ID)
				}
			}
			for _, s := range w.fake.Sessions() {
				if !s.Archived {
					t.Errorf("session %s is left unarchived after the failure", s.ID)
				}
			}
		})
	}
}

// The budget scenario runs only when ONLY names it.
func TestBudgetRunsOnlyWhenNamed(t *testing.T) {
	if selected("", "budget", true) || !selected("define,budget", "budget", true) {
		t.Fatal("the budget scenario must run when ONLY names it, and only then")
	}
}

// budgetUpdate reports whether r is a session update, the call that sets or removes a budget.
func budgetUpdate(r *http.Request, rest string) bool {
	return r.Method == http.MethodPost && strings.Count(rest, "/") == 1
}

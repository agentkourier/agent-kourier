package main

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// spender is the agent of a workspace that charges each turn 3 cents of list cost and, with enforce set, stops a turn
// with budget_reached before it says anything once the session has consumed its budget, as the API documents a
// session that reaches its budget: so a session whose budget is a cent completes one turn, past its budget, and stops
// the next.
func spender(fake *fakecma.Server, enforce bool) fakecma.Script {
	return func(_ context.Context, session fakecma.Session, in fakecma.Received) []fakecma.Event {
		if in.Type != fakecma.TypeUserMessage {
			return nil
		}
		var spent int64
		if session.ListCost != nil {
			spent = *session.ListCost
		}
		if enforce && session.Budget != nil && spent >= *session.Budget {
			return []fakecma.Event{fakecma.Running(), fakecma.Idle("budget_reached")}
		}
		fake.SetListCost(session.ID, spent+3)
		return []fakecma.Event{fakecma.Running(), fakecma.Say("pong"), fakecma.Idle("end_turn")}
	}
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

// Against a workspace that keeps budgets as the docs say, every check passes, and the agent and every session the
// scenario made are archived.
func TestBudgetPassesAgainstTheFake(t *testing.T) {
	w, client := newWorkspace(t)
	w.fake.SetScript(spender(w.fake, true))
	if err := runBudget(defineContext(t), getenv(defineVars), client); err != nil {
		t.Fatalf("runBudget: %v", err)
	}
	made := w.fake.Agents()
	if len(made) != 1 || !made[0].Archived {
		t.Fatalf("the workspace has agents %+v, want the one the scenario made, archived", made)
	}
	sessions := w.fake.Sessions()
	if len(sessions) != 3 {
		t.Fatalf("the workspace has %d sessions, want 3", len(sessions))
	}
	for _, s := range sessions {
		if !s.Archived {
			t.Errorf("session %s is not archived", s.ID)
		}
	}
}

// The scenario fails, and still archives what it made, when the workspace breaks what the docs say: a session that
// does not report the budget it was made with, a budget added to a session made without one, or a turn that runs past
// a budget of a cent.
func TestBudgetFailsWhenTheWorkspaceBreaksTheDocs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(*workspace)
		wants string
	}{
		{"the budget is not kept", func(w *workspace) { w.dropBudget = true }, "reports no budget"},
		{"a budget is added after create", func(w *workspace) { w.takeEveryBudget = true }, "budget_create_only"},
		{"the budget is not enforced", func(w *workspace) { w.fake.SetScript(spender(w.fake, false)) }, "want budget_reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client := newWorkspace(t)
			w.fake.SetScript(spender(w.fake, true))
			tc.set(w)
			err := runBudget(defineContext(t), getenv(defineVars), client)
			if err == nil || !strings.Contains(err.Error(), tc.wants) {
				t.Fatalf("runBudget = %v, want a failure with %q", err, tc.wants)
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

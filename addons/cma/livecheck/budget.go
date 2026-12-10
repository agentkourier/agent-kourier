package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/agentkourier/agent-kourier/addons/cma/adapter"
	"github.com/agentkourier/agent-kourier/addons/cma/agents"
)

// perTurn is the spend the budget scenario allows a turn, in US cents, as a ClaudeManagedAgent's
// spec.turnLimits.maxListCost of 1 would.
const perTurn = 100

// reachTurns bounds the longer turns the scenario runs in a session whose budget is a cent, waiting for budget_reached.
const reachTurns = 10

// spendTurns bounds the longer turns the scenario runs in its first session to bring the list cost it reports to a
// cent at least: the API reports whole cents, and a one-word turn of a small model costs less than one.
const spendTurns = 5

// spendPrompt asks for a reply of some hundreds of words, which costs more than a one-word one.
const spendPrompt = "Write about 600 words of plain prose on the history of lighthouses. Do not use any tools."

// listCostWait bounds the wait for a session's list cost after a turn, which the API may report late.
const listCostWait = 15 * time.Second

// runBudget runs the budget scenario with the variables getenv reads, which are the define scenario's and are checked
// as runDefine checks them, before any call.
func runBudget(ctx context.Context, getenv func(string) string, client *anthropic.Client) error {
	d, err := newDefiner("budget", getenv, client)
	if err != nil {
		return err
	}
	return d.budget(ctx)
}

// budget makes an agent tagged with d's install, and checks what the add-on relies on for turn limits. The add-on does
// not read the reason of a refused budget from the error (the refusal seen live gave it only in prose): it takes any 400
// as a refusal (adapter.ErrBudgetRefused) and reads the session to tell which it was. The scenario checks, in order:
//
//   - a session made with a budget reports it; after a turn it reports its list cost (said, not failed, when it does
//     not: the add-on then raises from the budget);
//   - while that cost is under a cent, up to spendTurns longer turns bring it to one; a raise to the larger of the
//     budget and the cost, plus a turn's limit, is taken and reported;
//   - a budget at the consumed cost is said, taken or refused (left out when the cost stayed under a cent). The SDK
//     documents a refusal (budget_not_raised), but a live run (2026-12-06) saw the API take it, and the add-on depends
//     on neither: only on a refused budget staying as it was, which a refusal here checks. An answer that is neither
//     taken nor a 400 is said, the checks after it run, and it fails the scenario at the end;
//   - a removal is taken, and the session then reports no budget; a budget after it is refused with a 400 and the
//     session still reports none; so is a budget on a session made without one;
//   - a session whose budget is a cent, never raised, stops with budget_reached within reachTurns longer turns (a live
//     run saw ten one-word turns spend under a cent in all, so short turns never reach it).
//
// Each refusal is said with its status, error type, message and request ID, so that a run records what the API
// answers. The agent and the sessions are archived at the end whatever happened.
func (d *definer) budget(ctx context.Context) (err error) {
	def := agents.Definition{
		Name:    "Agent Kourier livecheck " + d.install,
		Model:   agents.Model{ID: d.model},
		System:  "Do exactly what the user asks. Do not use any tools.",
		Owner:   "livecheck/budget/" + d.install,
		Install: d.install,
	}
	made, err := d.agents.Create(ctx, def)
	if err != nil {
		return fmt.Errorf("create the agent: %w", err)
	}
	defer func() { err = errors.Join(err, d.cleanup(ctx, made.ID, false)) }()
	// soft is the failure of a check the add-on does not depend on, returned with whatever ends the scenario.
	var soft error
	defer func() { err = errors.Join(soft, err) }()
	d.say("made agent %s, install tag %s", made.ID, d.install)
	s := &adapter.SDK{Client: d.client}

	first, err := d.budgeted(ctx, made.ID, cents(perTurn))
	if err != nil {
		return err
	}
	spend, err := s.Spend(ctx, first)
	switch {
	case err != nil:
		return fmt.Errorf("read the spend of session %s: %w", first, err)
	case spend.Ceiling == nil || *spend.Ceiling != perTurn:
		return fmt.Errorf("a session made with a budget of %d cents reports no budget, or another: %s", perTurn, centsText(spend.Ceiling))
	}
	d.say("session %s reports its budget of %d cents", first, perTurn)

	if stop, _, err := d.turnIn(ctx, first, "Reply with exactly the word pong."); err != nil {
		return err
	} else if stop != "end_turn" {
		return fmt.Errorf("the first turn idled with %s, want end_turn", stop)
	}
	consumed, err := d.listCost(ctx, s, first)
	if err != nil {
		return err
	}
	if consumed == nil {
		d.say("after a turn the session reports no list cost: the add-on raises from the budget")
	} else {
		d.say("after a turn the session reports a list cost of %d cents", *consumed)
	}
	consumed, err = d.spendACent(ctx, s, first, consumed)
	if err != nil {
		return err
	}

	raised := int64(perTurn)
	if consumed != nil {
		raised = max(raised, *consumed)
	}
	raised += perTurn
	if err := s.SetBudget(ctx, first, &raised); err != nil {
		return fmt.Errorf("raise the budget to %d cents: %w", raised, err)
	}
	if err := d.wantBudget(ctx, s, first, &raised, "after a raise"); err != nil {
		return err
	}
	d.say("a raise from %d to %d cents is taken", perTurn, raised)

	if consumed != nil && *consumed > 0 {
		what := fmt.Sprintf("a budget at the consumed cost (%d cents)", *consumed)
		switch err := s.SetBudget(ctx, first, consumed); {
		case errors.Is(err, adapter.ErrBudgetRefused):
			if err := d.unchanged(ctx, s, first, err, &raised, what); err != nil {
				return err
			}
		case err == nil:
			// The SDK documents budget_not_raised here, but the API has been seen to take it; the add-on needs neither.
			d.say("%s is taken, not refused (the SDK documents a refusal); the add-on depends on neither", what)
		default:
			d.say("%s is not refused with a 400: %v; the checks after it go on", what, err)
			soft = fmt.Errorf("%s, want a refusal: %w", what, err)
		}
	} else {
		d.say("a budget at the consumed cost not checked: the list cost stayed under a cent after %d longer turns", spendTurns)
	}

	if err := s.SetBudget(ctx, first, nil); err != nil {
		return fmt.Errorf("remove the budget: %w", err)
	}
	if err := d.wantBudget(ctx, s, first, nil, "after a removal"); err != nil {
		return err
	}
	d.say("a removal is taken, and the session reports no budget")
	if err := d.refused(ctx, s, first, &raised, nil, "a budget after a removal"); err != nil {
		return err
	}

	bare, err := d.session(ctx, made.ID)
	if err != nil {
		return err
	}
	if err := d.refused(ctx, s, bare, cents(perTurn), nil, "a budget on a session made without one"); err != nil {
		return err
	}

	tiny, err := d.budgeted(ctx, made.ID, cents(1))
	if err != nil {
		return err
	}
	// The API stops a session's new model requests once its consumed cost reaches the budget, not the one in flight, so
	// a turn that a single request completes may end with end_turn past the budget. Longer turns, each one request, go
	// on until one is stopped: that one shows the API refused a model request at the budget and said budget_reached.
	// One-word turns are too cheap: ten of them spent under a cent in all in a live run.
	for n := 1; n <= reachTurns; n++ {
		stop, _, err := d.turnIn(ctx, tiny, spendPrompt)
		switch {
		case err != nil:
			return err
		case stop == "budget_reached":
			d.say("a session whose budget is a cent stops with budget_reached on turn %d", n)
			return nil
		case stop != "end_turn":
			return fmt.Errorf("turn %d of a session whose budget is a cent idled with %s, want end_turn or budget_reached", n, stop)
		}
	}
	consumed, err = d.listCost(ctx, s, tiny)
	if err != nil {
		return err
	}
	return fmt.Errorf("%d turns of a session whose budget is a cent all ended with end_turn (list cost %s), want budget_reached",
		reachTurns, centsText(consumed))
}

// spendACent runs up to spendTurns longer turns in session id while consumed, the list cost it reports, is under a
// cent, and returns the list cost it reports after them.
func (d *definer) spendACent(ctx context.Context, s *adapter.SDK, id string, consumed *int64) (*int64, error) {
	n := 0
	for ; n < spendTurns && (consumed == nil || *consumed < 1); n++ {
		stop, _, err := d.turnIn(ctx, id, spendPrompt)
		switch {
		case err != nil:
			return nil, err
		case stop != "end_turn":
			return nil, fmt.Errorf("a longer turn idled with %s, want end_turn", stop)
		}
		if consumed, err = d.listCost(ctx, s, id); err != nil {
			return nil, err
		}
	}
	if n > 0 {
		d.say("after %d longer turns the session reports a list cost of %s", n, centsText(consumed))
	}
	return consumed, nil
}

// refused checks that the API refuses budget for session id, with a 400 (adapter.ErrBudgetRefused), and that the
// session still reports want, its budget before (nil for none); it says the refusal, which what names.
func (d *definer) refused(ctx context.Context, s *adapter.SDK, id string, budget, want *int64, what string) error {
	err := s.SetBudget(ctx, id, budget)
	if !errors.Is(err, adapter.ErrBudgetRefused) {
		return fmt.Errorf("%s, want a refusal: %w", what, taken(err))
	}
	return d.unchanged(ctx, s, id, err, want, what)
}

// unchanged checks that session id still reports want, its budget before (nil for none), after refusal, the API's
// refusal of what, and says the refusal.
func (d *definer) unchanged(ctx context.Context, s *adapter.SDK, id string, refusal error, want *int64, what string) error {
	if err := d.wantBudget(ctx, s, id, want, "after "+what+" was refused"); err != nil {
		return err
	}
	d.say("%s is refused: %s; the budget stays %s", what, describeRefusal(refusal), centsText(want))
	return nil
}

// describeRefusal describes err, the API's refusal of a budget, for a line of output: its HTTP status, error type and message,
// and request ID when it has one. The key is in none of them.
func describeRefusal(err error) string {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return err.Error()
	}
	var body struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal([]byte(apiErr.RawJSON()), &body)
	out := fmt.Sprintf("HTTP %d %s %q", apiErr.StatusCode, body.Error.Type, body.Error.Message)
	if body.RequestID != "" {
		out += " (request " + body.RequestID + ")"
	}
	return out
}

// wantBudget checks that session id reports the budget want, in US cents (nil for none), after what happened.
func (d *definer) wantBudget(ctx context.Context, s *adapter.SDK, id string, want *int64, after string) error {
	spend, err := s.Spend(ctx, id)
	if err != nil {
		return fmt.Errorf("read the spend of session %s %s: %w", id, after, err)
	}
	if centsText(spend.Ceiling) != centsText(want) {
		return fmt.Errorf("%s the session reports a budget of %s, want %s", after, centsText(spend.Ceiling), centsText(want))
	}
	return nil
}

// taken is err, or, for nil, an error that says the API took what it should have refused.
func taken(err error) error {
	if err == nil {
		return errors.New("the API took it")
	}
	return err
}

// listCost is the list cost session id reports, in US cents, waiting up to listCostWait for it to show; nil when it
// does not.
func (d *definer) listCost(ctx context.Context, s *adapter.SDK, id string) (*int64, error) {
	deadline := time.Now().Add(listCostWait)
	for {
		spend, err := s.Spend(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read the spend of session %s: %w", id, err)
		}
		if spend.Consumed != nil || time.Now().After(deadline) {
			return spend.Consumed, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// cents is a pointer to c US cents.
func cents(c int64) *int64 { return &c }

// centsText prints c, a pointer to cents, for a message.
func centsText(c *int64) string {
	if c == nil {
		return "none"
	}
	return fmt.Sprintf("%d cents", *c)
}

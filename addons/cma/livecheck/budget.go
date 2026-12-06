package main

import (
	"context"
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

// reachTurns bounds the short turns the scenario runs in a session whose budget is a cent, waiting for budget_reached.
const reachTurns = 10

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

// budget makes an agent tagged with d's install, and checks the calls the add-on makes for turn limits, as the API
// documents them: a session made with a budget reports it; after a turn, it reports its list cost (said, not failed,
// when it does not: the add-on then raises from the budget); a raise to the consumed cost plus a turn's limit is taken
// and reported; a budget at the consumed cost is refused as budget_not_raised; a removal is taken, and a budget after
// it is refused as budget_create_only, as is a budget on a session made without one; and a session whose budget is a
// cent, never raised, stops with budget_reached within reachTurns short turns. The two refusals are matched as the
// add-on matches them, which checks where the API's error puts its reason. The agent and the sessions are archived at
// the end whatever happened.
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
	base := int64(perTurn)
	if consumed == nil {
		d.say("after a turn the session reports no list cost: the add-on raises from the budget")
	} else {
		base = *consumed
		d.say("after a turn the session reports a list cost of %d cents", *consumed)
	}

	raised := base + perTurn
	if err := s.SetBudget(ctx, first, &raised); err != nil {
		return fmt.Errorf("raise the budget to %d cents: %w", raised, err)
	}
	if err := d.wantBudget(ctx, s, first, &raised, "after a raise"); err != nil {
		return err
	}
	d.say("a raise to %d cents is taken", raised)

	if consumed != nil && *consumed > 0 {
		if err := s.SetBudget(ctx, first, consumed); !errors.Is(err, adapter.ErrBudgetNotRaised) {
			return fmt.Errorf("a budget at the consumed cost, want budget_not_raised: %w", taken(err))
		}
		d.say("a budget at the consumed cost is refused as budget_not_raised")
	} else {
		d.say("budget_not_raised not checked: no list cost above zero to set the budget at")
	}

	if err := s.SetBudget(ctx, first, nil); err != nil {
		return fmt.Errorf("remove the budget: %w", err)
	}
	if err := d.wantBudget(ctx, s, first, nil, "after a removal"); err != nil {
		return err
	}
	if err := s.SetBudget(ctx, first, &raised); !errors.Is(err, adapter.ErrBudgetCreateOnly) {
		return fmt.Errorf("a budget after a removal, want budget_create_only: %w", taken(err))
	}
	d.say("a removal is taken, and a budget after it is refused as budget_create_only")

	bare, err := d.session(ctx, made.ID)
	if err != nil {
		return err
	}
	if err := s.SetBudget(ctx, bare, cents(perTurn)); !errors.Is(err, adapter.ErrBudgetCreateOnly) {
		return fmt.Errorf("a budget on a session made without one, want budget_create_only: %w", taken(err))
	}
	d.say("a budget on a session made without one is refused as budget_create_only")

	tiny, err := d.budgeted(ctx, made.ID, cents(1))
	if err != nil {
		return err
	}
	// The API stops a session's new model requests once its consumed cost reaches the budget, not the one in flight, so
	// a turn that a single request completes may end with end_turn past the budget. Short turns, each one request, go
	// on until one is stopped: that one shows the API refused a model request at the budget and said budget_reached.
	for n := 1; n <= reachTurns; n++ {
		stop, _, err := d.turnIn(ctx, tiny, "Reply with exactly the word pong.")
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

package tryout

import (
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/agentkourier/agent-kourier/internal/samples"
	"github.com/agentkourier/agent-kourier/internal/trigger"
)

// outcome is what the report's input came to, from what the connection, the triggers and the first turn made of it. verdict is the
// triggers' own outcome, which the report does not hold beside this one; it is empty when no trigger saw the input.
func (r *Report) outcome(verdict trigger.ReplayOutcome) *OutcomeReport {
	v := r.Verdict
	switch {
	case v == nil && r.Decode.Outcome == outcomeAccepted: // taken by the connection, and of another channel than the Binding's
		return &OutcomeReport{Word: outcomeOtherChannel}
	case v == nil:
		return &OutcomeReport{Word: r.Decode.Outcome}
	case v.Thread != nil && v.Thread.Closes:
		return &OutcomeReport{Word: outcomeClosed, Trigger: v.Trigger}
	case r.FirstTurn != nil && r.FirstTurn.Refused != nil:
		return &OutcomeReport{Word: outcomeRefused, Trigger: v.Trigger}
	}
	return &OutcomeReport{Word: string(verdict), Trigger: v.Trigger}
}

// ExpectedFields are what an expect's fields are compared with, nil when they are not compared: the values extracted from a message a
// trigger took, or the fields a webhook event's decode resolved, whatever the outcome ({} for none). It is what an expect written
// from the report names.
func (r *Report) ExpectedFields() map[string]string {
	switch {
	case r.Decode != nil:
		fields := map[string]string{}
		for _, f := range r.Decode.Fields {
			if f.Present() {
				fields[f.Name] = f.Value
			}
		}
		return fields
	case r.Verdict != nil:
		return r.Verdict.Fields // nil when no trigger took the message
	}
	return nil
}

// Present says whether the field has a value: one of its pointers resolved or its header is there, and it is not Invalid.
func (f FieldReport) Present() bool { return f.From != "" && !f.AbsentHeader && !f.Invalid }

// Mismatches says how the report's input did not come to its expect, with each value of a field as show writes it: a text report cuts and
// cleans them. Expect.Mismatches are these with each value quoted whole. The outcome is compared first and, when it is the one expected,
// the trigger of an input that one took and the fields. It is empty when the expect held, or when the report has none.
func (r *Report) Mismatches(show func(value string) string) []string {
	if r.Expect == nil {
		return nil
	}
	want, got := r.Expect.Want, r.Outcome
	if want.Outcome != got.Word {
		return []string{fmt.Sprintf("outcome: want %s, got %s", want.Outcome, got.Word)}
	}
	var out []string
	if want.Trigger != nil && got.Trigger != nil && *want.Trigger != *got.Trigger {
		out = append(out, fmt.Sprintf("trigger: want %d, got %d", *want.Trigger, *got.Trigger))
	}
	if fields := r.ExpectedFields(); want.Fields != nil && fields != nil {
		out = append(out, fieldMismatches(want.Fields, fields, show)...)
	}
	return out
}

// expect compares the input's Outcome with want, which came from where from says, and sets the report's Expect.
func (r *Report) expect(want samples.Expect, from string) {
	r.Expect = &ExpectReport{From: from, Want: ExpectWant{Outcome: string(want.Outcome), Trigger: want.Trigger, Fields: want.Fields}}
	r.Expect.Mismatches = append([]string{}, r.Mismatches(strconv.Quote)...)
	r.Expect.Held = len(r.Expect.Mismatches) == 0
}

// fieldMismatches says, for each field that differs between want and got, in the order of their names, what each has: a value, as show
// writes it, or none.
func fieldMismatches(want, got map[string]string, show func(string) string) []string {
	all := maps.Clone(want)
	maps.Copy(all, got)
	shown := func(value string, ok bool) string {
		if !ok {
			return "none"
		}
		return show(value)
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(all)) {
		w, wanted := want[name]
		g, has := got[name]
		if w != g || wanted != has {
			out = append(out, fmt.Sprintf("field %s: want %s, got %s", name, shown(w, wanted), shown(g, has)))
		}
	}
	return out
}

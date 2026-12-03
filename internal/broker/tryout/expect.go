package tryout

import (
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/agentkourier/agent-kourier/internal/samples"
)

// outcome is what an input came to, for the expect: the outcome word, and the trigger and fields the expect compares.
type outcome struct {
	// word is the decode's drop or the verdict's outcome; for a match that starts no turn it is closed or refused.
	word    string
	trigger *int
	// fields are what an expect's fields are compared with, nil when they are not compared: the values extracted from a message a trigger
	// took, or the fields a webhook event's decode resolved, whatever the outcome.
	fields map[string]string
}

// outcome is what the report's input came to.
func (r *Report) outcome() outcome {
	var out outcome
	if d := r.Decode; d != nil {
		if out.word = d.Outcome; d.Outcome == outcomeAccepted {
			out.word = outcomeOtherChannel // unless a trigger saw the event, below
		}
		out.fields = map[string]string{}
		for _, f := range d.Fields {
			if f.present() {
				out.fields[f.Name] = f.Value
			}
		}
	}
	v := r.Verdict
	if v == nil {
		return out
	}
	out.word, out.trigger = v.Outcome, v.Trigger
	if r.Decode == nil {
		out.fields = v.Fields // nil unless matched
	}
	switch {
	case v.Thread != nil && v.Thread.Closes:
		out.word = outcomeClosed
	case r.FirstTurn != nil && r.FirstTurn.Refused != nil:
		out.word = outcomeRefused
	}
	return out
}

// present says whether the field has a value: one of its pointers resolved or its header is there, and it is not Invalid.
func (f FieldReport) present() bool { return f.From != "" && !f.AbsentHeader && !f.Invalid }

// Mismatches says how the report's input did not come to its expect, with each value of a field as show writes it: a text report cuts and
// cleans them. Expect.Mismatches are these with each value quoted whole. The outcome is compared first and, when it is the one expected,
// the trigger of an input that one took and the fields. It is empty when the expect held, or when the report has none.
func (r *Report) Mismatches(show func(value string) string) []string {
	if r.Expect == nil {
		return nil
	}
	want, got := r.Expect.Want, r.outcome()
	if want.Outcome != got.word {
		return []string{fmt.Sprintf("outcome: want %s, got %s", want.Outcome, got.word)}
	}
	var out []string
	if want.Trigger != nil && got.trigger != nil && *want.Trigger != *got.trigger {
		out = append(out, fmt.Sprintf("trigger: want %d, got %d", *want.Trigger, *got.trigger))
	}
	if want.Fields != nil && got.fields != nil {
		out = append(out, fieldMismatches(want.Fields, got.fields, show)...)
	}
	return out
}

// expect compares the input with want, and sets the report's Expect.
func (r *Report) expect(want samples.Expect) {
	r.Expect = &ExpectReport{Want: ExpectWant{Outcome: string(want.Outcome), Trigger: want.Trigger, Fields: want.Fields}}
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

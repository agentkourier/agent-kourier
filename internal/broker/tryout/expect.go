package tryout

import (
	"fmt"
	"maps"
	"slices"

	"github.com/agentkourier/agent-kourier/internal/samples"
)

// outcome is what an input came to, for the expect: the outcome word, and the trigger and fields the expect compares.
type outcome struct {
	// word is the decode's drop or the verdict's outcome; for a match that starts no turn it is closed or refused.
	word    string
	trigger int
	// fields are what an expect's fields are compared with, and compare says whether they are compared: the values extracted from a
	// message a trigger took, or the fields a webhook event's decode resolved, whatever the outcome.
	fields  map[string]string
	compare bool
}

// compareExpect compares got with want: the outcome first, and, when it is the one expected, the trigger of an input that one took and
// the fields where they are compared.
func compareExpect(want samples.Expect, got outcome) *ExpectReport {
	e := &ExpectReport{Want: ExpectWant{Outcome: string(want.Outcome), Trigger: want.Trigger, Fields: want.Fields}, Mismatches: []string{}}
	switch {
	case string(want.Outcome) != got.word:
		e.Mismatches = append(e.Mismatches, fmt.Sprintf("outcome: want %s, got %s", want.Outcome, got.word))
	default:
		if want.Trigger != nil && want.Outcome.TriggerTook() && *want.Trigger != got.trigger {
			e.Mismatches = append(e.Mismatches, fmt.Sprintf("trigger: want %d, got %d", *want.Trigger, got.trigger))
		}
		if want.Fields != nil && got.compare {
			e.Mismatches = append(e.Mismatches, fieldMismatches(want.Fields, got.fields)...)
		}
	}
	e.Held = len(e.Mismatches) == 0
	return e
}

// fieldMismatches says, for each field that differs between want and got, in the order of their names, what each has: a value, quoted,
// or none.
func fieldMismatches(want, got map[string]string) []string {
	names := slices.Collect(maps.Keys(want))
	for name := range got {
		if _, ok := want[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var out []string
	for _, name := range names {
		w, wanted := want[name]
		g, has := got[name]
		if w != g || wanted != has {
			out = append(out, fmt.Sprintf("field %s: want %s, got %s", name, quotedOrNone(w, wanted), quotedOrNone(g, has)))
		}
	}
	return out
}

func quotedOrNone(value string, ok bool) string {
	if !ok {
		return "none"
	}
	return fmt.Sprintf("%q", value)
}

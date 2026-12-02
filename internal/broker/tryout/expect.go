package tryout

import (
	"fmt"
	"reflect"

	"github.com/agentkourier/agent-kourier/internal/samples"
)

// outcome is what an input came to, for the expect: the outcome word, and the trigger and fields the expect compares.
type outcome struct {
	word    string
	trigger int
	// fields are what an expect's fields are compared with, and compare says whether they are compared: a matched message's
	// extracted values, or the fields a webhook event's decode resolved, whatever the outcome.
	fields  map[string]string
	compare bool
}

// compareExpect compares got with want, in the words of a recipe's trigger evals: the outcome first, and, when it is the one
// expected, the trigger of a match and the fields where they are compared.
func compareExpect(want samples.Expect, got outcome) *ExpectReport {
	e := &ExpectReport{Want: ExpectWant{Outcome: string(want.Outcome), Trigger: want.Trigger, Fields: want.Fields}, Mismatches: []string{}}
	switch {
	case string(want.Outcome) != got.word:
		e.Mismatches = append(e.Mismatches, fmt.Sprintf("outcome: want %s, got %s", want.Outcome, got.word))
	default:
		if want.Trigger != nil && got.word == outcomeMatched && *want.Trigger != got.trigger {
			e.Mismatches = append(e.Mismatches, fmt.Sprintf("trigger: want %d, got %d", *want.Trigger, got.trigger))
		}
		if want.Fields != nil && got.compare && (len(want.Fields) != 0 || len(got.fields) != 0) && !reflect.DeepEqual(want.Fields, nonNil(got.fields)) {
			e.Mismatches = append(e.Mismatches, fmt.Sprintf("fields: want %v, got %v", want.Fields, got.fields))
		}
	}
	e.Held = len(e.Mismatches) == 0
	return e
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

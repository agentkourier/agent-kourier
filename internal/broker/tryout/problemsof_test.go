package tryout

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
)

// problemsOf takes a FieldError's path only when the FieldError is the whole problem: a wrapper that adds words of its own keeps
// them, in a message with no path. Each problem of a join is read on its own.
func TestProblemsOfReadsAFieldErrorOnlyWhenItIsTheWholeProblem(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want []Problem
	}{
		{"a FieldError inside a wrapper with words of its own",
			fmt.Errorf("x: %w", &v1alpha1.FieldError{Path: "spec.a", Message: "required"}),
			[]Problem{{Part: PartInput, Message: "x: spec.a: required"}}},
		{"two FieldErrors, joined",
			errors.Join(&v1alpha1.FieldError{Path: "spec.a", Message: "required"}, &v1alpha1.FieldError{Path: "spec.b[0]", Message: "is: wrong"}),
			[]Problem{{Part: PartInput, Path: "spec.a", Message: "required"}, {Part: PartInput, Path: "spec.b[0]", Message: "is: wrong"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := problemsOf(PartInput, tc.err); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("problemsOf = %#v;\nwant %#v", got, tc.want)
			}
		})
	}
}

package tryout

import (
	"context"
	"errors"
	"io/fs"

	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// ExamplesSchema is the name and version of the JSON form of agent-kourier try --examples. A field added later keeps it; a field
// renamed or removed is try-examples/v2.
const ExamplesSchema = "try-examples/v1"

// ExamplesReport is what RunExamples makes of a set's kept example events: the JSON document agent-kourier try --examples prints with
// --json, and what its text is written from.
type ExamplesReport struct {
	// Schema is always ExamplesSchema.
	Schema string `json:"schema"`
	// Problems are what stopped the run before any event was tried: a set that does not load, or kept example events that do not
	// read. Examples is then []. [] when there is none.
	Problems []Problem `json:"problems"`
	// Examples are the kept example events, in the order of their index, each with its report.
	Examples []ExampleResult `json:"examples"`
}

// ExampleResult is one kept example event and what it came to.
type ExampleResult struct {
	// Name is the event's name, "<binding>/<event>"; Event says what it is, and Summary what it is expected to come to
	// (samples.Summary).
	Name    string `json:"name"`
	Event   string `json:"event"`
	Summary string `json:"summary"`
	// Binding is the Binding it was kept on, "namespace/name".
	Binding string `json:"binding"`
	// Held says the event came to what was expected: Report.Expect.Held. False when it could not be run.
	Held bool `json:"held"`
	// Report is the event's try/v1 report: that of its run, or, when it could not be run on the set (its Binding is not there, or the
	// broker refuses it), the report of its problems (ProblemReport).
	Report *Report `json:"report"`
}

// ExamplesProblemReport is the report of an InputError that stopped a run of kept example events: its problems, and no example.
func ExamplesProblemReport(err *InputError) *ExamplesReport {
	return &ExamplesReport{Schema: ExamplesSchema, Problems: err.Problems, Examples: []ExampleResult{}}
}

// Kept reads the kept example events of a set from fsys, the set's examples/ directory (samples.LoadKept), and holds each to the
// bounds of any input. The samples it returns are tried as kept events: the expect of their inputs is ExpectFromExample. A set
// whose events do not read, or are past a bound, is an *InputError of PartExamples problems, one for each problem found: it returns
// no other error.
func Kept(fsys fs.FS) ([]BuiltinSample, error) {
	all, err := samples.LoadKept(fsys)
	if err != nil {
		var problems []Problem
		for _, e := range leaves(err) {
			problems = append(problems, Problem{Part: PartExamples, Message: e.Error()})
		}
		return nil, &InputError{Problems: problems}
	}
	out := make([]BuiltinSample, 0, len(all))
	var problems []Problem
	for _, s := range all {
		b := builtin(s)
		b.example = true
		for _, p := range inputShapeProblems(b.Input()) {
			problems = append(problems, Problem{Part: PartExamples, Message: s.Name + ": " + p.Message})
		}
		out = append(out, b)
	}
	if err := inputError(problems); err != nil {
		return nil, err
	}
	return out, nil
}

// leaves are the errors that err joins, and those they join in turn: each problem of a load alone.
func leaves(err error) []error {
	j, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return []error{err}
	}
	var out []error
	for _, e := range j.Unwrap() {
		out = append(out, leaves(e)...)
	}
	return out
}

// RunExamples loads the set files once and runs each kept example event of kept (Kept) on it, against the event's own Binding, as Run
// runs one input, and compares it with its expect. A set that does not load is an *InputError, and no event is tried; with no event,
// the report is of none. An event that cannot be run on the set (an *InputError of Run) has the report of its problems, and does not
// hold; the others still run. Any other error is a cancellation of ctx. It is safe to call from several goroutines at once.
func RunExamples(ctx context.Context, files []config.File, kept []BuiltinSample) (*ExamplesReport, error) {
	rs, problems, err := resolveSet(ctx, files)
	if err != nil {
		return nil, err
	}
	if err := inputError(problems); err != nil {
		return nil, err
	}
	out := &ExamplesReport{Schema: ExamplesSchema, Problems: []Problem{}, Examples: make([]ExampleResult, 0, len(kept))}
	for _, s := range kept {
		r, err := run(ctx, rs, nil, RunRequest{Config: files, Input: s.Input()})
		var ie *InputError
		switch {
		case errors.As(err, &ie):
			r = ProblemReport(ie)
		case err != nil:
			return nil, err
		}
		out.Examples = append(out.Examples, ExampleResult{Name: s.Name, Event: s.Event, Summary: s.Summary, Binding: s.Binding,
			Held: r.Expect != nil && r.Expect.Held, Report: r})
	}
	return out, nil
}

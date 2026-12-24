package tryout_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// The limits page states the bounds of a set's kept example events.
func TestExamplesLimitsPage(t *testing.T) {
	limitsdoc.Count(t, "tryKept", samples.MaxKept)
	limitsdoc.Bytes(t, "tryKeptEvent", samples.MaxKeptEvent)
	limitsdoc.Bytes(t, "tryKeptIndex", tryout.MaxKeptIndex)
}

// githubKept is a kept set for the webhook-github recipe: a pull request opened, which trigger 0 matches, and a draft pull request
// kept as a match, which the recipe's exclude rule turns away, so that its expect does not hold.
func githubKept(t *testing.T) fstest.MapFS {
	t.Helper()
	opened, err := tryout.Sample("github/pull_request.opened")
	if err != nil {
		t.Fatal(err)
	}
	draft, err := tryout.Sample("github/pull_request.draft")
	if err != nil {
		t.Fatal(err)
	}
	// The opened event's expect is the built-in sample's, every field the connection resolves among it: JSON, which YAML reads.
	expect, err := json.Marshal(opened.Expect)
	if err != nil {
		t.Fatal(err)
	}
	idx := `samples:
  - name: github-reviews/a-pull-request-opened
    kind: webhook
    event: a pull request opened
    binding: acme-webhooks/github-reviews
    headers: [{name: X-GitHub-Event, value: pull_request}]
    expect: ` + string(expect) + `
  - name: github-reviews/a-draft
    kind: webhook
    event: a draft
    binding: acme-webhooks/github-reviews
    headers: [{name: X-GitHub-Event, value: pull_request}]
    expect: {outcome: matched, trigger: 0}
`
	return fstest.MapFS{
		"index.yaml": {Data: []byte(idx)},
		"cases/github-reviews/a-pull-request-opened.json": {Data: opened.Body},
		"cases/github-reviews/a-draft.json":               {Data: draft.Body},
	}
}

func TestKeptReadsASet(t *testing.T) {
	kept, err := tryout.Kept(githubKept(t))
	if err != nil {
		t.Fatalf("Kept: %v", err)
	}
	if len(kept) != 2 {
		t.Fatalf("Kept read %d events; want 2", len(kept))
	}
	s := kept[0]
	if s.Name != "github-reviews/a-pull-request-opened" || s.Integration != "github-reviews" || s.Platform != "webhook" || s.Recipe != "" ||
		s.Binding != "acme-webhooks/github-reviews" || s.Summary != "a pull request opened, which trigger 0 matches" || s.Event != "a pull request opened" ||
		s.Expect.Flag() != "matched:0" || s.Case != nil || len(s.Body) == 0 || len(s.Headers) != 1 {
		t.Errorf("Kept()[0] = %+v", s)
	}
}

func TestKeptRefusesAndSaysWhere(t *testing.T) {
	broken := githubKept(t)
	broken["index.yaml"] = &fstest.MapFile{Data: []byte(strings.NewReplacer(
		"event: a pull request opened\n", "event: a pull request opened\n    summary: a pull request opened, which starts a review\n",
		"name: github-reviews/a-draft", "name: GitHub/a-draft").Replace(string(broken["index.yaml"].Data)))}
	_, err := tryout.Kept(broken)
	var ie *tryout.InputError
	if !errors.As(err, &ie) {
		t.Fatalf("Kept of a broken set: %v; want an *InputError", err)
	}
	want := []string{
		"index.yaml: samples[0]: summary: a kept example event's summary is made from its event and expect; remove it",
		`index.yaml: samples[1]: name "GitHub/a-draft" must be <binding>/<event>`,
	}
	if len(ie.Problems) != len(want) {
		t.Fatalf("problems %+v; want one for each of %q", ie.Problems, want)
	}
	for i, p := range ie.Problems {
		if p.Part != tryout.PartExamples || p.Message != want[i] {
			t.Errorf("problem %d = %+v; want part %s, message %q", i, p, tryout.PartExamples, want[i])
		}
	}
}

// A kept event is held to the bounds of any input, which the format alone does not know.
func TestKeptHoldsEachEventToTheInputBounds(t *testing.T) {
	var headers strings.Builder
	for i := range tryout.MaxHeaders + 1 {
		fmt.Fprintf(&headers, "{name: X-H%d, value: v}, ", i)
	}
	fsys := fstest.MapFS{
		"index.yaml": {Data: []byte("samples:\n  - {name: b/e, kind: webhook, event: e, binding: ns/b, expect: {outcome: unmatched}, headers: [" +
			strings.TrimSuffix(headers.String(), ", ") + "]}\n")},
		"cases/b/e.json": {Data: []byte(`{}`)},
	}
	_, err := tryout.Kept(fsys)
	var ie *tryout.InputError
	if !errors.As(err, &ie) || len(ie.Problems) != 1 || ie.Problems[0].Part != tryout.PartExamples ||
		ie.Problems[0].Message != "b/e: there are 65 headers; the most an input may carry is 64" {
		t.Errorf("Kept of an event with too many headers: %v", err)
	}
}

func TestRunExamplesOfAKeptSet(t *testing.T) {
	kept, err := tryout.Kept(githubKept(t))
	if err != nil {
		t.Fatal(err)
	}
	got, err := tryout.RunExamples(context.Background(), configFiles(t, githubRecipe), kept)
	if err != nil {
		t.Fatalf("RunExamples: %v", err)
	}
	if got.Schema != "try-examples/v1" || got.Problems == nil || len(got.Problems) != 0 || len(got.Examples) != 2 {
		t.Fatalf("RunExamples = %+v", got)
	}
	held, missed := got.Examples[0], got.Examples[1]
	if !held.Held || held.Name != "github-reviews/a-pull-request-opened" || held.Event != "a pull request opened" ||
		held.Summary != "a pull request opened, which trigger 0 matches" || held.Binding != "acme-webhooks/github-reviews" ||
		held.Report == nil || held.Report.Expect == nil || held.Report.Expect.From != tryout.ExpectFromExample || held.Report.Input.Source != held.Name {
		t.Errorf("the held event = %+v", held)
	}
	if missed.Held || missed.Report.Expect == nil || missed.Report.Expect.Held ||
		strings.Join(missed.Report.Expect.Mismatches, "; ") != "outcome: want matched, got excluded" {
		t.Errorf("the missed event = %+v, expect %+v", missed, missed.Report.Expect)
	}
}

// A kept message case comes from the example too, though it carries its expect itself.
func TestRunExamplesOfAMessageCase(t *testing.T) {
	firing, err := tryout.Sample("alertmanager/firing")
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{
		"index.yaml":                           {Data: []byte("samples:\n  - {name: sre-triage/a-firing-alert, kind: message, event: a firing alert}\n")},
		"cases/sre-triage/a-firing-alert.yaml": {Data: firing.Input().Case},
	}
	kept, err := tryout.Kept(fsys)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tryout.RunExamples(context.Background(), configFiles(t, sreRecipe), kept)
	if err != nil {
		t.Fatal(err)
	}
	if e := got.Examples[0]; !e.Held || e.Report.Expect.From != tryout.ExpectFromExample || e.Summary != "a firing alert, which trigger 0 matches" {
		t.Errorf("the kept case = %+v, expect %+v", e, e.Report.Expect)
	}
}

// A kept event that cannot be run on the set, here for a Binding the set does not hold, has the report of its problems, and does not
// hold; the others run.
func TestRunExamplesReportsAnEventThatCannotRun(t *testing.T) {
	fsys := githubKept(t)
	fsys["index.yaml"] = &fstest.MapFile{Data: []byte(strings.Replace(string(fsys["index.yaml"].Data),
		"binding: acme-webhooks/github-reviews", "binding: acme-webhooks/gone", 1))}
	kept, err := tryout.Kept(fsys)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tryout.RunExamples(context.Background(), configFiles(t, githubRecipe), kept)
	if err != nil {
		t.Fatal(err)
	}
	gone := got.Examples[0]
	if gone.Held || gone.Report == nil || gone.Report.Schema != tryout.Schema || len(gone.Report.Problems) == 0 ||
		gone.Report.Problems[0].Part != tryout.PartBinding || gone.Report.Outcome != nil {
		t.Errorf("the event of no Binding = %+v", gone)
	}
	if len(got.Examples) != 2 || got.Examples[1].Report.Outcome == nil {
		t.Errorf("the other event did not run: %+v", got.Examples)
	}
}

// A set that does not load stops the run before any event: its problems are the error's.
func TestRunExamplesOfASetThatDoesNotLoad(t *testing.T) {
	kept, err := tryout.Kept(githubKept(t))
	if err != nil {
		t.Fatal(err)
	}
	files := configFiles(t, githubRecipe)
	files[0].Data = []byte("kind: Nope\n")
	_, err = tryout.RunExamples(context.Background(), files, kept)
	var ie *tryout.InputError
	if !errors.As(err, &ie) || len(ie.Problems) == 0 || ie.Problems[0].Part != tryout.PartConfig {
		t.Errorf("RunExamples of a broken set: %v; want an *InputError of the config", err)
	}
	r := tryout.ExamplesProblemReport(ie)
	if r.Schema != tryout.ExamplesSchema || len(r.Problems) != len(ie.Problems) || r.Examples == nil || len(r.Examples) != 0 {
		t.Errorf("ExamplesProblemReport = %+v", r)
	}
}

// An expect of the request still wins over a kept event's own.
func TestAnExpectOfTheRequestWinsOverAnExample(t *testing.T) {
	kept, err := tryout.Kept(githubKept(t))
	if err != nil {
		t.Fatal(err)
	}
	want := samples.Expect{Outcome: samples.OutcomeExcluded}
	r, err := tryout.Run(context.Background(), tryout.RunRequest{Config: configFiles(t, githubRecipe), Input: kept[1].Input(), Expect: &want})
	if err != nil {
		t.Fatal(err)
	}
	if r.Expect.From != tryout.ExpectFromFlag || !r.Expect.Held {
		t.Errorf("expect %+v; want the flag's, held", r.Expect)
	}
}

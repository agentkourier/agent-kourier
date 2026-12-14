package authoring

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// The Binding of the webhook-github recipe, and the object IDs of the recipe.
const (
	githubBinding    = "acme-webhooks/github-reviews"
	githubBindingID  = "Binding/" + githubBinding
	githubConnection = "ChatConnection/acme-webhooks/github"
)

// recipeFiles returns the files of the recipe called name.
func recipeFiles(t *testing.T, name string) []config.File {
	t.Helper()
	r, ok := recipes.Lookup(name)
	if !ok {
		t.Fatalf("no recipe %s", name)
	}
	return r.Files
}

// newSession returns a session over files, as read from a directory.
func newSession(t *testing.T, files []config.File) *Session {
	t.Helper()
	s, err := New(files, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// stateOf checks s with open and event, and fails the test on an error.
func stateOf(t *testing.T, s *Session, open, event string) *State {
	t.Helper()
	st, err := s.State(t.Context(), open, event)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// eventOf returns the event called name of the open object of st.
func eventOf(t *testing.T, st *State, name string) EventState {
	t.Helper()
	if st.Open == nil {
		t.Fatal("no open object")
	}
	for _, e := range st.Open.Events {
		if e.Name == name {
			return e
		}
	}
	t.Fatalf("no event %s among %+v", name, st.Open.Events)
	return EventState{}
}

// asJSON is v as JSON.
func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// replace returns files with the first from in the file name replaced by to, and fails the test when it has none.
func replace(t *testing.T, files []config.File, name, from, to string) string {
	t.Helper()
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == name })
	if i < 0 || !strings.Contains(string(files[i].Data), from) {
		t.Fatalf("%s is not there, or has no %q", name, from)
	}
	return strings.Replace(string(files[i].Data), from, to, 1)
}

// For every built-in sample, the report the session gives for it, on its recipe with its Binding open, equals the report the engine
// gives agent-kourier try --sample for the same input: the same JSON, byte for byte.
func TestEveryBuiltinSampleReportsAsTryDoes(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatal("no built-in sample")
	}
	for _, s := range all {
		t.Run(s.Name, func(t *testing.T) {
			files := recipeFiles(t, s.Recipe)
			// as try --sample <name> --config <the recipe> builds its request
			want, err := tryout.Run(t.Context(), tryout.RunRequest{Config: files, Input: s.Input()})
			if err != nil {
				t.Fatal(err)
			}
			st := stateOf(t, newSession(t, files), "Binding/"+s.Binding, "")
			ev := eventOf(t, st, s.Name)
			if !ev.Expected || !ev.Ran || ev.Source != SourceSample || ev.Summary != s.Summary {
				t.Errorf("event %+v; want an expected sample that ran", ev)
			}
			if got, want := asJSON(t, ev.Report), asJSON(t, want); got != want {
				t.Errorf("the session's report differs from try's:\n got %s\nwant %s", got, want)
			}
			if ev.Report == nil || ev.Report.Expect == nil || !ev.Report.Expect.Held {
				t.Errorf("the sample does not come to its expect on its own recipe: %+v", ev.Report)
			}
		})
	}
}

// webhook-github: its three samples as expected; an edit that makes action miss gives one miss, named; YAML that does not parse
// blocks every verdict and marks the line the loader names.
func TestWebhookGitHub(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	s := newSession(t, files)
	st := stateOf(t, s, githubBindingID, "")
	if st.Blocked || len(st.Problems) != 0 || st.Dirty || st.Empty || !st.Experimental || st.Revision != 1 {
		t.Fatalf("state %+v; want the recipe at revision 1, unchanged, with no problem", st)
	}
	want := []string{"github/pull_request.opened", "github/pull_request.draft", "github/issue_comment.mention"}
	var expected []string
	for _, e := range st.Open.Events {
		if e.Expected {
			expected = append(expected, e.Name)
			if !e.Ran || !e.Report.Expect.Held {
				t.Errorf("%s: %+v; want it to run and come to its expect", e.Name, e.Report)
			}
		}
	}
	if !slices.Equal(expected, want) || !slices.Equal(expected, eventNames(st.Open.Events)[:3]) {
		t.Errorf("expected events %q, listed %q; want %q, first", expected, eventNames(st.Open.Events), want)
	}
	if st.Counts != (Counts{Problems: 0, EventsExpected: 3, EventsMissed: 0}) {
		t.Errorf("counts %+v", st.Counts)
	}
	for _, o := range st.Objects {
		if o.State != ObjectOK || o.Problems != 0 {
			t.Errorf("object %+v; want ok", o)
		}
	}

	// action no longer matches the comment's
	text := replace(t, files, "binding.yaml", "action: '^created$'", "action: '^edited$'")
	rev, err := s.Apply(t.Context(), st.Revision, Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: text}})
	if err != nil || rev != 2 {
		t.Fatalf("Apply = %d, %v", rev, err)
	}
	st = stateOf(t, s, githubBindingID, "")
	if st.Counts != (Counts{Problems: 0, EventsExpected: 3, EventsMissed: 1}) || !st.Dirty || st.Revision != 2 {
		t.Errorf("state after the edit: counts %+v, dirty %v, revision %d", st.Counts, st.Dirty, st.Revision)
	}
	for _, f := range st.Files {
		if f.Changed != (f.Name == "binding.yaml") {
			t.Errorf("file %s changed %v", f.Name, f.Changed)
		}
	}
	missed := eventOf(t, st, "github/issue_comment.mention").Report
	if missed.Expect.Held || missed.Outcome.Word != "unmatched" {
		t.Errorf("the mention: %+v; want it unmatched against its expect", missed.Outcome)
	}
	if i := slices.IndexFunc(missed.Verdict.Why, func(m tryout.Miss) bool { return m.Trigger == 1 }); i < 0 ||
		missed.Verdict.Why[i].Step != "match" || missed.Verdict.Why[i].Detail != "action" || missed.Verdict.Why[i].Pattern != "^edited$" {
		t.Errorf("the miss of trigger 1 is not named: %+v", missed.Verdict.Why)
	}

	// a key indented under a scalar
	text = replace(t, files, "binding.yaml", "    output: none\n", "    output: none\n      oops: 1\n")
	if _, err := s.Apply(t.Context(), st.Revision, Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: text}}); err != nil {
		t.Fatal(err)
	}
	st = stateOf(t, s, githubBindingID, "github/pull_request.opened")
	if !st.Blocked || len(st.Problems) != 1 {
		t.Fatalf("blocked %v, problems %+v; want the one problem of the loader", st.Blocked, st.Problems)
	}
	p := st.Problems[0]
	before, _, _ := strings.Cut(text, "      oops: 1")
	wantLine := strings.Count(before, "\n") + 1
	if p.Part != tryout.PartConfig || p.File != "binding.yaml" || p.Document != 1 || p.Line != wantLine || p.Object != githubBindingID {
		t.Errorf("problem %+v; want binding.yaml#1 at line %d, of the Binding", p, wantLine)
	}
	if !strings.Contains(p.Message, "yaml: line "+strconv.Itoa(wantLine)+":") {
		t.Errorf("the problem's message %q does not name line %d, which it marks", p.Message, wantLine)
	}
	for _, e := range st.Open.Events {
		if e.Ran || e.Report != nil {
			t.Errorf("event %s ran on a set that does not load", e.Name)
		}
	}
	if !slices.Equal(eventNames(st.Open.Events), want) {
		t.Errorf("events of a blocked Binding %q; want the samples that name it, %q", eventNames(st.Open.Events), want)
	}
	if o := st.Objects[slices.IndexFunc(st.Objects, func(o ObjectState) bool { return o.File == "binding.yaml" })]; o.State != ObjectProblem || o.Problems != 1 {
		t.Errorf("the Binding's object %+v; want a problem", o)
	}
	if st.Counts != (Counts{Problems: 1, EventsExpected: 3, EventsMissed: 0}) {
		t.Errorf("counts %+v", st.Counts)
	}
}

// eventNames are the names of events, in order.
func eventNames(events []EventState) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Name)
	}
	return out
}

// A sample of another recipe on the same platform is offered, runs only when chosen, and runs with no expect, a webhook body's and
// a message case's alike; a sample of another platform is not offered.
func TestASampleOfAnotherRecipeRunsWithNoExpect(t *testing.T) {
	for _, tc := range []struct {
		recipe, open, chosen, otherPlatform string
	}{
		{"webhook-github", githubBindingID, "bitbucket/pullrequest.created", "alertmanager/firing"},
		{"sre-triage", "Binding/agent-kourier/sre-triage", "ci/pipeline.failed", "github/pull_request.opened"},
	} {
		t.Run(tc.recipe, func(t *testing.T) {
			s := newSession(t, recipeFiles(t, tc.recipe))
			st := stateOf(t, s, tc.open, "")
			if ev := eventOf(t, st, tc.chosen); ev.Expected || ev.Ran || ev.Report != nil {
				t.Errorf("%s before it is chosen: %+v; want it listed, not run", tc.chosen, ev)
			}
			if slices.Contains(eventNames(st.Open.Events), tc.otherPlatform) {
				t.Errorf("%s, of another platform, is offered", tc.otherPlatform)
			}
			names := eventNames(st.Open.Events)
			if last := slices.IndexFunc(st.Open.Events, func(e EventState) bool { return e.Expected }); last != 0 ||
				slices.IndexFunc(names, func(n string) bool { return n == tc.chosen }) < st.Counts.EventsExpected {
				t.Errorf("events %q: the expected ones are not first", names)
			}

			st = stateOf(t, s, tc.open, tc.chosen)
			ev := eventOf(t, st, tc.chosen)
			if ev.Expected || !ev.Ran || ev.Report == nil || ev.Report.Outcome == nil || ev.Report.Expect != nil {
				t.Errorf("%s chosen: %+v; want it run with no expect", tc.chosen, ev)
			}
			if st.Counts.EventsMissed != 0 {
				t.Errorf("counts %+v: an event with no expect is counted", st.Counts)
			}
		})
	}
}

// Each problem marks a line: a path's, as Locate gives it; for one with no path, the line the loader's message names, counted from
// the document's first line, even where this parser names another; a repeated key's value, as Locate gives it; else the document's
// first line. A problem of a whole file marks line 1, and a rejection of a Binding marks its path in the Binding's document.
func TestProblemLines(t *testing.T) {
	const (
		head    = "apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\n"
		backend = head + "metadata: {name: other, namespace: acme-webhooks}\nspec: {dialect: a2a, url: \"http://b.example\"}\n"
	)
	github := recipeFiles(t, "webhook-github")
	with := func(name, text string) []config.File {
		files := slices.Clone(github)
		if i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == name }); i >= 0 {
			files[i].Data = []byte(text)
			return files
		}
		return append(files, config.File{Name: name, Data: []byte(text)})
	}
	type mark struct {
		file     string
		document int
		path     string
		line     int
		object   string
	}
	for _, tc := range []struct {
		name  string
		files []config.File
		want  mark
		// differs is the line this parser names for the document, which the mark does not take.
		differs int
	}{
		{
			name:    "a flow mapping left open, in a second document: the loader names the line after this parser's",
			files:   with("z.yaml", backend+"---\n"+head+"metadata: {name: b\nspec: 1\n"),
			want:    mark{file: "z.yaml", document: 2, line: 8, object: "AgentBackend//"},
			differs: 7,
		},
		{
			name:  "a repeated key",
			files: with("z.yaml", backend+"---\n"+head+"metadata: {name: b, namespace: acme-webhooks}\nspec:\n  dialect: a2a\n  dialect: a2a\n"),
			want:  mark{file: "z.yaml", document: 2, line: 11, object: "AgentBackend/acme-webhooks/b"},
		},
		{
			name:  "an unknown field",
			files: with("z.yaml", backend+"---\n"+head+"metadata: {name: b, namespace: acme-webhooks}\nspec:\n  dialect: a2a\n  url: \"http://a.example\"\n  urll: x\n"),
			want:  mark{file: "z.yaml", document: 2, path: "spec.urll", line: 12, object: "AgentBackend/acme-webhooks/b"},
		},
		{
			name:  "a required field left out marks its parent",
			files: with("z.yaml", backend+"---\n"+head+"metadata: {name: b, namespace: acme-webhooks}\nspec:\n  dialect: a2a\n"),
			want:  mark{file: "z.yaml", document: 2, path: "spec.url", line: 9, object: "AgentBackend/acme-webhooks/b"},
		},
		{
			name:  "an unknown kind, with no path",
			files: with("z.yaml", backend+"---\n# a comment\napiVersion: agentkourier.dev/v1alpha1\nkind: Nope\nmetadata: {name: b, namespace: acme-webhooks}\n"),
			want:  mark{file: "z.yaml", document: 2, line: 6, object: "Nope/acme-webhooks/b"},
		},
		{
			name:  "a separator the reader refuses",
			files: with("z.yaml", backend+"---\n"+head+"--- foo\n"),
			want:  mark{file: "z.yaml", document: 2, line: 6, object: "//"},
		},
		{
			name:  "a file past the loader's cap on one file",
			files: with("z.yaml", "# "+strings.Repeat("x", 1<<20)+"\n"),
			want:  mark{file: "z.yaml", line: 1},
		},
		{
			name:  "a rejection of a Binding",
			files: with("binding.yaml", replace(t, github, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: nope}")),
			want:  mark{file: "binding.yaml", document: 1, path: "spec.agent.backendRef", line: 27, object: githubBindingID},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := stateOf(t, newSession(t, tc.files), "", "")
			if len(st.Problems) != 1 {
				t.Fatalf("problems %+v; want one", st.Problems)
			}
			p := st.Problems[0]
			if got := (mark{p.File, p.Document, p.Path, p.Line, p.Object}); got != tc.want {
				t.Errorf("problem %+v at %+v; want %+v", p.Problem, got, tc.want)
			}
			text := tc.files[slices.IndexFunc(tc.files, func(f config.File) bool { return f.Name == p.File })].Data
			if p.Path != "" {
				if l := Locate(text, p.Document, p.Path); l != p.Line {
					t.Errorf("Locate gives line %d, the mark %d", l, p.Line)
				}
			}
			if tc.differs != 0 {
				if l := Locate(text, p.Document, ""); l != tc.differs {
					t.Errorf("Locate gives line %d; the case wants a document whose parser names line %d", l, tc.differs)
				}
				start := startRE.FindStringSubmatch(p.Message)
				if start == nil || !strings.Contains(p.Message, "yaml: line "+strconv.Itoa(p.Line-atoi(t, start[1])+1)+":") {
					t.Errorf("the message %q does not name line %d of the file", p.Message, p.Line)
				}
			}
			if p.Object != "" {
				o := st.Objects[slices.IndexFunc(st.Objects, func(o ObjectState) bool { return o.File == p.File && o.Document == p.Document })]
				if o.State != ObjectProblem || o.Problems != 1 {
					t.Errorf("object %+v; want the problem counted against it", o)
				}
			}
		})
	}
}

// atoi is s as a number, failing the test when it is not one.
func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A State is the caller's: changing what it holds, the expect of a report included, changes no later State.
func TestAStateSharesNothingWithTheNext(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	first := stateOf(t, s, githubBindingID, "")
	want := asJSON(t, first)
	for _, e := range first.Open.Events {
		if e.Report == nil || e.Report.Expect == nil {
			continue
		}
		w := &e.Report.Expect.Want
		for k := range w.Fields {
			w.Fields[k] = "changed"
		}
		if w.Fields != nil {
			w.Fields["added"] = "x"
		}
		if w.Trigger != nil {
			*w.Trigger = 99
		}
		if e.Report.Verdict != nil {
			for k := range e.Report.Verdict.Fields {
				e.Report.Verdict.Fields[k] = "changed"
			}
		}
	}
	first.Open.Summary.Binding.Fields[0], first.Open.Summary.Binding.Name = "changed", "changed"
	first.Files[0].Text, first.Objects[0].ID, first.Open.Notes = "changed", "changed", append(first.Open.Notes, "changed")
	again := stateOf(t, s, githubBindingID, "")
	if again.Counts != (Counts{Problems: 0, EventsExpected: 3, EventsMissed: 0}) {
		t.Errorf("counts %+v after a change to the state before", again.Counts)
	}
	if got := asJSON(t, again); got != want {
		t.Errorf("a change to one state is in the next:\n got %s\nwant %s", got, want)
	}
}

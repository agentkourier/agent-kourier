package authoring

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// recipeSamples are the built-in samples of the recipe name, in the index's order.
func recipeSamples(t *testing.T, name string) []tryout.BuiltinSample {
	t.Helper()
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(s tryout.BuiltinSample) bool { return s.Recipe != name })
}

// keptEventNames are the names of the kept events of s, in their index's order.
func keptEventNames(s *Session) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for _, k := range s.kept {
		out = append(out, k.Name)
	}
	return out
}

// keptOf is the kept event of s called name, and false when there is none.
func keptOf(s *Session, name string) (tryout.BuiltinSample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.kept, func(k tryout.BuiltinSample) bool { return k.Name == name })
	if i < 0 {
		return tryout.BuiltinSample{}, false
	}
	return s.kept[i], true
}

// useRecipe makes the recipe name the set of s, and fails the test on an error.
func useRecipe(t *testing.T, s *Session, name string) {
	t.Helper()
	if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{UseRecipe: name}); err != nil {
		t.Fatalf("use the recipe %s: %v", name, err)
	}
}

// Using a recipe keeps each of its built-in samples as a kept example event of the set, under the sample's own name, with its body,
// headers and expectation; each is listed once on its Binding, as kept, runs, and holds, and try --examples reads them and finds they
// hold.
func TestARecipesExamplesAreKept(t *testing.T) {
	for _, r := range recipes.All() {
		t.Run(r.Name, func(t *testing.T) {
			s := newSession(t, nil)
			useRecipe(t, s, r.Name)
			want := recipeSamples(t, r.Name)
			var names []string
			for _, b := range want {
				names = append(names, b.Name)
			}
			if got := keptEventNames(s); !slices.Equal(got, append([]string{}, names...)) {
				t.Fatalf("the kept events after the recipe: %q; want its samples %q", got, names)
			}
			files := examplesOf(s)
			if len(want) == 0 {
				if len(files) != 0 {
					t.Errorf("a recipe with no sample keeps files %q", slices.Sorted(mapKeysOf(files)))
				}
				return
			}
			for _, b := range want {
				k, _ := keptOf(s, b.Name)
				if k.Binding != b.Binding || k.Event != b.Event || !reflect.DeepEqual(k.Expect, b.Expect) ||
					!reflect.DeepEqual(k.Headers, b.Headers) || !reflect.DeepEqual(k.Input().Body, b.Input().Body) {
					t.Errorf("the kept copy of %s: %+v; want the sample's binding, event, headers, body and expect %+v", b.Name, k, b)
				}
				file := caseFile(b.Name, b.Case != nil)
				if _, ok := files[file]; !ok {
					t.Errorf("no file %s among %q", file, slices.Sorted(mapKeysOf(files)))
				}
			}
			report, err := tryout.RunExamples(t.Context(), r.Files, mustKept(t, files))
			if err != nil || len(report.Examples) != len(want) {
				t.Fatalf("try --examples of the copies: %+v, %v", report, err)
			}
			for _, e := range report.Examples {
				if !e.Held {
					t.Errorf("try --examples: %s does not hold: %+v", e.Name, e.Report.Expect)
				}
			}
			st := stateOf(t, s, "", "")
			if !st.Dirty {
				t.Error("a recipe's copies are not saved, and the set is not dirty")
			}
			for _, o := range st.Objects {
				if o.Kind != kindBinding {
					continue
				}
				open := stateOf(t, s, o.ID, "")
				seen := map[string]int{}
				for _, e := range open.Open.Events {
					seen[e.Name]++
					if slices.Contains(names, e.Name) && (e.Source != SourceKept || !e.Ran || e.Report.Expect == nil || !e.Report.Expect.Held) {
						t.Errorf("%s on %s: source %s, ran %v, expect %+v; want kept, run, and held", e.Name, o.ID, e.Source, e.Ran, e.Report.Expect)
					}
				}
				for name, n := range seen {
					if n != 1 {
						t.Errorf("%s is listed %d times on %s", name, n, o.ID)
					}
				}
				if open.Counts.EventsMissed != 0 {
					t.Errorf("%s: %d events missed", o.ID, open.Counts.EventsMissed)
				}
			}
		})
	}
}

// The webhook-github recipe's three samples are its kept events, and its Binding lists them first, as kept, each once.
func TestWebhookGitHubKeepsItsThreeExamples(t *testing.T) {
	s := newSession(t, nil)
	useRecipe(t, s, "webhook-github")
	want := []string{"github/pull_request.opened", "github/pull_request.draft", "github/issue_comment.mention"}
	if got := keptEventNames(s); !slices.Equal(got, want) {
		t.Fatalf("the kept events: %q; want %q", got, want)
	}
	st := stateOf(t, s, githubBindingID, "")
	for i, name := range want {
		if e := st.Open.Events[i]; e.Name != name || e.Source != SourceKept {
			t.Errorf("event %d: %s, %s; want %s, kept", i, e.Name, e.Source, name)
		}
	}
	if st.Counts.EventsExpected != 3 || st.Counts.EventsMissed != 0 {
		t.Errorf("counts %+v; want 3 expected, none missed", st.Counts)
	}
	index := examplesOf(s)[ExamplesIndex]
	for _, line := range []string{"name: github/pull_request.opened", "event: a draft pull request", "outcome: excluded",
		"name: github/issue_comment.mention", "trigger: 1", "name: X-GitHub-Delivery"} {
		if !strings.Contains(index, line) {
			t.Errorf("the index has no %q:\n%s", line, index)
		}
	}
}

// A recipe's kept copies are listed on their own Binding alone: a second Binding on the recipe's connection, on another channel, still
// lists the recipe's built-in samples, each once, while the recipe's Binding lists each once, as kept.
func TestARecipesCopiesHideTheSamplesOnTheirBindingAlone(t *testing.T) {
	s := newSession(t, nil)
	useRecipe(t, s, "webhook-github")
	binding := setText(t, s, "binding.yaml")
	other := strings.NewReplacer("name: github-reviews,", "name: other,", "channel: acme/widgets", "channel: acme/gadgets").Replace(binding)
	if other == binding {
		t.Fatal("the recipe's Binding has no name or channel to replace")
	}
	change(t, s, "binding.yaml", binding+"---\n"+other)
	for _, tc := range []struct {
		id     string
		source string
	}{{githubBindingID, SourceKept}, {"Binding/acme-webhooks/other", SourceSample}} {
		st := stateOf(t, s, tc.id, "")
		if len(st.Problems) != 0 {
			t.Fatalf("problems %+v; want both Bindings served", st.Problems)
		}
		for _, name := range []string{"github/pull_request.opened", "github/pull_request.draft", "github/issue_comment.mention"} {
			var sources []string
			for _, e := range st.Open.Events {
				if e.Name == name {
					sources = append(sources, e.Source)
				}
			}
			if !slices.Equal(sources, []string{tc.source}) {
				t.Errorf("%s on %s is listed as %q; want once, as %s", name, tc.id, sources, tc.source)
			}
		}
	}
}

// A trigger moved after a recipe was used takes the recipe's kept copies with it: the comment example names its trigger's new place
// and still holds, and no built-in sample is left to miss.
func TestAMoveTakesARecipesExamplesWithIt(t *testing.T) {
	s := newSession(t, nil)
	useRecipe(t, s, "webhook-github")
	if _, err := moveTrigger(s, t, githubBindingID, 1, 0); err != nil {
		t.Fatal(err)
	}
	if got, opened := keptTrigger(t, s, "github/issue_comment.mention"), keptTrigger(t, s, "github/pull_request.opened"); got != 0 || opened != 1 {
		t.Errorf("after the move the comment names trigger %d and the opened one %d; want 0 and 1", got, opened)
	}
	st := stateOf(t, s, githubBindingID, "")
	if ev := eventOf(t, st, "github/issue_comment.mention"); ev.Source != SourceKept || !ev.Report.Expect.Held ||
		ev.Summary != "a comment that mentions the agent, which trigger 0 matches" {
		t.Errorf("the comment example after the move: %s, %q, %+v", ev.Source, ev.Summary, ev.Report.Expect)
	}
	if st.Counts.EventsMissed != 0 {
		t.Errorf("%d events missed after the move", st.Counts.EventsMissed)
	}
}

// A recipe's first save writes its kept copies under examples/, beside its files; try --examples reads them back from the directory,
// and they hold. The preview of that save, after a trigger moved, warns of nothing: the hidden built-in samples are not checked.
func TestSaveWritesARecipesExamples(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kourier")
	s, err := New(nil, Options{Dir: dir, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	useRecipe(t, s, "webhook-github")
	if _, err := moveTrigger(s, t, githubBindingID, 1, 0); err != nil {
		t.Fatal(err)
	}
	p, err := s.Preview(t.Context(), revisionOf(t, s))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"agentbackend.yaml", "binding.yaml", "chatconnection.yaml", "examples/cases/github/issue_comment.mention.json",
		"examples/cases/github/pull_request.draft.json", "examples/cases/github/pull_request.opened.json", ExamplesIndex}
	if got := previewNames(p); !slices.Equal(got, want) || len(p.Warnings) != 0 {
		t.Fatalf("the preview: %q, warnings %q; want %q and none", got, p.Warnings, want)
	}
	written, err := s.Save(t.Context(), revisionOf(t, s))
	if err != nil || !slices.Equal(written, want) {
		t.Fatalf("Save = %q, %v; want %q", written, err, want)
	}
	kept, err := tryout.Kept(os.DirFS(filepath.Join(dir, ExamplesDir)))
	if err != nil {
		t.Fatal(err)
	}
	report, err := tryout.RunExamples(t.Context(), readSet(t, dir).files, kept)
	if err != nil || len(report.Examples) != 3 {
		t.Fatalf("try --examples of the saved directory: %+v, %v", report, err)
	}
	for _, e := range report.Examples {
		if !e.Held {
			t.Errorf("%s does not hold in the saved directory: %+v", e.Name, e.Report.Expect)
		}
	}
}

// keptOnly is the examples files of a directory that holds kept events and no resource file: mine, and one under a built-in sample's
// name that the person wrote themselves, with an event of their own.
func keptOnly(t *testing.T) []config.File {
	t.Helper()
	body := string(sampleEvent(t, "github/pull_request.opened").Body)
	index := `samples:
  - name: github-reviews/mine
    kind: webhook
    event: mine
    binding: acme-webhooks/github-reviews
    headers: [{name: X-GitHub-Event, value: pull_request, read: true}]
    expect: {outcome: matched, trigger: 0}
  - name: github/pull_request.opened
    kind: webhook
    event: a pull request I kept
    binding: acme-webhooks/github-reviews
    headers: [{name: X-GitHub-Event, value: pull_request, read: true}]
    expect: {outcome: matched, trigger: 0}
`
	return []config.File{
		{Name: ExamplesIndex, Data: []byte(index)},
		{Name: "examples/cases/github-reviews/mine.json", Data: []byte(body)},
		{Name: "examples/cases/github/pull_request.opened.json", Data: []byte(body)},
	}
}

// A recipe used over a directory that holds kept events and no resource file: its copies join them, after them, and a name already
// kept is not copied, its event left as the person kept it. An empty start puts the kept events back as the directory has them.
func TestARecipesExamplesJoinTheKeptEvents(t *testing.T) {
	saved := keptOnly(t)
	s, err := New(nil, Options{Examples: Examples{Files: saved}})
	if err != nil {
		t.Fatal(err)
	}
	useRecipe(t, s, "webhook-github")
	want := []string{"github-reviews/mine", "github/pull_request.opened", "github/pull_request.draft", "github/issue_comment.mention"}
	if got := keptEventNames(s); !slices.Equal(got, want) {
		t.Fatalf("the kept events: %q; want %q", got, want)
	}
	if k, _ := keptOf(s, "github/pull_request.opened"); k.Event != "a pull request I kept" {
		t.Errorf("the event kept under a sample's name was copied over: %q", k.Event)
	}
	files := examplesOf(s)
	if files["examples/cases/github-reviews/mine.json"] != string(saved[1].Data) {
		t.Error("the kept event's file changed")
	}
	if st := stateOf(t, s, githubBindingID, ""); st.Counts.EventsExpected != 4 || st.Counts.EventsMissed != 0 {
		t.Errorf("counts %+v; want 4 expected, none missed", st.Counts)
	}

	if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{EmptySet: true}); err != nil {
		t.Fatal(err)
	}
	if got := keptEventNames(s); !slices.Equal(got, want[:2]) {
		t.Errorf("after an empty start the kept events are %q; want those the directory has, %q", got, want[:2])
	}
	if st := stateOf(t, s, "", ""); st.Dirty {
		t.Error("after an empty start the set is dirty")
	}
}

// manyKept is the examples files of n kept webhook events of the webhook-github recipe's Binding.
func manyKept(t *testing.T, n int) []config.File {
	t.Helper()
	body := sampleEvent(t, "github/pull_request.opened").Body
	var index strings.Builder
	index.WriteString("samples:\n")
	files := []config.File{}
	for i := range n {
		name := fmt.Sprintf("github-reviews/e%d", i)
		fmt.Fprintf(&index, "  - {name: %s, kind: webhook, event: e%d, binding: acme-webhooks/github-reviews, expect: {outcome: matched}}\n", name, i)
		files = append(files, config.File{Name: "examples/cases/" + name + ".json", Data: []byte(body)})
	}
	return append(files, config.File{Name: ExamplesIndex, Data: []byte(index.String())})
}

// A recipe whose copies would take the kept events past their most is refused, and the session is as it was.
func TestARecipeWhoseExamplesWouldNotFitIsRefused(t *testing.T) {
	s, err := New(nil, Options{Examples: Examples{Files: manyKept(t, 62)}}) // with the recipe's three, 65: one past the most
	if err != nil {
		t.Fatal(err)
	}
	before := examplesOf(s)
	_, err = s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "at most 64 kept example events") {
		t.Fatalf("the recipe = %v; want it refused, past the most", err)
	}
	if st := stateOf(t, s, "", ""); st.Revision != 1 || !st.Empty || st.Start != 0 || !reflect.DeepEqual(examplesOf(s), before) {
		t.Errorf("after a refused recipe: revision %d, empty %v, start %d, kept files changed %v", st.Revision, st.Empty, st.Start,
			!reflect.DeepEqual(examplesOf(s), before))
	}
}

// While the kept events of the directory do not read the session holds none, and a recipe keeps no copy: its built-in samples are
// listed with their expectations, as before.
func TestARecipeOverKeptEventsThatDoNotReadCopiesNone(t *testing.T) {
	s, err := New(nil, Options{Examples: Examples{Problems: []tryout.Problem{{Part: tryout.PartExamples, Message: "index.yaml: broken"}}}})
	if err != nil {
		t.Fatal(err)
	}
	useRecipe(t, s, "webhook-github")
	if got := keptEventNames(s); len(got) != 0 || len(examplesOf(s)) != 0 {
		t.Errorf("kept events %q, files %q; want none", got, slices.Sorted(mapKeysOf(examplesOf(s))))
	}
	st := stateOf(t, s, githubBindingID, "")
	if ev := eventOf(t, st, "github/issue_comment.mention"); ev.Source != SourceSample || !ev.Expected || st.Counts.EventsExpected != 3 {
		t.Errorf("the built-in sample: %s, expected %v; counts %+v", ev.Source, ev.Expected, st.Counts)
	}
}

// In a set with no copy, as one saved before recipes kept theirs, Keep what it comes to now on a built-in sample expected for one of
// its Bindings keeps it, under its own name, with what it comes to now: it holds, and is listed once, as kept. A built-in sample that
// is for no Binding of the set is not kept.
func TestRekeepABuiltinSample(t *testing.T) {
	for _, tc := range []struct {
		recipe, binding, name, file string
		miss                        func(t *testing.T, s *Session)
		trigger                     int
	}{
		{"webhook-github", githubBindingID, "github/issue_comment.mention", "examples/cases/github/issue_comment.mention.json",
			func(t *testing.T, s *Session) {
				if _, err := moveTrigger(s, t, githubBindingID, 1, 0); err != nil {
					t.Fatal(err)
				}
			}, 0},
		{"sre-triage", slackBindingID, "alertmanager/firing", "examples/cases/alertmanager/firing.yaml",
			func(t *testing.T, s *Session) {
				files := recipeFiles(t, "sre-triage")
				change(t, s, "binding.yaml", replace(t, files, "binding.yaml", "FIRING", "NEVER-FIRING"))
			}, -1},
	} {
		t.Run(tc.recipe, func(t *testing.T) {
			s := newSession(t, recipeFiles(t, tc.recipe))
			tc.miss(t, s)
			st := stateOf(t, s, tc.binding, "")
			if ev := eventOf(t, st, tc.name); ev.Source != SourceSample || ev.Report.Expect == nil || ev.Report.Expect.Held {
				t.Fatalf("the built-in sample before: %s, %+v; want a miss", ev.Source, ev.Report.Expect)
			}
			if _, err := s.Apply(t.Context(), st.Revision, Change{Rekeep: &Rekeep{Name: tc.name}}); err != nil {
				t.Fatal(err)
			}
			if got := keptEventNames(s); !slices.Equal(got, []string{tc.name}) {
				t.Fatalf("the kept events: %q; want %s", got, tc.name)
			}
			if _, ok := examplesOf(s)[tc.file]; !ok {
				t.Errorf("no file %s among %q", tc.file, slices.Sorted(mapKeysOf(examplesOf(s))))
			}
			if got := keptTrigger(t, s, tc.name); got != tc.trigger {
				t.Errorf("kept with trigger %d; want %d", got, tc.trigger)
			}
			st = stateOf(t, s, tc.binding, "")
			n := 0
			for _, e := range st.Open.Events {
				if e.Name == tc.name {
					n++
				}
			}
			if ev := eventOf(t, st, tc.name); n != 1 || ev.Source != SourceKept || !ev.Report.Expect.Held {
				t.Errorf("after Keep what it comes to now: listed %d times, %s, %+v; want once, kept, held", n, ev.Source, ev.Report.Expect)
			}
		})
	}

	s := newSession(t, recipeFiles(t, "webhook-github"))
	for _, name := range []string{"alertmanager/firing", "github/nope"} {
		if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Rekeep: &Rekeep{Name: name}}); !errors.Is(err, ErrRefused) ||
			!strings.Contains(err.Error(), "there is no kept example event "+strconv.Quote(name)) {
			t.Errorf("Keep what it comes to now of %s: %v", name, err)
		}
	}
}

// A built-in sample is not kept by Keep what it comes to now while the set holds as many kept events as it may.
func TestRekeepABuiltinSampleAtMostMaxKept(t *testing.T) {
	s, err := New(recipeFiles(t, "webhook-github"), Options{Examples: Examples{Files: manyKept(t, samples.MaxKept)}})
	if err != nil {
		t.Fatal(err)
	}
	before := examplesOf(s)
	_, err = s.Apply(t.Context(), 1, Change{Rekeep: &Rekeep{Name: "github/issue_comment.mention"}})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "at most 64 kept example events") || !reflect.DeepEqual(examplesOf(s), before) {
		t.Errorf("Keep what it comes to now past the most: %v, files changed %v", err, !reflect.DeepEqual(examplesOf(s), before))
	}
}

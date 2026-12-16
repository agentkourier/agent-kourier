package authoring

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/examples/recipes"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// textOf returns the text of the file name in st.
func textOf(t *testing.T, st *State, name string) string {
	t.Helper()
	for _, f := range st.Files {
		if f.Name == name {
			return f.Text
		}
	}
	t.Fatalf("no file %s in %+v", name, st.Files)
	return ""
}

// A change against an older revision is ErrStale and changes nothing; each change advances the revision.
func TestApplyRefusesAStaleRevision(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	before := stateOf(t, s, "", "")
	rev, err := s.Apply(t.Context(), 1, Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: "# one\n"}})
	if err != nil || rev != 2 {
		t.Fatalf("Apply at revision 1 = %d, %v", rev, err)
	}
	if _, err := s.Apply(t.Context(), 1, Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: "# two\n"}}); !errors.Is(err, ErrStale) {
		t.Errorf("Apply at revision 1 again = %v; want ErrStale", err)
	}
	st := stateOf(t, s, "", "")
	if st.Revision != 2 || textOf(t, st, "binding.yaml") != "# one\n" {
		t.Errorf("revision %d, binding.yaml %q; want the first change only", st.Revision, textOf(t, st, "binding.yaml"))
	}
	if textOf(t, before, "binding.yaml") == "# one\n" {
		t.Error("a State given before the change sees it")
	}
}

// A recipe makes its files the set, none of them on disk. While the directory holds no file the session read or saved, another recipe,
// or an empty start, takes the set's place whole, in one revision, and the start of the set is counted.
func TestUseRecipe(t *testing.T) {
	s := newSession(t, nil)
	st := stateOf(t, s, "", "")
	if !st.Empty || st.Dirty || len(st.Objects) != 0 || len(st.Problems) != 0 || st.Blocked || len(st.Recipes) != len(recipes.All()) ||
		!st.Replaceable || st.Recipe != "" || st.Start != 0 {
		t.Fatalf("an empty set: %+v", st)
	}
	if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "nope"}); !errors.Is(err, ErrRefused) {
		t.Errorf("UseRecipe of no recipe = %v; want ErrRefused", err)
	}
	if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
		t.Fatal(err)
	}
	st = stateOf(t, s, githubBindingID, "")
	if st.Empty || !st.Dirty || len(st.Files) != 3 || st.Counts.EventsExpected != 3 || st.Counts.EventsMissed != 0 {
		t.Errorf("after UseRecipe: %+v", st)
	}
	if !st.Replaceable || len(st.Recipes) != len(recipes.All()) || st.Recipe != "webhook-github" || st.Start != 1 {
		t.Errorf("a recipe nobody edited: replaceable %v, %d recipes, recipe %q, start %d; want true, %d, webhook-github, 1",
			st.Replaceable, len(st.Recipes), st.Recipe, st.Start, len(recipes.All()))
	}
	for _, f := range st.Files {
		if !f.Changed {
			t.Errorf("file %s of a recipe is not changed: the directory does not have it", f.Name)
		}
	}

	rev := change(t, s, "binding.yaml", textOf(t, st, "binding.yaml")+"# edited\n")
	if st := stateOf(t, s, "", ""); st.Recipe != "" || !st.Replaceable || st.Start != 1 {
		t.Errorf("an edited recipe: recipe %q, replaceable %v, start %d; want none, true, 1", st.Recipe, st.Replaceable, st.Start)
	}
	rev, err := s.Apply(t.Context(), rev, Change{UseRecipe: "sre-triage"})
	if err != nil {
		t.Fatalf("UseRecipe on a set the directory does not hold: %v", err)
	}
	st = stateOf(t, s, "", "")
	if st.Revision != rev || rev != 4 || st.Recipe != "sre-triage" || st.Start != 2 || !slices.EqualFunc(st.Files, recipeFiles(t, "sre-triage"),
		func(a FileState, b config.File) bool { return a.Name == b.Name && a.Text == string(b.Data) }) {
		t.Errorf("after a second recipe, revision %d (want 4), recipe %q, start %d: %+v", st.Revision, st.Recipe, st.Start, st.Files)
	}
}

// An empty start takes the set's place as a recipe does: the set has no file after it, in one revision.
func TestEmptySet(t *testing.T) {
	s := newSession(t, nil)
	if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(t.Context(), 2, Change{EmptySet: true, UseRecipe: "sre-triage"}); !errors.Is(err, ErrRefused) {
		t.Errorf("an empty start beside a recipe = %v; want ErrRefused", err)
	}
	rev, err := s.Apply(t.Context(), 2, Change{EmptySet: true})
	if err != nil {
		t.Fatal(err)
	}
	st := stateOf(t, s, "", "")
	if rev != 3 || st.Revision != 3 || !st.Empty || len(st.Files) != 0 || len(st.Objects) != 0 || st.Dirty || st.Start != 2 ||
		!st.Replaceable || len(st.Recipes) != len(recipes.All()) || st.Recipe != "" {
		t.Errorf("after an empty start, revision %d: %+v", rev, st)
	}
}

// The start of a set counts only the changes that take its place: an edit, an add and a refused change leave it as it was.
func TestStartCountsOnlyReplacements(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	rev := change(t, s, "binding.yaml", "# one\n")
	if _, err := s.Apply(t.Context(), rev, Change{Add: &Add{Kind: kindAgentBackend, Variant: "a2a", Name: "other", Namespace: "acme-webhooks"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(t.Context(), rev+1, Change{UseRecipe: "sre-triage"}); !errors.Is(err, ErrRefused) {
		t.Errorf("a recipe over a set read from the directory = %v; want ErrRefused", err)
	}
	if st := stateOf(t, s, "", ""); st.Start != 0 || st.Revision != rev+1 {
		t.Errorf("start %d at revision %d; want 0 at %d", st.Start, st.Revision, rev+1)
	}
}

// Current gives where the set is with no check: the revision each change advances, and the start each replacement counts, as the
// next State gives them.
func TestCurrent(t *testing.T) {
	s := newSession(t, nil)
	if rev, start := s.Current(); rev != 1 || start != 0 {
		t.Fatalf("a new session: revision %d, start %d; want 1, 0", rev, start)
	}
	if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
		t.Fatal(err)
	}
	change(t, s, "binding.yaml", "# one\n")
	if _, err := s.Apply(t.Context(), 1, Change{EmptySet: true}); !errors.Is(err, ErrStale) {
		t.Fatalf("a stale empty start = %v; want ErrStale", err)
	}
	rev, start := s.Current()
	if st := stateOf(t, s, "", ""); rev != 3 || start != 1 || st.Revision != rev || st.Start != start {
		t.Errorf("after a recipe and an edit: revision %d, start %d; want 3, 1, as the State's %d, %d", rev, start, st.Revision, st.Start)
	}
}

// A change that is not exactly one change, or replaces a file the set does not have, is refused.
func TestApplyRefusesAChangeItCannotMake(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	for name, c := range map[string]Change{
		"none":          {},
		"two":           {ReplaceFile: &ReplaceFile{Name: "binding.yaml"}, UseRecipe: "webhook-github"},
		"no such file":  {ReplaceFile: &ReplaceFile{Name: "other.yaml", Text: "# x\n"}},
		"cancelled ctx": {ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: "# x\n"}},
	} {
		ctx := t.Context()
		want := ErrRefused
		if name == "cancelled ctx" {
			c2, cancel := context.WithCancel(ctx)
			cancel()
			ctx, want = c2, context.Canceled
		}
		if _, err := s.Apply(ctx, 1, c); !errors.Is(err, want) {
			t.Errorf("%s: Apply = %v; want %v", name, err, want)
		}
	}
	if st := stateOf(t, s, "", ""); st.Revision != 1 || st.Dirty {
		t.Errorf("a refused change changed the set: revision %d, dirty %v", st.Revision, st.Dirty)
	}
}

// A set past the engine's bounds on config files is refused, by New and by a change, with the engine's own constants.
func TestTheEngineBoundsTheSet(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	s := newSession(t, files)
	room := tryout.MaxConfigBytes
	for _, f := range files {
		room -= len(f.Data)
	}
	room += len(files[0].Data) // the file replaced
	fits := "#" + strings.Repeat("x", room-2) + "\n"
	rev, err := s.Apply(t.Context(), 1, Change{ReplaceFile: &ReplaceFile{Name: files[0].Name, Text: fits}})
	if err != nil {
		t.Fatalf("a set of tryout.MaxConfigBytes is refused: %v", err)
	}
	_, err = s.Apply(t.Context(), rev, Change{ReplaceFile: &ReplaceFile{Name: files[0].Name, Text: fits + "x"}})
	if !errors.Is(err, ErrRefused) {
		t.Errorf("a set one byte past tryout.MaxConfigBytes: %v; want ErrRefused", err)
	}
	if st := stateOf(t, s, "", ""); st.Revision != rev || len(textOf(t, st, files[0].Name)) != len(fits) {
		t.Error("a refused change changed the set")
	}

	many := make([]config.File, tryout.MaxConfigFiles+1)
	for i := range many {
		many[i] = config.File{Name: fmt.Sprintf("f%03d.yaml", i)}
	}
	if _, err := New(many[:tryout.MaxConfigFiles], Options{}); err != nil {
		t.Errorf("New of tryout.MaxConfigFiles files: %v", err)
	}
	if _, err := New(many, Options{}); !errors.Is(err, ErrRefused) {
		t.Errorf("New of one file past tryout.MaxConfigFiles: %v; want ErrRefused", err)
	}
	if _, err := New([]config.File{{Name: "a.yaml"}, {Name: "a.yaml"}}, Options{}); !errors.Is(err, ErrRefused) {
		t.Errorf("New of a name given twice: %v; want ErrRefused", err)
	}
}

// New keeps its own copy of the files, sorted by name, and the hash of each as read: a file is changed once its text differs.
func TestNewKeepsTheFilesAsRead(t *testing.T) {
	files := []config.File{{Name: "b.yaml", Data: []byte("# b\n")}, {Name: "a.yaml", Data: []byte("# a\n")}}
	s, err := New(files, Options{Agent: &AgentOptions{URL: "http://127.0.0.1:8080", Secrets: noSecrets{}}})
	if err != nil {
		t.Fatal(err)
	}
	files[0].Data[2] = 'x'
	st := stateOf(t, s, "", "")
	if st.Files[0].Name != "a.yaml" || st.Files[1].Text != "# b\n" || st.Dirty || !st.AgentCheck {
		t.Errorf("files %+v, dirty %v, agent check %v", st.Files, st.Dirty, st.AgentCheck)
	}
	if _, err := s.Apply(t.Context(), 1, Change{ReplaceFile: &ReplaceFile{Name: "a.yaml", Text: "# a\n"}}); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "", ""); st.Dirty {
		t.Error("a file given back its own text is changed")
	}
	if _, err := s.Apply(t.Context(), 2, Change{ReplaceFile: &ReplaceFile{Name: "a.yaml", Text: "# A\n"}}); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, "", ""); !st.Dirty || !st.Files[0].Changed || st.Files[1].Changed {
		t.Errorf("files %+v after a change of a.yaml", st.Files)
	}
}

// waitFor waits until cond holds, and fails the test after a while.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// inFlightNow is the session's check in flight.
func (s *Session) inFlightNow() *inFlight {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.check
}

// A newer check cancels the one in flight with ErrSuperseded, and waits for it to stop: one check runs at a time. The older one
// returns no state, and the newer one a whole one.
func TestANewerCheckCancelsTheOlder(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	first, done := s.begin(t.Context()) // a check in flight that has not stopped
	held := s.inFlightNow()

	type answer struct {
		st  *State
		err error
	}
	older, newer := make(chan answer, 1), make(chan answer, 1)
	go func() {
		st, err := s.State(t.Context(), githubBindingID, "")
		older <- answer{st, err}
	}()
	waitFor(t, "the older check is in flight", func() bool { return s.inFlightNow() != held })
	if !errors.Is(context.Cause(first), ErrSuperseded) {
		t.Errorf("the first check's cause = %v; want ErrSuperseded", context.Cause(first))
	}
	olderCheck := s.inFlightNow()
	go func() {
		st, err := s.State(t.Context(), githubBindingID, "")
		newer <- answer{st, err}
	}()
	waitFor(t, "the newer check is in flight", func() bool { return s.inFlightNow() != olderCheck })
	select {
	case a := <-older:
		t.Fatalf("the older check ran while the first was in flight: %+v", a)
	case a := <-newer:
		t.Fatalf("the newer check ran while the first was in flight: %+v", a)
	case <-time.After(20 * time.Millisecond):
	}

	done() // the first stops
	if a := <-older; !errors.Is(a.err, ErrSuperseded) || a.st != nil {
		t.Errorf("the older check = %+v, %v; want ErrSuperseded and no state", a.st, a.err)
	}
	a := <-newer
	if a.err != nil || a.st.Counts.EventsExpected != 3 || len(a.st.Open.Events) == 0 {
		t.Errorf("the newer check = %+v, %v; want a whole state", a.st, a.err)
	}
	if s.inFlightNow() != nil {
		t.Error("a check is left in flight")
	}
}

// A check whose context is cancelled returns the context's error.
func TestACancelledCheck(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if st, err := s.State(ctx, githubBindingID, ""); !errors.Is(err, context.Canceled) || st != nil {
		t.Errorf("State of a cancelled context = %+v, %v", st, err)
	}
}

// Changes and checks from many goroutines at once: each change is whole, and each state is of one revision, with that revision's
// text. Run with -race.
func TestConcurrentChangesAndChecks(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	s := newSession(t, files)
	base := replace(t, files, "binding.yaml", "x", "x")
	marked := func(rev int64) string { return fmt.Sprintf("# revision %d\n", rev) }
	// holdsItsRevision says st's binding.yaml is the text the change to its revision wrote, or the recipe's at revision 1.
	holdsItsRevision := func(st *State) bool {
		for _, f := range st.Files {
			if f.Name == "binding.yaml" {
				return st.Revision == 1 && f.Text == base || f.Text == marked(st.Revision)+base
			}
		}
		return false
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 10 {
				st, err := s.State(t.Context(), githubBindingID, "")
				if err != nil {
					if !errors.Is(err, ErrSuperseded) {
						t.Errorf("State: %v", err)
					}
					continue
				}
				if !holdsItsRevision(st) {
					t.Errorf("the state of revision %d holds another revision's text", st.Revision)
				}
				change := Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: marked(st.Revision+1) + base}}
				if _, err := s.Apply(t.Context(), st.Revision, change); err != nil && !errors.Is(err, ErrStale) {
					t.Errorf("Apply: %v", err)
				}
			}
		})
	}
	wg.Wait()
	st := stateOf(t, s, githubBindingID, "")
	if st.Revision < 2 || !holdsItsRevision(st) || st.Counts.EventsMissed != 0 || st.Blocked {
		t.Errorf("the last state: revision %d, counts %+v, blocked %v", st.Revision, st.Counts, st.Blocked)
	}
}

// A check that a newer one replaced gives no state, even when it had finished: its answer is dropped.
func TestASupersededCheckGivesNoState(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	whole := &State{Revision: 1}
	if st, err := answer(ctx, whole, nil); st != whole || err != nil {
		t.Errorf("answer of a check in flight = %v, %v; want its state", st, err)
	}
	cancel(ErrSuperseded)
	if st, err := answer(ctx, whole, nil); st != nil || !errors.Is(err, ErrSuperseded) {
		t.Errorf("answer of a finished check that a newer one replaced = %v, %v; want ErrSuperseded", st, err)
	}
	if st, err := answer(ctx, nil, context.Canceled); st != nil || !errors.Is(err, ErrSuperseded) {
		t.Errorf("answer of a failed check that a newer one replaced = %v, %v; want ErrSuperseded", st, err)
	}
}

// A State whose context is already done fails at once, and leaves the check in flight alone.
func TestACancelledCheckLeavesTheOneInFlight(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	inFlight, done := s.begin(t.Context())
	defer done()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := s.State(ctx, githubBindingID, "")
		answered <- err
	}()
	select {
	case err := <-answered:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("State = %v; want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("State with a cancelled context waits for the check in flight")
	}
	if inFlight.Err() != nil {
		t.Errorf("the check in flight was cancelled: %v", context.Cause(inFlight))
	}
}

// editOf is the change that makes e in the Binding id.
func editOf(id string, e Edit) Change {
	return Change{Edit: &EditChange{Object: id, Edit: e}}
}

// missedOf returns, for each trigger of f, the rules, extract entries and senders marked missed, as "<path>" or "<path>.from".
func missedOf(f *Form) [][]string {
	out := make([][]string, len(f.Triggers.Items))
	for i, t := range f.Triggers.Items {
		for _, r := range slices.Concat(t.Match.Rules, t.Exclude.Rules) {
			if r.Missed {
				out[i] = append(out[i], r.Path)
			}
		}
		for _, e := range t.Extract.Entries {
			if e.Missed {
				out[i] = append(out[i], e.Path)
			}
		}
		if t.From.Missed {
			out[i] = append(out[i], t.From.Path)
		}
	}
	return out
}

// An edit through the session changes the Binding's file in place and the verdict of a sample: webhook-github's first trigger made to
// want another action, its own sample misses. Beside the rules the form shows the chosen sample's values, and marks, for each trigger,
// the one rule the report names: no other.
func TestAnEditChangesAVerdict(t *testing.T) {
	const opened, action = "github/pull_request.opened", "spec.chat.triggers[0].match.action"
	files := recipeFiles(t, "webhook-github")
	s := newSession(t, files)
	f := formOf(t, stateOf(t, s, githubBindingID, opened))
	rule := f.Triggers.Items[0].Match.Rules[1]
	if rule.Path != action || rule.Value == nil || *rule.Value != "opened" || rule.Missed {
		t.Fatalf("the action rule before the edit: %+v; want the sample's value and no miss", rule)
	}
	if m := missedOf(f); slices.ContainsFunc(m, func(p []string) bool { return len(p) > 0 }) {
		t.Errorf("a sample that matches marks %q", m)
	}
	// the draft sample: trigger 0's exclude turns it away, and trigger 1's match does not take it
	draft := missedOf(formOf(t, stateOf(t, s, githubBindingID, "github/pull_request.draft")))
	if len(draft) != 2 || !slices.Equal(draft[0], []string{"spec.chat.triggers[0].exclude.draft"}) ||
		!slices.Equal(draft[1], []string{"spec.chat.triggers[1].match.action"}) {
		t.Errorf("the draft sample marks %q; want trigger 0's exclude of draft and trigger 1's match of action", draft)
	}

	// Document is the session's to set: the edit names the object.
	rev, err := s.Apply(t.Context(), 1, editOf(githubBindingID, Edit{Op: SetScalar, Document: 9, Path: action, Value: Quoted("^closed$")}))
	if err != nil || rev != 2 {
		t.Fatalf("Apply = %d, %v", rev, err)
	}
	st := stateOf(t, s, githubBindingID, opened)
	want := replace(t, files, "binding.yaml", "action: '^(opened|reopened|synchronize|ready_for_review)$'", "action: '^closed$'")
	if textOf(t, st, "binding.yaml") != want {
		t.Errorf("the file after the edit:\n%s\nwant only the action's pattern changed", textOf(t, st, "binding.yaml"))
	}
	report := eventOf(t, st, opened).Report
	// the draft sample, which the exclude turned away, now misses at the match before it: two of three miss
	if report.Outcome.Word != "unmatched" || report.Expect.Held || st.Counts.EventsMissed != 2 {
		t.Errorf("the sample after the edit: %+v, counts %+v; want it to miss", report.Outcome, st.Counts)
	}
	f = formOf(t, st)
	got := missedOf(f)
	for i := range f.Triggers.Items {
		var named []string
		for _, m := range report.Verdict.Why {
			if m.Trigger == i {
				named = append(named, fmt.Sprintf("%s.%s.%s", f.Triggers.Items[i].Path, m.Step, m.Detail))
			}
		}
		if len(named) != 1 || !slices.Equal(got[i], named) {
			t.Errorf("trigger %d: marked %q; the report names %q", i, got[i], named)
		}
	}
	if got[0][0] != action || f.Triggers.Items[0].Match.Rules[1].Pattern != "^closed$" {
		t.Errorf("the miss of trigger 0 is %q; want %s", got[0], action)
	}
}

// A miss at an extract entry marks that entry, with the message's value beside it, and one at a sender marks the trigger's from. The
// engine names a sender only for a sender of the trigger's ID and another kind, which no valid Binding has (bot is the one kind), so
// that miss is given to the form as the report would give it.
func TestAMissAtAnExtractOrASender(t *testing.T) {
	const id, failed = "Binding/agent-kourier/ci-failures", "ci/pipeline.failed"
	s := newSession(t, recipeFiles(t, "custom-bot-trigger"))
	f := formOf(t, stateOf(t, s, id, failed))
	f.mark(&tryout.Report{Verdict: &tryout.VerdictReport{Why: []tryout.Miss{{Trigger: 0, Step: "sender", Detail: "kind"}}}})
	if m := missedOf(f); len(m) != 1 || !slices.Equal(m[0], []string{"spec.chat.triggers[0].from"}) {
		t.Errorf("a miss at the sender marks %q; want the sender alone", m)
	}

	const pipeline = "spec.chat.triggers[0].extract.pipeline"
	if _, err := s.Apply(t.Context(), 1, editOf(id, Edit{Op: SetScalar, Path: pipeline + ".regex", Value: Quoted("(?P<pipeline>never)")})); err != nil {
		t.Fatal(err)
	}
	f = formOf(t, stateOf(t, s, id, failed))
	if m := missedOf(f); len(m) != 1 || !slices.Equal(m[0], []string{pipeline}) {
		t.Errorf("an extract that does not match marks %q; want the entry alone", m)
	}
	e := f.Triggers.Items[0].Extract.Entries[slices.IndexFunc(f.Triggers.Items[0].Extract.Entries, func(e ExtractEntry) bool { return e.Name == "pipeline" })]
	title := f.Triggers.Items[0].Match.Rules[0]
	if e.Value == nil || title.Field != "title" || title.Value == nil || *e.Value != *title.Value || !strings.HasPrefix(*e.Value, "Pipeline FAILED") {
		t.Errorf("the entry's value %v, the title rule's %+v; want the message's title beside both", e.Value, title)
	}
}

// An edit that cannot be made in place, or does not fit the document or the set, is refused with its own error, and leaves the
// revision, the files and the State as they were. An edit is one change: with another beside it, it is refused.
func TestARefusedEditChangesNothing(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	before := asJSON(t, stateOf(t, s, githubBindingID, "github/pull_request.opened"))
	for _, tc := range []struct {
		name string
		c    Change
		want error
	}{
		{"the first entry on a dash line", editOf(githubBindingID, Edit{Op: RemoveEntry, Path: "spec.chat.triggers[0].type"}), ErrNotLocal},
		{"a path the document does not have", editOf(githubBindingID, Edit{Op: SetScalar, Path: "spec.chat.nope", Value: "x"}), ErrBadEdit},
		{"a key that is there", editOf(githubBindingID, Edit{Op: AddEntry, Path: "spec.chat.triggers[0].match", Key: "event", Value: "x"}), ErrBadEdit},
		{"a value an edit does not write", editOf(githubBindingID, Edit{Op: SetScalar, Path: "spec.chat.channel", Value: 1.5}), ErrBadEdit},
		{"an object the set does not have", editOf("Binding/acme-webhooks/nope", Edit{Op: SetScalar, Path: "spec.chat.channel", Value: "x"}), ErrBadEdit},
		{"an object that is not a Binding", editOf(githubConnection, Edit{Op: SetScalar, Path: "spec.platform", Value: "slack"}), ErrBadEdit},
		{"an edit beside another change", Change{UseRecipe: "webhook-github", Edit: &EditChange{Object: githubBindingID}}, ErrRefused},
	} {
		_, err := s.Apply(t.Context(), 1, tc.c)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v; want %v", tc.name, err, tc.want)
		}
		for _, other := range []error{ErrNotLocal, ErrBadEdit, ErrRefused, ErrStale} {
			if !errors.Is(other, tc.want) && errors.Is(err, other) {
				t.Errorf("%s: %v is also %v", tc.name, err, other)
			}
		}
		if after := asJSON(t, stateOf(t, s, githubBindingID, "github/pull_request.opened")); after != before {
			t.Errorf("%s: the State changed", tc.name)
		}
	}
	if _, err := s.Apply(t.Context(), 0, editOf(githubBindingID, Edit{Op: SetScalar, Path: "spec.chat.channel", Value: "x"})); !errors.Is(err, ErrStale) {
		t.Errorf("an edit against an old revision: %v; want ErrStale", err)
	}
}

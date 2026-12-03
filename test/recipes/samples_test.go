package recipes_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// samplesByRecipe gives each built-in sample, as the input of a run, to the recipe it names, by the recipe's directory
// name, in the order of all. A sample whose recipe is not one of recipes, the recipe directories, is an error: it would
// never be run.
func samplesByRecipe(all []tryout.BuiltinSample, recipes []string) (map[string][]tryout.Input, error) {
	names := make([]string, len(recipes))
	for i, dir := range recipes {
		names[i] = filepath.Base(dir)
	}
	out := map[string][]tryout.Input{}
	var errs []error
	for _, s := range all {
		if !slices.Contains(names, s.Recipe) {
			errs = append(errs, fmt.Errorf("sample %s names recipe %s, which is not under %s", s.Name, s.Recipe, recipesDir))
			continue
		}
		out[s.Recipe] = append(out[s.Recipe], s.Input())
	}
	return out, errors.Join(errs...)
}

// checkSamples tries each of inputs, the recipe's samples, against the recipe at dir with tryout.Run, the engine of
// agent-kourier try, over the files of the recipe's kourier/ directory. It reports each sample whose expect does not hold,
// naming the sample and how it differs, and each the engine refuses. It also reports each botMessage and webhookEvent
// trigger of a Binding of set, the recipe's loaded kourier/ directory, that no sample expects to match (matched:<index>):
// the coverage is per trigger, and a sample that expects closed or refused shows no turn of its trigger, so it covers none.
// A Binding whose ChatConnection is on a platform try takes no input for (teams) is exempt, and logf says so. ran says a
// sample was tried. set is only read.
func checkSamples(ctx context.Context, dir string, set *config.Set, inputs []tryout.Input, logf func(format string, args ...any)) (ran bool, err error) {
	type triggerOf struct {
		binding string
		index   int
	}
	covered := map[triggerOf]bool{}
	var errs []error
	if len(inputs) > 0 {
		files, err := kourierFiles(filepath.Join(dir, "kourier"))
		if err != nil {
			return false, fmt.Errorf("%s: samples not run: %w", dir, err)
		}
		for _, in := range inputs {
			r, err := tryout.Run(ctx, tryout.RunRequest{Config: files, Input: in})
			var inputErr *tryout.InputError
			switch {
			case errors.As(err, &inputErr):
				for _, p := range inputErr.Problems {
					errs = append(errs, fmt.Errorf("%s: sample %s: %s", dir, in.Source, p))
				}
				continue
			case err != nil:
				errs = append(errs, fmt.Errorf("%s: sample %s: %w", dir, in.Source, err))
				continue
			case r.Expect == nil:
				errs = append(errs, fmt.Errorf("%s: sample %s (Binding %s): it has no expect", dir, in.Source, r.Binding))
				continue
			case !r.Expect.Held:
				errs = append(errs, fmt.Errorf("%s: sample %s (Binding %s): %s", dir, in.Source, r.Binding, mismatchOf(r)))
			}
			// A sample whose expect does not hold still covers the trigger it expects: its mismatch is the problem to fix.
			if w := r.Expect.Want; w.Outcome == string(samples.OutcomeMatched) && w.Trigger != nil {
				covered[triggerOf{r.Binding, *w.Trigger}] = true
			}
		}
	}
	for _, b := range set.Bindings {
		name := v1alpha1.NamespacedName(b.Namespace, b.Name)
		platform, known := connectionPlatform(set, b)
		exempt := known && platform != v1alpha1.PlatformSlack && platform != v1alpha1.PlatformWebhook
		for i, tr := range b.Spec.Chat.Triggers {
			switch {
			case tr.Type != v1alpha1.TriggerBotMessage && tr.Type != v1alpha1.TriggerWebhookEvent, covered[triggerOf{name, i}]:
			case exempt:
				logf("%s: Binding %s: trigger %d (%s) needs no sample: its ChatConnection is on platform %s, which agent-kourier try takes no input for",
					dir, name, i, tr.Type, platform)
			default:
				errs = append(errs, fmt.Errorf("%s: Binding %s: trigger %d (%s) has no sample that expects matched:%d; add one to internal/samples",
					dir, name, i, tr.Type, i))
			}
		}
	}
	return len(inputs) > 0, errors.Join(errs...)
}

// mismatchOf says how the run of r differs from its expect: the expect's mismatches, then where each trigger turned the input
// away, if it was turned away.
func mismatchOf(r *tryout.Report) string {
	diffs := slices.Clone(r.Expect.Mismatches)
	if r.Verdict != nil && len(r.Verdict.Why) > 0 {
		why := make([]string, len(r.Verdict.Why))
		for i, m := range r.Verdict.Why {
			why[i] = fmt.Sprintf("trigger %d: %s %s", m.Trigger, m.Step, m.Detail)
		}
		diffs = append(diffs, "why: "+strings.Join(why, ", "))
	}
	return strings.Join(diffs, "; ")
}

// connectionPlatform is the platform of the ChatConnection b names, and whether set has it.
func connectionPlatform(set *config.Set, b v1alpha1.Binding) (string, bool) {
	ref := b.Spec.Chat.ConnectionRef
	ns := cmp.Or(ref.Namespace, b.Namespace)
	i := slices.IndexFunc(set.ChatConnections, func(c v1alpha1.ChatConnection) bool { return c.Namespace == ns && c.Name == ref.Name })
	if i < 0 {
		return "", false
	}
	return set.ChatConnections[i].Spec.Platform, true
}

// kourierFiles reads the files directly inside dir, a recipe's kourier/ directory, as the config tryout.Run takes: what the
// broker would load from the directory, which Run picks from them as config.Load does.
func kourierFiles(dir string) ([]config.File, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	var files []config.File
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", dir, err)
		}
		files = append(files, config.File{Name: e.Name(), Data: data})
	}
	return files, nil
}

// fixtureEvent is an event of the webhook fixtures' connection, for their Binding recipe/events: pull request 7 of
// acme/widgets, of the event and title given, with the expect given.
func fixtureEvent(name, event, title string, expect samples.Expect) tryout.Input {
	body := fmt.Sprintf(`{"repo":"acme/widgets","sender":"sam","number":7,"title":%q}`, title)
	return tryout.Input{Source: name, Body: []byte(body), Binding: "recipe/events", Expect: &expect,
		Headers: []samples.Header{{Name: "X-Event", Value: event}, {Name: "X-Delivery", Value: "delivery-1"}}}
}

// matchedBy is the expect of an input that trigger takes, with the fields given (unchecked when nil).
func matchedBy(trigger int, fields map[string]string) samples.Expect {
	return samples.Expect{Outcome: samples.OutcomeMatched, Trigger: &trigger, Fields: fields}
}

// firingAlert is a message case for the Binding recipe/alerts of the trigger-evals fixtures, which its trigger 1 takes.
var firingAlert = tryout.Input{Source: "fixture/firing", Case: []byte(`
binding: recipe/alerts
message:
  bot: B0REPLACEME
  title: 'FIRING (1) - KubePodCrashLooping'
  link: 'https://alertmanager.example.com/#/alerts?receiver=slack-critical'
  fallback: '[FIRING:1] KubePodCrashLooping shop (checkout-7d9f8b6c5-x2x4k critical) | https://alertmanager.example.com/#/alerts?receiver=slack-critical'
expect:
  outcome: matched
  trigger: 1
  fields: {state: FIRING, alertname: KubePodCrashLooping, key: KubePodCrashLooping shop}
`)}

// resolvedAlert is firingAlert's alert resolved: trigger 1 takes it and closes on it, so no turn starts.
var resolvedAlert = tryout.Input{Source: "fixture/resolved", Case: []byte(`
binding: recipe/alerts
message:
  bot: B0REPLACEME
  title: 'RESOLVED - KubePodCrashLooping'
  link: 'https://alertmanager.example.com/#/alerts?receiver=slack-critical'
  fallback: '[RESOLVED] KubePodCrashLooping shop (checkout-7d9f8b6c5-x2x4k critical) | https://alertmanager.example.com/#/alerts?receiver=slack-critical'
expect:
  outcome: closed
  trigger: 1
  fields: {state: RESOLVED, alertname: KubePodCrashLooping, key: KubePodCrashLooping shop}
`)}

// TestCheckSamples runs the sample check on fixtures: recipes whose samples pass and cover every trigger, a recipe with a
// trigger no sample covers, and samples whose expect does not hold, each reported with the sample and how it differs.
func TestCheckSamples(t *testing.T) {
	opened := fixtureEvent("fixture/opened", "opened", "Retry posts", matchedBy(0, map[string]string{"event": "opened", "number": "7", "title": "Retry posts"}))
	commented := fixtureEvent("fixture/commented", "commented", "Retry posts", matchedBy(1, nil))
	tests := []struct {
		name    string
		fixture string
		samples []tryout.Input
		want    []string // substrings of the error; none means the check must pass
		wantNot []string // substrings the error must not have
		wantRan bool
	}{
		{name: "every trigger covered", fixture: "webhook-no-sample", samples: []tryout.Input{opened, commented}, wantRan: true},
		{name: "a message case covers its trigger", fixture: "evals-pass", samples: []tryout.Input{firingAlert}, wantRan: true},
		{name: "a close beside its fire", fixture: "evals-pass", samples: []tryout.Input{firingAlert, resolvedAlert}, wantRan: true},
		{
			name: "a close holds and covers no trigger", fixture: "evals-pass", samples: []tryout.Input{resolvedAlert}, wantRan: true,
			want:    []string{"evals-pass: Binding recipe/alerts: trigger 1 (botMessage) has no sample that expects matched:1"},
			wantNot: []string{"fixture/resolved"},
		},
		{
			name: "one trigger not covered", fixture: "webhook-no-sample", samples: []tryout.Input{opened}, wantRan: true,
			want:    []string{"webhook-no-sample: Binding recipe/events: trigger 1 (webhookEvent) has no sample that expects matched:1"},
			wantNot: []string{"trigger 0 (webhookEvent)"},
		},
		{
			name: "no sample at all", fixture: "webhook-no-sample",
			want: []string{"trigger 0 (webhookEvent) has no sample", "trigger 1 (webhookEvent) has no sample"},
		},
		{
			name: "a botMessage trigger not covered", fixture: "evals-pass", wantRan: true, // the evals ran
			want: []string{"evals-pass: Binding recipe/alerts: trigger 1 (botMessage) has no sample that expects matched:1"},
		},
		{
			name: "expects that do not hold", fixture: "sample-mismatch", wantRan: true,
			samples: []tryout.Input{
				opened,
				fixtureEvent("fixture/wip", "opened", "WIP retry posts", matchedBy(0, nil)),
				fixtureEvent("fixture/fields", "opened", "Retry posts", matchedBy(0, map[string]string{"event": "opened", "number": "8", "title": "Retry posts"})),
				fixtureEvent("fixture/trigger", "opened", "Retry posts", matchedBy(1, nil)),
			},
			want: []string{
				"sample-mismatch: sample fixture/wip (Binding recipe/events): outcome: want matched, got excluded; why: trigger 0: exclude title",
				"sample-mismatch: sample fixture/fields (Binding recipe/events): field number: want \"8\", got \"7\"",
				"sample-mismatch: sample fixture/trigger (Binding recipe/events): trigger: want 1, got 0",
			},
			wantNot: []string{"fixture/opened", "has no sample"},
		},
		{
			name: "a sample the engine refuses", fixture: "sample-mismatch", wantRan: true,
			samples: []tryout.Input{opened, withSource(opened, "fixture/elsewhere", func(in *tryout.Input) { in.Binding = "recipe/other" })},
			want:    []string{"sample-mismatch: sample fixture/elsewhere: binding: Binding recipe/other is not in the config"},
		},
		{
			name: "a sample with no expect", fixture: "sample-mismatch", wantRan: true,
			samples: []tryout.Input{opened, withSource(opened, "fixture/no-expect", func(in *tryout.Input) { in.Expect = nil })},
			want:    []string{"sample-mismatch: sample fixture/no-expect (Binding recipe/events): it has no expect"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ran, err := checkRecipe(t.Context(), filepath.Join("testdata", tt.fixture), tt.samples, t.Logf)
			if ran != tt.wantRan {
				t.Errorf("ran = %v, want %v", ran, tt.wantRan)
			}
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("checkRecipe: %v; want it to pass", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("checkRecipe passed; want an error containing %q", tt.want)
			}
			msg := filepath.ToSlash(err.Error())
			for _, w := range tt.want {
				if !strings.Contains(msg, w) {
					t.Errorf("error lacks %q:\n%s", w, msg)
				}
			}
			for _, w := range tt.wantNot {
				if strings.Contains(msg, w) {
					t.Errorf("error has %q:\n%s", w, msg)
				}
			}
		})
	}
}

// withSource is a copy of in named source, changed by edit.
func withSource(in tryout.Input, source string, edit func(*tryout.Input)) tryout.Input {
	in.Source = source
	edit(&in)
	return in
}

// TestCheckSamplesExemptsOtherPlatforms requires a Binding on a platform try takes no input for (Teams) to need no sample
// for its botMessage trigger, and the exemption to be logged.
func TestCheckSamplesExemptsOtherPlatforms(t *testing.T) {
	var logged []string
	logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	if _, err := checkRecipe(t.Context(), filepath.Join(recipesDir, "prompt-agent-teams"), nil, logf); err != nil {
		t.Fatalf("checkRecipe: %v; want the Teams recipe to pass with no sample", err)
	}
	want := "Binding agent-kourier/teams-prompt-chat: trigger 1 (botMessage) needs no sample: its ChatConnection is on platform teams"
	if !slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, want) }) {
		t.Errorf("logged %q, want a line containing %q", logged, want)
	}
}

// TestCheckRecipeSamplesNotRunOnABadKourier requires a recipe whose kourier/ does not load to say that its samples were not
// run, and to run none.
func TestCheckRecipeSamplesNotRunOnABadKourier(t *testing.T) {
	ran, err := checkRecipe(t.Context(), filepath.Join("testdata", "evals-bad-kourier"), []tryout.Input{firingAlert}, t.Logf)
	if ran {
		t.Error("ran over a kourier directory that did not load")
	}
	if err == nil || !strings.Contains(err.Error(), "samples not run: the kourier directory did not load") {
		t.Errorf("checkRecipe = %v, want it to say the samples were not run", err)
	}
}

// TestSamplesByRecipe pins how the built-in samples are given to the recipes: by the recipe each names, in order, and a
// sample that names no recipe is an error.
func TestSamplesByRecipe(t *testing.T) {
	recipes := []string{filepath.Join("r", "a"), filepath.Join("r", "b")}
	all := []tryout.BuiltinSample{{Name: "x/1", Recipe: "a"}, {Name: "x/2", Recipe: "b"}, {Name: "x/3", Recipe: "a"}}
	got, err := samplesByRecipe(all, recipes)
	if err != nil {
		t.Fatal(err)
	}
	names := func(ins []tryout.Input) []string {
		var out []string
		for _, in := range ins {
			out = append(out, in.Source)
		}
		return out
	}
	if a, b := names(got["a"]), names(got["b"]); !slices.Equal(a, []string{"x/1", "x/3"}) || !slices.Equal(b, []string{"x/2"}) {
		t.Errorf("samplesByRecipe = a %v, b %v; want a [x/1 x/3], b [x/2]", a, b)
	}
	_, err = samplesByRecipe(append(all, tryout.BuiltinSample{Name: "x/4", Recipe: "gone"}), recipes)
	if err == nil || !strings.Contains(err.Error(), "sample x/4 names recipe gone, which is not under") {
		t.Errorf("samplesByRecipe of a sample of no recipe = %v, want it named", err)
	}
}

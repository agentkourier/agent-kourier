package authoring

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// The person's own event is listed after the samples, runs only when chosen, and runs as agent-kourier try runs its input: the same
// report, and the engine's bounds as problems of the input.
func TestOwnEvent(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	sample, err := tryout.Sample("github/pull_request.opened")
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(t, files)
	if err := s.SetEvent(Event{Kind: "yaml", Body: "x"}); !errors.Is(err, ErrRefused) {
		t.Errorf("SetEvent of an unknown kind = %v; want ErrRefused", err)
	}
	if err := s.SetEvent(Event{Kind: EventWebhook, Body: string(sample.Body), Headers: sample.Headers}); err != nil {
		t.Fatal(err)
	}
	st := stateOf(t, s, githubBindingID, "")
	names := eventNames(st.Open.Events)
	if names[len(names)-1] != OwnEvent {
		t.Fatalf("events %q; want the own event last", names)
	}
	if own := eventOf(t, st, OwnEvent); own.Ran || own.Expected || own.Source != SourceOwn || own.Report != nil {
		t.Errorf("own event before it is chosen: %+v", own)
	}
	if st.Revision != 1 {
		t.Errorf("SetEvent changed the revision to %d", st.Revision)
	}

	st = stateOf(t, s, githubBindingID, OwnEvent)
	// as try --config <dir> --body <file> --header ... builds its request
	in := tryout.Input{Source: OwnEvent, Body: sample.Body, Headers: sample.Headers}
	want, err := tryout.Run(t.Context(), tryout.RunRequest{Config: files, Binding: githubBinding, Input: in})
	if err != nil {
		t.Fatal(err)
	}
	if got := eventOf(t, st, OwnEvent); !got.Ran || asJSON(t, got.Report) != asJSON(t, want) {
		t.Errorf("own event's report:\n got %s\nwant %s", asJSON(t, got.Report), asJSON(t, want))
	}

	for _, tc := range []struct {
		name string
		e    Event
		want string
	}{
		{"a body past the engine's bound", Event{Kind: EventWebhook, Body: strings.Repeat("x", tryout.MaxBody+100)}, "the body is larger than"},
		{"a case past the engine's bound", Event{Kind: EventCase, Body: strings.Repeat("x", tryout.MaxCaseBytes+100)}, "the case is larger than"},
		{"headers past the engine's bound", Event{Kind: EventWebhook, Body: "{}", Headers: make([]samples.Header, tryout.MaxHeaders+1)},
			"the most an input may carry is"},
		{"a credential header", Event{Kind: EventWebhook, Body: "{}", Headers: []samples.Header{{Name: "Authorization", Value: "x"}}},
			"does not take credential headers"},
		{"a case on a webhook connection", Event{Kind: EventCase, Body: "binding: a/b\n"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.SetEvent(tc.e); err != nil {
				t.Fatal(err)
			}
			r := eventOf(t, stateOf(t, s, githubBindingID, OwnEvent), OwnEvent).Report
			if r == nil || len(r.Problems) == 0 || r.Outcome != nil {
				t.Fatalf("report %+v; want the engine's problems of the input", r)
			}
			if !slices.ContainsFunc(r.Problems, func(p tryout.Problem) bool { return p.Part == tryout.PartInput && strings.Contains(p.Message, tc.want) }) {
				t.Errorf("problems %+v; want one of the input that says %q", r.Problems, tc.want)
			}
		})
	}
}

// A webhook ChatConnection's events are the webhook samples and the person's own, none expected; the one chosen runs against a
// Binding of the connection, and its report holds the decode. With no Binding on it, nothing runs and a note says why.
func TestOpenWebhookConnection(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	s := newSession(t, files)
	st := stateOf(t, s, githubConnection, "bitbucket/pullrequest.created")
	if st.Open.Summary.Kind != kindChatConnection || st.Open.Summary.Platform != "webhook" || !slices.Equal(st.Open.Summary.UsedBy, []string{githubBinding}) {
		t.Errorf("summary %+v", st.Open.Summary)
	}
	for _, e := range st.Open.Events {
		if e.Expected || e.Ran != (e.Name == "bitbucket/pullrequest.created") || strings.HasPrefix(e.Name, "alertmanager/") {
			t.Errorf("event %+v", e)
		}
	}
	r := eventOf(t, st, "bitbucket/pullrequest.created").Report
	if r == nil || r.Decode == nil || r.Binding != githubBinding || r.Expect != nil {
		t.Errorf("report %+v; want the decode against %s, with no expect", r, githubBinding)
	}
	if st.Counts.EventsExpected != 0 || len(st.Open.Notes) != 0 {
		t.Errorf("counts %+v, notes %q", st.Counts, st.Open.Notes)
	}

	without := slices.DeleteFunc(slices.Clone(files), func(f config.File) bool { return f.Name == "binding.yaml" })
	st = stateOf(t, newSession(t, without), githubConnection, "github/pull_request.opened")
	if !slices.Equal(st.Open.Notes, []string{noteNoBinding}) || len(st.Open.Summary.UsedBy) != 0 || st.Open.Summary.UsedBy == nil {
		t.Errorf("notes %q, used by %v; want the note of no Binding", st.Open.Notes, st.Open.Summary.UsedBy)
	}
	for _, e := range st.Open.Events {
		if e.Ran {
			t.Errorf("event %s ran with no Binding", e.Name)
		}
	}
}

// Teams, and mention and personMessage triggers, are not covered by the preview, and a note says so; a Slack connection has no
// events.
func TestNotes(t *testing.T) {
	for _, tc := range []struct {
		recipe, open string
		notes        []string
		events       bool
	}{
		{"prompt-agent-teams", "Binding/agent-kourier/teams-prompt-chat", []string{noteTeams, noteUnread}, false},
		{"prompt-agent-teams", "ChatConnection/agent-kourier/teams", []string{noteTeams}, false},
		{"prompt-agent", "Binding/agent-kourier/prompt-chat", []string{noteUnread}, true},
		{"prompt-agent", "ChatConnection/agent-kourier/slack", []string{}, false},
		{"sre-triage", "Binding/agent-kourier/sre-triage", []string{}, true},
		{"sre-triage", "AgentBackend/agent-kourier/agents", []string{}, false},
	} {
		t.Run(tc.open, func(t *testing.T) {
			st := stateOf(t, newSession(t, recipeFiles(t, tc.recipe)), tc.open, "")
			if !slices.Equal(st.Open.Notes, tc.notes) {
				t.Errorf("notes %q; want %q", st.Open.Notes, tc.notes)
			}
			if (len(st.Open.Events) > 0) != tc.events {
				t.Errorf("events %q", eventNames(st.Open.Events))
			}
		})
	}
}

// Each object has its state and platform: a connection or backend no Binding names is unused, which is not known while the set does
// not load. The summary of a Binding is the engine's, and of a backend its file's.
func TestObjectStates(t *testing.T) {
	const spare = "apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: spare, namespace: acme-webhooks}\n" +
		"spec: {dialect: a2a, url: \"http://spare.example\"}\n"
	files := append(recipeFiles(t, "webhook-github"), config.File{Name: "spare.yaml", Data: []byte(spare)})
	s := newSession(t, files)
	st := stateOf(t, s, "AgentBackend/acme-webhooks/spare", "")
	want := map[string][2]string{
		"AgentBackend/acme-webhooks/github-agent": {ObjectOK, ""},
		githubBindingID:                    {ObjectOK, "webhook"},
		githubConnection:                   {ObjectOK, "webhook"},
		"AgentBackend/acme-webhooks/spare": {ObjectUnused, ""},
	}
	got := map[string][2]string{}
	for _, o := range st.Objects {
		got[o.ID] = [2]string{o.State, o.Platform}
	}
	if len(got) != len(want) {
		t.Errorf("objects %v; want %v", got, want)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: state and platform %q; want %q", id, got[id], w)
		}
	}
	if sum := st.Open.Summary; sum.Dialect != "a2a" || sum.URL != "http://spare.example" || sum.UsedBy == nil || len(sum.UsedBy) != 0 {
		t.Errorf("summary of the spare backend %+v", sum)
	}
	b := stateOf(t, s, githubBindingID, "").Open.Summary
	if b.Binding == nil || b.Binding.Name != githubBinding || b.Binding.Backend != "acme-webhooks/github-agent" || b.Platform != "webhook" || b.UsedBy != nil {
		t.Errorf("summary of the Binding %+v", b)
	}

	// While the set does not load, nothing is unused, and nothing is known of the Binding but its file.
	if _, err := s.Apply(t.Context(), 1, Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: "kind: Binding\nspec: [\n"}}); err != nil {
		t.Fatal(err)
	}
	st = stateOf(t, s, githubConnection, "")
	for _, o := range st.Objects {
		if o.State == ObjectUnused {
			t.Errorf("object %s is unused in a set that does not load", o.ID)
		}
	}
	if st.Open.Summary.UsedBy != nil || st.Open.Summary.Platform != "webhook" {
		t.Errorf("summary of the connection %+v", st.Open.Summary)
	}
	if st := stateOf(t, s, "Binding/nope/nope", ""); st.Open != nil {
		t.Errorf("an object the set does not have is open: %+v", st.Open)
	}
}

// While the set is empty, the recipes are listed with their platforms and samples.
func TestRecipesWhileEmpty(t *testing.T) {
	st := stateOf(t, newSession(t, nil), "", "")
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	listed := 0
	for _, r := range st.Recipes {
		if r.Platform == "" {
			t.Errorf("recipe %s has no platform", r.Name)
		}
		for _, e := range r.Events {
			i := slices.IndexFunc(all, func(s tryout.BuiltinSample) bool { return s.Name == e.Name })
			if i < 0 || all[i].Recipe != r.Name || all[i].Summary != e.Summary {
				t.Errorf("recipe %s lists %+v", r.Name, e)
			}
			listed++
		}
	}
	if listed != len(all) {
		t.Errorf("%d samples listed under the recipes; there are %d", listed, len(all))
	}
	platforms := map[string]string{}
	for _, r := range st.Recipes {
		platforms[r.Name] = r.Platform
	}
	if platforms["webhook-github"] != "webhook" || platforms["prompt-agent-teams"] != "teams" || platforms["sre-triage"] != "slack" {
		t.Errorf("platforms %v", platforms)
	}
}

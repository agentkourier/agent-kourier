package authoring

import (
	"encoding/json"
	"errors"
	"runtime"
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
			"credential headers are refused"},
		{"a case on a webhook connection", Event{Kind: EventCase, Body: "binding: a/b\n"}, ""},
		{"a case with an alias", Event{Kind: EventCase, Body: "binding: &b a/b\nmessage: {bot: B1, text: *b}\n"},
			"an anchor or an alias, which a message case or a kept example event's file may not hold"},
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

// The person's own case is refused, as try --input refuses it, when it holds an anchor or an alias, and the run's memory stays near the
// case's size, where decoding would write out every alias in full.
func TestOwnCaseWithAnAliasBomb(t *testing.T) {
	var b strings.Builder
	b.WriteString("binding: agent-kourier/sre-triage\nmessage: {bot: B1, title: FIRING}\nx: &h " + strings.Repeat("a", 64<<10) + "\npad:\n")
	for range 2000 {
		b.WriteString("- *h\n")
	}
	s := newSession(t, recipeFiles(t, "sre-triage"))
	if err := s.SetEvent(Event{Kind: EventCase, Body: b.String()}); err != nil {
		t.Fatal(err)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	st := stateOf(t, s, "Binding/agent-kourier/sre-triage", OwnEvent)
	runtime.ReadMemStats(&after)
	r := eventOf(t, st, OwnEvent).Report
	if r == nil || !slices.ContainsFunc(r.Problems, func(p tryout.Problem) bool {
		return p.Part == tryout.PartInput && strings.Contains(p.Message, "an anchor or an alias")
	}) {
		t.Errorf("report %+v; want the refusal of an anchor or an alias as a problem of the input", r)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
		t.Errorf("the check allocated %d MiB", got>>20)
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

// The chosen event of a webhook ChatConnection runs against the first Binding on it that the broker serves, not one before it by name
// that it refuses.
func TestOpenConnectionTriesAServedBinding(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	refused := strings.Replace(replace(t, files, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: nope}"),
		"name: github-reviews", "name: aaa-reviews", 1)
	files = append(files, config.File{Name: "aaa-binding.yaml", Data: []byte(refused)})
	st := stateOf(t, newSession(t, files), githubConnection, "github/pull_request.opened")
	if !slices.Equal(st.Open.Summary.UsedBy, []string{"acme-webhooks/aaa-reviews", githubBinding}) {
		t.Fatalf("used by %q; want both Bindings, the refused one first", st.Open.Summary.UsedBy)
	}
	if r := eventOf(t, st, "github/pull_request.opened").Report; r == nil || r.Binding != githubBinding || r.Decode == nil {
		t.Errorf("report %+v; want the decode against %s", r, githubBinding)
	}
}

// An expected sample that the engine does not run, since it refuses the Binding, comes back as the engine's problem report and is
// counted as missed.
func TestAnExpectedSampleTheEngineDoesNotRunIsMissed(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	text := replace(t, files, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: nope}")
	s := newSession(t, files)
	if _, err := s.Apply(t.Context(), 1, Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: text}}); err != nil {
		t.Fatal(err)
	}
	st := stateOf(t, s, githubBindingID, "")
	if st.Blocked || st.Counts != (Counts{Problems: 1, EventsExpected: 3, EventsMissed: 3}) {
		t.Errorf("blocked %v, counts %+v; want every expected sample missed", st.Blocked, st.Counts)
	}
	for _, e := range st.Open.Events {
		if !e.Expected {
			continue
		}
		if r := e.Report; !e.Ran || r == nil || r.Outcome != nil || r.Expect != nil ||
			!slices.ContainsFunc(r.Problems, func(p tryout.Problem) bool { return p.Reason == "BackendNotFound" }) {
			t.Errorf("%s: %+v; want the engine's problem report of the refused Binding", e.Name, r)
		}
	}
}

// A Binding the broker serves without its report has that rejection among the problems, and is marked a problem, while its events
// run and count as any served Binding's, with the note try prints.
func TestABindingServedWithoutItsReport(t *testing.T) {
	var files []config.File
	for _, r := range []string{"webhook-github", "sre-triage"} {
		for _, f := range recipeFiles(t, r) {
			files = append(files, config.File{Name: r + "-" + f.Name, Data: f.Data})
		}
	}
	edit := func(name, from, to string) {
		i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == name })
		files[i].Data = []byte(replace(t, files, name, from, to))
	}
	edit("webhook-github-binding.yaml", "    output: none\n", "    output: none\n    report: {connectionRef: {namespace: agent-kourier, name: slack}, channel: CREPLACESRE}\n")
	edit("sre-triage-chatconnection.yaml", "  platform: slack\n", "  platform: slack\n  allowedNamespaces: [acme-webhooks]\n")
	st := stateOf(t, newSession(t, files), githubBindingID, "")
	if len(st.Problems) != 1 || st.Problems[0].Reason != "ChannelConflict" || st.Problems[0].Path != "spec.chat.report.channel" ||
		st.Problems[0].Object != githubBindingID {
		t.Fatalf("problems %+v; want the rejection of the Binding's report", st.Problems)
	}
	if o := st.Objects[slices.IndexFunc(st.Objects, func(o ObjectState) bool { return o.ID == githubBindingID })]; o.State != ObjectProblem {
		t.Errorf("the Binding is %s; want problem", o.State)
	}
	// sre-triage's channel and sender are placeholders, and so is the report's channel, which is sre-triage's.
	if st.Counts != (Counts{Problems: 1, Warnings: 3, Placeholders: 3, EventsExpected: 3, EventsMissed: 0}) {
		t.Errorf("counts %+v; want the expected samples to run and hold", st.Counts)
	}
	for _, e := range st.Open.Events {
		if e.Expected && (!e.Ran || e.Report.Outcome == nil ||
			!slices.ContainsFunc(e.Report.Notes, func(n string) bool { return strings.HasPrefix(n, "the Binding's reports would not be posted: ") })) {
			t.Errorf("%s: %+v; want it run, with the note of the withheld report", e.Name, e.Report)
		}
	}
}

// A ChatConnection whose identity or platform comes through a merge key, which the node tree is not read through, is not called
// unused, and takes the platform the engine read when a Binding names it.
func TestAConnectionThroughAMergeKey(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	const meta = "metadata: {name: github, namespace: acme-webhooks}"
	for _, tc := range []struct {
		name, text, id string
	}{
		{"its identity", replace(t, files, "chatconnection.yaml", meta, "metadata: {labels: &l {name: github, namespace: acme-webhooks}, <<: *l}"),
			"ChatConnection//"},
		{"its platform", strings.Replace(replace(t, files, "chatconnection.yaml", meta,
			"metadata: {name: github, namespace: acme-webhooks, annotations: &p {platform: webhook}}"), "  platform: webhook\n", "  <<: *p\n", 1),
			githubConnection},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, files)
			if _, err := s.Apply(t.Context(), 1, Change{ReplaceFile: &ReplaceFile{Name: "chatconnection.yaml", Text: tc.text}}); err != nil {
				t.Fatal(err)
			}
			st := stateOf(t, s, tc.id, "github/pull_request.opened")
			if st.Blocked || len(st.Problems) != 0 || st.Counts.EventsMissed != 0 {
				t.Fatalf("the set does not load as the recipe does: %+v", st.Problems)
			}
			o := st.Objects[slices.IndexFunc(st.Objects, func(o ObjectState) bool { return o.File == "chatconnection.yaml" })]
			if o.State != ObjectOK {
				t.Errorf("the connection is %s; want ok", o.State)
			}
			if tc.id == githubConnection {
				if o.Platform != "webhook" {
					t.Errorf("the connection's platform is %q; want the engine's, webhook", o.Platform)
				}
				if r := eventOf(t, st, "github/pull_request.opened").Report; r == nil || r.Decode == nil {
					t.Errorf("the open connection does not decode the chosen event: %+v", r)
				}
			}
		})
	}
}

// A webhook ChatConnection lists first, in the index's order, the samples whose Binding is on it and those whose read headers it
// reads, each marked ForConnection, then the other webhook samples, and the person's own event last. None is expected, and only the
// one chosen runs. Where no sample is of the connection either way, the samples are one list in the index's order, none marked; while
// the set does not load, only its headers count.
func TestAConnectionListsItsOwnEventsFirst(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	github := recipeFiles(t, "webhook-github")
	// The Bitbucket recipe's Binding, on GitHub's connection and backend, beside GitHub's Binding: the samples of both come first.
	bitbucket := recipeFiles(t, "webhook-bitbucket")
	second := replace(t, bitbucket, "binding.yaml", "connectionRef: {name: bitbucket}", "connectionRef: {name: github}")
	second = strings.Replace(strings.Replace(second, "backendRef: {name: bitbucket-agent}", "backendRef: {name: github-agent}", 1),
		"channel: acme/widgets", "channel: acme/other", 1)
	two := append(slices.Clone(github), config.File{Name: "bitbucket-binding.yaml", Data: []byte(second)})
	renamed := slices.Clone(github)
	i := slices.IndexFunc(renamed, func(f config.File) bool { return f.Name == "binding.yaml" })
	renamed[i] = config.File{Name: "binding.yaml", Data: []byte(replace(t, github, "binding.yaml", "name: github-reviews", "name: reviews"))}
	linear := recipeFiles(t, "webhook-linear")
	broken := slices.Clone(linear)
	i = slices.IndexFunc(broken, func(f config.File) bool { return f.Name == "binding.yaml" })
	broken[i] = config.File{Name: "binding.yaml", Data: []byte("kind: Binding\nspec: [\n")}
	brokenGitHub := slices.Clone(github)
	i = slices.IndexFunc(brokenGitHub, func(f config.File) bool { return f.Name == "binding.yaml" })
	brokenGitHub[i] = config.File{Name: "binding.yaml", Data: []byte("kind: Binding\nspec: [\n")}

	for _, tc := range []struct {
		name  string
		files []config.File
		open  string
		// first are the Bindings whose samples come first, and integrations the integrations whose samples come first by the headers
		// they read; loads says the set loads, so that the event chosen runs.
		first, integrations []string
		loads               bool
	}{
		{"a recipe's connection", linear, "ChatConnection/acme-webhooks/linear", []string{"acme-webhooks/linear-plans"}, nil, true},
		{"a connection with two Bindings", two, githubConnection, []string{githubBinding, "acme-webhooks/bitbucket-reviews"}, []string{"github"}, true},
		{"a connection whose Binding no sample names", renamed, githubConnection, nil, []string{"github"}, true},
		{"a set that does not load", broken, "ChatConnection/acme-webhooks/linear", nil, nil, false},
		{"a set that does not load, of a connection that reads headers", brokenGitHub, githubConnection, nil, []string{"github"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want, wantFirst []string
			var rest []string
			for _, s := range all {
				switch {
				case s.Platform != "webhook":
				case slices.Contains(tc.first, s.Binding) || slices.Contains(tc.integrations, s.Integration):
					wantFirst = append(wantFirst, s.Name)
				default:
					rest = append(rest, s.Name)
				}
			}
			want = append(append(append(want, wantFirst...), rest...), OwnEvent)
			if len(tc.first) > 0 && len(wantFirst) == 0 {
				t.Fatalf("no sample names %q", tc.first)
			}
			s := newSession(t, tc.files)
			if err := s.SetEvent(Event{Kind: EventWebhook, Body: "{}"}); err != nil {
				t.Fatal(err)
			}
			// Nothing chosen, then a sample of the others, then one of the first, then the person's own event.
			chosen := []string{"", rest[len(rest)-1], OwnEvent}
			if len(wantFirst) > 0 {
				chosen = append(chosen, wantFirst[len(wantFirst)-1])
			}
			for _, event := range chosen {
				st := stateOf(t, s, tc.open, event)
				if got := eventNames(st.Open.Events); !slices.Equal(got, want) {
					t.Fatalf("event %q chosen: events\n %q\nwant\n %q", event, got, want)
				}
				for _, e := range st.Open.Events {
					if e.ForConnection != slices.Contains(wantFirst, e.Name) {
						t.Errorf("event %q chosen: %s is marked for the connection %v", event, e.Name, e.ForConnection)
					}
					if e.Expected {
						t.Errorf("event %q chosen: %s is expected on a connection", event, e.Name)
					}
					if ran := tc.loads && e.Name == event; e.Ran != ran || (e.Report != nil) != ran {
						t.Errorf("event %q chosen: %s ran %v, report %v; want it run %v", event, e.Name, e.Ran, e.Report != nil, ran)
					}
				}
				if st.Counts.EventsExpected != 0 {
					t.Errorf("event %q chosen: counts %+v", event, st.Counts)
				}
			}
		})
	}
}

// listed splits the names of events as the page lists them: first, those it lists first (expected, of the connection, or the person's
// own), then the others, each in the State's order.
func listed(events []EventState) (first, others []string) {
	for _, e := range events {
		if e.Expected || e.ForConnection || e.Source == SourceOwn {
			first = append(first, e.Name)
		} else {
			others = append(others, e.Name)
		}
	}
	return first, others
}

// Each webhook recipe's Binding and connection list first that integration's samples and no other's, then the other webhook samples:
// the Binding its own, which carry an expect for it, and the connection those of its Binding and those whose read headers it reads.
// A sample's summary says what its recipe's Binding does with the event on that Binding only; elsewhere it says what the event is.
func TestEachWebhookRecipeListsItsIntegrationFirst(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ recipe, integration string }{
		{"webhook-github", "github"},
		{"webhook-bitbucket", "bitbucket"},
		{"webhook-jira", "jira"},
		{"webhook-linear", "linear"},
	} {
		t.Run(tc.recipe, func(t *testing.T) {
			var wantFirst, wantOthers []string
			binding := ""
			for _, s := range all {
				switch {
				case s.Platform != "webhook":
				case s.Integration == tc.integration:
					wantFirst, binding = append(wantFirst, s.Name), s.Binding
				default:
					wantOthers = append(wantOthers, s.Name)
				}
			}
			s := newSession(t, recipeFiles(t, tc.recipe))
			st := stateOf(t, s, "Binding/"+binding, "")
			if st.Open.Summary.Binding == nil {
				t.Fatalf("the recipe's Binding %s is not served", binding)
			}
			connection := "ChatConnection/" + st.Open.Summary.Binding.Connection
			for _, open := range []string{"Binding/" + binding, connection} {
				st := stateOf(t, s, open, "")
				first, others := listed(st.Open.Events)
				if !slices.Equal(first, wantFirst) || !slices.Equal(others, wantOthers) {
					t.Errorf("%s lists first %q, then %q; want %q, then %q", open, first, others, wantFirst, wantOthers)
				}
				for _, e := range st.Open.Events {
					sample := all[slices.IndexFunc(all, func(s tryout.BuiltinSample) bool { return s.Name == e.Name })]
					want := sample.Event
					if open == "Binding/"+sample.Binding {
						want = sample.Summary
					}
					if e.Summary != want {
						t.Errorf("%s: %s says %q; want %q", open, e.Name, e.Summary, want)
					}
					if e.Expected && e.ForConnection {
						t.Errorf("%s: %s is both expected and for the connection", open, e.Name)
					}
				}
			}
		})
	}
}

// A Binding that no sample names, on a connection of its own, as one added to an empty set: the samples whose read headers the
// connection reads, every one and at least one, by name in any case, are listed first, marked ForConnection, and say only what the
// event is; the other webhook samples are the others. A connection that reads none of a sample's read headers lists it with the others,
// and a sample that marks no header read is of no connection by its headers.
func TestABindingListsItsConnectionsIntegrationFirst(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	of := func(integration ...string) (first, others []string) {
		for _, s := range all {
			switch {
			case s.Platform != "webhook":
			case slices.Contains(integration, s.Integration):
				first = append(first, s.Name)
			default:
				others = append(others, s.Name)
			}
		}
		return first, others
	}
	// renamed is the recipe's files with its Binding called reviews, which no sample names.
	renamed := func(recipe, from string, edits ...string) []config.File {
		files := recipeFiles(t, recipe)
		binding := replace(t, files, "binding.yaml", "name: "+from+",", "name: reviews,")
		files[slices.IndexFunc(files, func(f config.File) bool { return f.Name == "binding.yaml" })].Data = []byte(binding)
		for i := 0; i < len(edits); i += 2 {
			text := replace(t, files, "chatconnection.yaml", edits[i], edits[i+1])
			files[slices.IndexFunc(files, func(f config.File) bool { return f.Name == "chatconnection.yaml" })].Data = []byte(text)
		}
		return files
	}
	for _, tc := range []struct {
		name       string
		files      []config.File
		binding    string
		connection string
		// integration is the integration whose samples are listed first; none for none.
		integration []string
	}{
		{"a connection that reads the samples' headers", renamed("webhook-github", "github-reviews"),
			"Binding/acme-webhooks/reviews", githubConnection, []string{"github"}},
		{"a connection that names them in another case", renamed("webhook-github", "github-reviews",
			"header: X-GitHub-Event", "header: x-github-event", "header: X-GitHub-Delivery", "header: X-GITHUB-DELIVERY"),
			"Binding/acme-webhooks/reviews", githubConnection, []string{"github"}},
		{"a connection that reads another event header", renamed("webhook-github", "github-reviews", "header: X-GitHub-Event", "header: X-Other-Event"),
			"Binding/acme-webhooks/reviews", githubConnection, nil},
		{"a connection whose samples mark no header read", renamed("webhook-jira", "jira-plans"),
			"Binding/acme-webhooks/reviews", "ChatConnection/acme-webhooks/jira", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantFirst, wantOthers := of(tc.integration...)
			s := newSession(t, tc.files)
			for _, open := range []string{tc.binding, tc.connection} {
				st := stateOf(t, s, open, "")
				if len(st.Problems) != 0 {
					t.Fatalf("problems %+v", st.Problems)
				}
				first, others := listed(st.Open.Events)
				if !slices.Equal(first, wantFirst) || !slices.Equal(others, wantOthers) {
					t.Errorf("%s lists first %q, then %q; want %q, then %q", open, first, others, wantFirst, wantOthers)
				}
				for _, e := range st.Open.Events {
					sample := all[slices.IndexFunc(all, func(s tryout.BuiltinSample) bool { return s.Name == e.Name })]
					if e.Expected || e.ForConnection != slices.Contains(wantFirst, e.Name) || e.Summary != sample.Event {
						t.Errorf("%s: %s is expected %v, for the connection %v, says %q; want %v, %q", open, e.Name, e.Expected, e.ForConnection,
							e.Summary, slices.Contains(wantFirst, e.Name), sample.Event)
					}
				}
			}
		})
	}
}

// A webhook connection added in this run from a recipe, and a Binding on it, list that recipe's samples first, marked ForConnection,
// though Jira's and Linear's mark no header read; the same YAML written by hand lists them with the others. What was added is kept for
// the run, and goes when another set takes the set's place.
func TestAConnectionAddedFromARecipeListsItsSamplesFirst(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	const (
		binding    = "Binding/acme/reviews"
		connection = "ChatConnection/acme/conn"
	)
	// check says what open lists in s: first, the samples of integration (none for ""), then the other webhook samples.
	check := func(t *testing.T, s *Session, integration string) {
		t.Helper()
		var wantFirst, wantOthers []string
		for _, smp := range all {
			switch {
			case smp.Platform != "webhook":
			case smp.Integration == integration:
				wantFirst = append(wantFirst, smp.Name)
			default:
				wantOthers = append(wantOthers, smp.Name)
			}
		}
		for _, open := range []string{binding, connection} {
			st := stateOf(t, s, open, "")
			if len(st.Problems) != 0 {
				t.Fatalf("problems %+v", st.Problems)
			}
			first, others := listed(st.Open.Events)
			if !slices.Equal(first, wantFirst) || !slices.Equal(others, wantOthers) {
				t.Errorf("%s lists first %q, then %q; want %q, then %q", open, first, others, wantFirst, wantOthers)
			}
			for _, e := range st.Open.Events {
				smp := all[slices.IndexFunc(all, func(s tryout.BuiltinSample) bool { return s.Name == e.Name })]
				if e.Expected || e.ForConnection != slices.Contains(wantFirst, e.Name) || e.Summary != smp.Event {
					t.Errorf("%s: %s is expected %v, for the connection %v, says %q", open, e.Name, e.Expected, e.ForConnection, e.Summary)
				}
			}
		}
	}
	// build adds to s the connection of variant, an a2a backend and a Binding on both, and returns the revision after.
	build := func(t *testing.T, s *Session, rev int64, variant string) int64 {
		t.Helper()
		for _, a := range []Add{
			{Kind: kindChatConnection, Variant: variant, Name: "conn", Namespace: "acme"},
			{Kind: kindAgentBackend, Variant: "a2a", Name: "agent", Namespace: "acme"},
			{Kind: kindBinding, Variant: "a2a", Name: "reviews", Connection: connection, Backend: "AgentBackend/acme/agent", Channel: "x"},
		} {
			var err error
			if rev, err = s.Apply(t.Context(), rev, Change{Add: &a}); err != nil {
				t.Fatal(err)
			}
		}
		return rev
	}
	for _, tc := range []struct{ recipe, integration string }{
		{"webhook-jira", "jira"},
		{"webhook-linear", "linear"},
		{"webhook-github", "github"},
	} {
		t.Run(tc.recipe, func(t *testing.T) {
			s := newSession(t, nil)
			rev := build(t, s, 1, tc.recipe)
			check(t, s, tc.integration)

			// The same files, read as written by hand: Jira's and Linear's samples are no longer of the connection.
			var files []config.File
			for _, f := range stateOf(t, s, "", "").Files {
				files = append(files, config.File{Name: f.Name, Data: []byte(f.Text)})
			}
			byHand := tc.integration
			if tc.integration != "github" { // GitHub's are of it by the header they mark
				byHand = ""
			}
			check(t, newSession(t, files), byHand)

			// Another set takes the set's place: the same file, from the empty webhook connection, given the recipe's text by hand.
			rev, err := s.Apply(t.Context(), rev, Change{EmptySet: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(s.added) != 0 {
				t.Errorf("after an empty start the session still has the adds of the set before: %v", s.added)
			}
			rev = build(t, s, rev, "webhook")
			conn := files[slices.IndexFunc(files, func(f config.File) bool { return strings.HasPrefix(f.Name, "chatconnection-") })]
			if _, err := s.Apply(t.Context(), rev, Change{ReplaceFile: &ReplaceFile{Name: conn.Name, Text: string(conn.Data)}}); err != nil {
				t.Fatal(err)
			}
			check(t, s, byHand)
		})
	}
}

// A second Binding on a recipe's connection lists the recipe's samples first, as the connection does, since the recipe's Binding
// uses that connection: marked ForConnection, with no expect, and saying only what the event is. Jira's and Linear's mark no header,
// so only that rule puts them first.
func TestASecondBindingOnARecipesConnectionListsItsSamplesFirst(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ recipe, integration, binding, channel string }{
		{"webhook-jira", "jira", "jira-plans", "OPS"},
		{"webhook-linear", "linear", "linear-plans", "ENG"},
	} {
		t.Run(tc.recipe, func(t *testing.T) {
			files := recipeFiles(t, tc.recipe)
			other := strings.Replace(replace(t, files, "binding.yaml", "name: "+tc.binding+",", "name: other,"), "channel: "+tc.channel, "channel: DEV", 1)
			files = append(files, config.File{Name: "other.yaml", Data: []byte(other)})
			var wantFirst, wantOthers []string
			for _, s := range all {
				switch {
				case s.Platform != "webhook":
				case s.Integration == tc.integration:
					wantFirst = append(wantFirst, s.Name)
				default:
					wantOthers = append(wantOthers, s.Name)
				}
			}
			st := stateOf(t, newSession(t, files), "Binding/acme-webhooks/other", "")
			if len(st.Problems) != 0 || st.Open.Summary.Binding == nil {
				t.Fatalf("problems %+v; want the second Binding served", st.Problems)
			}
			first, others := listed(st.Open.Events)
			if !slices.Equal(first, wantFirst) || !slices.Equal(others, wantOthers) {
				t.Errorf("lists first %q, then %q; want %q, then %q", first, others, wantFirst, wantOthers)
			}
			for _, e := range st.Open.Events {
				s := all[slices.IndexFunc(all, func(s tryout.BuiltinSample) bool { return s.Name == e.Name })]
				if e.Expected || e.ForConnection != slices.Contains(wantFirst, e.Name) || e.Summary != s.Event {
					t.Errorf("%s is expected %v, for the connection %v, says %q", e.Name, e.Expected, e.ForConnection, e.Summary)
				}
			}
		})
	}
}

// ofConnection counts every header a connection reads from a request: a field's header, the delivery's and the signature's, by name in
// any case; a sample is of the connection when it marks at least one header read and the connection reads them all.
func TestOfConnectionReadsEveryHeaderOfTheConnection(t *testing.T) {
	reads := &Reads{
		Fields:    []FieldRead{{Name: "event", Header: "X-Event"}, {Name: "repo", From: []string{"/repo"}}},
		Delivery:  "X-Delivery",
		Signature: "X-Signature",
	}
	sample := func(headers ...samples.Header) tryout.BuiltinSample {
		return tryout.BuiltinSample{Name: "x/y", Recipe: "r", Binding: "a/b", Headers: headers}
	}
	read := func(name string) samples.Header { return samples.Header{Name: name, Value: "v", Read: true} }
	for _, tc := range []struct {
		name   string
		s      tryout.BuiltinSample
		reads  *Reads
		uses   []string
		from   string
		belong bool
	}{
		{"a field's header", sample(read("X-Event")), reads, nil, "", true},
		{"the delivery header, in another case", sample(read("x-delivery")), reads, nil, "", true},
		{"the signature header, in another case", sample(read("X-SIGNATURE")), reads, nil, "", true},
		{"all three", sample(read("x-event"), read("X-Delivery"), read("x-signature")), reads, nil, "", true},
		{"one header the connection does not read", sample(read("X-Event"), read("X-Other")), reads, nil, "", false},
		{"a header not marked read", sample(samples.Header{Name: "X-Other", Value: "v"}, read("X-Event")), reads, nil, "", true},
		{"no header marked read", sample(samples.Header{Name: "X-Event", Value: "v"}), reads, nil, "", false},
		{"the recipe the connection was added from", sample(), reads, nil, "r", true},
		{"another recipe", sample(), reads, nil, "q", false},
		{"a Binding that uses the connection", sample(), reads, []string{"a/b"}, "", true},
		{"not a webhook connection", sample(read("X-Event")), nil, []string{"a/b"}, "r", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ofConnection(tc.s, tc.reads, tc.from, tc.uses); got != tc.belong {
				t.Errorf("ofConnection = %v; want %v", got, tc.belong)
			}
		})
	}
}

// In a set of two webhook connections, a Binding lists first the samples of its own connection only: those of a Binding on the other
// connection, though that Binding is in the set, are with the others.
func TestABindingListsOnlyItsOwnConnectionsSamplesFirst(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	var files []config.File
	for _, r := range []string{"webhook-github", "webhook-bitbucket"} {
		for _, f := range recipeFiles(t, r) {
			files = append(files, config.File{Name: r + "-" + f.Name, Data: f.Data})
		}
	}
	i := slices.IndexFunc(files, func(f config.File) bool { return f.Name == "webhook-bitbucket-binding.yaml" })
	files[i].Data = []byte(replace(t, files, files[i].Name, "name: bitbucket-reviews,", "name: reviews,"))
	var wantFirst, wantOthers []string
	for _, s := range all {
		switch {
		case s.Platform != "webhook":
		case s.Integration == "bitbucket":
			wantFirst = append(wantFirst, s.Name)
		default:
			wantOthers = append(wantOthers, s.Name)
		}
	}
	st := stateOf(t, newSession(t, files), "Binding/acme-webhooks/reviews", "")
	if len(st.Problems) != 0 || st.Open.Summary.Binding == nil {
		t.Fatalf("problems %+v; want the renamed Binding served", st.Problems)
	}
	if first, others := listed(st.Open.Events); !slices.Equal(first, wantFirst) || !slices.Equal(others, wantOthers) {
		t.Errorf("lists first %q, then %q; want %q, then %q", first, others, wantFirst, wantOthers)
	}
}

// While the files do not load, every object opened sends its events as a list, never null: a Binding added from an empty start, whose
// connection's samples carry no expectation for it, lists none then, and the page reads the list. The path is the page's: Start
// empty, a webhook-github connection, an a2a backend and a Binding, each as the add form starts it, then a typo in the Binding.
func TestEventsAreAListWhileTheFilesDoNotLoad(t *testing.T) {
	s := newSession(t, nil)
	var ids []string
	for _, v := range []struct{ kind, variant string }{
		{kindChatConnection, "webhook-github"}, {kindAgentBackend, "a2a"}, {kindBinding, "a2a"},
	} {
		st := mustAdd(t, s, addOf(t, offer(t, stateOf(t, s, "", ""), v.kind, v.variant), nil), v.kind+" "+v.variant)
		ids = append(ids, st.Open.Object)
	}
	st := stateOf(t, s, ids[2], "")
	text := textOf(t, st, "binding-github.yaml")
	if _, err := s.Apply(t.Context(), st.Revision, Change{ReplaceFile: &ReplaceFile{Name: "binding-github.yaml", Text: text + "spec: [\n"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		st := stateOf(t, s, id, "")
		if !st.Blocked || st.Open == nil {
			t.Fatalf("%s: blocked %v, open %+v; want the files not to load, with the object open", id, st.Blocked, st.Open)
		}
		data, err := json.Marshal(st.Open)
		if err != nil {
			t.Fatal(err)
		}
		var open struct {
			Events json.RawMessage `json:"events"`
		}
		if err := json.Unmarshal(data, &open); err != nil {
			t.Fatal(err)
		}
		if got := string(open.Events); !strings.HasPrefix(got, "[") || (id == ids[2] && got != "[]") {
			t.Errorf("%s: events %s; want a list, [] for the Binding", id, got)
		}
	}
}

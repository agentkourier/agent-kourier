package authoring

import (
	"slices"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// The event chosen carries what it is, for the page to show beside its report: a webhook sample's body and headers, a message sample's
// case, the person's own event as it was given. Every other event carries none, and nothing is carried when none is chosen. The input
// is there whether or not the event ran: while the set does not load, an event is still shown.
func TestTheChosenEventCarriesItsInput(t *testing.T) {
	sampleInput := func(name string) *EventInput {
		t.Helper()
		s, err := tryout.Sample(name)
		if err != nil {
			t.Fatal(err)
		}
		in := s.Input()
		if in.Case != nil {
			return &EventInput{Kind: EventCase, Body: string(in.Case), Headers: []samples.Header{}}
		}
		return &EventInput{Kind: EventWebhook, Body: string(in.Body), Headers: in.Headers}
	}
	github := recipeFiles(t, "webhook-github")
	broken := slices.Clone(github)
	for i, f := range broken {
		if f.Name == "binding.yaml" {
			broken[i] = config.File{Name: f.Name, Data: []byte(replace(t, github, "binding.yaml", "spec:", "spec: ["))}
		}
	}
	own := Event{Kind: EventWebhook, Body: `{"action": "opened"}`, Headers: []samples.Header{{Name: "X-GitHub-Event", Value: "pull_request"}}}

	for _, tc := range []struct {
		name        string
		files       []config.File
		own         *Event
		open, event string
		want        *EventInput
	}{
		{"none chosen", github, nil, githubBindingID, "", nil},
		{"an expected webhook sample", github, nil, githubBindingID, "github/pull_request.draft", sampleInput("github/pull_request.draft")},
		{"a webhook sample of another recipe", github, nil, githubBindingID, "jira/issue_created", sampleInput("jira/issue_created")},
		{"a sample on a webhook connection", github, nil, githubConnection, "linear/issue.create", sampleInput("linear/issue.create")},
		{"a message sample", recipeFiles(t, "sre-triage"), nil, "Binding/agent-kourier/sre-triage", "alertmanager/firing",
			sampleInput("alertmanager/firing")},
		{"the own event", github, &own, githubBindingID, OwnEvent,
			&EventInput{Kind: own.Kind, Body: own.Body, Headers: own.Headers}},
		{"an expected sample while the set does not load", broken, nil, githubBindingID, "github/pull_request.opened",
			sampleInput("github/pull_request.opened")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, tc.files)
			if tc.own != nil {
				if err := s.SetEvent(*tc.own); err != nil {
					t.Fatal(err)
				}
			}
			st := stateOf(t, s, tc.open, tc.event)
			for _, e := range st.Open.Events {
				want := (*EventInput)(nil)
				if e.Name == tc.event {
					want = tc.want
				}
				if asJSON(t, e.Input) != asJSON(t, want) {
					t.Errorf("event %s: input %s; want %s", e.Name, asJSON(t, e.Input), asJSON(t, want))
				}
			}
			if tc.want != nil && !slices.ContainsFunc(st.Open.Events, func(e EventState) bool { return e.Name == tc.event && e.Input != nil }) {
				t.Errorf("no event %s with its input among %q", tc.event, eventNames(st.Open.Events))
			}
		})
	}
}

// The input of the chosen event is the State's own: changing it changes no later State, nor the samples the session runs, nor the
// person's own event it holds.
func TestTheChosenEventsInputIsAStatesOwn(t *testing.T) {
	for _, event := range []string{"github/pull_request.opened", OwnEvent} {
		t.Run(event, func(t *testing.T) {
			s := newSession(t, recipeFiles(t, "webhook-github"))
			own := Event{Kind: EventWebhook, Body: `{"action": "opened"}`, Headers: []samples.Header{{Name: "X-GitHub-Event", Value: "pull_request"}}}
			if err := s.SetEvent(own); err != nil {
				t.Fatal(err)
			}
			first := stateOf(t, s, githubBindingID, event)
			want := asJSON(t, first)
			in := eventOf(t, first, event).Input
			in.Body, in.Headers[0].Value = "changed", "changed"
			again := stateOf(t, s, githubBindingID, event)
			if got := asJSON(t, again); got != want {
				t.Errorf("a change to one state's input is in the next:\n got %s\nwant %s", got, want)
			}
			if event != OwnEvent {
				if r := eventOf(t, again, event).Report; r == nil || r.Expect == nil || !r.Expect.Held {
					t.Errorf("the sample no longer runs as it is: %+v", r)
				}
			}
		})
	}
}

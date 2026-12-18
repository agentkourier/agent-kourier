package authoring

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// The Binding of the sre-triage recipe, and the object IDs of the two recipes' connections and backends.
const (
	sreBindingID    = "Binding/agent-kourier/sre-triage"
	sreConnection   = "ChatConnection/agent-kourier/slack"
	sreBackend      = "AgentBackend/agent-kourier/agents"
	githubBackendID = "AgentBackend/acme-webhooks/github-agent"
)

// sampleText is the case or the body of the built-in sample name, as text.
func sampleText(t *testing.T, name string) string {
	t.Helper()
	s, err := tryout.Sample(name)
	if err != nil {
		t.Fatal(err)
	}
	in := s.Input()
	if in.Case != nil {
		return string(in.Case)
	}
	return string(in.Body)
}

// swap is text with every from replaced by to, and fails the test when it has none.
func swap(t *testing.T, text, from, to string) string {
	t.Helper()
	if !strings.Contains(text, from) {
		t.Fatalf("%q is not in %q", from, text)
	}
	return strings.ReplaceAll(text, from, to)
}

// readFields is the connection stop of an event that the connection of the only Binding of files read whole: as many fields as the
// connection's spec names, by the engine's reading of the set.
func readFields(t *testing.T, files []config.File) ConnectionStop {
	t.Helper()
	in, err := tryout.Inspect(t.Context(), files)
	if err != nil || len(in.Bindings) != 1 || in.Bindings[0].Fields == nil {
		t.Fatalf("inspect: %v, %+v; want one Binding on a webhook connection", err, in)
	}
	return ConnectionStop{Did: ConnectionRead, Fields: len(in.Bindings[0].Fields)}
}

// withoutReport is the webhook-github and sre-triage recipes in one set, where the broker serves the GitHub Binding without its
// report, since its report's channel is the sre-triage Binding's.
func withoutReport(t *testing.T) []config.File {
	t.Helper()
	var files []config.File
	for _, r := range []string{"webhook-github", "sre-triage"} {
		for _, f := range recipeFiles(t, r) {
			files = append(files, config.File{Name: r + "-" + f.Name, Data: f.Data})
		}
	}
	files = withText(files, "webhook-github-binding.yaml", replace(t, files, "webhook-github-binding.yaml", "    output: none\n",
		"    output: none\n    report: {connectionRef: {namespace: agent-kourier, name: slack}, channel: CREPLACESRE}\n"))
	return withText(files, "sre-triage-chatconnection.yaml", replace(t, files, "sre-triage-chatconnection.yaml", "  platform: slack\n",
		"  platform: slack\n  allowedNamespaces: [acme-webhooks]\n"))
}

// Every outcome a report can have gives its way, run by the engine on the recipes, their built-in samples and events of one's own:
// where the event ended, what its connection did and what the Binding did.
func TestWay(t *testing.T) {
	sre, github, jira := recipeFiles(t, "sre-triage"), recipeFiles(t, "webhook-github"), recipeFiles(t, "webhook-jira")
	// The GitHub recipe with its thread's whenMissing at drop, which drops an event without its thread.
	githubDrop := withText(github, "chatconnection.yaml", replace(t, github, "chatconnection.yaml", "whenMissing: keep", "whenMissing: drop"))
	firing, opened := sampleText(t, "alertmanager/firing"), sampleText(t, "github/pull_request.opened")
	handed, read := ConnectionStop{Did: ConnectionHandedOn}, readFields(t, github)
	pushed := []samples.Header{{Name: "X-GitHub-Event", Value: "push"}}
	ownCase := func(text string) *Event { return &Event{Kind: EventCase, Body: text} }
	ownBody := func(body string, headers ...samples.Header) *Event {
		if headers == nil {
			s, err := tryout.Sample("github/pull_request.opened")
			if err != nil {
				t.Fatal(err)
			}
			headers = s.Headers
		}
		return &Event{Kind: EventWebhook, Body: body, Headers: headers}
	}
	took := func(conn ConnectionStop, did string, trigger int) *Way {
		end := StopBinding
		if did == BindingMatched {
			end = StopAgent
		}
		return &Way{End: end, Connection: conn, Binding: &BindingStop{Did: did, Triggers: []int{trigger}}}
	}
	away := func(conn ConnectionStop, did string, triggers ...int) *Way {
		if triggers == nil {
			triggers = []int{}
		}
		return &Way{End: StopBinding, Connection: conn, Binding: &BindingStop{Did: did, Triggers: triggers}}
	}
	dropped := func(drop, reason string) *Way {
		return &Way{End: StopConnection, Connection: ConnectionStop{Did: ConnectionDropped, Drop: drop, Reason: reason}}
	}

	for _, tc := range []struct {
		name  string
		files []config.File
		open  string
		event string // a sample's name; OwnEvent for own
		own   *Event
		want  *Way
	}{
		{"matched", sre, sreBindingID, "alertmanager/firing", nil, took(handed, BindingMatched, 0)},
		{"matched by the second trigger", github, githubBindingID, "github/issue_comment.mention", nil, took(read, BindingMatched, 1)},
		{"unmatched by one trigger", sre, sreBindingID, OwnEvent,
			ownCase(swap(t, firing, "receiver=slack-critical'\n  fallback", "receiver=slack-warning'\n  fallback")), away(handed, BindingUnmatched, 0)},
		{"unmatched by several triggers", jira, "Binding/acme-webhooks/jira-plans", "jira/issue_updated.other", nil,
			away(readFields(t, jira), BindingUnmatched, 0, 1)},
		{"unmatched by several triggers, of one's own", github, githubBindingID, OwnEvent, ownBody(opened, pushed...),
			away(read, BindingUnmatched, 0, 1)},
		{"excluded by the one trigger", sre, sreBindingID, "alertmanager/watchdog", nil, away(handed, BindingExcluded, 0)},
		{"excluded by one trigger, unmatched by the other", github, githubBindingID, "github/pull_request.draft", nil,
			away(read, BindingExcluded, 0, 1)},
		{"malformed", github, githubBindingID, OwnEvent, ownBody("[]"), dropped("malformed", "schema")},
		{"unmapped: no channel", github, githubBindingID, OwnEvent, ownBody(swap(t, opened, `"full_name"`, `"gone"`)),
			dropped("unmapped", "no_channel")},
		{"unmapped: no thread", githubDrop, githubBindingID, OwnEvent, ownBody(swap(t, opened, `"number"`, `"gone"`)),
			dropped("unmapped", "no_thread")},
		{"no thread, kept as a thread of its own", github, githubBindingID, OwnEvent, ownBody(swap(t, opened, `"number"`, `"gone"`)),
			away(read, BindingUnmatched, 0, 1)},
		{"the agent's own event", github, githubBindingID, OwnEvent,
			ownBody(swap(t, opened, `"sender":{"login":"octocat"`, `"sender":{"login":"acme-review-agent"`)), dropped("self", "")},
		{"no actor", github, githubBindingID, OwnEvent, ownBody(swap(t, opened, `"login"`, `"gone"`)), dropped("ignored", "no_actor")},
		{"another channel", github, githubBindingID, OwnEvent, ownBody(swap(t, opened, "acme/widgets", "acme/gadgets")),
			away(read, BindingOtherChannel)},
		{"a message the Slack adapter drops", sre, sreBindingID, OwnEvent,
			&Event{Kind: EventSlackJSON, Body: `{"type":"message","subtype":"channel_join","user":"U1","text":"joined","ts":"1700000000.000200"}`},
			dropped("ignored", "")},
		{"a reply in a thread", sre, sreBindingID, OwnEvent, ownCase(swap(t, firing, "message:\n", "message:\n  inThread: true\n")),
			away(handed, BindingThreadReply)},
		{"a bot no trigger names", sre, sreBindingID, OwnEvent, ownCase(swap(t, firing, "B0REPLACEME", "B0OTHER")), dropped("other_bot", "")},
		{"a message's turn refused", sre, sreBindingID, OwnEvent, ownCase(swap(t, firing, "- KubePodCrashLooping'", "- Kube Pod'")),
			took(handed, BindingRefused, 0)},
		{"an event's turn refused", github, githubBindingID, OwnEvent, ownBody(swap(t, opened, `"sha":"9f1c2ab"`, `"sha":"9f1c 2ab"`)),
			took(read, BindingRefused, 0)},
		{"a closing message", sre, sreBindingID, "alertmanager/resolved", nil, took(handed, BindingClosed, 0)},
		{"an event of one's own, with no expectation", github, githubBindingID, OwnEvent, ownBody(opened), took(read, BindingMatched, 0)},
		{"a Binding served without its report", withoutReport(t), githubBindingID, "github/pull_request.opened", nil, took(read, BindingMatched, 0)},
		{"a sample on an open webhook connection", github, githubConnection, "github/pull_request.draft", nil, away(read, BindingExcluded, 0, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, tc.files)
			if tc.own != nil {
				if err := s.SetEvent(*tc.own); err != nil {
					t.Fatal(err)
				}
			}
			ev := eventOf(t, stateOf(t, s, tc.open, tc.event), tc.event)
			if !ev.Ran || ev.Report == nil || ev.Report.Outcome == nil {
				t.Fatalf("event %+v; want one the engine ran", ev)
			}
			if !reflect.DeepEqual(ev.Way, tc.want) {
				t.Errorf("way %s; want %s (outcome %s)", asJSON(t, ev.Way), asJSON(t, tc.want), ev.Report.Outcome.Word)
			}
		})
	}
}

// The way is the report's alone: the expectation an event carries, or its want, does not enter it. A sample with its expect, the same
// sample run with none on the open connection, and the same body as one's own event go the same way.
func TestTheWayIsNotTheExpectations(t *testing.T) {
	files := recipeFiles(t, "webhook-github")
	s := newSession(t, files)
	sample, err := tryout.Sample("github/pull_request.opened")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetEvent(Event{Kind: EventWebhook, Body: string(sample.Body), Headers: sample.Headers}); err != nil {
		t.Fatal(err)
	}
	expected := eventOf(t, stateOf(t, s, githubBindingID, ""), sample.Name)
	onConnection := eventOf(t, stateOf(t, s, githubConnection, sample.Name), sample.Name)
	own := eventOf(t, stateOf(t, s, githubBindingID, OwnEvent), OwnEvent)
	if expected.Report.Expect == nil || onConnection.Report.Expect != nil || own.Report.Expect != nil {
		t.Fatalf("expects %+v, %+v, %+v; want the first alone", expected.Report.Expect, onConnection.Report.Expect, own.Report.Expect)
	}
	for _, other := range []EventState{onConnection, own} {
		if !reflect.DeepEqual(other.Way, expected.Way) || other.Way == nil {
			t.Errorf("way %s; want %s", asJSON(t, other.Way), asJSON(t, expected.Way))
		}
	}
}

// An event has no way when it did not run, when the engine did not run its request, and while the set does not load.
func TestNoWay(t *testing.T) {
	github := recipeFiles(t, "webhook-github")
	noBackend := withText(github, "binding.yaml", replace(t, github, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: nope}"))
	broken := withText(github, "binding.yaml", replace(t, github, "binding.yaml", "spec:", "spec: ["))
	for _, tc := range []struct {
		name  string
		files []config.File
		event string
		own   *Event
		ran   bool
	}{
		{"an event that did not run", github, "", nil, false},
		{"a request whose Binding the engine refuses", noBackend, "github/pull_request.opened", nil, true},
		{"a request whose input the engine refuses", github, OwnEvent, &Event{Kind: EventCase, Body: sampleText(t, "alertmanager/firing")}, true},
		{"a set that does not load", broken, "github/pull_request.opened", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, tc.files)
			if tc.own != nil {
				if err := s.SetEvent(*tc.own); err != nil {
					t.Fatal(err)
				}
			}
			st := stateOf(t, s, githubBindingID, tc.event)
			name := tc.event
			if name == "" {
				name = "bitbucket/pullrequest.created"
			}
			ev := eventOf(t, st, name)
			if ev.Ran != tc.ran || (ev.Ran && (ev.Report.Outcome != nil || len(ev.Report.Problems) == 0)) {
				t.Fatalf("event %+v; want ran %t, and a report of problems only when it ran", ev, tc.ran)
			}
			if ev.Way != nil {
				t.Errorf("way %s; want none", asJSON(t, ev.Way))
			}
		})
	}
}

// routeIn is the route that st gives the object id, and fails the test when st has no such object.
func routeIn(t *testing.T, st *State, id string) *Route {
	t.Helper()
	i := slices.IndexFunc(st.Objects, func(o ObjectState) bool { return o.ID == id })
	if i < 0 {
		t.Fatalf("no object %s in the set", id)
	}
	return st.Objects[i].Route
}

// Every Binding of the State has its route, whatever object is open: its connection, itself and its backend, by the engine's
// reading of its references, namespaces included, with the IDs of the set's objects. Another kind has none, and neither has a
// Binding while the set does not load, or whose connection or backend is not in the set, or is no object whose ID the set's files
// give.
func TestRoute(t *testing.T) {
	github, sre := recipeFiles(t, "webhook-github"), recipeFiles(t, "sre-triage")
	const elsewhere = "apiVersion: agentkourier.dev/v1alpha1\nkind: ChatConnection\nmetadata: {name: github, namespace: elsewhere}\n" +
		"spec: {platform: slack, credentialsSecretRef: {name: slack}, allowedNamespaces: [acme-webhooks]}\n---\n" +
		"apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: github-agent, namespace: elsewhere}\n" +
		"spec: {dialect: a2a, url: \"http://elsewhere.example\", allowedNamespaces: [acme-webhooks]}\n"
	twoNamespaces := append(slices.Clone(github), config.File{Name: "elsewhere.yaml", Data: []byte(elsewhere)})
	acrossNamespaces := withText(twoNamespaces, "binding.yaml",
		replace(t, twoNamespaces, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: github-agent, namespace: elsewhere}"))
	mergeKey := withText(github, "chatconnection.yaml", replace(t, github, "chatconnection.yaml", "metadata: {name: github, namespace: acme-webhooks}",
		"metadata: {labels: &l {name: github, namespace: acme-webhooks}, <<: *l}"))
	edited := func(from, to string) []config.File {
		return withText(github, "binding.yaml", replace(t, github, "binding.yaml", from, to))
	}
	const second = "Binding/acme-webhooks/second-reviews"
	i := slices.IndexFunc(github, func(f config.File) bool { return f.Name == "binding.yaml" })
	twoBindings := withText(github, "binding.yaml", string(github[i].Data)+"---\n"+
		replace(t, github, "binding.yaml", "name: github-reviews", "name: second-reviews"))
	webhook := &Route{Connection: githubConnection, Binding: githubBindingID, Backend: githubBackendID}
	for _, tc := range []struct {
		name     string
		files    []config.File
		open, of string
		want     *Route
	}{
		{"a webhook Binding", github, githubBindingID, githubBindingID, webhook},
		{"a Slack Binding", sre, sreBindingID, sreBindingID, &Route{Connection: sreConnection, Binding: sreBindingID, Backend: sreBackend}},
		{"objects of one name in two namespaces: the Binding's own", twoNamespaces, githubBindingID, githubBindingID, webhook},
		{"objects of one name in two namespaces: the one the reference names", acrossNamespaces, githubBindingID, githubBindingID,
			&Route{Connection: githubConnection, Binding: githubBindingID, Backend: "AgentBackend/elsewhere/github-agent"}},
		{"a connection open", github, githubConnection, githubBindingID, webhook},
		{"a backend open", github, githubBackendID, githubBindingID, webhook},
		{"nothing open", github, "", githubBindingID, webhook},
		{"two Bindings on one connection: the first", twoBindings, githubConnection, githubBindingID, webhook},
		{"two Bindings on one connection: the second", twoBindings, githubConnection, second,
			&Route{Connection: githubConnection, Binding: second, Backend: githubBackendID}},
		{"a set that does not load", edited("spec:", "spec: ["), githubBindingID, githubBindingID, nil},
		{"no connection", edited("connectionRef: {name: github}", "connectionRef: {name: nope}"), githubBindingID, githubBindingID, nil},
		{"no backend", edited("backendRef: {name: github-agent}", "backendRef: {name: nope}"), githubBindingID, githubBindingID, nil},
		{"no backend, with the connection open", edited("backendRef: {name: github-agent}", "backendRef: {name: nope}"), githubConnection,
			githubBindingID, nil},
		{"a connection whose identity comes through a merge key", mergeKey, githubBindingID, githubBindingID, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := stateOf(t, newSession(t, tc.files), tc.open, "")
			if got := routeIn(t, st, tc.of); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("route %s; want %s", asJSON(t, got), asJSON(t, tc.want))
			}
			for _, o := range st.Objects {
				if o.Kind != kindBinding && o.Route != nil {
					t.Errorf("%s, a %s, has route %s; want none", o.ID, o.Kind, asJSON(t, o.Route))
				}
				if r := o.Route; r != nil {
					for _, id := range []string{r.Connection, r.Binding, r.Backend} {
						if !slices.ContainsFunc(st.Objects, func(o ObjectState) bool { return o.ID == id }) {
							t.Errorf("the route of %s names %s, which is no object of the set", o.ID, id)
						}
					}
				}
			}
		})
	}
}

// A Binding edited while another object is open has the route of its new text in the next State: the route is the set's, not the
// open object's.
func TestTheRouteFollowsAnEditWhileAnotherObjectIsOpen(t *testing.T) {
	github := recipeFiles(t, "webhook-github")
	const elsewhere = "apiVersion: agentkourier.dev/v1alpha1\nkind: AgentBackend\nmetadata: {name: github-agent, namespace: elsewhere}\n" +
		"spec: {dialect: a2a, url: \"http://elsewhere.example\", allowedNamespaces: [acme-webhooks]}\n"
	files := append(slices.Clone(github), config.File{Name: "elsewhere.yaml", Data: []byte(elsewhere)})
	s := newSession(t, files)
	if got := routeIn(t, stateOf(t, s, githubConnection, ""), githubBindingID); got == nil || got.Backend != githubBackendID {
		t.Fatalf("route %s before the edit; want the backend %s", asJSON(t, got), githubBackendID)
	}
	change(t, s, "binding.yaml", replace(t, files, "binding.yaml", "backendRef: {name: github-agent}",
		"backendRef: {name: github-agent, namespace: elsewhere}"))
	want := &Route{Connection: githubConnection, Binding: githubBindingID, Backend: "AgentBackend/elsewhere/github-agent"}
	if got := routeIn(t, stateOf(t, s, githubConnection, ""), githubBindingID); !reflect.DeepEqual(got, want) {
		t.Errorf("route %s after the edit; want %s", asJSON(t, got), asJSON(t, want))
	}
	change(t, s, "binding.yaml", replace(t, files, "binding.yaml", "backendRef: {name: github-agent}", "backendRef: {name: nope}"))
	if got := routeIn(t, stateOf(t, s, githubConnection, ""), githubBindingID); got != nil {
		t.Errorf("route %s with no backend; want none", asJSON(t, got))
	}
}

// For every built-in sample on its recipe, with its Binding open, the way agrees with the report: it ends at the agent exactly when a
// turn would start, the Binding's stop is the outcome the sample expects with the trigger it expects, or the triggers the report
// says turned it away, and the connection read as many fields as it names, or handed the message on.
func TestEverySampleWayAgreesWithItsReport(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		t.Run(s.Name, func(t *testing.T) {
			files := recipeFiles(t, s.Recipe)
			ev := eventOf(t, stateOf(t, newSession(t, files), "Binding/"+s.Binding, ""), s.Name)
			r, w := ev.Report, ev.Way
			if r == nil || r.Expect == nil || !r.Expect.Held || w == nil || w.Binding == nil {
				t.Fatalf("report %+v, way %+v; want the sample to come to its expect, through its Binding", r, w)
			}
			conn := ConnectionStop{Did: ConnectionHandedOn}
			if s.Platform == "webhook" {
				conn = readFields(t, files)
			}
			if w.Connection != conn {
				t.Errorf("connection %+v; want %+v", w.Connection, conn)
			}
			if (w.End == StopAgent) != r.TurnStarts() || w.End == StopConnection {
				t.Errorf("the way ends at %s; a turn starts: %t", w.End, r.TurnStarts())
			}
			want := &BindingStop{Did: string(s.Expect.Outcome)}
			switch {
			case s.Expect.Outcome.TriggerTook():
				want.Triggers = []int{*s.Expect.Trigger}
			case s.Expect.Outcome == samples.OutcomeUnmatched || s.Expect.Outcome == samples.OutcomeExcluded:
				want.Triggers = []int{}
				for _, m := range r.Verdict.Why {
					want.Triggers = append(want.Triggers, m.Trigger)
				}
				if len(want.Triggers) == 0 || len(want.Triggers) != r.Verdict.TriggerCount {
					t.Errorf("the report's misses %+v; want one for each of its %d triggers", r.Verdict.Why, r.Verdict.TriggerCount)
				}
			default:
				t.Fatalf("no built-in sample expected %s when this test was written: say what its way is", s.Expect.Outcome)
			}
			if !reflect.DeepEqual(w.Binding, want) {
				t.Errorf("Binding %+v; want %+v", w.Binding, want)
			}
		})
	}
}

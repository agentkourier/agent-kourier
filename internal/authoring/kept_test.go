package authoring

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// slackBindingID is the ID of the sre-triage recipe's Binding.
const slackBindingID = "Binding/agent-kourier/sre-triage"

// openedEvent is the built-in sample github/pull_request.opened as an event of the person's own, with the connection's signature
// header beside its own: a real delivery's, which a kept event leaves out.
func openedEvent(t *testing.T) Event {
	t.Helper()
	s, err := tryout.Sample("github/pull_request.opened")
	if err != nil {
		t.Fatal(err)
	}
	headers := append(slices.Clone(s.Headers), samples.Header{Name: "x-hub-signature-256", Value: "sha256=0123456789abcdef"})
	for i := range headers {
		headers[i].Read = false
	}
	// Spaced out, as a person pastes it: a kept body is written compact.
	return Event{Kind: EventWebhook, Body: strings.ReplaceAll(string(s.Body), ",", ", "), Headers: headers}
}

// firingCase is the built-in sample alertmanager/firing's case, as an event of the person's own.
func firingCase(t *testing.T) Event {
	t.Helper()
	s, err := tryout.Sample("alertmanager/firing")
	if err != nil {
		t.Fatal(err)
	}
	return Event{Kind: EventCase, Body: string(s.Input().Case)}
}

// keep sets e as the person's own event of s and keeps it on the Binding binding as description, and fails the test on an error.
func keep(t *testing.T, s *Session, e Event, binding, description string) int64 {
	t.Helper()
	if err := s.SetEvent(e); err != nil {
		t.Fatal(err)
	}
	rev, err := s.Apply(t.Context(), revisionOf(t, s), Change{Keep: &Keep{Object: binding, Description: description}})
	if err != nil {
		t.Fatalf("keep %q: %v", description, err)
	}
	return rev
}

// examplesOf are the examples files of s, by name.
func examplesOf(s *Session) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for _, f := range s.examples {
		out[f.Name] = string(f.Data)
	}
	return out
}

// A webhook event of one's own is kept with the outcome, trigger and fields its run comes to, its body compact and the connection's
// signature header left out; it is listed first on its Binding, runs on every check, and holds.
func TestKeepAWebhookEvent(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	before := stateOf(t, s, githubBindingID, "")
	rev := keep(t, s, openedEvent(t), githubBindingID, "  a pull request opened by hand  ")
	if rev != before.Revision+1 {
		t.Errorf("the revision after a keep: %d; want %d", rev, before.Revision+1)
	}
	st := stateOf(t, s, githubBindingID, "")
	const name = "github-reviews/a-pull-request-opened-by-hand"
	if first := st.Open.Events[0]; first.Name != name || first.Source != SourceKept || !first.Expected || !first.Ran ||
		first.Event != "a pull request opened by hand" || first.Summary != "a pull request opened by hand, which trigger 0 matches" {
		t.Fatalf("the first event: %+v", first)
	}
	ev := eventOf(t, st, name)
	if ev.Report.Expect == nil || !ev.Report.Expect.Held || ev.Report.Expect.From != tryout.ExpectFromExample {
		t.Errorf("the kept event's expect: %+v", ev.Report.Expect)
	}
	if st.Counts.EventsExpected != before.Counts.EventsExpected+1 || st.Counts.EventsMissed != 0 || !st.Dirty {
		t.Errorf("counts %+v, dirty %v; want one more expected, none missed, and dirty", st.Counts, st.Dirty)
	}
	files := examplesOf(s)
	body, index := files["examples/cases/"+name+".json"], files[ExamplesIndex]
	sample, err := tryout.Sample("github/pull_request.opened")
	if err != nil {
		t.Fatal(err)
	}
	if body != string(sample.Body) {
		t.Errorf("the kept body is not the event's, compact: %q", body)
	}
	if strings.Contains(strings.ToLower(index), "x-hub-signature-256") || strings.Contains(index, "0123456789abcdef") {
		t.Errorf("the index keeps the signature header:\n%s", index)
	}
	for _, want := range []string{"name: " + name, "kind: webhook", "event: a pull request opened by hand", "binding: acme-webhooks/github-reviews",
		"name: X-GitHub-Event", "value: pull_request", "outcome: matched", "trigger: 0", "repo: acme/widgets", `number: "42"`} {
		if !strings.Contains(index, want) {
			t.Errorf("the index has no %q:\n%s", want, index)
		}
	}
	// What the page kept reads as try --examples reads it, and holds there too.
	report, err := tryout.RunExamples(t.Context(), recipeFiles(t, "webhook-github"), mustKept(t, files))
	if err != nil || len(report.Examples) != 1 || !report.Examples[0].Held {
		t.Errorf("try --examples of what was kept: %+v, %v", report, err)
	}
	if got := eventOf(t, stateOf(t, s, githubBindingID, name), name).Input; got == nil || got.Kind != EventWebhook || got.Body != body {
		t.Errorf("the kept event chosen gives its input: %+v", got)
	}
}

// mustKept reads the examples files files, by name, as try --examples reads them.
func mustKept(t *testing.T, files map[string]string) []tryout.BuiltinSample {
	t.Helper()
	m := memFS{}
	for name, data := range files {
		m[strings.TrimPrefix(name, ExamplesDir+"/")] = []byte(data)
	}
	kept, err := tryout.Kept(m)
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

// A message case of one's own is kept as a case that names the Binding and the expectation, with the trigger's extracted fields; its
// index entry names only what it is.
func TestKeepAMessageCase(t *testing.T) {
	s := newSession(t, recipeFiles(t, "sre-triage"))
	keep(t, s, firingCase(t), slackBindingID, "a firing alert of my own")
	const name = "sre-triage/a-firing-alert-of-my-own"
	files := examplesOf(s)
	c, err := samples.ParseCase([]byte(files["examples/cases/"+name+".yaml"]))
	if err != nil {
		t.Fatal(err)
	}
	if c.Binding != "agent-kourier/sre-triage" || c.Expect == nil || c.Expect.Outcome != samples.OutcomeMatched || c.Expect.Trigger == nil ||
		*c.Expect.Trigger != 0 || c.Expect.Fields["alertname"] != "KubePodCrashLooping" {
		t.Errorf("the kept case: %+v %+v", c, c.Expect)
	}
	if !strings.Contains(files[ExamplesIndex], "kind: message") || strings.Contains(files[ExamplesIndex], "expect") {
		t.Errorf("the index entry of a case holds its name, kind and event alone:\n%s", files[ExamplesIndex])
	}
	ev := eventOf(t, stateOf(t, s, slackBindingID, ""), name)
	if ev.Source != SourceKept || !ev.Report.Expect.Held {
		t.Errorf("the kept case: %+v", ev)
	}
}

// Keep refuses, and changes nothing, when there is nothing to keep, what there is cannot be kept, or the set holds as many kept events
// as it may; each refusal says why.
func TestKeepRefuses(t *testing.T) {
	webhook := func(t *testing.T, e Event) func(*Session) {
		return func(s *Session) {
			if err := s.SetEvent(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	opened := openedEvent(t)
	withHeader := opened
	withHeader.Headers = append(slices.Clone(opened.Headers), samples.Header{Name: "authorization", Value: "Bearer not-a-real-token"})
	for _, tc := range []struct {
		name        string
		recipe      string
		set         func(*Session)
		binding     string
		description string
		want        string
	}{
		{"no event of one's own", "webhook-github", func(*Session) {}, githubBindingID, "x", "there is no event of your own to keep: try one first"},
		{"a Slack message's JSON", "sre-triage", webhook(t, Event{Kind: EventSlackJSON, Body: `{"type":"message","bot_id":"B1","text":"x"}`}),
			slackBindingID, "x", "write it as a message case to keep it"},
		{"a credential header", "webhook-github", webhook(t, withHeader), githubBindingID, "x",
			"authorization is a credential header, which a kept event may not carry (Authorization, Proxy-Authorization, Cookie)"},
		{"a body that is no JSON", "webhook-github", webhook(t, Event{Kind: EventWebhook, Body: "{not json"}), githubBindingID, "x",
			"the body is not one JSON object"},
		{"a body that is a list", "webhook-github", webhook(t, Event{Kind: EventWebhook, Body: "[1, 2]"}), githubBindingID, "x",
			"the body is not one JSON object"},
		{"no description", "webhook-github", webhook(t, opened), githubBindingID, "  ", "what the event is: it is required"},
		{"a long description", "webhook-github", webhook(t, opened), githubBindingID, strings.Repeat("e", samples.MaxKeptEvent+1),
			"what the event is: at most 120 bytes, and it has 121"},
		{"a description of two lines", "webhook-github", webhook(t, opened), githubBindingID, "a\nb",
			"what the event is: one line, with no control or format character"},
		{"no such Binding", "webhook-github", webhook(t, opened), "Binding/acme-webhooks/nothing", "x", `the set has no Binding "Binding/acme-webhooks/nothing"`},
		{"a case on a webhook Binding", "webhook-github", webhook(t, firingCase(t)), githubBindingID, "x", "the event does not run on the Binding acme-webhooks/github-reviews"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSession(t, recipeFiles(t, tc.recipe))
			tc.set(s)
			rev := revisionOf(t, s)
			_, err := s.Apply(t.Context(), rev, Change{Keep: &Keep{Object: tc.binding, Description: tc.description}})
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Keep = %v; want a refusal that says %q", err, tc.want)
			}
			if revisionOf(t, s) != rev || len(examplesOf(s)) != 0 {
				t.Errorf("a refused keep changed the set: revision %d, files %q", revisionOf(t, s), examplesOf(s))
			}
		})
	}
}

// A set keeps at most samples.MaxKept events: the next is refused, and a removed one makes room.
func TestKeepAtMostMaxKept(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	for i := range samples.MaxKept {
		keep(t, s, openedEvent(t), githubBindingID, fmt.Sprintf("event %d", i))
	}
	if err := s.SetEvent(openedEvent(t)); err != nil { // a keep clears the own event
		t.Fatal(err)
	}
	_, err := s.Apply(t.Context(), revisionOf(t, s), Change{Keep: &Keep{Object: githubBindingID, Description: "one more"}})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "at most 64 kept example events") {
		t.Fatalf("the 65th keep: %v", err)
	}
	if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Unkeep: &Unkeep{Name: "github-reviews/event-0"}}); err != nil {
		t.Fatal(err)
	}
	keep(t, s, openedEvent(t), githubBindingID, "one more")
}

// A kept event that misses after a change says so, counts as a miss, and Keep what it comes to now writes what it comes to now, after
// which it holds. Removing it takes it, and its file, away.
func TestRekeepAndUnkeep(t *testing.T) {
	for _, tc := range []struct {
		recipe, binding, file, from, to string
		event                           func(*testing.T) Event
	}{
		{"webhook-github", githubBindingID, "binding.yaml", "'^(opened|reopened|synchronize|ready_for_review)$'", "'^(reopened)$'", openedEvent},
		{"sre-triage", slackBindingID, "binding.yaml", "", "", firingCase},
	} {
		t.Run(tc.recipe, func(t *testing.T) {
			files := recipeFiles(t, tc.recipe)
			s := newSession(t, files)
			keep(t, s, tc.event(t), tc.binding, "mine")
			name := strings.SplitN(tc.binding, "/", 3)[2] + "/mine"
			from, to := tc.from, tc.to
			if from == "" { // the alert's trigger reads its title: a match it no longer has makes it miss
				from, to = "FIRING", "NEVER-FIRING"
			}
			change(t, s, tc.file, replace(t, files, tc.file, from, to))
			st := stateOf(t, s, tc.binding, "")
			if ev := eventOf(t, st, name); ev.Report.Expect.Held || st.Counts.EventsMissed == 0 {
				t.Fatalf("after the change the kept event holds: %+v, counts %+v", ev.Report.Expect, st.Counts)
			}
			before := examplesOf(s)
			if _, err := s.Apply(t.Context(), st.Revision, Change{Rekeep: &Rekeep{Name: name}}); err != nil {
				t.Fatal(err)
			}
			if ev := eventOf(t, stateOf(t, s, tc.binding, ""), name); !ev.Report.Expect.Held {
				t.Errorf("after Keep what it comes to now: %+v", ev.Report.Expect)
			}
			after := examplesOf(s)
			if len(after) != len(before) {
				t.Errorf("Keep what it comes to now changed which files there are: %q", slices.Sorted(mapKeysOf(after)))
			}

			if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Unkeep: &Unkeep{Name: name}}); err != nil {
				t.Fatal(err)
			}
			if got := examplesOf(s); len(got) != 1 || !strings.Contains(got[ExamplesIndex], "samples: []") {
				t.Errorf("after a removal the files are %q", got)
			}
			if slices.ContainsFunc(stateOf(t, s, tc.binding, "").Open.Events, func(e EventState) bool { return e.Name == name }) {
				t.Error("a removed event is still listed")
			}
			for _, c := range []Change{{Unkeep: &Unkeep{Name: name}}, {Rekeep: &Rekeep{Name: name}}} {
				if _, err := s.Apply(t.Context(), revisionOf(t, s), c); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "there is no kept example event "+strconv.Quote(name)) {
					t.Errorf("%+v of an event not kept: %v", c, err)
				}
			}
		})
	}
}

// A change is one change: a keep beside any other is refused.
func TestKeepIsOneChange(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	if err := s.SetEvent(openedEvent(t)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []Change{
		{Keep: &Keep{Object: githubBindingID, Description: "x"}, Unkeep: &Unkeep{Name: "x"}},
		{Keep: &Keep{Object: githubBindingID, Description: "x"}, EmptySet: true},
		{Rekeep: &Rekeep{Name: "x"}, Unkeep: &Unkeep{Name: "x"}},
	} {
		if _, err := s.Apply(t.Context(), revisionOf(t, s), c); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "exactly one change") {
			t.Errorf("Apply(%+v) = %v", c, err)
		}
	}
}

// Kept events read at start are listed and run; ones that did not read are a problem of the page, and no event is kept meanwhile.
func TestKeptEventsReadAtStart(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	keep(t, s, openedEvent(t), githubBindingID, "read at start")
	var files []config.File
	for name, data := range examplesOf(s) {
		files = append(files, config.File{Name: name, Data: []byte(data)})
	}
	again, err := New(recipeFiles(t, "webhook-github"), Options{Examples: Examples{Files: files}})
	if err != nil {
		t.Fatal(err)
	}
	st := stateOf(t, again, githubBindingID, "")
	if ev := eventOf(t, st, "github-reviews/read-at-start"); !ev.Ran || !ev.Report.Expect.Held || st.Dirty {
		t.Errorf("an event read at start: %+v, dirty %v", ev, st.Dirty)
	}

	problem := tryout.Problem{Part: tryout.PartExamples, Message: "index.yaml: samples[0]: event is required"}
	broken, err := New(recipeFiles(t, "webhook-github"), Options{Examples: Examples{Problems: []tryout.Problem{problem}}})
	if err != nil {
		t.Fatal(err)
	}
	st = stateOf(t, broken, githubBindingID, "")
	if !slices.ContainsFunc(st.Problems, func(p Problem) bool { return p.Problem == problem }) || st.Blocked {
		t.Errorf("the problems of a set whose kept events do not read: %+v, blocked %v", st.Problems, st.Blocked)
	}
	if err := broken.SetEvent(openedEvent(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := broken.Apply(t.Context(), st.Revision, Change{Keep: &Keep{Object: githubBindingID, Description: "x"}}); !errors.Is(err, ErrRefused) ||
		!strings.Contains(err.Error(), "the kept example events in examples/ do not read") {
		t.Errorf("Keep while they do not read: %v", err)
	}

	bad := []config.File{{Name: ExamplesIndex, Data: []byte("samples: [{name: x}]\n")}}
	if _, err := New(nil, Options{Examples: Examples{Files: bad}}); !errors.Is(err, ErrRefused) {
		t.Errorf("New with kept files that do not read: %v", err)
	}
}

// A recipe that takes the set's place puts back the kept events as the directory has them, with copies of its own samples: those kept
// since are of the set replaced.
func TestReplacementDropsEventsKeptSince(t *testing.T) {
	s, err := New(nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(t.Context(), 1, Change{UseRecipe: "webhook-github"}); err != nil {
		t.Fatal(err)
	}
	keep(t, s, openedEvent(t), githubBindingID, "mine")
	if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{UseRecipe: "sre-triage"}); err != nil {
		t.Fatal(err)
	}
	if got := keptEventNames(s); !slices.Equal(got, []string{"alertmanager/firing", "alertmanager/resolved", "alertmanager/watchdog"}) {
		t.Errorf("after a replacement the kept events are %q; want the second recipe's copies alone", got)
	}
	if stateOf(t, s, "", "").Dirty != true { // the recipe itself is not saved
		t.Error("the set is not dirty")
	}
}

// quotedIndex is the examples files of n webhook events of the webhook-github recipe's Binding, each with 64 headers whose values are
// single quotes, written double-quoted: the page writes them single-quoted, each quote twice, so its index is larger than the one read.
func quotedIndex(t *testing.T, n int) []config.File {
	t.Helper()
	sample, err := tryout.Sample("github/pull_request.opened")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("samples:\n")
	files := []config.File{}
	for i := range n {
		name := fmt.Sprintf("github-reviews/e%d", i)
		fmt.Fprintf(&b, "- {name: %s, kind: webhook, event: e%d, binding: acme-webhooks/github-reviews, expect: {outcome: matched}, headers: [", name, i)
		for j := range 64 {
			fmt.Fprintf(&b, "{name: X-P%d, value: \"%s\"},", j, strings.Repeat("'", 120))
		}
		b.WriteString("]}\n")
		files = append(files, config.File{Name: "examples/cases/" + name + ".json", Data: sample.Body})
	}
	return append(files, config.File{Name: ExamplesIndex, Data: []byte(b.String())})
}

// Kept events whose index, written anew as every kept change writes it, would be past its bound are a problem at start: no kept change
// is offered, since none could be saved, and none is made.
func TestKeptEventsWhoseIndexWouldNotFit(t *testing.T) {
	files := quotedIndex(t, 64)
	index := files[len(files)-1].Data
	if len(index) > tryout.MaxKeptIndex {
		t.Fatalf("the index read is %d bytes, past the bound itself", len(index))
	}
	s, err := New(recipeFiles(t, "webhook-github"), Options{Examples: Examples{Files: files}})
	if err != nil {
		t.Fatal(err)
	}
	st := stateOf(t, s, githubBindingID, "")
	if !slices.ContainsFunc(st.Problems, func(p Problem) bool {
		return p.Part == tryout.PartExamples && strings.Contains(p.Message, "the index would be larger than 1 MiB")
	}) {
		t.Errorf("the problems: %+v", st.Problems)
	}
	if _, err := s.Apply(t.Context(), st.Revision, Change{Unkeep: &Unkeep{Name: "github-reviews/e0"}}); !errors.Is(err, ErrRefused) {
		t.Errorf("an unkeep: %v", err)
	}
	if len(examplesOf(s)) != 0 {
		t.Error("the session holds the files")
	}

	// Were they taken all the same, an unkeep, whose index is written anew, would be refused by the bound every kept change is held to.
	if s.examples, s.kept, err = newExamples(Examples{Files: files}); err != nil {
		t.Fatal(err)
	}
	s.examplesProblems = nil
	_, err = s.Apply(t.Context(), revisionOf(t, s), Change{Unkeep: &Unkeep{Name: "github-reviews/e0"}})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "the index of kept example events would be larger than 1 MiB") {
		t.Errorf("an unkeep past the index's bound: %v", err)
	}
}

// withHeaderFields is the webhook-github recipe with n more fields on its connection, X-P0 and on, each read from a header of that
// name: headers a kept event keeps.
func withHeaderFields(t *testing.T, n int) []config.File {
	t.Helper()
	files := recipeFiles(t, "webhook-github")
	var more strings.Builder
	for i := range n {
		fmt.Fprintf(&more, "      - {name: p%d, header: X-P%d}\n", i, i)
	}
	text := replace(t, files, "chatconnection.yaml", "    fields:\n", "    fields:\n"+more.String())
	for i := range files {
		if files[i].Name == "chatconnection.yaml" {
			files[i].Data = []byte(text)
		}
	}
	return files
}

// A keep that would take the index past the bound try --examples reads it to is refused, and changes nothing: the headers of webhook
// events are in it.
func TestKeepWithinTheIndexBound(t *testing.T) {
	s := newSession(t, withHeaderFields(t, 16))
	e := openedEvent(t)
	for i := range 16 {
		e.Headers = append(e.Headers, samples.Header{Name: fmt.Sprintf("X-P%d", i), Value: strings.Repeat("x", 8000)})
	}
	var err error
	for i := 0; err == nil; i++ {
		if i > samples.MaxKept {
			t.Fatal("every keep was taken")
		}
		if err = s.SetEvent(e); err != nil {
			t.Fatal(err)
		}
		rev, before := revisionOf(t, s), examplesOf(s)
		_, err = s.Apply(t.Context(), rev, Change{Keep: &Keep{Object: githubBindingID, Description: fmt.Sprintf("event %d", i)}})
		if err == nil {
			continue
		}
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "the index of kept example events would be larger than 1 MiB, the most it may be") {
			t.Errorf("keep %d: %v; want the index's bound", i, err)
		}
		if revisionOf(t, s) != rev || !maps.Equal(examplesOf(s), before) || len(before[ExamplesIndex]) > tryout.MaxKeptIndex {
			t.Error("a refused keep changed the revision or the kept events")
		}
	}
}

// A kept webhook event keeps only the headers its connection reads, for a field or the delivery, each marked read, and never the
// signature's; the page is told which it left out.
func TestKeepKeepsOnlyTheHeadersTheConnectionReads(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	e := openedEvent(t)
	e.Headers = append(e.Headers, samples.Header{Name: "X-Hub-Signature", Value: "sha1=0123"}, samples.Header{Name: "X-Api-Key", Value: "not-a-real-key"})
	keep(t, s, e, githubBindingID, "mine")
	index := examplesOf(s)[ExamplesIndex]
	for _, gone := range []string{"x-hub-signature-256", "X-Hub-Signature", "X-Api-Key", "not-a-real-key", "0123"} {
		if strings.Contains(index, gone) {
			t.Errorf("the index holds %q:\n%s", gone, index)
		}
	}
	kept := mustKept(t, examplesOf(s))
	if got := kept[0].Headers; len(got) != 2 || got[0].Name != "X-GitHub-Event" || got[1].Name != "X-GitHub-Delivery" || !got[0].Read || !got[1].Read {
		t.Errorf("the kept headers: %+v; want X-GitHub-Event and X-GitHub-Delivery, read", got)
	}
	st := stateOf(t, s, githubBindingID, "")
	if want := "Kept without x-hub-signature-256, X-Hub-Signature, X-Api-Key: a kept event keeps only the headers its connection reads for " +
		"a field or the delivery, and never the signature."; st.KeptNote != want {
		t.Errorf("the note: %q; want %q", st.KeptNote, want)
	}
	change(t, s, "binding.yaml", replace(t, recipeFiles(t, "webhook-github"), "binding.yaml", "# A pull", "# a pull"))
	if st := stateOf(t, s, githubBindingID, ""); st.KeptNote != "" {
		t.Errorf("after another change the note is %q", st.KeptNote)
	}
}

// Keep runs the event again without the headers it leaves out, and is refused when that changes what it comes to. The connection's API
// lets no field read the signature's header, so no set makes that happen: expectChange, which says how it changed, is checked here.
func TestExpectChange(t *testing.T) {
	zero, one := 0, 1
	for _, tc := range []struct {
		before, after keptExpect
		want          string
	}{
		{keptExpect{Outcome: "matched"}, keptExpect{Outcome: "unmatched"}, "it comes to unmatched, not matched"},
		{keptExpect{Outcome: "matched", Trigger: &zero}, keptExpect{Outcome: "matched", Trigger: &one}, "another trigger takes it"},
		{keptExpect{Outcome: "matched", Fields: keptFields{"a": "1", "b": "2"}}, keptExpect{Outcome: "matched", Fields: keptFields{"a": "1", "c": "2"}},
			"the fields b, c differ"},
		{keptExpect{Outcome: "matched", Fields: keptFields{"a": "1"}}, keptExpect{Outcome: "matched", Fields: keptFields{"a": "2"}}, "the fields a differ"},
	} {
		if got := expectChange(&tc.before, &tc.after); got != tc.want {
			t.Errorf("expectChange(%+v, %+v) = %q; want %q", tc.before, tc.after, got, tc.want)
		}
	}
}

// A kept event's file given at start whose name a save would not write is refused, as a save refuses it.
func TestKeptFileNamesReadAtStart(t *testing.T) {
	for _, name := range []string{"examples/cases/../../binding.yaml", "examples/cases/.hidden.json", "examples/other.yaml", "binding.yaml",
		"examples/cases/a b.json"} {
		_, err := New(recipeFiles(t, "webhook-github"), Options{Examples: Examples{Files: []config.File{{Name: name, Data: []byte("{}")}}}})
		if !errors.Is(err, ErrRefused) {
			t.Errorf("New with a kept file %q: %v; want it refused", name, err)
		}
	}
}

// The own event chosen on a Binding says what Keep would record of it (KeepAs), from its report, in a kept event's summary words:
// whether it starts a run (a trigger took it) or not, a drop and no trigger alike. An own event Keep refuses whatever it comes to (a
// body that is not one JSON object, a Slack message's JSON), an own event that did not run, one tried on a ChatConnection, and every
// other event say nothing.
func TestKeepAs(t *testing.T) {
	opened := openedEvent(t)
	closed := opened
	closed.Body = strings.Replace(opened.Body, `"action":"opened"`, `"action":"closed"`, 1)
	noChannel := opened
	noChannel.Body = `{"action": "opened", "number": 42, "pull_request": {"number": 42}}`
	array := opened
	array.Body = "[" + opened.Body + "]"
	slackJSON := Event{Kind: EventSlackJSON, Body: `{"type":"message","subtype":"channel_join","user":"U1","text":"joined","ts":"1700000000.000200"}`}
	for _, tc := range []struct {
		name  string
		event Event
		want  *KeepAs // nil: Keep refuses the event, so nothing is said of what it would record
	}{
		{"matched", opened, &KeepAs{Summary: "your webhook event, which trigger 0 matches", StartsRun: true}},
		{"unmatched", closed, &KeepAs{Summary: "your webhook event, which no trigger matches"}},
		{"unmapped", noChannel, &KeepAs{Summary: "your webhook event, which has no channel or thread the connection can use"}},
		{"a body that is not one object", array, nil},
		{"a Slack message's JSON", slackJSON, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recipe, binding, connection := "webhook-github", githubBindingID, "ChatConnection/acme-webhooks/github"
			if tc.event.Kind == EventSlackJSON {
				recipe, binding, connection = "sre-triage", slackBindingID, ""
			}
			s := newSession(t, recipeFiles(t, recipe))
			if err := s.SetEvent(tc.event); err != nil {
				t.Fatal(err)
			}
			st := stateOf(t, s, binding, OwnEvent)
			own := eventOf(t, st, OwnEvent)
			if !own.Ran || own.Report.Outcome == nil || (own.KeepAs == nil) != (tc.want == nil) || tc.want != nil && *own.KeepAs != *tc.want {
				t.Fatalf("ran %v, keepAs %+v, outcome %+v; want a run to an outcome, and keepAs %+v", own.Ran, own.KeepAs, own.Report.Outcome, tc.want)
			}
			if tc.want == nil {
				if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Keep: &Keep{Object: binding, Description: "x"}}); !errors.Is(err, ErrRefused) {
					t.Errorf("Keep of an event it says nothing of: %v", err)
				}
			}
			for _, e := range st.Open.Events {
				if e.Name != OwnEvent && e.KeepAs != nil {
					t.Errorf("%s says what Keep would record: %+v", e.Name, e.KeepAs)
				}
			}
			if own := eventOf(t, stateOf(t, s, binding, ""), OwnEvent); own.KeepAs != nil {
				t.Errorf("the own event not chosen says what Keep would record: %+v", own.KeepAs)
			}
			if connection == "" {
				return // a Slack connection runs no event of one's own
			}
			if own := eventOf(t, stateOf(t, s, connection, OwnEvent), OwnEvent); !own.Ran || own.KeepAs != nil {
				t.Errorf("the own event tried on the connection: ran %v, keepAs %+v; want it run, and no keepAs", own.Ran, own.KeepAs)
			}
		})
	}
}

// Once kept, the own event is gone: it is listed once, as the kept event, which the State names (KeptEvent) until the next change,
// for the page to choose it. It is kept with the expectation its report gave, a drop or no trigger as well as a match.
func TestKeepClearsTheOwnEvent(t *testing.T) {
	closed := openedEvent(t)
	closed.Body = strings.Replace(closed.Body, `"action":"opened"`, `"action":"closed"`, 1)
	s := newSession(t, recipeFiles(t, "webhook-github"))
	keep(t, s, closed, githubBindingID, "a pull request closed")
	const name = "github-reviews/a-pull-request-closed"
	st := stateOf(t, s, githubBindingID, OwnEvent)
	if st.KeptEvent != name {
		t.Errorf("KeptEvent %q; want %q", st.KeptEvent, name)
	}
	var names []string
	for _, e := range st.Open.Events {
		if e.Source != SourceSample {
			names = append(names, e.Name)
		}
	}
	if !slices.Equal(names, []string{name}) {
		t.Errorf("the events not built in: %q; want the kept event alone", names)
	}
	if ev := eventOf(t, st, name); ev.Summary != "a pull request closed, which no trigger matches" || ev.Report.Expect == nil || !ev.Report.Expect.Held {
		t.Errorf("the kept event: %q, expect %+v", ev.Summary, ev.Report.Expect)
	}
	if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Keep: &Keep{Object: githubBindingID, Description: "again"}}); !errors.Is(err, ErrRefused) ||
		!strings.Contains(err.Error(), "there is no event of your own to keep") {
		t.Errorf("a second keep of the same event: %v", err)
	}
	if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{Unkeep: &Unkeep{Name: name}}); err != nil {
		t.Fatal(err)
	}
	if st := stateOf(t, s, githubBindingID, ""); st.KeptEvent != "" {
		t.Errorf("KeptEvent after the next change: %q", st.KeptEvent)
	}
}

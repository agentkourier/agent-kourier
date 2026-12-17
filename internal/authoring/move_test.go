package authoring

import (
	"bytes"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// sampleEvent is the built-in sample name's webhook event as an event of the person's own.
func sampleEvent(t *testing.T, name string) Event {
	t.Helper()
	s, err := tryout.Sample(name)
	if err != nil {
		t.Fatal(err)
	}
	return Event{Kind: EventWebhook, Body: string(s.Body), Headers: slices.Clone(s.Headers)}
}

// moveTrigger moves the trigger at index from of the Binding id to index to, at the session's revision.
func moveTrigger(s *Session, t *testing.T, id string, from, to int) (int64, error) {
	t.Helper()
	path := "spec.chat.triggers[" + strconv.Itoa(from) + "]"
	return s.Apply(t.Context(), revisionOf(t, s), editOf(id, Edit{Op: MoveItem, Path: path, Value: int64(to)}))
}

// keptTrigger is the trigger the expectation of the kept event name names in s, and -1 for none.
func keptTrigger(t *testing.T, s *Session, name string) int {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.kept, func(k tryout.BuiltinSample) bool { return k.Name == name })
	if i < 0 {
		t.Fatalf("no kept event %s", name)
	}
	if s.kept[i].Expect.Trigger == nil {
		return -1
	}
	return *s.kept[i].Expect.Trigger
}

// A trigger moved in the form takes the kept example events of its Binding with it, in the same revision: their expectations name
// its new index, their summaries say it, and they still hold. The recipe's built-in expectations do not follow, and miss.
func TestMoveATriggerRenumbersItsKeptEvents(t *testing.T) {
	s := newSession(t, recipeFiles(t, "webhook-github"))
	keep(t, s, sampleEvent(t, "github/pull_request.opened"), githubBindingID, "a pull request opened")
	keep(t, s, sampleEvent(t, "github/issue_comment.mention"), githubBindingID, "a comment that mentions the agent")
	const opened, comment = "github-reviews/a-pull-request-opened", "github-reviews/a-comment-that-mentions-the-agent"
	if keptTrigger(t, s, opened) != 0 || keptTrigger(t, s, comment) != 1 {
		t.Fatalf("kept with triggers %d and %d; want 0 and 1", keptTrigger(t, s, opened), keptTrigger(t, s, comment))
	}
	before := revisionOf(t, s)
	beforeBinding := setText(t, s, "binding.yaml")

	rev, err := moveTrigger(s, t, githubBindingID, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rev != before+1 {
		t.Errorf("the revision after a move: %d; want %d, one change", rev, before+1)
	}
	if keptTrigger(t, s, opened) != 1 || keptTrigger(t, s, comment) != 0 {
		t.Errorf("after the move, kept with triggers %d and %d; want 1 and 0", keptTrigger(t, s, opened), keptTrigger(t, s, comment))
	}
	index := examplesOf(s)[ExamplesIndex]
	if !strings.Contains(index, "trigger: 1") || !strings.Contains(index, "trigger: 0") {
		t.Errorf("the index after the move:\n%s", index)
	}
	st := stateOf(t, s, githubBindingID, "")
	for name, summary := range map[string]string{opened: "a pull request opened, which trigger 1 matches",
		comment: "a comment that mentions the agent, which trigger 0 matches"} {
		ev := eventOf(t, st, name)
		if ev.Summary != summary || !ev.Ran || ev.Report.Expect == nil || !ev.Report.Expect.Held {
			t.Errorf("%s after the move: summary %q, ran %v, expect %+v; want %q and held", name, ev.Summary, ev.Ran, ev.Report.Expect, summary)
		}
	}
	for _, name := range []string{"github/pull_request.opened", "github/issue_comment.mention"} {
		if ev := eventOf(t, st, name); ev.Report == nil || ev.Report.Expect == nil || ev.Report.Expect.Held {
			t.Errorf("the built-in sample %s after the move holds: %+v; its recipe's expectation does not follow", name, ev.Report)
		}
	}

	// Moved back, the set and the kept events are as they were.
	if _, err := moveTrigger(s, t, githubBindingID, 0, 1); err != nil {
		t.Fatal(err)
	}
	if keptTrigger(t, s, opened) != 0 || keptTrigger(t, s, comment) != 1 || setText(t, s, "binding.yaml") != beforeBinding {
		t.Errorf("moved back: triggers %d and %d, the Binding as it was: %v", keptTrigger(t, s, opened), keptTrigger(t, s, comment),
			setText(t, s, "binding.yaml") == beforeBinding)
	}
	if st := stateOf(t, s, githubBindingID, ""); st.Counts.EventsMissed != 0 {
		t.Errorf("moved back, %d events missed", st.Counts.EventsMissed)
	}
}

// setText is the text of the set's file name in s.
func setText(t *testing.T, s *Session, name string) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.files, func(f config.File) bool { return f.Name == name })
	if i < 0 {
		t.Fatalf("no file %s", name)
	}
	return string(s.files[i].Data)
}

// A kept message case follows its trigger too: its case file's expectation is written anew.
func TestMoveATriggerRenumbersAKeptCase(t *testing.T) {
	s := newSession(t, recipeFiles(t, "sre-triage"))
	trigger := Map{
		{"type", "botMessage"},
		{"from", Map{{"id", "B0NEWBOT"}}},
		{"match", Map{{"title", Quoted("^Deploy (?:FAILED|PASSED)")}}},
		{"limits", Map{{"rateLimit", Map{{"maxRuns", 1}, {"per", "1h"}, {"maxConcurrent", 1}}}, {"maxRunsPerDay", 2}}},
		{"promptTemplate", Quoted("A deploy failed in {{ .Channel }}.\n")},
	}
	if _, err := s.Apply(t.Context(), revisionOf(t, s), editOf(slackBindingID, Edit{Op: AppendItem, Path: "spec.chat.triggers", Value: trigger})); err != nil {
		t.Fatal(err)
	}
	keep(t, s, firingCase(t), slackBindingID, "a firing alert")
	const name = "sre-triage/a-firing-alert"
	if _, err := moveTrigger(s, t, slackBindingID, 0, 1); err != nil {
		t.Fatal(err)
	}
	c, err := samples.ParseCase([]byte(examplesOf(s)["examples/cases/"+name+".yaml"]))
	if err != nil {
		t.Fatal(err)
	}
	if c.Expect == nil || c.Expect.Trigger == nil || *c.Expect.Trigger != 1 || c.Expect.Fields["alertname"] != "KubePodCrashLooping" {
		t.Errorf("the kept case after the move: %+v", c.Expect)
	}
	if ev := eventOf(t, stateOf(t, s, slackBindingID, ""), name); !ev.Report.Expect.Held || ev.Summary != "a firing alert, which trigger 1 matches" {
		t.Errorf("the kept case after the move: summary %q, expect %+v", ev.Summary, ev.Report.Expect)
	}
}

// Only the kept events of the Binding whose trigger moved follow it: another Binding's, a move that changes nothing in the file, and a
// move of a list that holds no trigger leave every kept file as it was.
func TestAMoveRenumbersOnlyItsBindingsKeptEvents(t *testing.T) {
	first := newSession(t, recipeFiles(t, "webhook-github"))
	keep(t, first, sampleEvent(t, "github/pull_request.opened"), githubBindingID, "mine")
	keep(t, first, sampleEvent(t, "github/pull_request.opened"), githubBindingID, "another's")
	var files []config.File
	for name, data := range examplesOf(first) {
		if name == ExamplesIndex {
			// The second entry is another Binding's, which the set does not hold.
			at := strings.LastIndex(data, "binding: "+githubBinding)
			data = data[:at] + "binding: acme-webhooks/other-reviews" + data[at+len("binding: "+githubBinding):]
		}
		files = append(files, config.File{Name: name, Data: []byte(data)})
	}
	s, err := New(recipeFiles(t, "webhook-github"), Options{Examples: Examples{Files: files}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := moveTrigger(s, t, githubBindingID, 0, 1); err != nil {
		t.Fatal(err)
	}
	if keptTrigger(t, s, "github-reviews/mine") != 1 || keptTrigger(t, s, "github-reviews/another-s") != 0 {
		t.Errorf("after the move: mine %d, another's %d; want 1 and 0", keptTrigger(t, s, "github-reviews/mine"), keptTrigger(t, s, "github-reviews/another-s"))
	}

	// A field of the connection moved: no trigger moves, and no kept file changes.
	saved := examplesOf(s)
	if _, err := s.Apply(t.Context(), revisionOf(t, s), editOf(githubConnection, Edit{Op: MoveItem, Path: "spec.webhook.fields[0]", Value: 1})); err != nil {
		t.Fatal(err)
	}
	if !equalExamples(saved, examplesOf(s)) {
		t.Error("a move of a connection's field changed the kept files")
	}

	// Two triggers alike: the move leaves the file as it was, and the kept events with it.
	text := setText(t, s, "binding.yaml")
	const dash = "      - type: webhookEvent\n"
	at, last := strings.Index(text, dash), strings.LastIndex(text, dash) // the Binding's last lines are its second trigger's
	same := text[:last] + text[at:last]
	if _, err := s.Apply(t.Context(), revisionOf(t, s), Change{ReplaceFile: &ReplaceFile{Name: "binding.yaml", Text: same}}); err != nil {
		t.Fatal(err)
	}
	saved = examplesOf(s)
	if _, err := moveTrigger(s, t, githubBindingID, 0, 1); err != nil {
		t.Fatal(err)
	}
	if setText(t, s, "binding.yaml") != same || !equalExamples(saved, examplesOf(s)) {
		t.Error("a move of two triggers alike changed the Binding's file or the kept files")
	}
}

// equalExamples says whether two sets of examples files, by name, are the same.
func equalExamples(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || !bytes.Equal([]byte(v), []byte(w)) {
			return false
		}
	}
	return true
}

// While the kept example events do not read, no trigger moves: their expectations could not follow it. The set is as it was, and an
// edit that moves no trigger is still made.
func TestNoTriggerMovesWhileTheKeptEventsDoNotRead(t *testing.T) {
	problem := tryout.Problem{Part: tryout.PartExamples, Message: "index.yaml: samples[0]: event is required"}
	s, err := New(recipeFiles(t, "webhook-github"), Options{Examples: Examples{Problems: []tryout.Problem{problem}}})
	if err != nil {
		t.Fatal(err)
	}
	text := setText(t, s, "binding.yaml")
	rev := revisionOf(t, s)
	if _, err := moveTrigger(s, t, githubBindingID, 1, 0); !errors.Is(err, ErrRefused) ||
		!strings.Contains(err.Error(), "the kept example events in examples/ do not read, so no trigger moves until they are fixed") {
		t.Errorf("a move while the kept events do not read: %v", err)
	}
	if revisionOf(t, s) != rev || setText(t, s, "binding.yaml") != text {
		t.Error("a refused move changed the set")
	}
	if _, err := s.Apply(t.Context(), rev, editOf(githubBindingID, Edit{Op: SetScalar, Path: "spec.chat.channel", Value: "acme/other"})); err != nil {
		t.Errorf("an edit that moves no trigger: %v", err)
	}
	if _, err := s.Apply(t.Context(), rev+1, editOf(githubConnection, Edit{Op: MoveItem, Path: "spec.webhook.fields[0]", Value: 1})); err != nil {
		t.Errorf("a move of a connection's field: %v", err)
	}
}

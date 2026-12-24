package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/authoring"
	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
)

// The page lists the kept example events of --config as try --examples reads them, each on its Binding, run, with what it was kept with.
func TestUIReadsTheKeptEvents(t *testing.T) {
	redirectDir(t)
	dir := keptSet(t)
	r := startUI(t, uiOptions{configDir: dir, noOpen: true}, (&fakeOpener{}).open)
	st := r.state(t, "?open=Binding/acme-webhooks/jira-triage")
	var kept []string
	for _, e := range st.Open.Events {
		if e.Source == authoring.SourceKept {
			kept = append(kept, e.Name)
			if !e.Ran || e.Report == nil || e.Report.Expect == nil || !e.Report.Expect.Held {
				t.Errorf("the kept event %s: %+v", e.Name, e)
			}
		}
	}
	if !slices.Equal(kept, []string{"jira-triage/an-issue-created", "jira-triage/a-summary-change"}) || st.Open.Events[0].Source != authoring.SourceKept {
		t.Errorf("the kept events of jira-triage: %q, listed first: %v", kept, st.Open.Events[0].Source)
	}
	if len(st.Problems) != 0 || st.Dirty {
		t.Errorf("problems %+v, dirty %v; want none, and a set as the directory holds it", st.Problems, st.Dirty)
	}
}

// Kept example events that do not read, by try's file rules, are a problem of the page, which is served all the same; the problem names
// the file and why, and nothing of the path.
func TestUIKeptEventsThatDoNotRead(t *testing.T) {
	redirectDir(t)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, examples string)
		want  string
	}{
		{"a body is a link", func(t *testing.T, examples string) {
			body := filepath.Join(examples, "cases", "jira-triage", "an-issue-created.json")
			mustDo(t, os.Rename(body, body+".real"))
			mustDo(t, os.Symlink("an-issue-created.json.real", body))
		}, "cases/jira-triage/an-issue-created.json: it is a symbolic link, which is not followed"},
		{"examples/ is a file", func(t *testing.T, examples string) {
			mustDo(t, os.RemoveAll(examples))
			mustDo(t, os.WriteFile(examples, nil, 0o600))
		}, "it is not a directory"},
		{"no index", func(t *testing.T, examples string) {
			mustDo(t, os.Remove(filepath.Join(examples, "index.yaml")))
		}, "index.yaml: no such file or directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := keptSet(t)
			tc.setup(t, filepath.Join(dir, "examples"))
			r := startUI(t, uiOptions{configDir: dir, noOpen: true}, (&fakeOpener{}).open)
			st := r.state(t, "")
			i := slices.IndexFunc(st.Problems, func(p authoring.Problem) bool { return p.Part == tryout.PartExamples })
			if i < 0 || !strings.Contains(st.Problems[i].Message, tc.want) || strings.Contains(st.Problems[i].Message, dir) {
				t.Errorf("the problems: %+v; want one of the examples that says %q, with no path", st.Problems, tc.want)
			}
		})
	}
}

// An event kept on the page is saved under examples/ of --config, where try --examples reads it and finds it holds; removed on the page,
// its file is gone after the next save.
func TestUIKeepsAnEvent(t *testing.T) {
	redirectDir(t)
	dir := filepath.Join(t.TempDir(), "kourier")
	r := startUI(t, uiOptions{configDir: dir, noOpen: true}, (&fakeOpener{}).open)
	if code, body := r.post(t, "/api/change", `{"revision": 1, "open": "", "event": "", "change": {"useRecipe": "webhook-github"}}`); code != http.StatusOK {
		t.Fatalf("use the recipe: %d %s", code, body)
	}
	sample, err := tryout.Sample("github/pull_request.opened")
	if err != nil {
		t.Fatal(err)
	}
	event, err := json.Marshal(authoring.Event{Kind: authoring.EventWebhook, Body: string(sample.Body), Headers: sample.Headers})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := r.post(t, "/api/event", string(event)); code != http.StatusOK {
		t.Fatalf("the event: %d %s", code, body)
	}
	keep := `{"revision": 2, "open": "Binding/acme-webhooks/github-reviews", "event": "own", "change": {"keep": {"object": "Binding/acme-webhooks/github-reviews", "description": "a pull request opened"}}}`
	if code, body := r.post(t, "/api/change", keep); code != http.StatusOK {
		t.Fatalf("keep: %d %s", code, body)
	}
	const name = "github-reviews/a-pull-request-opened"
	if code, body := r.post(t, "/api/save", `{"revision": 3}`); code != http.StatusOK ||
		body != `{"written":["agentbackend.yaml","binding.yaml","chatconnection.yaml","examples/cases/`+name+`.json",`+
			`"examples/cases/github/issue_comment.mention.json","examples/cases/github/pull_request.draft.json",`+
			`"examples/cases/github/pull_request.opened.json","examples/index.yaml"]}`+"\n" {
		t.Fatalf("save: %d %s", code, body)
	}
	if got := tryRun(t, "--config", dir, "--examples"); got.code != exitOK || !strings.Contains(got.stdout, name) {
		t.Errorf("try --examples of the saved directory: %+v", got)
	}

	unkeep := `{"revision": 3, "open": "", "event": "", "change": {"unkeep": {"name": "` + name + `"}}}`
	if code, body := r.post(t, "/api/change", unkeep); code != http.StatusOK {
		t.Fatalf("remove: %d %s", code, body)
	}
	if code, body := r.post(t, "/api/save", `{"revision": 4}`); code != http.StatusOK ||
		body != `{"written":["examples/cases/`+name+`.json","examples/index.yaml"]}`+"\n" {
		t.Fatalf("save of the removal: %d %s", code, body)
	}
	if _, err := os.Lstat(filepath.Join(dir, "examples", "cases", filepath.FromSlash(name)+".json")); !os.IsNotExist(err) {
		t.Errorf("the removed event's file: %v", err)
	}
	if got := tryRun(t, "--config", dir, "--examples"); got.code != exitOK {
		t.Errorf("try --examples after the removal: %+v", got)
	}
}

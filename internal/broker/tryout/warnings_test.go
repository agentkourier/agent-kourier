package tryout_test

import (
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// starterFiles are the starting texts of agent-kourier ui for a webhook connection, a Binding on it and an a2a backend: a set that
// loads, with every value a person replaces still a placeholder and a trigger with no match.
func starterFiles(t *testing.T) []config.File {
	t.Helper()
	var out []config.File
	for _, f := range configFiles(t, filepath.Join("..", "..", "authoring", "starters")) {
		switch f.Name {
		case "chatconnection-webhook.yaml", "binding-webhook.yaml", "agentbackend-a2a.yaml":
			out = append(out, f)
		}
	}
	if len(out) != 3 {
		t.Fatalf("read %d starters; want 3", len(out))
	}
	return out
}

// placeholderMessage is the message of a warning of a string that holds the placeholder ph.
func placeholderMessage(ph string) string {
	return "holds the placeholder " + ph + "; Agent Kourier takes it as written, so put your own value in its place"
}

// noMatchMessage is the message of a warning of a webhookEvent trigger with no match.
const noMatchMessage = "has no rule, so this webhookEvent trigger matches every event on the Binding's channel"

// Inspect warns of each string that holds a placeholder and of a webhookEvent trigger with no match, each in the file and document of
// its object and at its path, with its reason, in the order of the files and of the documents, and loads the set all the same.
func TestInspectWarns(t *testing.T) {
	got, err := tryout.Inspect(t.Context(), starterFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	want := []tryout.Problem{
		{Part: tryout.PartConfig, File: "agentbackend-a2a.yaml", Document: 1, Path: "spec.url", Message: placeholderMessage("REPLACE"), Reason: tryout.WarningPlaceholder},
		{Part: tryout.PartConfig, File: "binding-webhook.yaml", Document: 1, Path: "spec.chat.channel", Message: placeholderMessage("REPLACE"), Reason: tryout.WarningPlaceholder},
		{Part: tryout.PartConfig, File: "binding-webhook.yaml", Document: 1, Path: "spec.chat.triggers[0].match", Message: noMatchMessage, Reason: tryout.WarningCatchAll},
		{Part: tryout.PartConfig, File: "chatconnection-webhook.yaml", Document: 1, Path: "spec.webhook.identity", Message: placeholderMessage("REPLACE"), Reason: tryout.WarningPlaceholder},
	}
	if !reflect.DeepEqual(got.Warnings, want) {
		t.Errorf("warnings of the starters = %+v;\nwant %+v", got.Warnings, want)
	}
	if len(got.Bindings) != 1 || got.Bindings[0].Rejected != nil {
		t.Errorf("Inspect of the starters = %+v; want their one Binding, served", got.Bindings)
	}
}

// A placeholder is found in any string of any object (a list's item, a mapping's value), wherever REPLACE is in it, and named by the
// document it is in; replace in another case (replace-me, Replace) is no placeholder; a trigger with a match, or of another type, and a
// string that holds no placeholder, warn of nothing. An exclude does not take the place of a match, and the warning says what it turns
// away.
func TestWarningKinds(t *testing.T) {
	files := starterFiles(t)
	for i, f := range files {
		text := string(f.Data)
		switch f.Name {
		case "agentbackend-a2a.yaml": // a second document, after the first, whose placeholder is in a header's value
			text = strings.Replace(text, "url: http://REPLACE-ME.agents", "url: http://agent.agents", 1) + `---
apiVersion: agentkourier.dev/v1alpha1
kind: AgentBackend
metadata: {name: other, namespace: default}
spec:
  dialect: a2a
  url: http://other.agents.svc.cluster.local:8080
  headers:
    - name: X-Team
      value: team-REPLACEME
    - name: X-Note
      value: replace-me or Replace it
`
		case "binding-webhook.yaml": // a channel of its own, the first trigger with a match, and a second with only an exclude
			text = strings.Replace(text, "channel: REPLACE-ME", "channel: acme/widgets", 1)
			text = strings.Replace(text, "      - type: webhookEvent\n", "      - type: webhookEvent\n        match: {event: '^push$'}\n", 1) +
				`      - type: webhookEvent
        exclude: {event: '^ping$'}
        promptTemplate: Another event arrived. Replace-me later, or replace this line.
        limits: {rateLimit: {maxRuns: 10, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 40}
`
		case "chatconnection-webhook.yaml":
			text = strings.Replace(text, "identity: REPLACE-ME", "identity: acme-bot", 1)
		}
		files[i].Data = []byte(text)
	}
	got, err := tryout.Inspect(t.Context(), files)
	if err != nil {
		t.Fatal(err)
	}
	want := []tryout.Problem{
		{Part: tryout.PartConfig, File: "agentbackend-a2a.yaml", Document: 2, Path: "spec.headers[0].value", Message: placeholderMessage("REPLACE"), Reason: tryout.WarningPlaceholder},
		{Part: tryout.PartConfig, File: "binding-webhook.yaml", Document: 1, Path: "spec.chat.triggers[1].match",
			Message: noMatchMessage + " but those an exclude rule turns away", Reason: tryout.WarningCatchAll},
	}
	if !reflect.DeepEqual(got.Warnings, want) {
		t.Errorf("warnings = %+v;\nwant %+v", got.Warnings, want)
	}
}

// Every recipe warns only of the placeholders it holds, which its README tells the person to replace: each string that holds REPLACE,
// such as a Slack channel CREPLACE..., a bot B0REPLACEME, an agent's url at REPLACE-ME and a Teams channel 19:REPLACE-...; a recipe with
// none, such as webhook-github, has no warning. The example values that hold no REPLACE, as webhook-github's acme/widgets and the
// Teams recipe's GUIDs, are not placeholders. No recipe has a webhookEvent trigger with no match.
func TestRecipesWarnOfTheirPlaceholders(t *testing.T) {
	want := map[string][]string{
		"custom-bot-trigger": {"agentbackend.yaml#1 spec.url", "binding.yaml#1 spec.chat.channel", "binding.yaml#1 spec.chat.triggers[0].from.id"},
		"docs-agent":         {"binding.yaml#1 spec.chat.channel"},
		"echo-agent":         {"binding.yaml#1 spec.chat.channel"},
		"prompt-agent":       {"binding.yaml#1 spec.chat.channel"},
		"prompt-agent-teams": {"binding.yaml#1 spec.chat.channel"},
		"sre-triage":         {"binding.yaml#1 spec.chat.channel", "binding.yaml#1 spec.chat.triggers[0].from.id"},
		"webhook-bitbucket":  {"agentbackend.yaml#1 spec.url"},
		"webhook-github":     nil,
		"webhook-jira":       {"agentbackend.yaml#1 spec.url"},
		"webhook-linear":     {"agentbackend.yaml#1 spec.url"},
	}
	dirs, err := filepath.Glob(filepath.Join("..", "..", "..", "examples", "recipes", "*", "kourier"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != len(want) {
		t.Fatalf("found %d recipes; the test lists %d", len(dirs), len(want))
	}
	for _, dir := range dirs {
		name := filepath.Base(filepath.Dir(dir))
		t.Run(name, func(t *testing.T) {
			got, err := tryout.Inspect(t.Context(), configFiles(t, dir))
			if err != nil {
				t.Fatal(err)
			}
			var at []string
			for _, w := range got.Warnings {
				if w.Part != tryout.PartConfig || w.Reason != tryout.WarningPlaceholder || !strings.HasPrefix(w.Message, "holds the placeholder ") {
					t.Errorf("warning %+v: want a placeholder in the config", w)
				}
				at = append(at, w.File+"#"+strconv.Itoa(w.Document)+" "+w.Path)
			}
			wanted, ok := want[name]
			if !ok {
				t.Fatalf("the test does not list recipe %s", name)
			}
			if !reflect.DeepEqual(at, wanted) {
				t.Errorf("warnings at %q; want %q", at, wanted)
			}
			if got.Warnings == nil {
				t.Error("warnings are null; want [] for none")
			}
		})
	}
}

// Run's report carries the set's warnings beside the run, which they do not change: the GitHub recipe with a placeholder put in its
// backend's url still matches its sample, as expected. A set with none has [], and a report of problems carries none.
func TestRunReportsWarnings(t *testing.T) {
	files := configFiles(t, githubRecipe)
	for i, f := range files {
		if f.Name == "agentbackend.yaml" {
			text := string(f.Data)
			files[i].Data = []byte(strings.Replace(text, "url: http://", "url: http://REPLACE-ME.", 1))
			if string(files[i].Data) == text {
				t.Fatal("the GitHub recipe's backend has no url: http:// to put a placeholder in")
			}
		}
	}
	r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: files, Input: sample(t, "github/pull_request.opened")})
	if err != nil {
		t.Fatal(err)
	}
	want := []tryout.Problem{{Part: tryout.PartConfig, File: "agentbackend.yaml", Document: 1, Path: "spec.url", Message: placeholderMessage("REPLACE"),
		Reason: tryout.WarningPlaceholder}}
	if !reflect.DeepEqual(r.Warnings, want) || r.Expect == nil || !r.Expect.Held || !r.TurnStarts() {
		t.Errorf("report = warnings %+v, expect %+v; want the placeholder's warning, and the sample as expected", r.Warnings, r.Expect)
	}

	r, err = tryout.Run(t.Context(), tryout.RunRequest{Config: configFiles(t, githubRecipe), Input: sample(t, "github/pull_request.opened")})
	if err != nil {
		t.Fatal(err)
	}
	if r.Warnings == nil || len(r.Warnings) != 0 {
		t.Errorf("warnings of a finished set = %#v; want []", r.Warnings)
	}
	if p := tryout.ProblemReport(&tryout.InputError{Problems: []tryout.Problem{{Part: tryout.PartInput, Message: "x"}}}); p.Warnings == nil || len(p.Warnings) != 0 {
		t.Errorf("warnings of a report of problems = %#v; want []", p.Warnings)
	}
}

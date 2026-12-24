package samples_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/agentkourier/agent-kourier/internal/samples"
)

// listing is the sample set, in its order, as try --samples lists it: name, recipe, kind and what it shows; and what the event is,
// alone, the start of what it shows.
var listing = []struct{ name, recipe, kind, summary, event string }{
	{"alertmanager/firing", "sre-triage", "message", "a FIRING alert that trigger 0 matches", "a FIRING alert"},
	{"alertmanager/resolved", "sre-triage", "message", "the RESOLVED post that closes the alert's thread", "the RESOLVED post"},
	{"alertmanager/watchdog", "sre-triage", "message", "the Watchdog alert, which an exclude rule turns away", "the Watchdog alert"},
	{"ci/pipeline.failed", "custom-bot-trigger", "message", "a failed pipeline that trigger 0 matches", "a failed pipeline"},
	{"ci/retry.scheduled", "custom-bot-trigger", "message", "a retry notice, which an exclude rule turns away", "a retry notice"},
	{"github/pull_request.opened", "webhook-github", "webhook", "a pull request opened, which starts a review", "a pull request opened"},
	{"github/pull_request.draft", "webhook-github", "webhook", "a draft pull request, which an exclude rule turns away", "a draft pull request"},
	{"github/issue_comment.mention", "webhook-github", "webhook", "a comment that mentions the agent, which trigger 1 matches", "a comment that mentions the agent"},
	{"bitbucket/pullrequest.created", "webhook-bitbucket", "webhook", "a pull request created, which starts a review", "a pull request created"},
	{"bitbucket/pullrequest.draft", "webhook-bitbucket", "webhook", "a draft pull request, which an exclude rule turns away", "a draft pull request"},
	{"bitbucket/pullrequest.comment_created", "webhook-bitbucket", "webhook", "a comment that mentions the agent, which trigger 1 matches", "a comment that mentions the agent"},
	{"jira/issue_created", "webhook-jira", "webhook", "an issue created, which trigger 0 matches", "an issue created"},
	{"jira/issue_updated.summary", "webhook-jira", "webhook", "a summary change, which trigger 1 matches", "a summary change"},
	{"jira/issue_updated.other", "webhook-jira", "webhook", "a change to another field, which no trigger matches", "a change to another field"},
	{"linear/issue.create", "webhook-linear", "webhook", "an issue created, which trigger 0 matches", "an issue created"},
	{"linear/issue.update.description", "webhook-linear", "webhook", "a description change, which trigger 1 matches", "a description change"},
	{"linear/issue.update.title", "webhook-linear", "webhook", "a title change, which no trigger matches", "a title change"},
	{"linear/comment.create", "webhook-linear", "webhook", "a comment that mentions the agent, which trigger 2 matches", "a comment that mentions the agent"},
}

func all(t *testing.T) []samples.Sample {
	t.Helper()
	got, err := samples.All()
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	return got
}

func TestAllIsTheListedSet(t *testing.T) {
	got := all(t)
	if len(got) != len(listing) {
		t.Fatalf("All() has %d samples; want %d", len(got), len(listing))
	}
	for i, want := range listing {
		s := got[i]
		if s.Name != want.name || s.Recipe != want.recipe || string(s.Kind) != want.kind || s.Summary != want.summary || s.Event != want.event {
			t.Errorf("sample %d = %s %s %s %q %q; want %s %s %s %q %q", i, s.Name, s.Recipe, s.Kind, s.Summary, s.Event,
				want.name, want.recipe, want.kind, want.summary, want.event)
		}
		if integration, _, _ := strings.Cut(want.name, "/"); s.Integration != integration {
			t.Errorf("%s: integration %q; want %q", s.Name, s.Integration, integration)
		}
	}
}

// Every sample says what its event is, alone, and what it shows starts with that: the rest is what its recipe's Binding does with it,
// which is true of that Binding only.
func TestEverySampleSaysWhatItsEventIs(t *testing.T) {
	for _, s := range all(t) {
		if s.Event == "" || !strings.HasPrefix(s.Summary, s.Event) {
			t.Errorf("%s: event %q, summary %q; want an event that the summary starts with", s.Name, s.Event, s.Summary)
		}
	}
}

// What a summary says the Binding does is in plain words: a trigger matches the event, an exclude rule turns it away, no trigger
// matches it. Neither a trigger that "takes" an event nor "the exclude", as a noun, is said.
func TestEverySummarySaysTheOutcomeInPlainWords(t *testing.T) {
	jargon := regexp.MustCompile(`\btakes\b|\bthe exclude\b`)
	for _, s := range all(t) {
		if m := jargon.FindString(s.Summary); m != "" {
			t.Errorf("%s: summary %q says %q", s.Name, s.Summary, m)
		}
	}
}

// Every sample names its Binding and carries an expect, and that expect names the fields: for a webhook event, those the
// connection decodes; for a message a trigger takes, those it extracts.
func TestEverySampleHasItsBindingAndExpect(t *testing.T) {
	for _, s := range all(t) {
		if ns, name, ok := strings.Cut(s.Binding, "/"); !ok || ns == "" || name == "" {
			t.Errorf("%s: binding %q is not namespace/name", s.Name, s.Binding)
		}
		if s.Expect.Outcome == "" {
			t.Errorf("%s: no expect", s.Name)
		}
		named := s.Kind == samples.KindWebhook || s.Expect.Outcome.TriggerTook()
		if named && len(s.Expect.Fields) == 0 {
			t.Errorf("%s: the expect names no fields", s.Name)
		}
		if s.Expect.Outcome.TriggerTook() && s.Expect.Trigger == nil {
			t.Errorf("%s: the expect of an input a trigger takes names no trigger", s.Name)
		}
	}
}

func TestMessageSamplesAreParsedCases(t *testing.T) {
	for _, s := range all(t) {
		if s.Kind != samples.KindMessage {
			continue
		}
		if s.File != "cases/"+s.Name+".yaml" {
			t.Errorf("%s: file %s", s.Name, s.File)
		}
		c, err := samples.ParseCase(s.Data)
		if err != nil {
			t.Errorf("%s: %v", s.Name, err)
			continue
		}
		if s.Case == nil || s.Case.Name == "" || s.Case.Binding != s.Binding || s.Case.Expect == nil {
			t.Errorf("%s: case %+v; want a name, the sample's binding and an expect", s.Name, s.Case)
			continue
		}
		if c.Binding != s.Binding || c.Expect.Flag() != s.Expect.Flag() || s.Headers != nil || s.Builder != nil {
			t.Errorf("%s: the sample does not carry its case's binding and expect alone", s.Name)
		}
	}
}

func TestWebhookSamplesAreOneCompactJSONObject(t *testing.T) {
	for _, s := range all(t) {
		if s.Kind != samples.KindWebhook {
			continue
		}
		if s.File != "cases/"+s.Name+".json" || s.Case != nil {
			t.Errorf("%s: file %s, case %v", s.Name, s.File, s.Case)
		}
		var obj map[string]any
		if err := json.Unmarshal(s.Data, &obj); err != nil {
			t.Errorf("%s: the body is not one JSON object: %v", s.Name, err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, s.Data); err != nil || !bytes.Equal(compact.Bytes(), s.Data) {
			t.Errorf("%s: the body is not compact, on one line with no newline after it", s.Name)
		}
		if len(s.Headers) == 0 || s.Builder == nil || s.Builder.Type == "" || len(s.Builder.Args) == 0 {
			t.Errorf("%s: headers %v, builder %+v; want the service's headers and the builder of its body", s.Name, s.Headers, s.Builder)
		}
	}
}

// The index and the files under cases/ match one to one.
func TestEveryFileIsASample(t *testing.T) {
	files := map[string]bool{}
	for _, s := range all(t) {
		files[s.File] = true
	}
	err := fs.WalkDir(os.DirFS("."), "cases", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !files[p] {
			t.Errorf("%s is no sample of index.yaml", p)
		}
		delete(files, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for f := range files {
		t.Errorf("%s is in index.yaml and not under cases/", f)
	}
}

func TestLookup(t *testing.T) {
	s, err := samples.Lookup("github/pull_request.opened")
	if err != nil || s.Name != "github/pull_request.opened" || s.Binding != "acme-webhooks/github-reviews" || s.Expect.Flag() != "matched:0" {
		t.Errorf("Lookup = %+v, %v", s, err)
	}
	if want := []samples.Header{{Name: "X-GitHub-Event", Value: "pull_request", Read: true},
		{Name: "X-GitHub-Delivery", Value: "3c0c2a20-0000-4000-8000-000000000042"}}; !slices.Equal(s.Headers, want) {
		t.Errorf("headers %v; want %v", s.Headers, want)
	}
	if _, err := samples.Lookup("github/nope"); !errors.Is(err, samples.ErrNotFound) {
		t.Errorf("Lookup of no sample: %v; want ErrNotFound", err)
	}
}

// A caller that changes a sample changes its own copy only.
func TestSamplesAreCopies(t *testing.T) {
	s, err := samples.Lookup("alertmanager/firing")
	if err != nil {
		t.Fatal(err)
	}
	s.Data[0], s.Case.Message.Title, s.Expect.Fields["state"] = '!', "x", "x"
	again, err := samples.Lookup("alertmanager/firing")
	if err != nil {
		t.Fatal(err)
	}
	if again.Data[0] == '!' || again.Case.Message.Title == "x" || again.Expect.Fields["state"] == "x" {
		t.Error("a change to a sample reached the next caller")
	}
}

// The rules that keep internal identifiers out of public text (hack/docs/contentcheck), and a Slack ID that is not a
// placeholder. Sample text is printed to authors and copied into their files.
var internalText = []struct {
	re  *regexp.Regexp
	why string
}{
	{regexp.MustCompile(`\b[A-Z]{2}-(?:\d\w*|F)\b|\bH\d?-\d\w*`), "a work-package, plan or gate ID"},
	{regexp.MustCompile(`\bD\d{2}\b`), "a decision ID"},
	{regexp.MustCompile(`\bR\d{1,2}\b`), "a risk ID"},
	{regexp.MustCompile(`\btasks/`), "a path into tasks/"},
	{regexp.MustCompile(`/Users/`), "a home path"},
	{regexp.MustCompile(`\b[BCDGTUW]0[A-Z0-9]{6,}\b`), "a Slack ID that is not a placeholder"},
}

func TestSampleTextHoldsNoInternalIdentifier(t *testing.T) {
	rules := internalText
	if p := os.Getenv("CONTENTCHECK_WORKSPACE"); p != "" {
		rules = append(rules, struct {
			re  *regexp.Regexp
			why string
		}{regexp.MustCompile(p), "a workspace identifier"})
	} else {
		t.Log("CONTENTCHECK_WORKSPACE is unset: the workspace rule does not run")
	}
	err := fs.WalkDir(os.DirFS("."), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (p != "index.yaml" && !strings.HasPrefix(p, "cases/")) {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, r := range rules {
			for _, m := range r.re.FindAllString(string(data), -1) {
				if !strings.Contains(m, "REPLACE") {
					t.Errorf("%s holds %q, %s", p, m, r.why)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The package is in the binary: it may import neither testing nor the Slack adapter.
func TestImportsNeitherTestingNorSlack(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", ".")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == "testing" || strings.HasSuffix(dep, "/internal/chat/slack") || strings.HasPrefix(dep, "github.com/slack-go/") {
			t.Errorf("internal/samples is built from %s", dep)
		}
	}
}

// index is a valid index of one sample of each kind, for the refusal cases below.
const index = `samples:
  - name: am/firing
    kind: message
    event: s
    recipe: r
    summary: s
  - name: gh/opened
    kind: webhook
    event: s
    recipe: r
    summary: s
    binding: ns/b
    headers: [{name: X-Event, value: opened}]
    expect: {outcome: excluded, fields: {a: "1"}}
    builder: {type: T, args: {A: 1}}
`

const msgCase = "name: a case\nbinding: ns/b\nmessage: {bot: B1, title: t}\nexpect: {outcome: excluded}\n"

func fsWith(idx, msg, body string) fstest.MapFS {
	m := fstest.MapFS{"index.yaml": {Data: []byte(idx)}}
	if msg != "" {
		m["cases/am/firing.yaml"] = &fstest.MapFile{Data: []byte(msg)}
	}
	if body != "" {
		m["cases/gh/opened.json"] = &fstest.MapFile{Data: []byte(body)}
	}
	return m
}

func TestLoadRefusesABrokenSet(t *testing.T) {
	if got, err := samples.LoadFS(fsWith(index, msgCase, `{"a":1}`)); err != nil || len(got) != 2 {
		t.Fatalf("LoadFS of the valid set = %d samples, %v", len(got), err)
	}
	tests := []struct {
		name           string
		idx, msg, body string
		want           string
	}{
		{"an unknown index key", index + "extra: 1\n", msgCase, `{}`, "extra: unknown field"},
		{"an unknown entry key", strings.Replace(index, "recipe: r\n    summary: s\n  - name: gh", "recipe: r\n    blurb: s\n  - name: gh", 1), msgCase, `{}`, "samples[0].blurb: unknown field"},
		{"no samples", "samples: []\n", "", "", "at least one sample"},
		{"a repeated name", strings.Replace(index, "gh/opened", "am/firing", 1), msgCase, `{}`, `"am/firing" is used by an earlier sample`},
		{"a name with no integration", strings.Replace(index, "gh/opened", "opened", 1), msgCase, `{}`, `name "opened" must be <integration>/<event>`},
		{"a name with a path", strings.Replace(index, "gh/opened", "gh/../opened", 1), msgCase, `{}`, "must be <integration>/<event>"},
		{"an unknown kind", strings.Replace(index, "kind: message", "kind: email", 1), msgCase, `{}`, `kind "email" must be message or webhook`},
		{"no recipe", strings.Replace(index, "recipe: r\n    summary: s\n  - name: gh", "recipe: ''\n    summary: s\n  - name: gh", 1), msgCase, `{}`, "samples[0]: recipe is required"},
		{"no summary", strings.Replace(index, "summary: s\n    binding", "summary: ''\n    binding", 1), msgCase, `{}`, "samples[1]: summary is required"},
		{"no event", strings.Replace(index, "kind: webhook\n    event: s\n", "kind: webhook\n", 1), msgCase, `{}`, "samples[1]: event is required"},
		{"a summary that does not start with the event", strings.Replace(index, "kind: message\n    event: s\n", "kind: message\n    event: t\n", 1), msgCase, `{}`,
			`samples[0]: summary "s" must start with the event, "t"`},
		{"no message file", index, "", `{}`, "cases/am/firing.yaml"},
		{"no body file", index, msgCase, "", "cases/gh/opened.json"},
		{"a broken case", index, "message: {user: U1, text: hi}\n", `{}`, "cases/am/firing.yaml: message.user"},
		{"a case with no binding", index, strings.Replace(msgCase, "binding: ns/b\n", "", 1), `{}`, "cases/am/firing.yaml: binding: is required"},
		{"a case with no name", index, strings.Replace(msgCase, "name: a case\n", "", 1), `{}`, "cases/am/firing.yaml: name: is required"},
		{"a case with no expect", index, strings.Replace(msgCase, "expect: {outcome: excluded}\n", "", 1), `{}`, "cases/am/firing.yaml: expect: is required"},
		{"a message entry with a binding", strings.Replace(index, "kind: message\n", "kind: message\n    binding: ns/b\n", 1), msgCase, `{}`, "samples[0]: a message sample's binding, headers, expect and builder are in its case"},
		{"a webhook body that is an array", index, msgCase, `[1]`, "cases/gh/opened.json: the body must be one JSON object"},
		{"a webhook body that is not JSON", index, msgCase, `{`, "the body must be one JSON object"},
		{"two webhook bodies in one file", index, msgCase, `{}{}`, "the body must be one JSON object"},
		{"a webhook body that is not compact", index, msgCase, "{\"a\": 1}", "the body must be compact"},
		{"a webhook body with a newline after it", index, msgCase, "{}\n", "the body must be compact"},
		{"a webhook entry with no binding", strings.Replace(index, "    binding: ns/b\n", "", 1), msgCase, `{}`, `samples[1]: binding "" must be namespace/name`},
		{"a webhook entry with no headers", strings.Replace(index, "    headers: [{name: X-Event, value: opened}]\n", "", 1), msgCase, `{}`, "samples[1]: headers: at least one is required"},
		{"a bad header name", strings.Replace(index, "X-Event", "X Event", 1), msgCase, `{}`, `samples[1]: headers[0]: "X Event" is not a header name`},
		{"a header value with a newline", strings.Replace(index, "value: opened", `value: "a\nb"`, 1), msgCase, `{}`, "samples[1]: headers[0]: the value of X-Event holds a control character"},
		{"a webhook entry with no expect", strings.Replace(index, "    expect: {outcome: excluded, fields: {a: \"1\"}}\n", "", 1), msgCase, `{}`, "samples[1]: expect: is required"},
		{"a webhook expect with an unknown outcome", strings.Replace(index, "outcome: excluded", "outcome: own", 1), msgCase, `{}`, `samples[1]: expect.outcome: "own" must be one of ` + webhookWords},
		{"a webhook expect of a close, which is a message's", strings.Replace(index, "outcome: excluded", "outcome: closed", 1), msgCase, `{}`, `samples[1]: expect.outcome: "closed" must be one of ` + webhookWords},
		{"a webhook trigger on an excluded event", strings.Replace(index, "outcome: excluded", "outcome: excluded, trigger: 0", 1), msgCase, `{}`, "samples[1]: expect: a trigger goes only with matched"},
		{"a webhook entry with no builder", strings.Replace(index, "    builder: {type: T, args: {A: 1}}\n", "", 1), msgCase, `{}`, "samples[1]: builder: a type and its args are required"},
		{"a builder with no args", strings.Replace(index, "builder: {type: T, args: {A: 1}}", "builder: {type: T}", 1), msgCase, `{}`, "samples[1]: builder: a type and its args are required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := samples.LoadFS(fsWith(tt.idx, tt.msg, tt.body))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("LoadFS error = %v; want one containing %q", err, tt.want)
			}
		})
	}
}

// The embedded firing sample is the case that try --print-sample alertmanager/firing writes, byte for byte.
func TestFiringSampleIsTheDocumentedCase(t *testing.T) {
	const want = `name: a firing alert
binding: agent-kourier/sre-triage
message:
  bot: B0REPLACEME
  title: 'FIRING (1) - KubePodCrashLooping'
  link: 'https://alertmanager.example.com/#/alerts?receiver=slack-critical'
  fallback: '[FIRING:1] KubePodCrashLooping shop (checkout-7d9f8b6c5-x2x4k critical) | https://alertmanager.example.com/#/alerts?receiver=slack-critical'
expect:
  outcome: matched
  trigger: 0
  fields: {state: FIRING, alertname: KubePodCrashLooping, key: KubePodCrashLooping shop}
`
	s, err := samples.Lookup("alertmanager/firing")
	if err != nil {
		t.Fatal(err)
	}
	if string(s.Data) != want || path.Base(s.File) != "firing.yaml" {
		t.Errorf("alertmanager/firing is\n%s\nwant\n%s", s.Data, want)
	}
}

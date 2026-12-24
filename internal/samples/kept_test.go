package samples_test

import (
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/agentkourier/agent-kourier/internal/samples"
)

// keptIndex is a valid index of kept example events: a webhook event with a header, one with none, and a message case.
const keptIndex = `samples:
  - name: github-reviews/a-release-published
    kind: webhook
    event: a release published
    binding: acme-webhooks/github-reviews
    headers: [{name: X-GitHub-Event, value: release}]
    expect: {outcome: matched, trigger: 2, fields: {event: release}}
  - name: jira-triage/an-issue-moved
    kind: webhook
    event: an issue moved
    binding: acme-webhooks/jira-triage
    expect: {outcome: unmatched, fields: {issue: OPS-7}}
  - name: ci-failures/a-flaky-test
    kind: message
    event: a flaky test
`

// keptCase is the message case of ci-failures/a-flaky-test. A kept case needs no name: its index entry's event says what it is.
const keptCase = "binding: agent-kourier/ci-failures\nmessage: {bot: B1, title: t}\nexpect: {outcome: excluded}\n"

func keptFS(idx string) fstest.MapFS {
	return fstest.MapFS{
		"index.yaml": {Data: []byte(idx)},
		"cases/github-reviews/a-release-published.json": {Data: []byte(`{"action":"published"}`)},
		"cases/jira-triage/an-issue-moved.json":         {Data: []byte(`{"issue":{"key":"OPS-7"}}`)},
		"cases/ci-failures/a-flaky-test.yaml":           {Data: []byte(keptCase)},
	}
}

func TestLoadKeptReadsASet(t *testing.T) {
	got, err := samples.LoadKept(keptFS(keptIndex))
	if err != nil {
		t.Fatalf("LoadKept: %v", err)
	}
	want := []struct{ name, kind, binding, event, summary, file, expect string }{
		{"github-reviews/a-release-published", "webhook", "acme-webhooks/github-reviews", "a release published",
			"a release published, which trigger 2 matches", "cases/github-reviews/a-release-published.json", "matched:2"},
		{"jira-triage/an-issue-moved", "webhook", "acme-webhooks/jira-triage", "an issue moved",
			"an issue moved, which no trigger matches", "cases/jira-triage/an-issue-moved.json", "unmatched"},
		{"ci-failures/a-flaky-test", "message", "agent-kourier/ci-failures", "a flaky test",
			"a flaky test, which an exclude rule turns away", "cases/ci-failures/a-flaky-test.yaml", "excluded"},
	}
	if len(got) != len(want) {
		t.Fatalf("LoadKept read %d events; want %d", len(got), len(want))
	}
	for i, w := range want {
		s := got[i]
		if s.Name != w.name || string(s.Kind) != w.kind || s.Binding != w.binding || s.Event != w.event || s.Summary != w.summary ||
			s.File != w.file || s.Expect.Flag() != w.expect || s.Recipe != "" || s.Builder != nil {
			t.Errorf("event %d = %+v; want %+v", i, s, w)
		}
	}
	if got[0].Expect.Fields["event"] != "release" || len(got[0].Headers) != 1 || got[1].Headers != nil || got[2].Case == nil {
		t.Errorf("the events do not carry their fields, headers and case: %+v", got)
	}
}

// A set may keep no event: its index lists none.
func TestLoadKeptTakesAnEmptyIndex(t *testing.T) {
	got, err := samples.LoadKept(fstest.MapFS{"index.yaml": {Data: []byte("samples: []\n")}})
	if err != nil || len(got) != 0 {
		t.Errorf("LoadKept of an empty index = %v, %v; want none and no error", got, err)
	}
}

// keptEntries is an index of n webhook events, each with its body in fsys.
func keptEntries(n int) fstest.MapFS {
	var b strings.Builder
	fsys := fstest.MapFS{}
	b.WriteString("samples:\n")
	for i := range n {
		name := fmt.Sprintf("b/e%d", i)
		fmt.Fprintf(&b, "  - {name: %s, kind: webhook, event: e, binding: ns/b, expect: {outcome: unmatched}}\n", name)
		fsys["cases/"+name+".json"] = &fstest.MapFile{Data: []byte(`{}`)}
	}
	fsys["index.yaml"] = &fstest.MapFile{Data: []byte(b.String())}
	return fsys
}

func TestLoadKeptHoldsAtMost64(t *testing.T) {
	if got, err := samples.LoadKept(keptEntries(samples.MaxKept)); err != nil || len(got) != samples.MaxKept {
		t.Errorf("LoadKept of %d events = %d, %v", samples.MaxKept, len(got), err)
	}
	_, err := samples.LoadKept(keptEntries(samples.MaxKept + 1))
	if err == nil || !strings.Contains(err.Error(), "index.yaml: samples: at most 64 kept example events, and it lists 65") {
		t.Errorf("LoadKept of %d events: %v; want the bound named", samples.MaxKept+1, err)
	}
}

func TestLoadKeptRefusesABrokenSet(t *testing.T) {
	webhookEntry := "    binding: acme-webhooks/github-reviews\n"
	tests := []struct {
		name string
		idx  string
		body string // the first event's body, when not the valid one
		want string
	}{
		{"a summary", strings.Replace(keptIndex, "event: a release published\n", "event: a release published\n    summary: a release published, which starts a review\n", 1), "",
			"samples[0]: summary: a kept example event's summary is made from its event and expect; remove it"},
		{"a recipe", strings.Replace(keptIndex, webhookEntry, webhookEntry+"    recipe: webhook-github\n", 1), "",
			"samples[0]: recipe: a kept example event has none"},
		{"a builder", strings.Replace(keptIndex, webhookEntry, webhookEntry+"    builder: {type: T, args: {A: 1}}\n", 1), "",
			"samples[0]: builder: a kept example event has none"},
		{"a name with no Binding part", strings.Replace(keptIndex, "github-reviews/a-release-published", "a-release-published", 1), "",
			`samples[0]: name "a-release-published" must be <binding>/<event>`},
		{"a name with a path", strings.Replace(keptIndex, "github-reviews/a-release-published", "github-reviews/../x", 1), "",
			`samples[0]: name "github-reviews/../x" must be <binding>/<event>`},
		{"a name in upper case", strings.Replace(keptIndex, "github-reviews/a-release-published", "GitHub/x", 1), "",
			"must be <binding>/<event>"},
		{"a repeated name", strings.Replace(keptIndex, "jira-triage/an-issue-moved", "github-reviews/a-release-published", 1), "",
			`samples[1]: name "github-reviews/a-release-published" is used by an earlier sample`},
		{"no event", strings.Replace(keptIndex, "    event: a release published\n", "", 1), "", "samples[0]: event is required"},
		{"an event of 121 bytes", strings.Replace(keptIndex, "event: a release published", "event: "+strings.Repeat("e", samples.MaxKeptEvent+1), 1), "",
			"samples[0]: event: at most 120 bytes, and it has 121"},
		{"an event of two lines", strings.Replace(keptIndex, "event: a release published", `event: "a release\npublished"`, 1), "",
			"samples[0]: event: one line, with no control or format character"},
		{"an event of spaces", strings.Replace(keptIndex, "event: a release published", `event: "   "`, 1), "", "samples[0]: event is required"},
		{"an event with a line separator", strings.Replace(keptIndex, "event: a release published", `event: "a release\u2028published"`, 1), "",
			"samples[0]: event: one line, with no control or format character"},
		{"an event with a paragraph separator", strings.Replace(keptIndex, "event: a release published", `event: "a release\u2029published"`, 1), "",
			"samples[0]: event: one line, with no control or format character"},
		{"an event with a format character", strings.Replace(keptIndex, "event: a release published", `event: "a release\u200bpublished"`, 1), "",
			"samples[0]: event: one line, with no control or format character"},
		{"a name that differs only in case", strings.Replace(keptIndex, "jira-triage/an-issue-moved", "github-reviews/A-Release-Published", 1), "",
			`samples[1]: name "github-reviews/A-Release-Published" differs only in case from "github-reviews/a-release-published", an earlier sample's`},
		{"a webhook event with no Binding", strings.Replace(keptIndex, webhookEntry, "", 1), "", `samples[0]: binding "" must be namespace/name`},
		{"a webhook event with no expect", strings.Replace(keptIndex, "    expect: {outcome: matched, trigger: 2, fields: {event: release}}\n", "", 1), "",
			"samples[0]: expect: is required"},
		{"a message event with its Binding in the index", strings.Replace(keptIndex, "kind: message\n", "kind: message\n    binding: ns/b\n", 1), "",
			"samples[2]: a message sample's binding, headers, expect and builder are in its case"},
		{"a body that is not compact", keptIndex, "{\"action\": \"published\"}", "cases/github-reviews/a-release-published.json: the body must be compact"},
		{"a body that is an array", keptIndex, "[]", "cases/github-reviews/a-release-published.json: the body must be one JSON object"},
		{"an Authorization header", strings.Replace(keptIndex, "{name: X-GitHub-Event, value: release}", "{name: Authorization, value: Bearer x}", 1), "",
			"samples[0]: headers[0]: Authorization is a credential header, which no input may carry (Authorization, Proxy-Authorization, Cookie)"},
		{"a Cookie header in lower case", strings.Replace(keptIndex, "{name: X-GitHub-Event, value: release}", "{name: cookie, value: s=1}", 1), "",
			"samples[0]: headers[0]: cookie is a credential header"},
		{"a Proxy-Authorization header", strings.Replace(keptIndex, "{name: X-GitHub-Event, value: release}", "{name: Proxy-Authorization, value: x}", 1), "",
			"samples[0]: headers[0]: Proxy-Authorization is a credential header"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := keptFS(tt.idx)
			if tt.body != "" {
				fsys["cases/github-reviews/a-release-published.json"] = &fstest.MapFile{Data: []byte(tt.body)}
			}
			_, err := samples.LoadKept(fsys)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("LoadKept error = %v; want one containing %q", err, tt.want)
			}
		})
	}
}

// The built-in samples take no credential header either: one rule holds both.
func TestLoadRefusesACredentialHeader(t *testing.T) {
	_, err := samples.LoadFS(fsWith(strings.Replace(index, "X-Event", "Authorization", 1), msgCase, `{}`))
	if err == nil || !strings.Contains(err.Error(), "samples[1]: headers[0]: Authorization is a credential header") {
		t.Errorf("LoadFS error = %v; want the credential header refused", err)
	}
}

func TestSummarySaysEachOutcome(t *testing.T) {
	two := 2
	tests := []struct {
		expect samples.Expect
		want   string
	}{
		{samples.Expect{Outcome: samples.OutcomeMatched, Trigger: &two}, "e, which trigger 2 matches"},
		{samples.Expect{Outcome: samples.OutcomeMatched}, "e, which a trigger matches"},
		{samples.Expect{Outcome: samples.OutcomeClosed, Trigger: &two}, "e, which trigger 2 matches and which closes its thread"},
		{samples.Expect{Outcome: samples.OutcomeRefused, Trigger: &two}, "e, which trigger 2 matches and whose first turn is refused"},
		{samples.Expect{Outcome: samples.OutcomeUnmatched}, "e, which no trigger matches"},
		{samples.Expect{Outcome: samples.OutcomeExcluded}, "e, which an exclude rule turns away"},
		{samples.Expect{Outcome: samples.OutcomeOtherBot}, "e, which is from a bot that no trigger names"},
		{samples.Expect{Outcome: samples.OutcomeIgnored}, "e, which is ignored"},
		{samples.Expect{Outcome: samples.OutcomeSelf}, "e, which is the agent's own"},
		{samples.Expect{Outcome: samples.OutcomeUnmapped}, "e, which has no channel or thread the connection can use"},
		{samples.Expect{Outcome: samples.OutcomeMalformed}, "e, which is not one JSON object the connection takes"},
		{samples.Expect{Outcome: samples.OutcomeOtherChannel}, "e, which is of a channel other than the Binding's"},
	}
	for _, tt := range tests {
		if got := samples.Summary("e", tt.expect); got != tt.want {
			t.Errorf("Summary(e, %s) = %q; want %q", tt.expect.Flag(), got, tt.want)
		}
	}
	if len(tests) != len(samples.Outcomes())+1 {
		t.Errorf("the cases cover %d expects; want one per outcome and a match with no trigger", len(tests))
	}
}

// Where a built-in summary says what Summary says, it says it in the same words: an exclude rule that turns an event away, no trigger
// that matches it, and "which trigger N matches". The others are the recipe's own ("which starts a review", "that trigger 0 matches").
func TestSummaryIsTheBuiltInWords(t *testing.T) {
	same := 0
	for _, s := range all(t) {
		rest := strings.TrimPrefix(s.Summary, s.Event)
		if s.Expect.Outcome == samples.OutcomeExcluded || s.Expect.Outcome == samples.OutcomeUnmatched || strings.HasPrefix(rest, ", which trigger ") {
			same++
			if got := samples.Summary(s.Event, s.Expect); got != s.Summary {
				t.Errorf("%s: Summary = %q; the sample says %q", s.Name, got, s.Summary)
			}
		}
	}
	if same == 0 {
		t.Error("no built-in sample says what Summary says")
	}
}

// keptNamePattern is the pattern of a sample's name, which a kept name must have.
var keptNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

func TestKeptName(t *testing.T) {
	// Names compare in any case: two that differ only in case would share one file on a file system that ignores case.
	taken := []string{"github-reviews/a-release-published", "github-reviews/A-Release-Published-2"}
	tests := []struct{ binding, event, want string }{
		{"acme-webhooks/github-reviews", "A release published", "github-reviews/a-release-published-3"},
		{"acme-webhooks/github-reviews", "a release — published, again!", "github-reviews/a-release-published-again"},
		{"acme-webhooks/github-reviews", "  v1.2 tag  ", "github-reviews/v1.2-tag"},
		{"acme-webhooks/github-reviews", "...hidden", "github-reviews/hidden"},
		{"acme-webhooks/github-reviews", "snake_case event", "github-reviews/snake_case-event"},
		{"acme-webhooks/github-reviews", "日本語", "github-reviews/event"},
		{"acme/my.reviews", "a push", "my-reviews/a-push"},
		{"acme/-x", "a push", "x/a-push"},
	}
	for _, tt := range tests {
		got := samples.KeptName(tt.binding, tt.event, taken)
		if got != tt.want || !keptNamePattern.MatchString(got) {
			t.Errorf("KeptName(%q, %q) = %q; want %q, of the name pattern", tt.binding, tt.event, got, tt.want)
		}
	}
}

// KeptEventProblem holds a description to the rules LoadKept holds a kept entry's event to, so that a page can refuse one before it
// writes the entry.
func TestKeptEventProblem(t *testing.T) {
	for _, tt := range []struct{ event, want string }{
		{"a release published", ""},
		{strings.Repeat("e", samples.MaxKeptEvent), ""},
		{"", "it is required"},
		{"   ", "it is required"},
		{strings.Repeat("e", samples.MaxKeptEvent+1), "at most 120 bytes, and it has 121"},
		{"a release\npublished", "one line, with no control or format character"},
		{"a release published", "one line, with no control or format character"},
		{"a\u200brelease", "one line, with no control or format character"},
	} {
		err := samples.KeptEventProblem(tt.event)
		if got := fmt.Sprint(err); (tt.want == "" && err != nil) || (tt.want != "" && got != tt.want) {
			t.Errorf("KeptEventProblem(%q) = %v; want %q", tt.event, err, tt.want)
		}
	}
}

// A kept index or case with a YAML anchor or alias is refused before it is decoded: a small file of aliases would expand to many
// times its size. The aliases here, 2,000 of one 64 KiB value, expand to 125 MiB of text; the refusal allocates next to nothing.
func TestLoadKeptRefusesAnchorsAndAliases(t *testing.T) {
	var b strings.Builder
	b.WriteString("x: &h " + strings.Repeat("a", 64<<10) + "\nsamples: []\npad:\n")
	for range 2000 {
		b.WriteString("- *h\n")
	}
	bomb := b.String()
	tests := []struct {
		name string
		fsys fstest.MapFS
		want string
	}{
		{"an alias bomb in the index", fstest.MapFS{"index.yaml": {Data: []byte(bomb)}},
			"index.yaml: an anchor or an alias, which a message case or a kept example event's file may not hold: write each value out"},
		{"an anchor in the index", keptFS(strings.Replace(keptIndex, "headers: [{name", "headers: &h [{name", 1)),
			"index.yaml: an anchor or an alias"},
		{"an index that does not parse", fstest.MapFS{"index.yaml": {Data: []byte("samples:\n- {name: a\n  kind: [\n")}},
			"index.yaml: does not parse as YAML, so it is not read: yaml: line"},
		{"a case that does not parse", func() fstest.MapFS {
			fsys := keptFS(keptIndex)
			fsys["cases/ci-failures/a-flaky-test.yaml"] = &fstest.MapFile{Data: []byte("binding: [agent-kourier/ci-failures\n")}
			return fsys
		}(), "cases/ci-failures/a-flaky-test.yaml: does not parse as YAML, so it is not read: yaml: line"},
		{"an alias in a case", func() fstest.MapFS {
			fsys := keptFS(keptIndex)
			fsys["cases/ci-failures/a-flaky-test.yaml"] = &fstest.MapFile{Data: []byte("binding: &b agent-kourier/ci-failures\nmessage: {bot: B1, title: *b}\nexpect: {outcome: excluded}\n")}
			return fsys
		}(), "cases/ci-failures/a-flaky-test.yaml: an anchor or an alias"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := samples.LoadKept(tt.fsys)
			runtime.ReadMemStats(&after)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("LoadKept error = %v; want one containing %q", err, tt.want)
			}
			if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
				t.Errorf("the refusal allocated %d MiB", got>>20)
			}
		})
	}
	// The built-in samples, whose cases ParseCase holds to it too, still load.
	if _, err := samples.All(); err != nil {
		t.Fatal(err)
	}
}

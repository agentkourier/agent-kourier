package tryout_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

var update = flag.Bool("update", false, "rewrite the golden reports under testdata/golden")

// The recipes whose config the goldens are run against, as they are on main.
const (
	githubRecipe = "../../../examples/recipes/webhook-github/kourier"
	sreRecipe    = "../../../examples/recipes/sre-triage/kourier"
)

// The untrusted-data tags of the first turns of a pull request opened (pr.json) and of the firing alert: the first 12 hex digits
// of a SHA-256 over the fields the block shows, so the same input always has the same tag.
const (
	prTag     = "ef4514b7895e"
	firingTag = "bbf77f859213"
)

// configFiles reads every file of dir, as the command reads a --config directory.
func configFiles(t *testing.T, dir string) []config.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []config.File
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, config.File{Name: e.Name(), Data: data})
	}
	return out
}

// input reads testdata/input/name.
func input(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "input", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// sample is the built-in sample name as the input of a request.
func sample(t *testing.T, name string) tryout.Input {
	t.Helper()
	s, err := tryout.Sample(name)
	if err != nil {
		t.Fatal(err)
	}
	return s.Input()
}

// eventHeader is the header GitHub sends with a pull request's event, which the github connection's event field reads.
var eventHeader = []samples.Header{{Name: "X-GitHub-Event", Value: "pull_request"}}

// body is a webhook body input of testdata/input/name with headers.
func body(t *testing.T, name string, headers ...samples.Header) tryout.Input {
	t.Helper()
	return tryout.Input{Source: name, Body: input(t, name), Headers: headers}
}

// marshal is r as the command prints it with --json: indented, with <, > and & as they are.
func marshal(t *testing.T, r *tryout.Report) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// golden compares r with testdata/golden/name.json as JSON values, so that a golden written by hand in another layout holds, and
// rewrites the file with -update.
func golden(t *testing.T, name string, r *tryout.Report) {
	t.Helper()
	got := marshal(t, r)
	path := filepath.Join("testdata", "golden", name+".json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("report differs from %s; got:\n%s", path, got)
	}
}

// goldenRuns are the examples of try whose report is Run's alone, each with its request.
func goldenRuns(t *testing.T) []struct {
	name string
	req  tryout.RunRequest
} {
	github, sre := configFiles(t, githubRecipe), configFiles(t, sreRecipe)
	matched1, err := samples.ParseExpect("matched:1")
	if err != nil {
		t.Fatal(err)
	}
	const binding = "acme-webhooks/github-reviews"
	return []struct {
		name string
		req  tryout.RunRequest
	}{
		{"02-pr-opened", tryout.RunRequest{Config: github, Binding: binding, Input: body(t, "pr.json", eventHeader...)}},
		// Example 3 and its --json form, example 15: the golden is that example's JSON, with input.format.
		{"03-no-event-header", tryout.RunRequest{Config: github, Binding: binding, Input: body(t, "pr.json")}},
		{"04-draft", tryout.RunRequest{Config: github, Input: sample(t, "github/pull_request.draft")}},
		{"05-firing", tryout.RunRequest{Config: sre, Input: sample(t, "alertmanager/firing")}},
		{"05-firing-json", tryout.RunRequest{Config: sre, Input: body(t, "firing.json")}},
		{"05-firing-rich-json", tryout.RunRequest{Config: sre, Input: body(t, "firing-rich.json")}},
		{"06-eu", tryout.RunRequest{Config: sre, Input: tryout.Input{Source: "eu.yaml", Case: input(t, "eu.yaml")}}},
		{"07-own", tryout.RunRequest{Config: github, Binding: binding, Input: body(t, "own.json", eventHeader...)}},
		{"08-other", tryout.RunRequest{Config: github, Binding: binding, Input: body(t, "other.json", eventHeader...)}},
		{"09-badsha", tryout.RunRequest{Config: github, Binding: binding, Input: body(t, "badsha.json", eventHeader...)}},
		{"11-expect-mismatch", tryout.RunRequest{Config: github, Binding: binding, Input: body(t, "pr.json", eventHeader...), Expect: &matched1}},
	}
}

// Each example of try is one golden report: what the command prints with --json.
func TestRunGoldens(t *testing.T) {
	for _, tc := range goldenRuns(t) {
		t.Run(tc.name, func(t *testing.T) {
			r, err := tryout.Run(t.Context(), tc.req)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, tc.name, r)
		})
	}
}

// The goldens hold what the examples say, which the checks below state outright, so that a golden rewritten with -update cannot
// drift from them unseen.
func TestRunExamples(t *testing.T) {
	run := map[string]*tryout.Report{}
	for _, tc := range goldenRuns(t) {
		r, err := tryout.Run(t.Context(), tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		run[tc.name] = r
	}

	t.Run("a pull request opened starts a turn with its tag", func(t *testing.T) {
		r := run["02-pr-opened"]
		if r.Outcome.Word != "matched" || *r.Verdict.Trigger != 0 || r.Decode.DeliveryAbsent != true || r.Expect != nil {
			t.Errorf("verdict %+v, decode delivery absent %t, expect %+v", r.Verdict, r.Decode.DeliveryAbsent, r.Expect)
		}
		turn := r.FirstTurn.Text
		if len(turn) != 1151 || !strings.Contains(turn, "<untrusted-data-"+prTag+">\n<actor>octocat</actor>") || r.FirstTurn.Refused != nil {
			t.Errorf("first turn (%d bytes): %s", len(turn), turn)
		}
		if th := r.Verdict.Thread; th.By != "connection" || th.Value != "pr-42" || th.Prefix != "pr-" || th.Field != "number" {
			t.Errorf("thread = %+v", th)
		}
		if want := []string{"rate limits", "daily cap", "session state"}; !reflect.DeepEqual(r.Verdict.NotEvaluated, want) {
			t.Errorf("not evaluated = %q, want %q", r.Verdict.NotEvaluated, want)
		}
	})
	t.Run("without its event header the event is unmatched, with the header named", func(t *testing.T) {
		r := run["03-no-event-header"]
		want := []tryout.Miss{
			{Trigger: 0, Step: "match", Detail: "event", Pattern: "^pull_request$", Value: "", AbsentHeader: "X-GitHub-Event"},
			{Trigger: 1, Step: "match", Detail: "action", Pattern: "^created$", Value: "opened"},
		}
		if r.Outcome.Word != "unmatched" || !reflect.DeepEqual(r.Verdict.Why, want) || r.FirstTurn != nil {
			t.Errorf("verdict = %+v, first turn %+v; want unmatched, why %+v", r.Verdict, r.FirstTurn, want)
		}
	})
	t.Run("a draft is excluded and its expect holds", func(t *testing.T) {
		r := run["04-draft"]
		want := []tryout.Miss{
			{Trigger: 0, Step: "exclude", Detail: "draft", Pattern: "^true$", Value: "true"},
			{Trigger: 1, Step: "match", Detail: "action", Pattern: "^created$", Value: "opened"},
		}
		if r.Outcome.Word != "excluded" || !reflect.DeepEqual(r.Verdict.Why, want) || !r.Expect.Held || r.Decode.Delivery != "3c0c2a20-0000-4000-8000-000000000043" {
			t.Errorf("verdict = %+v, expect %+v, delivery %q", r.Verdict, r.Expect, r.Decode.Delivery)
		}
	})
	t.Run("the firing alert starts a turn with its tag", func(t *testing.T) {
		r := run["05-firing"]
		turn := r.FirstTurn.Text
		if len(turn) != 966 || !strings.Contains(turn, "<untrusted-data-"+firingTag+">\n<title>FIRING (1) - KubePodCrashLooping</title>") {
			t.Errorf("first turn (%d bytes): %s", len(turn), turn)
		}
		if want := []string{"cooldown", "rate limits", "daily cap", "session state"}; !reflect.DeepEqual(r.Verdict.NotEvaluated, want) {
			t.Errorf("not evaluated = %q, want %q", r.Verdict.NotEvaluated, want)
		}
		if th := r.Verdict.Thread; th.By != "key" || th.Key != "KubePodCrashLooping shop" || th.CloseWhen["state"] != "RESOLVED" {
			t.Errorf("thread = %+v", th)
		}
		if !r.Expect.Held || r.Input.Format != tryout.FormatCase || r.Message.Unread != nil || r.Message.Sender != "bot B0REPLACEME" {
			t.Errorf("expect %+v, input %+v, message %+v", r.Expect, r.Input, r.Message)
		}
	})
	t.Run("an alert from another receiver is unmatched on its link", func(t *testing.T) {
		r := run["06-eu"]
		want := []tryout.Miss{{Trigger: 0, Step: "match", Detail: "link", Pattern: "receiver=slack-critical$",
			Value: "https://alertmanager.example.com/#/alerts?receiver=slack-critical-eu"}}
		if r.Outcome.Word != "unmatched" || !reflect.DeepEqual(r.Verdict.Why, want) {
			t.Errorf("verdict = %+v; want unmatched, why %+v", r.Verdict, want)
		}
	})
	t.Run("the agent's own event is dropped before the fields are read", func(t *testing.T) {
		r := run["07-own"]
		if r.Decode.Outcome != "self" || r.Decode.Actor != "acme-review-agent" || r.Decode.Fields != nil || r.Verdict != nil || r.FirstTurn != nil || r.Outcome.Word != "self" {
			t.Errorf("decode = %+v, verdict %+v, outcome %+v", r.Decode, r.Verdict, r.Outcome)
		}
	})
	t.Run("an event of another repository reaches no trigger", func(t *testing.T) {
		r := run["08-other"]
		if r.Decode.Channel != "acme/other" || r.Decode.ChannelMatched || r.Verdict != nil || r.Outcome.Word != "other_channel" || r.Outcome.Trigger != nil {
			t.Errorf("decode = %+v, verdict %+v, outcome %+v", r.Decode, r.Verdict, r.Outcome)
		}
	})
	t.Run("a value the template reads fails the id check, and no turn starts", func(t *testing.T) {
		r := run["09-badsha"]
		if r.Outcome.Word != "refused" || *r.Outcome.Trigger != 0 || r.FirstTurn.Refused == nil || r.FirstTurn.Text != "" || r.Verdict.NotEvaluated != nil {
			t.Errorf("outcome = %+v, verdict %+v, first turn %+v", r.Outcome, r.Verdict, r.FirstTurn)
		}
	})
	t.Run("an expect that does not hold says how, in the evals' words", func(t *testing.T) {
		r := run["11-expect-mismatch"]
		if r.Expect.Held || !reflect.DeepEqual(r.Expect.Mismatches, []string{"trigger: want 1, got 0"}) {
			t.Errorf("expect = %+v", r.Expect)
		}
	})
	t.Run("an Alertmanager post as Slack's API returns it is the case's message", func(t *testing.T) {
		c, j := run["05-firing"], run["05-firing-json"]
		if want := append([]string{"own post"}, c.Verdict.NotEvaluated...); !reflect.DeepEqual(j.Verdict.NotEvaluated, want) {
			t.Errorf("not evaluated = %q, want %q", j.Verdict.NotEvaluated, want)
		}
		jv := *j.Verdict
		jv.NotEvaluated = c.Verdict.NotEvaluated
		if !reflect.DeepEqual(*c.Verdict, jv) {
			t.Errorf("verdicts differ beyond the own-post check:\ncase %+v\njson %+v", c.Verdict, j.Verdict)
		}
		if *c.FirstTurn != *j.FirstTurn {
			t.Errorf("first turns differ:\ncase %+v\njson %+v", c.FirstTurn, j.FirstTurn)
		}
		cm, jm := *c.Message, *j.Message
		jm.Unread = nil
		if !reflect.DeepEqual(cm, jm) || j.Input.Format != tryout.FormatSlackJSON || j.Message.Unread == nil || len(j.Message.Unread) != 0 {
			t.Errorf("messages differ:\ncase %+v\njson %+v (format %s)", c.Message, j.Message, j.Input.Format)
		}
	})
	t.Run("what the adapter does not read of a message is listed", func(t *testing.T) {
		r := run["05-firing-rich-json"]
		if want := []string{"attachments[1]", "blocks"}; !reflect.DeepEqual(r.Message.Unread, want) {
			t.Errorf("unread = %q, want %q", r.Message.Unread, want)
		}
		if r.Outcome.Word != "matched" || *r.FirstTurn != *run["05-firing"].FirstTurn {
			t.Errorf("verdict %+v, first turn %+v; want the firing alert's", r.Verdict, r.FirstTurn)
		}
	})
}

// replaced is files with each old of the pairs (old, new) replaced by its new in the file named name; each old must be in it.
func replaced(t *testing.T, files []config.File, name string, pairs ...string) []config.File {
	t.Helper()
	out := slices.Clone(files)
	i := slices.IndexFunc(out, func(f config.File) bool { return f.Name == name })
	if i < 0 {
		t.Fatalf("no file %s", name)
	}
	text := string(out[i].Data)
	for j := 0; j < len(pairs); j += 2 {
		if !strings.Contains(text, pairs[j]) {
			t.Fatalf("%s does not hold %q", name, pairs[j])
		}
		text = strings.ReplaceAll(text, pairs[j], pairs[j+1])
	}
	out[i].Data = []byte(text)
	return out
}

// An event without the thread's field, a release, on the GitHub recipe, which keeps such an event: it reaches the triggers, none of
// which matches it until one is written for it, and then it is a thread of its own, keyed by its ID, with the thread reported missing.
// With the thread's whenMissing left at drop it is dropped no_thread, and the report names the field's pointers; a value that fails
// the id check is still dropped bad_id with keep, and a header field's drop names its header.
func TestAnEventWithoutItsThread(t *testing.T) {
	const (
		binding = "acme-webhooks/github-reviews"
		conn    = "chatconnection.yaml"
		keep    = "thread: {field: number, prefix: pr-, whenMissing: keep}"
	)
	github := configFiles(t, githubRecipe)
	release := body(t, "release.json", samples.Header{Name: "X-GitHub-Event", Value: "release"})
	run := func(t *testing.T, files []config.File, in tryout.Input) *tryout.Report {
		t.Helper()
		r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: files, Binding: binding, Input: in})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	t.Run("kept, it reaches the triggers and none matches it", func(t *testing.T) {
		r := run(t, github, release)
		if d := r.Decode; d.Outcome != "accepted" || d.Thread != "" || d.DroppedOn != nil || d.DroppedFrom != nil {
			t.Errorf("decode = %+v; want accepted with no thread", d)
		}
		if r.Outcome.Word != "unmatched" || r.Verdict == nil || r.Verdict.Thread != nil || r.FirstTurn != nil {
			t.Errorf("outcome %+v, verdict %+v; want unmatched", r.Outcome, r.Verdict)
		}
	})
	// withRelease is files with a trigger for releases first.
	withRelease := func(t *testing.T, files []config.File) []config.File {
		t.Helper()
		return replaced(t, files, "binding.yaml", "    triggers:\n", "    triggers:\n"+
			"      - type: webhookEvent\n"+
			"        match: {event: '^release$'}\n"+
			"        promptTemplate: A release was published in {{ .Fields.repo }}.\n"+
			"        limits: {rateLimit: {maxRuns: 10, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 40}\n")
	}
	sum := sha256.Sum256(release.Body)

	t.Run("kept, a trigger written for it matches it as a thread of its own", func(t *testing.T) {
		files := withRelease(t, github)
		r := run(t, files, release)
		want := tryout.ThreadReport{By: "connection", Prefix: "pr-", Field: "number", Value: hex.EncodeToString(sum[:]), Missing: true}
		if r.Outcome.Word != "matched" || r.Verdict.Thread == nil || !reflect.DeepEqual(*r.Verdict.Thread, want) {
			t.Errorf("outcome %+v, thread %+v; want matched, thread %+v", r.Outcome, r.Verdict.Thread, want)
		}
		if pr := run(t, files, body(t, "pr.json", eventHeader...)); pr.Verdict.Thread == nil || pr.Verdict.Thread.Missing || pr.Verdict.Thread.Value != "pr-42" {
			t.Errorf("a pull request's thread = %+v; want pr-42, not missing", pr.Verdict.Thread)
		}
	})
	t.Run("with no thread named, the event is a thread of its own and its thread is not missing", func(t *testing.T) {
		r := run(t, withRelease(t, replaced(t, github, conn, keep, "")), release)
		want := tryout.ThreadReport{By: "connection", Value: hex.EncodeToString(sum[:])}
		if r.Outcome.Word != "matched" || r.Verdict.Thread == nil || !reflect.DeepEqual(*r.Verdict.Thread, want) {
			t.Errorf("outcome %+v, thread %+v; want matched, thread %+v", r.Outcome, r.Verdict.Thread, want)
		}
	})
	t.Run("dropped, the report names the field's pointers", func(t *testing.T) {
		r := run(t, replaced(t, github, conn, keep, "thread: {field: number, prefix: pr-}"), release)
		d := r.Decode
		if r.Outcome.Word != "unmapped" || d.Reason != "no_thread" || !slices.Equal(d.DroppedOn, []string{"number"}) ||
			!slices.Equal(d.DroppedFrom, []string{"/pull_request/number", "/issue/number"}) || r.Verdict != nil {
			t.Errorf("outcome %+v, decode %+v; want unmapped no_thread from the field number's pointers", r.Outcome, d)
		}
	})
	t.Run("a value that fails the id check is dropped with keep", func(t *testing.T) {
		pr := body(t, "pr.json", eventHeader...)
		pr.Body = []byte(strings.ReplaceAll(string(pr.Body), `"number":42`, `"number":"4:2"`))
		d := run(t, github, pr).Decode
		if d.Reason != "bad_id" || !slices.Equal(d.DroppedFrom, []string{"/pull_request/number", "/issue/number"}) {
			t.Errorf("decode = %+v; want bad_id from the field number's pointers", d)
		}
	})
	t.Run("a header field's drop names its header", func(t *testing.T) {
		files := replaced(t, github, conn, keep, "thread: {field: event}")
		d := run(t, files, body(t, "release.json")).Decode
		if d.Reason != "no_thread" || !slices.Equal(d.DroppedOn, []string{"event"}) || !slices.Equal(d.DroppedFrom, []string{"header X-GitHub-Event"}) {
			t.Errorf("decode = %+v; want no_thread from the header X-GitHub-Event", d)
		}
	})
	t.Run("a drop for anything else names no pointers of a thread", func(t *testing.T) {
		d := run(t, github, body(t, "own.json", eventHeader...)).Decode
		if d.Outcome != "self" || d.DroppedFrom != nil {
			t.Errorf("decode = %+v; want self, with no droppedFrom", d)
		}
	})
}

// A Binding the broker refuses is a problem of the request, with the broker's reason and message, and no report.
func TestRunRefusesABindingTheBrokerRefuses(t *testing.T) {
	_, err := tryout.Run(t.Context(), tryout.RunRequest{Config: configFiles(t, "testdata/my-bindings"), Binding: "acme-webhooks/github-reviews",
		Input: body(t, "pr.json", eventHeader...)})
	var ie *tryout.InputError
	if !errors.As(err, &ie) {
		t.Fatalf("Run = %v; want an *InputError", err)
	}
	want := []tryout.Problem{{Part: tryout.PartBinding, Reason: "UnsupportedOnPlatform", Path: "spec.chat.triggers[0].match.evnt",
		Message: "is not a field of the connection on webhook, the platform of ChatConnection acme-webhooks/github: name a field of the connection's spec.webhook.fields (see https://agentkourier.dev/reference/platforms/)"}}
	if ie.Binding != "acme-webhooks/github-reviews" || !reflect.DeepEqual(ie.Problems, want) {
		t.Errorf("Binding %q, problems = %+v;\nwant %+v", ie.Binding, ie.Problems, want)
	}
	golden(t, "10-refused-binding", tryout.ProblemReport(ie))
}

// Every built-in sample gets the verdict it carries from its recipe's Binding, fields included.
func TestEverySampleGetsItsExpect(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatal("no samples")
	}
	for _, s := range all {
		t.Run(s.Name, func(t *testing.T) {
			r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: configFiles(t, filepath.Join("../../../examples/recipes", s.Recipe, "kourier")),
				Input: s.Input()})
			if err != nil {
				t.Fatal(err)
			}
			if r.Expect == nil || !r.Expect.Held {
				t.Errorf("expect = %+v", r.Expect)
			}
			if r.Binding != s.Binding || r.Platform != s.Platform {
				t.Errorf("tried against %s (%s); the sample is for %s (%s)", r.Binding, r.Platform, s.Binding, s.Platform)
			}
		})
	}
}

// Run keeps no state: calls at once give the reports one call gives.
func TestRunConcurrently(t *testing.T) {
	runs := goldenRuns(t)
	want := make([][]byte, len(runs))
	for i, tc := range runs {
		r, err := tryout.Run(t.Context(), tc.req)
		if err != nil {
			t.Fatal(err)
		}
		if want[i], err = json.Marshal(r); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for range 4 {
		for i, tc := range runs {
			wg.Go(func() {
				r, err := tryout.Run(t.Context(), tc.req)
				if err != nil {
					t.Error(err)
					return
				}
				if got, err := json.Marshal(r); err != nil || !bytes.Equal(got, want[i]) {
					t.Errorf("%s: a concurrent run gave another report", tc.name)
				}
			})
		}
	}
	wg.Wait()
}

// A report's notes and an input's problems are shown on the page as well as by try, so they name no command: a signature header that
// an input carries is ignored, and the note says why in words true for both.
func TestNotesNameNoCommand(t *testing.T) {
	github := configFiles(t, githubRecipe)
	signed := append(slices.Clone(eventHeader), samples.Header{Name: "X-Hub-Signature-256", Value: "sha256=0000"})
	r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: github, Binding: "acme-webhooks/github-reviews", Input: body(t, "pr.json", signed...)})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"signature not checked: the event did not arrive as a webhook request",
		"header X-Hub-Signature-256 ignored: it carries the signature, which is not checked when the event did not arrive as a webhook request",
	}
	if !reflect.DeepEqual(r.Notes, want) {
		t.Errorf("the notes: %q; want %q", r.Notes, want)
	}
	for _, n := range r.Notes {
		if regexp.MustCompile(`\btry\b`).MatchString(n) {
			t.Errorf("the note %q names the command", n)
		}
	}
}

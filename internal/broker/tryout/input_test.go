package tryout_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
	"github.com/agentkourier/agent-kourier/internal/redact"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// The limits page states the engine's bounds, and the body's is the chat listener's.
func TestLimitsPage(t *testing.T) {
	limitsdoc.Bytes(t, "chatBody", tryout.MaxBody)
	limitsdoc.Bytes(t, "tryCase", tryout.MaxCaseBytes)
	limitsdoc.Bytes(t, "tryAgentName", redact.MaxBytes)
	limitsdoc.Count(t, "tryHeaders", tryout.MaxHeaders)
	limitsdoc.Bytes(t, "tryHeaderValue", tryout.MaxHeaderValue)
	limitsdoc.Count(t, "tryConfigFiles", tryout.MaxConfigFiles)
	limitsdoc.Bytes(t, "tryConfigBytes", tryout.MaxConfigBytes)
}

// problems runs req and returns the problems of the InputError it must give.
func problems(t *testing.T, req tryout.RunRequest) []tryout.Problem {
	t.Helper()
	r, err := tryout.Run(t.Context(), req)
	var ie *tryout.InputError
	if !errors.As(err, &ie) {
		t.Fatalf("Run = %+v, %v; want an *InputError", r, err)
	}
	return ie.Problems
}

// A request that cannot be run is refused with every problem it has, each placed, and at a bound the bound is named.
func TestRunRefusesARequestItCannotRun(t *testing.T) {
	github, sre := configFiles(t, githubRecipe), configFiles(t, sreRecipe)
	pr := input(t, "pr.json")
	firingCase := sample(t, "alertmanager/firing").Case
	many := make([]samples.Header, tryout.MaxHeaders+1)
	for i := range many {
		many[i] = samples.Header{Name: fmt.Sprintf("X-H%d", i), Value: "v"}
	}
	in := func(message string) []tryout.Problem {
		return []tryout.Problem{{Part: tryout.PartInput, Message: message}}
	}
	for _, tc := range []struct {
		name string
		req  tryout.RunRequest
		want []tryout.Problem
	}{
		{"no input", tryout.RunRequest{Config: github}, in("give one input: a message case or a body")},
		{"two inputs", tryout.RunRequest{Config: github, Input: tryout.Input{Case: firingCase, Body: pr}}, in("give one input: a message case or a body")},
		{"a body past the bound", tryout.RunRequest{Config: github, Input: tryout.Input{Body: make([]byte, tryout.MaxBody+1)}},
			in("the body is larger than 1 MiB, the most a body may be")},
		{"a case past the bound", tryout.RunRequest{Config: sre, Input: tryout.Input{Case: make([]byte, tryout.MaxCaseBytes+1)}},
			in("the case is larger than 2 MiB, the most a message case may be")},
		{"too many headers", tryout.RunRequest{Config: github, Input: tryout.Input{Body: pr, Headers: many}},
			in("there are 65 headers; the most an input may carry is 64")},
		{"a header value past the bound", tryout.RunRequest{Config: github, Input: tryout.Input{Body: pr,
			Headers: []samples.Header{{Name: "X-GitHub-Event", Value: strings.Repeat("a", tryout.MaxHeaderValue+1)}}}},
			in("header X-GitHub-Event: the value is longer than 8 KiB")},
		{"a credential header", tryout.RunRequest{Config: github, Input: tryout.Input{Body: pr, Headers: []samples.Header{{Name: "authorization", Value: "Bearer x"}}}},
			in("header authorization: credential headers are refused (Authorization, Proxy-Authorization, Cookie)")},
		{"a header name that is not one", tryout.RunRequest{Config: github, Input: tryout.Input{Body: pr, Headers: []samples.Header{{Name: "X Event", Value: "v"}}}},
			in(`header "X Event": the name is not a header name`)},
		{"a control character in a header", tryout.RunRequest{Config: github, Input: tryout.Input{Body: pr, Headers: []samples.Header{{Name: "X-A", Value: "a\nb"}}}},
			in("header X-A: the value holds a control character")},
		{"headers with a case", tryout.RunRequest{Config: sre, Input: tryout.Input{Case: firingCase, Headers: eventHeader}},
			in("headers go only with a webhook body")},
		{"a case that does not parse", tryout.RunRequest{Config: sre, Input: tryout.Input{Case: []byte("message: {user: U1}\n")}},
			[]tryout.Problem{{Part: tryout.PartInput, Path: "message.user", Message: "a person's message is not an input try takes; a case holds a bot's message"}}},
		{"a workspace URL that is not one", tryout.RunRequest{Config: sre, Input: tryout.Input{Case: firingCase}, WorkspaceURL: "http://acme.slack.com"},
			[]tryout.Problem{{Part: tryout.PartWorkspaceURL, Message: "it must be an https URL with a host and no path, query, fragment or credentials"}}},
		{"too many config files", tryout.RunRequest{Config: make([]config.File, tryout.MaxConfigFiles+1), Input: tryout.Input{Body: pr}},
			[]tryout.Problem{{Part: tryout.PartConfig, Message: "there are 257 files; the most a config may have is 256"}}},
		{"config files past the bound in all", tryout.RunRequest{Config: []config.File{{Name: "a.yaml", Data: make([]byte, tryout.MaxConfigBytes)}, {Name: "b.yaml", Data: []byte("x")}},
			Input: tryout.Input{Body: pr}},
			[]tryout.Problem{{Part: tryout.PartConfig, Message: fmt.Sprintf("the files hold %d bytes; the most a config may hold is 16 MiB", tryout.MaxConfigBytes+1)}}},
		{"a config file that does not load", tryout.RunRequest{Config: slices.Concat(github, []config.File{{Name: "z.yaml", Data: []byte("kind: Nope\n")}}), Input: tryout.Input{Body: pr}},
			[]tryout.Problem{{Part: tryout.PartConfig, File: "z.yaml", Document: 1, Message: `apiVersion "" is not supported, must be agentkourier.dev/v1alpha1`}}},
		{"a config file given twice", tryout.RunRequest{Config: slices.Concat(github, github[:1]), Input: tryout.Input{Body: pr}},
			[]tryout.Problem{{Part: tryout.PartConfig, File: github[0].Name, Message: "the name is given more than once"}}},
		{"no Binding named, and two in the config", tryout.RunRequest{Config: slices.Concat(github, renamed(t, github, "binding.yaml", "github-reviews", "other")), Input: tryout.Input{Body: pr}},
			[]tryout.Problem{{Part: tryout.PartBinding, Message: "the config holds 2 Bindings; name one: acme-webhooks/github-reviews, acme-webhooks/other"}}},
		{"a Binding the config does not hold", tryout.RunRequest{Config: github, Binding: "acme-webhooks/nope", Input: tryout.Input{Body: pr}},
			[]tryout.Problem{{Part: tryout.PartBinding, Message: "Binding acme-webhooks/nope is not in the config; it holds acme-webhooks/github-reviews"}}},
		{"a message case on a webhook connection", tryout.RunRequest{Config: github, Binding: githubBinding, Input: tryout.Input{Case: firingCase}},
			in("the input is a Slack message, and ChatConnection acme-webhooks/github is platform webhook")},
		{"headers with a Slack message", tryout.RunRequest{Config: sre, Input: tryout.Input{Body: input(t, "firing.json"), Headers: eventHeader}},
			in("headers go only with a webhook body, and ChatConnection agent-kourier/slack is platform slack")},
		{"a Slack API response, not one message", tryout.RunRequest{Config: sre, Input: tryout.Input{Body: []byte(`{"ok":true,"messages":[]}`)}},
			in("the body is not a Slack message as conversations.history returns it: it is a whole API response; pass one of its messages, .messages[0]")},
		{"a person's message", tryout.RunRequest{Config: sre, Input: tryout.Input{Body: []byte(`{"type":"message","user":"U1","text":"hi","ts":"1700000000.000100"}`)}},
			in("the message is a person's (it has no bot_id); only a bot's message can be tried")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := problems(t, tc.req); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("problems = %+v;\nwant %+v", got, tc.want)
			}
		})
	}
}

// renamed is the file called name of files, as a file of its own, with old replaced by repl in its data.
func renamed(t *testing.T, files []config.File, name, old, repl string) []config.File {
	t.Helper()
	for _, f := range files {
		if f.Name == name {
			return []config.File{{Name: "renamed-" + name, Data: []byte(strings.Replace(string(f.Data), old, repl, 1))}}
		}
	}
	t.Fatalf("no file %s", name)
	return nil
}

// Every problem of a request is reported at once.
func TestRunGathersEveryProblem(t *testing.T) {
	got := problems(t, tryout.RunRequest{Config: []config.File{{Name: "z.yaml", Data: []byte("kind: Nope\n")}}, WorkspaceURL: "ftp://x",
		Input: tryout.Input{Body: []byte("{}"), Headers: []samples.Header{{Name: "Cookie", Value: "c"}}}})
	if len(got) != 3 || got[0].Part != tryout.PartInput || got[1].Part != tryout.PartWorkspaceURL || got[2].Part != tryout.PartConfig {
		t.Errorf("problems = %+v; want the header's, the workspace URL's and the config's", got)
	}
}

// A Slack message the adapter drops is ignored, with its subtype the reason, and an edited one carries a note that the live
// adapter never saw its text. A workspace URL makes the permalink that a template reads as .Link.
func TestRunSlackMessages(t *testing.T) {
	sre := configFiles(t, sreRecipe)
	run := func(t *testing.T, req tryout.RunRequest) *tryout.Report {
		t.Helper()
		req.Config = sre
		r, err := tryout.Run(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Run("a subtype the adapter drops", func(t *testing.T) {
		r := run(t, tryout.RunRequest{Input: tryout.Input{Body: []byte(`{"type":"message","subtype":"channel_join","user":"U1","text":"joined","ts":"1700000000.000200"}`)}})
		if r.Outcome.Word != "ignored" || r.FirstTurn != nil || r.Message.Sender != "" {
			t.Errorf("verdict %+v, message %+v", r.Verdict, r.Message)
		}
	})
	t.Run("an edited message", func(t *testing.T) {
		body := strings.Replace(string(input(t, "firing.json")), `"text":"",`, `"text":"","edited":{"user":"U1","ts":"1700000001.000100"},`, 1)
		r := run(t, tryout.RunRequest{Input: tryout.Input{Body: []byte(body)}})
		if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "drops an edit (message_changed)") {
			t.Errorf("notes = %q", r.Notes)
		}
	})
	t.Run("a workspace URL", func(t *testing.T) {
		r := run(t, tryout.RunRequest{Input: sample(t, "alertmanager/firing"), WorkspaceURL: "https://acme.slack.com"})
		if want := "https://acme.slack.com/archives/CREPLACESRE/p1700000000000100"; r.Message.Permalink != want {
			t.Errorf("permalink = %q, want %q", r.Message.Permalink, want)
		}
	})
	t.Run("a case in a thread", func(t *testing.T) {
		c := strings.Replace(string(sample(t, "alertmanager/firing").Case), "message:\n", "message:\n  inThread: true\n", 1)
		r := run(t, tryout.RunRequest{Input: tryout.Input{Case: []byte(c)}})
		if !r.Message.InThread {
			t.Errorf("message = %+v; want in a thread", r.Message)
		}
	})
	t.Run("a case's own expect gives way to the request's", func(t *testing.T) {
		want, err := samples.ParseExpect("unmatched")
		if err != nil {
			t.Fatal(err)
		}
		r := run(t, tryout.RunRequest{Input: sample(t, "alertmanager/firing"), Expect: &want})
		if r.Expect.Held || !reflect.DeepEqual(r.Expect.Mismatches, []string{"outcome: want unmatched, got matched"}) {
			t.Errorf("expect = %+v", r.Expect)
		}
	})
}

// A cancelled context ends a run with the cancellation, not a report.
func TestRunCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r, err := tryout.Run(ctx, tryout.RunRequest{Config: configFiles(t, githubRecipe), Input: body(t, "pr.json", eventHeader...)})
	if r != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %+v, %v; want the cancellation", r, err)
	}
}

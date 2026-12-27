package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/limitsdoc"
)

var updateTry = flag.Bool("update", false, "rewrite the outputs of the examples under testdata/try from what the command prints")

// The examples' fixed names for what a test makes anew each run: the agent's URL, which a port-forward gives in the examples, and
// the secrets directory.
const (
	exampleAgentURL = "http://127.0.0.1:8080"
	exampleSecrets  = "~/.config/agent-kourier/secrets"
	tryGoldens      = "testdata/try"
	// tokenFile is where the webhook-github recipe's Binding reads its token, under the secrets directory.
	tokenFile = "acme-webhooks/github-review-agent-bearer/token"
)

// TestTryLimitsPage holds the limits page to the bounds of try that the command keeps itself.
func TestTryLimitsPage(t *testing.T) {
	limitsdoc.Bytes(t, "trySecretFile", maxSecretFile)
	limitsdoc.Count(t, "tryTextValue", tryValueWidth)
}

// tryStep is a shell line of an example, and the lines it prints, as the file writes them.
type tryStep struct {
	shell  []string // the line, and the lines that continue it
	output []string
	blanks int // the blank lines after the output, before the next shell line
}

// command is the step's shell line, its continuations joined.
func (s tryStep) command() string {
	var b strings.Builder
	for _, line := range s.shell {
		b.WriteString(strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(line, "$ ")), "\\"))
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// parseExample reads an example file: shell lines that start with "$ " (and continue with a trailing \), each followed by what it
// prints.
func parseExample(t *testing.T, data string) []tryStep {
	t.Helper()
	var steps []tryStep
	lines := strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "$ ") {
			if len(steps) == 0 {
				t.Fatalf("line %d comes before the first command: %q", i+1, lines[i])
			}
			steps[len(steps)-1].output = append(steps[len(steps)-1].output, lines[i])
			continue
		}
		s := tryStep{shell: []string{lines[i]}}
		for strings.HasSuffix(lines[i], "\\") && i+1 < len(lines) {
			i++
			s.shell = append(s.shell, lines[i])
		}
		steps = append(steps, s)
	}
	for i := range steps {
		out := steps[i].output
		for len(out) > 0 && out[len(out)-1] == "" {
			out, steps[i].blanks = out[:len(out)-1], steps[i].blanks+1
		}
		steps[i].output = out
	}
	return steps
}

// format writes the steps back as an example file.
func format(steps []tryStep) string {
	var b strings.Builder
	for _, s := range steps {
		for _, line := range append(append(append([]string{}, s.shell...), s.output...), make([]string, s.blanks)...) {
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

// shellWords splits a command line as a POSIX shell would, for the quoting the examples use: words apart at blanks, '...' kept as
// it is, "..." and \ outside quotes.
func shellWords(t *testing.T, line string) []string {
	t.Helper()
	var words []string
	var word strings.Builder
	inWord := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == ' ' || c == '\t':
			if inWord {
				words, inWord = append(words, word.String()), false
				word.Reset()
			}
			continue
		case c == '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				t.Fatalf("unclosed ' in %q", line)
			}
			word.WriteString(line[i+1 : i+1+end])
			i += end + 1
		case c == '"':
			for i++; i < len(line) && line[i] != '"'; i++ {
				if line[i] == '\\' && i+1 < len(line) {
					i++
				}
				word.WriteByte(line[i])
			}
			if i == len(line) {
				t.Fatalf("unclosed \" in %q", line)
			}
		case c == '\\' && i+1 < len(line):
			i++
			word.WriteByte(line[i])
		default:
			word.WriteByte(c)
		}
		inWord = true
	}
	if inWord {
		words = append(words, word.String())
	}
	return words
}

// tryFixture is what an example needs besides its files: an agent, which takes token, and the token file of the secrets directory.
type tryFixture struct {
	agent     bool
	streaming bool
	token     string      // the token the agent takes
	file      string      // what the token file holds; no file when empty
	mode      os.FileMode // the token file's mode
}

// tryFixtures are the fixtures of the examples that need one.
var tryFixtures = map[string]tryFixture{
	"12-agent-ok":       {agent: true, streaming: true, token: tryToken, file: tryToken, mode: 0o600},
	"13-agent-rejected": {agent: true, streaming: true, token: tryToken, file: "CANARY-another-token", mode: 0o600},
	"14-usage-errors":   {file: tryToken, mode: 0o644},
}

// newTryAgent serves an agent card, streaming or not, to a request that carries token as its bearer.
func newTryAgent(t *testing.T, streaming bool, token string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/.well-known/agent-card.json" {
			http.NotFound(w, r)
			return
		}
		card := a2a.AgentCard{Name: "github-review-agent", Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: streaming},
			SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface("http://card.invalid/", a2a.TransportProtocolJSONRPC)}}
		_ = json.NewEncoder(w).Encode(card)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// tryWorkdir makes the directory the examples run in, as the repository's root: its examples, the inputs beside the examples, and a
// body one byte past the bound. It changes to it for the rest of the test.
func tryWorkdir(t *testing.T) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := filepath.Abs(filepath.Join(tryGoldens, "inputs"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	links := map[string]string{"examples": filepath.Join(root, "examples")}
	entries, err := os.ReadDir(inputs)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		links[e.Name()] = filepath.Join(inputs, e.Name())
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "big.json"), bytes.Repeat([]byte(" "), tryout.MaxBody+1), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
}

// tryResult is what a command printed and its exit code.
type tryResult struct {
	stdout, stderr string
	code           int
}

// runExample runs the command of an example's shell line through run, with the fixture's agent and secrets in place of the
// example's names for them, and gives back what it printed with the example's names put back.
func runExample(t *testing.T, line, agentURL, secrets string) (tryResult, string) {
	t.Helper()
	line = strings.ReplaceAll(line, exampleSecrets, secrets)
	if agentURL != "" {
		line = strings.ReplaceAll(line, exampleAgentURL, agentURL)
	}
	words := shellWords(t, line)
	redirect := ""
	if n := len(words); n > 2 && words[n-2] == ">" {
		words, redirect = words[:n-2], words[n-1]
	}
	var stdout, stderr bytes.Buffer
	code := run(words[1:], "dev", &stdout, &stderr, env{}.get)
	back := func(s string) string {
		if agentURL != "" {
			s = strings.ReplaceAll(s, agentURL, exampleAgentURL)
			s = strings.ReplaceAll(s, strings.TrimPrefix(agentURL, "http://"), strings.TrimPrefix(exampleAgentURL, "http://"))
		}
		return s
	}
	out := tryResult{back(stdout.String()), back(stderr.String()), code}
	for _, leak := range []string{"CANARY", secrets, os.TempDir()} {
		if strings.Contains(stdout.String()+stderr.String(), leak) {
			t.Errorf("%s: the output holds %q:\n%s%s", line, leak, stdout.String(), stderr.String())
		}
	}
	return out, redirect
}

// The examples of the docs are the command's own output: each example file under testdata/try is run, command by command, from a
// directory laid out as the repository's root with the example's inputs beside it, and what each command prints must be what the
// file shows, with the exit code of the next `echo $?` (0 when none follows). A report goes to stdout alone, and a problem to stderr
// alone; a --print-sample's stdout, which the example sends to a file, is that file of the inputs. go test -run TestTryExamples
// -update rewrites the outputs.
func TestTryExamples(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(tryGoldens, "*.txt"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples: %v", err)
	}
	inputs, err := filepath.Abs(filepath.Join(tryGoldens, "inputs"))
	if err != nil {
		t.Fatal(err)
	}
	examples := map[string]string{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		abs, err := filepath.Abs(file)
		if err != nil {
			t.Fatal(err)
		}
		examples[abs] = string(data)
	}
	tryWorkdir(t)
	for file, data := range examples {
		name := strings.TrimSuffix(filepath.Base(file), ".txt")
		if name == "13-agent-failures" { // lines that stand in for a line of 13-agent-rejected: TestTryAgentFailures
			continue
		}
		t.Run(name, func(t *testing.T) {
			fx := tryFixtures[name]
			agentURL := ""
			if fx.agent {
				agentURL = newTryAgent(t, fx.streaming, fx.token)
			}
			secrets := t.TempDir()
			if fx.file != "" {
				writeSecret(t, secrets, tokenFile, fx.mode, fx.file)
			}
			steps := parseExample(t, data)
			for i, s := range steps {
				line := s.command()
				if !strings.HasPrefix(line, "agent-kourier try") {
					continue
				}
				want := 0
				for _, next := range steps[i+1:] {
					if next.command() == "echo $?" {
						if want, err = strconv.Atoi(strings.Join(next.output, "")); err != nil {
							t.Fatalf("echo $? prints %q", next.output)
						}
						break
					}
				}
				got, redirect := runExample(t, line, agentURL, secrets)
				shown := got.stdout + got.stderr
				if redirect != "" {
					shown = got.stderr
					if file, err := os.ReadFile(filepath.Join(inputs, redirect)); err != nil || got.stdout != string(file) {
						t.Errorf("%s: stdout is not inputs/%s (%v):\n%s", line, redirect, err, got.stdout)
					}
				}
				var lines []string
				if shown != "" {
					lines = strings.Split(strings.TrimSuffix(shown, "\n"), "\n")
				}
				switch {
				case got.code != want:
					t.Errorf("%s: exit code %d, want %d\n%s", line, got.code, want, shown)
				case got.code == exitUsage && !strings.Contains(line, "--json") && got.stdout != "":
					t.Errorf("%s: a problem is on stdout: %q", line, got.stdout)
				case got.code != exitUsage && redirect == "" && got.stderr != "":
					t.Errorf("%s: a report wrote to stderr: %q", line, got.stderr)
				case shown != "" && (!strings.HasSuffix(shown, "\n") || strings.HasSuffix(shown, "\n\n")):
					t.Errorf("%s: the output does not end in exactly one newline: %q", line, shown)
				}
				if *updateTry {
					steps[i].output = lines
				} else if strings.Join(lines, "\n") != strings.Join(s.output, "\n") {
					t.Errorf("%s prints\n%s\nwant\n%s", line, strings.Join(lines, "\n"), strings.Join(s.output, "\n"))
				}
			}
			if *updateTry {
				if err := os.WriteFile(file, []byte(format(steps)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// annotationRE is the note at the end of a line of 13-agent-failures that says which failure it is.
var annotationRE = regexp.MustCompile(`\s{2,}\(([^()]*)\)$`)

// Each failure of the agent check that the docs show prints the lines 13-agent-failures shows in place of the first line of the agent
// block of 13-agent-rejected, and exits 6.
func TestTryAgentFailures(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(tryGoldens, "13-agent-failures.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rejected, err := os.ReadFile(filepath.Join(tryGoldens, "13-agent-rejected.txt"))
	if err != nil {
		t.Fatal(err)
	}
	t.Parallel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var command string
	for _, s := range parseExample(t, string(rejected)) {
		if strings.HasPrefix(s.command(), "agent-kourier try") {
			// From the package's directory, not the root as the examples are: the hang takes the check's whole bound, so the
			// failures run beside the other tests.
			command = strings.NewReplacer(" examples/", " "+root+"/examples/", " pr.json", " "+tryGoldens+"/inputs/pr.json").Replace(s.command())
		}
	}
	cases := map[string][]string{}
	var current []string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if strings.HasPrefix(line, "agent ") {
			current = nil
		}
		m := annotationRE.FindStringSubmatchIndex(line)
		if m == nil {
			current = append(current, line)
			continue
		}
		current = append(current, line[:m[0]])
		cases[line[m[2]:m[3]]] = current
	}
	closed, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedURL := "http://" + closed.Addr().String()
	_ = closed.Close()
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(hang.Close)
	agents := map[string]string{
		"no token file":         newTryAgent(t, true, tryToken),
		"the agent hangs":       hang.URL,
		"no port-forward":       closedURL,
		"a non-streaming agent": newTryAgent(t, false, tryToken),
	}
	if len(cases) != len(agents) {
		t.Fatalf("13-agent-failures shows %d failures, and the test makes %d", len(cases), len(agents))
	}
	for name, agentURL := range agents {
		want, ok := cases[name]
		if !ok {
			t.Fatalf("13-agent-failures shows no failure (%s)", name)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			agentFailure(t, command, agentURL, name != "no token file", want)
		})
	}
}

// agentFailure runs command against the agent at agentURL, with a token file when withToken, and checks that the agent block
// starts with want and that the run exits 6.
func agentFailure(t *testing.T, command, agentURL string, withToken bool, want []string) {
	t.Helper()
	secrets := t.TempDir()
	if withToken {
		writeSecret(t, secrets, tokenFile, 0o600, tryToken)
	}
	got, _ := runExample(t, command, agentURL, secrets)
	lines := strings.Split(got.stdout, "\n")
	at := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, "agent    ") })
	if got.code != exitAgentBad || at < 0 || at+len(want) > len(lines) || !slices.Equal(lines[at:at+len(want)], want) {
		t.Errorf("exit code %d (want %d), output\n%s\nwant the agent block to start\n%s", got.code, exitAgentBad, strings.Join(lines[max(at, 0):], "\n"), strings.Join(want, "\n"))
	}
}

// TestTryExampleParsing makes sure the test's helpers read an example as the docs write it.
func TestTryExampleParsing(t *testing.T) {
	steps := parseExample(t, "$ agent-kourier try --body 'a b' \\\n    --header \"X: y\" \\\n    --json\nout\n\n$ echo $?\n0\n")
	if len(steps) != 2 || steps[0].command() != `agent-kourier try --body 'a b' --header "X: y" --json` || steps[0].blanks != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	if got := fmt.Sprint(shellWords(t, steps[0].command())); got != "[agent-kourier try --body a b --header X: y --json]" {
		t.Errorf("words = %s", got)
	}
	if got := format(steps); got != "$ agent-kourier try --body 'a b' \\\n    --header \"X: y\" \\\n    --json\nout\n\n$ echo $?\n0\n" {
		t.Errorf("format = %q", got)
	}
}

// The paths of the command-line tests, which run from the package's directory.
const (
	githubConfig = "../../examples/recipes/webhook-github/kourier"
	sreConfig    = "../../examples/recipes/sre-triage/kourier"
	prBody       = tryGoldens + "/inputs/pr.json"
)

// A wrong command line is a usage error that says what is wrong, and says it without a value that may be a credential: a token
// typed as an argument or a flag's value, and a header's value, are not echoed.
func TestTryCommandLine(t *testing.T) {
	secrets := t.TempDir()
	notDir := filepath.Join(secrets, "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no input", []string{"--config", githubConfig}, "give one input: --input, --body or --sample"},
		{"two inputs", []string{"--config", githubConfig, "--body", prBody, "--sample", "github/pull_request.opened"}, "give one input"},
		{"no config", []string{"--sample", "github/pull_request.opened"}, "--config is required (or AGENTKOURIER_CONFIG_DIR)"},
		{"a config that is not there", []string{"--config", "no-such-dir", "--body", prBody}, "config no-such-dir: no such file or directory"},
		{"a body that is not there", []string{"--config", githubConfig, "--body", "no-such.json"}, "--body no-such.json: no such file or directory"},
		{"a header with a sample", []string{"--config", githubConfig, "--sample", "github/pull_request.opened", "--header", "X-GitHub-Event: push"}, "--header goes only with --body"},
		{"a header with no colon", []string{"--config", githubConfig, "--body", prBody, "--header", "Bearer " + tryToken}, "a --header has no colon"},
		{"a credential header", []string{"--config", githubConfig, "--body", prBody, "--header", "Cookie: " + tryToken}, "header Cookie: credential headers are refused"},
		{"a header name that is not one", []string{"--config", githubConfig, "--body", prBody, "--header", "X Event: " + tryToken}, `header "X Event": the name is not a header name`},
		{"secrets with no agent", []string{"--config", githubConfig, "--body", prBody, "--secrets", secrets}, "--secrets and --agent-url go only with --agent"},
		{"secrets that are no directory", []string{"--config", githubConfig, "--body", prBody, "--agent", "--secrets", notDir}, "--secrets: <secrets> is not a directory"},
		{"an expect with a trigger on another outcome", []string{"--config", githubConfig, "--body", prBody, "--expect", "excluded:0"}, "--expect excluded:0: a trigger goes only with matched"},
		{"samples with a config", []string{"--samples", "--config", githubConfig}, "--samples goes with no other option but --json"},
		{"print-sample with a body", []string{"--print-sample", "github/pull_request.opened", "--body", prBody}, "--print-sample goes with no other option"},
		{"print-sample of no sample", []string{"--print-sample", "github/nope"}, "--print-sample github/nope: there is no such sample"},
		{"a token as an argument", []string{"--config", githubConfig, "--token", canaryToken}, "not defined"},
		{"a token as a stray argument", []string{"--config", githubConfig, canaryToken}, "unexpected argument at position 1"},
		{"a token as a flag's value", []string{"--config", githubConfig, "--samples=" + canaryToken}, "invalid boolean value"},
		{"a token as a sample's name", []string{"--config", githubConfig, "--sample", canaryToken}, "--sample [redacted] there is no such sample"},
		{"a token as a body's name", []string{"--config", githubConfig, "--body", canaryToken}, "--body [redacted] no such file or directory"},
		{"--json after a flag that is not one", []string{"--config", githubConfig, "--nope", "--json"}, "flag provided but not defined: -nope"},
		{"a workspace URL with credentials", []string{"--config", sreConfig, "--sample", "alertmanager/firing", "--workspace-url", "https://user:" + tryToken + "@acme.slack.com"}, "--workspace-url https://[redacted]@acme.slack.com: it must be an https URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(append([]string{"try"}, tc.args...), "dev", &stdout, &stderr, env{}.get)
			if code != exitUsage || !strings.Contains(stderr.String(), tc.want) || stdout.Len() > 0 {
				t.Errorf("run = %d, stdout %q, stderr %q; want %d and an error that says %q", code, stdout.String(), stderr.String(), exitUsage, tc.want)
			}
			if strings.Contains(stdout.String()+stderr.String(), "CANARY") {
				t.Errorf("a credential is in the output: %q", stderr.String())
			}
		})
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"try", "--help"}, "dev", &stdout, &stderr, env{}.get); code != exitOK || !strings.Contains(stderr.String(), "--print-sample") {
		t.Errorf("--help = %d, %q; want 0 and the usage", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	// --config defaults to the broker's own variable, as the dry run's does.
	code := run([]string{"try", "--sample", "github/pull_request.opened"}, "dev", &stdout, &stderr, env{"AGENTKOURIER_CONFIG_DIR": githubConfig}.get)
	if code != exitOK || !strings.Contains(stdout.String(), "\noutcome  matched by trigger 0\n") {
		t.Errorf("run with AGENTKOURIER_CONFIG_DIR = %d, stdout %q, stderr %q; want 0 and a match", code, stdout.String(), stderr.String())
	}
}

// With --json a problem is a try/v1 report on stdout, with problems[] filled and every other section null, and stderr stays empty.
func TestTryJSONProblems(t *testing.T) {
	tryWorkdir(t)
	for _, tc := range []struct {
		name string
		args []string
		want []tryout.Problem
	}{
		{"a Binding the broker refuses (example 10)",
			[]string{"--config", "my-bindings", "--binding", "acme-webhooks/github-reviews", "--body", "pr.json", "--header", "X-GitHub-Event: pull_request"},
			[]tryout.Problem{{Part: "binding", Path: "spec.chat.triggers[0].match.evnt", Reason: "UnsupportedOnPlatform",
				Message: "is not a field of the connection on webhook, the platform of ChatConnection acme-webhooks/github: name a field of the connection's spec.webhook.fields (see https://agentkourier.dev/reference/platforms/)"}}},
		{"a config with two Bindings and none named (example 14)",
			[]string{"--config", "my-bindings", "--body", "pr.json"},
			[]tryout.Problem{{Part: "binding", Message: "the config holds 2 Bindings; name one: acme-webhooks/github-reviews, acme-webhooks/jira-triage"}}},
		{"no input (example 14)",
			[]string{"--config", "my-bindings"},
			[]tryout.Problem{{Part: "input", Message: "give one input: --input, --body or --sample"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(append(append([]string{"try"}, tc.args...), "--json"), "dev", &stdout, &stderr, env{}.get)
			var got map[string]any
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || code != exitUsage || stderr.Len() > 0 {
				t.Fatalf("run = %d, stdout %q (%v), stderr %q; want %d, a report and no stderr", code, stdout.String(), err, stderr.String(), exitUsage)
			}
			var report tryout.Report
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(report.Problems) != fmt.Sprint(tc.want) || report.Schema != tryout.Schema {
				t.Errorf("problems = %+v; want %+v", report.Problems, tc.want)
			}
			for _, section := range []string{"input", "message", "decode", "verdict", "firstTurn", "outcome", "agent", "expect"} {
				if v, ok := got[section]; !ok || v != nil {
					t.Errorf("%s = %v; want null", section, v)
				}
			}
		})
	}
}

// What --print-sample writes runs as it is: a message sample's case through --input, and a webhook sample's body with the flags of
// its run-it-with line through --body, give the verdict, fields and first turn of the sample itself.
func TestTryPrintSampleRoundTrips(t *testing.T) {
	for _, tc := range []struct{ sample, config string }{
		{"alertmanager/firing", sreConfig},
		{"github/pull_request.opened", githubConfig},
		{"github/pull_request.draft", githubConfig},
		{"linear/comment.create", "../../examples/recipes/webhook-linear/kourier"},
	} {
		t.Run(tc.sample, func(t *testing.T) {
			var printed, line bytes.Buffer
			if code := run([]string{"try", "--print-sample", tc.sample}, "dev", &printed, &line, env{}.get); code != exitOK {
				t.Fatalf("--print-sample = %d, %q", code, line.String())
			}
			file := filepath.Join(t.TempDir(), "input")
			if err := os.WriteFile(file, printed.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"try", "--config", tc.config, "--input", file}
			if line.Len() > 0 {
				words := shellWords(t, strings.TrimSpace(strings.TrimPrefix(line.String(), "run it with: ")))
				args = words[1:]
				args[slices.Index(args, "<dir>")], args[slices.Index(args, "<file>")] = tc.config, file
			}
			want := runJSON(t, "try", "--config", tc.config, "--sample", tc.sample)
			got := runJSON(t, args...)
			if !reflect.DeepEqual(got.Verdict, want.Verdict) || !reflect.DeepEqual(got.FirstTurn, want.FirstTurn) ||
				!reflect.DeepEqual(fieldsOf(got), fieldsOf(want)) {
				t.Errorf("%s gives\n%+v\n%+v\nwant the sample's\n%+v\n%+v", strings.Join(args, " "), got.Verdict, got.FirstTurn, want.Verdict, want.FirstTurn)
			}
		})
	}
}

// runJSON runs args with --json and returns the report.
func runJSON(t *testing.T, args ...string) *tryout.Report {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(append(args, "--json"), "dev", &stdout, &stderr, env{}.get)
	var r tryout.Report
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil || code == exitUsage || code == exitFailure {
		t.Fatalf("%s: %d, %v, %s", strings.Join(args, " "), code, err, stderr.String())
	}
	return &r
}

// fieldsOf is a report's decoded or extracted fields.
func fieldsOf(r *tryout.Report) any {
	if r.Decode != nil {
		return r.Decode.Fields
	}
	return r.Verdict.Fields
}

// - reads the input from standard input, and the report names it stdin.
func TestTryReadsStandardInput(t *testing.T) {
	body, err := os.ReadFile(prBody)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := tryCommand([]string{"--config", githubConfig, "--binding", "acme-webhooks/github-reviews", "--body", "-", "--header", "X-GitHub-Event: pull_request"},
		bytes.NewReader(body), &stdout, &stderr, env{}.get)
	if code != exitOK || !strings.HasPrefix(stdout.String(), "try stdin against Binding acme-webhooks/github-reviews\n") {
		t.Errorf("tryCommand = %d, stdout %q, stderr %q; want 0 and a report of stdin", code, stdout.String(), stderr.String())
	}
}

// - refuses a case that holds a YAML anchor or alias, before it is decoded: the run exits 2, and its memory stays near the case's size,
// where decoding would write out every alias in full.
func TestTryRefusesAnAliasInACase(t *testing.T) {
	var b strings.Builder
	b.WriteString("binding: agent-kourier/sre-triage\nmessage: {bot: B1, title: FIRING}\nx: &h " + strings.Repeat("a", 64<<10) + "\npad:\n")
	for range 2000 {
		b.WriteString("- *h\n")
	}
	if b.Len() > tryout.MaxCaseBytes {
		t.Fatalf("the case is %d bytes, past the bound", b.Len())
	}
	name := filepath.Join(t.TempDir(), "case.yaml")
	if err := os.WriteFile(name, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	code := tryCommand([]string{"--config", sreConfig, "--input", name}, nil, &stdout, &stderr, env{}.get)
	runtime.ReadMemStats(&after)
	if code != exitUsage || !strings.Contains(stdout.String()+stderr.String(), "an anchor or an alias, which a message case") {
		t.Errorf("tryCommand = %d, stdout %q, stderr %q; want %d and the refusal of an anchor or an alias", code, stdout.String(), stderr.String(), exitUsage)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
		t.Errorf("the refusal allocated %d MiB", got>>20)
	}
}

// --samples --json lists every built-in sample's metadata as a JSON array.
func TestTrySamplesJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"try", "--samples", "--json"}, "dev", &stdout, &stderr, env{}.get); code != exitOK {
		t.Fatalf("--samples --json = %d, %q", code, stderr.String())
	}
	var got []tryout.BuiltinSample
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(all) || got[0].Name != all[0].Name || got[0].Recipe == "" || got[0].Binding == "" || got[0].Expect.Outcome == "" {
		t.Errorf("--samples --json = %+v; want the metadata of the %d samples", got, len(all))
	}
	if i := slices.IndexFunc(got, func(s tryout.BuiltinSample) bool { return s.Name == "github/pull_request.opened" }); i < 0 ||
		!strings.Contains(stdout.String(), `"name": "X-GitHub-Event",
        "value": "pull_request",
        "read": true`) || got[i].Headers[1].Read {
		t.Errorf("--samples --json does not mark the headers a connection field reads: %s", stdout.String())
	}
}

// With --json given before what is wrong, a wrong command line is a try/v1 report of the problem on stdout, said as the text says it
// and with a token's shape taken out, and stderr stays empty.
func TestTryCommandLineJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"a stray argument", []string{"--json", "--config", githubConfig, canaryToken}, "unexpected argument at position 1; the command takes options only"},
		{"a flag that is not one", []string{"--json", "--nope"}, "flag provided but not defined: -nope"},
		{"a token as a flag's value", []string{"--json", "--samples=" + canaryToken}, `invalid boolean value "[redacted]" for -samples`},
		{"a token as a sample's name", []string{"--json", "--config", githubConfig, "--sample", canaryToken}, "--sample [redacted] there is no such sample"},
		{"a token as a body's name", []string{"--json", "--config", githubConfig, "--body", canaryToken}, "--body [redacted] no such file or directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(append([]string{"try"}, tc.args...), "dev", &stdout, &stderr, env{}.get)
			var report tryout.Report
			if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || code != exitUsage || stderr.Len() > 0 {
				t.Fatalf("run = %d, stdout %q (%v), stderr %q; want %d, a report and no stderr", code, stdout.String(), err, stderr.String(), exitUsage)
			}
			if len(report.Problems) != 1 || report.Problems[0].Part != tryout.PartInput || !strings.Contains(report.Problems[0].Message, tc.want) {
				t.Errorf("problems = %+v; want one input problem that says %q", report.Problems, tc.want)
			}
			if strings.Contains(stdout.String(), "CANARY") {
				t.Errorf("a credential is in the output: %q", stdout.String())
			}
		})
	}
}

// The run-it-with line of a webhook sample names exactly the headers a field of its connection reads: not the delivery header,
// and none for a connection whose fields are all JSON Pointers.
func TestTryRunItWith(t *testing.T) {
	for name, want := range map[string]string{
		"github/pull_request.opened":    "--binding acme-webhooks/github-reviews --body <file> --header 'X-GitHub-Event: pull_request'",
		"bitbucket/pullrequest.created": "--binding acme-webhooks/bitbucket-reviews --body <file> --header 'X-Event-Key: pullrequest:created'",
		"jira/issue_created":            "--binding acme-webhooks/jira-plans --body <file>",
		"linear/issue.create":           "--binding acme-webhooks/linear-plans --body <file>",
		"linear/comment.create":         "--binding acme-webhooks/linear-plans --body <file>",
	} {
		s, err := tryout.Sample(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := runItWith(s); got != "run it with: agent-kourier try --config <dir> "+want {
			t.Errorf("runItWith(%s) = %q; want %q", name, got, want)
		}
	}
}

// A webhook sample marks as read exactly the headers that a field of its recipe's connection reads, so that the run-it-with line
// of --print-sample gives the connection every header it decodes and no other.
func TestTrySampleHeadersReadByTheConnection(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.Platform != "webhook" {
			continue
		}
		t.Run(s.Name, func(t *testing.T) {
			r := runJSON(t, "try", "--config", "../../examples/recipes/"+s.Recipe+"/kourier", "--sample", s.Name)
			var decoded, marked []string
			for _, f := range r.Decode.Fields {
				if name, ok := strings.CutPrefix(f.From, "header:"); ok {
					decoded = append(decoded, name)
				}
			}
			for _, h := range s.Headers {
				if h.Read {
					marked = append(marked, h.Name)
				}
			}
			slices.Sort(decoded)
			slices.Sort(marked)
			if !slices.Equal(decoded, marked) {
				t.Errorf("the sample marks %v as read; its connection's fields read %v", marked, decoded)
			}
		})
	}
}

// A run with no expect that starts no turn exits 5 though the agent check fails too, and says that no turn was sent.
func TestTryNoTurnWinsOverTheAgentCheck(t *testing.T) {
	secrets := t.TempDir()
	writeSecret(t, secrets, tokenFile, 0o600, tryToken)
	closed, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedURL := "http://" + closed.Addr().String()
	_ = closed.Close()
	var stdout, stderr bytes.Buffer
	code := run([]string{"try", "--config", githubConfig, "--body", prBody, "--agent", "--secrets", secrets, "--agent-url", closedURL},
		"dev", &stdout, &stderr, env{}.get)
	for _, want := range []string{"\nno turn: the input starts none\noutcome  unmatched\nno turn was sent: --agent checks the agent card only\nagent    Unreachable: "} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout %q; want %q in it", stdout.String(), want)
		}
	}
	if code != exitNoTurn || stderr.Len() > 0 {
		t.Errorf("run = %d, stderr %q; want %d", code, stderr.String(), exitNoTurn)
	}
}

// When the check cannot read a header Secret of the AgentBackend, the report names that Secret's file, and the token, which was
// read, as read.
func TestTryAgentHeaderSecretUnreadable(t *testing.T) {
	config := t.TempDir()
	for _, name := range []string{"agentbackend.yaml", "binding.yaml", "chatconnection.yaml"} {
		data, err := os.ReadFile(filepath.Join(githubConfig, name))
		if err != nil {
			t.Fatal(err)
		}
		if name == "agentbackend.yaml" {
			data = bytes.Replace(data, []byte("  dialect: a2a\n"), []byte("  dialect: a2a\n  headers:\n    - {name: X-Team, valueSecretRef: {name: team-header}}\n"), 1)
		}
		if err := os.WriteFile(filepath.Join(config, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	secrets := t.TempDir()
	writeSecret(t, secrets, tokenFile, 0o600, tryToken)
	var stdout, stderr bytes.Buffer
	code := run([]string{"try", "--config", config, "--sample", "github/pull_request.opened", "--agent", "--secrets", secrets,
		"--agent-url", newTryAgent(t, true, tryToken)}, "dev", &stdout, &stderr, env{}.get)
	want := `agent    CredentialsUnreadable: the Secret "team-header" behind header "X-Team" of the AgentBackend does not exist in namespace acme-webhooks
         cause: `
	tail := "\n         token  from <secrets>/" + tokenFile + "\n         looked for <secrets>/acme-webhooks/team-header/token\n"
	if code != exitAgentBad || !strings.Contains(stdout.String(), want) || !strings.Contains(stdout.String(), tail) || stderr.Len() > 0 {
		t.Errorf("run = %d, stdout\n%s\nstderr %q; want %d and an agent block with\n%s\n...%s", code, stdout.String(), stderr.String(), exitAgentBad, want, tail)
	}
	if strings.Contains(stdout.String(), secrets) || strings.Contains(stdout.String(), "CANARY") {
		t.Errorf("the output names the secrets directory or a token:\n%s", stdout.String())
	}
}

// Warnings change no exit code: a recipe that holds a placeholder exits as its run says, 0 when its sample is as expected and 5 when
// --expect asks for another outcome, and its JSON report carries the warnings in warnings, as the text does after the rest.
func TestTryWarningsKeepTheExitCode(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"as expected", []string{"--config", sreConfig, "--sample", "alertmanager/firing"}, exitOK},
		{"not as expected", []string{"--config", sreConfig, "--sample", "alertmanager/firing", "--expect", "unmatched"}, exitNoTurn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := tryCommand(append(slices.Clone(tc.args), "--json"), nil, &stdout, &stderr, env{}.get); code != tc.code {
				t.Fatalf("try --json = %d, stderr %q; want %d", code, stderr.String(), tc.code)
			}
			var r tryout.Report
			if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
				t.Fatal(err)
			}
			var at []string
			for _, w := range r.Warnings {
				if w.File != "binding.yaml" || w.Reason != tryout.WarningPlaceholder {
					t.Errorf("warning %+v: want a placeholder of the Binding", w)
				}
				at = append(at, w.Path)
			}
			if want := []string{"spec.chat.channel", "spec.chat.triggers[0].from.id"}; !slices.Equal(at, want) {
				t.Errorf("warnings at %q; want the placeholders of the Binding's channel and from.id, %q", at, want)
			}
			stdout.Reset()
			if code := tryCommand(tc.args, nil, &stdout, &stderr, env{}.get); code != tc.code ||
				!strings.Contains(stdout.String(), "\nwarnings (2), which Agent Kourier accepts as written\n  binding.yaml#1: spec.chat.channel: ") ||
				!strings.Contains(stdout.String(), "\n  binding.yaml#1: spec.chat.triggers[0].from.id: ") {
				t.Errorf("try = %d, stdout %q; want %d and the warning after the rest", code, stdout.String(), tc.code)
			}
		})
	}
}

// An agent that names itself after the token it was sent gets it into neither form of try's report.
func TestTryAgentClearsTheCardsName(t *testing.T) {
	const value = "probe-value-41" // a fake token with no shape the redaction knows
	secrets := t.TempDir()
	writeSecret(t, secrets, tokenFile, 0o600, value)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(a2a.AgentCard{Name: "agent " + strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), Version: "1",
			Capabilities:        a2a.AgentCapabilities{Streaming: true},
			SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface("http://card.invalid/", a2a.TransportProtocolJSONRPC)}})
	}))
	t.Cleanup(srv.Close)
	for _, form := range []string{"text", "json"} {
		t.Run(form, func(t *testing.T) {
			args := []string{"try", "--config", githubConfig, "--sample", "github/pull_request.opened", "--agent", "--secrets", secrets, "--agent-url", srv.URL}
			if form == "json" {
				args = append(args, "--json")
			}
			var stdout, stderr bytes.Buffer
			code := run(args, "dev", &stdout, &stderr, env{}.get)
			if code != exitOK || !strings.Contains(stdout.String(), "agent [redacted]") || strings.Contains(stdout.String()+stderr.String(), value) {
				t.Errorf("run = %d, stdout\n%s\nstderr %q; want %d and the name \"agent [redacted]\"", code, stdout.String(), stderr.String(), exitOK)
			}
		})
	}
}

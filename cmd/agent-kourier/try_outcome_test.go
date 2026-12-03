package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/chat"
	chatwebhook "github.com/agentkourier/agent-kourier/internal/chat/webhook"
	"github.com/agentkourier/agent-kourier/internal/render"
	"github.com/agentkourier/agent-kourier/internal/samples"
	"github.com/agentkourier/agent-kourier/internal/trigger"
)

// promptConfig is a recipe whose Binding has no botMessage trigger.
const promptConfig = "../../examples/recipes/prompt-agent/kourier"

// tryRun runs `agent-kourier try` with args.
func tryRun(t *testing.T, args ...string) tryResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"try"}, args...), "dev", &stdout, &stderr, env{}.get)
	return tryResult{stdout.String(), stderr.String(), code}
}

// tryFile writes data to a file for --body or --input.
func tryFile(t *testing.T, data string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// edited is the file at path with each old of the pairs (old, new) replaced by its new; each old must be in it.
func edited(t *testing.T, path string, pairs ...string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return editedText(t, string(data), pairs...)
}

// editedText is edited for text.
func editedText(t *testing.T, text string, pairs ...string) string {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(text, pairs[i]) {
			t.Fatalf("the text does not hold %q", pairs[i])
		}
		text = strings.ReplaceAll(text, pairs[i], pairs[i+1])
	}
	return text
}

// messageCase is the case of the built-in message sample name, changed as edited changes one.
func messageCase(t *testing.T, name string, pairs ...string) string {
	t.Helper()
	s, err := tryout.Sample(name)
	if err != nil {
		t.Fatal(err)
	}
	return editedText(t, string(s.Input().Case), pairs...)
}

// The exit code of a report: with an expect, 0 when it held and the agent check, if asked, is OK, 5 when it did not hold and 6 when
// it held and the check is not OK, whether or not a turn would start. Without one, 5 when no turn would start, which wins over 6.
func TestTryExitCodes(t *testing.T) {
	secrets := t.TempDir()
	writeSecret(t, secrets, tokenFile, 0o600, tryToken)
	agents := map[string][]string{
		"no agent check": nil,
		"agent OK":       {"--agent", "--secrets", secrets, "--agent-url", newTryAgent(t, true, tryToken)},
		"agent not OK":   {"--agent", "--secrets", secrets, "--agent-url", newTryAgent(t, true, "CANARY-another-token")},
	}
	inputs := map[string][]string{
		"turn":    {"--config", githubConfig, "--body", prBody, "--header", "X-GitHub-Event: pull_request"},
		"no turn": {"--config", githubConfig, "--body", prBody},
	}
	expects := map[string]map[string][]string{
		"no expect":       {"turn": nil, "no turn": nil},
		"expect held":     {"turn": {"--expect", "matched:0"}, "no turn": {"--expect", "unmatched"}},
		"expect not held": {"turn": {"--expect", "unmatched"}, "no turn": {"--expect", "matched:0"}},
	}
	for _, tc := range []struct {
		expect, input                 string
		noAgent, agentOK, agentFailed int
	}{
		{"no expect", "turn", 0, 0, 6},
		{"no expect", "no turn", 5, 5, 5},
		{"expect held", "turn", 0, 0, 6},
		{"expect held", "no turn", 0, 0, 6},
		{"expect not held", "turn", 5, 5, 5},
		{"expect not held", "no turn", 5, 5, 5},
	} {
		for agent, want := range map[string]int{"no agent check": tc.noAgent, "agent OK": tc.agentOK, "agent not OK": tc.agentFailed} {
			t.Run(tc.expect+"/"+tc.input+"/"+agent, func(t *testing.T) {
				args := append(append(append([]string{}, inputs[tc.input]...), expects[tc.expect][tc.input]...), agents[agent]...)
				got := tryRun(t, args...)
				if got.code != want || got.stderr != "" {
					t.Errorf("exit code %d, stderr %q; want %d\n%s", got.code, got.stderr, want, got.stdout)
				}
				if strings.Contains(got.stdout, "first turn (") != (tc.input == "turn") {
					t.Errorf("the input is not one that starts %s:\n%s", tc.input, got.stdout)
				}
			})
		}
	}
}

// Every built-in sample holds its own expect against its recipe, so it exits 0, whether or not it starts a turn.
func TestTryEverySampleExitsOK(t *testing.T) {
	all, err := tryout.Samples()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if got := tryRun(t, "--config", "../../examples/recipes/"+s.Recipe+"/kourier", "--sample", s.Name); got.code != exitOK {
			t.Errorf("%s: exit code %d, want %d\n%s%s", s.Name, got.code, exitOK, got.stdout, got.stderr)
		}
	}
}

// closed and refused are expects of --expect and of a case, with a trigger and, in a case, fields.
func TestTryExpectsAnInputThatATriggerTookAndThatStartsNoTurn(t *testing.T) {
	prose := []string{"- KubePodCrashLooping'", "- Kube Pod'", "alertname: KubePodCrashLooping,", "alertname: Kube Pod,"}
	refused := tryFile(t, messageCase(t, "alertmanager/firing", append(prose, "outcome: matched", "outcome: refused")...))
	stillMatched := tryFile(t, messageCase(t, "alertmanager/firing", prose...))
	badSHA := []string{"--config", githubConfig, "--body", tryGoldens + "/inputs/badsha.json", "--header", "X-GitHub-Event: pull_request"}
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"a case that expects closed", []string{"--config", sreConfig, "--sample", "alertmanager/resolved"}, exitOK, "\nexpect   as expected (closed, trigger 0, fields alertname, key, state)\n"},
		{"--expect closed:0", []string{"--config", sreConfig, "--sample", "alertmanager/resolved", "--expect", "closed:0"}, exitOK, "\nexpect   as expected (closed, trigger 0)\n"},
		{"--expect matched of a close", []string{"--config", sreConfig, "--sample", "alertmanager/resolved", "--expect", "matched:0"}, exitNoTurn,
			"\nexpect   mismatch: outcome: want matched, got closed\n"},
		{"a case that expects refused", []string{"--config", sreConfig, "--input", refused}, exitOK, "\nexpect   as expected (refused, trigger 0, fields alertname, key, state)\n"},
		{"a case that expects matched of a refused turn", []string{"--config", sreConfig, "--input", stillMatched}, exitNoTurn,
			"\nexpect   mismatch: outcome: want matched, got refused\n"},
		{"--expect refused:0 of an event", append(badSHA, "--expect", "refused:0"), exitOK, "\nexpect   as expected (refused, trigger 0)\n"},
		{"a case with another field", []string{"--config", sreConfig, "--input", tryFile(t, messageCase(t, "alertmanager/firing", "fields: {state: FIRING", "fields: {state: RESOLVED"))},
			exitNoTurn, "\nexpect   mismatch: field state: want \"RESOLVED\", got \"FIRING\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tryRun(t, tc.args...); got.code != tc.code || !strings.Contains(got.stdout, tc.want) {
				t.Errorf("exit code %d, stderr %q, stdout\n%s\nwant %d and %q", got.code, got.stderr, got.stdout, tc.code, tc.want)
			}
		})
	}
}

// The text cuts and cleans each value of a field that differs from the expect, as it does every other value of the input, and the JSON
// report has it whole.
func TestTryExpectMismatchValuesAreCut(t *testing.T) {
	long := strings.Repeat("a", 200)
	shown := strings.Repeat("a", tryValueWidth-1) + "…"
	file := tryFile(t, messageCase(t, "alertmanager/firing", "- KubePodCrashLooping'", "- "+long+"'", "outcome: matched", "outcome: refused", "alertname: KubePodCrashLooping,", `alertname: "b\x1b[31m`+strings.Repeat("b", 200)+`",`))
	got := tryRun(t, "--config", sreConfig, "--input", file)
	_, after, _ := strings.Cut(got.stdout, "\nexpect ")
	text := strings.Join(strings.Fields(after), " ")
	if want := `mismatch: field alertname: want "b [31m` + strings.Repeat("b", tryValueWidth-7) + `…", got "` + shown + `"`; text != want || got.code != exitNoTurn {
		t.Errorf("exit code %d, expect\n%s\nwant %d,\n%s", got.code, text, exitNoTurn, want)
	}
	whole := runJSON(t, "try", "--config", sreConfig, "--input", file).Expect.Mismatches
	if want := []string{`field alertname: want "b\x1b[31m` + strings.Repeat("b", 200) + `", got "` + long + `"`}; !slices.Equal(whole, want) {
		t.Errorf("mismatches = %q; want %q", whole, want)
	}
}

// The text says why nothing starts, in the words of what stopped it.
func TestTryTextSaysWhatStoppedTheTurn(t *testing.T) {
	const firing = "alertmanager/firing"
	sre := []string{"--config", sreConfig}
	github := []string{"--config", githubConfig, "--header", "X-GitHub-Event: pull_request"}
	emptyKey := t.TempDir()
	for _, name := range []string{"agentbackend.yaml", "chatconnection.yaml"} {
		if err := os.WriteFile(filepath.Join(emptyKey, name), []byte(edited(t, filepath.Join(sreConfig, name))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(emptyKey, "binding.yaml"), []byte(edited(t, filepath.Join(sreConfig, "binding.yaml"),
		`(?P<key>[^(|]*[^(|\s])`, `(?P<key>)`, "closeWhen: {state: RESOLVED}", "closeWhen: {state: RESOLVED, alertname: KubePodCrashLooping}")), 0o600); err != nil {
		t.Fatal(err)
	}
	chatCase := tryFile(t, messageCase(t, firing, "binding: agent-kourier/sre-triage\n", ""))
	for _, tc := range []struct {
		name string
		args []string
		want []string
		not  string
	}{
		{"a close", append(sre, "--sample", "alertmanager/resolved"), []string{"  outcome    matched by trigger 0 (botMessage)\n",
			"\nno turn: the message is a close: its fields satisfy closeWhen (state RESOLVED), so the broker starts no turn and closes\n         the key's open thread, if there is one (not evaluated)\n"}, "first turn"},
		{"a close with an empty key", []string{"--config", emptyKey, "--sample", "alertmanager/resolved"}, []string{
			"\nno turn: the message is a close: its fields satisfy closeWhen (alertname KubePodCrashLooping, state RESOLVED), so the\n         broker starts no turn; its key is empty, so there is no thread to close\n"}, "not sent: "},
		{"a refused value names its characters", append(sre, "--input", tryFile(t, messageCase(t, firing, "- KubePodCrashLooping'", "- Kube Pod'"))), []string{
			"\nfirst turn refused: the template reads .Fields.alertname, which holds a character other than ASCII letters, digits and \"_.-:\"; no turn starts\n"}, "allowed set"},
		{"no channel", append(github, "--body", tryFile(t, edited(t, prBody, `"full_name"`, `"gone"`))), []string{
			"\ndecode   unmapped (no_channel): the connection drops the event; it reads the channel from /repository/full_name\n"}, ""},
		{"no actor", append(github, "--body", tryFile(t, edited(t, prBody, `"login"`, `"gone"`))), []string{
			"\ndecode   ignored (no_actor): the connection drops the event; it reads the actor from /sender/login, /comment/user/login, /review/user/login\n"}, ""},
		{"no thread", append(github, "--body", tryFile(t, edited(t, prBody, `"number"`, `"gone"`))), []string{
			"\ndecode   unmapped (no_thread): the connection drops the event; it reads the thread from the field number\n"}, ""},
		{"a thread with a colon", append(github, "--body", tryFile(t, edited(t, prBody, `"number":42`, `"number":"4:2"`))), []string{
			"\ndecode   unmapped (bad_id): the connection drops the event; it reads the thread from the field number, whose value must pass the id check and hold no colon\n"}, ""},
		{"a malformed body", append(github, "--body", tryFile(t, "[]")), []string{"\ndecode   malformed (schema): the connection drops the event\n"}, ""},
		{"a value a later one replaced", append(github, "--body", tryFile(t, edited(t, prBody, `"number":42,"pull_request"`, `"issue":{"number":43},"pull_request"`, `"number":42`, `"number":"4 2"`))), []string{
			`  number    id    /issue/number           43  (passed over /pull_request/number: "4 2" holds a character other than ASCII letters, digits and _.-:/)`}, ""},
		{"no bot trigger", []string{"--config", promptConfig, "--input", chatCase}, []string{
			"\ntriggers (0), first match wins\n  outcome  other_bot: the Binding has no botMessage trigger\n"}, ""},
		{"a bot no trigger names", append(sre, "--input", tryFile(t, messageCase(t, firing, "B0REPLACEME", "B0OTHER"))), []string{
			"  outcome  other_bot\n"}, "no botMessage trigger"},
		{"a reply in a thread", append(sre, "--input", tryFile(t, messageCase(t, firing, "message:\n", "message:\n  inThread: true\n"))), []string{
			"  outcome  ignored: a bot's reply in a thread, on which no botMessage trigger is tried\n"}, ""},
		{"a message the adapter drops", append(sre, "--body", tryFile(t, `{"type":"message","subtype":"channel_join","user":"U1","text":"joined","ts":"1700000000.000200"}`)), []string{
			"  outcome  ignored: the Slack adapter drops the message before any trigger sees it (a subtype it does not read, or nothing to read)\n"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tryRun(t, tc.args...)
			for _, want := range tc.want {
				if !strings.Contains(got.stdout, want) {
					t.Errorf("stderr %q, stdout\n%s\nwant %q in it", got.stderr, got.stdout, want)
				}
			}
			if tc.not != "" && strings.Contains(got.stdout, tc.not) {
				t.Errorf("stdout\n%s\nwant no %q in it", got.stdout, tc.not)
			}
		})
	}
}

// A webhook sample on a Slack Binding is refused for the platform, not for its headers.
func TestTryWebhookSampleOnASlackBinding(t *testing.T) {
	got := tryRun(t, "--config", sreConfig, "--binding", "agent-kourier/sre-triage", "--sample", "github/pull_request.opened")
	want := "agent-kourier try: --sample github/pull_request.opened: the input is a webhook event, and ChatConnection agent-kourier/slack is platform slack\n"
	if got.code != exitUsage || got.stderr != want {
		t.Errorf("exit code %d, stderr %q; want %d, %q", got.code, got.stderr, exitUsage, want)
	}
}

// --help says when the report says why a trigger did not take the input, as VerdictReport.Why holds it, and names every outcome an
// expect takes, and the exit codes an expect decides.
func TestTryHelp(t *testing.T) {
	help := strings.Join(strings.Fields(tryRun(t, "--help").stderr), " ")
	for _, o := range samples.Outcomes() {
		if !strings.Contains(help, string(o)) {
			t.Errorf("--help does not name the outcome %s", o)
		}
	}
	for _, want := range []string{
		"which trigger takes it (or, when it is unmatched or excluded, where each turned it away)",
		"and for matched, closed and refused the trigger's index",
		"With an expect (the input's own or --expect): 0 it held",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("--help = %q; want %q in it", help, want)
		}
	}
	for name, tc := range map[string]struct {
		args []string
		why  bool
	}{
		"matched":   {[]string{"--config", githubConfig, "--body", prBody, "--header", "X-GitHub-Event: pull_request"}, false},
		"unmatched": {[]string{"--config", githubConfig, "--body", prBody}, true},
		"excluded":  {[]string{"--config", githubConfig, "--sample", "github/pull_request.draft"}, true},
		"other_bot": {[]string{"--config", sreConfig, "--input", tryFile(t, messageCase(t, "alertmanager/firing", "B0REPLACEME", "B0OTHER"))}, false},
	} {
		v := runJSON(t, append([]string{"try"}, tc.args...)...).Verdict
		if v.Outcome != name || (len(v.Why) > 0) != tc.why || tc.why && len(v.Why) != v.TriggerCount {
			t.Errorf("%s: why = %+v of %d triggers; --help says each trigger is there when the input is unmatched or excluded", v.Outcome, v.Why, v.TriggerCount)
		}
	}
}

// The characters the text names for a refused value are the ones the code refuses by: each ASCII byte is tried in each value.
func TestTryNamedCharactersAreTheOnesChecked(t *testing.T) {
	named := func(set string, c byte) bool {
		return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || strings.IndexByte(set, c) >= 0
	}
	for _, ref := range []string{"Fields.app", "State", "Key", "Channel", "Link"} {
		for c := range 128 {
			value := "a" + string(rune(c)) + "b"
			m := trigger.Match{Binding: "ns/b", PromptTemplate: "{{ ." + ref + " }}", Fields: map[string]string{},
				Message: chat.Inbound{At: chat.Ref{Channel: "C1"}, Bot: &chat.BotMessage{ID: "B1"}}}
			link := "https://acme.slack.com/archives/C1"
			switch ref {
			case "Fields.app":
				m.Fields["app"] = value
			case "State", "Key":
				m.Fields[strings.ToLower(ref)] = value
			case "Channel":
				m.Message.At.Channel = value
			case "Link":
				link += value
			}
			_, err := m.FirstTurn(link)
			var refused *render.RefusedError
			if isRefused := errors.As(err, &refused) && refused.Reason == render.ReasonCharacters; isRefused == named(refusedCharacters(ref), byte(c)) {
				t.Errorf(".%s with %q: refused %t (%v); the text names %q", ref, rune(c), isRefused, err, refusedCharacters(ref))
			}
		}
	}
	// An id value's check, which the decode makes: the same body as badsha.json, one byte of its head SHA changed.
	config, err := readConfigDir(t.Context(), githubConfig)
	if err != nil {
		t.Fatal(err)
	}
	words := problemWords(chatwebhook.ProblemCharacter)
	if !strings.HasSuffix(words, " "+idExtra) {
		t.Errorf("problemWords = %q; want it to name %q", words, idExtra)
	}
	for c := range 128 {
		quoted, err := json.Marshal("a" + string(rune(c)) + "b")
		if err != nil {
			t.Fatal(err)
		}
		r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: config, Input: tryout.Input{Body: []byte(edited(t, prBody, `"9f1c2ab"`, string(quoted)))}})
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(r.Decode.Fields, func(f tryout.FieldReport) bool { return f.Name == "headSHA" })
		if f := r.Decode.Fields[i]; f.Invalid == named(idExtra, byte(c)) {
			t.Errorf("an id value with %q: invalid %t; the text names %q", rune(c), f.Invalid, idExtra)
		}
	}
}

// A URL that the command refuses is shown without its credentials, its query and its fragment.
func TestShownURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://acme.slack.com":                              "https://acme.slack.com",
		"https://acme.slack.com/a%20b":                        "https://acme.slack.com/a%20b",
		"http://127.0.0.1:8080/a?token=CANARY":                "http://127.0.0.1:8080/a?[redacted]",
		"http://127.0.0.1:8080/#CANARY":                       "http://127.0.0.1:8080/#[redacted]",
		"https://CANARY:CANARY@acme.slack.com/?CANARY#CANARY": "https://[redacted]@acme.slack.com/?[redacted]#[redacted]",
		"https://CANARY@acme.slack.com":                       "https://[redacted]@acme.slack.com",
		"http://[::1]:8080":                                   "http://[::1]:8080",
		"not-a-url":                                           "not-a-url",
		"127.0.0.1:8080":                                      "127.0.0.1:8080",
		"user:CANARY@127.0.0.1:8080":                          "[redacted]",
		"http://u:CANARY%zz@127.0.0.1:8080":                   "[redacted]",
		"http://127.0.0.1:port/?CANARY":                       "[redacted]",
		"mailto:a?CANARY":                                     "[redacted]",
		"/path#CANARY":                                        "[redacted]",
		"":                                                    "",
	} {
		if got := shownURL(raw); got != want {
			t.Errorf("shownURL(%q) = %q; want %q", raw, got, want)
		}
	}
	for _, args := range [][]string{
		{"--agent", "--agent-url", "http://127.0.0.1:8080/?token=CANARY"},
		{"--agent", "--agent-url", "http://127.0.0.1:8080/#CANARY"},
		{"--agent", "--agent-url", "http://u:CANARY@127.0.0.1:8080/"},
		{"--workspace-url", "https://acme.slack.com/?CANARY"},
		{"--workspace-url", "https://acme.slack.com/#CANARY"},
	} {
		got := tryRun(t, append([]string{"--config", sreConfig, "--sample", "alertmanager/firing"}, args...)...)
		if got.code != exitUsage || !strings.Contains(got.stderr, args[len(args)-2]+" http") || !strings.Contains(got.stderr, "[redacted]") || strings.Contains(got.stdout+got.stderr, "CANARY") {
			t.Errorf("%v: exit code %d, stderr %q; want %d and the URL with its secret redacted", args, got.code, got.stderr, exitUsage)
		}
	}
}

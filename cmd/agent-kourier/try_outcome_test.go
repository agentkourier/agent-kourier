package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
				// Every run with --agent says that no turn was sent, whatever the input and the check come to; one without it does not.
				if strings.Contains(got.stdout, "\nno turn was sent: --agent checks the agent card only\nagent    ") != (agent != "no agent check") {
					t.Errorf("the text does not say of the agent check alone that no turn was sent:\n%s", got.stdout)
				}
				if a := runJSON(t, append([]string{"try"}, args...)...).Agent; (a != nil) != (agent != "no agent check") || a != nil && a.TurnSent {
					t.Errorf("agent = %+v; want a check that sent no turn with --agent, and none without", a)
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
		{"a sample that expects closed", []string{"--config", sreConfig, "--sample", "alertmanager/resolved"}, exitOK, "\nexpect   from the sample: as expected (closed, trigger 0, fields alertname, key, state)\n"},
		{"--expect closed:0", []string{"--config", sreConfig, "--sample", "alertmanager/resolved", "--expect", "closed:0"}, exitOK, "\nexpect   from --expect: as expected (closed, trigger 0)\n"},
		{"--expect matched of a close", []string{"--config", sreConfig, "--sample", "alertmanager/resolved", "--expect", "matched:0"}, exitNoTurn,
			"\nexpect   from --expect: mismatch: outcome: want matched, got closed\n"},
		{"a case that expects refused", []string{"--config", sreConfig, "--input", refused}, exitOK, "\nexpect   from the case: as expected (refused, trigger 0, fields alertname, key, state)\n"},
		{"a case that expects matched of a refused turn", []string{"--config", sreConfig, "--input", stillMatched}, exitNoTurn,
			"\nexpect   from the case: mismatch: outcome: want matched, got refused\n"},
		{"--expect refused:0 of an event", append(badSHA, "--expect", "refused:0"), exitOK, "\nexpect   from --expect: as expected (refused, trigger 0)\n"},
		{"a case with another field", []string{"--config", sreConfig, "--input", tryFile(t, messageCase(t, "alertmanager/firing", "fields: {state: FIRING", "fields: {state: RESOLVED"))},
			exitNoTurn, "\nexpect   from the case: mismatch: field state: want \"RESOLVED\", got \"FIRING\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tryRun(t, tc.args...); got.code != tc.code || !strings.Contains(got.stdout, tc.want) {
				t.Errorf("exit code %d, stderr %q, stdout\n%s\nwant %d and %q", got.code, got.stderr, got.stdout, tc.code, tc.want)
			}
		})
	}
}

// Every outcome word is the report's one outcome, in the text and in the JSON, with the trigger that took the input when one did, for a run
// with no expect; the same word given to --expect holds, and the verdict has no outcome of its own.
func TestTryEveryOutcome(t *testing.T) {
	firing := func(pairs ...string) []string {
		message, _, _ := strings.Cut(messageCase(t, "alertmanager/firing", pairs...), "expect:") // the case with no expect, its last key
		return []string{"--config", sreConfig, "--input", tryFile(t, message)}
	}
	github := func(body string) []string {
		return []string{"--config", githubConfig, "--body", tryFile(t, body), "--header", "X-GitHub-Event: pull_request"}
	}
	pr := func(pairs ...string) []string { return github(edited(t, prBody, pairs...)) }
	inputs := tryGoldens + "/inputs/"
	const none = -1
	covered := map[samples.Outcome]bool{}
	for _, tc := range []struct {
		word    samples.Outcome
		args    []string
		trigger int
	}{
		{samples.OutcomeMatched, pr(), 0},
		{samples.OutcomeMatched, firing(), 0},
		{samples.OutcomeClosed, firing("[FIRING:1]", "[RESOLVED]", "FIRING (1)", "RESOLVED"), 0},
		{samples.OutcomeRefused, github(edited(t, inputs+"badsha.json")), 0},
		{samples.OutcomeRefused, firing("- KubePodCrashLooping'", "- Kube Pod'"), 0},
		{samples.OutcomeUnmatched, pr(`"opened"`, `"labeled"`), none},
		{samples.OutcomeUnmatched, firing("receiver=slack-critical", "receiver=other"), none},
		{samples.OutcomeExcluded, pr(`"draft":false`, `"draft":true`), none},
		{samples.OutcomeExcluded, firing("- KubePodCrashLooping'", "- Watchdog'"), none},
		{samples.OutcomeOtherBot, firing("B0REPLACEME", "B0OTHER"), none},
		{samples.OutcomeIgnored, firing("message:\n", "message:\n  inThread: true\n"), none},
		{samples.OutcomeIgnored, pr(`"login"`, `"gone"`), none},
		{samples.OutcomeSelf, github(edited(t, inputs+"own.json")), none},
		{samples.OutcomeUnmapped, pr(`"full_name"`, `"gone"`), none},
		{samples.OutcomeMalformed, github("[]"), none},
		{samples.OutcomeOtherChannel, github(edited(t, inputs+"other.json")), none},
	} {
		covered[tc.word] = true
		t.Run(string(tc.word)+"/"+tc.args[2], func(t *testing.T) {
			got := tryRun(t, tc.args...)
			line, flag, code := "\noutcome  "+string(tc.word), string(tc.word), exitNoTurn
			if tc.trigger != none {
				line, flag = fmt.Sprintf("%s by trigger %d", line, tc.trigger), fmt.Sprintf("%s:%d", flag, tc.trigger)
			}
			if tc.word == samples.OutcomeMatched {
				code = exitOK
			}
			if got.code != code || strings.Count(got.stdout, "outcome") != 1 || !strings.Contains(got.stdout, line+"\n") {
				t.Errorf("exit code %d, stderr %q, stdout\n%s\nwant %d and the one line %q", got.code, got.stderr, got.stdout, code, line)
			}
			if held := tryRun(t, append(tc.args, "--expect", flag)...); held.code != exitOK || !strings.Contains(held.stdout, line+"\nexpect   from --expect: as expected (") {
				t.Errorf("--expect %s: exit code %d, stderr %q, stdout\n%s", flag, held.code, held.stderr, held.stdout)
			}
			var r struct {
				Outcome map[string]any
				Verdict map[string]any
			}
			out := tryRun(t, append(tc.args, "--json")...)
			if err := json.Unmarshal([]byte(out.stdout), &r); err != nil {
				t.Fatalf("%v: %s%s", err, out.stdout, out.stderr)
			}
			want := map[string]any{"word": string(tc.word), "trigger": nil}
			if tc.trigger != none {
				want["trigger"] = float64(tc.trigger)
				if r.Verdict["trigger"] != want["trigger"] {
					t.Errorf("verdict.trigger = %v; want the outcome's %v", r.Verdict["trigger"], want["trigger"])
				}
			}
			if _, ok := r.Verdict["outcome"]; ok || !reflect.DeepEqual(r.Outcome, want) {
				t.Errorf("outcome = %v (verdict.outcome is there: %t); want %v alone", r.Outcome, ok, want)
			}
		})
	}
	for _, o := range samples.Outcomes() {
		if !covered[o] {
			t.Errorf("no input comes to %s", o)
		}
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
	after, _, _ = strings.Cut(after, "\n\nwarnings ") // the recipe's placeholder, after the rest
	text := strings.Join(strings.Fields(after), " ")
	if want := `from the case: mismatch: field alertname: want "b [31m` + strings.Repeat("b", tryValueWidth-7) + `…", got "` + shown + `"`; text != want || got.code != exitNoTurn {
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
	// The GitHub recipe with the thread's whenMissing at drop, and with a trigger for releases first.
	drop, release := t.TempDir(), t.TempDir()
	for _, name := range []string{"agentbackend.yaml", "binding.yaml", "chatconnection.yaml"} {
		dropped, releases := edited(t, filepath.Join(githubConfig, name)), edited(t, filepath.Join(githubConfig, name))
		switch name {
		case "chatconnection.yaml":
			dropped = editedText(t, dropped, "whenMissing: keep", "whenMissing: drop")
		case "binding.yaml":
			releases = editedText(t, releases, "    triggers:\n", "    triggers:\n      - type: webhookEvent\n        match: {event: '^release$'}\n"+
				"        promptTemplate: A release was published in {{ .Fields.repo }}.\n"+
				"        limits: {rateLimit: {maxRuns: 10, per: 1h, maxConcurrent: 1}, maxRunsPerDay: 40}\n")
		}
		for dir, text := range map[string]string{drop: dropped, release: releases} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	releaseBody, err := os.ReadFile(tryGoldens + "/inputs/release.json")
	if err != nil {
		t.Fatal(err)
	}
	releaseSum := sha256.Sum256(releaseBody)
	releaseID := hex.EncodeToString(releaseSum[:])
	for _, tc := range []struct {
		name string
		args []string
		want []string
		not  string
	}{
		{"a close", append(sre, "--sample", "alertmanager/resolved"), []string{"\n  trigger 0 (botMessage) matches it\n",
			"\nno turn: the message is a close: its fields satisfy closeWhen (state RESOLVED), so the broker starts no turn. If the\n" +
				"         key's thread is open and its turn started, the broker posts \"Resolved at <time>.\" in it and closes it;\n" +
				"         otherwise it posts nothing. try does not know which.\noutcome  closed by trigger 0\nexpect   "}, "first turn"},
		{"a close with an empty key", []string{"--config", emptyKey, "--sample", "alertmanager/resolved"}, []string{
			"\nno turn: the message is a close: its fields satisfy closeWhen (alertname KubePodCrashLooping, state RESOLVED), so the\n" +
				"         broker starts no turn. Its key is empty, so there is no thread to close, and the broker posts nothing.\n"}, "not sent: "},
		{"a refused value names its characters", append(sre, "--input", tryFile(t, messageCase(t, firing, "- KubePodCrashLooping'", "- Kube Pod'"))), []string{
			"\nfirst turn refused: the template reads .Fields.alertname, which holds a character other than ASCII letters, digits and \"_.-:\"; no turn starts\n"}, "allowed set"},
		{"no channel", append(github, "--body", tryFile(t, edited(t, prBody, `"full_name"`, `"gone"`))), []string{
			"\ndecode   unmapped (no_channel): the connection drops the event; it reads the channel from /repository/full_name\n"}, ""},
		{"no actor", append(github, "--body", tryFile(t, edited(t, prBody, `"login"`, `"gone"`))), []string{
			"\ndecode   ignored (no_actor): the connection drops the event; it reads the actor from /sender/login, /comment/user/login, /review/user/login\n"}, ""},
		{"no thread", []string{"--config", drop, "--header", "X-GitHub-Event: pull_request", "--body", tryFile(t, edited(t, prBody, `"number"`, `"gone"`))}, []string{
			"\ndecode   unmapped (no_thread): the connection drops the event; it reads the thread from the field number (/pull_request/number, /issue/number)," +
				" which has no value in the event (with thread.whenMissing: keep, the connection takes it as a thread of its own)\n"}, ""},
		{"no thread, kept", append(github, "--body", tryFile(t, edited(t, prBody, `"number"`, `"gone"`))), []string{"\ndecode   accepted\n"}, "  thread    "},
		{"a thread with a colon", append(github, "--body", tryFile(t, edited(t, prBody, `"number":42`, `"number":"4:2"`))), []string{
			"\ndecode   unmapped (bad_id): the connection drops the event; it reads the thread from the field number (/pull_request/number, /issue/number)," +
				" whose value must pass the id check and hold no colon\n"}, ""},
		{"an event kept without its thread is a thread of its own", []string{"--config", release, "--header", "X-GitHub-Event: release", "--body",
			tryGoldens + "/inputs/release.json"}, []string{"\n  thread  " + releaseID + " (the event's own: it has no value in the" +
			" thread's field number, and the connection's thread.whenMissing is keep)\n"}, ""},
		{"a malformed body", append(github, "--body", tryFile(t, "[]")), []string{"\ndecode   malformed (schema): the connection drops the event\n"}, ""},
		{"a value a later one replaced", append(github, "--body", tryFile(t, edited(t, prBody, `"number":42,"pull_request"`, `"issue":{"number":43},"pull_request"`, `"number":42`, `"number":"4 2"`))), []string{
			`  number    id    /issue/number           43  (passed over /pull_request/number: "4 2" holds a character other than ASCII letters, digits and _.-:/)`}, ""},
		{"no bot trigger", []string{"--config", promptConfig, "--input", chatCase}, []string{
			"\ntriggers (0), first match wins\n  the Binding has no botMessage trigger\n"}, ""},
		{"a bot no trigger names", append(sre, "--input", tryFile(t, messageCase(t, firing, "B0REPLACEME", "B0OTHER"))), []string{
			"\ntriggers (1), first match wins\n  no botMessage trigger names the sender\n"}, "the Binding has no"},
		{"a reply in a thread", append(sre, "--input", tryFile(t, messageCase(t, firing, "message:\n", "message:\n  inThread: true\n"))), []string{
			"\n  a bot's reply in a thread, on which no botMessage trigger is tried\n"}, ""},
		{"a message the adapter drops", append(sre, "--body", tryFile(t, `{"type":"message","subtype":"channel_join","user":"U1","text":"joined","ts":"1700000000.000200"}`)), []string{
			"\n  the Slack adapter drops the message before any trigger sees it (a subtype it does not read, or nothing to read)\n"}, ""},
		{"a header's field names the flag that gives it", []string{"--config", githubConfig, "--body", prBody}, []string{
			"\n    NAME      KIND  SOURCE                  VALUE\n" +
				"    event     id    header X-GitHub-Event   -   header X-GitHub-Event is absent from the input (add --header 'X-GitHub-Event: <value>' to a --body)\n",
			"\n  trigger 0: match event '^pull_request$': header X-GitHub-Event is absent from the input (add --header 'X-GitHub-Event: <value>' to a --body)\n"}, ""},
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

// A missing --secrets names the file of each Secret to create, from the identity's own references, and the permissions it must have: the
// file made as it says is the one that the check reads.
func TestTryMissingSecretsNamesTheFileToCreate(t *testing.T) {
	args := []string{"--config", githubConfig, "--sample", "github/pull_request.opened", "--agent", "--agent-url", newTryAgent(t, true, tryToken)}
	got := tryRun(t, args...)
	want := "agent-kourier try: --secrets: the Binding reads Secret acme-webhooks/github-review-agent-bearer, and no secrets were given; " +
		"give --secrets <dir>, with the value in <dir>/" + tokenFile + ", a regular file that gives the group and others no permission (chmod 600)\n"
	if got.code != exitUsage || got.stderr != want {
		t.Errorf("exit code %d, stderr %q; want %d, %q", got.code, got.stderr, exitUsage, want)
	}
	report := tryRun(t, append(args, "--json")...)
	var r tryout.Report
	if err := json.Unmarshal([]byte(report.stdout), &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Problems) != 1 || r.Problems[0].SecretFile != tokenFile {
		t.Errorf("problems = %+v; want one that names the file %s", r.Problems, tokenFile)
	}
	secrets := t.TempDir()
	writeSecret(t, secrets, r.Problems[0].SecretFile, 0o600, tryToken)
	if got := tryRun(t, append(args, "--secrets", secrets)...); got.code != exitOK || !strings.Contains(got.stdout, "\nagent    OK: ") {
		t.Errorf("with the file: exit code %d\n%s%s", got.code, got.stdout, got.stderr)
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
		"which trigger matches it (or, when it is unmatched or excluded, where each turned it away)",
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
		r := runJSON(t, append([]string{"try"}, tc.args...)...)
		if v := r.Verdict; r.Outcome.Word != name || (len(v.Why) > 0) != tc.why || tc.why && len(v.Why) != v.TriggerCount {
			t.Errorf("%s: why = %+v of %d triggers; --help says each trigger is there when the input is unmatched or excluded", r.Outcome.Word, v.Why, v.TriggerCount)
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
	config, err := readConfigDir(t.Context(), githubConfig, "try")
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

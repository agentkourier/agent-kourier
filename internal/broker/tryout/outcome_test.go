package tryout_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/broker/tryout"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/samples"
)

// tryCase runs the built-in message sample name, with old replaced by repl in its case, against files.
func tryCase(t *testing.T, files []config.File, name, old, repl string, expect *samples.Expect) *tryout.Report {
	t.Helper()
	c := string(sample(t, name).Case)
	if !strings.Contains(c, old) {
		t.Fatalf("the case of %s does not hold %q", name, old)
	}
	r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: files, Input: tryout.Input{Source: name, Case: []byte(strings.Replace(c, old, repl, 1))}, Expect: expect})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A message whose fields satisfy the trigger's closeWhen starts no turn in the broker, whatever the state of its key's thread: the
// trigger matched, and there is no first turn. A fire of the same trigger starts one.
func TestRunAClose(t *testing.T) {
	sre := configFiles(t, sreRecipe)
	keyed := "          by: key\n          cooldown: 4h\n          closeWhen: {state: RESOLVED}\n"
	// A key regex that takes nothing of the sample's fallback: the key is extracted, and is empty.
	emptyKey := edit(t, sre, "binding.yaml", `regex: '^\[[A-Z]+(?::\d+)?\] (?P<key>[^(|]*[^(|\s])'`, `regex: '^\[[A-Z]+(?::\d+)?\](?P<key>)'`)
	noCloseWhen := edit(t, sre, "binding.yaml", keyed, "          by: key\n          cooldown: 4h\n")
	byMessage := edit(t, sre, "binding.yaml", "        thread:\n"+keyed, "")
	for _, tc := range []struct {
		name   string
		files  []config.File
		sample string
		by     string
		key    string
		closes bool
	}{
		{"a close of a key", sre, "alertmanager/resolved", "key", "KubePodCrashLooping shop", true},
		{"a close with an empty key", emptyKey, "alertmanager/resolved", "key", "", true},
		{"a fire of a key", sre, "alertmanager/firing", "key", "KubePodCrashLooping shop", false},
		{"a fire with an empty key", emptyKey, "alertmanager/firing", "key", "", false},
		{"no closeWhen", noCloseWhen, "alertmanager/resolved", "key", "KubePodCrashLooping shop", false},
		{"thread by message, which can have no closeWhen", byMessage, "alertmanager/resolved", "message", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tryCase(t, tc.files, tc.sample, "name:", "name:", nil)
			th := r.Verdict.Thread
			if *r.Verdict.Trigger != 0 || th.By != tc.by || th.Key != tc.key || th.Closes != tc.closes {
				t.Errorf("verdict %+v, thread %+v; want a match by %s %q, closes %t", r.Verdict, th, tc.by, tc.key, tc.closes)
			}
			if word := map[bool]string{true: "closed", false: "matched"}[tc.closes]; r.Outcome.Word != word || *r.Outcome.Trigger != 0 {
				t.Errorf("outcome = %+v; want %s by trigger 0", r.Outcome, word)
			}
			if (r.FirstTurn == nil) != tc.closes || (r.Verdict.NotEvaluated == nil) != tc.closes || r.TurnStarts() == tc.closes {
				t.Errorf("first turn %+v, not evaluated %q, turn starts %t; closes %t", r.FirstTurn, r.Verdict.NotEvaluated, r.TurnStarts(), tc.closes)
			}
		})
	}
	t.Run("closeWhen without thread.by is refused, so a thread by message cannot close", func(t *testing.T) {
		files := edit(t, sre, "binding.yaml", keyed, "          closeWhen: {state: RESOLVED}\n")
		got := problems(t, tryout.RunRequest{Config: files, Input: sample(t, "alertmanager/resolved")})
		if len(got) != 1 || got[0].Path != "spec.chat.triggers[0].thread.closeWhen" || got[0].Message != "requires thread.by" {
			t.Errorf("problems = %+v; want closeWhen to require thread.by", got)
		}
	})
	t.Run("a close whose prompt would be refused is a close: the broker never renders it", func(t *testing.T) {
		r := tryCase(t, sre, "alertmanager/resolved", "'RESOLVED - KubePodCrashLooping'", "'RESOLVED - Kube Pod'", nil)
		if !r.Verdict.Thread.Closes || r.FirstTurn != nil {
			t.Errorf("thread %+v, first turn %+v", r.Verdict.Thread, r.FirstTurn)
		}
	})
}

// The expect covers what stopped the turn: matched holds only when a turn would start, closed is a close, and refused a first turn
// that was refused. Each compares the trigger and the fields, as matched does.
func TestExpectCoversWhatStoppedTheTurn(t *testing.T) {
	github, sre := configFiles(t, githubRecipe), configFiles(t, sreRecipe)
	badSHA := body(t, "badsha.json", eventHeader...)
	prose := tryout.Input{Source: "prose", Case: []byte(strings.Replace(string(sample(t, "alertmanager/firing").Case), "- KubePodCrashLooping'", "- Kube Pod'", 1))}
	resolved := sample(t, "alertmanager/resolved")
	for _, tc := range []struct {
		name   string
		config []config.File
		input  tryout.Input
		expect string
		want   string // the mismatch, empty when it holds
	}{
		{"a turn is matched", sre, sample(t, "alertmanager/firing"), "matched:0", ""},
		{"a turn is not a close", sre, sample(t, "alertmanager/firing"), "closed", "outcome: want closed, got matched"},
		{"a turn is not refused", sre, sample(t, "alertmanager/firing"), "refused", "outcome: want refused, got matched"},
		{"a close is closed", sre, resolved, "closed", ""},
		{"a close of the trigger", sre, resolved, "closed:0", ""},
		{"a close of another trigger", sre, resolved, "closed:1", "trigger: want 1, got 0"},
		{"a close is not matched", sre, resolved, "matched:0", "outcome: want matched, got closed"},
		{"a refused message is refused", sre, prose, "refused:0", ""},
		{"a refused message is not matched", sre, prose, "matched", "outcome: want matched, got refused"},
		{"a refused event is refused", github, badSHA, "refused:0", ""},
		{"a refused event of another trigger", github, badSHA, "refused:1", "trigger: want 1, got 0"},
		{"a refused event is not matched", github, badSHA, "matched:0", "outcome: want matched, got refused"},
		{"a webhook event is never a close", github, body(t, "pr.json", eventHeader...), "closed", "outcome: want closed, got matched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := samples.ParseExpect(tc.expect)
			if err != nil {
				t.Fatal(err)
			}
			r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: tc.config, Input: tc.input, Expect: &want})
			if err != nil {
				t.Fatal(err)
			}
			if r.Verdict.Trigger == nil || *r.Verdict.Trigger != 0 || *r.Outcome.Trigger != 0 {
				t.Errorf("the verdict's trigger is %v and the outcome's %v; trigger 0 took the input, whatever became of its turn", r.Verdict.Trigger, r.Outcome.Trigger)
			}
			if word, _, _ := strings.Cut(tc.expect, ":"); (r.Outcome.Word == word) == strings.HasPrefix(tc.want, "outcome: ") {
				t.Errorf("the outcome is %s, and the expect %s gives %q: the expect compares another word than the report's", r.Outcome.Word, tc.expect, tc.want)
			}
			if got := strings.Join(r.Expect.Mismatches, "; "); got != tc.want || r.Expect.Held != (tc.want == "") {
				t.Errorf("held %t, mismatches %q; want %q", r.Expect.Held, got, tc.want)
			}
		})
	}
	t.Run("a case's own expect of a close names its fields", func(t *testing.T) {
		if r := tryCase(t, sre, "alertmanager/resolved", "name:", "name:", nil); r.Expect.Want.Outcome != "closed" || !r.Expect.Held {
			t.Errorf("expect = %+v; want closed, held", r.Expect)
		}
		r := tryCase(t, sre, "alertmanager/resolved", "fields: {state: RESOLVED", "fields: {state: FIRING", nil)
		if want := []string{`field state: want "FIRING", got "RESOLVED"`}; !reflect.DeepEqual(r.Expect.Mismatches, want) {
			t.Errorf("mismatches = %q; want %q", r.Expect.Mismatches, want)
		}
	})
}

// A field mismatch is one line for each field that differs, in the order of their names: never a Go map.
func TestExpectFieldMismatchesAreByField(t *testing.T) {
	sre := configFiles(t, sreRecipe)
	for _, tc := range []struct {
		name, fields string
		want         []string
	}{
		{"as extracted", "{state: FIRING, alertname: KubePodCrashLooping, key: KubePodCrashLooping shop}", []string{}},
		{"another value, one more and one less", "{state: RESOLVED, alertname: KubePodCrashLooping, env: prod}",
			[]string{`field env: want "prod", got none`, `field key: want none, got "KubePodCrashLooping shop"`, `field state: want "RESOLVED", got "FIRING"`}},
		{"an empty value is a value", "{state: '', alertname: KubePodCrashLooping, key: KubePodCrashLooping shop}", []string{`field state: want "", got "FIRING"`}},
		{"no field at all", "{}", []string{`field alertname: want none, got "KubePodCrashLooping"`, `field key: want none, got "KubePodCrashLooping shop"`,
			`field state: want none, got "FIRING"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tryCase(t, sre, "alertmanager/firing", "fields: {state: FIRING, alertname: KubePodCrashLooping, key: KubePodCrashLooping shop}", "fields: "+tc.fields, nil)
			if !reflect.DeepEqual(r.Expect.Mismatches, tc.want) || r.Expect.Held != (len(tc.want) == 0) {
				t.Errorf("held %t, mismatches = %q; want %q", r.Expect.Held, r.Expect.Mismatches, tc.want)
			}
		})
	}
}

// Mismatches is a function of the report alone, so a report read back from its JSON gives the same, and it writes each value of a field,
// and nothing else, with the caller's function.
func TestMismatchesShowTheValuesOfFields(t *testing.T) {
	want := samples.Expect{Outcome: samples.OutcomeUnmatched, Fields: map[string]string{"event": "pull_request", "action": "opened"}}
	r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: configFiles(t, githubRecipe), Input: body(t, "badsha.json"), Expect: &want})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var back tryout.Report
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Mismatches(strconv.Quote); !slices.Equal(got, r.Expect.Mismatches) {
		t.Errorf("read back, the mismatches are %q; want %q", got, r.Expect.Mismatches)
	}
	got := back.Mismatches(func(v string) string { return "<" + v + ">" })
	// The event header is absent, the head SHA is invalid and the comment's pointer does not resolve: none of them has a value.
	if !slices.Contains(got, "field event: want <pull_request>, got none") || !slices.Contains(got, "field repo: want none, got <acme/widgets>") {
		t.Errorf("mismatches = %q", got)
	}
	for _, m := range got {
		if strings.HasPrefix(m, "field action:") || strings.HasPrefix(m, "field headSHA:") || strings.HasPrefix(m, "field comment:") {
			t.Errorf("%q is no difference", m)
		}
	}
	r.Expect = nil
	if got := r.Mismatches(strconv.Quote); got != nil {
		t.Errorf("with no expect, the mismatches are %q", got)
	}
}

// An event the connection drops names where the step that dropped it looked: the pointers of the channel or the actor, or the field
// of the thread and its pointers. The connection is the GitHub recipe's with the thread's whenMissing left at drop.
func TestRunADropNamesWhatItRead(t *testing.T) {
	github := replaced(t, configFiles(t, githubRecipe), "chatconnection.yaml", "whenMissing: keep", "whenMissing: drop")
	numberFrom := []string{"/pull_request/number", "/issue/number"}
	pr := string(input(t, "pr.json"))
	without := func(old string) string {
		t.Helper()
		if !strings.Contains(pr, old) {
			t.Fatalf("pr.json does not hold %s", old)
		}
		return strings.ReplaceAll(pr, old, `"gone"`)
	}
	for _, tc := range []struct {
		name, body, outcome, reason string
		want, from                  []string
	}{
		{"no channel", without(`"full_name"`), "unmapped", "no_channel", []string{"/repository/full_name"}, nil},
		{"no actor", without(`"login"`), "ignored", "no_actor", []string{"/sender/login", "/comment/user/login", "/review/user/login"}, nil},
		{"no thread", without(`"number"`), "unmapped", "no_thread", []string{"number"}, numberFrom},
		{"a thread that fails the id check", strings.ReplaceAll(pr, `"number":42`, `"number":"4 2"`), "unmapped", "bad_id", []string{"number"}, numberFrom},
		{"a body that is no object", "[]", "malformed", "schema", nil, nil},
		{"the agent's own event", string(input(t, "own.json")), "self", "", nil, nil},
		{"an accepted event", pr, "accepted", "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: github, Input: tryout.Input{Body: []byte(tc.body), Headers: eventHeader}})
			if err != nil {
				t.Fatal(err)
			}
			if d := r.Decode; d.Outcome != tc.outcome || d.Reason != tc.reason || !reflect.DeepEqual(d.DroppedOn, tc.want) || !reflect.DeepEqual(d.DroppedFrom, tc.from) {
				t.Errorf("decode %s (%s), dropped on %q from %q; want %s (%s), %q from %q", d.Outcome, d.Reason, d.DroppedOn, d.DroppedFrom,
					tc.outcome, tc.reason, tc.want, tc.from)
			}
		})
	}
}

// A webhook sample is refused on a connection of another platform for its platform, as a message case is, not for its headers; a
// sample with no header that matters is refused the same way.
func TestRunRefusesAWebhookSampleOnAnotherPlatform(t *testing.T) {
	for _, tc := range []struct{ name, recipe, binding, want string }{
		{"a sample on Slack", sreRecipe, "agent-kourier/sre-triage", "the input is a webhook event, and ChatConnection agent-kourier/slack is platform slack"},
		{"a sample on Teams", "../../../examples/recipes/prompt-agent-teams/kourier", "agent-kourier/teams-prompt-chat",
			"the input is a webhook event, and ChatConnection agent-kourier/teams is platform teams"},
	} {
		for _, name := range []string{"linear/issue.create", "github/pull_request.opened"} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				got := problems(t, tryout.RunRequest{Config: configFiles(t, tc.recipe), Binding: tc.binding, Input: sample(t, name)})
				if want := []tryout.Problem{{Part: tryout.PartInput, Message: tc.want}}; !reflect.DeepEqual(got, want) {
					t.Errorf("problems = %+v; want %+v", got, want)
				}
			})
		}
	}
}

// A message no trigger was tried on says why: a Binding that has no botMessage trigger counts none, a bot's reply in a thread and a
// message the adapter drops name their reason.
func TestRunAMessageNoTriggerWasTriedOn(t *testing.T) {
	sre := configFiles(t, sreRecipe)
	chatOnly := configFiles(t, "../../../examples/recipes/prompt-agent/kourier")
	person := edit(t, chatOnly, "binding.yaml", "      - type: mention\n", `      - type: mention
      - type: personMessage
        match: {text: help}
        limits: {rateLimit: {maxRuns: 1, per: 10m, maxConcurrent: 1}, maxRunsPerDay: 1}
        promptTemplate: Help.
`)
	run := func(files []config.File, in tryout.Input) *tryout.Report {
		t.Helper()
		r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: files, Binding: "", Input: in})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	firing := string(sample(t, "alertmanager/firing").Case)
	unnamed := tryout.Input{Case: []byte(strings.Replace(firing, "binding: agent-kourier/sre-triage\n", "", 1))}
	for _, tc := range []struct {
		name    string
		files   []config.File
		input   tryout.Input
		outcome string
		count   int
		reason  string
	}{
		{"no botMessage trigger", chatOnly, unnamed, "other_bot", 0, ""},
		{"a personMessage trigger is not tried on a bot's message", person, unnamed, "other_bot", 0, ""},
		{"a bot no trigger names", sre, tryout.Input{Case: []byte(strings.Replace(firing, "B0REPLACEME", "B0OTHER", 1))}, "other_bot", 1, ""},
		{"a reply in a thread", sre, tryout.Input{Case: []byte(strings.Replace(firing, "message:\n", "message:\n  inThread: true\n", 1))}, "ignored", 1, "thread_reply"},
		{"a message the adapter drops", sre, tryout.Input{Body: []byte(`{"type":"message","subtype":"channel_join","user":"U1","text":"joined","ts":"1700000000.000200"}`)},
			"ignored", 1, "dropped"},
		{"a match", sre, sample(t, "alertmanager/firing"), "matched", 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := run(tc.files, tc.input)
			if v := r.Verdict; r.Outcome.Word != tc.outcome || v.TriggerCount != tc.count || v.Reason != tc.reason {
				t.Errorf("outcome %s, %d triggers, reason %q; want %s, %d, %q", r.Outcome.Word, v.TriggerCount, v.Reason, tc.outcome, tc.count, tc.reason)
			}
		})
	}
}

// The report says where its expect came from: a built-in sample (a message's too, whose case holds it), the case, or the request.
func TestExpectSaysWhereItCameFrom(t *testing.T) {
	github, sre := configFiles(t, githubRecipe), configFiles(t, sreRecipe)
	excluded := samples.Expect{Outcome: samples.OutcomeExcluded}
	firing := sample(t, "alertmanager/firing")
	for _, tc := range []struct {
		name   string
		config []config.File
		input  tryout.Input
		expect *samples.Expect
		want   string // empty when there is no expect
	}{
		{"a webhook sample's", github, sample(t, "github/pull_request.draft"), nil, "sample"},
		{"a message sample's", sre, firing, nil, "sample"},
		{"a case's", sre, tryout.Input{Case: firing.Case}, nil, "case"},
		{"the request's, in place of a sample's", github, sample(t, "github/pull_request.draft"), &excluded, "flag"},
		{"the request's, in place of a case's", sre, tryout.Input{Case: firing.Case}, &excluded, "flag"},
		{"the request's, of a body", github, body(t, "pr.json"), &excluded, "flag"},
		{"none", github, body(t, "pr.json"), nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := tryout.Run(t.Context(), tryout.RunRequest{Config: tc.config, Input: tc.input, Expect: tc.expect})
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if r.Expect != nil {
					t.Errorf("expect = %+v; want none", r.Expect)
				}
				return
			}
			if r.Expect == nil || r.Expect.From != tc.want {
				t.Errorf("expect = %+v; want one from %s", r.Expect, tc.want)
			}
		})
	}
}

// A config that holds no resource at all is a problem of the config, not of the choice of the Binding, whether or not one is named; one
// that holds a resource and no Binding is still the Binding's.
func TestAConfigWithNoResourceIsTheConfigsProblem(t *testing.T) {
	const noResource = "it holds no resource: only the .yaml and .yml files directly in it are read, not those of its subdirectories"
	var backend config.File
	for _, f := range configFiles(t, githubRecipe) {
		if f.Name == "agentbackend.yaml" {
			backend = f
		}
	}
	comments := config.File{Name: "notes.yaml", Data: []byte("# nothing yet\n---\n")}
	const named = "acme-webhooks/github-reviews"
	for _, tc := range []struct {
		name    string
		files   []config.File
		binding string
		want    tryout.Problem
	}{
		{"no file", nil, named, tryout.Problem{Part: tryout.PartConfig, Message: noResource}},
		{"no file and no Binding named", nil, "", tryout.Problem{Part: tryout.PartConfig, Message: noResource}},
		{"a file of comments", []config.File{comments}, named, tryout.Problem{Part: tryout.PartConfig, Message: noResource}},
		{"a resource and no Binding", []config.File{backend}, named,
			tryout.Problem{Part: tryout.PartBinding, Message: "Binding " + named + " is not in the config, which holds no Binding"}},
		{"a resource, no Binding and none named", []config.File{backend}, "",
			tryout.Problem{Part: tryout.PartBinding, Message: "the config holds no Binding"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := problems(t, tryout.RunRequest{Config: tc.files, Binding: tc.binding, Input: body(t, "pr.json")})
			if want := []tryout.Problem{tc.want}; !reflect.DeepEqual(got, want) {
				t.Errorf("Run: problems = %+v; want %+v", got, want)
			}
			_, err := tryout.CheckAgent(t.Context(), tryout.AgentRequest{Config: tc.files, Binding: tc.binding})
			var ie *tryout.InputError
			if !errors.As(err, &ie) || !reflect.DeepEqual(ie.Problems, []tryout.Problem{tc.want}) {
				t.Errorf("CheckAgent = %v; want the problem %+v", err, tc.want)
			}
		})
	}
}

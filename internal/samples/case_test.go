package samples_test

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/samples"
	"github.com/agentkourier/agent-kourier/internal/trigger"
)

// firing is a valid message case: the shape of one case of a recipe's evals.
const firing = `
name: a firing alert
binding: agent-kourier/sre-triage
message:
  bot: B0REPLACEME
  title: 'FIRING (1) - KubePodCrashLooping'
  link: 'https://alertmanager.example.com/#/alerts?receiver=slack-critical'
expect:
  outcome: matched
  trigger: 0
  fields: {state: FIRING}
`

func TestParseCase(t *testing.T) {
	tests := []struct {
		name, in string
		want     []string // substrings of the error; none means it parses
	}{
		{"valid", firing, nil},
		{"no name, binding or expect", "message: {bot: B1, title: t}\n", nil},
		{"a bot with text only", "message: {bot: B1, text: hi}\n", nil},
		{"every message field", "message: {bot: B1, text: a, title: b, link: c, fallback: d, footer: e, body: f, inThread: true}\n", nil},
		{"an unknown key at the top", firing + "extra: 1\n", []string{"extra: unknown field"}},
		{"a webhook key", firing + "webhook: {body: '{}'}\n", []string{"webhook: unknown field"}},
		{"an unknown message key", strings.Replace(firing, "title:", "titel:", 1), []string{"message.titel: unknown field"}},
		{"an unknown expect key", strings.Replace(firing, "trigger: 0", "triger: 0", 1), []string{"expect.triger: unknown field"}},
		{"a duplicate key", strings.Replace(firing, "binding: agent-kourier/sre-triage", "binding: a/b\nbinding: c/d", 1), []string{"already set"}},
		{"not YAML", "message: [", []string{"does not parse as YAML, so it is not read: yaml: line"}},
		{"an ampersand and an asterisk in values", "message: {bot: B1, text: R&D *now*, title: 'a & *b'}\n", nil},
		{"an anchor", "message: {bot: &b B1, text: hi}\n", []string{"an anchor or an alias, which a message case or a kept example event's file may not hold: write each value out"}},
		{"an alias", "binding: &b a/b\nmessage: {bot: B1, text: *b}\n", []string{"an anchor or an alias"}},
		{"an alias in a second document", "message: {bot: B1, text: hi}\n---\na: &x 1\nb: *x\n", []string{"an anchor or an alias"}},
		{"no message", "name: x\n", []string{"message: is required"}},
		{"an empty document", "", []string{"message: is required"}},
		{"a person's message", "message: {user: U1, text: hi}\n", []string{"message.user: a person's message is not an input try takes"}},
		{"a bot's message with a user", "message: {bot: B1, user: U1, text: hi}\n", []string{"message.user: a person's message"}},
		{"no bot", "message: {title: t}\n", []string{"message.bot: is required"}},
		{"a bot with nothing to read", "message: {bot: B1, inThread: true}\n", []string{"dropped before any trigger sees it"}},
		{"a binding without a namespace", strings.Replace(firing, "agent-kourier/sre-triage", "sre-triage", 1), []string{`binding: "sre-triage" must be namespace/name`}},
		{"a binding with two slashes", strings.Replace(firing, "agent-kourier/sre-triage", "a/b/c", 1), []string{"must be namespace/name"}},
		{"an unknown outcome", strings.Replace(firing, "outcome: matched", "outcome: mached", 1), []string{`expect.outcome: "mached" must be one of matched, closed, refused, unmatched, excluded, other_bot, ignored`}},
		{"own is not producible", strings.Replace(firing, "outcome: matched", "outcome: own", 1), []string{`expect.outcome: "own"`}},
		{"person is not producible", strings.Replace(firing, "outcome: matched", "outcome: person", 1), []string{`expect.outcome: "person"`}},
		{"a webhook outcome", strings.Replace(firing, "outcome: matched", "outcome: self", 1), []string{`expect.outcome: "self" must be one of`}},
		{"no outcome", strings.Replace(firing, "outcome: matched", "outcome: ''", 1), []string{`expect.outcome: "" must be one of`}},
		{"a trigger on an excluded message", strings.Replace(firing, "outcome: matched", "outcome: excluded", 1), []string{"expect: trigger and fields apply only to a message a trigger takes (matched, closed or refused)"}},
		{"a close with its trigger and fields", strings.Replace(firing, "outcome: matched", "outcome: closed", 1), nil},
		{"a refused turn with its trigger and fields", strings.Replace(firing, "outcome: matched", "outcome: refused", 1), nil},
		{"a negative trigger", strings.Replace(firing, "trigger: 0", "trigger: -1", 1), []string{"expect.trigger: -1 must be 0 or more"}},
		{"every problem at once", "binding: x\nmessage: {user: U1}\nexpect: {outcome: own}\n", []string{"binding:", "message.user:", "expect.outcome:"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := samples.ParseCase([]byte(tt.in))
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("ParseCase: %v; want it to parse", err)
				}
				if c == nil || c.Message == nil {
					t.Fatalf("ParseCase = %+v; want a case with its message", c)
				}
				return
			}
			if err == nil {
				t.Fatalf("ParseCase passed; want an error containing %q", tt.want)
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("ParseCase error %q lacks %q", err, w)
				}
			}
		})
	}
}

func TestParseCaseKeepsWhatTheCaseSays(t *testing.T) {
	c, err := samples.ParseCase([]byte(firing))
	if err != nil {
		t.Fatal(err)
	}
	m := c.Message
	if c.Name != "a firing alert" || c.Binding != "agent-kourier/sre-triage" || m.Bot != "B0REPLACEME" ||
		m.Title != "FIRING (1) - KubePodCrashLooping" || m.Link != "https://alertmanager.example.com/#/alerts?receiver=slack-critical" {
		t.Errorf("ParseCase = %+v, message %+v", c, m)
	}
	e := c.Expect
	if e == nil || e.Outcome != samples.OutcomeMatched || e.Trigger == nil || *e.Trigger != 0 || len(e.Fields) != 1 || e.Fields["state"] != "FIRING" {
		t.Errorf("expect = %+v", e)
	}
}

// allWords is the outcome list as the flag's error names it: the report's words, in its order.
const allWords = "matched, closed, refused, unmatched, excluded, other_bot, ignored, self, unmapped, malformed, other_channel"

// webhookWords is the outcome list as the error of a webhook sample's expect names it: a webhook event is never a close.
var webhookWords = strings.Replace(allWords, "closed, ", "", 1)

func TestParseExpect(t *testing.T) {
	ok := []struct {
		in      string
		outcome samples.Outcome
		trigger int // -1: none
	}{
		{"matched", samples.OutcomeMatched, -1},
		{"matched:0", samples.OutcomeMatched, 0},
		{"matched:12", samples.OutcomeMatched, 12},
		{"closed", samples.OutcomeClosed, -1},
		{"closed:0", samples.OutcomeClosed, 0},
		{"refused", samples.OutcomeRefused, -1},
		{"refused:0", samples.OutcomeRefused, 0},
		{"unmatched", samples.OutcomeUnmatched, -1},
		{"excluded", samples.OutcomeExcluded, -1},
		{"other_bot", samples.OutcomeOtherBot, -1},
		{"ignored", samples.OutcomeIgnored, -1},
		{"self", samples.OutcomeSelf, -1},
		{"unmapped", samples.OutcomeUnmapped, -1},
		{"malformed", samples.OutcomeMalformed, -1},
		{"other_channel", samples.OutcomeOtherChannel, -1},
	}
	for _, tt := range ok {
		e, err := samples.ParseExpect(tt.in)
		if err != nil {
			t.Errorf("ParseExpect(%q): %v", tt.in, err)
			continue
		}
		if e.Outcome != tt.outcome || (tt.trigger < 0) != (e.Trigger == nil) || (e.Trigger != nil && *e.Trigger != tt.trigger) || e.Fields != nil {
			t.Errorf("ParseExpect(%q) = %+v", tt.in, e)
		}
		if got := e.Flag(); got != tt.in {
			t.Errorf("ParseExpect(%q).Flag() = %q; want it back", tt.in, got)
		}
	}

	bad := []struct{ in, want string }{
		{"", "the outcome must be one of " + allWords},
		{"matchd:0", "the outcome must be one of " + allWords},
		{"MATCHED", "the outcome must be one of"},
		{"own", "the outcome must be one of"},
		{"person", "the outcome must be one of"},
		{":0", "the outcome must be one of"},
		{"matched:", "the trigger must be an index of 0 or more"},
		{"matched:-1", "the trigger must be an index of 0 or more"},
		{"matched:+1", "the trigger must be an index of 0 or more"},
		{"matched:01", "the trigger must be an index of 0 or more"},
		{"matched:x", "the trigger must be an index of 0 or more"},
		{"matched:0:1", "the trigger must be an index of 0 or more"},
		{"matched:99999999999999999999", "the trigger must be an index of 0 or more"},
		{"closed:x", "the trigger must be an index of 0 or more"},
		{"excluded:0", "a trigger goes only with matched, closed or refused"},
		{"self:1", "a trigger goes only with matched, closed or refused"},
	}
	for _, tt := range bad {
		if _, err := samples.ParseExpect(tt.in); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("ParseExpect(%q) error = %v; want one containing %q", tt.in, err, tt.want)
		}
	}
}

// The outcome words are the report's: the trigger verdict's (less own and person, which no input of try produces), the
// webhook decode's drops, and other_channel, with closed and refused for a match that starts no turn.
func TestOutcomesAreTheReportsWords(t *testing.T) {
	var got []string
	for _, o := range samples.Outcomes() {
		got = append(got, string(o))
	}
	if strings.Join(got, ", ") != allWords {
		t.Errorf("Outcomes() = %v; want %s", got, allWords)
	}
	for _, o := range []trigger.ReplayOutcome{trigger.ReplayMatched, trigger.ReplayUnmatched, trigger.ReplayExcluded,
		trigger.ReplayOtherBot, trigger.ReplayIgnored} {
		if !slices.Contains(samples.Outcomes(), samples.Outcome(o)) {
			t.Errorf("Outcomes() lacks the verdict's %q", o)
		}
	}
	for _, o := range []trigger.ReplayOutcome{trigger.ReplayOwn, trigger.ReplayPerson} {
		if slices.Contains(samples.Outcomes(), samples.Outcome(o)) {
			t.Errorf("Outcomes() holds %q, which no input of try can produce", o)
		}
	}
}

// A case is refused before it is decoded when it holds an anchor or an alias: decoding writes out every alias in full, so a case of a
// few KiB that names one large value many times would take far more memory than its bound.
func TestParseCaseRefusesAnAliasBomb(t *testing.T) {
	var b strings.Builder
	b.WriteString("message: {bot: B1, text: hi}\nx: &h " + strings.Repeat("a", 64<<10) + "\npad:\n")
	for range 2000 {
		b.WriteString("- *h\n")
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := samples.ParseCase([]byte(b.String()))
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "an anchor or an alias") {
		t.Errorf("ParseCase error = %v; want the refusal of an anchor or an alias", err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
		t.Errorf("the refusal allocated %d MiB", got>>20)
	}
}

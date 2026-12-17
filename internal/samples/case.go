package samples

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/config"
)

// Outcome is what an input comes to: the trigger verdict's outcome, the webhook decode's drop, or other_channel, an event
// of a channel that is not the Binding's. These are the words of try's report and of its --expect flag.
type Outcome string

// The outcomes. own and person, two more of the dry run's, are not among them: no input of try can produce them, since a
// case holds a bot's message and only the adapter can mark a post as Agent Kourier's own.
const (
	// OutcomeMatched is an input a trigger took, whose first turn would start.
	OutcomeMatched Outcome = "matched"
	// OutcomeClosed is a message a trigger took whose fields satisfy the trigger's thread.closeWhen: it starts no turn. A
	// webhookEvent trigger has no thread rules, so no webhook event is one.
	OutcomeClosed Outcome = "closed"
	// OutcomeRefused is an input a trigger took whose first turn was refused, so that none starts.
	OutcomeRefused Outcome = "refused"
	// OutcomeUnmatched is an input that no trigger took.
	OutcomeUnmatched Outcome = "unmatched"
	// OutcomeExcluded is an input whose match regexes all matched and whose exclude regex turned it away.
	OutcomeExcluded Outcome = "excluded"
	// OutcomeOtherBot is a message of a bot that no botMessage trigger names.
	OutcomeOtherBot Outcome = "other_bot"
	// OutcomeIgnored is a message the intake leaves alone whoever sent it, or a webhook event with no actor that the
	// connection does not keep.
	OutcomeIgnored Outcome = "ignored"
	// OutcomeSelf is a webhook event whose actor is the connection's identity: the agent's own.
	OutcomeSelf Outcome = "self"
	// OutcomeUnmapped is a webhook event with no channel, or no thread the connection can use.
	OutcomeUnmapped Outcome = "unmapped"
	// OutcomeMalformed is a webhook body that is not one JSON object within the platform's bounds.
	OutcomeMalformed Outcome = "malformed"
	// OutcomeOtherChannel is a webhook event of a channel other than the Binding's, which no trigger of the Binding sees.
	OutcomeOtherChannel Outcome = "other_channel"
)

// Outcomes returns every outcome an expect may name, in the order the report lists them.
func Outcomes() []Outcome {
	return []Outcome{OutcomeMatched, OutcomeClosed, OutcomeRefused, OutcomeUnmatched, OutcomeExcluded, OutcomeOtherBot, OutcomeIgnored,
		OutcomeSelf, OutcomeUnmapped, OutcomeMalformed, OutcomeOtherChannel}
}

// messageOutcomes are the outcomes a bot's message can come to: the trigger verdict's, and what stops the turn of a match.
func messageOutcomes() []Outcome {
	return []Outcome{OutcomeMatched, OutcomeClosed, OutcomeRefused, OutcomeUnmatched, OutcomeExcluded, OutcomeOtherBot, OutcomeIgnored}
}

// TriggerTook says whether o is the outcome of an input that a trigger took, so that an expect of it may name the trigger: its turn
// starts (matched), or it is a close (closed), or its first turn was refused (refused).
func (o Outcome) TriggerTook() bool {
	return o == OutcomeMatched || o == OutcomeClosed || o == OutcomeRefused
}

// Expect is the verdict an input is expected to get. Trigger and Fields are checked only when they are set.
type Expect struct {
	Outcome Outcome `json:"outcome" yaml:"outcome"`
	// Trigger, for an input a trigger takes (Outcome.TriggerTook), is the trigger's index in the Binding's chat.triggers.
	Trigger *int `json:"trigger" yaml:"trigger,omitempty"`
	// Fields are, for a message a trigger takes, the values its trigger extracts, and for a webhook event, each field of the
	// connection that resolved, by name, with its value (an absent field is not named). They must equal what the input
	// gives exactly.
	Fields map[string]string `json:"fields" yaml:"fields,omitempty"`
}

// ParseExpect parses the --expect flag's value, "<outcome>[:<trigger>]": an outcome of Outcomes, and for matched,
// closed and refused an optional trigger index. The error does not repeat s.
func ParseExpect(s string) (Expect, error) {
	word, index, hasIndex := strings.Cut(s, ":")
	e := Expect{Outcome: Outcome(word)}
	if !slices.Contains(Outcomes(), e.Outcome) {
		return Expect{}, fmt.Errorf("the outcome must be one of %s", outcomeList(Outcomes()))
	}
	if !hasIndex {
		return e, nil
	}
	if !e.Outcome.TriggerTook() {
		return Expect{}, errors.New("a trigger goes only with matched, closed or refused, as in matched:0")
	}
	n, err := strconv.Atoi(index)
	if err != nil || n < 0 || strconv.Itoa(n) != index {
		return Expect{}, errors.New("the trigger must be an index of 0 or more, as in matched:0")
	}
	e.Trigger = &n
	return e, nil
}

// Flag returns e as the --expect flag writes it, "<outcome>[:<trigger>]". The flag carries no fields.
func (e Expect) Flag() string {
	if e.Trigger == nil {
		return string(e.Outcome)
	}
	return string(e.Outcome) + ":" + strconv.Itoa(*e.Trigger)
}

// problems lists what is wrong with e, each a *v1alpha1.FieldError that reads "path: message", with the path under expect. A message's expect may name
// only a message's outcomes, and its fields only when a trigger takes it; a webhook event's may name any outcome but closed, which
// is a message's, and fields with any outcome, since the connection decodes them before any trigger runs.
func (e Expect) problems(message bool) []error {
	allowed := slices.DeleteFunc(Outcomes(), func(o Outcome) bool { return o == OutcomeClosed })
	if message {
		allowed = messageOutcomes()
	}
	var out []error
	if !slices.Contains(allowed, e.Outcome) {
		out = append(out, fieldProblem("expect.outcome", "%q must be one of %s", e.Outcome, outcomeList(allowed)))
	}
	switch {
	case message && !e.Outcome.TriggerTook() && (e.Trigger != nil || e.Fields != nil):
		out = append(out, fieldProblem("expect", "trigger and fields apply only to a message a trigger takes (matched, closed or refused)"))
	case !e.Outcome.TriggerTook() && e.Trigger != nil:
		out = append(out, fieldProblem("expect", "a trigger goes only with matched, closed or refused"))
	case e.Trigger != nil && *e.Trigger < 0:
		out = append(out, fieldProblem("expect.trigger", "%d must be 0 or more", *e.Trigger))
	}
	return out
}

// fieldProblem is a problem with the field at path: a *v1alpha1.FieldError, which reads "path: message".
func fieldProblem(path, format string, args ...any) error {
	return &v1alpha1.FieldError{Path: path, Message: fmt.Sprintf(format, args...)}
}

func outcomeList(list []Outcome) string {
	words := make([]string, len(list))
	for i, o := range list {
		words[i] = string(o)
	}
	return strings.Join(words, ", ")
}

// Case is a message case: one bot's message and, optionally, the Binding to try it against and the verdict it should get.
// It is the shape of one case of a recipe's evals/triggers.yaml. A webhook input has no case: it is the body as the service
// sends it, with its headers.
type Case struct {
	// Name says what the case is. Optional.
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	// Binding is "namespace/name" of the Binding to try the message against. Optional; a --binding flag wins.
	Binding string   `json:"binding,omitempty" yaml:"binding,omitempty"`
	Message *Message `json:"message" yaml:"message"`
	Expect  *Expect  `json:"expect,omitempty" yaml:"expect,omitempty"`
}

// Message is a bot's message as the Slack adapter hands it to the intake.
type Message struct {
	// Bot is the poster's bot ID, never its display name.
	Bot string `json:"bot,omitempty" yaml:"bot,omitempty"`
	// User is a person's ID. It is here only so that a person's message is refused by name: try takes a bot's message.
	User string `json:"user,omitempty" yaml:"user,omitempty"`
	// Text is the message's own text. The other fields are those of the bot's first attachment, as the adapter flattens
	// it (v1alpha1.MessageField).
	Text     string `json:"text,omitempty" yaml:"text,omitempty"`
	Title    string `json:"title,omitempty" yaml:"title,omitempty"`
	Link     string `json:"link,omitempty" yaml:"link,omitempty"`
	Fallback string `json:"fallback,omitempty" yaml:"fallback,omitempty"`
	Footer   string `json:"footer,omitempty" yaml:"footer,omitempty"`
	Body     string `json:"body,omitempty" yaml:"body,omitempty"`
	// InThread says the message is a reply inside a thread, not a top-level post.
	InThread bool `json:"inThread,omitempty" yaml:"inThread,omitempty"`
}

// ParseCase decodes a message case strictly, as the loader decodes a resource: a duplicate key and a key the case does
// not have (a webhook key among them) are errors. message is required, and must be a bot's message with something a
// trigger can read; a person's message (user) is refused. Every problem is reported, joined; each that is about one field (an
// unknown one among them) is a *v1alpha1.FieldError, which reads "path: message".
//
// Before it is decoded, a case that holds a YAML anchor or alias, in any of its documents, is refused, and so is one that does not
// parse as YAML (noAliases): decoding writes out every alias in full, so a case within its bound could take far more memory.
func ParseCase(data []byte) (*Case, error) {
	if err := noAliases(data); err != nil {
		return nil, err
	}
	var c Case
	if err := config.DecodeStrict(data, &c); err != nil {
		return nil, err
	}
	if p := c.problems(); len(p) > 0 {
		return nil, errors.Join(p...)
	}
	return &c, nil
}

// problems lists what is inconsistent in the case itself, without the Binding it names: the rules of a recipe's evals,
// less the person's message, which try does not take.
func (c Case) problems() []error {
	var out []error
	if c.Binding != "" && !namespacedName(c.Binding) {
		out = append(out, fieldProblem("binding", "%q must be namespace/name", c.Binding))
	}
	switch m := c.Message; {
	case m == nil:
		out = append(out, fieldProblem("message", "is required"))
	case m.User != "":
		out = append(out, fieldProblem("message.user", "a person's message is not an input try takes; a case holds a bot's message"))
	case m.Bot == "":
		out = append(out, fieldProblem("message.bot", "is required: a case holds a bot's message"))
	case m.Text == "" && m.Title == "" && m.Link == "" && m.Fallback == "" && m.Footer == "" && m.Body == "":
		out = append(out, fieldProblem("message", "a bot's message needs text or an attachment field; one with neither is dropped before any trigger sees it"))
	}
	if c.Expect != nil {
		out = append(out, c.Expect.problems(true)...)
	}
	return out
}

// namespacedName says whether s is "namespace/name", each part non-empty.
func namespacedName(s string) bool {
	ns, name, ok := strings.Cut(s, "/")
	return ok && ns != "" && name != "" && !strings.Contains(name, "/")
}

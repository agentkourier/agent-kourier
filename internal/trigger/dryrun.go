package trigger

import (
	"fmt"
	"strings"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/chat"
)

// ReplayOutcome is what the intake would make of a message of the history, or of an event of a webhook connection.
type ReplayOutcome string

// The outcomes of Replay.Classify and Replay.ClassifyEvent.
const (
	// ReplayMatched is a bot message that a botMessage trigger took, a person's message that a personMessage trigger
	// took, or an event that a webhookEvent trigger took: it would be handed on for a turn.
	ReplayMatched ReplayOutcome = "matched"
	// ReplayUnmatched is a message of a bot that a trigger names, a person's message that the personMessage triggers are
	// tried against, or an event, which no trigger took: a match regex, or an extract, failed, or a webhookEvent trigger
	// named an Invalid field. It is counted as agentkourier_trigger_unmatched_total.
	ReplayUnmatched ReplayOutcome = "unmatched"
	// ReplayExcluded is such a message whose match regexes all matched and whose exclude regex turned it away (or, for an
	// event, named an Invalid field).
	ReplayExcluded ReplayOutcome = "excluded"
	// ReplayOtherBot is a message of a bot that no botMessage trigger names: the adapter drops it.
	ReplayOtherBot ReplayOutcome = "other_bot"
	// ReplayOwn is Agent Kourier's own post, which is never forwarded.
	ReplayOwn ReplayOutcome = "own"
	// ReplayPerson is a person's message that no trigger of the table is tried against: a Binding with no personMessage
	// trigger, a reply in a thread, or a mention that the Binding's mention trigger takes. Only a mention, or a reply in a
	// thread Agent Kourier owns, makes a turn of it.
	ReplayPerson ReplayOutcome = "person"
	// ReplayIgnored is a message the intake leaves alone whoever sent it: one the adapter drops, and a bot's
	// reply inside a thread.
	ReplayIgnored ReplayOutcome = "ignored"
)

// ReplayVerdict is what Replay.Classify or Replay.ClassifyEvent makes of one message.
type ReplayVerdict struct {
	Outcome ReplayOutcome
	// Trigger is the index in the Binding's chat.triggers of the trigger that matched. Meaningful only for
	// ReplayMatched.
	Trigger int
	// Fields are the values the matching trigger extracted. Set only for ReplayMatched.
	Fields map[string]string
	// Misses says, for ReplayUnmatched and ReplayExcluded, where each trigger of the message's sender (the botMessage triggers
	// of its bot, the personMessage triggers for a person, or the webhookEvent triggers for an event) turned it away, at the
	// first of its regexes that failed (match and exclude regexes are tried in the order of their field names), in the order
	// of the triggers.
	Misses []ReplayMiss
	// Why is Misses written out, as the dry run shows it: "trigger 0: match link; trigger 2: extract key".
	Why string
}

// ReplayMiss is where one trigger turned a message away.
type ReplayMiss struct {
	// Trigger is the trigger's index in the Binding's chat.triggers.
	Trigger int
	// Step is the step that failed: "sender", "match", "exclude" or "extract".
	Step string
	// Detail is what failed at the step: the field of a match or exclude regex, the entry's name of an extract, and
	// "kind" for a bot of the trigger's ID and another kind (step sender).
	Detail string
}

// whyOf writes misses out as ReplayVerdict.Why.
func whyOf(misses []ReplayMiss) string {
	why := make([]string, 0, len(misses))
	for _, m := range misses {
		why = append(why, fmt.Sprintf("trigger %d: %s %s", m.Trigger, m.Step, m.Detail))
	}
	return strings.Join(why, "; ")
}

// Replay applies the botMessage and personMessage triggers of one Binding to messages that were posted earlier, as the intake
// does to live ones, for the dry run (CT-6), and its webhookEvent triggers to an event of a webhook connection (ClassifyEvent).
// It uses the intake's own matcher, and the intake's own test of which person's message the personMessage triggers are tried
// against, so it cannot disagree with it.
type Replay struct {
	triggers []v1alpha1.Trigger
	table    triggerTable
}

// NewReplay compiles the botMessage, personMessage and webhookEvent triggers of b, which the loader has defaulted and validated,
// as the intake does. A trigger that does not compile is an error here, where the intake would log it and skip it: a
// dry run over a trigger that never matches would mislead. The dry run reads Slack's history, whose messages no webhookEvent
// trigger takes; ClassifyEvent tries those triggers on an event.
func NewReplay(b *v1alpha1.Binding) (*Replay, error) {
	var table triggerTable
	for i := range b.Spec.Chat.Triggers {
		tr := &b.Spec.Chat.Triggers[i]
		if !messageTriggerOf(tr) {
			continue
		}
		bt, err := compileTrigger(i, tr)
		if err != nil {
			return nil, fmt.Errorf("trigger %d: %w", i, err)
		}
		table = append(table, bt)
	}
	return &Replay{triggers: b.Spec.Chat.Triggers, table: table}, nil
}

// Classify says what the intake would make of h.
//   - A message the adapter drops, and Agent Kourier's own post, never reach a trigger.
//   - A person's message is tried against the personMessage triggers where the intake tries it (triedAsPerson), and is a
//     person's otherwise.
//   - A bot that no trigger names is dropped by the adapter; a bot's reply inside a thread is ignored by the intake.
//   - Any other message is tried against the triggers in order, by the intake's own matcher: the first match
//     wins. Where none matches, an exclude that turned it away makes it excluded, and anything else unmatched.
func (r *Replay) Classify(h chat.HistoryMessage) ReplayVerdict {
	m := h.Message
	switch {
	case h.Ignored:
		return ReplayVerdict{Outcome: ReplayIgnored}
	case h.Own:
		return ReplayVerdict{Outcome: ReplayOwn}
	case m.Bot == nil && !triedAsPerson(r.triggers, m):
		return ReplayVerdict{Outcome: ReplayPerson}
	case m.Bot != nil && !r.names(m.Bot.ID):
		return ReplayVerdict{Outcome: ReplayOtherBot}
	case !topLevel(m):
		return ReplayVerdict{Outcome: ReplayIgnored}
	}
	return r.classify(m, func(t *messageTrigger) bool {
		return (m.Bot == nil) == t.person && (m.Bot == nil || t.from.ID == m.Bot.ID)
	})
}

// ClassifyEvent says what the intake would make of m, an event of a webhook connection (m.Webhook set) in the channel of the
// Binding: it is tried against the webhookEvent triggers in order, by the intake's own matcher, and the first match wins. Where
// none matches, an exclude that turned it away makes it excluded, and anything else unmatched; a trigger that names an Invalid
// field misses at that field. Whether the event's channel is the Binding's, which the intake asks first, is the caller's to
// say. A message that is no event reaches no webhookEvent trigger, and is ignored here: Classify is for those.
func (r *Replay) ClassifyEvent(m chat.Inbound) ReplayVerdict {
	if m.Webhook == nil {
		return ReplayVerdict{Outcome: ReplayIgnored}
	}
	return r.classify(m, func(t *messageTrigger) bool { return t.webhook })
}

// classify tries m against the table in order, as the intake does, and on no match lists the miss of each trigger that ofSender
// says is for m's sender.
func (r *Replay) classify(m chat.Inbound, ofSender func(*messageTrigger) bool) ReplayVerdict {
	if t, fields, ok := r.table.match(m); ok {
		return ReplayVerdict{Outcome: ReplayMatched, Trigger: t.index, Fields: fields}
	}
	outcome := ReplayUnmatched
	var misses []ReplayMiss
	for i := range r.table {
		t := &r.table[i]
		if !ofSender(t) {
			continue
		}
		_, missed := t.check(m)
		if missed.kind == missBot && !t.person { // the ID is the trigger's and the kind is not
			missed.detail = "kind"
		}
		if missed.kind == missExclude {
			outcome = ReplayExcluded
		}
		step := map[missKind]string{missBot: "sender", missMatch: "match", missExclude: "exclude", missExtract: "extract"}[missed.kind]
		misses = append(misses, ReplayMiss{Trigger: t.index, Step: step, Detail: missed.detail})
	}
	return ReplayVerdict{Outcome: outcome, Misses: misses, Why: whyOf(misses)}
}

// names says whether a trigger of the table names the bot, by ID (D36), as Intake.AcceptsBot does. A bot of the right ID
// and the wrong kind is named, and then unmatched, with the kind as the reason, as it is live.
func (r *Replay) names(botID string) bool {
	for i := range r.table {
		if !r.table[i].person && r.table[i].from.ID == botID {
			return true
		}
	}
	return false
}

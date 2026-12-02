package trigger

import (
	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/render"
	"github.com/agentkourier/agent-kourier/internal/store"
)

// The sources a trigger start reports: the prompt view's Source and the session's origin source. A start reports the type of the
// trigger that matched (Match.Source). Feedback attributes an alert by name to SourceBotMessage alone, with an alertname; a bot's
// mention, a person's message and a webhook event are no alert.
const (
	// SourceBotMessage is a botMessage trigger's.
	SourceBotMessage = string(v1alpha1.TriggerBotMessage)
	// SourcePersonMessage is a personMessage trigger's.
	SourcePersonMessage = store.OriginPersonMessage
	// SourceBotMention is a bot's mention's.
	SourceBotMention = store.OriginBotMention
	// SourceWebhookEvent is a webhookEvent trigger's.
	SourceWebhookEvent = store.OriginWebhookEvent
)

// Source is the source the start of m reports: a webhook event's, a bot's mention's, a person's message's, and a bot's message's
// otherwise.
func (m Match) Source() string {
	switch {
	case m.Webhook:
		return SourceWebhookEvent
	case m.Mention:
		return SourceBotMention
	case m.Person:
		return SourcePersonMessage
	}
	return SourceBotMessage
}

// Turn is the first turn a match starts, as the agent would get it.
type Turn struct {
	// Text is the rendered prompt: the template's output, then the untrusted block.
	Text string
	// Truncated says that the template's output was cut at render.MaxInstructionUnits.
	Truncated bool
}

// FirstTurn renders the first turn of m from its trigger's template, as the trigger start does. For a webhook event it is
// RenderWebhookTurn's, over the event, with the channel and source as the view, and link is not used: the event has no
// permalink. For a message it is RenderTurn's, over the message, with the channel, the state and key the trigger extracted, link
// (the permalink of the message, empty when there is none), the source and the fields as the view. A template that does not
// parse, a value that fails its check (*render.RefusedError) and a template that fails to run are errors, with no turn.
func (m Match) FirstTurn(link string) (Turn, error) {
	prompt, err := render.NewPrompt("promptTemplate", m.PromptTemplate) // parsed at load too; this is the same parse
	if err != nil {
		return Turn{}, err
	}
	var (
		text      string
		truncated bool
	)
	if m.Webhook {
		text, truncated, err = prompt.RenderWebhookTurn(v1alpha1.PromptView{Channel: m.Message.At.Channel, Source: m.Source()}, m.Message.Webhook)
	} else {
		view := v1alpha1.PromptView{
			Channel: m.Message.At.Channel, State: m.Fields["state"], Key: m.Fields["key"], Link: link, Source: m.Source(), Fields: m.Fields,
		}
		text, truncated, err = prompt.RenderTurn(view, render.MessageOf(m.Message))
	}
	if err != nil {
		return Turn{}, err
	}
	return Turn{Text: text, Truncated: truncated}, nil
}

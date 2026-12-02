package trigger_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/render"
	"github.com/agentkourier/agent-kourier/internal/store"
	"github.com/agentkourier/agent-kourier/internal/trigger"
)

// The source a match reports is its trigger's type: a webhook event's, a bot's mention's, a person's message's, and a bot's
// message otherwise. The names are the ones a session's origin keeps.
func TestMatchSourceIsTheTriggerType(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    trigger.Match
		want string
	}{
		{"a bot's message", trigger.Match{}, string(v1alpha1.TriggerBotMessage)},
		{"a bot's mention", trigger.Match{Mention: true}, store.OriginBotMention},
		{"a person's message", trigger.Match{Person: true}, store.OriginPersonMessage},
		{"a webhook event", trigger.Match{Webhook: true}, store.OriginWebhookEvent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.m.Source(); got != tc.want {
				t.Errorf("Source = %q; want %q", got, tc.want)
			}
		})
	}
}

// viewTemplate reads every value of a message's view, so the rendered text shows which view the turn was rendered over.
const viewTemplate = "channel={{ .Channel }} state={{ .State }} key={{ .Key }} link={{ .Link }} source={{ .Source }}"

// The first turn of a match is the prompt rendered over the view the trigger start gives it: for a message, its channel, the
// state and key the trigger extracted, the permalink, the source and the fields, and the message in the untrusted block; for a
// webhook event, its channel and source alone, with the event in the block and its id fields as .Fields. A webhook event's turn
// has no link, whatever link it is given.
func TestFirstTurnRendersTheStartsView(t *testing.T) {
	const link = "https://example.slack.com/archives/C1/p11"
	fields := map[string]string{"state": "FIRING", "key": "shop/KubePodCrashLooping", "alertname": "KubePodCrashLooping"}
	bot := botInbound("C1", "1.1", kindFiring)
	ev := prEvent("e1", "d1")
	for _, tc := range []struct {
		name    string
		m       trigger.Match
		webhook bool
		view    v1alpha1.PromptView
	}{
		{"a bot's message", trigger.Match{PromptTemplate: viewTemplate + " {{ .Fields.alertname }}", Fields: fields, Message: bot}, false,
			v1alpha1.PromptView{Channel: "C1", State: "FIRING", Key: "shop/KubePodCrashLooping", Link: link, Source: "botMessage", Fields: fields}},
		{"a bot's mention", trigger.Match{PromptTemplate: viewTemplate, Mention: true, Message: bot}, false,
			v1alpha1.PromptView{Channel: "C1", Link: link, Source: store.OriginBotMention}},
		{"a person's message", trigger.Match{PromptTemplate: viewTemplate, Person: true, Message: personPost("C1", "1.2", "", "checkout is down")}, false,
			v1alpha1.PromptView{Channel: "C1", Link: link, Source: store.OriginPersonMessage}},
		{"a webhook event", trigger.Match{PromptTemplate: "channel={{ .Channel }} link={{ .Link }} source={{ .Source }} #{{ .Fields.number }}", Webhook: true, Message: ev}, true,
			v1alpha1.PromptView{Channel: repo, Source: store.OriginWebhookEvent}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := render.NewPrompt("promptTemplate", tc.m.PromptTemplate)
			if err != nil {
				t.Fatal(err)
			}
			want, err := p.Render(tc.view, render.MessageOf(tc.m.Message))
			if tc.webhook {
				want, err = p.RenderWebhook(tc.view, tc.m.Message.Webhook)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := tc.m.FirstTurn(link)
			if err != nil || got.Text != want || got.Truncated {
				t.Errorf("FirstTurn = %+v, %v; want %q, not cut", got, err, want)
			}
		})
	}
}

// A turn whose instruction part runs past render.MaxInstructionUnits is cut there, and says so; one at the cap is whole.
func TestFirstTurnSaysWhetherTheInstructionWasCut(t *testing.T) {
	for _, tc := range []struct {
		name    string
		webhook bool
		extra   int
		cut     bool
	}{
		{"a message's, at the cap", false, 0, false},
		{"a message's, past it", false, 1, true},
		{"a webhook event's, at the cap", true, 0, false},
		{"a webhook event's, past it", true, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := trigger.Match{PromptTemplate: strings.Repeat("b", render.MaxInstructionUnits+tc.extra), Message: botInbound("C1", "1.1", kindFiring)}
			if tc.webhook {
				m.Webhook, m.Message = true, prEvent("e1", "d1")
			}
			got, err := m.FirstTurn("")
			if err != nil {
				t.Fatal(err)
			}
			if got.Truncated != tc.cut || strings.Contains(got.Text, chat.Truncated) != tc.cut {
				t.Errorf("Truncated = %t, the text marked cut %t; want %t", got.Truncated, strings.Contains(got.Text, chat.Truncated), tc.cut)
			}
		})
	}
}

// A template that does not parse, a value that fails its check, and an Invalid id field the template reads are errors, with no
// text, as the trigger start refuses them; a refusal is a *render.RefusedError.
func TestFirstTurnRefusesWhatTheStartRefuses(t *testing.T) {
	bad := botInbound("C1", "1.1", kindFiring)
	for _, tc := range []struct {
		name    string
		m       trigger.Match
		refused bool
	}{
		{"a template that does not parse", trigger.Match{PromptTemplate: "{{ .Nope", Message: bad}, false},
		{"a value that fails its check", trigger.Match{PromptTemplate: "{{ .Fields.alertname }}", Fields: map[string]string{"alertname": "no spaces allowed"}, Message: bad}, true},
		{"an Invalid id field", trigger.Match{PromptTemplate: "{{ .Fields.sha }}", Webhook: true, Message: prEvent("e1", "d1", invalidField("sha"))}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.m.FirstTurn("")
			var refused *render.RefusedError
			if err == nil || got != (trigger.Turn{}) || errors.As(err, &refused) != tc.refused {
				t.Errorf("FirstTurn = %+v, %v; want no turn and an error, a refusal %t", got, err, tc.refused)
			}
		})
	}
}

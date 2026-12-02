package render

import (
	"errors"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/chat"
)

// RenderTurn and RenderWebhookTurn are Render and RenderWebhook that also say whether the instruction part was cut at
// MaxInstructionUnits: the same text, marked cut only past the cap, which counts UTF-16 units after the output is trimmed.
func TestRenderTurnSaysWhetherTheInstructionWasCut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, template string
		cut            bool
	}{
		{"under the cap", "Investigate.", false},
		{"at the cap", strings.Repeat("b", MaxInstructionUnits), false},
		{"one unit past it", strings.Repeat("b", MaxInstructionUnits+1), true},
		{"past it by a character of two units", strings.Repeat("b", MaxInstructionUnits-1) + "\U0001F600", true},
		{"white space past it, which is trimmed", strings.Repeat("b", MaxInstructionUnits) + "\n\n  ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPrompt(t, tc.template)
			msg := TriggerMessage{Text: "boom"}
			want, err := p.Render(simpleView(), msg)
			if err != nil {
				t.Fatal(err)
			}
			got, cut, err := p.RenderTurn(simpleView(), msg)
			if err != nil || got != want || cut != tc.cut {
				t.Errorf("RenderTurn cut %t, err %v, same text as Render %t; want cut %t", cut, err, got == want, tc.cut)
			}
			if strings.Contains(got, chat.Truncated) != tc.cut {
				t.Errorf("the text is marked cut %t; want %t", strings.Contains(got, chat.Truncated), tc.cut)
			}

			want, err = p.RenderWebhook(webhookView(), prEvent())
			if err != nil {
				t.Fatal(err)
			}
			got, cut, err = p.RenderWebhookTurn(webhookView(), prEvent())
			if err != nil || got != want || cut != tc.cut {
				t.Errorf("RenderWebhookTurn cut %t, err %v, same text as RenderWebhook %t; want cut %t", cut, err, got == want, tc.cut)
			}
		})
	}
}

// A render that is refused is not cut: it has no text.
func TestRenderTurnOfARefusalIsNotCut(t *testing.T) {
	t.Parallel()
	view := simpleView()
	view.Fields["alertname"] = "not a name"
	got, cut, err := newPrompt(t, strings.Repeat("b", MaxInstructionUnits+1)+simpleTemplate).RenderTurn(view, TriggerMessage{})
	var refused *RefusedError
	if !errors.As(err, &refused) || got != "" || cut {
		t.Errorf("RenderTurn = %q, %t, %v; want a refusal, no text and no cut", got, cut, err)
	}
}

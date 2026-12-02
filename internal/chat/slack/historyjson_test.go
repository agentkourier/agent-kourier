package slack_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/chat/slack"
)

// alertJSON is an Alertmanager post as conversations.history returns it: a bot_message with one legacy attachment.
const alertJSON = `{"type":"message","subtype":"bot_message","bot_id":"B0REPLACEME","username":"Alertmanager","text":"","ts":"1700000000.000100",` +
	`"attachments":[{"id":1,"color":"a30200","title":"FIRING (1) - A","title_link":"https://am.example/#/alerts","fallback":"[FIRING:1] A | https://am.example","text":"t","footer":"f","mrkdwn_in":["fallback","pretext","text"]}]}`

// DecodeHistoryJSON reads one message as conversations.history returns it and decodes it as History decodes each message it
// reads: a bot's post from its first attachment only, a subtype the adapter drops as Ignored, and never Own, since the bot's own
// identity is unknown offline. It also says what it read of the message that the conversion does not keep.
func TestDecodeHistoryJSONDecodesAsHistoryDoes(t *testing.T) {
	bot := &chat.BotMessage{ID: "B0REPLACEME", Kind: v1alpha1.SenderKindBot, Title: "FIRING (1) - A", Link: "https://am.example/#/alerts",
		Fallback: "[FIRING:1] A | https://am.example", Footer: "f", Body: "t"}
	at := chat.Ref{Platform: "slack", Conn: "ns/c", Channel: "C1", ID: "1700000000.000100"}
	second := strings.Replace(alertJSON, `]}]}`, `]},{"title":"second","title_link":"https://other.example","fallback":"second"},{"title":"third"}]}`, 1)
	blocks := strings.Replace(alertJSON, `"text":"",`, `"text":"","blocks":[{"type":"section","text":{"type":"mrkdwn","text":"from the blocks"}}],`, 1)
	rich := strings.Replace(alertJSON, `"footer":"f",`, `"footer":"f","pretext":"p","fields":[{"title":"k","value":"v"}],"blocks":[{"type":"divider"}],`, 1)
	edited := strings.Replace(alertJSON, `"text":"",`, `"text":"","edited":{"user":"U1","ts":"1700000001.000100"},`, 1)
	dropped := `{"type":"message","subtype":"channel_join","user":"U1","text":"joined","ts":"1700000000.000200"}`
	for _, tc := range []struct {
		name    string
		raw     string
		want    chat.Inbound
		ignored bool
		bot     string
		subtype string
		edited  bool
		unread  []string
	}{
		{"a bot's post with one attachment", alertJSON, chat.Inbound{At: at, Bot: bot}, false, "B0REPLACEME", "bot_message", false, []string{}},
		{"only the first of three attachments is read", second, chat.Inbound{At: at, Bot: bot}, false, "B0REPLACEME", "bot_message", false,
			[]string{"attachments[1]", "attachments[2]"}},
		{"a bot's blocks are not read", blocks, chat.Inbound{At: at, Bot: bot}, false, "B0REPLACEME", "bot_message", false, []string{"blocks"}},
		{"the first attachment's pretext, fields and blocks are not read", rich, chat.Inbound{At: at, Bot: bot}, false, "B0REPLACEME", "bot_message", false,
			[]string{"attachments[0].pretext", "attachments[0].fields", "attachments[0].blocks"}},
		{"an edited message", edited, chat.Inbound{At: at, Bot: bot}, false, "B0REPLACEME", "bot_message", true, []string{}},
		{"a subtype the adapter drops", dropped, chat.Inbound{At: chat.Ref{Platform: "slack", Conn: "ns/c", Channel: "C1", ID: "1700000000.000200"}},
			true, "", "channel_join", false, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := slack.DecodeHistoryJSON("ns/c", "C1", []byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if got.Message.Own || got.Message.Ignored != tc.ignored {
				t.Fatalf("own = %t, ignored = %t; want false, %t", got.Message.Own, got.Message.Ignored, tc.ignored)
			}
			if got.BotID != tc.bot || got.SubType != tc.subtype || got.Edited != tc.edited || !slices.Equal(got.Unread, tc.unread) || got.Unread == nil {
				t.Errorf("bot %q, subtype %q, edited %t, unread %#v; want %q, %q, %t, %#v", got.BotID, got.SubType, got.Edited, got.Unread,
					tc.bot, tc.subtype, tc.edited, tc.unread)
			}
			msg := got.Message.Message
			gb, wb := msg.Bot, tc.want.Bot
			msg.Bot, tc.want.Bot = nil, nil
			if msg != tc.want || (gb == nil) != (wb == nil) || (gb != nil && *gb != *wb) {
				t.Errorf("message = %+v (bot %+v);\nwant %+v (bot %+v)", msg, gb, tc.want, wb)
			}
		})
	}
}

// Bytes that are not one message as conversations.history returns it are an error that says what to pass instead, and nothing
// is decoded.
func TestDecodeHistoryJSONRefusesWhatIsNotAMessageObject(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"", "not one JSON object"},
		{"{", "not one JSON object"},
		{"[]", "not one JSON object"},
		{"null", "not one JSON object"},
		{`"text"`, "not one JSON object"},
		{alertJSON + " {}", "not one JSON object"},
		{`{"ok":true,"messages":[` + alertJSON + `]}`, "pass one of its messages, .messages[0]"},
		{`{"type":"event_callback","event":` + alertJSON + `}`, "Events API envelope"},
		{`{"event":` + alertJSON + `}`, "Events API envelope"},
		{`{"type":"app_mention","user":"U1","text":"hi","ts":"1.1"}`, `its type is "app_mention", not message`},
		{`{"subtype":"bot_message","bot_id":"B1","ts":"1.1"}`, `its type is "", not message`},
		{`{"type":"message","bot_id":"B1","text":"hi"}`, "it has no ts"},
		{`{"type":"message","bot_id":"B1","ts":1}`, "does not decode as a message"},
	} {
		got, err := slack.DecodeHistoryJSON("ns/c", "C1", []byte(tc.raw))
		if !errors.Is(err, slack.ErrNotHistoryMessage) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("DecodeHistoryJSON(%q) = %+v, %v; want ErrNotHistoryMessage saying %q", tc.raw, got, err, tc.want)
		}
	}
}

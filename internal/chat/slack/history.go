package slack

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	slackgo "github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"

	"github.com/agentkourier/agent-kourier/internal/chat"
)

// History reads the history of channel, every message since the given time (all of it, if since is zero), and
// returns it oldest first, each as the adapter would have seen it arrive: decoded by the code that decodes a live
// event, so a message that Run would drop is Ignored, Agent Kourier's own post is Own, and a bot's attachment is flattened
// into the fields a trigger reads. conn is the "namespace/name" of the ChatConnection, which the Refs name. The dry
// run replays it through a Binding's triggers (trigger.Replay).
//
// It reads through the paging that Find uses, to the end, and fails when it cannot reach it. It reads the messages
// of the channel itself; the replies of a thread are not among them, but a reply also sent to the channel is.
// It changes nothing.
//
// UNCONFIRMED(WP-04): that a message in history has the shape of its live event (the fields decode reads:
// bot_id, subtype, user, text, attachments); the fake Slack's history is derived from the owner's channel.
func (c *Client) History(ctx context.Context, conn, channel string, since time.Time) ([]chat.HistoryMessage, error) {
	auth, err := c.api.AuthTestContext(ctx)
	if err != nil {
		return nil, c.scrub("auth.test call", err)
	}
	if auth.UserID == "" { // without it Agent Kourier cannot tell its own posts that arrive with no bot_id
		return nil, errors.New("slack auth.test call: no bot user ID")
	}
	me := self{user: auth.UserID, bot: auth.BotID}
	var raw []slackgo.Message
	if err := c.walk(ctx, channel, "", since, func(msgs []slackgo.Message) bool {
		raw = append(raw, msgs...)
		return false
	}); err != nil {
		return nil, err
	}
	// Slack pages newest first, which nothing here relies on: the order is by ts.
	slices.SortStableFunc(raw, func(a, b slackgo.Message) int { return compareTS(a.Timestamp, b.Timestamp) })
	out := make([]chat.HistoryMessage, len(raw))
	for i, m := range raw {
		out[i] = historyMessage(me, conn, channel, m)
	}
	return out, nil
}

// ErrNotHistoryMessage is wrapped by the error of DecodeHistoryJSON for bytes that are not one message as conversations.history
// returns it. The error says what was given instead, and what to pass.
var ErrNotHistoryMessage = errors.New("not a Slack message as conversations.history returns it")

// HistoryResult is what DecodeHistoryJSON made of a message: the message as History would hand it on, and what of the message the
// conversion does not keep, which a caller that shows the message reports.
type HistoryResult struct {
	// Message is the message as History decodes it (historyMessage): Ignored for one the adapter drops, which then holds only where
	// it was, and never Own.
	Message chat.HistoryMessage
	// BotID and SubType are the message's bot_id and subtype, as Slack sent them, whether or not the adapter dropped the message.
	BotID, SubType string
	// Edited says the message has been edited. The live adapter drops an edit (a message_changed event), so the text of an edited
	// message is not what the broker saw.
	Edited bool
	// Unread lists the parts of the message that hold content the conversion does not read, as paths of the message object:
	// "attachments[1]" and each attachment after it, "blocks", and the first attachment's "attachments[0].pretext",
	// "attachments[0].fields" and "attachments[0].blocks". It is empty, not nil, when there are none.
	Unread []string
}

// DecodeHistoryJSON decodes raw, one message object as conversations.history returns it, as History decodes each message it reads
// (historyMessage), for a message read offline from a file (agent-kourier try): a bot's post from its first attachment, a message the
// adapter drops as Ignored, and the Refs naming conn and channel. The bot's own identity is unknown offline, so no message is Own: a
// post of Agent Kourier's would be decoded as any other bot's, and a person's message is decoded as a person's whoever wrote it. It
// makes no call.
//
// Bytes that are not such a message are an error wrapping ErrNotHistoryMessage that says what to pass: bytes that are not one JSON
// object; a whole API response (it has ok or messages: pass .messages[0]); an Events API envelope (its type is event_callback, or it
// has event: pass the inner event); an object whose type is not message, or that has no ts.
func DecodeHistoryJSON(conn, channel string, raw []byte) (HistoryResult, error) {
	fail := func(format string, args ...any) (HistoryResult, error) {
		return HistoryResult{}, fmt.Errorf("%w: %s", ErrNotHistoryMessage, fmt.Sprintf(format, args...))
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil || keys == nil {
		return fail("it is not one JSON object; pass one message object, as conversations.history returns it in messages")
	}
	var typ string
	_ = json.Unmarshal(keys["type"], &typ) // a type that is not a string is no message's, which the check below says
	_, ok := keys["ok"]
	_, messages := keys["messages"]
	_, event := keys["event"]
	switch {
	case ok || messages:
		return fail("it is a whole API response; pass one of its messages, .messages[0]")
	case typ == "event_callback" || event:
		return fail("it is an Events API envelope; pass the message as conversations.history returns it, not the event")
	case typ != "message":
		return fail("its type is %q, not message", typ)
	}
	var m slackgo.Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return fail("it does not decode as a message: %v", err)
	}
	if m.Timestamp == "" {
		return fail("it has no ts")
	}
	return HistoryResult{Message: historyMessage(self{}, conn, channel, m), BotID: m.BotID, SubType: m.SubType, Edited: m.Edited != nil,
		Unread: unreadOf(m)}, nil
}

// unreadOf lists the parts of m that hold content the conversion of a message does not read (HistoryResult.Unread).
func unreadOf(m slackgo.Message) []string {
	out := []string{}
	for i := 1; i < len(m.Attachments); i++ {
		out = append(out, fmt.Sprintf("attachments[%d]", i))
	}
	if len(m.Blocks.BlockSet) > 0 {
		out = append(out, "blocks")
	}
	if len(m.Attachments) > 0 {
		a := m.Attachments[0]
		if a.Pretext != "" {
			out = append(out, "attachments[0].pretext")
		}
		if len(a.Fields) > 0 {
			out = append(out, "attachments[0].fields")
		}
		if len(a.Blocks.BlockSet) > 0 {
			out = append(out, "attachments[0].blocks")
		}
	}
	return out
}

// historyMessage decodes a message of the history as decode does a live event, by making the event it would have
// been. A history message has no channel_type; a channel the dry run reads is not a direct message.
func historyMessage(me self, conn, channel string, m slackgo.Message) chat.HistoryMessage {
	msg, v := decode(me, &slackevents.MessageEvent{
		Type: "message", User: m.User, Text: m.Text, ThreadTimeStamp: m.ThreadTimestamp, TimeStamp: m.Timestamp,
		Channel: channel, ChannelType: slackevents.ChannelTypeChannel, SubType: m.SubType, BotID: m.BotID, Username: m.Username,
		Message: &m.Msg,
	})
	if v == dropped { // only where it was is kept, so that the dry run can list it
		return chat.HistoryMessage{Message: InboundOf(conn, Message{Channel: channel, TS: m.Timestamp, ThreadTS: m.ThreadTimestamp}), Ignored: true}
	}
	return chat.HistoryMessage{Message: InboundOf(conn, msg), Own: v == ownPost}
}

// compareTS orders two message timestamps, "seconds.microseconds", without parsing them: by the length of the
// seconds, then the digits, then the fraction. Slack's ts are fixed-width, so the length rarely matters.
func compareTS(a, b string) int {
	as, af, _ := strings.Cut(a, ".")
	bs, bf, _ := strings.Cut(b, ".")
	return cmp.Or(cmp.Compare(len(as), len(bs)), strings.Compare(as, bs), strings.Compare(af+"000000"[min(len(af), 6):], bf+"000000"[min(len(bf), 6):]))
}

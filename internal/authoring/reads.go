package authoring

import (
	"strings"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
)

// Reads are what a webhook connection reads from a request, as its spec.webhook writes them, for the page to say what an event of
// the person's own must carry: each field and its source, the headers of the delivery's ID and of the signature, and where the
// channel, the actor and the thread come from. It shows the spec and decides nothing of an event: the connection is decoded as the
// loader's parser reads it, not defaulted or validated, so that it is shown while another object of the set has a problem.
type Reads struct {
	// Fields are spec.webhook.fields, in the spec's order.
	Fields []FieldRead `json:"fields"`
	// Delivery is delivery.header, the header of the delivery's ID: empty when the spec has none.
	Delivery string `json:"delivery"`
	// Signature is verify.header, the header of the signature or the token.
	Signature string `json:"signature"`
	// Channel is channel.from or channel.value. Its Shape is empty.
	Channel ChannelSource `json:"channel"`
	// Actor is actor.from, the pointers that may name who caused an event: [] when the spec has none, as with actor.none.
	Actor []string `json:"actor"`
	// Thread is thread.field and thread.prefix: null when the spec has none, and every event is a thread of its own.
	Thread *ThreadRead `json:"thread"`
}

// FieldRead is one field of a webhook connection and where it is read from: Header, or the pointers From, tried in order.
type FieldRead struct {
	Name   string   `json:"name"`
	Header string   `json:"header"`
	From   []string `json:"from"`
	// Kind is id or text, text when the spec leaves it out (its default).
	Kind string `json:"kind"`
}

// ThreadRead is the field whose value, after Prefix, is an event's thread.
type ThreadRead struct {
	Field  string `json:"field"`
	Prefix string `json:"prefix"`
}

// ChannelSource is where a connection takes an event's channel from: on a webhook connection, the pointers From, tried in order, or
// the fixed Value, as its spec writes them; on Slack or Microsoft Teams, Shape, what a channel ID looks like there, in the broker's
// own words (v1alpha1.IDShape.Fix).
type ChannelSource struct {
	From  []string `json:"from"`
	Value string   `json:"value"`
	Shape string   `json:"shape"`
}

// readsOf returns what the connection whose spec is spec reads from a request: nil when spec is nil or is not a webhook connection's
// with a spec.webhook.
func readsOf(spec *v1alpha1.ChatConnectionSpec) *Reads {
	if spec == nil || spec.Platform != v1alpha1.PlatformWebhook || spec.Webhook == nil {
		return nil
	}
	w := spec.Webhook
	out := &Reads{Fields: []FieldRead{}, Signature: w.Verify.Header, Channel: webhookChannel(w), Actor: nonNil(w.Actor.From)}
	for _, f := range w.Fields {
		kind := f.Kind
		if kind == "" {
			kind = v1alpha1.WebhookKindText
		}
		out.Fields = append(out.Fields, FieldRead{Name: f.Name, Header: f.Header, From: nonNil(f.From), Kind: string(kind)})
	}
	if w.Delivery != nil {
		out.Delivery = w.Delivery.Header
	}
	if w.Thread != nil {
		out.Thread = &ThreadRead{Field: w.Thread.Field, Prefix: w.Thread.Prefix}
	}
	return out
}

// readsHeader says whether the connection reads the header name from a request, as a field's header, the delivery's or the
// signature's: header names are compared in any case, as HTTP compares them.
func (r *Reads) readsHeader(name string) bool {
	if strings.EqualFold(r.Delivery, name) || strings.EqualFold(r.Signature, name) {
		return true
	}
	for _, f := range r.Fields {
		if f.Header != "" && strings.EqualFold(f.Header, name) {
			return true
		}
	}
	return false
}

// channelSource returns where the connection whose spec is spec, with the platform platform, takes the channel from: nil when the
// platform is not known.
func channelSource(spec *v1alpha1.ChatConnectionSpec, platform v1alpha1.ChatPlatform, known bool) *ChannelSource {
	switch {
	case !known:
		return nil
	case spec.Platform == v1alpha1.PlatformWebhook:
		ch := webhookChannel(spec.Webhook)
		return &ch
	}
	return &ChannelSource{From: []string{}, Shape: platform.Channel.Fix}
}

// webhookChannel is the ChannelSource of the webhook spec w.
func webhookChannel(w *v1alpha1.WebhookSpec) ChannelSource {
	return ChannelSource{From: nonNil(w.Channel.From), Value: w.Channel.Value}
}

// nonNil returns a copy of s, [] for none.
func nonNil(s []string) []string {
	return append([]string{}, s...)
}

package webhook

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/agentkourier/agent-kourier/internal/chat"
)

// result is how a request ended: its outcome and reason, the labels of agentkourier_webhook_requests_total. The zero result is an
// event still to hand to the Sink.
type result struct{ outcome, reason string }

// The checks an id value can fail, as Candidate.Problem names them. A value is checked for its length first.
const (
	// ProblemTooLong is a value longer than the bound of an id value, maxIDValue (128) bytes.
	ProblemTooLong = "too_long"
	// ProblemCharacter is a value that holds a character other than ASCII letters, digits and "_.-:/".
	ProblemCharacter = "character"
)

// Decoded is what DecodeOffline made of a request: how it ended, the event when it was not dropped, and what each step it ran found,
// which the event alone does not say (where each field came from, the values an id field passed over, why there is no delivery ID).
// It is filled up to the step that ended the request, so that a drop still shows the channel, the actor and the fields it had.
type Decoded struct {
	// Inbound is the event, as the handler would hand it to the Sink: set when Outcome is accepted, and zero otherwise.
	Inbound chat.Inbound
	// Outcome is accepted when the request passed steps 2 to 5 of the package comment, or the outcome of the step that ended it:
	// malformed, unmapped, self or ignored. Reason is that step's reason (schema, depth, duplicate_key, no_channel, no_actor, bad_id,
	// no_thread), and empty for an outcome that has no other (accepted, self).
	Outcome, Reason string
	// Channel is the event's channel, once step 3 found one.
	Channel string
	// Actor is who caused the event, once step 4 read it, and ActorFrom the pointer it came from: the first actor value that resolves,
	// or on self the one that is the connection's identity. Both are empty when no actor value resolves, and for a connection whose
	// actor is none.
	Actor, ActorFrom string
	// Delivery is the delivery ID, as the handler reads it, whatever step ended the request. When it is empty, DeliveryAbsent says the
	// connection's delivery header has no value in the request, and DeliveryInvalid that its first value is not empty and fails the id
	// check. Neither is set for an empty first value, or for a connection that reads no delivery header.
	Delivery                        string
	DeliveryAbsent, DeliveryInvalid bool
	// Fields are the event's fields once step 5 read them, in the connection's order, as chat.WebhookEvent carries them (a copy); they
	// are set when the thread's field drops the event too. Sources says where each came from, at the same index.
	Fields  []chat.WebhookField
	Sources []FieldSource
}

// FieldSource is where a field's value came from.
type FieldSource struct {
	// From is "header:" and the header's name for a header field. For a field of pointers it is the pointer of the value the field
	// took or, for an Invalid field, the first that resolved; it is empty when none resolves.
	From string
	// Tried holds, in order, each value of an id field that failed the id check and was passed over: every value of an Invalid field.
	Tried []Candidate
}

// Candidate is a value of an id field that failed the id check.
type Candidate struct {
	// From is where the value came from, as FieldSource.From names it.
	From string
	// Raw is the value as the body or the header holds it, which chat.WebhookField does not keep: the sender's, untrusted, and of any
	// length the body allows. A caller that shows it cleans and cuts it.
	Raw string
	// Problem is the check it failed: ProblemTooLong or ProblemCharacter.
	Problem string
}

// DecodeOffline maps a request that was read offline, from a file (agent-kourier try), onto the event it carries, as the handler does:
// steps 2 to 5 of the package comment, with the event's ID and delivery ID the handler gives it. It never verifies the request, step 1:
// it is for a request that was never sent, and the handler, which verifies every request first, never calls it. A lint rule keeps
// every other caller out. h may be nil.
func (p *Platform) DecodeOffline(h http.Header, body []byte) Decoded {
	d := Decoded{Delivery: p.deliveryID(h)}
	if p.delivery != "" {
		vs := h.Values(p.delivery)
		d.DeliveryAbsent = len(vs) == 0
		d.DeliveryInvalid = len(vs) > 0 && !idValue(vs[0])
	}
	sum := sha256.Sum256(body)
	m, res := p.decodeInto(h, body, hex.EncodeToString(sum[:]), d.Delivery, &d)
	switch {
	case res == (result{}):
		d.Inbound, d.Outcome = m, outcomeAccepted
	case res.reason == reasonNone:
		d.Outcome = res.outcome
	default:
		d.Outcome, d.Reason = res.outcome, res.reason
	}
	return d
}

// decode maps a verified request onto the event it carries, steps 2 to 5 of the package comment: it returns the event, whose ID is id
// and whose delivery is delivery, and the zero result, or the result of the step that ended it.
func (p *Platform) decode(h http.Header, body []byte, id, delivery string) (chat.Inbound, result) {
	return p.decodeInto(h, body, id, delivery, nil)
}

// decodeInto is decode, which also fills d, when it is not nil, with what each step it ran found.
func (p *Platform) decodeInto(h http.Header, body []byte, id, delivery string, d *Decoded) (chat.Inbound, result) {
	vals, err := extract(body, p.ptrs)
	switch {
	case errors.Is(err, errDepth):
		return chat.Inbound{}, result{outcomeMalformed, reasonDepth}
	case errors.Is(err, errDuplicateKey):
		return chat.Inbound{}, result{outcomeMalformed, reasonDuplicateKey}
	case err != nil:
		return chat.Inbound{}, result{outcomeMalformed, reasonSchema}
	}
	channel, ok := p.value, true
	if len(p.channel) > 0 {
		channel, ok = firstOf(vals, p.channel)
	}
	if !ok || !p.channelShape(channel) {
		return chat.Inbound{}, result{outcomeUnmapped, reasonNoChannel}
	}
	if d != nil {
		d.Channel = channel
	}
	var actor string
	if !p.none {
		resolved := false
		for _, ptr := range p.actors {
			v, ok := vals[ptr.raw]
			if !ok {
				continue
			}
			self := equalFoldASCII(v.text, p.identity)
			if !resolved || self {
				actor, resolved = v.text, true
				if d != nil {
					d.Actor, d.ActorFrom = v.text, ptr.raw
				}
			}
			if self {
				return chat.Inbound{}, result{outcomeSelf, reasonNone}
			}
		}
		if !resolved && !p.keep {
			return chat.Inbound{}, result{outcomeIgnored, reasonNoActor}
		}
	}
	ev := &chat.WebhookEvent{Delivery: delivery, Actor: actor}
	var sources []FieldSource
	if d != nil {
		sources = make([]FieldSource, len(p.fields))
	}
	for i, f := range p.fields {
		var src *FieldSource
		if d != nil {
			src = &sources[i]
		}
		ev.Fields = append(ev.Fields, f.resolve(h, vals, src))
	}
	if d != nil {
		d.Fields, d.Sources = slices.Clone(ev.Fields), sources
	}
	var thread string
	if p.thread >= 0 {
		f := ev.Fields[p.thread]
		switch {
		case f.Invalid:
			return chat.Inbound{}, result{outcomeUnmapped, reasonBadID}
		case f.Value == "":
			return chat.Inbound{}, result{outcomeUnmapped, reasonNoThread}
		}
		// chat.MessageID and the session's notice keys join the channel and the thread with ':', so that a thread with one could
		// collide with another event's key.
		if thread = p.prefix + f.Value; strings.Contains(thread, ":") {
			return chat.Inbound{}, result{outcomeUnmapped, reasonBadID}
		}
	}
	return chat.Inbound{At: p.RefAt(channel, thread, id), User: actor, Webhook: ev}, result{}
}

// firstOf returns the text of the first of ptrs that resolves.
func firstOf(vals map[string]value, ptrs []pointer) (string, bool) {
	for _, ptr := range ptrs {
		if v, ok := vals[ptr.raw]; ok {
			return v.text, true
		}
	}
	return "", false
}

// resolve returns the field's state in a request: the first of its values that resolves (each value of its header, or each of its
// pointers that resolves, in order) and, for an id field, passes idValue. An id field that has values and none that passes is
// Invalid. An empty value passes idValue and ends the list like any other: the field is Present with an empty Value (a thread's
// field so is no_thread). It fills src, when it is not nil, with where the value came from and the values it passed over.
func (f field) resolve(h http.Header, vals map[string]value, src *FieldSource) chat.WebhookField {
	// A field reads a header or pointers, never both (New), so a value with no pointer is the header's.
	type resolved struct{ ptr, text string }
	var candidates []resolved
	if f.header != "" {
		for _, v := range h.Values(f.header) {
			candidates = append(candidates, resolved{text: v})
		}
	}
	for _, ptr := range f.from {
		if v, ok := vals[ptr.raw]; ok {
			candidates = append(candidates, resolved{ptr: ptr.raw, text: v.text})
		}
	}
	from := func(c resolved) string {
		if c.ptr != "" {
			return c.ptr
		}
		return "header:" + f.header
	}
	if src != nil && f.header != "" {
		src.From = "header:" + f.header
	}
	out := chat.WebhookField{Name: f.name, ID: f.id}
	for _, c := range candidates {
		if f.id {
			if problem := idProblem(c.text); problem != "" {
				out.Invalid = true
				if src != nil {
					src.Tried = append(src.Tried, Candidate{From: from(c), Raw: c.text, Problem: problem})
				}
				continue
			}
		}
		if src != nil {
			src.From = from(c)
		}
		return chat.WebhookField{Name: f.name, Value: c.text, ID: f.id, Present: true}
	}
	if src != nil && out.Invalid {
		src.From = src.Tried[0].From
	}
	return out
}

// idValue says whether s passes the id check, the prompt renderer's rule of a key: at most maxIDValue bytes of ASCII letters, digits
// and "_.-:/". The empty string passes, as it does the renderer's rule.
func idValue(s string) bool { return idProblem(s) == "" }

// idProblem returns the id check s fails, its length first (ProblemTooLong, ProblemCharacter), or "" when it passes.
func idProblem(s string) string {
	if len(s) > maxIDValue {
		return ProblemTooLong
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("_.-:/", rune(c)) {
			return ProblemCharacter
		}
	}
	return ""
}

// deliveryID returns the request's delivery ID: the first value of the connection's delivery header, if it is not empty and passes
// idValue, or "".
func (p *Platform) deliveryID(h http.Header) string {
	if p.delivery == "" {
		return ""
	}
	if v := h.Get(p.delivery); v != "" && idValue(v) {
		return v
	}
	return ""
}

// equalFoldASCII compares a and b with ASCII letters folded and nothing else: a letter that only looks Latin is not equal.
func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

package webhook_test

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/chat/webhook"
	"github.com/agentkourier/agent-kourier/internal/secret"
)

// decodeOffline decodes body with the headers h (a copy of them) on the platform of cfg, offline.
func decodeOffline(t *testing.T, cfg webhook.Config, h http.Header, body string) webhook.Decoded {
	t.Helper()
	return newPlatform(t, cfg).DecodeOffline(h.Clone(), []byte(body))
}

// DecodeOffline ends a signed request as serve does, with the same outcome and reason and, when serve hands it to the Sink, the same
// event: its ID, its delivery, its channel, thread, actor and fields.
func TestDecodeOfflineAgreesWithServe(t *testing.T) {
	const repo = `"repository":{"full_name":"acme/widgets"}`
	for _, tc := range []struct {
		name, body string
		delivery   string
	}{
		{"an event", event, "72d3162e-cc78-11e3-81ab-4c9367dc0958"},
		{"an event with no delivery", event, ""},
		{"an event with a delivery that fails the id check", event, "a b"},
		{"an event as an indenting sender sends it", prettyEvent, "d-1"},
		{"no JSON", `{"repository":`, ""},
		{"too deep", strings.Repeat(`{"a":`, 70) + `1` + strings.Repeat(`}`, 70), ""},
		{"a duplicate key on a wanted path", `{"repository":{"full_name":"a/b","full_name":"c/d"}}`, ""},
		{"no channel", `{"sender":{"login":"octocat"},"issue":{"number":1}}`, ""},
		{"the agent's event", `{` + repo + `,"sender":{"login":"agent[bot]"},"issue":{"number":1}}`, ""},
		{"the agent's event in the second actor", `{` + repo + `,"sender":{"login":"octocat"},"comment":{"user":{"login":"Agent[bot]"}},"issue":{"number":1}}`, ""},
		{"no actor", `{` + repo + `,"issue":{"number":1}}`, ""},
		{"no thread", `{` + repo + `,"sender":{"login":"octocat"}}`, ""},
		{"a thread of bad values", `{` + repo + `,"sender":{"login":"octocat"},"issue":{"number":"1 2"}}`, ""},
		{"a thread with a colon", `{` + repo + `,"sender":{"login":"octocat"},"issue":{"number":"a:b"}}`, ""},
		{"an Invalid field", `{` + repo + `,"sender":{"login":"octocat"},"issue":{"number":3},"after":"c;d"}`, "d-2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := request(tc.body, true)
			req.Header.Set("X-GitHub-Event", "pull_request")
			if tc.delivery != "" {
				req.Header.Set("X-GitHub-Delivery", tc.delivery)
			}
			h := req.Header.Clone()
			series, _, got := outcome(t, config(nil, nil), req)
			d := decodeOffline(t, config(nil, nil), h, tc.body)
			if offline := d.Outcome + " " + cmp.Or(d.Reason, "none"); offline != series {
				t.Fatalf("DecodeOffline ended %q; serve counted %q", offline, series)
			}
			if d.Outcome != "accepted" {
				if !reflect.DeepEqual(d.Inbound, chat.Inbound{}) {
					t.Errorf("a request that ended %s has the event %+v; want none", d.Outcome, d.Inbound)
				}
				return
			}
			if len(got) != 1 || !reflect.DeepEqual(d.Inbound, got[0]) {
				t.Errorf("DecodeOffline made\n%+v\nserve handed the Sink\n%+v", d.Inbound, got)
			}
			sum := sha256.Sum256([]byte(tc.body))
			if d.Inbound.At.ID != hex.EncodeToString(sum[:]) {
				t.Errorf("the event's ID is %q; want the body's SHA-256", d.Inbound.At.ID)
			}
		})
	}
}

// DecodeOffline never verifies, and the handler always does: a request with no signature decodes offline, and serve still refuses it
// 401, unverified, unsigned, without handing the Sink anything.
func TestAnUnsignedRequestIsRefusedByServeAndDecodedOffline(t *testing.T) {
	req := request(event, false)
	h := req.Header.Clone()
	series, code, got := outcome(t, config(nil, nil), req)
	if series != "unverified unsigned" || code != http.StatusUnauthorized || len(got) != 0 {
		t.Errorf("serve counted %q, answered %d, and the Sink got %d events; want unverified unsigned, 401 and none", series, code, len(got))
	}
	if d := decodeOffline(t, config(nil, nil), h, event); d.Outcome != "accepted" || d.Inbound.Webhook == nil {
		t.Errorf("DecodeOffline of the unsigned request ended %s %s; want accepted", d.Outcome, d.Reason)
	}
}

// Decoded is filled up to the step that ended the request: the channel from step 3, the actor from step 4, and the fields from step 5,
// even when that step's thread drops the event.
func TestDecodedIsFilledUpToTheStepThatEndedIt(t *testing.T) {
	const repo = `"repository":{"full_name":"acme/widgets"}`
	number := func(v string, present, invalid bool) chat.WebhookField {
		return field("number", v, true, present, invalid)
	}
	for _, tc := range []struct {
		name, body, outcome, reason string
		channel, actor, actorFrom   string
		fields                      bool // step 5 ran
		number                      chat.WebhookField
	}{
		{"malformed", `[1]`, "malformed", "schema", "", "", "", false, chat.WebhookField{}},
		{"no channel", `{"sender":{"login":"octocat"},"issue":{"number":1}}`, "unmapped", "no_channel", "", "", "", false, chat.WebhookField{}},
		{"a channel not of the shape", `{"repository":{"full_name":"a b"},"sender":{"login":"octocat"}}`, "unmapped", "no_channel", "", "", "", false,
			chat.WebhookField{}},
		{"the agent's event", `{` + repo + `,"sender":{"login":"agent[bot]"},"issue":{"number":1}}`, "self", "", "acme/widgets", "agent[bot]",
			"/sender/login", false, chat.WebhookField{}},
		{"the agent's event in the second actor", `{` + repo + `,"sender":{"login":"octocat"},"comment":{"user":{"login":"Agent[bot]"}}}`,
			"self", "", "acme/widgets", "Agent[bot]", "/comment/user/login", false, chat.WebhookField{}},
		{"no actor", `{` + repo + `,"issue":{"number":1}}`, "ignored", "no_actor", "acme/widgets", "", "", false, chat.WebhookField{}},
		{"no thread", `{` + repo + `,"sender":{"login":"octocat"}}`, "unmapped", "no_thread", "acme/widgets", "octocat", "/sender/login", true,
			number("", false, false)},
		{"an empty thread", `{` + repo + `,"sender":{"login":"octocat"},"issue":{"number":""}}`, "unmapped", "no_thread", "acme/widgets",
			"octocat", "/sender/login", true, number("", true, false)},
		{"a thread of bad values", `{` + repo + `,"sender":{"login":"octocat"},"issue":{"number":"1 2"}}`, "unmapped", "bad_id", "acme/widgets",
			"octocat", "/sender/login", true, number("", false, true)},
		{"a thread with a colon", `{` + repo + `,"sender":{"login":"octocat"},"issue":{"number":"a:b"}}`, "unmapped", "bad_id", "acme/widgets",
			"octocat", "/sender/login", true, number("a:b", true, false)},
		{"an event", `{` + repo + `,"sender":{"login":"octocat"},"comment":{"user":{"login":"hubot"}},"issue":{"number":9}}`, "accepted", "",
			"acme/widgets", "octocat", "/sender/login", true, number("9", true, false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decodeOffline(t, config(nil, nil), http.Header{"X-Github-Delivery": {"d-1"}}, tc.body)
			if d.Outcome != tc.outcome || d.Reason != tc.reason {
				t.Fatalf("ended %q %q; want %q %q", d.Outcome, d.Reason, tc.outcome, tc.reason)
			}
			if d.Channel != tc.channel || d.Actor != tc.actor || d.ActorFrom != tc.actorFrom {
				t.Errorf("the channel, actor and its pointer are %q, %q, %q; want %q, %q, %q", d.Channel, d.Actor, d.ActorFrom,
					tc.channel, tc.actor, tc.actorFrom)
			}
			if d.Delivery != "d-1" {
				t.Errorf("the delivery is %q; want it read whatever step ended the request", d.Delivery)
			}
			if !tc.fields {
				if d.Fields != nil || d.Sources != nil {
					t.Errorf("the fields are %+v and %+v; want none, since step 5 did not run", d.Fields, d.Sources)
				}
				return
			}
			if len(d.Fields) != 4 || len(d.Sources) != 4 {
				t.Fatalf("the fields are %+v and their sources %+v; want the connection's four", d.Fields, d.Sources)
			}
			if d.Fields[1] != tc.number {
				t.Errorf("the thread's field is %+v; want %+v", d.Fields[1], tc.number)
			}
		})
	}
}

// The fields of Decoded are a copy: changing them changes nothing of the event.
func TestDecodedFieldsAreACopyOfTheEvents(t *testing.T) {
	d := decodeOffline(t, config(nil, nil), nil, event)
	if d.Outcome != "accepted" {
		t.Fatalf("ended %s %s; want accepted", d.Outcome, d.Reason)
	}
	d.Fields[1].Value = "changed"
	if d.Inbound.Webhook.Fields[1].Value != "42" {
		t.Errorf("changing Decoded.Fields changed the event's field to %q", d.Inbound.Webhook.Fields[1].Value)
	}
}

// Each field's source names the pointer or header its value came from, and every value an id field passed over, with the check it
// failed: a winning value, an Invalid field (both checks, several values), an absent one, and a header field.
func TestTheSourceOfEachField(t *testing.T) {
	const base = `"repository":{"full_name":"acme/widgets"},"sender":{"login":"octocat"},"issue":{"number":7}`
	long := strings.Repeat("a", webhook.MaxIDValue+1)
	cfg := config(nil, nil)
	cfg.Fields = append(cfg.Fields, webhook.Field{Name: "hook", Header: "X-Hook-ID", ID: true})
	for _, tc := range []struct {
		name   string
		body   string
		header http.Header
		field  int // the index of the field in the connection: event 0, number 1, sha 2, body 3, hook 4
		want   chat.WebhookField
		source webhook.FieldSource
	}{
		{"an id value from the first pointer", `{` + base + `,"pull_request":{"head":{"sha":"abc"}}}`, nil, 2,
			field("sha", "abc", true, true, false), webhook.FieldSource{From: "/pull_request/head/sha"}},
		{"an id value from the second pointer, past a bad one", `{` + base + `,"pull_request":{"head":{"sha":"a b"}},"after":"def"}`, nil, 2,
			field("sha", "def", true, true, false), webhook.FieldSource{From: "/after", Tried: []webhook.Candidate{
				{From: "/pull_request/head/sha", Raw: "a b", Problem: webhook.ProblemCharacter}}}},
		{"an Invalid field, both checks", `{` + base + `,"pull_request":{"head":{"sha":"9f1c 2ab"}},"after":"` + long + `"}`, nil, 2,
			field("sha", "", true, false, true), webhook.FieldSource{From: "/pull_request/head/sha", Tried: []webhook.Candidate{
				{From: "/pull_request/head/sha", Raw: "9f1c 2ab", Problem: webhook.ProblemCharacter},
				{From: "/after", Raw: long, Problem: webhook.ProblemTooLong}}}},
		{"an Invalid field of one value", `{` + base + `,"after":"` + long + `"}`, nil, 2,
			field("sha", "", true, false, true), webhook.FieldSource{From: "/after", Tried: []webhook.Candidate{
				{From: "/after", Raw: long, Problem: webhook.ProblemTooLong}}}},
		{"a value too long and of a bad character is too long", `{` + base + `,"after":"` + long + ` "}`, nil, 2,
			field("sha", "", true, false, true), webhook.FieldSource{From: "/after", Tried: []webhook.Candidate{
				{From: "/after", Raw: long + " ", Problem: webhook.ProblemTooLong}}}},
		{"an empty id value", `{` + base + `,"pull_request":{"head":{"sha":""}},"after":"def"}`, nil, 2,
			field("sha", "", true, true, false), webhook.FieldSource{From: "/pull_request/head/sha"}},
		{"an absent pointer field", `{` + base + `}`, nil, 2, field("sha", "", true, false, false), webhook.FieldSource{}},
		{"a text field takes any value", `{` + base + `,"comment":{"body":"a b; <c>"}}`, nil, 3,
			field("body", "a b; <c>", false, true, false), webhook.FieldSource{From: "/comment/body"}},
		{"a header field", `{` + base + `}`, http.Header{"X-Github-Event": {"pull_request"}}, 0,
			field("event", "pull_request", false, true, false), webhook.FieldSource{From: "header:X-GitHub-Event"}},
		{"an absent header field", `{` + base + `}`, nil, 0,
			field("event", "", false, false, false), webhook.FieldSource{From: "header:X-GitHub-Event"}},
		{"a header id field, past a bad value", `{` + base + `}`, http.Header{"X-Hook-Id": {"h 1", "h-2"}}, 4,
			field("hook", "h-2", true, true, false), webhook.FieldSource{From: "header:X-Hook-ID", Tried: []webhook.Candidate{
				{From: "header:X-Hook-ID", Raw: "h 1", Problem: webhook.ProblemCharacter}}}},
		{"a header id field of bad values alone", `{` + base + `}`, http.Header{"X-Hook-Id": {"h 1", "h;2"}}, 4,
			field("hook", "", true, false, true), webhook.FieldSource{From: "header:X-Hook-ID", Tried: []webhook.Candidate{
				{From: "header:X-Hook-ID", Raw: "h 1", Problem: webhook.ProblemCharacter},
				{From: "header:X-Hook-ID", Raw: "h;2", Problem: webhook.ProblemCharacter}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decodeOffline(t, cfg, tc.header, tc.body)
			if d.Outcome != "accepted" {
				t.Fatalf("ended %s %s; want accepted", d.Outcome, d.Reason)
			}
			if got := d.Fields[tc.field]; got != tc.want {
				t.Errorf("the field is %+v; want %+v", got, tc.want)
			}
			if got := d.Sources[tc.field]; !reflect.DeepEqual(got, tc.source) {
				t.Errorf("its source is %+v; want %+v", got, tc.source)
			}
			if !slices.Equal(d.Fields, d.Inbound.Webhook.Fields) {
				t.Errorf("Decoded.Fields are %+v; the event's are %+v", d.Fields, d.Inbound.Webhook.Fields)
			}
		})
	}
}

// The delivery ID is serve's, and Decoded says why there is none: the header is absent, or its first value fails the id check. An
// empty first value is neither, and a connection with no delivery header reads none.
func TestTheDeliveryOfDecoded(t *testing.T) {
	for _, tc := range []struct {
		name, header    string
		values          []string
		want            string
		absent, invalid bool
	}{
		{"a UUID", "X-GitHub-Delivery", []string{"72d3162e-cc78-11e3-81ab-4c9367dc0958"}, "72d3162e-cc78-11e3-81ab-4c9367dc0958", false, false},
		{"absent", "X-GitHub-Delivery", nil, "", true, false},
		{"empty", "X-GitHub-Delivery", []string{""}, "", false, false},
		{"not an identifier", "X-GitHub-Delivery", []string{"a b"}, "", false, true},
		{"longer than the bound", "X-GitHub-Delivery", []string{strings.Repeat("d", webhook.MaxIDValue+1)}, "", false, true},
		{"as long as the bound", "X-GitHub-Delivery", []string{strings.Repeat("d", webhook.MaxIDValue)}, strings.Repeat("d", webhook.MaxIDValue),
			false, false},
		{"a bad first value and a good second", "X-GitHub-Delivery", []string{"a b", "d-2"}, "", false, true},
		{"a connection with no delivery header", "", []string{"72d3162e"}, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config(nil, nil)
			cfg.DeliveryHeader = tc.header
			h := http.Header{}
			for _, v := range tc.values {
				h.Add("X-GitHub-Delivery", v)
			}
			d := decodeOffline(t, cfg, h, event)
			if d.Delivery != tc.want || d.DeliveryAbsent != tc.absent || d.DeliveryInvalid != tc.invalid {
				t.Errorf("the delivery is %q, absent %t, invalid %t; want %q, %t, %t", d.Delivery, d.DeliveryAbsent, d.DeliveryInvalid,
					tc.want, tc.absent, tc.invalid)
			}
			if d.Inbound.Webhook == nil || d.Inbound.Webhook.Delivery != tc.want {
				t.Errorf("the event is %+v; want the delivery %q", d.Inbound.Webhook, tc.want)
			}
		})
	}
}

// The connection's other shapes decode offline as they do on the handler: the token scheme, a fixed channel, an actor of none, an
// event with no actor kept, and no thread.
func TestDecodeOfflineOfEachShapeOfConnection(t *testing.T) {
	const body = `{"repository":{"full_name":"acme/widgets"},"issue":{"number":5}}`
	for _, tc := range []struct {
		name, body                        string
		edit                              func(*webhook.Config)
		channel, thread, actor, actorFrom string
	}{
		{"the token scheme", `{"repository":{"full_name":"acme/widgets"},"sender":{"login":"octocat"},"issue":{"number":5}}`,
			func(c *webhook.Config) {
				c.Verify = webhook.Verify{Scheme: webhook.SchemeToken, Header: "Authorization", Prefix: "Bearer ",
					Secret: webhook.Credential{Secret: "ns/jira", Key: "token", Value: secret.New(fakeToken)}}
			}, "acme/widgets", "pr-5", "octocat", "/sender/login"},
		{"a fixed channel", `{"sender":{"login":"octocat"},"issue":{"number":5}}`,
			func(c *webhook.Config) { c.Channel = webhook.Channel{Value: "OPS"} }, "OPS", "pr-5", "octocat", "/sender/login"},
		{"an actor of none", `{"repository":{"full_name":"acme/widgets"},"sender":{"login":"agent[bot]"},"issue":{"number":5}}`,
			func(c *webhook.Config) { c.Actor, c.Identity = webhook.Actor{None: true}, "" }, "acme/widgets", "pr-5", "", ""},
		{"no actor, kept", body, func(c *webhook.Config) { c.Actor.KeepMissing = true }, "acme/widgets", "pr-5", "", ""},
		{"no thread", body, func(c *webhook.Config) { c.Thread, c.Actor.KeepMissing = nil, true }, "acme/widgets", "", "", ""},
		{"no thread field, kept", `{"repository":{"full_name":"acme/widgets"},"sender":{"login":"octocat"}}`, func(c *webhook.Config) {
			c.Thread = &webhook.Thread{Field: "number", Prefix: "pr-", KeepMissing: true}
		}, "acme/widgets", "", "octocat", "/sender/login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config(nil, nil)
			tc.edit(&cfg)
			d := decodeOffline(t, cfg, nil, tc.body)
			if d.Outcome != "accepted" || d.Reason != "" {
				t.Fatalf("ended %q %q; want accepted", d.Outcome, d.Reason)
			}
			if d.Channel != tc.channel || d.Inbound.At.Channel != tc.channel || d.Inbound.At.Thread != tc.thread {
				t.Errorf("the channel is %q (the event's %q) and the thread %q; want %q and %q", d.Channel, d.Inbound.At.Channel,
					d.Inbound.At.Thread, tc.channel, tc.thread)
			}
			if d.Actor != tc.actor || d.ActorFrom != tc.actorFrom || d.Inbound.User != tc.actor {
				t.Errorf("the actor is %q from %q (the event's %q); want %q from %q", d.Actor, d.ActorFrom, d.Inbound.User, tc.actor, tc.actorFrom)
			}
		})
	}
}

// A no_channel drop says which it was: no channel pointer resolved (ChannelRaw empty), or one did to a value that is not a channel's
// shape, which ChannelRaw holds as the body does. An event that has its channel has no ChannelRaw.
func TestTheChannelOfANoChannelDrop(t *testing.T) {
	for _, tc := range []struct {
		name, body, outcome, channel, raw string
	}{
		{"no pointer resolves", `{"sender":{"login":"octocat"},"issue":{"number":1}}`, "unmapped", "", ""},
		{"a value of another shape", `{"repository":{"full_name":"a b"},"sender":{"login":"octocat"},"issue":{"number":1}}`, "unmapped", "", "a b"},
		{"a value with a colon", `{"repository":{"full_name":"a:b"},"sender":{"login":"octocat"},"issue":{"number":1}}`, "unmapped", "", "a:b"},
		{"a value the shape takes", `{"repository":{"full_name":"a/b"},"sender":{"login":"octocat"},"issue":{"number":1}}`, "accepted", "a/b", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decodeOffline(t, config(nil, nil), nil, tc.body)
			if d.Outcome != tc.outcome || d.Channel != tc.channel || d.ChannelRaw != tc.raw {
				t.Errorf("ended %s with the channel %q and the raw channel %q; want %s, %q and %q", d.Outcome, d.Channel, d.ChannelRaw,
					tc.outcome, tc.channel, tc.raw)
			}
			if tc.outcome == "unmapped" && d.Reason != "no_channel" {
				t.Errorf("the reason is %q; want no_channel", d.Reason)
			}
		})
	}
}

package webhook

import (
	"net/http"
	"testing"

	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/secret"
)

// allocConfig is a connection of every kind of field: a text and an id field of a header, and an id and a text field of pointers.
func allocConfig() Config {
	return Config{
		Connection: "ns/hooks",
		Identity:   "agent[bot]",
		Verify: Verify{Scheme: SchemeHMACSHA256, Header: "X-Hub-Signature-256", Prefix: "sha256=",
			Secret: Credential{Secret: "ns/c", Key: "webhookSecret", Value: secret.New("fake-webhook-secret-for-tests")}},
		Channel: Channel{From: []string{"/repository/full_name"}},
		Actor:   Actor{From: []string{"/sender/login", "/comment/user/login"}},
		Fields: []Field{
			{Name: "event", Header: "X-GitHub-Event"},
			{Name: "hook", Header: "X-Hook-ID", ID: true},
			{Name: "number", From: []string{"/pull_request/number", "/issue/number"}, ID: true},
			{Name: "sha", From: []string{"/pull_request/head/sha", "/after"}, ID: true},
			{Name: "body", From: []string{"/pull_request/body", "/comment/body"}},
		},
		Thread:         &Thread{Field: "number", Prefix: "pr-"},
		DeliveryHeader: "X-GitHub-Delivery",
		ValidChannel:   func(string) bool { return true },
	}
}

var (
	allocBody   = []byte(`{"repository":{"full_name":"acme/widgets"},"sender":{"login":"octocat"},"pull_request":{"number":42,"head":{"sha":"9f8e7d6c"},"body":"x"}}`)
	allocHeader = http.Header{"X-Github-Event": {"pull_request"}, "X-Hook-Id": {"h 1", "h-2"}}
)

// baseResolve is resolve as it was before DecodeOffline (ec00078c), kept as the reference of what the live path may allocate.
func baseResolve(f field, h http.Header, vals map[string]value) chat.WebhookField {
	var candidates []string
	if f.header != "" {
		candidates = h.Values(f.header)
	}
	for _, ptr := range f.from {
		if v, ok := vals[ptr.raw]; ok {
			candidates = append(candidates, v.text)
		}
	}
	out := chat.WebhookField{Name: f.name, ID: f.id}
	for _, v := range candidates {
		if f.id && !idValue(v) {
			out.Invalid = true
			continue
		}
		return chat.WebhookField{Name: f.name, Value: v, ID: f.id, Present: true}
	}
	return out
}

// What the offline decode records costs the handler nothing: on the live path (no src), each kind of field resolves to what it did
// before DecodeOffline, with no more allocations, in the same build (with or without the race detector, which changes the counts).
func TestResolveOnTheLivePathAllocatesAsBefore(t *testing.T) {
	p, err := New(allocConfig())
	if err != nil {
		t.Fatal(err)
	}
	vals, err := extract(allocBody, p.ptrs)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p.fields {
		if got, want := f.resolve(allocHeader, vals, nil), baseResolve(f, allocHeader, vals); got != want {
			t.Errorf("the field %s resolves to %+v; before, to %+v", f.name, got, want)
		}
		got := testing.AllocsPerRun(100, func() { f.resolve(allocHeader, vals, nil) })
		want := testing.AllocsPerRun(100, func() { baseResolve(f, allocHeader, vals) })
		if got > want {
			t.Errorf("resolving the field %s allocates %v times; before, %v", f.name, got, want)
		}
	}
}

// BenchmarkDecode is the live path's decode, which fills no Decoded: go test -bench Decode -benchmem ./internal/chat/webhook.
func BenchmarkDecode(b *testing.B) {
	p, err := New(allocConfig())
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, res := p.decode(allocHeader, allocBody, "id", "d"); res != (result{}) {
			b.Fatal(res)
		}
	}
}

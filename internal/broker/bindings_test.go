package broker

import (
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"go.uber.org/goleak"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/agentkourier/agent-kourier/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/internal/agent"
	"github.com/agentkourier/agent-kourier/internal/audit"
	"github.com/agentkourier/agent-kourier/internal/chat"
	"github.com/agentkourier/agent-kourier/internal/config"
	"github.com/agentkourier/agent-kourier/internal/dialect"
	"github.com/agentkourier/agent-kourier/internal/dialect/kagentv1"
	"github.com/agentkourier/agent-kourier/internal/render"
	"github.com/agentkourier/agent-kourier/internal/secret"
	"github.com/agentkourier/agent-kourier/internal/session"
	"github.com/agentkourier/agent-kourier/test/stubagent"
)

// noDNS is the error of every DNS query this package's tests make (see TestMain).
const noDNS = "this package's tests send no DNS query"

// TestMain fails every DNS query at once, before any test runs, and then checks that no test left a goroutine behind.
// A Run probes the agents of its Bindings, and the example config's agent (api/v1alpha1/testdata) is at a host that
// resolves nowhere. Tests that look it up at once share one lookup, which Go's resolver lets run on after a caller gives
// up (net/lookup.go), until the DNS server answers or the resolver's own timeouts run out. On a slow DNS server that
// outlasts the last test, and goleak fails the package. The servers of these tests listen on loopback addresses, which
// need no lookup. internal/dialect/kagentv1's dialer, which makes the probes' lookups, uses net.DefaultResolver.
func TestMain(m *testing.M) {
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New(noDNS)
	}}
	goleak.VerifyTestMain(m)
}

func TestTheTestsResolveNoNameThroughDNS(t *testing.T) {
	t.Parallel()
	_, err := net.DefaultResolver.LookupHost(t.Context(), "kagent-controller.kagent-pilot")
	if err == nil || !strings.Contains(err.Error(), noDNS) {
		t.Fatalf("a lookup of the example config's agent was not refused by TestMain's resolver: %v", err)
	}
}

// jwt is an unsigned token with an email claim, which the stub reads as the owner.
func jwt(email string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(`{"email":"`+email+`"}`)) + "."
}

// reader is a SecretReader whose values the test rotates.
type reader struct {
	mu   sync.Mutex
	vals map[string]string // "namespace/name/key"
}

func (r *reader) set(k, v string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vals[k] = v
}

func (r *reader) Value(_ context.Context, ns, name, key string) (secret.Value, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return secret.New(r.vals[ns+"/"+name+"/"+key]), nil
}

// keys says every Secret has every key, as the snapshot builder only checks that they exist.
type keys struct{}

func (keys) Keys(context.Context, string, string) ([]string, error) {
	return []string{"token", "botToken", "appToken"}, nil
}

// auditor counts the calls it is asked to record.
type auditor struct {
	mu    sync.Mutex
	calls []audit.Actor
}

func (a *auditor) AgentCall(_ context.Context, actor audit.Actor, _ audit.Call) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, actor)
	return nil
}

// snaps is a Snapshots whose snapshot the test swaps, as a reload does.
type snaps struct {
	p atomic.Pointer[config.Snapshot]
}

func (s *snaps) Current() *config.Snapshot { return s.p.Load() }

// snapshot resolves a config with a Binding oncall in namespace sre, and one in each of others,
// all on the one agent of the backend at url, which speaks dialect, and keeping threads for ttl.
// Each Binding reads its own token from the Secret creds of its namespace.
func snapshot(t *testing.T, url string, d v1alpha1.Dialect, ttl time.Duration, others ...string) *config.Snapshot {
	t.Helper()
	namespaces := append([]string{"sre"}, others...)
	be := v1alpha1.AgentBackend{
		ObjectMeta: metav1.ObjectMeta{Namespace: "platform", Name: "kagent"},
		Spec:       v1alpha1.AgentBackendSpec{Dialect: d, URL: url, AllowedNamespaces: namespaces},
	}
	conn := v1alpha1.ChatConnection{
		ObjectMeta: metav1.ObjectMeta{Namespace: "platform", Name: "slack"},
		Spec: v1alpha1.ChatConnectionSpec{
			Platform: "slack", CredentialsSecretRef: v1alpha1.SecretRef{Name: "slack"}, AllowedNamespaces: namespaces,
		},
	}
	set := &config.Set{AgentBackends: []v1alpha1.AgentBackend{be}, ChatConnections: []v1alpha1.ChatConnection{conn}}
	for i, ns := range namespaces {
		set.Bindings = append(set.Bindings, v1alpha1.Binding{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "oncall"},
			Spec: v1alpha1.BindingSpec{
				Agent:    v1alpha1.AgentRef{BackendRef: v1alpha1.ObjectRef{Namespace: "platform", Name: "kagent"}, Name: "test-agent", Namespace: "kagent"},
				Identity: v1alpha1.Identity{TokenSecretRef: &v1alpha1.SecretKeyRef{Name: "creds"}},
				Chat:     v1alpha1.ChatBinding{ConnectionRef: v1alpha1.ObjectRef{Namespace: "platform", Name: "slack"}, Channel: "C" + strconv.Itoa(i+1)},
				Session:  v1alpha1.Session{ThreadTTL: metav1.Duration{Duration: ttl}},
			},
		})
	}
	snap, err := config.Resolve(t.Context(), set, keys{})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// fixture is a Bindings over a stub agent that records the Authorization header of every request.
type fixture struct {
	b       *Bindings
	snaps   *snaps
	reader  *reader
	audit   *auditor
	url     string
	mu      sync.Mutex
	auths   []string
	metrics []string // the Binding of each OnRejected call
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	stub := stubagent.NewHandler()
	stub.Agent("kagent", "test-agent")
	f := &fixture{snaps: &snaps{}, reader: &reader{vals: map[string]string{"sre/creds/token": jwt("a@example.test")}}, audit: &auditor{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		stub.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(stub.Close)
	f.url = srv.URL
	f.snaps.p.Store(snapshot(t, srv.URL, v1alpha1.DialectKagentV1, 36*time.Hour))
	var err error
	f.b, err = NewBindings(f.snaps, f.reader, f.audit, Options{OnRejected: func(b string) { f.metrics = append(f.metrics, b) }, Platforms: chat.PlatformSet[platformCaps]{"platform/slack": capsFake{ack: platformAck}}})
	if err != nil {
		t.Fatalf("NewBindings = %v", err)
	}
	t.Cleanup(f.b.Close)
	return f
}

// lastAuth is the Authorization header of the latest request the stub got.
func (f *fixture) lastAuth() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.auths) == 0 {
		return ""
	}
	return f.auths[len(f.auths)-1]
}

func TestUnknownBindingWrapsTheSentinel(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"sre/nope", "nope/oncall", "oncall", "", "sre/oncall/extra"} {
		if _, err := f.b.Backend(name); !errors.Is(err, session.ErrUnknownBinding) {
			t.Errorf("Backend(%q) = %v, want an error wrapping ErrUnknownBinding", name, err)
		}
	}
}

func TestNoSnapshotYetIsNotAnUnknownBinding(t *testing.T) {
	f := newFixture(t)
	f.snaps.p.Store(nil)
	_, err := f.b.Backend("sre/oncall")
	if err == nil || errors.Is(err, session.ErrUnknownBinding) {
		t.Errorf("Backend before the first load = %v, want an error that is not ErrUnknownBinding", err)
	}
}

// platformAck stands for the platform's own acknowledgment reaction (chat.Caps.AckReaction).
const platformAck = "platform-default"

// The reaction is the Binding's, else the platform's; the API supplies neither. A platform known to have no reactions shows none,
// whatever the Binding names; one that is not known (no platform runs the connection) is not taken to have none.
func TestAcknowledgmentIsTheBindingsReactionElseThePlatforms(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name     string
		ack      *v1alpha1.ChatAcknowledgment
		platform platformReactions
		enabled  bool
		reaction string
	}{
		{"not written", nil, platformReactions{own: platformAck}, true, platformAck},
		{"written without an emoji", &v1alpha1.ChatAcknowledgment{Enabled: &on}, platformReactions{own: platformAck}, true, platformAck},
		{"the Binding's emoji wins", &v1alpha1.ChatAcknowledgment{Emoji: "eyes"}, platformReactions{own: platformAck}, true, "eyes"},
		{"disabled", &v1alpha1.ChatAcknowledgment{Enabled: &off}, platformReactions{own: platformAck}, false, platformAck},
		{"no platform known: no default", nil, platformReactions{}, true, ""},
		{"no platform known, and the Binding names one", &v1alpha1.ChatAcknowledgment{Emoji: "eyes"}, platformReactions{}, true, "eyes"},
		{"a platform with no reactions shows nothing", nil, platformReactions{none: true}, true, ""},
		{"a platform with no reactions, and the Binding names one", &v1alpha1.ChatAcknowledgment{Emoji: "eyes"}, platformReactions{none: true}, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if enabled, reaction := acknowledgment(tc.ack, tc.platform); enabled != tc.enabled || reaction != tc.reaction {
				t.Errorf("acknowledgment = %t, %q; want %t, %q", enabled, reaction, tc.enabled, tc.reaction)
			}
		})
	}
}

func TestBackendCarriesWhatTheSessionNeeds(t *testing.T) {
	f := newFixture(t)
	be, err := f.b.Backend("sre/oncall")
	if err != nil {
		t.Fatal(err)
	}
	if be.ThreadTTL != 36*time.Hour {
		t.Errorf("ThreadTTL = %s, want 36h", be.ThreadTTL)
	}
	if be.Identity != "secret:sre/creds" {
		t.Errorf("Identity = %q, want the token Secret", be.Identity)
	}
	if be.Agent == nil || be.Rejected == nil || be.Attribute == nil {
		t.Fatalf("Backend = %+v, want Agent, Rejected and Attribute set", be)
	}
	if !be.AcknowledgmentConfigured || !be.AcknowledgmentEnabled || be.AcknowledgmentEmoji != platformAck {
		t.Errorf("Backend acknowledgment = configured=%v enabled=%v emoji=%q; want enabled by default with the platform's %q", be.AcknowledgmentConfigured, be.AcknowledgmentEnabled, be.AcknowledgmentEmoji, platformAck)
	}
	if want := (dialect.Platform{ID: "slack", Name: "Slack"}); be.Platform != want {
		t.Errorf("Platform = %+v, want %+v: the platform of the Binding's ChatConnection", be.Platform, want)
	}
	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("hi"))
	be.Attribute(msg, dialect.User{ID: "U1", Name: "Ada"})
	if _, ok := msg.Metadata["agentkourier.dev/actor"]; !ok {
		t.Errorf("Attribute left no actor in %v: it is not the kagent-v1 dialect's", msg.Metadata)
	}
	if be.ParseInteraction == nil {
		t.Fatal("ParseInteraction is nil: the session could not tell which question a task waits on, and would take no answer")
	}
	question := map[string]any{"type": "ask_user_request", "id": "req-1", "questions": []map[string]any{{"question": "Which?"}}}
	paused := a2a.Task{ID: "task-1", Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: &a2a.Message{Metadata: map[string]any{kagentv1.HITLExtension: question}}}}
	if in, err := be.ParseInteraction(paused); err != nil || in == nil || in.Kind != dialect.AskUser || in.RequestID != "req-1" {
		t.Errorf("ParseInteraction = %+v, %v; want the kagent-v1 dialect's reading of the question req-1", in, err)
	}
}

// Sessions hold a Backend for a whole turn, so a rotated token must reach the calls of one they
// already hold, as well as those of a new one.
func TestTokenRotationTakesEffectOnTheNextCall(t *testing.T) {
	f := newFixture(t)
	held, err := f.b.Backend("sre/oncall")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = held.Agent.GetTask(t.Context(), "task-1") // the task is unknown; the request is what counts
	if got, want := f.lastAuth(), "Bearer "+jwt("a@example.test"); got != want {
		t.Fatalf("first call sent %q, want the first token", got)
	}

	f.reader.set("sre/creds/token", jwt("b@example.test"))
	_, _ = held.Agent.GetTask(t.Context(), "task-2")
	if got, want := f.lastAuth(), "Bearer "+jwt("b@example.test"); got != want {
		t.Errorf("a held Backend sent %q after rotation, want the new token", got)
	}
	fresh, err := f.b.Backend("sre/oncall")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fresh.Agent.GetTask(t.Context(), "task-3")
	if got, want := f.lastAuth(), "Bearer "+jwt("b@example.test"); got != want {
		t.Errorf("a new Backend sent %q after rotation, want the new token", got)
	}
}

// Two Bindings may share a backend and an agent. Each must still send its own token: handing
// one the other's Agent would run its turns, and audit them, as the other identity (D14).
func TestBindingsOnOneAgentEachSendTheirOwnToken(t *testing.T) {
	f := newFixture(t)
	f.snaps.p.Store(snapshot(t, f.url, v1alpha1.DialectKagentV1, time.Hour, "dev"))
	f.reader.set("dev/creds/token", jwt("dev@example.test"))
	a, err := f.b.Backend("sre/oncall")
	if err != nil {
		t.Fatal(err)
	}
	b, err := f.b.Backend("dev/oncall")
	if err != nil {
		t.Fatal(err)
	}

	sre, dev := "Bearer "+jwt("a@example.test"), "Bearer "+jwt("dev@example.test")
	for i, step := range []struct {
		who  session.Backend
		want string
	}{{a, sre}, {b, dev}, {a, sre}, {b, dev}} {
		_, _ = step.who.Agent.GetTask(t.Context(), a2a.TaskID("task-"+strconv.Itoa(i)))
		if got := f.lastAuth(); got != step.want {
			t.Fatalf("call %d sent %q, want its own Binding's token %q", i+1, got, step.want)
		}
	}

	f.reader.set("dev/creds/token", jwt("rotated@example.test")) // rotating one leaves the other alone
	_, _ = b.Agent.GetTask(t.Context(), "task-5")
	if got, want := f.lastAuth(), "Bearer "+jwt("rotated@example.test"); got != want {
		t.Errorf("rotated Binding sent %q, want its new token", got)
	}
	_, _ = a.Agent.GetTask(t.Context(), "task-6")
	if got := f.lastAuth(); got != sre {
		t.Errorf("the other Binding sent %q after the rotation, want its own token", got)
	}
}

// The server is still up when Close returns, so a keep-alive connection left open would show as a
// client goroutine. The server's own goroutines are the test's, not Bindings'.
func TestCloseLeavesNoClientConnectionGoroutines(t *testing.T) {
	f := newFixture(t)
	be, err := f.b.Backend("sre/oncall")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = be.Agent.GetTask(t.Context(), "task-1") // opens a connection and keeps it alive

	f.b.Close()

	goleak.VerifyNone(t, goleak.IgnoreAnyFunction("net/http.(*Server).Serve"), goleak.IgnoreAnyFunction("net/http.(*conn).serve"))
}

func TestRejectedIsWiredAndAuditedOnce(t *testing.T) {
	f := newFixture(t)
	be, err := f.b.Backend("sre/oncall")
	if err != nil {
		t.Fatal(err)
	}
	call := audit.Call{Op: audit.OpSend, MessageID: "m1", Err: agent.ErrCredentialsRejected}
	if err := be.Rejected(t.Context(), audit.Actor{User: "U1"}, call); err != nil {
		t.Fatal(err)
	}
	f.audit.mu.Lock()
	rows := append([]audit.Actor(nil), f.audit.calls...)
	f.audit.mu.Unlock()
	if len(rows) != 1 || rows[0].Binding != "sre/oncall" || rows[0].Identity != "secret:sre/creds" || rows[0].User != "U1" {
		t.Errorf("audited %+v, want one row for sre/oncall as secret:sre/creds", rows)
	}
	if len(f.metrics) != 1 || f.metrics[0] != "sre/oncall" {
		t.Errorf("OnRejected calls = %v, want one for sre/oncall", f.metrics)
	}

	call.Err = errors.New("something else")
	if err := be.Rejected(t.Context(), audit.Actor{}, call); err != nil || len(f.audit.calls) != 1 {
		t.Errorf("a call that was not rejected was audited or failed: %v, %d rows", err, len(f.audit.calls))
	}
}

// Resolve no longer lets such a Binding into a snapshot, so this is a second line of defence, and
// the test makes the situation by editing the backend of a resolved snapshot.
func TestUnsupportedDialectIsRejected(t *testing.T) {
	f := newFixture(t)
	snap := snapshot(t, f.url, v1alpha1.DialectKagentV1, time.Hour)
	rb, _ := snap.Binding("sre", "oncall")
	rb.Backend.Spec.Dialect = "unknown"
	f.snaps.p.Store(snap)
	_, err := f.b.Backend("sre/oncall")
	if err == nil || errors.Is(err, session.ErrUnknownBinding) || !strings.Contains(err.Error(), `"unknown"`) {
		t.Errorf("Backend of an a2a Binding = %v, want an error naming the dialect that is not the sentinel", err)
	}
}

// Backend carries the dialect of the Binding's backend, which is what says whether it takes text replies to the agent's
// questions (spec 8.4): the a2a dialect does, kagent-v1 does not.
func TestBackendCarriesTheDialectThatSaysWhetherItTakesTextReplies(t *testing.T) {
	f := newFixture(t)
	for _, tt := range []struct {
		dialect v1alpha1.Dialect
		want    bool
	}{{v1alpha1.DialectA2A, true}, {v1alpha1.DialectKagentV1, false}} {
		f.snaps.p.Store(snapshot(t, f.url, tt.dialect, time.Hour))
		be, err := f.b.Backend("sre/oncall")
		if err != nil || session.TakesTextReplies(be.Dialect) != tt.want {
			t.Errorf("%s: Backend = dialect %q, %v; want takes text replies %v", tt.dialect, be.Dialect, err, tt.want)
		}
	}
}

// The Binding's chat.threadReplies reaches the session manager's gate through Backend, and a reload changes it for the
// next reply, as it does the threadTTL.
func TestBackendCarriesThreadReplies(t *testing.T) {
	f := newFixture(t)
	for _, mode := range []v1alpha1.ThreadReplies{v1alpha1.ThreadRepliesMention, v1alpha1.ThreadRepliesAll, ""} {
		snap := snapshot(t, f.url, v1alpha1.DialectKagentV1, time.Hour)
		rb, _ := snap.Binding("sre", "oncall")
		rb.Binding.Spec.Chat.ThreadReplies = mode
		f.snaps.p.Store(snap)
		be, err := f.b.Backend("sre/oncall")
		if err != nil || be.ThreadReplies != mode {
			t.Errorf("Backend with threadReplies %q = ThreadReplies %q, %v; want the Binding's", mode, be.ThreadReplies, err)
		}
	}
}

// The people a Binding declares reach the session, with the line that tells the agent their names and the Binding's cap. A Binding with
// none adds nothing to the prompt.
func TestBackendCarriesTheBindingsMentions(t *testing.T) {
	f := newFixture(t)
	snap := snapshot(t, f.url, v1alpha1.DialectKagentV1, time.Hour)
	f.snaps.p.Store(snap)
	if be, err := f.b.Backend("sre/oncall"); err != nil || len(be.Mentions) != 0 || be.MentionPrompt != "" {
		t.Errorf("Backend with no mentions = %v, prompt %q, %v; want none and no prompt", be.Mentions, be.MentionPrompt, err)
	}

	people := []v1alpha1.ChatMention{{Name: "payments-owner", User: "U0SAM"}}
	snap = snapshot(t, f.url, v1alpha1.DialectKagentV1, time.Hour)
	rb, _ := snap.Binding("sre", "oncall")
	rb.Binding.Spec.Chat.Mentions = people
	rb.Binding.Spec.Chat.MaxMentionsPerTurn = new(3)
	f.snaps.p.Store(snap)

	be, err := f.b.Backend("sre/oncall")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(be.Mentions, people) || be.MaxMentions != 3 {
		t.Errorf("Backend = %v, at most %d; want the Binding's %v, at most 3", be.Mentions, be.MaxMentions, people)
	}
	if be.MentionPrompt != render.MentionPrompt(people, 3) || !strings.Contains(be.MentionPrompt, "at most 3 people") {
		t.Errorf("MentionPrompt = %q, want what render.MentionPrompt makes of the Binding's people and its cap of 3", be.MentionPrompt)
	}
	ib, err := f.b.Binding("sre/oncall")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ib.Mentions, people) || ib.MaxMentions != 3 {
		t.Errorf("interact.Binding = %v, at most %d; want %v, at most 3", ib.Mentions, ib.MaxMentions, people)
	}
}

func TestReloadChangesWhatBackendReturns(t *testing.T) {
	f := newFixture(t)
	f.snaps.p.Store(snapshot(t, f.url, v1alpha1.DialectKagentV1, 48*time.Hour))
	be, err := f.b.Backend("sre/oncall")
	if err != nil || be.ThreadTTL != 48*time.Hour {
		t.Fatalf("after a reload Backend = %+v, %v; want the new ThreadTTL of 48h", be, err)
	}

	f.snaps.p.Store(&config.Snapshot{}) // a reload that removed the Binding
	if _, err := f.b.Backend("sre/oncall"); !errors.Is(err, session.ErrUnknownBinding) {
		t.Errorf("after the Binding left the config Backend = %v, want ErrUnknownBinding", err)
	}
}

// ThreadTTLs is what the retention of sessions asks of the config: each Binding's threadTTL, by name, from the snapshot
// that is current, and not ready before one is.
func TestThreadTTLsAreTheCurrentSnapshotsBindings(t *testing.T) {
	f := newFixture(t)
	f.snaps.p.Store(snapshot(t, f.url, v1alpha1.DialectKagentV1, 48*time.Hour, "payments"))
	got, ok := f.b.ThreadTTLs()
	if want := map[string]time.Duration{"sre/oncall": 48 * time.Hour, "payments/oncall": 48 * time.Hour}; !ok || !maps.Equal(got, want) {
		t.Errorf("ThreadTTLs = %v, %v; want %v", got, ok, want)
	}

	f.snaps.p.Store(nil) // before the first load nothing is known, which is not the same as no Binding
	if got, ok := f.b.ThreadTTLs(); ok || len(got) != 0 {
		t.Errorf("ThreadTTLs before the first load = %v, %v; want not ready", got, ok)
	}

	f.snaps.p.Store(&config.Snapshot{}) // a config with no Binding is a config
	if got, ok := f.b.ThreadTTLs(); !ok || len(got) != 0 {
		t.Errorf("ThreadTTLs of a config with no Binding = %v, %v; want ready and empty", got, ok)
	}
}

// NewBindings refuses what it cannot work without, and says which: a Bindings with no OnRejected would reject credentials
// and count none.
func TestNewBindingsNamesWhatIsMissing(t *testing.T) {
	f := newFixture(t)
	full := Options{OnRejected: func(string) {}}
	for _, tc := range []struct {
		name string
		call func() (*Bindings, error)
	}{
		{"snaps", func() (*Bindings, error) { return NewBindings(nil, f.reader, f.audit, full) }},
		{"secrets", func() (*Bindings, error) { return NewBindings(f.snaps, nil, f.audit, full) }},
		{"aud", func() (*Bindings, error) { return NewBindings(f.snaps, f.reader, nil, full) }},
		{"OnRejected", func() (*Bindings, error) { return NewBindings(f.snaps, f.reader, f.audit, Options{}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if b, err := tc.call(); err == nil || b != nil || !strings.Contains(err.Error(), tc.name) {
				t.Fatalf("NewBindings = %v, %v; want an error that names %s", b, err, tc.name)
			}
		})
	}
}

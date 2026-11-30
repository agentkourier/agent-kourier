package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"

	"github.com/agentkourier/agent-kourier/addons/kit/auth"
)

// Fake agent tokens: obviously not real credentials.
const (
	agentTokenA     = "fake-team-a-token"
	agentTokenANext = "fake-team-a-next-token"
	agentTokenB     = "fake-team-b-token"
)

// The two agents the tests serve, and the callers their checks run them as.
var (
	agentA = EndpointSpec{Path: AgentsPath + "team-a/one", PublicURL: "http://kit.test/a2a/agents/team-a/one",
		Card: Card{Name: "team-a/one", Description: "team A's agent"}}
	agentB = EndpointSpec{Path: AgentsPath + "team-b/two", PublicURL: "http://kit.test/a2a/agents/team-b/two",
		Card: Card{Name: "team-b/two", Description: "team B's agent"}}
)

const (
	callerA = "claudemanagedagent:team-a/one"
	callerB = "claudemanagedagent:team-b/two"
)

// agents is scripted with agent endpoints (AgentEndpoints), as a backend that serves several agents is: MountAgents
// builds an endpoint for each of specs and mounts a dispatcher by path at AgentsPath, and add builds one more later
// with the build func MountAgents kept.
type agents struct {
	*scripted
	specs  []EndpointSpec
	prefix []string // the prefixes MountAgents mounts the dispatcher at; nil is AgentsPath alone

	mu    sync.Mutex
	eps   map[string]*AgentEndpoint // by Path
	build func(EndpointSpec) *AgentEndpoint
	mount func(string, http.Handler)
}

var _ AgentEndpoints = (*agents)(nil)

func (b *agents) MountAgents(mount func(prefix string, h http.Handler), build func(EndpointSpec) *AgentEndpoint) {
	b.mu.Lock()
	b.eps, b.build, b.mount = map[string]*AgentEndpoint{}, build, mount
	for _, spec := range b.specs {
		b.eps[spec.Path] = build(spec)
	}
	b.mu.Unlock()
	prefixes := b.prefix
	if prefixes == nil {
		prefixes = []string{AgentsPath}
	}
	for _, p := range prefixes {
		mount(p, http.HandlerFunc(b.dispatch))
	}
}

func (b *agents) dispatch(w http.ResponseWriter, r *http.Request) {
	ep := b.endpoint(strings.TrimSuffix(r.URL.Path, CardPath))
	if ep == nil {
		http.NotFound(w, r)
		return
	}
	ep.ServeHTTP(w, r)
}

func (b *agents) endpoint(path string) *AgentEndpoint {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.eps[path]
}

func (b *agents) add(spec EndpointSpec) *AgentEndpoint {
	b.mu.Lock()
	defer b.mu.Unlock()
	ep := b.build(spec)
	b.eps[spec.Path] = ep
	return ep
}

// verifierOf accepts tokens, read in Authorization, as caller.
func verifierOf(t *testing.T, caller string, tokens ...string) auth.DigestVerifier {
	t.Helper()
	var ds []auth.Digest
	for _, token := range tokens {
		sum := sha256.Sum256([]byte(token))
		d, err := auth.ParseDigest(auth.DigestPrefix + hex.EncodeToString(sum[:]))
		if err != nil {
			t.Fatal(err)
		}
		ds = append(ds, d)
	}
	return auth.DigestVerifier{Header: "Authorization", Set: auth.NewDigests(ds...), Caller: caller}
}

// agentClient is a client of the JSON-RPC endpoint at url, with token as its bearer.
func agentClient(t *testing.T, url, token string) *a2aclient.Client {
	t.Helper()
	card := &a2a.AgentCard{Name: "test", Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: true},
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(url, a2a.TransportProtocolJSONRPC)}}
	c, err := a2aclient.NewFromCard(t.Context(), card, a2aclient.WithDefaultsDisabled(),
		a2aclient.WithJSONRPCTransport(&http.Client{Transport: bearer{token}}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// call is what a request of method to url answers, with token as its bearer unless it is empty, and its body.
func call(t *testing.T, method, url, token string) (int, []byte) {
	t.Helper()
	body := ""
	if method == http.MethodPost {
		body = `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"no-such-task"}}`
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := probeClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, got
}

func stateOf(ev a2a.Event) a2a.TaskState {
	switch v := ev.(type) {
	case *a2a.Task:
		return v.Status.State
	case *a2a.TaskStatusUpdateEvent:
		return v.Status.State
	}
	return ""
}

// Two agents' endpoints under AgentsPath each refuse the other's token, and the legacy endpoint's, with 401; each
// sees only its own tasks, even of the same message and context IDs; and neither is the legacy endpoint's caller. An
// endpoint built after Run has begun serving serves as one built in MountAgents does.
func TestAgentEndpointsKeepTheirCallersApart(t *testing.T) {
	st := newFakeStore()
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}
	r := startRun(t, testAddon(st, b), nil, Options{})
	b.endpoint(agentA.Path).SetVerifier(verifierOf(t, callerA, agentTokenA))
	b.add(agentB).SetVerifier(verifierOf(t, callerB, agentTokenB))

	for _, tc := range []struct {
		name, path, token string
		want              int
	}{
		{"A's token at A", agentA.Path, agentTokenA, http.StatusOK},
		{"B's token at B", agentB.Path, agentTokenB, http.StatusOK},
		{"B's token at A", agentA.Path, agentTokenB, http.StatusUnauthorized},
		{"A's token at B", agentB.Path, agentTokenA, http.StatusUnauthorized},
		{"the legacy token at A", agentA.Path, fakeToken, http.StatusUnauthorized},
		{"no token at A", agentA.Path, "", http.StatusUnauthorized},
		{"A's token at the legacy endpoint", A2APath, agentTokenA, http.StatusUnauthorized},
		{"the legacy token at the legacy endpoint", A2APath, fakeToken, http.StatusOK},
		{"an agent nobody serves", AgentsPath + "team-c/three", agentTokenA, http.StatusNotFound},
		{"a path under A's", agentA.Path + "/more", agentTokenA, http.StatusNotFound},
	} {
		if got, _ := call(t, http.MethodPost, r.base+tc.path, tc.token); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}

	a := agentClient(t, r.base+agentA.Path, agentTokenA)
	got, err := send(t, a, message("m1", "done", "c1", ""))
	if err != nil || got.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("A's turn = %+v, %v", got, err)
	}
	if _, err := st.Get(asCaller(t.Context(), callerA), got.ID); err != nil {
		t.Fatalf("A's task is not A's caller's: %v", err)
	}
	for name, c := range map[string]*a2aclient.Client{
		"B": agentClient(t, r.base+agentB.Path, agentTokenB), "the legacy endpoint": clientOf(t, r.base, fakeToken),
	} {
		if _, err := c.GetTask(t.Context(), &a2a.GetTaskRequest{ID: got.ID}); !errors.Is(err, a2a.ErrTaskNotFound) {
			t.Errorf("%s's GetTask of A's task = %v, want task not found", name, err)
		}
	}
	// The same message and context IDs at B start B's own turn: they are no resend of A's.
	other, err := send(t, agentClient(t, r.base+agentB.Path, agentTokenB), message("m1", "done", "c1", ""))
	if err != nil || other.ID == got.ID || other.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("B's turn of A's IDs = %+v, %v; want a task of its own", other, err)
	}
	if n := b.turnCount(); n != 2 {
		t.Fatalf("the backend ran %d turns, want 2", n)
	}
}

// Each agent's card is its own, at its path plus CardPath, behind its own check: its name and description, its public
// URL and the add-on's version. The legacy card stays the add-on's. Each refusal counts under the kit's reasons.
func TestAnAgentsCardIsItsOwnBehindItsCheck(t *testing.T) {
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA, agentB}}
	r := startRun(t, testAddon(newFakeStore(), b), nil, Options{})
	b.endpoint(agentA.Path).SetVerifier(verifierOf(t, callerA, agentTokenA))
	b.endpoint(agentB.Path).SetVerifier(verifierOf(t, callerB, agentTokenB))

	for _, token := range []string{"", agentTokenB, fakeToken} {
		if got, _ := call(t, http.MethodGet, r.base+agentA.Path+CardPath, token); got != http.StatusUnauthorized {
			t.Errorf("A's card with %q = %d, want 401", token, got)
		}
	}
	wantMetric(t, r.tel, `agentkourier_kit_auth_refused_total{reason="missing"}`, "1")
	wantMetric(t, r.tel, `agentkourier_kit_auth_refused_total{reason="invalid"}`, "2")

	for _, tc := range []struct {
		path, token, name, description, url string
	}{
		{agentA.Path, agentTokenA, "team-a/one", "team A's agent", agentA.PublicURL},
		{agentB.Path, agentTokenB, "team-b/two", "team B's agent", agentB.PublicURL},
		{A2APath, fakeToken, "kit-test", "the runtime's test add-on", "http://kit.test/a2a"},
	} {
		status, body := call(t, http.MethodGet, r.base+tc.path+CardPath, tc.token)
		var card a2a.AgentCard
		if err := json.Unmarshal(body, &card); status != http.StatusOK || err != nil {
			t.Fatalf("the card at %s = %d %s, %v", tc.path, status, body, err)
		}
		if card.Name != tc.name || card.Description != tc.description || card.Version != "1.2.3-test" ||
			len(card.SupportedInterfaces) != 1 || card.SupportedInterfaces[0].URL != tc.url || !card.Capabilities.Streaming {
			t.Errorf("the card at %s = %+v", tc.path, card)
		}
	}
}

// A new verifier applies to the next request alone: a stream that the old one let in goes on, and the execution it
// follows can still be resubscribed to and canceled through the same endpoint with the new token.
func TestAnAgentsNewVerifierKeepsItsRunningTurn(t *testing.T) {
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}
	r := startRun(t, testAddon(newFakeStore(), b), nil, Options{})
	ep := b.endpoint(agentA.Path)
	ep.SetVerifier(verifierOf(t, callerA, agentTokenA))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ids := make(chan a2a.TaskID, 1)
	streamed := make(chan a2a.TaskState, 1)
	old := agentClient(t, r.base+agentA.Path, agentTokenA)
	go func() {
		var last a2a.TaskState
		for ev, err := range old.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: message("m1", "hold", "c1", "")}) {
			if err != nil {
				break
			}
			if id := taskOf(ev); id != "" {
				select {
				case ids <- id:
				default:
				}
			}
			if s := stateOf(ev); s != "" {
				last = s
			}
		}
		streamed <- last
	}()
	id := <-ids

	// The old token out, a new one in, for the same caller.
	ep.SetVerifier(verifierOf(t, callerA, agentTokenANext))
	if got, _ := call(t, http.MethodPost, r.base+agentA.Path, agentTokenA); got != http.StatusUnauthorized {
		t.Fatalf("the old token after the swap = %d, want 401", got)
	}
	next := agentClient(t, r.base+agentA.Path, agentTokenANext)
	subscribed := make(chan struct{})
	followed := make(chan a2a.TaskState, 1)
	go func() {
		var last a2a.TaskState
		first := true
		for ev, err := range next.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: id}) {
			if err != nil {
				break
			}
			if first {
				first = false
				close(subscribed)
			}
			if s := stateOf(ev); s != "" {
				last = s
			}
		}
		if first {
			close(subscribed)
		}
		followed <- last
	}()
	<-subscribed
	if got, err := next.CancelTask(ctx, &a2a.CancelTaskRequest{ID: id}); err != nil || got.Status.State != a2a.TaskStateCanceled {
		t.Fatalf("CancelTask with the new token = %+v, %v", got, err)
	}
	for name, ch := range map[string]chan a2a.TaskState{"the stream the old token began": streamed, "the resubscription": followed} {
		select {
		case got := <-ch:
			if got != a2a.TaskStateCanceled {
				t.Errorf("%s ended on %q, want canceled", name, got)
			}
		case <-ctx.Done():
			t.Fatalf("%s did not end", name)
		}
	}
}

// AUTH_DISABLED turns the legacy endpoint's check off, never an agent's: an agent without a verifier refuses every
// request, and one with a verifier refuses any token that it does not accept.
func TestAuthDisabledDoesNotOpenAgentPaths(t *testing.T) {
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}
	r := startRun(t, testAddon(newFakeStore(), b), map[string]string{"AUTH_DISABLED": "true", "AUTH_TOKEN_FILE": ""}, Options{})
	if got, _ := call(t, http.MethodPost, r.base+A2APath, ""); got != http.StatusOK {
		t.Fatalf("the legacy endpoint with no token = %d, want 200: the check is off", got)
	}
	for _, token := range []string{"", agentTokenA, fakeToken} {
		for _, path := range []string{agentA.Path, agentA.Path + CardPath} {
			if got, _ := call(t, http.MethodPost, r.base+path, token); got != http.StatusUnauthorized {
				t.Errorf("%s with %q and no verifier = %d, want 401", path, token, got)
			}
		}
	}
	b.endpoint(agentA.Path).SetVerifier(verifierOf(t, callerA, agentTokenA))
	for token, want := range map[string]int{"": http.StatusUnauthorized, agentTokenB: http.StatusUnauthorized, agentTokenA: http.StatusOK} {
		if got, _ := call(t, http.MethodPost, r.base+agentA.Path, token); got != want {
			t.Errorf("A with %q = %d, want %d", token, got, want)
		}
	}
	// A nil verifier refuses everything again.
	b.endpoint(agentA.Path).SetVerifier(nil)
	if got, _ := call(t, http.MethodPost, r.base+agentA.Path, agentTokenA); got != http.StatusUnauthorized {
		t.Errorf("A with its token and a nil verifier = %d, want 401", got)
	}
}

// A backend that mounts a prefix outside AgentsPath, one that is no subtree, one with a wildcard, or one twice, stops
// Run before it listens.
func TestRunRefusesAnAgentMountOutsideTheAgentsPath(t *testing.T) {
	for name, prefixes := range map[string][]string{
		"the A2A path":        {A2APath + "/"},
		"beside the agents":   {A2APath + "/agentsx/"},
		"no subtree":          {AgentsPath + "team-a/one"},
		"elsewhere":           {"/other/"},
		"a wildcard":          {AgentsPath + "{ns}/"},
		"a method":            {"POST " + AgentsPath},
		"twice":               {AgentsPath, AgentsPath},
		"one good, one wrong": {AgentsPath + "team-a/", "/metrics/"},
	} {
		t.Run(name, func(t *testing.T) {
			b := &agents{scripted: &scripted{}, prefix: prefixes}
			a := testAddon(newFakeStore(), b)
			env := map[string]string{"LISTEN_ADDR": "127.0.0.1:0", "PUBLIC_URL": "http://kit.test/a2a", "AUTH_TOKEN_FILE": tokenFile(t),
				"SQLITE_PATH": "/unused/by/the/fake.db"}
			cfg, own, err := Parse(a, func(k string) string { return env[k] })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			var listened atomic.Bool
			err = Run(ctx, a, cfg, own, Options{Log: slog.New(slog.DiscardHandler), Listening: func(net.Addr) { listened.Store(true) }})
			if err == nil || !strings.Contains(err.Error(), AgentsPath) || listened.Load() {
				t.Fatalf("Run = %v (listened %v), want a refusal naming %s before it listens", err, listened.Load(), AgentsPath)
			}
		})
	}
}

// mount works only while MountAgents runs: a later call mounts nothing, and is logged.
func TestALateAgentMountMountsNothing(t *testing.T) {
	var logs syncBuffer
	b := &agents{scripted: &scripted{}, prefix: []string{AgentsPath + "team-a/"}}
	r := startRun(t, testAddon(newFakeStore(), b), nil, Options{Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	b.mu.Lock()
	mount := b.mount
	b.mu.Unlock()
	mount(AgentsPath+"team-b/", http.HandlerFunc(b.dispatch))
	b.add(agentB).SetVerifier(verifierOf(t, callerB, agentTokenB))
	if got, _ := call(t, http.MethodPost, r.base+agentB.Path, agentTokenB); got != http.StatusNotFound {
		t.Fatalf("an agent under a late mount = %d, want 404", got)
	}
	if !strings.Contains(logs.String(), `"msg":"mounted no agent endpoint: mount works only while MountAgents runs"`) {
		t.Fatalf("the log = %s", logs.String())
	}
}

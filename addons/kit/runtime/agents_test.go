package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2asrv"

	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/settings"
)

// Fake agent tokens: obviously not real credentials.
const (
	agentTokenA     = "fake-team-a-token"
	agentTokenANext = "fake-team-a-next-token"
	agentTokenB     = "fake-team-b-token"
)

// The two agents the tests serve, with the callers their requests run as.
var (
	agentA = EndpointSpec{Path: AgentsPath + "team-a/one", PublicURL: "http://kit.test/a2a/agents/team-a/one",
		Card: Card{Name: "team-a/one", Description: "team A's agent"}, Caller: "claudemanagedagent:team-a/one"}
	agentB = EndpointSpec{Path: AgentsPath + "team-b/two", PublicURL: "http://kit.test/a2a/agents/team-b/two",
		Card: Card{Name: "team-b/two", Description: "team B's agent"}, Caller: "claudemanagedagent:team-b/two"}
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
	errs  []error                   // what build refused in MountAgents
	build func(EndpointSpec) (*AgentEndpoint, error)
	mount func(string, http.Handler)
}

var _ AgentEndpoints = (*agents)(nil)

func (b *agents) MountAgents(mount func(prefix string, h http.Handler), build func(EndpointSpec) (*AgentEndpoint, error)) {
	b.mu.Lock()
	b.eps, b.build, b.mount = map[string]*AgentEndpoint{}, build, mount
	for _, spec := range b.specs {
		ep, err := build(spec)
		if err != nil {
			b.errs = append(b.errs, err)
			continue
		}
		b.eps[spec.Path] = ep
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
		ep = b.endpoint(r.URL.Path[:strings.LastIndex(r.URL.Path, "/")]) // a path under an endpoint's is the endpoint's to answer
	}
	if ep == nil {
		http.NotFound(w, r)
		return
	}
	ep.ServeHTTP(w, r)
}

// endpoint is the endpoint of path, or nil.
func (b *agents) endpoint(path string) *AgentEndpoint {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.eps[path]
}

// add builds the endpoint of spec and routes its path to it.
func (b *agents) add(spec EndpointSpec) (*AgentEndpoint, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ep, err := b.build(spec)
	if err != nil {
		return nil, err
	}
	b.eps[spec.Path] = ep
	return ep, nil
}

func (b *agents) mustAdd(t *testing.T, spec EndpointSpec) *AgentEndpoint {
	t.Helper()
	ep, err := b.add(spec)
	if err != nil {
		t.Fatalf("build %s: %v", spec.Path, err)
	}
	return ep
}

// started runs b as startRun does, and fails the test if build refused one of b's specs.
func (b *agents) started(t *testing.T, st *fakeStore, env map[string]string, opts Options) *running {
	t.Helper()
	r := startRun(t, testAddon(st, b), env, opts)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.errs) > 0 {
		t.Fatalf("build refused: %v", b.errs)
	}
	return r
}

// digestsOf is the set of tokens' digests.
func digestsOf(t *testing.T, tokens ...string) auth.Digests {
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
	return auth.NewDigests(ds...)
}

// taskID is the first task ID ids gets, failing the test if none comes before ctx ends.
func taskID(ctx context.Context, t *testing.T, ids <-chan a2a.TaskID) a2a.TaskID {
	t.Helper()
	select {
	case id := <-ids:
		return id
	case <-ctx.Done():
		t.Fatal("the turn's first event did not come")
		return ""
	}
}

// hold starts a turn that runs until it is canceled through c, and returns its task's ID and a channel that gets the
// last state its stream yielded once the stream ends.
func hold(ctx context.Context, t *testing.T, c *a2aclient.Client, messageID, contextID string) (a2a.TaskID, <-chan a2a.TaskState) {
	t.Helper()
	ids := make(chan a2a.TaskID, 1)
	streamed := make(chan a2a.TaskState, 1)
	go func() {
		var last a2a.TaskState
		for ev, err := range c.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: message(messageID, "hold", contextID, "")}) {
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
	return taskID(ctx, t, ids), streamed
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
// sees only its own tasks, even of the same message and context IDs; and neither the other agent nor the legacy
// endpoint can read, follow, list or cancel a running turn of A's. An endpoint built after Run has begun serving
// serves as one built in MountAgents does.
func TestAgentEndpointsKeepTheirCallersApart(t *testing.T) {
	st := newFakeStore()
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}
	r := b.started(t, st, nil, Options{})
	b.endpoint(agentA.Path).SetDigests(digestsOf(t, agentTokenA))
	b.mustAdd(t, agentB).SetDigests(digestsOf(t, agentTokenB))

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
	if _, err := st.Get(asCaller(t.Context(), agentA.Caller), got.ID); err != nil {
		t.Fatalf("A's task is not A's caller's: %v", err)
	}
	others := map[string]*a2aclient.Client{
		"B": agentClient(t, r.base+agentB.Path, agentTokenB), "the legacy endpoint": clientOf(t, r.base, fakeToken),
	}
	for name, c := range others {
		if _, err := c.GetTask(t.Context(), &a2a.GetTaskRequest{ID: got.ID}); !errors.Is(err, a2a.ErrTaskNotFound) {
			t.Errorf("%s's GetTask of A's task = %v, want task not found", name, err)
		}
	}
	// The same message and context IDs at B start B's own turn: they are no resend of A's.
	other, err := send(t, others["B"], message("m1", "done", "c1", ""))
	if err != nil || other.ID == got.ID || other.Status.State != a2a.TaskStateCompleted {
		t.Fatalf("B's turn of A's IDs = %+v, %v; want a task of its own", other, err)
	}
	if n := b.turnCount(); n != 2 {
		t.Fatalf("the backend ran %d turns, want 2", n)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	running, streamed := hold(ctx, t, a, "m2", "c2")
	for name, c := range others {
		if _, err := c.GetTask(ctx, &a2a.GetTaskRequest{ID: running}); !errors.Is(err, a2a.ErrTaskNotFound) {
			t.Errorf("%s's GetTask of A's running task = %v, want task not found", name, err)
		}
		if _, err := c.CancelTask(ctx, &a2a.CancelTaskRequest{ID: running}); !errors.Is(err, a2a.ErrTaskNotFound) {
			t.Errorf("%s's CancelTask of A's running task = %v, want task not found", name, err)
		}
		var followed error
		for _, err := range c.SubscribeToTask(ctx, &a2a.SubscribeToTaskRequest{ID: running}) {
			followed = err
			break
		}
		if !errors.Is(followed, a2a.ErrTaskNotFound) {
			t.Errorf("%s's SubscribeToTask of A's running task = %v, want task not found", name, followed)
		}
		listed, err := c.ListTasks(ctx, &a2a.ListTasksRequest{})
		if err != nil {
			t.Fatalf("%s's ListTasks: %v", name, err)
		}
		for _, task := range listed.Tasks {
			if task.ID == got.ID || task.ID == running {
				t.Errorf("%s's ListTasks lists A's task %s", name, task.ID)
			}
		}
	}
	if now, err := a.GetTask(ctx, &a2a.GetTaskRequest{ID: running}); err != nil || now.Status.State.Terminal() {
		t.Fatalf("A's running task after the others tried it = %+v, %v; want it running", now, err)
	}
	if _, err := a.CancelTask(ctx, &a2a.CancelTaskRequest{ID: running}); err != nil {
		t.Fatalf("A's CancelTask: %v", err)
	}
	if got := <-streamed; got != a2a.TaskStateCanceled {
		t.Fatalf("A's stream ended on %q, want canceled", got)
	}
}

// An agent endpoint never runs as the legacy endpoint's caller: build refuses a spec with no caller, with auth.Caller,
// or with the caller of an endpoint not yet closed, and a token of AUTH_TOKEN_FILE whose digest an agent lists runs as
// that agent, not as auth.Caller. A closed endpoint answers 404 and frees its caller for a new endpoint.
func TestAnAgentEndpointRunsAsItsOwnCallerAlone(t *testing.T) {
	st := newFakeStore()
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}
	r := b.started(t, st, nil, Options{})
	for name, caller := range map[string]string{"no caller": "", "the legacy caller": auth.Caller, "A's caller, live": agentA.Caller} {
		spec := agentB
		spec.Caller = caller
		if _, err := b.add(spec); err == nil {
			t.Errorf("build with %s accepted it", name)
		}
	}

	legacy := clientOf(t, r.base, fakeToken)
	theirs, err := send(t, legacy, message("m1", "done", "c1", ""))
	if err != nil {
		t.Fatal(err)
	}
	ep := b.endpoint(agentA.Path)
	ep.SetDigests(digestsOf(t, fakeToken))
	a := agentClient(t, r.base+agentA.Path, fakeToken)
	if _, err := a.GetTask(t.Context(), &a2a.GetTaskRequest{ID: theirs.ID}); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("the legacy caller's task through A = %v, want task not found", err)
	}
	mine, err := send(t, a, message("m2", "done", "c2", ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Get(asCaller(t.Context(), agentA.Caller), mine.ID); err != nil {
		t.Fatalf("the token file's token at A did not run as A's caller: %v", err)
	}
	if _, err := legacy.GetTask(t.Context(), &a2a.GetTaskRequest{ID: mine.ID}); !errors.Is(err, a2a.ErrTaskNotFound) {
		t.Fatalf("A's task through the legacy endpoint = %v, want task not found", err)
	}
	// An empty set refuses every token.
	ep.SetDigests(auth.Digests{})
	if got, _ := call(t, http.MethodPost, r.base+agentA.Path, fakeToken); got != http.StatusUnauthorized {
		t.Fatalf("A with empty digests = %d, want 401", got)
	}

	ep.Close()
	ep.Close() // twice is once
	for _, path := range []string{agentA.Path, agentA.Path + CardPath} {
		if got, _ := call(t, http.MethodPost, r.base+path, fakeToken); got != http.StatusNotFound {
			t.Errorf("%s once closed = %d, want 404", path, got)
		}
	}
	again := b.mustAdd(t, agentA)
	again.SetDigests(digestsOf(t, agentTokenA))
	if got, _ := call(t, http.MethodPost, r.base+agentA.Path, agentTokenA); got != http.StatusOK {
		t.Fatalf("A's new endpoint = %d, want 200", got)
	}
}

// The OIDC subject, the caller of the legacy endpoint under OIDC, is no agent's.
func TestAgentCallersRefuseTheLegacyCallers(t *testing.T) {
	callers := newAgentCallers(settings.Config{OIDCIssuer: "https://issuer.test", OIDCSubject: "system:serviceaccount:kourier:broker"})
	for _, caller := range []string{"", auth.Caller, "system:serviceaccount:kourier:broker"} {
		if _, err := callers.claim(caller); err == nil {
			t.Errorf("claim(%q) accepted it", caller)
		}
	}
	release, err := callers.claim(agentA.Caller)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callers.claim(agentA.Caller); err == nil {
		t.Fatal("a second claim of a live caller was accepted")
	}
	release()
	if _, err := callers.claim(agentA.Caller); err != nil {
		t.Fatalf("a claim after the release: %v", err)
	}
}

// Each agent's card is its own, at its path plus CardPath, behind its own check: its name and description, its public
// URL and the add-on's version. The legacy card stays the add-on's. Each refusal counts under the kit's reasons and is
// told to the agent's EndpointSpec.Refused. An endpoint answers 404 on any path but its own two.
func TestAnAgentsCardIsItsOwnBehindItsCheck(t *testing.T) {
	var mu sync.Mutex
	var refusedA []auth.Reason
	specA := agentA
	specA.Refused = func(reason auth.Reason) {
		mu.Lock()
		refusedA = append(refusedA, reason)
		mu.Unlock()
	}
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{specA, agentB}}
	r := b.started(t, newFakeStore(), nil, Options{})
	b.endpoint(agentA.Path).SetDigests(digestsOf(t, agentTokenA))
	b.endpoint(agentB.Path).SetDigests(digestsOf(t, agentTokenB))

	for _, token := range []string{"", agentTokenB, fakeToken} {
		if got, _ := call(t, http.MethodGet, r.base+agentA.Path+CardPath, token); got != http.StatusUnauthorized {
			t.Errorf("A's card with %q = %d, want 401", token, got)
		}
	}
	if got, _ := call(t, http.MethodGet, r.base+agentB.Path+CardPath, ""); got != http.StatusUnauthorized {
		t.Errorf("B's card with no token = %d, want 401", got)
	}
	wantMetric(t, r.tel, `agentkourier_kit_auth_refused_total{reason="missing"}`, "2")
	wantMetric(t, r.tel, `agentkourier_kit_auth_refused_total{reason="invalid"}`, "2")
	mu.Lock()
	if want := []auth.Reason{auth.ReasonMissing, auth.ReasonInvalid, auth.ReasonInvalid}; !slices.Equal(refusedA, want) {
		t.Errorf("A's Refused was told %v, want %v: its own refusals alone", refusedA, want)
	}
	mu.Unlock()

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

	ep := b.endpoint(agentA.Path)
	for path, want := range map[string]int{
		agentA.Path + "/more": http.StatusNotFound, agentB.Path: http.StatusNotFound, A2APath: http.StatusNotFound,
		agentA.Path + CardPath: http.StatusOK,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+agentTokenA)
		ep.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("A's endpoint at %s = %d, want %d", path, rec.Code, want)
		}
	}
}

// New digests apply to the next request alone: a stream that the old ones let in goes on, and the execution it
// follows can still be resubscribed to and canceled through the same endpoint with a token of the new set.
func TestAnAgentsNewDigestsKeepItsRunningTurn(t *testing.T) {
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}
	r := b.started(t, newFakeStore(), nil, Options{})
	ep := b.endpoint(agentA.Path)
	ep.SetDigests(digestsOf(t, agentTokenA))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	id, streamed := hold(ctx, t, agentClient(t, r.base+agentA.Path, agentTokenA), "m1", "c1")

	// The old token out, a new one in.
	ep.SetDigests(digestsOf(t, agentTokenANext))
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
	select {
	case <-subscribed:
	case <-ctx.Done():
		t.Fatal("the resubscription got no event")
	}
	if got, err := next.CancelTask(ctx, &a2a.CancelTaskRequest{ID: id}); err != nil || got.Status.State != a2a.TaskStateCanceled {
		t.Fatalf("CancelTask with the new token = %+v, %v", got, err)
	}
	for name, ch := range map[string]<-chan a2a.TaskState{"the stream the old token began": streamed, "the resubscription": followed} {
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

// AUTH_DISABLED turns the legacy endpoint's check off, never an agent's: an agent without digests refuses every
// request, and one with digests refuses any token they do not match.
func TestAuthDisabledDoesNotOpenAgentPaths(t *testing.T) {
	b := &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}
	r := b.started(t, newFakeStore(), map[string]string{"AUTH_DISABLED": "true", "AUTH_TOKEN_FILE": ""}, Options{})
	if got, _ := call(t, http.MethodPost, r.base+A2APath, ""); got != http.StatusOK {
		t.Fatalf("the legacy endpoint with no token = %d, want 200: the check is off", got)
	}
	for _, token := range []string{"", agentTokenA, fakeToken} {
		for _, path := range []string{agentA.Path, agentA.Path + CardPath} {
			if got, _ := call(t, http.MethodPost, r.base+path, token); got != http.StatusUnauthorized {
				t.Errorf("%s with %q and no digests = %d, want 401", path, token, got)
			}
		}
	}
	b.endpoint(agentA.Path).SetDigests(digestsOf(t, agentTokenA))
	for token, want := range map[string]int{"": http.StatusUnauthorized, agentTokenB: http.StatusUnauthorized, agentTokenA: http.StatusOK} {
		if got, _ := call(t, http.MethodPost, r.base+agentA.Path, token); got != want {
			t.Errorf("A with %q = %d, want %d", token, got, want)
		}
	}
	// An empty set refuses everything again.
	b.endpoint(agentA.Path).SetDigests(auth.Digests{})
	if got, _ := call(t, http.MethodPost, r.base+agentA.Path, agentTokenA); got != http.StatusUnauthorized {
		t.Errorf("A with its token and no digests = %d, want 401", got)
	}
}

// A backend that mounts a prefix outside AgentsPath, one that is no subtree, one with a wildcard or a space, or one twice, stops
// Run before it listens.
func TestRunRefusesAnAgentMountOutsideTheAgentsPath(t *testing.T) {
	for name, prefixes := range map[string][]string{
		"the A2A path":        {A2APath + "/"},
		"beside the agents":   {A2APath + "/agentsx/"},
		"no subtree":          {AgentsPath + "team-a/one"},
		"elsewhere":           {"/other/"},
		"a wildcard":          {AgentsPath + "{ns}/"},
		"a method":            {"POST " + AgentsPath},
		"a space":             {AgentsPath + "team a/"},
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
	r := b.started(t, newFakeStore(), nil, Options{Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	b.mu.Lock()
	mount := b.mount
	b.mu.Unlock()
	mount(AgentsPath+"team-b/", http.HandlerFunc(b.dispatch))
	b.mustAdd(t, agentB).SetDigests(digestsOf(t, agentTokenB))
	if got, _ := call(t, http.MethodPost, r.base+agentB.Path, agentTokenB); got != http.StatusNotFound {
		t.Fatalf("an agent under a late mount = %d, want 404", got)
	}
	if !strings.Contains(logs.String(), `"msg":"mounted no agent endpoint: mount works only while MountAgents runs"`) {
		t.Fatalf("the log = %s", logs.String())
	}
}

// ending is agents whose turn of "await" runs until end is closed and then fails, as a backend that ends the turns of
// an agent it removes does; any other turn is scripted's.
type ending struct {
	*agents
	end chan struct{}
}

func (b ending) Execute(ctx context.Context, ec *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	if len(ec.Message.Parts) == 0 || ec.Message.Parts[0] == nil || ec.Message.Parts[0].Text() != "await" {
		return b.agents.Execute(ctx, ec)
	}
	return func(yield func(a2a.Event, error) bool) {
		if !yield(a2a.NewSubmittedTask(ec, ec.Message), nil) || !yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateWorking, nil), nil) {
			return
		}
		select {
		case <-b.end:
			yield(a2a.NewStatusUpdateEvent(ec, a2a.TaskStateFailed, a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("removed"))), nil)
		case <-ctx.Done():
			yield(nil, ctx.Err())
		}
	}
}

// Close ends the endpoint for new requests alone: a stream it let in before stays open, and so does its turn, though
// no request, the same caller's included, reaches the endpoint any more; the turn ends when the backend ends it, and
// the stream with it.
func TestAClosedAgentEndpointKeepsTheTurnsItLetIn(t *testing.T) {
	b := ending{agents: &agents{scripted: &scripted{}, specs: []EndpointSpec{agentA}}, end: make(chan struct{})}
	r := startRun(t, testAddon(newFakeStore(), b), nil, Options{})
	ep := b.endpoint(agentA.Path)
	ep.SetDigests(digestsOf(t, agentTokenA))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	a := agentClient(t, r.base+agentA.Path, agentTokenA)
	ids := make(chan a2a.TaskID, 1)
	streamed := make(chan a2a.TaskState, 1)
	go func() {
		var last a2a.TaskState
		for ev, err := range a.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: message("m1", "await", "c1", "")}) {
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
	id := taskID(ctx, t, ids)

	ep.Close()
	if _, err := a.CancelTask(ctx, &a2a.CancelTaskRequest{ID: id}); err == nil {
		t.Fatal("the caller's cancel through the closed endpoint was accepted")
	}
	select {
	case got := <-streamed:
		t.Fatalf("the stream ended on %q at the close, want it open", got)
	case <-time.After(200 * time.Millisecond):
	}
	close(b.end)
	select {
	case got := <-streamed:
		if got != a2a.TaskStateFailed {
			t.Fatalf("the stream ended on %q, want the backend's failed", got)
		}
	case <-ctx.Done():
		t.Fatal("the stream did not end with its turn")
	}
}

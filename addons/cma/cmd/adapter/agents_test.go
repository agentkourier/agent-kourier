package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/agentkourier/agent-kourier/addons/cma/adapter"
	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
	"github.com/agentkourier/agent-kourier/addons/kit/store/pgtest"
)

// Fake caller tokens of two teams: obviously not real credentials.
const (
	tokenA     = "fake-team-a-caller-token-for-tests"
	tokenANext = "fake-team-a-next-caller-token-for-tests"
	tokenB     = "fake-team-b-caller-token-for-tests"
)

// teamsAllowlist lets team-a run agent_a1 in env_a, and team-b agent_b in env_b.
const teamsAllowlist = `{"team-a": {"agentIds": ["agent_a1"], "environmentIds": ["env_a"]},
	"team-b": {"agentIds": ["agent_b"], "environmentIds": ["env_b"]}}`

// testTimings are the managed agents' waits in these tests: short, so that each test takes a moment.
var testTimings = agents.Timings{SyncWait: 5 * time.Second, Retry: 50 * time.Millisecond, StatusGap: 50 * time.Millisecond,
	StatusTick: 10 * time.Millisecond, StatusTimeout: time.Second}

var (
	cmaGVR = schema.GroupVersionResource{Group: v1alpha1.Group, Version: v1alpha1.Version, Resource: v1alpha1.Resource}
	crdGVR = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
)

// digestOf is the digest a ClaudeManagedAgent lists for token.
func digestOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// t0 is the creation time of the oldest test object.
var t0 = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

// cmaObject is a ClaudeManagedAgent ns/name, made at created, on agent in environment, called by the tokens.
func cmaObject(ns, name string, created time.Time, agent, environment string, tokens ...string) *unstructured.Unstructured {
	digests := make([]any, len(tokens))
	for i, tok := range tokens {
		digests[i] = digestOf(tok)
	}
	spec := map[string]any{"agentId": agent, "environmentId": environment}
	if len(digests) > 0 {
		spec["callerTokenDigests"] = digests
	}
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": v1alpha1.APIVersion, "kind": v1alpha1.Kind, "spec": spec}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID(fmt.Sprintf("uid-%s-%s-%d", ns, name, created.UnixNano())))
	u.SetGeneration(1)
	u.SetCreationTimestamp(metav1.NewTime(created))
	return u
}

// ownerOf is the owner of the object ns/name that the cluster holds now: its namespace, name and uid.
func ownerOf(c *fakeCluster, ns, name string) string {
	obj, err := c.dyn.Tracker().Get(cmaGVR, ns, name)
	if err != nil {
		return ""
	}
	return adapter.ManagedOwner(ns, name, string(obj.(*unstructured.Unstructured).GetUID()))
}

// statusApply is one apply of a status that the fake API server took.
type statusApply struct {
	key     string
	options metav1.PatchOptions
	status  map[string]any
}

// installUID is the uid of the fake cluster's ClaudeManagedAgent CRD: the install's ID.
const installUID = "uid-crd-of-the-test-cluster"

// fakeCluster is a Kubernetes API server with the ClaudeManagedAgent CRD, and no other until a test installs the
// provider's (installProvider), as client-go's dynamic fake serves it, that takes a server-side apply of a status as the
// API server does for the fields the writer owns: it replaces them.
type fakeCluster struct {
	dyn *dynamicfake.FakeDynamicClient

	mu      sync.Mutex
	applies []statusApply
	listErr error // what each list of ClaudeManagedAgents fails with, when set
	calls   atomic.Int32
}

func newFakeCluster(t *testing.T, objs ...*unstructured.Unstructured) *fakeCluster {
	t.Helper()
	crd := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition"}}
	crd.SetName(v1alpha1.CRDName)
	crd.SetUID(installUID)
	all := []k8sruntime.Object{crd}
	for _, o := range objs {
		all = append(all, o)
	}
	c := &fakeCluster{dyn: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(k8sruntime.NewScheme(),
		map[schema.GroupVersionResource]string{cmaGVR: v1alpha1.Kind + "List", crdGVR: "CustomResourceDefinitionList",
			providerAgentGVR: "AgentList", providerAgentGVR.GroupVersion().WithResource("environments"): "EnvironmentList"}, all...)}
	c.dyn.PrependReactor("list", v1alpha1.Resource, func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.listErr != nil, nil, c.listErr
	})
	c.dyn.PrependReactor("patch", v1alpha1.Resource, func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		pa := a.(k8stesting.PatchActionImpl)
		if pa.GetPatchType() != types.ApplyPatchType || pa.GetSubresource() != "status" {
			return false, nil, nil
		}
		var body map[string]any
		if err := json.Unmarshal(pa.GetPatch(), &body); err != nil {
			return true, nil, err
		}
		obj, err := c.dyn.Tracker().Get(cmaGVR, pa.GetNamespace(), pa.GetName())
		if err != nil {
			return true, nil, err
		}
		u := obj.(*unstructured.Unstructured).DeepCopy()
		status, _ := body["status"].(map[string]any)
		u.Object["status"] = status
		c.mu.Lock()
		c.applies = append(c.applies, statusApply{key: pa.GetNamespace() + "/" + pa.GetName(), options: pa.PatchOptions, status: status})
		c.mu.Unlock()
		return true, u, c.dyn.Tracker().Update(cmaGVR, u, pa.GetNamespace())
	})
	return c
}

// kubernetes is the client the adapter makes, counted.
func (c *fakeCluster) kubernetes() (dynamic.Interface, error) {
	c.calls.Add(1)
	return c.dyn, nil
}

func (c *fakeCluster) failLists(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listErr = err
}

func (c *fakeCluster) create(t *testing.T, obj *unstructured.Unstructured) {
	t.Helper()
	if err := c.dyn.Tracker().Create(cmaGVR, obj, obj.GetNamespace()); err != nil {
		t.Fatal(err)
	}
}

// edit changes the spec of ns/name with change, and its generation, as the API server does.
func (c *fakeCluster) edit(t *testing.T, ns, name string, change func(spec map[string]any)) {
	t.Helper()
	obj, err := c.dyn.Tracker().Get(cmaGVR, ns, name)
	if err != nil {
		t.Fatal(err)
	}
	u := obj.(*unstructured.Unstructured).DeepCopy()
	change(u.Object["spec"].(map[string]any))
	u.SetGeneration(u.GetGeneration() + 1)
	if err := c.dyn.Tracker().Update(cmaGVR, u, ns); err != nil {
		t.Fatal(err)
	}
}

func (c *fakeCluster) delete(t *testing.T, ns, name string) {
	t.Helper()
	if err := c.dyn.Tracker().Delete(cmaGVR, ns, name); err != nil {
		t.Fatal(err)
	}
}

// status is what the object ns/name holds in status, or nil.
func (c *fakeCluster) status(ns, name string) map[string]any {
	obj, err := c.dyn.Tracker().Get(cmaGVR, ns, name)
	if err != nil {
		return nil
	}
	s, _ := obj.(*unstructured.Unstructured).Object["status"].(map[string]any)
	return s
}

// condition is the condition of type typ that ns/name's status holds, or nil.
func (c *fakeCluster) condition(ns, name, typ string) map[string]any {
	items, _ := c.status(ns, name)["conditions"].([]any)
	for _, item := range items {
		if m, ok := item.(map[string]any); ok && m["type"] == typ {
			return m
		}
	}
	return nil
}

// appliesTo counts the applies of key's status.
func (c *fakeCluster) appliesTo(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, a := range c.applies {
		if a.key == key {
			n++
		}
	}
	return n
}

func (c *fakeCluster) allApplies() []statusApply {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]statusApply(nil), c.applies...)
}

// waitCondition waits until ns/name's condition typ has status and reason.
func (c *fakeCluster) waitCondition(t *testing.T, ns, name, typ, status, reason string) map[string]any {
	t.Helper()
	var got map[string]any
	eventually(t, fmt.Sprintf("%s/%s %s=%s %s", ns, name, typ, status, reason), func() bool {
		got = c.condition(ns, name, typ)
		return got != nil && got["status"] == status && got["reason"] == reason
	})
	return got
}

// eventually polls cond until it holds, failing the test after 15 seconds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// managed is an adapter that serves ClaudeManagedAgents, on a fake CMA and a fake cluster.
type managed struct {
	base    string
	cma     *fakecma.Server
	cluster *fakeCluster
	log     *logSink
}

// newCMA serves a fake Managed Agents API for the SDK, until the test ends.
func newCMA(t *testing.T) *fakecma.Server {
	t.Helper()
	return newCMABehind(t, nil)
}

// newCMABehind serves a fake Managed Agents API for the SDK behind front, which answers a request itself when it
// returns true; nil answers none.
func newCMABehind(t *testing.T, front func(w http.ResponseWriter, r *http.Request) bool) *fakecma.Server {
	t.Helper()
	fake := fakecma.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if front == nil || !front(w, r) {
			fake.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(fake.Close) // first: it ends the streams the server waits for
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "fake-api-key-for-tests")
	return fake
}

// writeFile writes content to a file of its own and returns its path.
func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// managedEnv are the settings of an adapter that serves the ClaudeManagedAgents the allowlist allows, alone, on SQLite.
func managedEnv(t *testing.T, allowlist string) map[string]string {
	t.Helper()
	return map[string]string{"CMA_ALLOWLIST_FILE": writeFile(t, "allowlist.json", allowlist), "LISTEN_ADDR": freeAddr(t),
		"SQLITE_PATH": filepath.Join(t.TempDir(), "cma.db")}
}

// runManaged runs the adapter as main does, with the settings in env and the fake cluster's client, until the test
// ends, and returns once it is ready.
func runManaged(t *testing.T, env map[string]string, cma *fakecma.Server, cluster *fakeCluster) *managed {
	t.Helper()
	m := &managed{base: "http://" + env["LISTEN_ADDR"], cma: cma, cluster: cluster, log: &logSink{}}
	startManaged(t, env, cluster, m.log)
	newProber().waitFor(t, m.base+"/readyz", http.StatusOK)
	return m
}

// startManaged runs the adapter, and returns at once.
func startManaged(t *testing.T, env map[string]string, cluster *fakeCluster, log io.Writer) {
	t.Helper()
	startManagedWith(t, env, cluster, log, testTimings)
}

// startManagedWith runs the adapter with the managed agents' timings, and returns at once.
func startManagedWith(t *testing.T, env map[string]string, cluster *fakeCluster, log io.Writer, timings agents.Timings) {
	t.Helper()
	getenv := func(k string) string { return env[k] }
	a := addon(getenv, adapter.API{NewBackend: newBackend, Kubernetes: cluster.kubernetes, NewWorkspace: newWorkspace, Timings: timings})
	cfg, own, err := runtime.Parse(a, getenv)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- runtime.Run(ctx, a, cfg, own, runtime.Options{Log: slog.New(slog.NewJSONHandler(log, nil)),
			Exit: func(code int) { t.Errorf("the adapter exited %d", code) }})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Run did not return after its context ended")
		}
	})
}

func (m *managed) url(key string) string { return m.base + runtime.AgentsPath + key }

// card is what a GET of key's card answers with token.
func (m *managed) card(t *testing.T, key, token string) (int, map[string]any) {
	t.Helper()
	header := http.Header{}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	code, _, body := get(t, m.url(key)+runtime.CardPath, header)
	var card map[string]any
	_ = json.Unmarshal([]byte(body), &card)
	return code, card
}

// client is an A2A client of key's endpoint, with token as its bearer.
func (m *managed) client(t *testing.T, key, token string) *a2aclient.Client {
	t.Helper()
	card := &a2a.AgentCard{Name: key, Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: true},
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(m.url(key), a2a.TransportProtocolJSONRPC)}}
	c, err := a2aclient.NewFromCard(t.Context(), card, a2aclient.WithDefaultsDisabled(),
		a2aclient.WithJSONRPCTransport(&http.Client{Transport: bearerTransport{token}}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// bearerTransport sets the bearer token of each request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// streamed is the last state of a turn's stream, once it ends, and its text.
type streamed struct {
	state a2a.TaskState
	text  string
	err   error
}

// send starts a turn of text in contextID through c, and returns a channel that gets how its stream ended.
func send(c *a2aclient.Client, contextID, text string) <-chan streamed {
	out := make(chan streamed, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(text))
		msg.ContextID = contextID
		var s streamed
		for ev, err := range c.SendStreamingMessage(ctx, &a2a.SendMessageRequest{Message: msg}) {
			if err != nil {
				s.err = err
				break
			}
			switch e := ev.(type) {
			case *a2a.TaskStatusUpdateEvent:
				s.state = e.Status.State
			case *a2a.Task:
				s.state = e.Status.State
			case *a2a.TaskArtifactUpdateEvent:
				for _, p := range e.Artifact.Parts {
					if txt, ok := p.Content.(a2a.Text); ok {
						s.text += string(txt)
					}
				}
			}
		}
		out <- s
	}()
	return out
}

// wait is how the turn of ch ended.
func wait(t *testing.T, ch <-chan streamed) streamed {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(20 * time.Second):
		t.Fatal("the turn did not end")
	}
	return streamed{}
}

// sessionOf is the fake's newest session of agent, waiting for one to be created.
func sessionOf(t *testing.T, cma *fakecma.Server, agent string) fakecma.Session {
	t.Helper()
	var found fakecma.Session
	eventually(t, "a session of "+agent, func() bool {
		for _, s := range cma.Sessions() {
			if s.AgentID == agent {
				found = s
			}
		}
		return found.ID != ""
	})
	return found
}

// metric is the value /metrics serves for series, or "".
func metric(t *testing.T, base, series string) string {
	t.Helper()
	_, _, body := get(t, base+"/metrics", nil)
	for line := range strings.Lines(body) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), series+" "); ok {
			return v
		}
	}
	return ""
}

// holdScript holds each turn of the agents in hold, which says "holding" and runs until a test publishes its end,
// and echoes every other turn.
func holdScript(hold ...string) fakecma.Script {
	return func(ctx context.Context, s fakecma.Session, in fakecma.Received) []fakecma.Event {
		for _, agent := range hold {
			if s.AgentID == agent && in.Type == fakecma.TypeUserMessage {
				return []fakecma.Event{fakecma.Running(), fakecma.Say("holding")}
			}
		}
		return fakecma.Echo(ctx, s, in)
	}
}

// An accepted ClaudeManagedAgent is served at its path, its card names it and its URL, and its status carries the
// URL, Accepted and Ready, each with the generation it describes, written by the add-on's field manager.
func TestAnAcceptedAgentIsServed(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)

	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	accepted := cluster.condition("team-a", "one", agents.ConditionAccepted)
	if accepted["status"] != "True" || accepted["observedGeneration"] != int64(1) && accepted["observedGeneration"] != float64(1) {
		t.Fatalf("Accepted = %v, want True for generation 1", accepted)
	}
	if got := cluster.status("team-a", "one")["url"]; got != m.url("team-a/one") {
		t.Fatalf("status.url = %v, want %s", got, m.url("team-a/one"))
	}
	for _, a := range cluster.allApplies() {
		if a.options.FieldManager != agents.FieldManager || a.options.Force == nil || !*a.options.Force {
			t.Fatalf("an apply with options %+v, want the field manager %s, forced", a.options, agents.FieldManager)
		}
	}
	code, card := m.card(t, "team-a/one", tokenA)
	if code != http.StatusOK || card["name"] != "team-a/one" || !strings.Contains(fmt.Sprint(card["supportedInterfaces"]), m.url("team-a/one")) {
		t.Fatalf("card = %d %v, want 200 naming the agent and its URL", code, card)
	}
	if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", "hello")); got.state != a2a.TaskStateCompleted || got.text != "echo: hello" {
		t.Fatalf("turn = %+v, want completed with the echo", got)
	}
	if s := sessionOf(t, cma, "agent_a1"); s.EnvironmentID != "env_a" || s.Metadata["a2a_owner"] != ownerOf(cluster, "team-a", "one") {
		t.Fatalf("session %+v, want one in env_a owned by the agent", s)
	}
	// The single agent is not served: /a2a has no caller check, and answers 404.
	if code, _ := newProber().post(m.base+runtime.A2APath, nil); code != http.StatusNotFound {
		t.Fatalf("/a2a = %d without the single agent, want 404", code)
	}
	if got := metric(t, m.base, `agentkourier_cma_agents{state="served"}`); got != "1" {
		t.Fatalf("agents served = %q, want 1", got)
	}
}

// An agent in a namespace the allowlist does not name is IDNotAllowed and its path answers 404; one whose spec is
// invalid is InvalidSpec; neither changes anything for the agent beside them.
func TestRefusedAgentsLeaveTheOthersServed(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t,
		cmaObject("team-z", "stranger", t0, "agent_a1", "env_a", tokenA),
		cmaObject("team-a", "broken", t0, "agent_a1", "env_a"), // no digest
		cmaObject("team-a", "one", t0.Add(time.Second), "agent_a1", "env_a", tokenA))
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)

	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	notAllowed := cluster.waitCondition(t, "team-z", "stranger", agents.ConditionAccepted, "False", agents.ReasonIDNotAllowed)
	invalid := cluster.waitCondition(t, "team-a", "broken", agents.ConditionAccepted, "False", agents.ReasonInvalidSpec)
	if !strings.Contains(fmt.Sprint(invalid["message"]), "spec.callerTokenDigests") || strings.Contains(fmt.Sprint(notAllowed["message"]), "agent_a1") {
		t.Fatalf("messages %q and %q, want the field named and no ID", invalid["message"], notAllowed["message"])
	}
	for _, key := range []string{"team-z/stranger", "team-a/broken"} {
		ns, name, _ := strings.Cut(key, "/")
		if ready := cluster.condition(ns, name, agents.ConditionReady); ready["reason"] != agents.ReasonNotAccepted {
			t.Fatalf("%s Ready = %v, want NotAccepted", key, ready)
		}
		if url, ok := cluster.status(ns, name)["url"]; ok {
			t.Fatalf("%s status.url = %v, want none", key, url)
		}
		if code, _ := m.card(t, key, tokenA); code != http.StatusNotFound {
			t.Fatalf("%s card = %d, want 404", key, code)
		}
	}
	if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", "hi")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("the accepted agent's turn = %+v, want completed", got)
	}
	for state, want := range map[string]string{"served": "1", "id_not_allowed": "1", "invalid_spec": "1", "pending": "0", "agent_limit_reached": "0"} {
		if got := metric(t, m.base, `agentkourier_cma_agents{state="`+state+`"}`); got != want {
			t.Errorf("agents %s = %q, want %s", state, got, want)
		}
	}
}

// Of 101 accepted agents the oldest 100 are served, and the newest is AgentLimitReached, its path 404.
func TestTheOldestAgentsAreServedUpToTheCap(t *testing.T) {
	cma := newCMA(t)
	var objs []*unstructured.Unstructured
	for i := range 101 {
		objs = append(objs, cmaObject("team-a", fmt.Sprintf("agent-%03d", i), t0.Add(time.Duration(i)*time.Second), "agent_a1", "env_a", tokenA))
	}
	cluster := newFakeCluster(t, objs...)
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)

	limited := cluster.waitCondition(t, "team-a", "agent-100", agents.ConditionAccepted, "False", agents.ReasonAgentLimitReached)
	if !strings.Contains(fmt.Sprint(limited["message"]), "at most 100 agents") {
		t.Fatalf("message %q, want the cap named", limited["message"])
	}
	for _, key := range []string{"agent-000", "agent-099"} {
		cluster.waitCondition(t, "team-a", key, agents.ConditionReady, "True", agents.ReasonServed)
		if code, _ := m.card(t, "team-a/"+key, tokenA); code != http.StatusOK {
			t.Fatalf("%s card = %d, want 200", key, code)
		}
	}
	if code, _ := m.card(t, "team-a/agent-100", tokenA); code != http.StatusNotFound {
		t.Fatalf("the newest agent's card = %d, want 404", code)
	}
}

// Team A's token at team B's path is refused with 401, and counted under team B's agent.
func TestAnotherTeamsTokenIsRefused(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA),
		cmaObject("team-b", "two", t0, "agent_b", "env_b", tokenB))
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-b", "two", agents.ConditionReady, "True", agents.ReasonServed)

	code, _ := newProber().post(m.url("team-b/two"), http.Header{"Authorization": {"Bearer " + tokenA}})
	if code != http.StatusUnauthorized {
		t.Fatalf("team A's token at team B's path = %d, want 401", code)
	}
	if got := metric(t, m.base, `agentkourier_cma_agent_auth_refused_total{agent="team-b/two",reason="invalid"}`); got != "1" {
		t.Fatalf("refusals counted for team B = %q, want 1", got)
	}
	if code, _ := m.card(t, "team-b/two", tokenB); code != http.StatusOK {
		t.Fatalf("team B's own token = %d, want 200", code)
	}
	if strings.Contains(m.log.String(), tokenA) || strings.Contains(m.log.String(), tokenB) {
		t.Fatal("the log shows a token")
	}
}

// An agent deleted while its turn runs: that turn fails, and the other agent's turn, running at the same time,
// completes.
func TestDeletingAnAgentFailsItsTurnAlone(t *testing.T) {
	cma := newCMA(t)
	release := make(chan struct{})
	cma.SetScript(func(ctx context.Context, s fakecma.Session, in fakecma.Received) []fakecma.Event {
		switch {
		case in.Type != fakecma.TypeUserMessage:
			return fakecma.Echo(ctx, s, in)
		case s.AgentID == "agent_a1":
			return []fakecma.Event{fakecma.Running(), fakecma.Say("holding")}
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return fakecma.Echo(ctx, s, in)
	})
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA),
		cmaObject("team-b", "two", t0, "agent_b", "env_b", tokenB))
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-b", "two", agents.ConditionReady, "True", agents.ReasonServed)

	turnA := send(m.client(t, "team-a/one", tokenA), "c1", "hold")
	turnB := send(m.client(t, "team-b/two", tokenB), "c1", "go on")
	sessionA, sessionB := sessionOf(t, cma, "agent_a1"), sessionOf(t, cma, "agent_b")
	eventually(t, "both turns to have sent their message", func() bool {
		return len(cma.Received(sessionA.ID)) > 0 && len(cma.Received(sessionB.ID)) > 0
	})
	cluster.delete(t, "team-a", "one")
	if got := wait(t, turnA); got.state != a2a.TaskStateFailed {
		t.Fatalf("the deleted agent's turn = %+v, want failed", got)
	}
	close(release)
	if got := wait(t, turnB); got.state != a2a.TaskStateCompleted || got.text != "echo: go on" {
		t.Fatalf("the other agent's turn = %+v, want completed", got)
	}
	eventually(t, "the deleted agent's session to be archived", func() bool {
		s, _ := cma.Session(sessionA.ID)
		return s.Archived
	})
	if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusNotFound {
		t.Fatalf("the deleted agent's card = %d, want 404", code)
	}
}

// A digest taken out of the spec refuses the next request with 401, while the turn already running goes on to its end.
func TestADigestRemovedRefusesTheNextRequest(t *testing.T) {
	cma := newCMA(t)
	cma.SetScript(holdScript("agent_a1"))
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)

	turn := send(m.client(t, "team-a/one", tokenA), "c1", "hold")
	session := sessionOf(t, cma, "agent_a1")
	eventually(t, "the turn to have sent its message", func() bool { return len(cma.Received(session.ID)) > 0 })
	cluster.edit(t, "team-a", "one", func(spec map[string]any) { spec["callerTokenDigests"] = []any{digestOf(tokenANext)} })
	eventually(t, "the old token to be refused", func() bool {
		code, _ := m.card(t, "team-a/one", tokenA)
		return code == http.StatusUnauthorized
	})
	if code, _ := m.card(t, "team-a/one", tokenANext); code != http.StatusOK {
		t.Fatalf("the new token = %d, want 200", code)
	}
	cma.Publish(session.ID, fakecma.Say(" and done"), fakecma.Idle("end_turn"))
	if got := wait(t, turn); got.state != a2a.TaskStateCompleted {
		t.Fatalf("the running turn = %+v, want it to go on to completed", got)
	}
	cluster.waitCondition(t, "team-a", "one", agents.ConditionAccepted, "True", agents.ReasonAccepted)
	eventually(t, "the status to describe generation 2", func() bool {
		g := cluster.condition("team-a", "one", agents.ConditionReady)["observedGeneration"]
		return g == int64(2) || g == float64(2)
	})
}

// An allowlist reload that no longer names a namespace removes its agents, as a delete does, and their series by
// agent are forgotten.
func TestAnAllowlistReloadRemovesAnAgent(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA),
		cmaObject("team-b", "two", t0, "agent_b", "env_b", tokenB))
	env := managedEnv(t, teamsAllowlist)
	m := runManaged(t, env, cma, cluster)
	cluster.waitCondition(t, "team-b", "two", agents.ConditionReady, "True", agents.ReasonServed)
	if got := wait(t, send(m.client(t, "team-b/two", tokenB), "c1", "hi")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("team B's turn = %+v, want completed", got)
	}
	session := sessionOf(t, cma, "agent_b")
	turns := `agentkourier_cma_agent_turns_total{agent="team-b/two",outcome="completed"}`
	if got := metric(t, m.base, turns); got != "1" {
		t.Fatalf("%s = %q, want 1", turns, got)
	}

	if err := os.WriteFile(env["CMA_ALLOWLIST_FILE"], []byte(`{"team-a": {"agentIds": ["agent_a1"], "environmentIds": ["env_a"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cluster.waitCondition(t, "team-b", "two", agents.ConditionAccepted, "False", agents.ReasonIDNotAllowed)
	if code, _ := m.card(t, "team-b/two", tokenB); code != http.StatusNotFound {
		t.Fatalf("team B's card = %d after the reload, want 404", code)
	}
	eventually(t, "team B's session to be archived", func() bool {
		s, _ := cma.Session(session.ID)
		return s.Archived
	})
	// The removed agent's series by agent are forgotten.
	for _, series := range []string{turns, `agentkourier_cma_agent_sessions_archived_total{agent="team-b/two",reason="removed"}`} {
		eventually(t, series+" to be forgotten", func() bool { return metric(t, m.base, series) == "" })
	}
	if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusOK {
		t.Fatalf("team A's card = %d, want 200", code)
	}
}

// An agent deleted and made again under its name is served again, as a new agent, from a clean start.
func TestAnAgentRemadeUnderItsNameIsServedAgain(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", "first")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("first turn = %+v", got)
	}
	first := sessionOf(t, cma, "agent_a1")

	cluster.delete(t, "team-a", "one")
	eventually(t, "the first agent's path to answer 404", func() bool {
		code, _ := m.card(t, "team-a/one", tokenA)
		return code == http.StatusNotFound
	})
	cluster.create(t, cmaObject("team-a", "one", t0.Add(time.Hour), "agent_a1", "env_a", tokenANext))
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if code, _ := m.card(t, "team-a/one", tokenANext); code != http.StatusOK {
		t.Fatalf("the new agent's card = %d, want 200", code)
	}
	if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusUnauthorized {
		t.Fatalf("the old agent's token = %d, want 401", code)
	}
	if got := wait(t, send(m.client(t, "team-a/one", tokenANext), "c1", "again")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("the new agent's turn = %+v, want completed", got)
	}
	if s := sessionOf(t, cma, "agent_a1"); s.ID == first.ID {
		t.Fatal("the new agent's turn ran in the old agent's session")
	}
	if s, _ := cma.Session(first.ID); !s.Archived {
		t.Fatal("the old agent's session is not archived")
	}
}

// The status of each object is written once for each change, and not again while nothing changes.
func TestOneStatusWritePerChange(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	settle := 10 * testTimings.StatusGap
	time.Sleep(settle)
	if n := cluster.appliesTo("team-a/one"); n != 1 {
		t.Fatalf("%d writes of the status at start, want 1", n)
	}
	cluster.edit(t, "team-a", "one", func(spec map[string]any) { spec["callerTokenDigests"] = []any{digestOf(tokenANext)} })
	eventually(t, "the second write", func() bool { return cluster.appliesTo("team-a/one") >= 2 })
	time.Sleep(settle)
	if n := cluster.appliesTo("team-a/one"); n != 2 {
		t.Fatalf("%d writes of the status after one change, want 2", n)
	}
}

// The CRD not installed, or the ClaudeManagedAgents denied to the add-on, stops the start with ExitFailure and a
// line that names the cause.
func TestAgentsUnreadableAtStartExit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		react func(*fakeCluster)
		want  string
	}{
		{"the CRD is not installed", func(c *fakeCluster) {
			c.dyn.PrependReactor("get", "customresourcedefinitions", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
				return true, nil, apierrors.NewNotFound(schema.GroupResource{Group: "apiextensions.k8s.io", Resource: "customresourcedefinitions"}, v1alpha1.CRDName)
			})
		}, "the ClaudeManagedAgent custom resource definition is not installed"},
		{"the list is forbidden", func(c *fakeCluster) {
			c.failLists(apierrors.NewForbidden(cmaGVR.GroupResource(), "", fmt.Errorf("RBAC: access denied")))
		}, "the API server denied the add-on access to ClaudeManagedAgents"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newCMA(t)
			cluster := newFakeCluster(t)
			tc.react(cluster)
			env := managedEnv(t, teamsAllowlist)
			getenv := func(k string) string { return env[k] }
			var errOut bytes.Buffer
			code := runtime.Command(addon(getenv, adapter.API{NewBackend: newBackend, Kubernetes: cluster.kubernetes, NewWorkspace: newWorkspace, Timings: testTimings}),
				nil, io.Discard, &errOut, getenv)
			if code != runtime.ExitFailure || !strings.Contains(errOut.String(), `"msg":"adapter stopped"`) || !strings.Contains(errOut.String(), tc.want) {
				t.Fatalf("exit %d, stderr %s; want %d and %q", code, errOut.String(), runtime.ExitFailure, tc.want)
			}
		})
	}
}

// seedSession records a context of owner whose session sessionID runs agent in environment, in the store at path
// and in the fake CMA, as an earlier run left it.
func seedSession(t *testing.T, path string, cma *fakecma.Server, owner, contextID, sessionID, agent, environment string) {
	t.Helper()
	st, err := store.OpenSQLite(t.Context(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.PutSession(t.Context(), store.Session{Owner: owner, ContextID: contextID, SessionID: sessionID, LastActive: time.Now()}); err != nil {
		t.Fatal(err)
	}
	meta := map[string]string{"a2a_context_id": contextID}
	if owner != auth.Caller { // the single agent's sessions carry no owner
		meta["a2a_owner"] = owner
	}
	cma.Seed(fakecma.Session{ID: sessionID, AgentID: agent, EnvironmentID: environment, Metadata: meta})
}

// The takeover waits for the informer's first sync before it restores, and then restores every agent at once: an agent
// read late keeps its session, and the session of an agent that no longer exists is let go of, which a restore that
// could not name every agent would leave.
func TestRestoreWaitsForTheSync(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	cluster.failLists(apierrors.NewServiceUnavailable("the API server is starting"))
	env := managedEnv(t, teamsAllowlist)
	owner := ownerOf(cluster, "team-a", "one")
	seedSession(t, env["SQLITE_PATH"], cma, owner, "c1", "sesn_kept", "agent_a1", "env_a")
	seedSession(t, env["SQLITE_PATH"], cma, adapter.ManagedOwner("team-a", "gone", "uid-gone"), "c1", "sesn_gone", "agent_a1", "env_a")
	time.AfterFunc(300*time.Millisecond, func() { cluster.failLists(nil) })

	m := runManaged(t, env, cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if s, _ := cma.Session("sesn_kept"); s.Archived {
		t.Fatal("the agent's session was archived: the restore did not wait for the sync")
	}
	if s, _ := cma.Session("sesn_gone"); !s.Archived {
		t.Fatal("the session of an agent that no longer exists was kept: the takeover did not restore every agent at once")
	}
	if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", "again")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("turn = %+v, want completed", got)
	}
	if got := cma.Received("sesn_kept"); len(got) == 0 {
		t.Fatal("the turn did not run in the restored session")
	}
}

// When the informer does not sync in time, the takeover restores the single agent alone and serves it, with its
// session; each ClaudeManagedAgent is restored once it is read, before its path is routed, and keeps its session.
func TestRestoreTimeoutServesTheSingleAgentAlone(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	cluster.failLists(apierrors.NewServiceUnavailable("the API server is starting"))
	env := managedEnv(t, teamsAllowlist)
	maps.Copy(env, map[string]string{"CMA_AGENT_ID": "agent_legacy", "CMA_ENVIRONMENT_ID": "env_legacy", "AUTH_DISABLED": "true"})
	owner := ownerOf(cluster, "team-a", "one")
	seedSession(t, env["SQLITE_PATH"], cma, owner, "c1", "sesn_kept", "agent_a1", "env_a")
	seedSession(t, env["SQLITE_PATH"], cma, auth.Caller, "c-legacy", "sesn_legacy", "agent_legacy", "env_legacy")

	getenv := func(k string) string { return env[k] }
	timings := testTimings
	timings.SyncWait = 200 * time.Millisecond
	a := addon(getenv, adapter.API{NewBackend: newBackend, Kubernetes: cluster.kubernetes, NewWorkspace: newWorkspace, Timings: timings})
	cfg, own, err := runtime.Parse(a, getenv)
	if err != nil {
		t.Fatal(err)
	}
	log := &logSink{}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() {
		served <- runtime.Run(ctx, a, cfg, own, runtime.Options{Log: slog.New(slog.NewJSONHandler(log, nil)),
			Exit: func(code int) { t.Errorf("the adapter exited %d", code) }})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	m := &managed{base: "http://" + env["LISTEN_ADDR"], cma: cma, cluster: cluster, log: log}
	newProber().waitFor(t, m.base+"/readyz", http.StatusOK)

	// The single agent is served, before any ClaudeManagedAgent is read, and keeps its session.
	legacy := agentClientAt(t, m.base+runtime.A2APath)
	if got := wait(t, send(legacy, "c-legacy", "hello")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("the single agent's turn = %+v, want completed", got)
	}
	if got := cma.Received("sesn_legacy"); len(got) == 0 {
		t.Fatal("the single agent's turn did not run in its restored session")
	}
	if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusNotFound {
		t.Fatalf("the unread agent's card = %d, want 404", code)
	}
	if s, _ := cma.Session("sesn_kept"); s.Archived {
		t.Fatal("the unread agent's session was archived by the restore of the single agent")
	}
	if !strings.Contains(log.String(), "did not sync in time") {
		t.Fatalf("no warning of the sync timeout:\n%s", log.String())
	}

	cluster.failLists(nil)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", "again")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("turn = %+v, want completed", got)
	}
	if got := cma.Received("sesn_kept"); len(got) == 0 {
		t.Fatal("the agent read late did not get its session back")
	}
}

// agentClientAt is an A2A client of the endpoint at url, with no token.
func agentClientAt(t *testing.T, url string) *a2aclient.Client {
	t.Helper()
	card := &a2a.AgentCard{Name: "legacy", Version: "1", Capabilities: a2a.AgentCapabilities{Streaming: true},
		SupportedInterfaces: []*a2a.AgentInterface{a2a.NewAgentInterface(url, a2a.TransportProtocolJSONRPC)}}
	c, err := a2aclient.NewFromCard(t.Context(), card, a2aclient.WithDefaultsDisabled(), a2aclient.WithJSONRPCTransport(http.DefaultClient))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A standby writes no status: only the leader does, while both read the same agents.
func TestAStandbyWritesNoStatus(t *testing.T) {
	cma := newCMA(t)
	dsn := pgtest.DSN(t)
	objs := func() []*unstructured.Unstructured {
		return []*unstructured.Unstructured{cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA)}
	}
	allowlist := writeFile(t, "allowlist.json", teamsAllowlist)
	replica := func(pod string) (map[string]string, *fakeCluster) {
		addr := freeAddr(t)
		return map[string]string{"CMA_ALLOWLIST_FILE": allowlist, "LISTEN_ADDR": addr, "STORE": "postgres", "POSTGRES_DSN": dsn,
			"ADVERTISE_URL": "http://" + addr, "POD_NAME": pod}, newFakeCluster(t, objs()...)
	}
	leaderEnv, leaderCluster := replica("cma-0")
	runManaged(t, leaderEnv, cma, leaderCluster)
	leaderCluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)

	standbyEnv, standbyCluster := replica("cma-1")
	startManaged(t, standbyEnv, standbyCluster, io.Discard)
	standby := "http://" + standbyEnv["LISTEN_ADDR"]
	newProber().waitFor(t, standby+"/healthz", http.StatusOK)
	// The standby reads the agents, and forwards a request for one to the leader.
	eventually(t, "the standby to forward the agent's card", func() bool {
		code, _, _ := get(t, standby+runtime.AgentsPath+"team-a/one"+runtime.CardPath, http.Header{"Authorization": {"Bearer " + tokenA}})
		return code == http.StatusOK
	})
	standbyCluster.edit(t, "team-a", "one", func(spec map[string]any) { spec["callerTokenDigests"] = []any{digestOf(tokenANext)} })
	time.Sleep(20 * testTimings.StatusGap)
	if got := standbyCluster.allApplies(); len(got) != 0 {
		t.Fatalf("the standby wrote %d statuses, want none", len(got))
	}
	if n := leaderCluster.appliesTo("team-a/one"); n != 1 {
		t.Fatalf("the leader wrote %d statuses, want 1", n)
	}
}

// With CMA_ALLOWLIST_FILE unset the single agent is served as before, and the adapter never makes a Kubernetes client.
func TestTheSingleAgentAloneIsUnchanged(t *testing.T) {
	newCMA(t)
	cluster := newFakeCluster(t)
	env := map[string]string{"CMA_AGENT_ID": "agent_legacy", "CMA_ENVIRONMENT_ID": "env_legacy", "AUTH_DISABLED": "true",
		"LISTEN_ADDR": freeAddr(t), "SQLITE_PATH": filepath.Join(t.TempDir(), "cma.db")}
	startManaged(t, env, cluster, io.Discard)
	base := "http://" + env["LISTEN_ADDR"]
	newProber().waitFor(t, base+"/readyz", http.StatusOK)
	if got := wait(t, send(agentClientAt(t, base+runtime.A2APath), "c1", "hello")); got.state != a2a.TaskStateCompleted || got.text != "echo: hello" {
		t.Fatalf("the single agent's turn = %+v, want completed", got)
	}
	if code, _, _ := get(t, base+runtime.AgentsPath+"team-a/one"+runtime.CardPath, nil); code != http.StatusNotFound {
		t.Fatalf("an agent path = %d, want 404", code)
	}
	if n := cluster.calls.Load(); n != 0 {
		t.Fatalf("the adapter made %d Kubernetes clients, want none", n)
	}
	if got := metric(t, base, `agentkourier_cma_agents{state="served"}`); got != "1" {
		t.Fatalf("agents served = %q, want 1", got)
	}
}

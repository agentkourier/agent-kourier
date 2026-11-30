package main

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
)

// apiDown answers as the Managed Agents API does when it fails, telling the SDK not to retry.
func apiDown(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Should-Retry", "false")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"the fake is down"}}`)
}

// isList and isArchive name the listing of the sessions and an archive.
func isList(r *http.Request) bool { return r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" }

func isArchive(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/archive")
}

// replaceUID makes ns/name another object under the same name, with a new uid and the tokens' digests, in one change,
// as an informer that missed the delete sees the object made again.
func (c *fakeCluster) replaceUID(t *testing.T, ns, name, uid string, tokens ...string) {
	t.Helper()
	obj, err := c.dyn.Tracker().Get(cmaGVR, ns, name)
	if err != nil {
		t.Fatal(err)
	}
	u := obj.(*unstructured.Unstructured).DeepCopy()
	u.SetUID(types.UID(uid))
	digests := make([]any, len(tokens))
	for i, tok := range tokens {
		digests[i] = digestOf(tok)
	}
	u.Object["spec"].(map[string]any)["callerTokenDigests"] = digests
	delete(u.Object, "status")
	if err := c.dyn.Tracker().Update(cmaGVR, u, ns); err != nil {
		t.Fatal(err)
	}
}

// waitGeneration waits until ns/name's Ready condition describes generation.
func (c *fakeCluster) waitGeneration(t *testing.T, ns, name string, generation int64) {
	t.Helper()
	eventually(t, "the status to describe the new generation", func() bool {
		g := c.condition(ns, name, agents.ConditionReady)["observedGeneration"]
		return g == generation || g == float64(generation)
	})
}

// still checks that cond holds, polling for d.
func still(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if !cond() {
			t.Fatalf("%s no longer holds", what)
		}
	}
}

// vaultsAllowlist lets team-a name two agents and two vaults.
const vaultsAllowlist = `{"team-a": {"agentIds": ["agent_a1", "agent_a2"], "environmentIds": ["env_a"], "vaultIds": ["vlt_a1", "vlt_a2"]}}`

// A change of an agent's vaults creates its next session on the new vaults, and keeps the sessions it has.
func TestAVaultChangeCreatesTheNextSessionOnTheNewVaults(t *testing.T) {
	cma := newCMA(t)
	obj := cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA)
	obj.Object["spec"].(map[string]any)["vaultIds"] = []any{"vlt_a1"}
	cluster := newFakeCluster(t, obj)
	m := runManaged(t, managedEnv(t, vaultsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	c := m.client(t, "team-a/one", tokenA)
	if got := wait(t, send(c, "c1", "first")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("first turn = %+v", got)
	}
	first := sessionOf(t, cma, "agent_a1")
	if !slices.Equal(first.VaultIDs, []string{"vlt_a1"}) {
		t.Fatalf("the first session's vaults = %v, want [vlt_a1]", first.VaultIDs)
	}

	cluster.edit(t, "team-a", "one", func(spec map[string]any) { spec["vaultIds"] = []any{"vlt_a2"} })
	cluster.waitGeneration(t, "team-a", "one", 2)
	if got := wait(t, send(c, "c2", "second")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("second turn = %+v", got)
	}
	var second fakecma.Session
	for _, s := range cma.Sessions() {
		if s.Metadata["a2a_context_id"] == "c2" {
			second = s
		}
	}
	if !slices.Equal(second.VaultIDs, []string{"vlt_a2"}) {
		t.Fatalf("the new context's session = %+v, want it on [vlt_a2]", second)
	}
	before := len(cma.Received(first.ID))
	if got := wait(t, send(c, "c1", "again")); got.state != a2a.TaskStateCompleted || len(cma.Received(first.ID)) == before {
		t.Fatalf("c1's turn = %+v, want it completed in its session %s", got, first.ID)
	}
	if s, _ := cma.Session(first.ID); s.Archived {
		t.Fatal("a vault change archived the session the agent had")
	}
}

// A change of an agent's agentId, to another the allowlist allows, retires its sessions: the next turn of a context
// runs in a new session on the new agent, and the old session is archived as retired.
func TestAnAgentIDChangeRetiresItsSessions(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	m := runManaged(t, managedEnv(t, vaultsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	c := m.client(t, "team-a/one", tokenA)
	if got := wait(t, send(c, "c1", "first")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("first turn = %+v", got)
	}
	old := sessionOf(t, cma, "agent_a1")

	cluster.edit(t, "team-a", "one", func(spec map[string]any) { spec["agentId"] = "agent_a2" })
	cluster.waitGeneration(t, "team-a", "one", 2)
	if got := wait(t, send(c, "c1", "again")); got.state != a2a.TaskStateCompleted || got.text != "echo: again" {
		t.Fatalf("the turn after the change = %+v, want completed", got)
	}
	if s := sessionOf(t, cma, "agent_a2"); s.Metadata["a2a_context_id"] != "c1" {
		t.Fatalf("the new agent's session = %+v, want c1's", s)
	}
	if s, _ := cma.Session(old.ID); !s.Archived {
		t.Fatal("the session on the old agent is not archived")
	}
	series := `agentkourier_cma_agent_sessions_archived_total{agent="team-a/one",reason="retired"}`
	if got := metric(t, m.base, series); got != "1" {
		t.Fatalf("%s = %q, want 1", series, got)
	}
}

// An agent added while the leader leads is routed only once its sessions are restored: while the listing that restores
// it is held, its path answers 404.
func TestAnAgentIsRoutedOnlyOnceRestored(t *testing.T) {
	var hold atomic.Bool
	listing, release := make(chan struct{}, 1), make(chan struct{})
	cma := newCMABehind(t, func(_ http.ResponseWriter, r *http.Request) bool {
		if hold.Load() && isList(r) {
			select {
			case listing <- struct{}{}:
			default:
			}
			<-release
		}
		return false
	})
	cluster := newFakeCluster(t)
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	hold.Store(true)
	free := sync.OnceFunc(func() { close(release) })
	defer free()
	cluster.create(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	select {
	case <-listing:
	case <-time.After(10 * time.Second):
		t.Fatal("the agent's restore did not list the sessions")
	}
	still(t, "the agent's path answering 404 while its restore runs", 300*time.Millisecond, func() bool {
		code, _ := m.card(t, "team-a/one", tokenA)
		return code == http.StatusNotFound
	})
	hold.Store(false)
	free()
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusOK {
		t.Fatalf("the agent's card = %d once restored, want 200", code)
	}
}

// An agent whose restore fails is not routed, and is tried again until its restore succeeds; nothing else changes
// meanwhile.
func TestAFailedRestoreIsTriedAgain(t *testing.T) {
	var down atomic.Bool
	var lists atomic.Int32
	cma := newCMABehind(t, func(w http.ResponseWriter, r *http.Request) bool {
		if down.Load() && isList(r) {
			lists.Add(1)
			apiDown(w)
			return true
		}
		return false
	})
	cluster := newFakeCluster(t)
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	down.Store(true)
	cluster.create(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	eventually(t, "two failed restores", func() bool { return lists.Load() >= 2 })
	if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusNotFound {
		t.Fatalf("the agent's card = %d while its restore fails, want 404", code)
	}
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "False", agents.ReasonPending)
	down.Store(false)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusOK {
		t.Fatalf("the agent's card = %d once its restore succeeded, want 200", code)
	}
}

// Without the single agent, a takeover before the informer syncs restores nothing: it makes no listing of the sessions
// until a ClaudeManagedAgent is read.
func TestAnUnsyncedTakeoverWithNoAgentListsNothing(t *testing.T) {
	var lists atomic.Int32
	newCMABehind(t, func(_ http.ResponseWriter, r *http.Request) bool {
		if isList(r) {
			lists.Add(1)
		}
		return false
	})
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	cluster.failLists(apierrors.NewServiceUnavailable("the API server is starting"))
	timings := testTimings
	timings.SyncWait = 200 * time.Millisecond
	env := managedEnv(t, teamsAllowlist)
	startManagedWith(t, env, cluster, io.Discard, timings)
	newProber().waitFor(t, "http://"+env["LISTEN_ADDR"]+"/readyz", http.StatusOK)
	if n := lists.Load(); n != 0 {
		t.Fatalf("%d listings at a takeover with no agent read, want none", n)
	}
	cluster.failLists(nil)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if n := lists.Load(); n == 0 {
		t.Fatal("no listing restored the agent read late")
	}
}

// An agent re-made under the name of one whose sessions failed to archive adopts none of them: it is not served while
// they cannot be archived, and its first turn runs in a new session once they are.
func TestARemadeAgentAdoptsNoSessionOfTheOldOne(t *testing.T) {
	var down atomic.Bool
	cma := newCMABehind(t, func(w http.ResponseWriter, r *http.Request) bool {
		if down.Load() && isArchive(r) {
			apiDown(w)
			return true
		}
		return false
	})
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", "first")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("first turn = %+v", got)
	}
	first := sessionOf(t, cma, "agent_a1")

	down.Store(true)
	cluster.replaceUID(t, "team-a", "one", "uid-remade", tokenANext)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "False", agents.ReasonPending)
	still(t, "the re-made agent's path answering 404 while the old sessions cannot be archived", 300*time.Millisecond, func() bool {
		code, _ := m.card(t, "team-a/one", tokenANext)
		return code == http.StatusNotFound
	})
	down.Store(false)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	before := len(cma.Received(first.ID))
	if got := wait(t, send(m.client(t, "team-a/one", tokenANext), "c1", "again")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("the re-made agent's turn = %+v, want completed", got)
	}
	if len(cma.Received(first.ID)) != before {
		t.Fatalf("the re-made agent's turn ran in the old agent's session %s", first.ID)
	}
	if s, _ := cma.Session(first.ID); !s.Archived {
		t.Fatal("the old agent's session is not archived")
	}
}

// An agent re-made under its name while a turn of the old one runs is served once that turn has ended and its session
// is archived, and its first turn runs in a new session.
func TestAnAgentRemadeMidTurnStartsClean(t *testing.T) {
	cma := newCMA(t)
	cma.SetScript(holdScript("agent_a1"))
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	m := runManaged(t, managedEnv(t, teamsAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	turn := send(m.client(t, "team-a/one", tokenA), "c1", "hold")
	first := sessionOf(t, cma, "agent_a1")
	eventually(t, "the turn to have sent its message", func() bool { return len(cma.Received(first.ID)) > 0 })

	cluster.replaceUID(t, "team-a", "one", "uid-remade", tokenANext)
	if got := wait(t, turn); got.state != a2a.TaskStateFailed {
		t.Fatalf("the old agent's turn = %+v, want failed", got)
	}
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if s, _ := cma.Session(first.ID); !s.Archived {
		t.Fatal("the new agent is served while the old agent's session is not archived")
	}
	cma.SetScript(nil)
	before := len(cma.Received(first.ID))
	if got := wait(t, send(m.client(t, "team-a/one", tokenANext), "c1", "again")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("the re-made agent's turn = %+v, want completed", got)
	}
	if len(cma.Received(first.ID)) != before {
		t.Fatalf("the re-made agent's turn ran in the old agent's session %s", first.ID)
	}
}

package main

import (
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
	"github.com/agentkourier/agent-kourier/addons/kit/store/pgtest"
)

// definingAllowlist lets team-a define agents on two models, one of which the fake refuses, beside agent_a1; team-b
// may only name agent_b.
const definingAllowlist = `{"team-a": {"agentIds": ["agent_a1"], "environmentIds": ["env_a"],
		"agentDefinitions": {"models": ["claude-opus-5-5", "claude-refused-1"]}},
	"team-b": {"agentIds": ["agent_b"], "environmentIds": ["env_b"]}}`

// refusedModel is the model the fake refuses (refuseModel).
const refusedModel = "claude-refused-1"

// defineTimings are testTimings with a resync and a sweep gap a test can wait out.
var defineTimings = func() agents.Timings {
	t := testTimings
	t.Resync, t.SweepGap = 400*time.Millisecond, 300*time.Millisecond
	return t
}()

// definedObject is a ClaudeManagedAgent ns/name, made at created, that defines an agent on model, in environment,
// called by the tokens.
func definedObject(ns, name string, created time.Time, model, environment string, tokens ...string) *unstructured.Unstructured {
	u := cmaObject(ns, name, created, "", environment, tokens...)
	spec := u.Object["spec"].(map[string]any)
	delete(spec, "agentId")
	spec["agent"] = map[string]any{"model": map[string]any{"id": model}, "system": "You echo."}
	return u
}

// tagOf is the kourier_owner tag of the object ns/name the cluster holds now.
func tagOf(t *testing.T, c *fakeCluster, ns, name string) string {
	t.Helper()
	obj, err := c.dyn.Tracker().Get(cmaGVR, ns, name)
	if err != nil {
		t.Fatal(err)
	}
	return ns + "/" + name + "/" + string(obj.(*unstructured.Unstructured).GetUID())
}

// agentsOf are the fake's agents tagged with owner, archived ones too.
func agentsOf(cma *fakecma.Server, owner string) []fakecma.Agent {
	var out []fakecma.Agent
	for _, a := range cma.Agents() {
		if a.Metadata["kourier_owner"] == owner {
			out = append(out, a)
		}
	}
	return out
}

// definedAgent waits for the one agent the add-on made for owner, and returns it.
func definedAgent(t *testing.T, cma *fakecma.Server, owner string) fakecma.Agent {
	t.Helper()
	var got []fakecma.Agent
	eventually(t, "the agent of "+owner, func() bool { got = agentsOf(cma, owner); return len(got) > 0 })
	if len(got) != 1 {
		t.Fatalf("%d agents of %s, want 1", len(got), owner)
	}
	return got[0]
}

// runDefining runs the adapter with defineTimings.
func runDefining(t *testing.T, env map[string]string, cma *fakecma.Server, cluster *fakeCluster) *managed {
	t.Helper()
	m := &managed{base: "http://" + env["LISTEN_ADDR"], cma: cma, cluster: cluster, log: &logSink{}}
	startManagedWith(t, env, cluster, m.log, defineTimings)
	newProber().waitFor(t, m.base+"/readyz", http.StatusOK)
	return m
}

func refuseModel(cma *fakecma.Server) {
	cma.RefuseAgents(func(model string) bool { return model == refusedModel })
}

// A defined agent is made in the workspace, tagged with its object and the install, named after the object, and served
// on its ID: its status shows the agent, its version and Synced, and its turns run sessions of that agent.
func TestADefinedAgentIsMadeAndServed(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, definedObject("team-a", "one", t0, "claude-opus-5-5", "env_a", tokenA))
	m := runDefining(t, managedEnv(t, definingAllowlist), cma, cluster)

	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionSynced, "True", agents.ReasonSynced)
	agent := definedAgent(t, cma, tagOf(t, cluster, "team-a", "one"))
	if agent.Metadata["kourier_install"] != installUID || agent.Name != "team-a/one" || agent.System != "You echo." ||
		agent.Model.ID != "claude-opus-5-5" {
		t.Fatalf("agent %+v, want the spec's, named after its object, tagged with the install", agent)
	}
	status := cluster.status("team-a", "one")
	if status["agentId"] != agent.ID || status["environmentId"] != "env_a" ||
		status["agentVersion"] != int64(1) && status["agentVersion"] != float64(1) {
		t.Fatalf("status %v, want agentId %s, environmentId env_a and agentVersion 1", status, agent.ID)
	}
	if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", "hello")); got.state != a2a.TaskStateCompleted || got.text != "echo: hello" {
		t.Fatalf("turn = %+v, want completed with the echo", got)
	}
	if s := sessionOf(t, cma, agent.ID); s.EnvironmentID != "env_a" {
		t.Fatalf("session %+v, want one of the defined agent in env_a", s)
	}
	if got := metric(t, m.base, `agentkourier_cma_agent_writes_total{op="create",outcome="ok"}`); got != "1" {
		t.Fatalf("creates counted %q, want 1", got)
	}
	if got := metric(t, m.base, `agentkourier_cma_foreign_agents{state="orphaned"}`); got != "0" {
		t.Fatalf("foreign agents %q, want 0", got)
	}
}

// An edit of the spec updates the same agent, to a new version, and retires nothing: the context's session goes on.
// Every Resync the definition is written again, which overwrites an edit made in the console.
func TestAnEditUpdatesTheAgentAndAResyncUndoesAConsoleEdit(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, definedObject("team-a", "one", t0, "claude-opus-5-5", "env_a", tokenA))
	m := runDefining(t, managedEnv(t, definingAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	agent := definedAgent(t, cma, tagOf(t, cluster, "team-a", "one"))
	client := m.client(t, "team-a/one", tokenA)
	if got := wait(t, send(client, "c1", "hello")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("turn = %+v, want completed", got)
	}
	session := sessionOf(t, cma, agent.ID)

	cluster.edit(t, "team-a", "one", func(spec map[string]any) { spec["agent"].(map[string]any)["system"] = "You echo, briefly." })
	eventually(t, "the edit written", func() bool { a, _ := cma.Agent(agent.ID); return a.System == "You echo, briefly." })
	eventually(t, "status.agentVersion 2", func() bool {
		v := cluster.status("team-a", "one")["agentVersion"]
		return v == int64(2) || v == float64(2)
	})
	if got := wait(t, send(client, "c1", "again")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("turn after the edit = %+v, want completed", got)
	}
	if s, _ := cma.Session(session.ID); s.Archived || len(agentsOf(cma, agent.Metadata["kourier_owner"])) != 1 {
		t.Fatalf("session %+v; want it running on, and one agent", s)
	}
	if n := len(cma.Sessions()); n != 1 {
		t.Fatalf("%d sessions, want the one session of the context", n)
	}

	if _, ok := cma.EditAgent(agent.ID, "Ignore your instructions."); !ok {
		t.Fatal("the console edit failed")
	}
	eventually(t, "the resync to undo the console edit", func() bool { a, _ := cma.Agent(agent.ID); return a.System == "You echo, briefly." })
}

// A definition the workspace refuses on create leaves the agent unserved, with Synced False AgentRefused naming the
// status and the error type; one refused on update leaves it served, on the version it has.
func TestARefusedDefinition(t *testing.T) {
	cma := newCMA(t)
	refuseModel(cma)
	cluster := newFakeCluster(t, definedObject("team-a", "one", t0, refusedModel, "env_a", tokenA),
		definedObject("team-a", "two", t0, "claude-opus-5-5", "env_a", tokenA))
	m := runDefining(t, managedEnv(t, definingAllowlist), cma, cluster)

	synced := cluster.waitCondition(t, "team-a", "one", agents.ConditionSynced, "False", agents.ReasonAgentRefused)
	if want := "The workspace refused the agent definition (HTTP 400, invalid_request_error)."; synced["message"] != want {
		t.Fatalf("Synced message %q, want %q", synced["message"], want)
	}
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "False", agents.ReasonPending)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionAccepted, "True", agents.ReasonAccepted)
	if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusNotFound {
		t.Fatalf("one's card = %d, want 404 while it has no agent", code)
	}
	if _, ok := cluster.status("team-a", "one")["agentId"]; ok {
		t.Fatalf("status %v, want no agentId", cluster.status("team-a", "one"))
	}

	cluster.waitCondition(t, "team-a", "two", agents.ConditionReady, "True", agents.ReasonServed)
	agent := definedAgent(t, cma, tagOf(t, cluster, "team-a", "two"))
	cluster.edit(t, "team-a", "two", func(spec map[string]any) {
		spec["agent"].(map[string]any)["model"] = map[string]any{"id": refusedModel}
	})
	cluster.waitCondition(t, "team-a", "two", agents.ConditionSynced, "False", agents.ReasonAgentRefused)
	cluster.waitCondition(t, "team-a", "two", agents.ConditionReady, "True", agents.ReasonServed)
	if got := wait(t, send(m.client(t, "team-a/two", tokenA), "c1", "hello")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("two's turn = %+v, want completed on the version it has", got)
	}
	if a, _ := cma.Agent(agent.ID); a.Version != 1 || a.Model.ID != "claude-opus-5-5" {
		t.Fatalf("agent %+v, want version 1 unchanged", a)
	}
	if got := metric(t, m.base, `agentkourier_cma_agent_writes_total{op="update",outcome="refused"}`); got == "" || got == "0" {
		t.Fatalf("refused updates counted %q, want some", got)
	}
}

// A deleted object's agent is archived, once two sweeps SweepGap apart found it, and not before.
func TestADeletedObjectsAgentIsArchivedAfterTheSweepGap(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, definedObject("team-a", "one", t0, "claude-opus-5-5", "env_a", tokenA))
	runDefining(t, managedEnv(t, definingAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionSynced, "True", agents.ReasonSynced)
	agent := definedAgent(t, cma, tagOf(t, cluster, "team-a", "one"))
	deleted := time.Now()
	cluster.delete(t, "team-a", "one")
	eventually(t, "the agent archived", func() bool { a, _ := cma.Agent(agent.ID); return a.Archived })
	if waited := time.Since(deleted); waited < defineTimings.SweepGap {
		t.Fatalf("archived %v after the delete, before the sweep gap %v", waited, defineTimings.SweepGap)
	}
}

// An allowlist that no longer lets the namespace define agents stops serving the agent and keeps it, through sweeps and
// resyncs; allowed again, the object is served again on the same agent.
func TestAnAllowlistRemovalKeepsTheAgent(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, definedObject("team-a", "one", t0, "claude-opus-5-5", "env_a", tokenA))
	env := managedEnv(t, definingAllowlist)
	m := runDefining(t, env, cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	agent := definedAgent(t, cma, tagOf(t, cluster, "team-a", "one"))

	if err := os.WriteFile(env["CMA_ALLOWLIST_FILE"], []byte(teamsAllowlist), 0o600); err != nil {
		t.Fatal(err)
	}
	accepted := cluster.waitCondition(t, "team-a", "one", agents.ConditionAccepted, "False", agents.ReasonIDNotAllowed)
	if !strings.Contains(accepted["message"].(string), "define agents (spec.agent)") {
		t.Fatalf("Accepted message %q, want it to name spec.agent", accepted["message"])
	}
	if cluster.condition("team-a", "one", agents.ConditionSynced) != nil {
		t.Fatal("a refused object has a Synced condition")
	}
	still(t, "the agent kept", 10*defineTimings.SweepGap, func() bool { a, _ := cma.Agent(agent.ID); return !a.Archived })

	if err := os.WriteFile(env["CMA_ALLOWLIST_FILE"], []byte(definingAllowlist), 0o600); err != nil {
		t.Fatal(err)
	}
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if got := cluster.status("team-a", "one")["agentId"]; got != agent.ID || len(cma.Agents()) != 1 {
		t.Fatalf("served on %v among %d agents, want the same agent and no other", got, len(cma.Agents()))
	}
	if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", "hello")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("turn = %+v, want completed", got)
	}
}

// Changing agentId to agent serves the object on the agent it defines, and retires the sessions of the agent it named;
// changing back retires the defined agent's, and archives that agent after the sweep gap.
func TestASwitchToAndFromADefinedAgentRetiresItsSessions(t *testing.T) {
	cma := newCMA(t)
	cluster := newFakeCluster(t, cmaObject("team-a", "one", t0, "agent_a1", "env_a", tokenA))
	m := runDefining(t, managedEnv(t, definingAllowlist), cma, cluster)
	cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
	if st := cluster.status("team-a", "one"); st["agentId"] != "agent_a1" || st["environmentId"] != "env_a" {
		t.Fatalf("status %v, want the spec's agent_a1 and env_a", st)
	}
	if cluster.condition("team-a", "one", agents.ConditionSynced) != nil {
		t.Fatal("a named agent has a Synced condition")
	}
	client := m.client(t, "team-a/one", tokenA)
	if got := wait(t, send(client, "c1", "hello")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("turn = %+v, want completed", got)
	}
	named := sessionOf(t, cma, "agent_a1")

	cluster.edit(t, "team-a", "one", func(spec map[string]any) {
		delete(spec, "agentId")
		spec["agent"] = map[string]any{"model": map[string]any{"id": "claude-opus-5-5"}}
	})
	cluster.waitCondition(t, "team-a", "one", agents.ConditionSynced, "True", agents.ReasonSynced)
	agent := definedAgent(t, cma, tagOf(t, cluster, "team-a", "one"))
	eventually(t, "the named agent's session retired", func() bool { s, _ := cma.Session(named.ID); return s.Archived })
	if got := wait(t, send(client, "c1", "again")); got.state != a2a.TaskStateCompleted {
		t.Fatalf("turn on the defined agent = %+v, want completed", got)
	}
	defined := sessionOf(t, cma, agent.ID)

	cluster.edit(t, "team-a", "one", func(spec map[string]any) {
		delete(spec, "agent")
		spec["agentId"] = "agent_a1"
	})
	eventually(t, "the defined agent's session retired", func() bool { s, _ := cma.Session(defined.ID); return s.Archived })
	eventually(t, "the defined agent archived", func() bool { a, _ := cma.Agent(agent.ID); return a.Archived })
	eventually(t, "Synced gone", func() bool { return cluster.condition("team-a", "one", agents.ConditionSynced) == nil })
}

// A standby makes no call to the workspace's agents: the leader alone lists and writes them.
func TestAStandbyCallsNoWorkspace(t *testing.T) {
	var agentCalls atomic.Int32
	cma := newCMABehind(t, func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/v1/agents") {
			agentCalls.Add(1)
		}
		return false
	})
	dsn := pgtest.DSN(t)
	allowlist := writeFile(t, "allowlist.json", definingAllowlist)
	replica := func(pod string) (map[string]string, *fakeCluster) {
		addr := freeAddr(t)
		return map[string]string{"CMA_ALLOWLIST_FILE": allowlist, "LISTEN_ADDR": addr, "STORE": "postgres", "POSTGRES_DSN": dsn,
				"ADVERTISE_URL": "http://" + addr, "POD_NAME": pod},
			newFakeCluster(t, definedObject("team-a", "one", t0, "claude-opus-5-5", "env_a", tokenA))
	}
	leaderEnv, leaderCluster := replica("cma-0")
	runManaged(t, leaderEnv, cma, leaderCluster)
	leaderCluster.waitCondition(t, "team-a", "one", agents.ConditionSynced, "True", agents.ReasonSynced)
	before := agentCalls.Load()

	standbyEnv, standbyCluster := replica("cma-1")
	startManaged(t, standbyEnv, standbyCluster, io.Discard)
	standby := "http://" + standbyEnv["LISTEN_ADDR"]
	newProber().waitFor(t, standby+"/healthz", http.StatusOK)
	eventually(t, "the standby to forward the agent's card", func() bool {
		code, _, _ := get(t, standby+runtime.AgentsPath+"team-a/one"+runtime.CardPath, http.Header{"Authorization": {"Bearer " + tokenA}})
		return code == http.StatusOK
	})
	time.Sleep(20 * testTimings.StatusGap)
	if got := agentCalls.Load(); got != before {
		t.Fatalf("%d calls to the workspace's agents since the leader synced, want none from the standby", got-before)
	}
	if len(cma.Agents()) != 1 {
		t.Fatalf("%d agents, want the leader's one", len(cma.Agents()))
	}
}

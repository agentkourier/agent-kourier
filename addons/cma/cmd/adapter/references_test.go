package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/internal/fakecma"
	"github.com/agentkourier/agent-kourier/addons/kit/store/pgtest"
)

// providerGroup is the API group of the Crossplane provider whose Agents and Environments a ClaudeManagedAgent references.
const providerGroup = "managedagents.anthropic.m.agentkourier.dev"

var providerAgentGVR = schema.GroupVersionResource{Group: providerGroup, Version: "v1alpha1", Resource: "agents"}

// referencingAllowlist lets team-a and team-b reference their Agents, each in an environment it lists.
const referencingAllowlist = `{"team-a": {"environmentIds": ["env_a"], "agentReferences": {"models": ["claude-opus-5-5"]}},
	"team-b": {"environmentIds": ["env_b"], "agentReferences": {"models": ["claude-opus-5-5"]}}}`

// referencingObject is a ClaudeManagedAgent ns/name that references the Agent agent of its namespace.
func referencingObject(ns, name, agent, environment, token string) *unstructured.Unstructured {
	u := cmaObject(ns, name, t0, "", environment, token)
	spec := u.Object["spec"].(map[string]any)
	delete(spec, "agentId")
	spec["agentRef"] = map[string]any{"name": agent}
	return u
}

// setAgent makes the provider's Agent ns/name what carries id, Ready or not.
func (c *fakeCluster) setAgent(t *testing.T, ns, name, id string, ready bool) {
	t.Helper()
	status := map[bool]string{true: "True", false: "False"}[ready]
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": providerGroup + "/v1alpha1", "kind": "Agent",
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": status}}}}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID("uid-agent-" + ns + "-" + name))
	u.SetAnnotations(map[string]string{"crossplane.io/external-name": id})
	err := c.dyn.Tracker().Update(providerAgentGVR, u, ns)
	if apierrors.IsNotFound(err) {
		err = c.dyn.Tracker().Create(providerAgentGVR, u, ns)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// installProvider installs the provider's two CRDs.
func (c *fakeCluster) installProvider(t *testing.T) {
	t.Helper()
	for _, resource := range []string{"agents", "environments"} {
		crd := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition"}}
		crd.SetName(resource + "." + providerGroup)
		if err := c.dyn.Tracker().Create(crdGVR, crd, ""); err != nil {
			t.Fatal(err)
		}
	}
}

// bothStores put an adapter's settings on each store, by its name.
var bothStores = map[string]func(t *testing.T, env map[string]string){
	"sqlite": func(*testing.T, map[string]string) {},
	"postgres": func(t *testing.T, env map[string]string) {
		maps.Copy(env, map[string]string{"STORE": "postgres", "POSTGRES_DSN": pgtest.DSN(t), "ADVERTISE_URL": "http://" + env["LISTEN_ADDR"], "POD_NAME": "cma-0"})
		delete(env, "SQLITE_PATH")
	},
}

// seedAgents makes the fake's workspace hold the agents ids, each on a model that referencingAllowlist allows.
func seedAgents(cma *fakecma.Server, ids ...string) {
	for _, id := range ids {
		cma.SeedAgent(fakecma.Agent{ID: id, Name: id, Model: fakecma.AgentModel{ID: "claude-opus-5-5"}})
	}
}

// An agent served through a reference, on either store: its turns run on the ID that its managed resource carries, and
// another team that writes the ID into its own resource is refused. A restart that cannot read the provider's kind for
// longer than the takeover waits keeps the agent's session, and refuses the other team still, though its resource alone
// is Ready; the thread goes on in its session once the kind can be read. A new ID retires the session.
func TestAReferencedAgentAcrossARestart(t *testing.T) {
	for name, store := range bothStores {
		t.Run(name, func(t *testing.T) {
			cma := newCMA(t)
			seedAgents(cma, "agent_x1", "agent_x2")
			cluster := newFakeCluster(t, referencingObject("team-a", "one", "supervisor", "env_a", tokenA), referencingObject("team-b", "two", "adopted", "env_b", tokenB))
			cluster.installProvider(t)
			var down atomic.Bool
			cluster.dyn.PrependReactor("list", "agents", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
				if down.Load() {
					return true, nil, apierrors.NewServiceUnavailable("the API server is starting")
				}
				return false, nil, nil
			})
			cluster.setAgent(t, "team-a", "supervisor", "agent_x1", true)
			env := managedEnv(t, referencingAllowlist)
			store(t, env)
			turn := func(t *testing.T, m *managed, text string) {
				t.Helper()
				if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", text)); got.state != a2a.TaskStateCompleted {
					t.Fatalf("turn = %+v, want completed", got)
				}
			}

			var first fakecma.Session
			t.Run("before the restart", func(t *testing.T) { // its end stops the adapter
				m := runManaged(t, env, cma, cluster)
				cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
				if got := cluster.status("team-a", "one"); got["agentId"] != "agent_x1" || got["environmentId"] != "env_a" {
					t.Fatalf("status %v, want the IDs agent_x1 and env_a", got)
				}
				turn(t, m, "hello")
				first = sessionOf(t, cma, "agent_x1")
				cluster.setAgent(t, "team-b", "adopted", "agent_x1", true)
				cluster.waitCondition(t, "team-b", "two", agents.ConditionAccepted, "False", agents.ReasonIDClaimed)
				cluster.setAgent(t, "team-a", "supervisor", "agent_x1", false)
			})
			if first.ID == "" {
				t.Fatal("no session before the restart")
			}

			down.Store(true)
			m := &managed{base: "http://" + env["LISTEN_ADDR"], cma: cma, cluster: cluster, log: &logSink{}}
			timings := testTimings
			timings.SyncWait = 200 * time.Millisecond
			startManagedWith(t, env, cluster, m.log, timings)
			newProber().waitFor(t, m.base+"/readyz", http.StatusOK)
			cluster.waitCondition(t, "team-a", "one", agents.ConditionAccepted, "False", agents.ReasonReferenceNotReady)
			if s, _ := cma.Session(first.ID); s.Archived {
				t.Fatal("the session was archived by a takeover that could not read the reference")
			}
			if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusNotFound {
				t.Fatalf("the card = %d while the reference cannot be read, want 404", code)
			}

			down.Store(false)
			cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
			refused := cluster.waitCondition(t, "team-b", "two", agents.ConditionAccepted, "False", agents.ReasonIDClaimed)
			if msg, _ := refused["message"].(string); strings.Contains(msg, "team-a") || strings.Contains(msg, "agent_x1") {
				t.Fatalf("the message %q names the holder or the ID", msg)
			}
			before := len(cma.Received(first.ID))
			turn(t, m, "again")
			if s, _ := cma.Session(first.ID); s.Archived || len(cma.Received(first.ID)) <= before {
				t.Fatal("the turn after the restart did not run in the agent's session")
			}

			cluster.setAgent(t, "team-a", "supervisor", "agent_x2", true)
			eventually(t, "the old agent's session archived", func() bool { s, _ := cma.Session(first.ID); return s.Archived })
			// Its path answers 404 until the new agent has been read in the workspace.
			eventually(t, "the path served", func() bool { code, _ := m.card(t, "team-a/one", tokenA); return code == http.StatusOK })
			turn(t, m, "after the replacement")
			if s := sessionOf(t, cma, "agent_x2"); s.EnvironmentID != "env_a" {
				t.Fatalf("session %+v, want one on agent_x2 in env_a", s)
			}
			if got := metric(t, m.base, `agentkourier_cma_agents{state="id_claimed"}`); got != "1" {
				t.Fatalf("agents id_claimed = %q, want 1", got)
			}
		})
	}
}

// A referenced agent is held to the allowlist by what the workspace says of it, on either store: one that is multiagent
// is refused, and one within the bounds is served. A restart while the workspace answers no read keeps its session and
// archives nothing, and serves it again once the read ends. Edited in the workspace to a model that the allowlist does not
// name, it is stopped at the next read, and its session is archived.
func TestAReferencedAgentIsCheckedInTheWorkspace(t *testing.T) {
	for name, store := range bothStores {
		t.Run(name, func(t *testing.T) {
			hang := make(chan struct{})
			var hanging atomic.Bool
			cma := newCMABehind(t, func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/agents/") && hanging.Load() {
					select {
					case <-hang:
					case <-r.Context().Done():
					}
				}
				return false
			})
			seedAgents(cma, "agent_x1", "agent_x2")
			cma.ChangeAgent("agent_x2", func(a *fakecma.Agent) { a.Multiagent = json.RawMessage(`{"type":"coordinator","agents":[]}`) })
			cluster := newFakeCluster(t, referencingObject("team-a", "one", "supervisor", "env_a", tokenA), referencingObject("team-b", "two", "crew", "env_b", tokenB))
			cluster.installProvider(t)
			cluster.setAgent(t, "team-a", "supervisor", "agent_x1", true)
			cluster.setAgent(t, "team-b", "crew", "agent_x2", true)
			env := managedEnv(t, referencingAllowlist)
			store(t, env)
			refused := func(ns, name, why string) {
				t.Helper()
				c := cluster.waitCondition(t, ns, name, agents.ConditionAccepted, "False", agents.ReasonIDNotAllowed)
				msg, _ := c["message"].(string)
				if !strings.Contains(msg, "spec.agentRef") || !strings.Contains(msg, why) {
					t.Errorf("the message %q does not name spec.agentRef and %q", msg, why)
				}
				for _, secret := range []string{"agent_x", "claude-", "team-"} {
					if strings.Contains(msg, secret) {
						t.Errorf("the message %q shows %q", msg, secret)
					}
				}
			}
			turn := func(t *testing.T, m *managed, text string) {
				t.Helper()
				if got := wait(t, send(m.client(t, "team-a/one", tokenA), "c1", text)); got.state != a2a.TaskStateCompleted {
					t.Fatalf("turn = %+v, want completed", got)
				}
			}

			var session fakecma.Session
			t.Run("before the restart", func(t *testing.T) { // its end stops the adapter
				m := runManaged(t, env, cma, cluster)
				cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
				refused("team-b", "two", "multiagent")
				if code, _ := m.card(t, "team-b/two", tokenB); code != http.StatusNotFound {
					t.Errorf("the refused agent's card = %d, want 404", code)
				}
				turn(t, m, "hello")
				session = sessionOf(t, cma, "agent_x1")
				if got := metric(t, m.base, `agentkourier_cma_operation_duration_seconds_count{operation="get_agent",outcome="success"}`); got != "2" {
					t.Errorf("%q reads of agents, want 2", got)
				}
			})
			if session.ID == "" {
				t.Fatal("no session before the restart")
			}

			hanging.Store(true)
			m := &managed{base: "http://" + env["LISTEN_ADDR"], cma: cma, cluster: cluster, log: &logSink{}}
			timings := defineTimings
			timings.SyncWait = 300 * time.Millisecond
			startManagedWith(t, env, cluster, m.log, timings)
			newProber().waitFor(t, m.base+"/readyz", http.StatusOK)
			waiting := cluster.waitCondition(t, "team-a", "one", agents.ConditionAccepted, "False", agents.ReasonReferenceNotReady)
			if msg, _ := waiting["message"].(string); !strings.Contains(msg, "checking") {
				t.Errorf("the message %q does not say that the agent is being checked", msg)
			}
			if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusNotFound {
				t.Errorf("the card = %d before the agent is read, want 404", code)
			}
			if s, _ := cma.Session(session.ID); s.Archived {
				t.Fatal("the session was archived by a takeover that could not read the agent")
			}

			hanging.Store(false)
			close(hang)
			cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
			before := len(cma.Received(session.ID))
			turn(t, m, "again")
			if s, _ := cma.Session(session.ID); s.Archived || len(cma.Received(session.ID)) <= before {
				t.Fatal("the turn after the restart did not run in the agent's session")
			}

			if _, ok := cma.ChangeAgent("agent_x1", func(a *fakecma.Agent) { a.Model.ID = "claude-haiku-4-5" }); !ok {
				t.Fatal("the agent took no change")
			}
			refused("team-a", "one", "agentReferences.models")
			eventually(t, "the session archived", func() bool { s, _ := cma.Session(session.ID); return s.Archived })
			if code, _ := m.card(t, "team-a/one", tokenA); code != http.StatusNotFound {
				t.Errorf("the card = %d once the agent is refused, want 404", code)
			}
		})
	}
}

// The single agent's ID, in an Agent that a namespace references, is refused to a namespace whose agentIds do not list
// it, and served to one whose do.
func TestAReferenceToTheSingleAgent(t *testing.T) {
	for _, listed := range []bool{false, true} {
		t.Run(fmt.Sprintf("listed %v", listed), func(t *testing.T) {
			cma := newCMA(t)
			seedAgents(cma, "agent_x1")
			cluster := newFakeCluster(t, referencingObject("team-a", "one", "supervisor", "env_a", tokenA))
			cluster.installProvider(t)
			cluster.setAgent(t, "team-a", "supervisor", "agent_x1", true)
			allowlist := referencingAllowlist
			if listed {
				allowlist = strings.Replace(allowlist, `{"environmentIds"`, `{"agentIds": ["agent_x1"], "environmentIds"`, 1)
			}
			env := managedEnv(t, allowlist)
			maps.Copy(env, map[string]string{"CMA_AGENT_ID": "agent_x1", "CMA_ENVIRONMENT_ID": "env_legacy", "AUTH_DISABLED": "true"})
			runManaged(t, env, cma, cluster)
			if listed {
				cluster.waitCondition(t, "team-a", "one", agents.ConditionReady, "True", agents.ReasonServed)
				return
			}
			c := cluster.waitCondition(t, "team-a", "one", agents.ConditionAccepted, "False", agents.ReasonIDNotAllowed)
			if msg, _ := c["message"].(string); !strings.Contains(msg, "single agent") || strings.Contains(msg, "agent_x1") {
				t.Fatalf("the message %q does not say that it is the single agent, or shows its ID", msg)
			}
		})
	}
}

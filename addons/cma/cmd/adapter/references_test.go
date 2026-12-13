package main

import (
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

// An agent served through a reference, on either store: its turns run on the ID that its managed resource carries, and
// another team that writes the ID into its own resource is refused. A restart that cannot read the provider's kind for
// longer than the takeover waits keeps the agent's session, and refuses the other team still, though its resource alone
// is Ready; the thread goes on in its session once the kind can be read. A new ID retires the session.
func TestAReferencedAgentAcrossARestart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		store func(t *testing.T, env map[string]string)
	}{
		{"sqlite", func(*testing.T, map[string]string) {}},
		{"postgres", func(t *testing.T, env map[string]string) {
			maps.Copy(env, map[string]string{"STORE": "postgres", "POSTGRES_DSN": pgtest.DSN(t), "ADVERTISE_URL": "http://" + env["LISTEN_ADDR"], "POD_NAME": "cma-0"})
			delete(env, "SQLITE_PATH")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cma := newCMA(t)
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
			tc.store(t, env)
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

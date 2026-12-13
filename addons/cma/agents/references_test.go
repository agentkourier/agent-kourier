package agents

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/agent-kourier/addons/cma/store"
)

// referencesAllowlist lets team-a and team-b reference agents, and team-a the Environment shared of platform. Each lists
// an agent and an environment of its own besides, which are console-made unless a test says otherwise.
const referencesAllowlist = `{"team-a": {"agentIds": ["agent_a1", "agent_listed"], "environmentIds": ["env_a"], "vaultIds": ["vlt_a1"],
		"agentReferences": {"models": ["claude-opus-5-5"]}, "environmentRefs": [{"namespace": "platform", "name": "shared"}]},
	"team-b": {"agentIds": ["agent_b"], "environmentIds": ["env_b"], "agentReferences": {"models": ["claude-opus-5-5"]}},
	"team-c": {"agentIds": ["agent_c"], "environmentIds": ["env_c"]}}`

// ownEnvironments is allow, an allowlist that names team-a, with team-a let reference the Environments of its own namespace.
// A test whose agent references one says so with it.
func ownEnvironments(allow string) string {
	return strings.Replace(allow, `"team-a": {`, `"team-a": {"ownEnvironmentRefs": true, `, 1)
}

// refSpec is a valid spec that references the Agent agent, and the Environment environment: "<name>", or
// "<namespace>/<name>". One that starts with agent_ or env_ is named by its ID instead.
func refSpec(agent, environment string) map[string]any {
	s := map[string]any{"callerTokenDigests": []any{digestA}}
	if strings.HasPrefix(agent, "agent_") {
		s["agentId"] = agent
	} else {
		s["agentRef"] = map[string]any{"name": agent}
	}
	ns, name, other := strings.Cut(environment, "/")
	switch {
	case strings.HasPrefix(environment, "env_"):
		s["environmentId"] = environment
	case other:
		s["environmentRef"] = map[string]any{"namespace": ns, "name": name}
	default:
		s["environmentRef"] = map[string]any{"name": environment}
	}
	return s
}

// readView is a kind as read, holding objs.
func readView(kind *providerKind, objs ...managedObject) kindView {
	v := kindView{kind: kind, state: kindRead, live: true, objects: map[string]managedObject{}}
	for _, obj := range objs {
		v.objects[obj.namespace+"/"+obj.name] = obj
	}
	return v
}

// Each reference is decided by the allowlist first, then by what it resolves to: an ID is served when the namespace
// claims it, when the operator lists it for the namespace, or when the operator grants the object itself; any other is
// refused with a reason, and a message that names the field and the object and never an ID or who holds it. held tells
// the refusals that only a want of reading makes.
func TestReferencesResolve(t *testing.T) {
	allow, allowOwn := allowlist(t, referencesAllowlist).Current(), allowlist(t, ownEnvironments(referencesAllowlist)).Current()
	const ownRefused = "does not let this namespace reference its own Environments (spec.environmentRef)."
	kinds := newProvider(nil, nil, nil)
	claim := func(kind store.ClaimKind, id, ns string) store.Claim {
		return store.Claim{Kind: kind, ID: id, Namespace: ns}
	}
	base := func() references {
		r := references{
			agents: readView(kinds.agents,
				managedObject{namespace: "team-a", name: "mine", id: "agent_mine", ready: true},
				managedObject{namespace: "team-a", name: "out", id: "agent_out"},
				managedObject{namespace: "team-a", name: "adopted", id: "agent_theirs", ready: true},
				managedObject{namespace: "team-a", name: "tied", id: "agent_tied", ready: true},
				managedObject{namespace: "team-a", name: "fresh", id: "agent_fresh"},
				managedObject{namespace: "team-a", name: "unmade"},
				managedObject{namespace: "team-a", name: "going", id: "agent_mine", ready: true, deleting: true},
				managedObject{namespace: "team-a", name: "listed", id: "agent_listed"},
				managedObject{namespace: "team-a", name: "console", id: "agent_b", ready: true},
				managedObject{namespace: "team-b", name: "theirs", id: "agent_theirs", ready: true}),
			environments: readView(kinds.environments,
				managedObject{namespace: "team-a", name: "mine", id: "env_mine", ready: true},
				managedObject{namespace: "team-a", name: "adopted", id: "env_platform", ready: true},
				managedObject{namespace: "team-a", name: "listed", id: "env_a"},
				managedObject{namespace: "platform", name: "shared", id: "env_platform", ready: true},
				managedObject{namespace: "platform", name: "private", id: "env_private", ready: true}),
			held: map[claimKey]store.Claim{}, ties: map[claimKey]bool{{store.ClaimAgent, "agent_tied"}: true}, current: true,
		}
		for _, c := range []store.Claim{claim(store.ClaimAgent, "agent_mine", "team-a"), claim(store.ClaimAgent, "agent_out", "team-a"),
			claim(store.ClaimAgent, "agent_theirs", "team-b"), claim(store.ClaimAgent, "agent_b", "team-a"),
			claim(store.ClaimEnvironment, "env_mine", "team-a"), claim(store.ClaimEnvironment, "env_platform", "platform")} {
			r.held[claimKey{c.Kind, c.ID}] = c
		}
		return r
	}
	state := func(s kindState) func(*references) {
		return func(r *references) { r.agents = kindView{kind: kinds.agents, state: s} }
	}
	for _, tc := range []struct {
		name, ns, agent, environment string
		own                          bool // team-a may reference its own Environments
		change                       func(*references)
		wantAgent, wantEnv           string
		reason, text                 string
		held                         bool
	}{
		{name: "claimed by the namespace", agent: "mine", environment: "mine", own: true, wantAgent: "agent_mine", wantEnv: "env_mine"},
		{name: "claimed, and not Ready now", agent: "out", environment: "env_a", wantAgent: "agent_out", wantEnv: "env_a"},
		{name: "its own namespace spelled out", agent: "agent_a1", environment: "team-a/mine", own: true, wantAgent: "agent_a1", wantEnv: "env_mine"},
		{name: "an Environment of its own, with no right to", agent: "agent_a1", environment: "mine", reason: ReasonIDNotAllowed, text: ownRefused},
		{name: "one of its own namespace spelled out, with no right to", agent: "agent_a1", environment: "team-a/mine", reason: ReasonIDNotAllowed, text: ownRefused},
		{name: "one of its own whose ID the operator lists, with no right to", agent: "agent_a1", environment: "listed", reason: ReasonIDNotAllowed, text: ownRefused},
		{name: "one of its own spelled out whose ID the operator lists, with no right to", agent: "agent_a1", environment: "team-a/listed", reason: ReasonIDNotAllowed, text: ownRefused},
		{name: "one of its own with no right to says nothing of whether it exists", agent: "agent_a1", environment: "gone", reason: ReasonIDNotAllowed, text: ownRefused},
		{name: "neither references nor its own Environments", ns: "team-c", agent: "mine", environment: "mine", reason: ReasonIDNotAllowed,
			text: "does not let this namespace use agent references (spec.agentRef); reference its own Environments (spec.environmentRef)."},
		{name: "the right to its own Environments gives no ID it does not hold", agent: "agent_a1", environment: "adopted", own: true,
			reason: ReasonIDClaimed, text: "does not hold the ID of the object named by spec.environmentRef:"},
		{name: "the right to its own Environments gives none of another namespace", agent: "agent_a1", environment: "platform/private", own: true,
			reason: ReasonIDNotAllowed, text: "does not let this namespace reference the object named by spec.environmentRef."},
		{name: "an Environment the operator grants needs no claim", agent: "agent_a1", environment: "platform/shared", wantAgent: "agent_a1", wantEnv: "env_platform"},
		{name: "IDs the operator lists need no claim", agent: "listed", environment: "listed", own: true, wantAgent: "agent_listed", wantEnv: "env_a"},
		{name: "an ID the operator lists for another alone, though claimed", agent: "console", environment: "env_a",
			reason: ReasonIDClaimed, text: "does not hold the ID of the object named by spec.agentRef:"},
		{name: "no agentReferences", ns: "team-c", agent: "mine", environment: "env_c",
			reason: ReasonIDNotAllowed, text: "does not let this namespace use agent references (spec.agentRef)."},
		{name: "an Environment of another namespace not granted", agent: "agent_a1", environment: "platform/private",
			reason: ReasonIDNotAllowed, text: "does not let this namespace reference the object named by spec.environmentRef."},
		{name: "one not granted says nothing of whether it exists", agent: "agent_a1", environment: "platform/no-such",
			reason: ReasonIDNotAllowed, text: "does not let this namespace reference the object named by spec.environmentRef."},
		{name: "adopted from another namespace", agent: "adopted", environment: "env_a",
			reason: ReasonIDClaimed, text: "does not hold the ID of the object named by spec.agentRef:"},
		{name: "both adopted", agent: "adopted", environment: "adopted", own: true,
			reason: ReasonIDClaimed, text: "named by spec.agentRef, spec.environmentRef:"},
		{name: "a tie", agent: "tied", environment: "env_a", reason: ReasonIDClaimed, text: "or several carry it and the add-on cannot tell which was the first."},
		{name: "never Ready", agent: "fresh", environment: "env_a", reason: ReasonReferenceNotReady,
			text: "spec.agentRef names the Agent fresh, which has not been Ready with the ID it has now."},
		{name: "no external name", agent: "unmade", environment: "env_a", reason: ReasonReferenceNotReady,
			text: "spec.agentRef names the Agent unmade, whose external name is not an agent ID yet."},
		{name: "being deleted", agent: "going", environment: "env_a", reason: ReasonReferenceNotReady, text: "the Agent going, which is being deleted."},
		{name: "not there", agent: "no-such", environment: "env_a", reason: ReasonReferenceNotReady, text: "the Agent no-such, which does not exist."},
		{name: "another namespace's of the same name is not there", agent: "theirs", environment: "env_a", reason: ReasonReferenceNotReady,
			text: "the Agent theirs, which does not exist."},
		{name: "neither there", agent: "no-such", environment: "gone", own: true, reason: ReasonReferenceNotReady,
			text: "the Agent no-such, which does not exist. spec.environmentRef names the Environment gone, which does not exist."},
		{name: "a claim before an object that is not ready", agent: "adopted", environment: "gone", own: true, reason: ReasonIDClaimed, text: "named by spec.agentRef:"},
		{name: "a kind not installed", agent: "mine", environment: "env_a", change: state(kindAbsent), reason: ReasonReferenceNotReady,
			text: "the provider's kinds are not installed: the cluster has no CustomResourceDefinition agents.managedagents.anthropic.m.agentkourier.dev."},
		{name: "a kind denied", agent: "mine", environment: "env_a", change: state(kindDenied), reason: ReasonReferenceNotReady,
			text: "denies the add-on the right to read the provider's kinds", held: true},
		{name: "a kind not served", agent: "mine", environment: "env_a", change: state(kindUnserved), reason: ReasonReferenceNotReady,
			text: "at the version the add-on reads, v1alpha1", held: true},
		{name: "a kind not read yet", agent: "mine", environment: "env_a", change: state(kindSyncing), reason: ReasonReferenceNotReady,
			text: "has not read yet", held: true},
		{name: "a kind not read yet beside an object that is gone", agent: "mine", environment: "gone", own: true, change: state(kindUnanswered),
			reason: ReasonReferenceNotReady, text: "has not read yet"},
		{name: "claims that cannot be read", agent: "fresh", environment: "env_a", change: func(r *references) { r.current = false },
			reason: ReasonReferenceNotReady, text: "cannot read which namespace holds its ID", held: true},
		{name: "a claim last read, and claims that cannot be read now", agent: "mine", environment: "env_a",
			change: func(r *references) { r.current = false }, wantAgent: "agent_mine", wantEnv: "env_a"},
		{name: "another's claim last read, and claims that cannot be read now", agent: "adopted", environment: "env_a",
			change: func(r *references) { r.current = false }, reason: ReasonIDClaimed, text: "does not hold the ID", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs := base()
			if tc.change != nil {
				tc.change(&refs)
			}
			ns := tc.ns
			if ns == "" {
				ns = "team-a"
			}
			allow := allow
			if tc.own {
				allow = allowOwn
			}
			sp := refSpec(tc.agent, tc.environment)
			sp["turnLimits"] = map[string]any{"maxListCost": "20", "timeout": "60m"}
			sel := selectServed([]*unstructured.Unstructured{object(ns, "one", t0, sp)}, allow, refs, false, 100, nil)
			v := sel.verdicts[ns+"/one"]
			if v.reason != tc.reason || !strings.Contains(v.message, tc.text) || v.held != tc.held {
				t.Fatalf("verdict %q %q, held %v; want %q with %q, held %v", v.reason, v.message, v.held, tc.reason, tc.text, tc.held)
			}
			got, served := sel.served[ns+"/one"]
			if served != (tc.reason == "") || got.AgentID != tc.wantAgent || got.EnvironmentID != tc.wantEnv {
				t.Fatalf("served %v on agent %q in %q, want %q in %q", served, got.AgentID, got.EnvironmentID, tc.wantAgent, tc.wantEnv)
			}
			if want := (TurnLimits{MaxListCostCents: 2000, Timeout: time.Hour}); served && got.Limits != want {
				t.Fatalf("served with limits %+v, want %+v", got.Limits, want)
			}
			for _, secret := range []string{"agent_", "env_", "team-b", "platform"} {
				if strings.Contains(v.message, secret) {
					t.Fatalf("the message %q shows %q", v.message, secret)
				}
			}
		})
	}
}

// A granted Environment that is not there is named with the namespace the spec names it in.
func TestAGrantedReferenceIsNamedWithItsNamespace(t *testing.T) {
	kinds := newProvider(nil, nil, nil)
	refs := references{agents: readView(kinds.agents), environments: readView(kinds.environments), current: true}
	sel := selectServed([]*unstructured.Unstructured{object("team-a", "one", t0, refSpec("agent_a1", "platform/shared"))},
		allowlist(t, referencesAllowlist).Current(), refs, false, 100, nil)
	want := "spec.environmentRef names the Environment shared in the namespace platform, which does not exist."
	if v := sel.verdicts["team-a/one"]; v.reason != ReasonReferenceNotReady || v.message != want {
		t.Fatalf("verdict %q %q, want %q %q", v.reason, v.message, ReasonReferenceNotReady, want)
	}
}

// An agent that holds a place, and whose references cannot be read now, or give an ID that is not Ready yet, keeps it: an
// agent that waits for one is not served in it. So does one that the last leader left waiting for a reference, for as
// long as the reference cannot be read. One that holds none, or whose reference is gone or a tie, takes none.
func TestAnAgentHeldBackKeepsItsPlace(t *testing.T) {
	allow := allowlist(t, referencesAllowlist).Current()
	kinds := newProvider(nil, nil, nil)
	referencing := object("team-a", "referencing", t0.Add(time.Hour), refSpec("mine", "env_a"))
	waiting := object("team-a", "waiting", t0, spec("agent_a1", "env_a"))
	objs := []*unstructured.Unstructured{referencing, waiting}
	holding := map[string]seat{"team-a/referencing": {uid: referencing.GetUID()}}
	waited := map[string]seat{"team-a/referencing": {uid: referencing.GetUID(), waiting: true}}
	for _, tc := range []struct {
		name    string
		state   kindState
		holding map[string]seat
		want    string // the waiting agent's reason
		held    bool   // the referencing agent's
		tied    bool
	}{
		{"held back in its place", kindSyncing, holding, ReasonAgentLimitReached, true, false},
		{"held back with no place", kindSyncing, nil, "", true, false},
		{"left waiting by the last leader", kindSyncing, waited, ReasonAgentLimitReached, true, false},
		{"left waiting by the last leader, and gone", kindAbsent, waited, "", false, false},
		{"left waiting by the last leader, and an ID not Ready yet", kindRead, waited, "", false, false},
		{"gone", kindAbsent, holding, "", false, false},
		{"an ID not Ready yet, in its place", kindRead, holding, ReasonAgentLimitReached, false, false},
		{"an ID not Ready yet, with no place", kindRead, nil, "", false, false},
		{"a tie", kindRead, holding, "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs := references{agents: kindView{kind: kinds.agents, state: tc.state}, environments: readView(kinds.environments), current: true,
				ties: map[claimKey]bool{{store.ClaimAgent, "agent_new"}: tc.tied}}
			if tc.state == kindRead {
				refs.agents = readView(kinds.agents, managedObject{namespace: "team-a", name: "mine", id: "agent_new"})
			}
			sel := selectServed(objs, allow, refs, false, 1, tc.holding)
			if got := sel.verdicts["team-a/waiting"].reason; got != tc.want {
				t.Fatalf("the waiting agent's reason = %q, want %q", got, tc.want)
			}
			if v, want := sel.verdicts["team-a/referencing"], tc.want != ""; v.placed != want || v.held != tc.held {
				t.Fatalf("placed = %v, held = %v, want %v, %v", v.placed, v.held, want, tc.held)
			}
		})
	}
}

// What an agent was last served on may be kept while the allowlist lists its IDs, or the namespace claims them and may
// reference its own objects of the kind, or the operator grants the Environment, and, for a defined agent, while it may be
// defined.
func TestWhatAnAgentMayKeep(t *testing.T) {
	kinds := newProvider(nil, nil, nil)
	refs := references{
		agents:       readView(kinds.agents),
		environments: readView(kinds.environments, managedObject{namespace: "platform", name: "shared", id: "env_new"}),
		held: map[claimKey]store.Claim{
			{store.ClaimAgent, "agent_mine"}:     {Namespace: "team-a"},
			{store.ClaimAgent, "agent_theirs"}:   {Namespace: "team-b"},
			{store.ClaimAgent, "agent_b"}:        {Namespace: "team-a"},
			{store.ClaimEnvironment, "env_mine"}: {Namespace: "team-a"},
		},
		checks: true,
	}
	defined := func(model, server string) *Definition {
		return &Definition{Model: Model{ID: model}, MCPServers: []MCPServer{{Name: "x", URL: server}}}
	}
	env := func(namespace, name string) types.NamespacedName {
		return types.NamespacedName{Namespace: namespace, Name: name}
	}
	noReferences := strings.Replace(referencesAllowlist, `"agentReferences"`, `"agentDefinitions"`, 1)
	for _, tc := range []struct {
		name, allow string
		agent       Agent
		want        bool
	}{
		{"IDs listed", referencesAllowlist, Agent{AgentID: "agent_a1", EnvironmentID: "env_a", VaultIDs: []string{"vlt_a1"}}, true},
		{"an agent not listed", referencesAllowlist, Agent{AgentID: "agent_x", EnvironmentID: "env_a"}, false},
		{"an environment not listed", referencesAllowlist, Agent{AgentID: "agent_a1", EnvironmentID: "env_x"}, false},
		{"a vault not listed", referencesAllowlist, Agent{AgentID: "agent_a1", EnvironmentID: "env_a", VaultIDs: []string{"vlt_a1", "vlt_x"}}, false},
		{"IDs claimed", ownEnvironments(referencesAllowlist), Agent{AgentID: "agent_mine", EnvironmentID: "env_mine", EnvironmentRef: env("team-a", "mine")}, true},
		{"an environment claimed, and no more ownEnvironmentRefs", referencesAllowlist, Agent{AgentID: "agent_a1", EnvironmentID: "env_mine", EnvironmentRef: env("team-a", "mine")}, false},
		{"an environment of its own that is listed, and no more ownEnvironmentRefs", referencesAllowlist, Agent{AgentID: "agent_a1", EnvironmentID: "env_a", EnvironmentRef: env("team-a", "listed")}, true},
		{"a referenced agent not read", ownEnvironments(referencesAllowlist), Agent{AgentID: "agent_mine", Referenced: true, EnvironmentID: "env_mine"}, true},
		{"an agent claimed, and no more agentReferences", noReferences, Agent{AgentID: "agent_mine", EnvironmentID: "env_a"}, false},
		{"an agent another claims", referencesAllowlist, Agent{AgentID: "agent_theirs", EnvironmentID: "env_a"}, false},
		{"an agent claimed, and listed for another alone", referencesAllowlist, Agent{AgentID: "agent_b", EnvironmentID: "env_a"}, false},
		{"an Environment granted", referencesAllowlist, Agent{AgentID: "agent_a1", EnvironmentID: "env_new", EnvironmentRef: env("platform", "shared")}, true},
		{"an Environment granted, whose ID is another now", referencesAllowlist, Agent{AgentID: "agent_a1", EnvironmentID: "env_old", EnvironmentRef: env("platform", "shared")}, true},
		{"an Environment not granted", referencesAllowlist, Agent{AgentID: "agent_a1", EnvironmentID: "env_private", EnvironmentRef: env("platform", "private")}, false},
		{"an Environment of its own, whose ID is not claimed", ownEnvironments(referencesAllowlist), Agent{AgentID: "agent_a1", EnvironmentID: "env_x", EnvironmentRef: env("team-a", "mine")}, false},
		{"a defined agent", teamAAllowlist, Agent{EnvironmentID: "env_a", Definition: defined("claude-opus-5-5", "https://mcp.example.com/x")}, true},
		{"a model not listed", teamAAllowlist, Agent{EnvironmentID: "env_a", Definition: defined("claude-haiku-4-5", "https://mcp.example.com/x")}, false},
		{"a host not listed", teamAAllowlist, Agent{EnvironmentID: "env_a", Definition: defined("claude-opus-5-5", "https://mcp.example.org/x")}, false},
		{"a namespace not named", `{"team-b": {"agentIds": ["agent_b"]}}`, Agent{AgentID: "agent_a1", EnvironmentID: "env_a"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.agent.Namespace = "team-a"
			if got := refs.mayKeep(tc.agent, allowlist(t, tc.allow).Current()); got != tc.want {
				t.Fatalf("mayKeep = %v, want %v", got, tc.want)
			}
		})
	}
}

// What the provider's informers keep of an object is what the add-on reads, and no more: its spec and the rest of its
// status and metadata are dropped, and a second pass changes nothing.
func TestSlimManagedKeepsWhatIsRead(t *testing.T) {
	obj := managed("Agent", "team-a", "supervisor", "agent_x1", true)
	obj.SetResourceVersion("7")
	obj.SetLabels(map[string]string{"a": "b"})
	obj.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "crossplane"}})
	annotations := obj.GetAnnotations()
	annotations["kubectl.kubernetes.io/last-applied-configuration"] = "{}"
	obj.SetAnnotations(annotations)
	obj.Object["spec"] = map[string]any{"forProvider": map[string]any{"system": "long"}}
	status := obj.Object["status"].(map[string]any)
	status["atProvider"] = map[string]any{"id": "agent_other"}
	status["conditions"] = append(status["conditions"].([]any), map[string]any{"type": "Synced", "status": "True"})
	want := managed("Agent", "team-a", "supervisor", "agent_x1", true)
	want.SetResourceVersion("7")
	var got any = obj
	for range 2 {
		var err error
		if got, err = slimManaged(got); err != nil {
			t.Fatal(err)
		}
		if u := got.(*unstructured.Unstructured); !equalObjects(u, want) {
			t.Fatalf("kept %v, want %v", u.Object, want.Object)
		}
	}
}

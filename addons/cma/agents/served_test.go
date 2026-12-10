package agents

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
	"github.com/agentkourier/agent-kourier/addons/cma/config"
)

// Digests of fake tokens, as a team would put them in its ClaudeManagedAgent.
const (
	digestA = "sha256:" + "aa00000000000000000000000000000000000000000000000000000000000000"
	digestB = "sha256:" + "bb00000000000000000000000000000000000000000000000000000000000000"
)

// t0 is the creation time of the oldest test object.
var t0 = time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)

// object is a ClaudeManagedAgent ns/name, made at created, with spec; uid and generation are derived from the name.
func object(ns, name string, created time.Time, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": v1alpha1.APIVersion, "kind": v1alpha1.Kind, "spec": spec}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(types.UID("uid-" + ns + "-" + name))
	u.SetGeneration(1)
	u.SetCreationTimestamp(metav1.NewTime(created))
	return u
}

// spec is a valid spec on agent, in environment, with vaults, called with digestA.
func spec(agent, environment string, vaults ...string) map[string]any {
	s := map[string]any{"agentId": agent, "environmentId": environment, "callerTokenDigests": []any{digestA}}
	if len(vaults) > 0 {
		v := make([]any, len(vaults))
		for i, id := range vaults {
			v[i] = id
		}
		s["vaultIds"] = v
	}
	return s
}

// allowlist writes content as an allowlist file and loads it.
func allowlist(t *testing.T, content string) *config.Allowlist {
	t.Helper()
	path := filepath.Join(t.TempDir(), "allowlist.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := config.LoadAllowlist(path)
	if err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}
	return a
}

const teamAAllowlist = `{"team-a": {"agentIds": ["agent_a1", "agent_a2"], "environmentIds": ["env_a"], "vaultIds": ["vlt_a1"],
		"agentDefinitions": {"models": ["claude-opus-5-5"], "mcpServerHosts": ["mcp.example.com"]}},
	"team-b": {"agentIds": ["agent_b"], "environmentIds": ["env_b"]}}`

// Each object is decided alone: an accepted one is served, and one that does not validate, names an ID the allowlist
// does not give its namespace, or is in a namespace the allowlist does not name is refused with a reason and a message
// that names fields and never an ID.
func TestSelectServedDecidesEachObjectAlone(t *testing.T) {
	allow := allowlist(t, teamAAllowlist).Current()
	for _, tc := range []struct {
		name         string
		obj          *unstructured.Unstructured
		reason, text string
	}{
		{"accepted", object("team-a", "one", t0, spec("agent_a1", "env_a", "vlt_a1")), "", ""},
		{"a namespace the allowlist does not name", object("team-z", "one", t0, spec("agent_a1", "env_a")),
			ReasonIDNotAllowed, "does not name this namespace"},
		{"an agent of another namespace", object("team-b", "one", t0, spec("agent_a1", "env_b")),
			ReasonIDNotAllowed, "the ID in spec.agentId."},
		{"an environment and a vault not allowed", object("team-a", "two", t0, spec("agent_a2", "env_b", "vlt_a1", "vlt_other")),
			ReasonIDNotAllowed, "the ID in spec.environmentId, spec.vaultIds[1]."},
		{"no digest", object("team-a", "three", t0, map[string]any{"agentId": "agent_a1", "environmentId": "env_a"}),
			ReasonInvalidSpec, "spec.callerTokenDigests: required"},
		{"a field of the wrong type", object("team-a", "four", t0, map[string]any{"agentId": 7, "environmentId": "env_a",
			"callerTokenDigests": []any{digestA}}), ReasonInvalidSpec, "a field holds a value of the wrong type"},
		{"a defined agent", object("team-a", "five", t0, definedSpec(modelOK, "https://"+hostOK+"/mcp", "https://MCP.Example.com:8443")), "", ""},
		{"a defined agent in a namespace without agentDefinitions", object("team-b", "five", t0, map[string]any{"agent": definedSpec(modelOK)["agent"],
			"environmentId": "env_b", "callerTokenDigests": []any{digestA}}), ReasonIDNotAllowed,
			"does not let this namespace define agents (spec.agent)."},
		{"a defined agent on a model not listed", object("team-a", "five", t0, definedSpec(modelOther)), ReasonIDNotAllowed,
			"does not let this namespace use the model in spec.agent.model.id."},
		{"a defined agent on hosts not listed", object("team-a", "five", t0, definedSpec(modelOK, "https://"+hostOK, "https://evil.example.com/mcp",
			"https://mcp.example.com.evil.example.com")), ReasonIDNotAllowed,
			"does not let this namespace use the host of spec.agent.mcpServers[1].url, spec.agent.mcpServers[2].url."},
		{"a defined agent with every refusal", object("team-a", "five", t0, func() map[string]any {
			s := definedSpec(modelOther, "https://evil.example.com")
			s["environmentId"] = "env_b"
			return s
		}()), ReasonIDNotAllowed,
			"does not let this namespace use the model in spec.agent.model.id; use the host of spec.agent.mcpServers[0].url; name the ID in spec.environmentId."},
		{"a defined agent that is not valid", object("team-a", "six", t0, map[string]any{"agent": map[string]any{},
			"environmentId": "env_a", "callerTokenDigests": []any{digestA}}), ReasonInvalidSpec, "spec.agent.model: required."},
		// References are not served yet: a resource that sets one is refused as one naming an ID not listed.
		{"an agent reference", object("team-a", "seven", t0, map[string]any{"agentRef": map[string]any{"name": "supervisor"},
			"environmentId": "env_a", "callerTokenDigests": []any{digestA}}), ReasonIDNotAllowed, "the ID in spec.agentId."},
		{"an environment reference", object("team-a", "seven", t0, map[string]any{"agentId": "agent_a1",
			"environmentRef": map[string]any{"name": "sre"}, "callerTokenDigests": []any{digestA}}), ReasonIDNotAllowed,
			"the ID in spec.environmentId."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			good := object("team-a", "neighbour", t0.Add(time.Hour), spec("agent_a1", "env_a"))
			sel := selectServed([]*unstructured.Unstructured{tc.obj, good}, allow, false, 100, nil)
			key := tc.obj.GetNamespace() + "/" + tc.obj.GetName()
			v := sel.verdicts[key]
			if v.reason != tc.reason || !strings.Contains(v.message, tc.text) {
				t.Fatalf("verdict %q %q, want %q with %q", v.reason, v.message, tc.reason, tc.text)
			}
			if _, served := sel.served[key]; served != (tc.reason == "") {
				t.Fatalf("served %v, want %v", served, tc.reason == "")
			}
			if _, ok := sel.served["team-a/neighbour"]; !ok {
				t.Fatal("the other agent is not served")
			}
			for _, id := range []string{"agent_a1", "agent_a2", "env_a", "env_b", "vlt_a1", "vlt_other", modelOther, "evil.example.com"} {
				if strings.Contains(v.message, id) {
					t.Fatalf("the message %q shows the ID %s", v.message, id)
				}
			}
		})
	}
}

// The served agent carries what its spec names, its digests sorted.
func TestSelectServedKeepsTheSpec(t *testing.T) {
	obj := object("team-a", "one", t0, spec("agent_a1", "env_a", "vlt_a1"))
	obj.Object["spec"].(map[string]any)["callerTokenDigests"] = []any{digestB, digestA}
	sel := selectServed([]*unstructured.Unstructured{obj}, allowlist(t, teamAAllowlist).Current(), false, 100, nil)
	got := sel.served["team-a/one"]
	if got.AgentID != "agent_a1" || got.EnvironmentID != "env_a" || len(got.VaultIDs) != 1 || got.UID != obj.GetUID() ||
		len(got.Digests) != 2 || got.Digests[0] != digestA || got.Key() != "team-a/one" {
		t.Fatalf("served %+v", got)
	}
}

// The turn limits are served as cents and a duration; an agent without them has none.
func TestSelectServedReadsTheTurnLimits(t *testing.T) {
	limited := spec("agent_a1", "env_a")
	limited["turnLimits"] = map[string]any{"maxListCost": "20.5", "timeout": "60m"}
	timed := spec("agent_a1", "env_a")
	timed["turnLimits"] = map[string]any{"timeout": "1m"}
	objs := []*unstructured.Unstructured{
		object("team-a", "limited", t0, limited),
		object("team-a", "timed", t0, timed),
		object("team-a", "unlimited", t0, spec("agent_a1", "env_a")),
	}
	sel := selectServed(objs, allowlist(t, teamAAllowlist).Current(), false, 100, nil)
	for key, want := range map[string]TurnLimits{
		"team-a/limited":   {MaxListCostCents: 2050, Timeout: time.Hour},
		"team-a/timed":     {Timeout: time.Minute},
		"team-a/unlimited": {},
	} {
		if got, ok := sel.served[key]; !ok || got.Limits != want {
			t.Errorf("%s served %v with limits %+v, want %+v", key, ok, got.Limits, want)
		}
	}
}

// Past the cap the oldest are served and the rest are AgentLimitReached; the single agent takes the first place.
func TestSelectServedServesTheOldestUpToTheCap(t *testing.T) {
	allow := allowlist(t, teamAAllowlist).Current()
	var objs []*unstructured.Unstructured
	for i := range 101 {
		// Made in reverse order of their names, so that the order is the creation time's and not the name's.
		objs = append(objs, object("team-a", fmt.Sprintf("agent-%03d", i), t0.Add(time.Duration(101-i)*time.Second), spec("agent_a1", "env_a")))
	}
	for _, tc := range []struct {
		legacy bool
		served int
	}{{false, 100}, {true, 99}} {
		sel := selectServed(objs, allow, tc.legacy, 100, nil)
		if len(sel.served) != tc.served {
			t.Fatalf("legacy %v: served %d, want %d", tc.legacy, len(sel.served), tc.served)
		}
		// The newest is agent-000; with the single agent, agent-001 too.
		for i := range 101 - tc.served {
			v := sel.verdicts[fmt.Sprintf("team-a/agent-%03d", i)]
			if v.reason != ReasonAgentLimitReached || !strings.Contains(v.message, "at most 100 agents") {
				t.Fatalf("legacy %v: agent-%03d verdict %q %q, want AgentLimitReached", tc.legacy, i, v.reason, v.message)
			}
		}
	}
	// An invalid object takes no place.
	objs = append(objs[:100], object("team-a", "zz-invalid", t0, map[string]any{}))
	if sel := selectServed(objs, allow, false, 100, nil); len(sel.served) != 100 {
		t.Fatalf("served %d with an invalid object, want 100", len(sel.served))
	}
}

// A message past the length is cut at a rune boundary and marked.
func TestCutKeepsRunesWhole(t *testing.T) {
	long := strings.Repeat("é", maxMessage) // two bytes each
	got := cut(long)
	if len(got) > maxMessage || !utf8.ValidString(got) || !strings.HasSuffix(got, ellipsis) {
		t.Fatalf("cut to %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if short := "spec.agentId: required."; cut(short) != short {
		t.Fatal("a short message was changed")
	}
}

// An agent served keeps its place at the cap: an older object accepted later, such as one the allowlist now allows,
// waits with AgentLimitReached, and takes the first place that frees.
func TestServedAgentsKeepTheirPlaces(t *testing.T) {
	allow := allowlist(t, teamAAllowlist).Current()
	older := object("team-a", "older", t0, spec("agent_a1", "env_a"))
	newer := object("team-a", "newer", t0.Add(time.Hour), spec("agent_a1", "env_a"))
	newest := object("team-a", "newest", t0.Add(2*time.Hour), spec("agent_a1", "env_a"))
	holding := map[string]types.UID{"team-a/newer": newer.GetUID(), "team-a/newest": newest.GetUID()}
	sel := selectServed([]*unstructured.Unstructured{older, newer, newest}, allow, false, 2, holding)
	if _, ok := sel.served["team-a/older"]; ok || sel.verdicts["team-a/older"].reason != ReasonAgentLimitReached {
		t.Fatalf("the older agent accepted later = %q, want it to wait with AgentLimitReached", sel.verdicts["team-a/older"].reason)
	}
	for _, key := range []string{"team-a/newer", "team-a/newest"} {
		if _, ok := sel.served[key]; !ok {
			t.Fatalf("%s lost its place", key)
		}
	}
	// A place held under another uid is not held: the object was re-made.
	holding["team-a/newest"] = "uid-of-an-earlier-object"
	if sel := selectServed([]*unstructured.Unstructured{older, newer, newest}, allow, false, 2, holding); sel.verdicts["team-a/newest"].reason != ReasonAgentLimitReached {
		t.Fatalf("a re-made agent kept its predecessor's place: %q", sel.verdicts["team-a/newest"].reason)
	}
	// The newest leaves: its place goes to the oldest that waits.
	delete(holding, "team-a/newest")
	sel = selectServed([]*unstructured.Unstructured{older, newer}, allow, false, 2, holding)
	if len(sel.served) != 2 {
		t.Fatalf("served %d, want the free place taken", len(sel.served))
	}
}

// When more agents hold places than the limit gives (it was lowered at a restart), the oldest of them keep theirs: an
// agent waiting, even older, takes none, and the newest holder waits.
func TestALoweredLimitKeepsTheOldestHolders(t *testing.T) {
	allow := allowlist(t, teamAAllowlist).Current()
	// Named against their age, so that only the creation time orders them.
	waiting := object("team-a", "a-waiting", t0, spec("agent_a1", "env_a"))
	oldest := object("team-a", "z-oldest", t0.Add(time.Hour), spec("agent_a1", "env_a"))
	middle := object("team-a", "y-middle", t0.Add(2*time.Hour), spec("agent_a1", "env_a"))
	newest := object("team-a", "b-newest", t0.Add(3*time.Hour), spec("agent_a1", "env_a"))
	holding := map[string]types.UID{}
	for _, o := range []*unstructured.Unstructured{oldest, middle, newest} {
		holding["team-a/"+o.GetName()] = o.GetUID()
	}
	sel := selectServed([]*unstructured.Unstructured{newest, waiting, middle, oldest}, allow, false, 2, holding)
	if got := slices.Sorted(maps.Keys(sel.served)); !slices.Equal(got, []string{"team-a/y-middle", "team-a/z-oldest"}) {
		t.Fatalf("served %v, want the two oldest holders", got)
	}
	for _, key := range []string{"team-a/b-newest", "team-a/a-waiting"} {
		if r := sel.verdicts[key].reason; r != ReasonAgentLimitReached {
			t.Fatalf("%s = %q, want %s", key, r, ReasonAgentLimitReached)
		}
	}
}

// An object being deleted is as good as gone: it is not served, and has no verdict, so no status is written to it.
func TestADeletedObjectIsGone(t *testing.T) {
	obj := object("team-a", "one", t0, spec("agent_a1", "env_a"))
	now := metav1.NewTime(t0.Add(time.Minute))
	obj.SetDeletionTimestamp(&now)
	sel := selectServed([]*unstructured.Unstructured{obj}, allowlist(t, teamAAllowlist).Current(), false, 100,
		map[string]types.UID{"team-a/one": obj.GetUID()})
	if _, ok := sel.served["team-a/one"]; ok {
		t.Fatal("an object being deleted is served")
	}
	if _, ok := sel.verdicts["team-a/one"]; ok {
		t.Fatal("an object being deleted has a verdict")
	}
}

// A message past the length is cut, at a rune boundary, before it reaches the status; one within it is whole.
func TestALongMessageIsCutInTheStatus(t *testing.T) {
	routed := &snapshot{routed: map[string]bool{}, url: func(string) string { return "" }}
	for _, tc := range []struct {
		name, message string
		whole         bool
	}{
		{"within", strings.Repeat("a", maxMessage), true},
		{"two-byte runes across the cut", strings.Repeat("é", maxMessage), false},
		{"one byte past", strings.Repeat("a", maxMessage+1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := verdict{namespace: "team-a", name: "one", reason: ReasonInvalidSpec, message: tc.message}
			got := desired(v, routed, status{}, metav1.NewTime(t0))
			msg := byType(got.conditions)[ConditionAccepted].Message
			if len(msg) > maxMessage || !utf8.ValidString(msg) {
				t.Fatalf("message of %d bytes, valid UTF-8 %v; want at most %d, whole runes", len(msg), utf8.ValidString(msg), maxMessage)
			}
			if whole := msg == tc.message; whole != tc.whole {
				t.Fatalf("message whole = %v, want %v", whole, tc.whole)
			}
			if !tc.whole && !strings.HasSuffix(msg, ellipsis) {
				t.Fatalf("a cut message does not end with %q", ellipsis)
			}
		})
	}
}

package agents

import (
	"fmt"
	"os"
	"path/filepath"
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

const teamAAllowlist = `{"team-a": {"agentIds": ["agent_a1", "agent_a2"], "environmentIds": ["env_a"], "vaultIds": ["vlt_a1"]},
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			good := object("team-a", "neighbour", t0.Add(time.Hour), spec("agent_a1", "env_a"))
			sel := selectServed([]*unstructured.Unstructured{tc.obj, good}, allow, false, 100)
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
			for _, id := range []string{"agent_a1", "agent_a2", "env_a", "env_b", "vlt_a1", "vlt_other"} {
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
	sel := selectServed([]*unstructured.Unstructured{obj}, allowlist(t, teamAAllowlist).Current(), false, 100)
	got := sel.served["team-a/one"]
	if got.AgentID != "agent_a1" || got.EnvironmentID != "env_a" || len(got.VaultIDs) != 1 || got.UID != obj.GetUID() ||
		len(got.Digests) != 2 || got.Digests[0] != digestA || got.Key() != "team-a/one" {
		t.Fatalf("served %+v", got)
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
		sel := selectServed(objs, allow, tc.legacy, 100)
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
	if sel := selectServed(objs, allow, false, 100); len(sel.served) != 100 {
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

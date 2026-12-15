package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agentkourier/agent-kourier/addons/cma/api/v1alpha1"
)

// writeAllowlist writes content to a file of its own and returns its path.
func writeAllowlist(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "allowlist.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// rewrite replaces the file at path with content, as a test's edit of a mounted ConfigMap.
func rewrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ids is a JSON list of n distinct IDs, each prefix and its number.
func ids(prefix string, n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%q", fmt.Sprintf("%s%d", prefix, i))
	}
	return "[" + strings.Join(out, ",") + "]"
}

// long is an ID of n bytes: prefix and then letters.
func long(prefix string, n int) string { return prefix + strings.Repeat("a", n-len(prefix)) }

// longHost is a lower-case DNS name of n bytes: labels of at most 63 letters, joined by dots.
func longHost(n int) string {
	var b strings.Builder
	for b.Len() < n {
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strings.Repeat("a", min(63, n-b.Len())))
	}
	return b.String()
}

// defining is an allowlist of team-a alone, whose agentDefinitions is definitions.
func defining(definitions string) string {
	return `{"team-a": {"agentDefinitions": ` + definitions + `}}`
}

// referencing is an allowlist of team-a alone, whose agentReferences is references.
func referencing(references string) string {
	return `{"team-a": {"agentReferences": ` + references + `}}`
}

// envRefs is an allowlist of team-a alone, whose environmentRefs is refs.
func envRefs(refs string) string {
	return `{"team-a": {"environmentRefs": ` + refs + `}}`
}

// ownEnvRefs is an allowlist of team-a alone, whose ownEnvironmentRefs is value.
func ownEnvRefs(value string) string {
	return `{"team-a": {"ownEnvironmentRefs": ` + value + `}}`
}

// refList is a JSON list of n distinct environment references, each in namespace and named prefix and its number.
func refList(namespace, prefix string, n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(`{"namespace": %q, "name": "%s%d"}`, namespace, prefix, i)
	}
	return "[" + strings.Join(out, ",") + "]"
}

// namespaces is an allowlist of n namespaces, each with an empty entry.
func namespaces(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(`"team-%d":{}`, i)
	}
	return "{" + strings.Join(out, ",") + "}"
}

func TestAllowlistParses(t *testing.T) {
	a, err := LoadAllowlist(writeAllowlist(t, `{
		"team-a": {"agentIds": ["agent_011a", "agent_011b"], "environmentIds": ["env_011a"], "vaultIds": ["vlt_011a"]},
		"team-b": {"agentIds": ["agent_011c"]},
		"team-c": {}
	}`))
	if err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}
	cur := a.Current()
	if cur.Len() != 3 {
		t.Fatalf("Len = %d, want 3", cur.Len())
	}
	teamA, ok := cur.Namespace("team-a")
	if !ok {
		t.Fatal("team-a is not in the allowlist")
	}
	for _, tc := range []struct {
		name string
		got  bool
		want bool
	}{
		{"team-a agent_011a", teamA.AllowsAgent("agent_011a"), true},
		{"team-a agent_011b", teamA.AllowsAgent("agent_011b"), true},
		{"team-a agent_011c, team-b's", teamA.AllowsAgent("agent_011c"), false},
		{"team-a env_011a", teamA.AllowsEnvironment("env_011a"), true},
		{"team-a env_011b", teamA.AllowsEnvironment("env_011b"), false},
		{"team-a vlt_011a", teamA.AllowsVault("vlt_011a"), true},
		{"team-a vlt_011b", teamA.AllowsVault("vlt_011b"), false},
		{"team-a an agent ID as a vault", teamA.AllowsVault("agent_011a"), false},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: allowed %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	teamB, _ := cur.Namespace("team-b")
	if !teamB.AllowsAgent("agent_011c") || teamB.AllowsEnvironment("env_011a") || teamB.AllowsVault("vlt_011a") {
		t.Errorf("team-b = %+v, want agent_011c alone", teamB)
	}
	if teamC, ok := cur.Namespace("team-c"); !ok || teamC.AllowsAgent("") {
		t.Errorf("team-c = %+v, %v: want an entry that allows nothing", teamC, ok)
	}
	if _, ok := cur.Namespace("team-d"); ok {
		t.Error("team-d, which the file does not name, is in the allowlist")
	}
}

// An empty allowlist is a valid one: it allows no namespace, and an operator may empty the file of a running add-on.
func TestEmptyAllowlist(t *testing.T) {
	for _, content := range []string{"{}", " {}\n"} {
		a, err := LoadAllowlist(writeAllowlist(t, content))
		if err != nil {
			t.Fatalf("%q: %v", content, err)
		}
		if a.Current().Len() != 0 {
			t.Errorf("%q: Len = %d, want 0", content, a.Current().Len())
		}
	}
}

// Each refusal is the whole error, so that none of them grows a copy of the file's contents.
func TestAllowlistRefused(t *testing.T) {
	const objectOf = "is not an object of agentIds, environmentIds, vaultIds, agentDefinitions, agentReferences, environmentRefs and ownEnvironmentRefs"
	const otherKey = "has a key other than agentIds, environmentIds, vaultIds, agentDefinitions, agentReferences, environmentRefs and ownEnvironmentRefs"
	const definitionsOf = "the allowlist's namespace 1: agentDefinitions is not an object of models and mcpServerHosts"
	const referencesOf = "the allowlist's namespace 1: agentReferences is not an object of models and mcpServerHosts"
	const refsOf = "the allowlist's namespace 1: environmentRefs is not a list of objects of namespace and name"
	const ownRefs = "names the namespace's own namespace: set ownEnvironmentRefs to true to let it reference its own Environments"
	const ownRefsOf = "the allowlist's namespace 1: ownEnvironmentRefs is not true or false"
	const refNamespaceShape = "is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"
	const refNameShape = "is not a resource name: lower-case letters, digits, '-' and '.', starting and ending with a letter or digit"
	const modelShape = "is not a model ID: lower-case letters, digits, '.' and '-', starting with a letter or digit"
	const hostShape = "is not a host name: a lower-case DNS name, with no scheme, port, path or wildcard"
	for _, tc := range []struct {
		name, content, want string
	}{
		{"empty file", "", "the allowlist is empty: write a JSON object of namespaces"},
		{"blank file", " \n", "the allowlist is empty: write a JSON object of namespaces"},
		{"not JSON", `{"team-a": {"agentIds": [agent_x]}}`, "the allowlist is not valid JSON (at byte 26)"},
		{"cut short", `{"team-a": {"agentIds": ["agent_x"]`, "the allowlist is not valid JSON: it ends early"},
		{"a list", `[{"team-a": {}}]`, "the allowlist is not a JSON object of namespaces"},
		{"null", `null`, "the allowlist is not a JSON object of namespaces"},
		{"a string", `"team-a"`, "the allowlist is not a JSON object of namespaces"},
		{"more after the object", `{} {}`, "the allowlist has more after its object"},
		{"more text after the object", `{} x`, "the allowlist is not valid JSON (at byte 4)"},
		{"namespace in capitals", `{"team-a": {}, "Team-B": {}}`,
			"the allowlist's namespace 2 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"namespace with a dot", `{"team.a": {}}`,
			"the allowlist's namespace 1 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"namespace ending with a dash", `{"team-": {}}`,
			"the allowlist's namespace 1 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"empty namespace", `{"": {}}`,
			"the allowlist's namespace 1 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"namespace of 64", `{"` + strings.Repeat("a", 64) + `": {}}`,
			"the allowlist's namespace 1 is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"namespace named twice", `{"team-a": {}, "team-b": {}, "team-a": {}}`, "the allowlist's namespace 3 repeats namespace 1"},
		{"entry a list", `{"team-a": []}`, "the allowlist's namespace 1 " + objectOf},
		{"entry null", `{"team-a": null}`, "the allowlist's namespace 1 " + objectOf},
		{"entry a string", `{"team-a": "agent_x"}`, "the allowlist's namespace 1 " + objectOf},
		{"unknown key", `{"team-a": {"agentIds": [], "modelIds": []}}`,
			"the allowlist's namespace 1 " + otherKey},
		{"key in other case", `{"team-a": {"AgentIds": []}}`, "the allowlist's namespace 1 " + otherKey},
		{"definitions key in other case", `{"team-a": {"AgentDefinitions": {"models": ["m"]}}}`, "the allowlist's namespace 1 " + otherKey},
		{"IDs not a list", `{"team-a": {"agentIds": "agent_x"}}`, "the allowlist's namespace 1: agentIds is not a list of strings"},
		{"IDs not strings", `{"team-a": {"environmentIds": [7]}}`, "the allowlist's namespace 1: environmentIds is not a list of strings"},
		{"empty ID", `{"team-a": {"agentIds": ["agent_x", ""]}}`, "the allowlist's namespace 1: agentIds entry 2 is empty"},
		{"null ID", `{"team-a": {"environmentIds": [null]}}`, "the allowlist's namespace 1: environmentIds entry 1 is empty"},
		{"ID repeated", `{"team-a": {"agentIds": ["agent_x", "agent_y", "agent_x"]}}`,
			"the allowlist's namespace 1: agentIds entry 3 repeats entry 1"},
		{"vault ID without the prefix", `{"team-a": {"vaultIds": ["vlt_a", "ghp_fake"]}}`,
			"the allowlist's namespace 1: vaultIds entry 2 is not a vault ID: vlt_ and then letters and digits"},
		{"vault ID that is only the prefix", `{"team-a": {"vaultIds": ["vlt_"]}}`,
			"the allowlist's namespace 1: vaultIds entry 1 is not a vault ID: vlt_ and then letters and digits"},
		{"vault ID with a dash", `{"team-a": {"vaultIds": ["vlt_a-b"]}}`,
			"the allowlist's namespace 1: vaultIds entry 1 is not a vault ID: vlt_ and then letters and digits"},
		{"vault ID with a trailing newline", `{"team-a": {"vaultIds": ["vlt_a\n"]}}`,
			"the allowlist's namespace 1: vaultIds entry 1 is not a vault ID: vlt_ and then letters and digits"},
		{"agent ID without the prefix", `{"team-a": {"agentIds": ["agent_x", "env_x"]}}`,
			"the allowlist's namespace 1: agentIds entry 2 is not an agent ID: agent_ and then letters and digits"},
		{"agent ID that is only the prefix", `{"team-a": {"agentIds": ["agent_"]}}`,
			"the allowlist's namespace 1: agentIds entry 1 is not an agent ID: agent_ and then letters and digits"},
		{"agent ID with a space", `{"team-a": {"agentIds": ["agent_a b"]}}`,
			"the allowlist's namespace 1: agentIds entry 1 is not an agent ID: agent_ and then letters and digits"},
		{"environment ID without the prefix", `{"team-a": {"environmentIds": ["agent_x"]}}`,
			"the allowlist's namespace 1: environmentIds entry 1 is not an environment ID: env_ and then letters and digits"},
		{"environment ID with an underscore", `{"team-a": {"environmentIds": ["env_a_b"]}}`,
			"the allowlist's namespace 1: environmentIds entry 1 is not an environment ID: env_ and then letters and digits"},
		{"definitions a list", defining(`[]`), definitionsOf},
		{"definitions null", defining(`null`), definitionsOf},
		{"definitions a string", defining(`"claude-sonnet-5-5"`), definitionsOf},
		{"definitions with an unknown key", defining(`{"models": ["m"], "tools": []}`),
			"the allowlist's namespace 1: agentDefinitions has a key other than models and mcpServerHosts"},
		{"definitions key in other case", defining(`{"Models": ["m"]}`),
			"the allowlist's namespace 1: agentDefinitions has a key other than models and mcpServerHosts"},
		{"definitions without models", defining(`{"mcpServerHosts": ["mcp.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.models is empty: name at least one model ID"},
		{"definitions empty", defining(`{}`), "the allowlist's namespace 1: agentDefinitions.models is empty: name at least one model ID"},
		{"models empty", defining(`{"models": []}`), "the allowlist's namespace 1: agentDefinitions.models is empty: name at least one model ID"},
		{"models null", defining(`{"models": null}`), "the allowlist's namespace 1: agentDefinitions.models is empty: name at least one model ID"},
		{"models not a list", defining(`{"models": "claude-sonnet-5-5"}`),
			"the allowlist's namespace 1: agentDefinitions.models is not a list of strings"},
		{"models not strings", defining(`{"models": [7]}`), "the allowlist's namespace 1: agentDefinitions.models is not a list of strings"},
		{"empty model", defining(`{"models": ["m", ""]}`), "the allowlist's namespace 1: agentDefinitions.models entry 2 is empty"},
		{"model repeated", defining(`{"models": ["a", "b", "a"]}`), "the allowlist's namespace 1: agentDefinitions.models entry 3 repeats entry 1"},
		{"model in capitals", defining(`{"models": ["Claude-sonnet-5-5"]}`), "the allowlist's namespace 1: agentDefinitions.models entry 1 " + modelShape},
		{"model starting with a dash", defining(`{"models": ["-claude"]}`), "the allowlist's namespace 1: agentDefinitions.models entry 1 " + modelShape},
		{"model starting with a dot", defining(`{"models": [".claude"]}`), "the allowlist's namespace 1: agentDefinitions.models entry 1 " + modelShape},
		{"model with an underscore", defining(`{"models": ["claude_sonnet"]}`), "the allowlist's namespace 1: agentDefinitions.models entry 1 " + modelShape},
		{"model with a wildcard", defining(`{"models": ["claude-*"]}`), "the allowlist's namespace 1: agentDefinitions.models entry 1 " + modelShape},
		{"model with a trailing newline", defining(`{"models": ["claude\n"]}`), "the allowlist's namespace 1: agentDefinitions.models entry 1 " + modelShape},
		{"hosts not a list", defining(`{"models": ["m"], "mcpServerHosts": "mcp.example.com"}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts is not a list of strings"},
		{"hosts not strings", defining(`{"models": ["m"], "mcpServerHosts": [{}]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts is not a list of strings"},
		{"empty host", defining(`{"models": ["m"], "mcpServerHosts": [""]}`), "the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 is empty"},
		{"host repeated", defining(`{"models": ["m"], "mcpServerHosts": ["a.example.com", "a.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 2 repeats entry 1"},
		{"host in capitals", defining(`{"models": ["m"], "mcpServerHosts": ["MCP.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host with a wildcard", defining(`{"models": ["m"], "mcpServerHosts": ["*.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host with a port", defining(`{"models": ["m"], "mcpServerHosts": ["mcp.example.com:443"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host with a scheme", defining(`{"models": ["m"], "mcpServerHosts": ["https://mcp.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host with a path", defining(`{"models": ["m"], "mcpServerHosts": ["mcp.example.com/mcp"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host with a trailing dot", defining(`{"models": ["m"], "mcpServerHosts": ["mcp.example.com."]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host with an empty label", defining(`{"models": ["m"], "mcpServerHosts": ["mcp..example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host label starting with a dash", defining(`{"models": ["m"], "mcpServerHosts": ["-mcp.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host label ending with a dash", defining(`{"models": ["m"], "mcpServerHosts": ["mcp-.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host label of 64", defining(`{"models": ["m"], "mcpServerHosts": ["` + strings.Repeat("a", 64) + `.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"host with an underscore", defining(`{"models": ["m"], "mcpServerHosts": ["mcp_a.example.com"]}`),
			"the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 " + hostShape},
		{"definitions refused in the second namespace", `{"team-a": {}, "team-b": {"agentDefinitions": {"models": []}}}`,
			"the allowlist's namespace 2: agentDefinitions.models is empty: name at least one model ID"},
		// agentReferences has agentDefinitions' shape and rules, and its refusals name it.
		{"references key in other case", `{"team-a": {"AgentReferences": {"models": ["m"]}}}`, "the allowlist's namespace 1 " + otherKey},
		{"references a list", referencing(`[]`), referencesOf},
		{"references null", referencing(`null`), referencesOf},
		{"references with an unknown key", referencing(`{"models": ["m"], "agentIds": []}`),
			"the allowlist's namespace 1: agentReferences has a key other than models and mcpServerHosts"},
		{"references without models", referencing(`{"mcpServerHosts": ["mcp.example.com"]}`),
			"the allowlist's namespace 1: agentReferences.models is empty: name at least one model ID"},
		{"references empty", referencing(`{}`), "the allowlist's namespace 1: agentReferences.models is empty: name at least one model ID"},
		{"references models not a list", referencing(`{"models": "claude-sonnet-5-5"}`),
			"the allowlist's namespace 1: agentReferences.models is not a list of strings"},
		{"references model repeated", referencing(`{"models": ["a", "a"]}`), "the allowlist's namespace 1: agentReferences.models entry 2 repeats entry 1"},
		{"references model in capitals", referencing(`{"models": ["Claude-sonnet-5-5"]}`), "the allowlist's namespace 1: agentReferences.models entry 1 " + modelShape},
		{"references empty host", referencing(`{"models": ["m"], "mcpServerHosts": [""]}`),
			"the allowlist's namespace 1: agentReferences.mcpServerHosts entry 1 is empty"},
		{"references host with a wildcard", referencing(`{"models": ["m"], "mcpServerHosts": ["*.example.com"]}`),
			"the allowlist's namespace 1: agentReferences.mcpServerHosts entry 1 " + hostShape},
		{"references host repeated", referencing(`{"models": ["m"], "mcpServerHosts": ["a.example.com", "a.example.com"]}`),
			"the allowlist's namespace 1: agentReferences.mcpServerHosts entry 2 repeats entry 1"},
		{"references refused beside good definitions", `{"team-a": {"agentDefinitions": {"models": ["m"]}, "agentReferences": {"models": []}}}`,
			"the allowlist's namespace 1: agentReferences.models is empty: name at least one model ID"},
		// environmentRefs: a list of {namespace, name}, each a namespace name and a resource name, none named twice.
		{"refs key in other case", `{"team-a": {"EnvironmentRefs": []}}`, "the allowlist's namespace 1 " + otherKey},
		{"refs an object", envRefs(`{"namespace": "platform", "name": "shared"}`), refsOf},
		{"refs a string", envRefs(`"platform/shared"`), refsOf},
		{"ref a string", envRefs(`["platform/shared"]`),
			"the allowlist's namespace 1: environmentRefs entry 1 is not an object of namespace and name"},
		{"ref null", envRefs(`[{"namespace": "platform", "name": "shared"}, null]`),
			"the allowlist's namespace 1: environmentRefs entry 2 is not an object of namespace and name"},
		{"ref with an unknown key", envRefs(`[{"namespace": "platform", "name": "shared", "kind": "Environment"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1 has a key other than namespace and name"},
		{"ref key in other case", envRefs(`[{"Namespace": "platform", "name": "shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1 has a key other than namespace and name"},
		{"ref without a namespace", envRefs(`[{"name": "shared"}]`), "the allowlist's namespace 1: environmentRefs entry 1 has no namespace"},
		{"ref with an empty namespace", envRefs(`[{"namespace": "", "name": "shared"}]`), "the allowlist's namespace 1: environmentRefs entry 1 has no namespace"},
		{"ref with a null namespace", envRefs(`[{"namespace": null, "name": "shared"}]`), "the allowlist's namespace 1: environmentRefs entry 1 has no namespace"},
		{"ref without a name", envRefs(`[{"namespace": "platform"}]`), "the allowlist's namespace 1: environmentRefs entry 1 has no name"},
		{"ref with an empty name", envRefs(`[{"namespace": "platform", "name": ""}]`), "the allowlist's namespace 1: environmentRefs entry 1 has no name"},
		{"ref namespace not a string", envRefs(`[{"namespace": 7, "name": "shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's namespace is not a string"},
		{"ref name not a string", envRefs(`[{"namespace": "platform", "name": ["shared"]}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's name is not a string"},
		{"ref namespace in capitals", envRefs(`[{"namespace": "Platform", "name": "shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's namespace " + refNamespaceShape},
		{"ref namespace with a dot", envRefs(`[{"namespace": "platform.a", "name": "shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's namespace " + refNamespaceShape},
		{"ref name in capitals", envRefs(`[{"namespace": "platform", "name": "Shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's name " + refNameShape},
		{"ref name with an underscore", envRefs(`[{"namespace": "platform", "name": "shared_env"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's name " + refNameShape},
		{"ref name with a slash", envRefs(`[{"namespace": "platform", "name": "platform/shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's name " + refNameShape},
		{"ref name starting with a dash", envRefs(`[{"namespace": "platform", "name": "-shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's name " + refNameShape},
		{"ref name ending with a dot", envRefs(`[{"namespace": "platform", "name": "shared."}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's name " + refNameShape},
		{"ref name with an empty label", envRefs(`[{"namespace": "platform", "name": "shared..env"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's name " + refNameShape},
		{"ref name with a trailing newline", envRefs(`[{"namespace": "platform", "name": "shared\n"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's name " + refNameShape},
		{"ref repeated", envRefs(`[{"namespace": "platform", "name": "a"}, {"namespace": "platform", "name": "b"}, {"name": "a", "namespace": "platform"}]`),
			"the allowlist's namespace 1: environmentRefs entry 3 repeats entry 1"},
		{"refs refused in the second namespace", `{"team-a": {}, "team-b": {"environmentRefs": [{"namespace": "platform"}]}}`,
			"the allowlist's namespace 2: environmentRefs entry 1 has no name"},
		// A namespace's own Environments are not granted by name: the namespace writes their external names itself.
		{"ref to the namespace's own namespace", envRefs(`[{"namespace": "platform", "name": "a"}, {"namespace": "team-a", "name": "shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 2 " + ownRefs},
		{"ref to its own namespace beside ownEnvironmentRefs", `{"team-a": {"ownEnvironmentRefs": true, "environmentRefs": [{"namespace": "team-a", "name": "shared"}]}}`,
			"the allowlist's namespace 1: environmentRefs entry 1 " + ownRefs},
		{"ref to its own namespace in the second namespace",
			`{"team-a": {"environmentRefs": [{"namespace": "team-b", "name": "shared"}]}, "team-b": {"environmentRefs": [{"namespace": "team-b", "name": "shared"}]}}`,
			"the allowlist's namespace 2: environmentRefs entry 1 " + ownRefs},
		// ownEnvironmentRefs is true or false, and nothing that could be read as one of them.
		{"own refs key in other case", `{"team-a": {"OwnEnvironmentRefs": true}}`, "the allowlist's namespace 1 " + otherKey},
		{"own refs a string", ownEnvRefs(`"true"`), ownRefsOf},
		{"own refs a number", ownEnvRefs(`1`), ownRefsOf},
		{"own refs null", ownEnvRefs(`null`), ownRefsOf},
		{"own refs a list", ownEnvRefs(`[true]`), ownRefsOf},
		{"own refs an object", ownEnvRefs(`{"name": "shared"}`), ownRefsOf},
		{"own refs refused in the second namespace", `{"team-a": {"ownEnvironmentRefs": true}, "team-b": {"ownEnvironmentRefs": "yes"}}`,
			"the allowlist's namespace 2: ownEnvironmentRefs is not true or false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadAllowlist(writeAllowlist(t, tc.content))
			if err == nil {
				t.Fatal("LoadAllowlist accepted it")
			}
			if err.Error() != tc.want {
				t.Errorf("error =\n%s\nwant\n%s", err, tc.want)
			}
		})
	}
}

// Each limit: a file at it is accepted, and one past it refused.
func TestAllowlistLimits(t *testing.T) {
	// padded is content followed by spaces up to n bytes, which JSON allows after the object.
	padded := func(content string, n int) string { return content + strings.Repeat(" ", n-len(content)) }
	small := `{"team-a": {"agentIds": ["agent_x"]}}`
	for _, tc := range []struct {
		name, content, want string // want "" accepts it
	}{
		{"namespaces at the cap", namespaces(maxAllowlistNamespaces), ""},
		{"namespaces past the cap", namespaces(maxAllowlistNamespaces + 1),
			fmt.Sprintf("the allowlist names more than %d namespaces", maxAllowlistNamespaces)},
		{"agent IDs at the cap", `{"team-a": {"agentIds": ` + ids("agent_", maxAllowlistIDs) + `}}`, ""},
		{"agent IDs past the cap", `{"team-a": {"agentIds": ` + ids("agent_", maxAllowlistIDs+1) + `}}`,
			fmt.Sprintf("the allowlist's namespace 1: agentIds names %d IDs, and a namespace may name at most %d", maxAllowlistIDs+1, maxAllowlistIDs)},
		{"environment IDs at the cap", `{"team-a": {"environmentIds": ` + ids("env_", maxAllowlistIDs) + `}}`, ""},
		{"environment IDs past the cap", `{"team-a": {"environmentIds": ` + ids("env_", maxAllowlistIDs+1) + `}}`,
			fmt.Sprintf("the allowlist's namespace 1: environmentIds names %d IDs, and a namespace may name at most %d", maxAllowlistIDs+1, maxAllowlistIDs)},
		{"vault IDs at the cap", `{"team-a": {"vaultIds": ` + ids("vlt_", maxAllowlistIDs) + `}}`, ""},
		{"vault IDs past the cap", `{"team-a": {"vaultIds": ` + ids("vlt_", maxAllowlistIDs+1) + `}}`,
			fmt.Sprintf("the allowlist's namespace 1: vaultIds names %d IDs, and a namespace may name at most %d", maxAllowlistIDs+1, maxAllowlistIDs)},
		{"agent ID at the length cap", `{"team-a": {"agentIds": ["` + long("agent_", v1alpha1.MaxIDLength) + `"]}}`, ""},
		{"agent ID past the length cap", `{"team-a": {"agentIds": ["` + long("agent_", v1alpha1.MaxIDLength+1) + `"]}}`,
			fmt.Sprintf("the allowlist's namespace 1: agentIds entry 1 is longer than %d characters", v1alpha1.MaxIDLength)},
		{"environment ID at the length cap", `{"team-a": {"environmentIds": ["` + long("env_", v1alpha1.MaxIDLength) + `"]}}`, ""},
		{"environment ID past the length cap", `{"team-a": {"environmentIds": ["` + long("env_", v1alpha1.MaxIDLength+1) + `"]}}`,
			fmt.Sprintf("the allowlist's namespace 1: environmentIds entry 1 is longer than %d characters", v1alpha1.MaxIDLength)},
		{"vault ID at the length cap", `{"team-a": {"vaultIds": ["` + long("vlt_", v1alpha1.MaxIDLength) + `"]}}`, ""},
		{"vault ID past the length cap", `{"team-a": {"vaultIds": ["` + long("vlt_", v1alpha1.MaxIDLength+1) + `"]}}`,
			fmt.Sprintf("the allowlist's namespace 1: vaultIds entry 1 is longer than %d characters", v1alpha1.MaxIDLength)},
		{"models at the cap", defining(`{"models": ` + ids("claude-", maxAllowlistModels) + `}`), ""},
		{"models past the cap", defining(`{"models": ` + ids("claude-", maxAllowlistModels+1) + `}`),
			fmt.Sprintf("the allowlist's namespace 1: agentDefinitions.models names %d model IDs, and a namespace may name at most %d", maxAllowlistModels+1, maxAllowlistModels)},
		{"one model", defining(`{"models": ["m"]}`), ""},
		{"model at the length cap", defining(`{"models": ["` + long("claude-", v1alpha1.MaxModelIDLength) + `"]}`), ""},
		{"model past the length cap", defining(`{"models": ["` + long("claude-", v1alpha1.MaxModelIDLength+1) + `"]}`),
			fmt.Sprintf("the allowlist's namespace 1: agentDefinitions.models entry 1 is longer than %d characters", v1alpha1.MaxModelIDLength)},
		{"no hosts", defining(`{"models": ["m"], "mcpServerHosts": []}`), ""},
		{"hosts at the cap", defining(`{"models": ["m"], "mcpServerHosts": ` + ids("mcp", maxAllowlistMCPHosts) + `}`), ""},
		{"hosts past the cap", defining(`{"models": ["m"], "mcpServerHosts": ` + ids("mcp", maxAllowlistMCPHosts+1) + `}`),
			fmt.Sprintf("the allowlist's namespace 1: agentDefinitions.mcpServerHosts names %d hosts, and a namespace may name at most %d", maxAllowlistMCPHosts+1, maxAllowlistMCPHosts)},
		{"host at the length cap", defining(`{"models": ["m"], "mcpServerHosts": ["` + longHost(maxHostLength) + `"]}`), ""},
		{"host past the length cap", defining(`{"models": ["m"], "mcpServerHosts": ["` + longHost(maxHostLength+1) + `"]}`),
			fmt.Sprintf("the allowlist's namespace 1: agentDefinitions.mcpServerHosts entry 1 is longer than %d characters", maxHostLength)},
		{"host label at 63", defining(`{"models": ["m"], "mcpServerHosts": ["` + strings.Repeat("a", 63) + `.example.com"]}`), ""},
		{"reference models at the cap", referencing(`{"models": ` + ids("claude-", maxAllowlistModels) + `}`), ""},
		{"reference models past the cap", referencing(`{"models": ` + ids("claude-", maxAllowlistModels+1) + `}`),
			fmt.Sprintf("the allowlist's namespace 1: agentReferences.models names %d model IDs, and a namespace may name at most %d", maxAllowlistModels+1, maxAllowlistModels)},
		{"reference model past the length cap", referencing(`{"models": ["` + long("claude-", v1alpha1.MaxModelIDLength+1) + `"]}`),
			fmt.Sprintf("the allowlist's namespace 1: agentReferences.models entry 1 is longer than %d characters", v1alpha1.MaxModelIDLength)},
		{"reference hosts at the cap", referencing(`{"models": ["m"], "mcpServerHosts": ` + ids("mcp", maxAllowlistMCPHosts) + `}`), ""},
		{"reference hosts past the cap", referencing(`{"models": ["m"], "mcpServerHosts": ` + ids("mcp", maxAllowlistMCPHosts+1) + `}`),
			fmt.Sprintf("the allowlist's namespace 1: agentReferences.mcpServerHosts names %d hosts, and a namespace may name at most %d", maxAllowlistMCPHosts+1, maxAllowlistMCPHosts)},
		{"reference host past the length cap", referencing(`{"models": ["m"], "mcpServerHosts": ["` + longHost(maxHostLength+1) + `"]}`),
			fmt.Sprintf("the allowlist's namespace 1: agentReferences.mcpServerHosts entry 1 is longer than %d characters", maxHostLength)},
		{"no environment refs", envRefs(`[]`), ""},
		{"environment refs at the cap", envRefs(refList("platform", "env-", maxAllowlistEnvironmentRefs)), ""},
		{"environment refs past the cap", envRefs(refList("platform", "env-", maxAllowlistEnvironmentRefs+1)),
			fmt.Sprintf("the allowlist's namespace 1: environmentRefs names %d environments, and a namespace may name at most %d", maxAllowlistEnvironmentRefs+1, maxAllowlistEnvironmentRefs)},
		{"environment ref namespace at 63", envRefs(`[{"namespace": "` + strings.Repeat("a", 63) + `", "name": "shared"}]`), ""},
		{"environment ref namespace of 64", envRefs(`[{"namespace": "` + strings.Repeat("a", 64) + `", "name": "shared"}]`),
			"the allowlist's namespace 1: environmentRefs entry 1's namespace is not a namespace name: lowercase letters, digits and '-', at most 63, starting and ending with a letter or digit"},
		{"environment ref name at the length cap", envRefs(`[{"namespace": "platform", "name": "` + longHost(v1alpha1.MaxObjectNameLength) + `"}]`), ""},
		{"environment ref name past the length cap", envRefs(`[{"namespace": "platform", "name": "` + longHost(v1alpha1.MaxObjectNameLength+1) + `"}]`),
			fmt.Sprintf("the allowlist's namespace 1: environmentRefs entry 1's name is longer than %d characters", v1alpha1.MaxObjectNameLength)},
		{"environment ref name with a label past 63", envRefs(`[{"namespace": "platform", "name": "` + strings.Repeat("a", 100) + `.shared"}]`), ""},
		{"file at the cap", padded(small, maxAllowlistBytes), ""},
		{"file past the cap", padded(small, maxAllowlistBytes+1), "the allowlist is larger than 1 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadAllowlist(writeAllowlist(t, tc.content))
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("LoadAllowlist: %v", err)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("error %v, want %s", err, tc.want)
			}
		})
	}
}

// A refusal never shows the file's contents, IDs included: a namespace, a key or an ID is named by its position, and a
// syntax error by its offset. A credential pasted into the file by mistake stays out of the log.
func TestAllowlistRefusalHidesTheContents(t *testing.T) {
	const canary = "ghp_fakeCanaryPastedByMistake"
	for _, content := range []string{
		`{"team-a": {"agentIds": [` + canary + `]}}`,
		`{"team-a": {"agentIds": ["` + canary + `", "` + canary + `"]}}`,
		`{"team-a": {"vaultIds": ["` + canary + `"]}}`,
		`{"team-a": {"` + canary + `": []}}`,
		`{"` + canary + `": {}}`,
		`{"team-a": "` + canary + `"}`,
		`{"team-a": {"agentIds": "` + canary + `"}}`,
		`{"team-a": {}} "` + canary + `"`,
		`{"team-a": {}} ` + canary,
		`"` + canary + `"`,
		defining(`"` + canary + `"`),
		defining(`{"` + canary + `": []}`),
		defining(`{"models": ["` + canary + `"]}`),
		defining(`{"models": "` + canary + `"}`),
		defining(`{"models": ["m"], "mcpServerHosts": ["` + canary + `"]}`),
		defining(`{"models": ["m"], "mcpServerHosts": ["` + strings.ToLower(canary) + `"]}`),
		referencing(`"` + canary + `"`),
		referencing(`{"` + canary + `": []}`),
		referencing(`{"models": ["` + canary + `"]}`),
		referencing(`{"models": ["m"], "mcpServerHosts": ["` + canary + `"]}`),
		envRefs(`"` + canary + `"`),
		envRefs(`["` + canary + `"]`),
		envRefs(`[{"` + canary + `": "x"}]`),
		envRefs(`[{"namespace": "` + canary + `", "name": "shared"}]`),
		envRefs(`[{"namespace": "platform", "name": "` + canary + `"}]`),
		envRefs(`[{"namespace": "platform", "name": "shared", "x": "` + canary + `"}]`),
	} {
		_, err := LoadAllowlist(writeAllowlist(t, content))
		if err == nil || strings.Contains(err.Error(), canary) || strings.Contains(strings.ToLower(err.Error()), strings.ToLower(canary)) {
			t.Errorf("%s: error %v, want a refusal that does not show the contents", content, err)
		}
	}
	// A model ID or a host of a valid shape is refused for another rule, and still not shown.
	const shaped = "fake-canary-pasted-by-mistake"
	for _, content := range []string{
		defining(`{"models": ["` + shaped + `", "` + shaped + `"]}`),
		defining(`{"models": ["` + shaped + `"], "mcpServerHosts": ["` + shaped + `", "` + shaped + `"]}`),
		defining(`{"models": ["` + shaped + `"], "mcpServerHosts": ["` + shaped + `"], "extra": []}`),
		`{"team-a": {"agentDefinitions": {"models": ["` + shaped + `"]}}, "team-a": {}}`,
		referencing(`{"models": ["` + shaped + `", "` + shaped + `"]}`),
		envRefs(`[{"namespace": "` + shaped + `", "name": "` + shaped + `"}, {"namespace": "` + shaped + `", "name": "` + shaped + `"}]`),
		envRefs(`[{"namespace": "` + shaped + `", "name": "` + shaped + `"}, {"namespace": "` + shaped + `"}]`),
	} {
		_, err := LoadAllowlist(writeAllowlist(t, content))
		if err == nil || strings.Contains(err.Error(), shaped) {
			t.Errorf("%s: error %v, want a refusal that does not show the contents", content, err)
		}
	}
}

func TestAllowlistFileMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.json")
	_, err := LoadAllowlist(path)
	if err == nil || !strings.HasPrefix(err.Error(), "read the allowlist: ") || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error %v, want a read error that wraps the file's absence", err)
	}
}

// Watch re-reads the file, and a change that parses replaces the allowlist and closes the channel Changed returned.
func TestAllowlistWatchApplies(t *testing.T) {
	path := writeAllowlist(t, `{"team-a": {"agentIds": ["agent_a"]}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := a.Changed()
	go a.Watch(t.Context(), 10*time.Millisecond, slog.New(slog.DiscardHandler))
	rewrite(t, path, `{"team-a": {"agentIds": ["agent_b"]}, "team-b": {}}`)
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("Changed did not close within 5s of the file's change")
	}
	cur := a.Current()
	teamA, _ := cur.Namespace("team-a")
	if cur.Len() != 2 || teamA.AllowsAgent("agent_a") || !teamA.AllowsAgent("agent_b") {
		t.Fatalf("after the change: %d namespaces, team-a %+v; want team-a with agent_b alone, and team-b", cur.Len(), teamA)
	}
	select {
	case <-a.Changed():
		t.Fatal("the channel for the next change is closed already")
	default:
	}
}

// A reload that fails keeps the last good allowlist and logs the failure once until it changes; a file that reads the
// same as the last good one changes nothing; a good file again is logged as readable.
func TestAllowlistReloadKeepsTheLastGood(t *testing.T) {
	path := writeAllowlist(t, `{"team-a": {"agentIds": ["agent_a"]}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	changed := a.Changed()
	keeps := func(when string) {
		t.Helper()
		teamA, ok := a.Current().Namespace("team-a")
		if !ok || !teamA.AllowsAgent("agent_a") || a.Current().Len() != 1 {
			t.Fatalf("%s: the allowlist is not the last good one", when)
		}
		select {
		case <-changed:
			t.Fatalf("%s: Changed closed", when)
		default:
		}
	}

	rewrite(t, path, `{"team-a": {"agentIds": ["agent_b"]}, "team-a": {}}`)
	a.reload(log)
	a.reload(log)
	keeps("a file that repeats a namespace")
	rewrite(t, path, `{"team-a": {"agentIds": [}}`)
	a.reload(log)
	keeps("a file that is not JSON")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.reload(log)
	keeps("a file that is gone")
	if n := strings.Count(out.String(), "keeping the last good allowlist"); n != 3 {
		t.Errorf("logged %d failures, want 3 (one for each, the repeat not again):\n%s", n, out.String())
	}
	if n := strings.Count(out.String(), "level=WARN"); n != 3 {
		t.Errorf("logged %d warnings, want 3:\n%s", n, out.String())
	}

	rewrite(t, path, `{"team-a": {"agentIds": ["agent_a"]}}`)
	a.reload(log)
	keeps("the last good file again")
	if !strings.Contains(out.String(), "the allowlist file is readable again") {
		t.Errorf("the recovery was not logged:\n%s", out.String())
	}
	if strings.Contains(out.String(), "reloaded the allowlist") {
		t.Errorf("a file that reads as the last good one was logged as a change:\n%s", out.String())
	}
}

// An edit that leaves the allowlist as it was, such as one of spaces or of the order of namespaces and IDs, is not a
// change: Changed stays open and the allowlist is not logged as reloaded.
func TestAllowlistReloadIgnoresAnEditThatChangesNothing(t *testing.T) {
	path := writeAllowlist(t, `{"team-a": {"agentIds": ["agent_a", "agent_b"], "vaultIds": ["vlt_a"]}, "team-b": {}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	changed := a.Changed()
	for _, content := range []string{
		"{\n  \"team-a\": {\"agentIds\": [\"agent_a\", \"agent_b\"], \"vaultIds\": [\"vlt_a\"]},\n  \"team-b\": {}\n}\n",
		`{"team-b": {}, "team-a": {"vaultIds": ["vlt_a"], "agentIds": ["agent_b", "agent_a"]}}`,
		`{"team-b": {"agentIds": []}, "team-a": {"vaultIds": ["vlt_a"], "agentIds": ["agent_b", "agent_a"], "environmentIds": null}}`,
	} {
		rewrite(t, path, content)
		a.reload(log)
		select {
		case <-changed:
			t.Fatalf("Changed closed after an edit that changes nothing: %s", content)
		default:
		}
	}
	if strings.Contains(out.String(), "reloaded the allowlist") {
		t.Fatalf("an edit that changes nothing was logged as a reload:\n%s", out.String())
	}

	rewrite(t, path, `{"team-a": {"agentIds": ["agent_a"], "vaultIds": ["vlt_a"]}, "team-b": {}}`)
	a.reload(log)
	select {
	case <-changed:
	default:
		t.Fatal("Changed did not close after an edit that drops an agent ID")
	}
}

// Watch returns when its context ends.
func TestAllowlistWatchStops(t *testing.T) {
	a, err := LoadAllowlist(writeAllowlist(t, "{}"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { a.Watch(ctx, time.Millisecond, slog.New(slog.DiscardHandler)); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Watch did not return within 5s of its context's end")
	}
}

// agentDefinitions grants a namespace the right to define agents, bounded by the models and MCP server hosts it lists; a
// namespace without it has no such right, and its models and hosts allow nothing.
func TestAllowlistAgentDefinitions(t *testing.T) {
	a, err := LoadAllowlist(writeAllowlist(t, `{
		"team-a": {"environmentIds": ["env_011a"], "agentDefinitions": {
			"models": ["claude-sonnet-5-5", "claude-haiku-5-5"], "mcpServerHosts": ["mcp.github.example.com", "kb.example.com"]}},
		"team-b": {"agentIds": ["agent_011a"], "environmentIds": ["env_011a"]},
		"team-c": {"agentDefinitions": {"models": ["claude-opus-5-5"]}},
		"team-d": {"agentDefinitions": {"models": ["claude-opus-5-5"], "mcpServerHosts": []}}
	}`))
	if err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}
	ns := func(name string) Namespace {
		t.Helper()
		n, ok := a.Current().Namespace(name)
		if !ok {
			t.Fatalf("%s is not in the allowlist", name)
		}
		return n
	}
	teamA, teamB, teamC, teamD := ns("team-a"), ns("team-b"), ns("team-c"), ns("team-d")
	for _, tc := range []struct {
		name string
		got  bool
		want bool
	}{
		{"team-a may define", teamA.AllowsDefinition(), true},
		{"team-a claude-sonnet-5-5", teamA.AllowsModel("claude-sonnet-5-5"), true},
		{"team-a claude-haiku-5-5", teamA.AllowsModel("claude-haiku-5-5"), true},
		{"team-a claude-opus-5-5, team-c's", teamA.AllowsModel("claude-opus-5-5"), false},
		{"team-a a model in other case", teamA.AllowsModel("Claude-sonnet-5-5"), false},
		{"team-a a model's prefix", teamA.AllowsModel("claude-sonnet"), false},
		{"team-a an empty model", teamA.AllowsModel(""), false},
		{"team-a mcp.github.example.com", teamA.AllowsMCPHost("mcp.github.example.com"), true},
		{"team-a the host in other case", teamA.AllowsMCPHost("MCP.GitHub.example.com"), true},
		{"team-a a subdomain of the host", teamA.AllowsMCPHost("x.mcp.github.example.com"), false},
		{"team-a the host's parent", teamA.AllowsMCPHost("github.example.com"), false},
		{"team-a the host with a port", teamA.AllowsMCPHost("mcp.github.example.com:443"), false},
		{"team-a an empty host", teamA.AllowsMCPHost(""), false},
		{"team-a the host with U+0130 for i", teamA.AllowsMCPHost("mcp.g\u0130thub.example.com"), false},
		{"team-a the host with U+212A KELVIN SIGN for k", teamA.AllowsMCPHost("\u212Ab.example.com"), false},
		{"team-a kb.example.com", teamA.AllowsMCPHost("kb.example.com"), true},
		{"team-a kb.example.com in ASCII capitals", teamA.AllowsMCPHost("KB.EXAMPLE.COM"), true},
		{"team-a still its environment", teamA.AllowsEnvironment("env_011a"), true},
		{"team-b may not define", teamB.AllowsDefinition(), false},
		{"team-b no model", teamB.AllowsModel("claude-sonnet-5-5"), false},
		{"team-b no host", teamB.AllowsMCPHost("mcp.github.example.com"), false},
		{"team-c may define", teamC.AllowsDefinition(), true},
		{"team-c claude-opus-5-5", teamC.AllowsModel("claude-opus-5-5"), true},
		{"team-c no host, none listed", teamC.AllowsMCPHost("mcp.github.example.com"), false},
		{"team-d may define, with an empty host list", teamD.AllowsDefinition(), true},
		{"team-d no host", teamD.AllowsMCPHost("mcp.github.example.com"), false},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: allowed %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// A reload that changes agentDefinitions changes the allowlist: Changed closes. One that changes only the order of its
// models or hosts, or writes an empty host list for none, does not.
func TestAllowlistChangedByDefinitions(t *testing.T) {
	const base = `{"team-a": {"agentIds": ["agent_a"], "agentDefinitions": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]}}}`
	for _, tc := range []struct {
		name, content string
		changed       bool
	}{
		{"models in another order", `{"team-a": {"agentIds": ["agent_a"], "agentDefinitions": {"mcpServerHosts": ["h1.example.com"], "models": ["m2", "m1"]}}}`, false},
		{"definitions removed", `{"team-a": {"agentIds": ["agent_a"]}}`, true},
		{"a model added", `{"team-a": {"agentIds": ["agent_a"], "agentDefinitions": {"models": ["m1", "m2", "m3"], "mcpServerHosts": ["h1.example.com"]}}}`, true},
		{"a model removed", `{"team-a": {"agentIds": ["agent_a"], "agentDefinitions": {"models": ["m1"], "mcpServerHosts": ["h1.example.com"]}}}`, true},
		{"a model replaced", `{"team-a": {"agentIds": ["agent_a"], "agentDefinitions": {"models": ["m1", "m3"], "mcpServerHosts": ["h1.example.com"]}}}`, true},
		{"a host added", `{"team-a": {"agentIds": ["agent_a"], "agentDefinitions": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com", "h2.example.com"]}}}`, true},
		{"the hosts removed", `{"team-a": {"agentIds": ["agent_a"], "agentDefinitions": {"models": ["m1", "m2"]}}}`, true},
		{"definitions moved to another namespace", `{"team-a": {"agentIds": ["agent_a"]}, "team-b": {"agentDefinitions": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]}}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAllowlist(t, base)
			a, err := LoadAllowlist(path)
			if err != nil {
				t.Fatal(err)
			}
			changed := a.Changed()
			rewrite(t, path, tc.content)
			a.reload(slog.New(slog.DiscardHandler))
			select {
			case <-changed:
				if !tc.changed {
					t.Fatal("Changed closed after an edit that changes nothing")
				}
			default:
				if tc.changed {
					t.Fatal("Changed did not close")
				}
			}
		})
	}

	// From no agentDefinitions to some, and from an absent host list to an empty one.
	path := writeAllowlist(t, `{"team-a": {"agentDefinitions": {"models": ["m1"]}}, "team-b": {}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := a.Changed()
	rewrite(t, path, `{"team-a": {"agentDefinitions": {"models": ["m1"], "mcpServerHosts": []}}, "team-b": {}}`)
	a.reload(slog.New(slog.DiscardHandler))
	select {
	case <-changed:
		t.Fatal("Changed closed after an empty host list replaced an absent one")
	default:
	}
	rewrite(t, path, `{"team-a": {"agentDefinitions": {"models": ["m1"]}}, "team-b": {"agentDefinitions": {"models": ["m1"]}}}`)
	a.reload(slog.New(slog.DiscardHandler))
	select {
	case <-changed:
	default:
		t.Fatal("Changed did not close after a namespace gained agentDefinitions")
	}
}

// A reload whose agentDefinitions breaks a rule keeps the last good allowlist, definitions included.
func TestAllowlistReloadKeepsTheLastGoodDefinitions(t *testing.T) {
	path := writeAllowlist(t, defining(`{"models": ["m1"], "mcpServerHosts": ["h1.example.com"]}`))
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := a.Changed()
	for _, content := range []string{
		defining(`{"models": []}`),
		defining(`{"models": ["m1"], "mcpServerHosts": ["*.example.com"]}`),
		defining(`{"models": ["M1"]}`),
		defining(`{"models": ["m1"], "hosts": ["h1.example.com"]}`),
		defining(`null`),
	} {
		rewrite(t, path, content)
		a.reload(slog.New(slog.DiscardHandler))
		teamA, ok := a.Current().Namespace("team-a")
		if !ok || !teamA.AllowsDefinition() || !teamA.AllowsModel("m1") || !teamA.AllowsMCPHost("h1.example.com") {
			t.Fatalf("after %s: team-a = %+v, %v; want the last good entry", content, teamA, ok)
		}
		select {
		case <-changed:
			t.Fatalf("after %s: Changed closed", content)
		default:
		}
	}
}

// agentReferences grants a namespace the right to reference its agents (spec.agentRef), bounded by the models and MCP server
// hosts it lists, apart from agentDefinitions' bounds; environmentRefs lists the Environments of other namespaces it may
// reference. A namespace without either has neither right.
func TestAllowlistReferences(t *testing.T) {
	a, err := LoadAllowlist(writeAllowlist(t, `{
		"team-a": {"agentReferences": {"models": ["claude-sonnet-5-5"], "mcpServerHosts": ["mcp.github.example.com"]},
			"environmentRefs": [{"namespace": "platform", "name": "shared"}, {"namespace": "platform", "name": "gpu.large"}]},
		"team-b": {"agentDefinitions": {"models": ["claude-opus-5-5"], "mcpServerHosts": ["kb.example.com"]}},
		"team-c": {"agentReferences": {"models": ["claude-opus-5-5"], "mcpServerHosts": []}, "environmentRefs": []},
		"team-d": {"agentDefinitions": {"models": ["claude-haiku-5-5"], "mcpServerHosts": ["kb.example.com"]},
			"agentReferences": {"models": ["claude-sonnet-5-5"], "mcpServerHosts": ["mcp.github.example.com"]}}
	}`))
	if err != nil {
		t.Fatalf("LoadAllowlist: %v", err)
	}
	ns := func(name string) Namespace {
		t.Helper()
		n, ok := a.Current().Namespace(name)
		if !ok {
			t.Fatalf("%s is not in the allowlist", name)
		}
		return n
	}
	teamA, teamB, teamC, teamD := ns("team-a"), ns("team-b"), ns("team-c"), ns("team-d")
	for _, tc := range []struct {
		name string
		got  bool
		want bool
	}{
		{"team-a may reference", teamA.AllowsReferences(), true},
		{"team-a may not define", teamA.AllowsDefinition(), false},
		{"team-a claude-sonnet-5-5", teamA.AllowsReferenceModel("claude-sonnet-5-5"), true},
		{"team-a claude-sonnet-5-5 for a definition", teamA.AllowsModel("claude-sonnet-5-5"), false},
		{"team-a claude-opus-5-5, team-c's", teamA.AllowsReferenceModel("claude-opus-5-5"), false},
		{"team-a a model in other case", teamA.AllowsReferenceModel("Claude-sonnet-5-5"), false},
		{"team-a an empty model", teamA.AllowsReferenceModel(""), false},
		{"team-a mcp.github.example.com", teamA.AllowsReferenceMCPHost("mcp.github.example.com"), true},
		{"team-a the host for a definition", teamA.AllowsMCPHost("mcp.github.example.com"), false},
		{"team-a the host in other case", teamA.AllowsReferenceMCPHost("MCP.GitHub.example.com"), true},
		{"team-a a subdomain of the host", teamA.AllowsReferenceMCPHost("x.mcp.github.example.com"), false},
		{"team-a the host with a port", teamA.AllowsReferenceMCPHost("mcp.github.example.com:443"), false},
		{"team-a the host with U+0130 for i", teamA.AllowsReferenceMCPHost("mcp.g\u0130thub.example.com"), false},
		{"team-a an empty host", teamA.AllowsReferenceMCPHost(""), false},
		{"team-a platform/shared", teamA.AllowsEnvironmentRef("platform", "shared"), true},
		{"team-a platform/gpu.large", teamA.AllowsEnvironmentRef("platform", "gpu.large"), true},
		{"team-a shared in another namespace", teamA.AllowsEnvironmentRef("team-b", "shared"), false},
		{"team-a another name in platform", teamA.AllowsEnvironmentRef("platform", "other"), false},
		{"team-a the name and namespace swapped", teamA.AllowsEnvironmentRef("shared", "platform"), false},
		{"team-a the name in other case", teamA.AllowsEnvironmentRef("platform", "Shared"), false},
		{"team-a an empty reference", teamA.AllowsEnvironmentRef("", ""), false},
		{"team-b may define", teamB.AllowsDefinition(), true},
		{"team-b may not reference", teamB.AllowsReferences(), false},
		{"team-b its definition model, not for a reference", teamB.AllowsReferenceModel("claude-opus-5-5"), false},
		{"team-b its definition host, not for a reference", teamB.AllowsReferenceMCPHost("kb.example.com"), false},
		{"team-b no environment reference", teamB.AllowsEnvironmentRef("platform", "shared"), false},
		{"team-c may reference, with an empty host list", teamC.AllowsReferences(), true},
		{"team-c claude-opus-5-5", teamC.AllowsReferenceModel("claude-opus-5-5"), true},
		{"team-c no host", teamC.AllowsReferenceMCPHost("mcp.github.example.com"), false},
		{"team-c no environment reference", teamC.AllowsEnvironmentRef("platform", "shared"), false},
		{"team-d may define", teamD.AllowsDefinition(), true},
		{"team-d may reference", teamD.AllowsReferences(), true},
		{"team-d its definition model", teamD.AllowsModel("claude-haiku-5-5"), true},
		{"team-d its definition model, not for a reference", teamD.AllowsReferenceModel("claude-haiku-5-5"), false},
		{"team-d its reference model", teamD.AllowsReferenceModel("claude-sonnet-5-5"), true},
		{"team-d its reference model, not for a definition", teamD.AllowsModel("claude-sonnet-5-5"), false},
		{"team-d its definition host", teamD.AllowsMCPHost("kb.example.com"), true},
		{"team-d its definition host, not for a reference", teamD.AllowsReferenceMCPHost("kb.example.com"), false},
		{"team-d its reference host", teamD.AllowsReferenceMCPHost("mcp.github.example.com"), true},
		{"team-d its reference host, not for a definition", teamD.AllowsMCPHost("mcp.github.example.com"), false},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: allowed %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

// ownEnvironmentRefs lets a namespace reference its own Environments (spec.environmentRef) when it is true: one without it,
// or with false, may not, whatever else its entry allows. Written twice in an entry, the last stands, as for any of an
// entry's keys.
func TestAllowlistOwnEnvironmentRefs(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          bool
	}{
		{"true", ownEnvRefs(`true`), true},
		{"true, amid white space", ownEnvRefs("\n\ttrue\n"), true},
		{"false", ownEnvRefs(`false`), false},
		{"absent", `{"team-a": {}}`, false},
		{"absent beside every other key", `{"team-a": {"agentIds": ["agent_a"], "environmentIds": ["env_a"], "vaultIds": ["vlt_a"], "agentDefinitions": {"models": ["m"]},
			"agentReferences": {"models": ["m"]}, "environmentRefs": [{"namespace": "platform", "name": "shared"}]}}`, false},
		{"another namespace's", `{"team-a": {}, "team-b": {"ownEnvironmentRefs": true}}`, false},
		{"twice, false last", `{"team-a": {"ownEnvironmentRefs": true, "ownEnvironmentRefs": false}}`, false},
		{"twice, true last", `{"team-a": {"ownEnvironmentRefs": false, "ownEnvironmentRefs": true}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, err := LoadAllowlist(writeAllowlist(t, tc.content))
			if err != nil {
				t.Fatalf("LoadAllowlist: %v", err)
			}
			teamA, ok := a.Current().Namespace("team-a")
			if !ok || teamA.AllowsOwnEnvironmentRefs() != tc.want {
				t.Fatalf("team-a named %v, may reference its own Environments %v; want it named, and %v", ok, teamA.AllowsOwnEnvironmentRefs(), tc.want)
			}
			if teamA.AllowsEnvironmentRef("team-a", "shared") {
				t.Error("environmentRefs lists an Environment of team-a's own")
			}
		})
	}
}

// A reload that changes agentReferences, environmentRefs or ownEnvironmentRefs changes the allowlist: Changed closes. One that changes only
// their order, or writes an empty list for an absent one, does not.
func TestAllowlistChangedByReferences(t *testing.T) {
	const base = `{"team-a": {"agentReferences": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]},
		"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "infra", "name": "b"}]}}`
	for _, tc := range []struct {
		name, content string
		changed       bool
	}{
		{"all in another order", `{"team-a": {"environmentRefs": [{"name": "b", "namespace": "infra"}, {"namespace": "platform", "name": "a"}],
			"agentReferences": {"mcpServerHosts": ["h1.example.com"], "models": ["m2", "m1"]}}}`, false},
		{"references removed", `{"team-a": {"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "infra", "name": "b"}]}}`, true},
		{"a reference model added", `{"team-a": {"agentReferences": {"models": ["m1", "m2", "m3"], "mcpServerHosts": ["h1.example.com"]},
			"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "infra", "name": "b"}]}}`, true},
		{"a reference host removed", `{"team-a": {"agentReferences": {"models": ["m1", "m2"]},
			"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "infra", "name": "b"}]}}`, true},
		{"references moved to definitions", `{"team-a": {"agentDefinitions": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]},
			"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "infra", "name": "b"}]}}`, true},
		{"environment refs removed", `{"team-a": {"agentReferences": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]}}}`, true},
		{"an environment ref added", `{"team-a": {"agentReferences": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]},
			"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "infra", "name": "b"}, {"namespace": "infra", "name": "c"}]}}`, true},
		{"an environment ref's namespace changed", `{"team-a": {"agentReferences": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]},
			"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "platform", "name": "b"}]}}`, true},
		{"refs of one namespace in another order", `{"team-a": {"agentReferences": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]},
			"environmentRefs": [{"namespace": "infra", "name": "b"}, {"namespace": "platform", "name": "a"}]}}`, false},
		{"its own environments allowed", `{"team-a": {"agentReferences": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]},
			"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "infra", "name": "b"}], "ownEnvironmentRefs": true}}`, true},
		{"its own environments refused in so many words", `{"team-a": {"agentReferences": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]},
			"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "infra", "name": "b"}], "ownEnvironmentRefs": false}}`, false},
		{"namespace and name swapped", `{"team-a": {"agentReferences": {"models": ["m1", "m2"], "mcpServerHosts": ["h1.example.com"]},
			"environmentRefs": [{"namespace": "a", "name": "platform"}, {"namespace": "infra", "name": "b"}]}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeAllowlist(t, base)
			a, err := LoadAllowlist(path)
			if err != nil {
				t.Fatal(err)
			}
			changed := a.Changed()
			rewrite(t, path, tc.content)
			a.reload(slog.New(slog.DiscardHandler))
			select {
			case <-changed:
				if !tc.changed {
					t.Fatal("Changed closed after an edit that changes nothing")
				}
			default:
				if tc.changed {
					t.Fatal("Changed did not close")
				}
			}
		})
	}

	// Two refs that share a name, or a namespace, in either order are no change: the order compares namespaces and then names.
	for _, tc := range []struct{ name, before, after string }{
		{"one name in two namespaces",
			`{"team-a": {"environmentRefs": [{"namespace": "platform", "name": "shared"}, {"namespace": "infra", "name": "shared"}]}}`,
			`{"team-a": {"environmentRefs": [{"namespace": "infra", "name": "shared"}, {"namespace": "platform", "name": "shared"}]}}`},
		{"two names in one namespace",
			`{"team-a": {"environmentRefs": [{"namespace": "platform", "name": "a"}, {"namespace": "platform", "name": "b"}]}}`,
			`{"team-a": {"environmentRefs": [{"namespace": "platform", "name": "b"}, {"namespace": "platform", "name": "a"}]}}`},
	} {
		path := writeAllowlist(t, tc.before)
		a, err := LoadAllowlist(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := a.Changed()
		rewrite(t, path, tc.after)
		a.reload(slog.New(slog.DiscardHandler))
		select {
		case <-changed:
			t.Fatalf("%s: Changed closed after two refs swapped places", tc.name)
		default:
		}
	}

	// From an absent environmentRefs to an empty one is no change.
	path := writeAllowlist(t, `{"team-a": {"agentReferences": {"models": ["m1"]}}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := a.Changed()
	rewrite(t, path, `{"team-a": {"agentReferences": {"models": ["m1"], "mcpServerHosts": []}, "environmentRefs": []}}`)
	a.reload(slog.New(slog.DiscardHandler))
	select {
	case <-changed:
		t.Fatal("Changed closed after empty lists replaced absent ones")
	default:
	}
}

// A reload whose agentReferences, environmentRefs or ownEnvironmentRefs breaks a rule keeps the last good allowlist, references included.
func TestAllowlistReloadKeepsTheLastGoodReferences(t *testing.T) {
	path := writeAllowlist(t, `{"team-a": {"agentReferences": {"models": ["m1"], "mcpServerHosts": ["h1.example.com"]},
		"environmentRefs": [{"namespace": "platform", "name": "shared"}], "ownEnvironmentRefs": true}}`)
	a, err := LoadAllowlist(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := a.Changed()
	for _, content := range []string{
		referencing(`{"models": []}`),
		referencing(`null`),
		envRefs(`[{"namespace": "platform"}]`),
		envRefs(`[{"namespace": "platform", "name": "shared"}, {"namespace": "platform", "name": "shared"}]`),
		envRefs(`[{"namespace": "platform", "name": "shared"}, {"namespace": "team-a", "name": "shared"}]`),
		ownEnvRefs(`"false"`),
		ownEnvRefs(`null`),
	} {
		rewrite(t, path, content)
		a.reload(slog.New(slog.DiscardHandler))
		teamA, ok := a.Current().Namespace("team-a")
		if !ok || !teamA.AllowsReferences() || !teamA.AllowsReferenceModel("m1") || !teamA.AllowsReferenceMCPHost("h1.example.com") ||
			!teamA.AllowsEnvironmentRef("platform", "shared") || !teamA.AllowsOwnEnvironmentRefs() {
			t.Fatalf("after %s: team-a = %+v, %v; want the last good entry", content, teamA, ok)
		}
		select {
		case <-changed:
			t.Fatalf("after %s: Changed closed", content)
		default:
		}
	}
}

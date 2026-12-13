package chart_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"sigs.k8s.io/yaml"
)

// The CMA add-on's managed agents (addons.cma.managedAgents): the add-on watches ClaudeManagedAgent resources in every namespace
// and serves those the operator's allowlist lets in. With it on, the chart renders the add-on's CRD, a ClusterRole that reads that
// kind, the allowlist as a ConfigMap, the add-on's ServiceAccount token, and egress to the API server. addons_test.go holds the
// add-on to what every add-on renders; these tests hold what is the CMA add-on's own.

// cmaCRD is the name of the ClaudeManagedAgent CRD, which the chart renders from files/addons/cma/crds.
const cmaCRD = "claudemanagedagents.cma.agentkourier.dev"

// cmaManagedAgentsObject reports whether o is one of the cluster-scoped objects that addons.cma.managedAgents adds: the
// ClaudeManagedAgent CRD, or the add-on's ClusterRole and its binding.
func cmaManagedAgentsObject(o object) bool {
	switch o.kind() {
	case "CustomResourceDefinition":
		return o.name() == cmaCRD
	case "ClusterRole", "ClusterRoleBinding":
		return str(sub(sub(o, "metadata"), "labels")["app.kubernetes.io/name"]) == "agent-kourier-cma"
	}
	return false
}

// cmaLegacy is the single agent's settings, with the token Secret it needs, for adding to the managed values file.
const cmaLegacy = "addons.cma.agentId=agent_x,addons.cma.environmentId=env_x,addons.cma.auth.tokenSecret.name=cma-token"

// cmaManagedRefusals are the refusals of addons.cma.managedAgents and of the single agent beside it, which TestAddOnRefusals runs.
var cmaManagedRefusals = func() []refusal {
	managed := []string{"-f", values("cma-managed")}
	p := "/addons/cma/managedAgents"
	namespaces := make([]string, 501)
	for i := range namespaces {
		namespaces[i] = fmt.Sprintf(`"team-%d":{}`, i)
	}
	ids := make([]string, 65)
	for i := range ids {
		ids[i] = fmt.Sprintf(`"agent_%d"`, i)
	}
	allowlist := func(entry string) []string {
		return []string{"--set-json", "addons.cma.managedAgents.allowlist=" + entry}
	}
	// d is the location of team-a's agentDefinitions, r of its agentReferences, e of its environmentRefs,
	// and o of its ownEnvironmentRefs.
	d := p + "/allowlist/team-a/agentDefinitions"
	r := p + "/allowlist/team-a/agentReferences"
	e := p + "/allowlist/team-a/environmentRefs"
	o := p + "/allowlist/team-a/ownEnvironmentRefs"
	envRefs := make([]string, 65)
	for i := range envRefs {
		envRefs[i] = fmt.Sprintf(`{"namespace":"platform","name":"env-%d"}`, i)
	}
	// long is an ID of one character more than the 128 a ClaudeManagedAgent's may have.
	long := func(prefix string) string { return prefix + strings.Repeat("a", 129-len(prefix)) }
	return []refusal{
		// The single agent beside the managed agents, half set: the add-on needs both IDs or neither.
		{"managed agents and an agent with no environment", []string{"--set", "addons.cma.agentId=agent_x"}, "addons.cma.agentId and addons.cma.environmentId name the single agent together", managed},
		{"managed agents and an environment with no agent", []string{"--set", "addons.cma.environmentId=env_x"}, "addons.cma.agentId and addons.cma.environmentId name the single agent together", managed},
		// The single agent still needs its callers' tokens.
		{"managed agents and the single agent with no token Secret", []string{"--set", "addons.cma.agentId=agent_x,addons.cma.environmentId=env_x"}, "addons.cma.auth.tokenSecret.name and addons.cma.auth.tokenSecret.key", managed},
		// Without the single agent, nothing would read the tokens or the vaults.
		{"a token Secret with no single agent", []string{"--set", "addons.cma.auth.tokenSecret.name=cma-token"}, "addons.cma.auth.tokenSecret is for the single agent", managed},
		{"vaults with no single agent", []string{"--set", "addons.cma.vaultIds={vlt_a}"}, "addons.cma.vaultIds is for the single agent", managed},
		{"managed agents with the default, empty allowlist", []string{"--set", "addons.cma.managedAgents.enabled=true"}, "addons.cma.managedAgents.enabled needs addons.cma.managedAgents.allowlist", []string{"-f", values("cma")}},
		{"managed agents with no allowlist", []string{"--set", "addons.cma.managedAgents.allowlist=null"}, "addons.cma.managedAgents.enabled needs addons.cma.managedAgents.allowlist", managed},
		// What the add-on's allowlist parser refuses, refused by the schema. A namespace name's refusal names it, at a location that
		// helm's schema validator gets wrong.
		{"an allowlist key the add-on does not read", allowlist(`{"team-a":{"agentIDs":["agent_x"]}}`), p + "/allowlist/team-a", managed},
		{"an allowlist entry that is not an object", allowlist(`{"team-a":["agent_x"]}`), p + "/allowlist/team-a", managed},
		{"an allowlist namespace that is not a namespace name", allowlist(`{"Team_A":{"agentIds":["agent_x"]}}`), "invalid propertyName 'Team_A'", managed},
		{"an allowlist namespace longer than 63", allowlist(`{"` + strings.Repeat("a", 64) + `":{"agentIds":["agent_x"]}}`), "invalid propertyName '" + strings.Repeat("a", 64) + "'", managed},
		{"more allowlist namespaces than the add-on takes", allowlist("{" + strings.Join(namespaces, ",") + "}"), p + "/allowlist", managed},
		{"more IDs of a kind than the add-on takes", allowlist(`{"team-a":{"agentIds":[` + strings.Join(ids, ",") + `]}}`), p + "/allowlist/team-a/agentIds", managed},
		{"an ID named twice", allowlist(`{"team-a":{"environmentIds":["env_x","env_x"]}}`), p + "/allowlist/team-a/environmentIds", managed},
		{"an empty ID", allowlist(`{"team-a":{"agentIds":[""]}}`), p + "/allowlist/team-a/agentIds/0", managed},
		{"an ID that is not a string", allowlist(`{"team-a":{"agentIds":[7]}}`), p + "/allowlist/team-a/agentIds/0", managed},
		{"an allowlist vault ID without its prefix", allowlist(`{"team-a":{"vaultIds":["ghp_x"]}}`), p + "/allowlist/team-a/vaultIds/0", managed},
		{"an allowlist vault ID that is only its prefix", allowlist(`{"team-a":{"vaultIds":["vlt_"]}}`), p + "/allowlist/team-a/vaultIds/0", managed},
		{"an allowlist vault ID with a dash", allowlist(`{"team-a":{"vaultIds":["vlt_a-b"]}}`), p + "/allowlist/team-a/vaultIds/0", managed},
		{"an allowlist agent ID without its prefix", allowlist(`{"team-a":{"agentIds":["agent_x","env_x"]}}`), p + "/allowlist/team-a/agentIds/1", managed},
		{"an allowlist agent ID that is only its prefix", allowlist(`{"team-a":{"agentIds":["agent_"]}}`), p + "/allowlist/team-a/agentIds/0", managed},
		{"an allowlist agent ID with a space", allowlist(`{"team-a":{"agentIds":["agent_a b"]}}`), p + "/allowlist/team-a/agentIds/0", managed},
		{"an allowlist environment ID without its prefix", allowlist(`{"team-a":{"environmentIds":["agent_x"]}}`), p + "/allowlist/team-a/environmentIds/0", managed},
		{"an allowlist environment ID with an underscore", allowlist(`{"team-a":{"environmentIds":["env_a_b"]}}`), p + "/allowlist/team-a/environmentIds/0", managed},
		{"an allowlist agent ID longer than 128", allowlist(`{"team-a":{"agentIds":["` + long("agent_") + `"]}}`), p + "/allowlist/team-a/agentIds/0", managed},
		{"an allowlist environment ID longer than 128", allowlist(`{"team-a":{"environmentIds":["` + long("env_") + `"]}}`), p + "/allowlist/team-a/environmentIds/0", managed},
		{"an allowlist vault ID longer than 128", allowlist(`{"team-a":{"vaultIds":["` + long("vlt_") + `"]}}`), p + "/allowlist/team-a/vaultIds/0", managed},
		// An entry's agentDefinitions, which addons/cma/config's TestChartManagedAgentsLimits holds to the add-on's parser. Each
		// names the exact location, so that a refusal of agentDefinitions itself does not pass for one of its lists.
		{"agentDefinitions without models", allowlist(`{"team-a":{"agentDefinitions":{"mcpServerHosts":["mcp.example.com"]}}}`),
			"at '" + d + "': missing property 'models'", managed},
		{"agentDefinitions with no model", allowlist(`{"team-a":{"agentDefinitions":{"models":[]}}}`), "at '" + d + "/models': minItems", managed},
		{"more models than the add-on takes", allowlist(`{"team-a":{"agentDefinitions":{"models":[` + strings.Join(models(65), ",") + `]}}}`),
			"at '" + d + "/models': maxItems", managed},
		{"an upper-case model", allowlist(`{"team-a":{"agentDefinitions":{"models":["claude-sonnet-5-5","Claude-haiku-5-5"]}}}`), "at '" + d + "/models/1'", managed},
		{"an MCP host with a wildcard", allowlist(`{"team-a":{"agentDefinitions":{"models":["m"],"mcpServerHosts":["*.example.com"]}}}`),
			"at '" + d + "/mcpServerHosts/0'", managed},
		{"an MCP host with a port", allowlist(`{"team-a":{"agentDefinitions":{"models":["m"],"mcpServerHosts":["a.example.com","mcp.example.com:443"]}}}`),
			"at '" + d + "/mcpServerHosts/1'", managed},
		{"an upper-case MCP host", allowlist(`{"team-a":{"agentDefinitions":{"models":["m"],"mcpServerHosts":["MCP.example.com"]}}}`),
			"at '" + d + "/mcpServerHosts/0'", managed},
		{"an agentDefinitions key the add-on does not read", allowlist(`{"team-a":{"agentDefinitions":{"models":["m"],"tools":[]}}}`),
			"at '" + d + "': additional properties 'tools' not allowed", managed},
		// An entry's agentReferences, of agentDefinitions' shape, its environmentRefs and its ownEnvironmentRefs, which
		// addons/cma/config's TestChartManagedAgentsLimits holds to the add-on's parser.
		{"agentReferences without models", allowlist(`{"team-a":{"agentReferences":{"mcpServerHosts":["mcp.example.com"]}}}`),
			"at '" + r + "': missing property 'models'", managed},
		{"agentReferences with no model", allowlist(`{"team-a":{"agentReferences":{"models":[]}}}`), "at '" + r + "/models': minItems", managed},
		{"more reference models than the add-on takes", allowlist(`{"team-a":{"agentReferences":{"models":[` + strings.Join(models(65), ",") + `]}}}`),
			"at '" + r + "/models': maxItems", managed},
		{"an upper-case reference model", allowlist(`{"team-a":{"agentReferences":{"models":["Claude-haiku-5-5"]}}}`), "at '" + r + "/models/0'", managed},
		{"a reference MCP host with a wildcard", allowlist(`{"team-a":{"agentReferences":{"models":["m"],"mcpServerHosts":["a.example.com","*.example.com"]}}}`),
			"at '" + r + "/mcpServerHosts/1'", managed},
		{"an agentReferences key the add-on does not read", allowlist(`{"team-a":{"agentReferences":{"models":["m"],"agentIds":[]}}}`),
			"at '" + r + "': additional properties 'agentIds' not allowed", managed},
		{"environmentRefs that are not a list", allowlist(`{"team-a":{"environmentRefs":{"namespace":"platform","name":"shared"}}}`), "at '" + e + "': got object, want array", managed},
		{"more environmentRefs than the add-on takes", allowlist(`{"team-a":{"environmentRefs":[` + strings.Join(envRefs, ",") + `]}}`),
			"at '" + e + "': maxItems", managed},
		{"an environmentRef named twice", allowlist(`{"team-a":{"environmentRefs":[{"namespace":"platform","name":"shared"},{"name":"shared","namespace":"platform"}]}}`),
			"at '" + e + "': items at 0 and 1 are equal", managed},
		{"an environmentRef without a namespace", allowlist(`{"team-a":{"environmentRefs":[{"name":"shared"}]}}`),
			"at '" + e + "/0': missing property 'namespace'", managed},
		{"an environmentRef without a name", allowlist(`{"team-a":{"environmentRefs":[{"namespace":"platform"}]}}`),
			"at '" + e + "/0': missing property 'name'", managed},
		{"an environmentRef key the add-on does not read", allowlist(`{"team-a":{"environmentRefs":[{"namespace":"platform","name":"shared","kind":"Environment"}]}}`),
			"at '" + e + "/0': additional properties 'kind' not allowed", managed},
		{"an environmentRef namespace that is not a namespace name", allowlist(`{"team-a":{"environmentRefs":[{"namespace":"platform.a","name":"shared"}]}}`),
			"at '" + e + "/0/namespace'", managed},
		{"an environmentRef namespace longer than 63", allowlist(`{"team-a":{"environmentRefs":[{"namespace":"` + strings.Repeat("a", 64) + `","name":"shared"}]}}`),
			"at '" + e + "/0/namespace'", managed},
		{"an environmentRef name that is not an object name", allowlist(`{"team-a":{"environmentRefs":[{"namespace":"platform","name":"Shared_env"}]}}`),
			"at '" + e + "/0/name'", managed},
		{"an ownEnvironmentRefs that is a string", allowlist(`{"team-a":{"ownEnvironmentRefs":"true"}}`), "at '" + o + "': got string, want boolean", managed},
		{"an ownEnvironmentRefs that is a list", allowlist(`{"team-a":{"ownEnvironmentRefs":[{"name":"shared"}]}}`), "at '" + o + "': got array, want boolean", managed},
		// The add-on refuses an entry in the namespace's own namespace, which the schema cannot say: the render refuses it, by
		// the namespace key and the entry's position, whether or not ownEnvironmentRefs lets the namespace reference its own.
		{"an environmentRef in the entry's own namespace",
			allowlist(`{"team-a":{"environmentRefs":[{"namespace":"platform","name":"shared"}]},"team-b":{"environmentRefs":[{"namespace":"team-a","name":"x"},{"namespace":"team-b","name":"shared"}]}}`),
			"addons.cma.managedAgents.allowlist.team-b.environmentRefs entry 2 names team-b, the entry's own namespace", managed},
		{"an environmentRef in the entry's own namespace beside ownEnvironmentRefs",
			allowlist(`{"team-a":{"ownEnvironmentRefs":true,"environmentRefs":[{"namespace":"team-a","name":"shared"}]}}`),
			"Remove the entry, and set ownEnvironmentRefs: true to let the namespace reference its own Environments", managed},
		{"an environmentRef name longer than 253", allowlist(`{"team-a":{"environmentRefs":[{"namespace":"platform","name":"` + strings.Repeat("a", 254) + `"}]}}`),
			"at '" + e + "/0/name'", managed},
		// The two integer settings' bounds, which addons/cma/config's TestChartManagedAgentsLimits holds to the add-on's.
		{"no agents", []string{"--set", "addons.cma.managedAgents.maxAgents=0"}, p + "/maxAgents", managed},
		{"more agents than the add-on takes", []string{"--set", "addons.cma.managedAgents.maxAgents=501"}, p + "/maxAgents", managed},
		{"no turns", []string{"--set", "addons.cma.managedAgents.maxRunningTurnsPerAgent=0"}, p + "/maxRunningTurnsPerAgent", managed},
		{"more turns than the add-on takes", []string{"--set", "addons.cma.managedAgents.maxRunningTurnsPerAgent=101"}, p + "/maxRunningTurnsPerAgent", managed},
		{"a turn bound that is not a number", []string{"--set", "addons.cma.managedAgents.maxRunningTurnsPerAgent=many"}, p + "/maxRunningTurnsPerAgent", managed},
		{"a managed agents setting the chart has not", []string{"--set", "addons.cma.managedAgents.namespaces={team-a}"}, "additional properties 'namespaces' not allowed", managed},
	}
}()

// TestCMAManagedAgentsAllowlistIDsAtTheCap renders IDs of each kind at the 128 characters a ClaudeManagedAgent's may have,
// which cmaManagedRefusals refuses at 129, into the allowlist file.
func TestCMAManagedAgentsAllowlistIDsAtTheCap(t *testing.T) {
	t.Parallel()
	helmPath(t)
	id := func(prefix string) string { return prefix + strings.Repeat("a", 128-len(prefix)) }
	entry := fmt.Sprintf(`{"team-a":{"agentIds":[%q],"environmentIds":[%q],"vaultIds":[%q]}}`, id("agent_"), id("env_"), id("vlt_"))
	objs := mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma-managed"),
		"--set-json", "addons.cma.managedAgents.allowlist="+entry)
	var cm corev1.ConfigMap
	find(t, objs, "ConfigMap", "agent-kourier-cma-allowlist", &cm)
	var got map[string]map[string][]string
	if err := json.Unmarshal([]byte(cm.Data["allowlist.json"]), &got); err != nil {
		t.Fatalf("allowlist.json: %v", err)
	}
	want := map[string][]string{"agentIds": {id("agent_")}, "environmentIds": {id("env_")}, "vaultIds": {id("vlt_")}}
	if !reflect.DeepEqual(got["team-a"], want) {
		t.Errorf("allowlist.json team-a = %v, want the three 128-character IDs", got["team-a"])
	}
}

// models is n distinct model IDs, each quoted for JSON.
func models(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf(`"claude-%d"`, i)
	}
	return out
}

// TestCMAManagedAgentsAllowlistDefinitions renders an entry's agentDefinitions with the 64 models the add-on takes, which
// cmaManagedRefusals refuses at 65, and MCP hosts, into the allowlist file unchanged.
func TestCMAManagedAgentsAllowlistDefinitions(t *testing.T) {
	t.Parallel()
	helmPath(t)
	hosts := []string{"mcp.github.example.com", "kb.example.com"}
	entry := `{"team-a":{"environmentIds":["env_x"],"agentDefinitions":{"models":[` + strings.Join(models(64), ",") +
		`],"mcpServerHosts":["` + strings.Join(hosts, `","`) + `"]}}}`
	objs := mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma-managed"),
		"--set-json", "addons.cma.managedAgents.allowlist="+entry)
	var cm corev1.ConfigMap
	find(t, objs, "ConfigMap", "agent-kourier-cma-allowlist", &cm)
	var got, want any
	if err := json.Unmarshal([]byte(cm.Data["allowlist.json"]), &got); err != nil {
		t.Fatalf("allowlist.json: %v", err)
	}
	if err := json.Unmarshal([]byte(entry), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("allowlist.json = %s, want the values' allowlist unchanged: %s", cm.Data["allowlist.json"], entry)
	}
}

// TestCMAManagedAgents is the golden file of ci/cma-managed-values.yaml, said in assertions: with managed agents and no single agent,
// the CRD, the ClusterRole, the allowlist mounted where CMA_ALLOWLIST_FILE names it, the ServiceAccount token, egress to the API server,
// and no caller-token Secret, token file or single agent.
func TestCMAManagedAgents(t *testing.T) {
	t.Parallel()
	helmPath(t)
	objs := mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma-managed"))
	a := addOns[slices.IndexFunc(addOns, func(a addOn) bool { return a.name == "cma" })]
	d, env := a.deployment(t, objs)
	pod := d.Spec.Template.Spec
	c := pod.Containers[0]

	// The allowlist: the values' map as JSON, in a ConfigMap of the add-on's, mounted read-only without subPath (the kubelet updates
	// it in place, and the add-on reads it again), as the file CMA_ALLOWLIST_FILE names.
	var cm corev1.ConfigMap
	find(t, objs, "ConfigMap", "agent-kourier-cma-allowlist", &cm)
	if len(cm.Data) != 1 {
		t.Fatalf("ConfigMap data %v; want the one key allowlist.json", cm.Data)
	}
	// An entry's values are lists of IDs and, for agentReferences and environmentRefs, objects and lists of objects, and for
	// ownEnvironmentRefs, a boolean.
	var got map[string]map[string]any
	if err := json.Unmarshal([]byte(cm.Data["allowlist.json"]), &got); err != nil {
		t.Fatalf("allowlist.json %q: %v", cm.Data["allowlist.json"], err)
	}
	raw, err := os.ReadFile(values("cma-managed"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Addons struct {
			CMA struct {
				ManagedAgents struct {
					Allowlist map[string]map[string]any `json:"allowlist"`
				} `json:"managedAgents"`
			} `json:"cma"`
		} `json:"addons"`
	}
	if err := yaml.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if want := v.Addons.CMA.ManagedAgents.Allowlist; len(want) != 2 || !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("allowlist.json %v; want the values' allowlist %v", got, want)
	}
	if cm.Labels["app.kubernetes.io/name"] != "agent-kourier-cma" {
		t.Errorf("ConfigMap labels %v; want the add-on's", cm.Labels)
	}
	vol := slices.IndexFunc(pod.Volumes, func(v corev1.Volume) bool { return v.ConfigMap != nil && v.ConfigMap.Name == cm.Name })
	if vol < 0 || len(pod.Volumes[vol].ConfigMap.Items) != 1 || pod.Volumes[vol].ConfigMap.Items[0].Key != "allowlist.json" {
		t.Fatalf("volumes %+v; want the allowlist ConfigMap's key allowlist.json", pod.Volumes)
	}
	mount := slices.IndexFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == pod.Volumes[vol].Name })
	if mount < 0 || !c.VolumeMounts[mount].ReadOnly || c.VolumeMounts[mount].SubPath != "" ||
		env["CMA_ALLOWLIST_FILE"].Value != c.VolumeMounts[mount].MountPath+"/"+pod.Volumes[vol].ConfigMap.Items[0].Path {
		t.Errorf("mounts %+v, CMA_ALLOWLIST_FILE %q; want the file of the read-only mount, without subPath", c.VolumeMounts, env["CMA_ALLOWLIST_FILE"].Value)
	}
	if env["CMA_MAX_AGENTS"].Value != "20" || env["CMA_MAX_RUNNING_TURNS_PER_AGENT"].Value != "4" {
		t.Errorf("CMA_MAX_AGENTS %q, CMA_MAX_RUNNING_TURNS_PER_AGENT %q; want the values' 20 and 4", env["CMA_MAX_AGENTS"].Value, env["CMA_MAX_RUNNING_TURNS_PER_AGENT"].Value)
	}

	// No single agent: none of its settings, no caller-token Secret and no token file, and never AUTH_DISABLED.
	for _, name := range []string{"CMA_AGENT_ID", "CMA_ENVIRONMENT_ID", "CMA_VAULT_IDS", "AUTH_TOKEN_FILE", "AUTH_DISABLED"} {
		if _, has := env[name]; has {
			t.Errorf("%s is set with managed agents alone", name)
		}
	}
	if slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == "auth" || v.Secret != nil }) {
		t.Errorf("volumes %+v; no Secret is mounted with managed agents alone", pod.Volumes)
	}

	// The API token: mounted in the pod, whose ServiceAccount the ClusterRole is bound to, and nothing more of it.
	if pod.AutomountServiceAccountToken == nil || !*pod.AutomountServiceAccountToken || pod.ServiceAccountName != "agent-kourier-cma" {
		t.Errorf("pod automount %v, ServiceAccount %q; want the add-on's ServiceAccount token mounted", pod.AutomountServiceAccountToken, pod.ServiceAccountName)
	}
	var role rbacv1.ClusterRole
	find(t, objs, "ClusterRole", "agent-kourier-cma-agent-kourier", &role)
	wantRules := []rbacv1.PolicyRule{
		{APIGroups: []string{"cma.agentkourier.dev"}, Resources: []string{"claudemanagedagents"}, Verbs: []string{"list", "watch"}},
		{APIGroups: []string{"cma.agentkourier.dev"}, Resources: []string{"claudemanagedagents/status"}, Verbs: []string{"patch"}},
		{APIGroups: []string{"managedagents.anthropic.m.agentkourier.dev"}, Resources: []string{"agents", "environments"}, Verbs: []string{"list", "watch"}},
		{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, ResourceNames: []string{cmaCRD,
			"agents.managedagents.anthropic.m.agentkourier.dev", "environments.managedagents.anthropic.m.agentkourier.dev"}, Verbs: []string{"get"}},
	}
	if !equality.Semantic.DeepEqual(role.Rules, wantRules) {
		t.Errorf("ClusterRole rules:\n%s", diff(t, wantRules, role.Rules))
	}
	var binding rbacv1.ClusterRoleBinding
	find(t, objs, "ClusterRoleBinding", role.Name, &binding)
	if binding.RoleRef != (rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: role.Name}) ||
		!slices.Equal(binding.Subjects, []rbacv1.Subject{{Kind: "ServiceAccount", Name: "agent-kourier-cma", Namespace: "agent-kourier"}}) {
		t.Errorf("ClusterRoleBinding %+v; want the ClusterRole bound to the add-on's ServiceAccount alone", binding)
	}
	for _, o := range objs {
		if (o.kind() == "Role" || o.kind() == "RoleBinding") && strings.HasPrefix(o.name(), "agent-kourier-cma") {
			t.Errorf("%s %s: the add-on is granted nothing in a namespace", o.kind(), o.name())
		}
	}

	// Egress to the API server, as Agent Kourier's own policy has it (networkPolicy.kubeApiServer), after the rule to the Anthropic API.
	var np, broker networkingv1.NetworkPolicy
	find(t, objs, "NetworkPolicy", "agent-kourier-cma", &np)
	find(t, objs, "NetworkPolicy", "agent-kourier", &broker)
	isAPIServer := func(r networkingv1.NetworkPolicyEgressRule) bool {
		return len(r.To) == 1 && r.To[0].IPBlock != nil && r.To[0].IPBlock.CIDR == "10.0.0.1/32"
	}
	i := slices.IndexFunc(np.Spec.Egress, isAPIServer)
	j := slices.IndexFunc(broker.Spec.Egress, isAPIServer)
	if i < 0 || j < 0 || !equality.Semantic.DeepEqual(np.Spec.Egress[i], broker.Spec.Egress[j]) {
		t.Errorf("the add-on's egress %+v; want Agent Kourier's rule to the API server", np.Spec.Egress)
	}

	// The CRD: the generated file's spec as it is, with the add-on's labels and the keep annotations of the broker's CRDs.
	rawCRD, err := os.ReadFile(filepath.Join(chartDir, "files", "addons", "cma", "crds", "cma.agentkourier.dev_claudemanagedagents.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var want object
	if err := yaml.Unmarshal(rawCRD, &want); err != nil {
		t.Fatal(err)
	}
	var crd object
	find(t, objs, "CustomResourceDefinition", cmaCRD, &crd)
	if !equality.Semantic.DeepEqual(crd["spec"], want["spec"]) {
		t.Errorf("the rendered spec of %s differs from the generated file", cmaCRD)
	}
	ann, labels := sub(sub(crd, "metadata"), "annotations"), sub(sub(crd, "metadata"), "labels")
	if ann["helm.sh/resource-policy"] != "keep" || ann["argocd.argoproj.io/sync-options"] != "Prune=false,Delete=false" || ann["controller-gen.kubebuilder.io/version"] == nil {
		t.Errorf("annotations %v; want controller-gen's, helm.sh/resource-policy keep and Argo CD's Prune=false,Delete=false", ann)
	}
	if labels["app.kubernetes.io/name"] != "agent-kourier-cma" || labels["app.kubernetes.io/managed-by"] != "Helm" {
		t.Errorf("labels %v; want the add-on's", labels)
	}
}

// TestCMAManagedAgentsCRDText: the CRD is the generated file's text from `spec:` on, not parsed and written again, so a number keeps its form.
func TestCMAManagedAgentsCRDText(t *testing.T) {
	t.Parallel()
	out, err := render(t.Context(), t, "agent-kourier", "agent-kourier", "-f", values("cma-managed"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(chartDir, "files", "addons", "cma", "crds", "*.yaml"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the generated CMA CRDs are %v (%v); want one", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if spec := strings.TrimSpace(string(raw)[strings.Index(string(raw), "\nspec:\n")+1:]); !strings.Contains(out, spec) {
		t.Errorf("the render does not hold the text of %s from `spec:` on, as it is", files[0])
	}
}

// TestCMAManagedAgentsCRDInstall: the CRD renders with managed agents unless crds.install is false (CRDs a platform applies itself, by
// GitOps or kubectl), whatever config.source is; and never without managed agents. crds.install false takes the CRD away and nothing else.
func TestCMAManagedAgentsCRDInstall(t *testing.T) {
	t.Parallel()
	helmPath(t)
	legacy := []string{"-f", values("cma")}
	managed := []string{"-f", values("cma-managed")}
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"managed agents, crds.install unset", managed, true},
		{"managed agents, crds.install true", append(slices.Clone(managed), "--set", "crds.install=true"), true},
		{"managed agents, crds.install false", append(slices.Clone(managed), "--set", "crds.install=false"), false},
		{"managed agents on the route of custom resources", append(crMode("-f", values("cma-managed")), "--set", "config.source=crds,config.chatConnection=platform/slack,config.chatConnections=null,config.agentBackends=null,config.bindings=null"), true},
		{"the single agent alone, crds.install true", append(slices.Clone(legacy), "--set", "crds.install=true"), false},
		{"the single agent alone", legacy, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			objs := mustRender(t, "agent-kourier", "agent-kourier", tc.args...)
			if got := slices.ContainsFunc(objs, func(o object) bool { return o.kind() == "CustomResourceDefinition" && o.name() == cmaCRD }); got != tc.want {
				t.Errorf("the ClaudeManagedAgent CRD rendered %v; want %v", got, tc.want)
			}
		})
	}
	with := mustRender(t, "agent-kourier", "agent-kourier", managed...)
	without := mustRender(t, "agent-kourier", "agent-kourier", append(slices.Clone(managed), "--set", "crds.install=false")...)
	with = slices.DeleteFunc(with, func(o object) bool { return o.kind() == "CustomResourceDefinition" })
	if !equality.Semantic.DeepEqual(with, without) {
		t.Errorf("crds.install false changed more than the CRD:\n%s", diff(t, with, without))
	}
}

// TestCMAManagedAgentsRBACFollowsRBACCreate: rbac.create false renders no ClusterRole or binding for the add-on, as for Agent Kourier.
func TestCMAManagedAgentsRBACFollowsRBACCreate(t *testing.T) {
	t.Parallel()
	helmPath(t)
	for _, o := range mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma-managed"), "--set", "rbac.create=false") {
		if o.kind() == "ClusterRole" || o.kind() == "ClusterRoleBinding" || o.kind() == "Role" || o.kind() == "RoleBinding" {
			t.Errorf("rbac.create false rendered %s %s", o.kind(), o.name())
		}
	}
}

// TestCMAManagedAgentsBesideTheSingleAgent: with both, the single agent keeps its settings, vaults, tokens and token file, and the
// managed agents add theirs; the integer settings default to the add-on's own defaults.
func TestCMAManagedAgentsBesideTheSingleAgent(t *testing.T) {
	t.Parallel()
	helmPath(t)
	a := addOns[slices.IndexFunc(addOns, func(a addOn) bool { return a.name == "cma" })]
	d, env := a.deployment(t, mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma-managed"), "--set", cmaLegacy+",addons.cma.vaultIds={vlt_a}"))
	for name, want := range map[string]string{
		"CMA_AGENT_ID": "agent_x", "CMA_ENVIRONMENT_ID": "env_x", "CMA_VAULT_IDS": "vlt_a", "AUTH_TOKEN_FILE": "/etc/agent-kourier-cma/auth/tokens",
		"CMA_ALLOWLIST_FILE": "/etc/agent-kourier-cma/allowlist/allowlist.json",
	} {
		if env[name].Value != want {
			t.Errorf("%s %q; want %q", name, env[name].Value, want)
		}
	}
	if !slices.ContainsFunc(d.Spec.Template.Spec.Volumes, func(v corev1.Volume) bool {
		return v.Name == "auth" && v.Secret != nil && v.Secret.SecretName == "cma-token"
	}) {
		t.Errorf("volumes %+v; want the single agent's token Secret", d.Spec.Template.Spec.Volumes)
	}

	// The values file's defaults, with the single agent and managed agents both on.
	_, env = a.deployment(t, mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma"),
		"--set", "addons.cma.managedAgents.enabled=true", "--set-json", `addons.cma.managedAgents.allowlist={"team-a":{"agentIds":["agent_x"]}}`))
	if env["CMA_MAX_AGENTS"].Value != "100" || env["CMA_MAX_RUNNING_TURNS_PER_AGENT"].Value != "8" {
		t.Errorf("CMA_MAX_AGENTS %q, CMA_MAX_RUNNING_TURNS_PER_AGENT %q; want the defaults 100 and 8", env["CMA_MAX_AGENTS"].Value, env["CMA_MAX_RUNNING_TURNS_PER_AGENT"].Value)
	}
	// Unset (a release upgraded with --reuse-values from a chart before them, or null), they render no variable: the add-on's default holds.
	_, env = a.deployment(t, mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma-managed"),
		"--set", "addons.cma.managedAgents.maxAgents=null,addons.cma.managedAgents.maxRunningTurnsPerAgent=null"))
	for _, name := range []string{"CMA_MAX_AGENTS", "CMA_MAX_RUNNING_TURNS_PER_AGENT"} {
		if _, has := env[name]; has {
			t.Errorf("%s is set with its value unset", name)
		}
	}
}

// TestCMAManagedAgentsOffIsInert: with managedAgents off, its other settings change nothing, so a values file can hold the allowlist
// before it is turned on.
func TestCMAManagedAgentsOffIsInert(t *testing.T) {
	t.Parallel()
	helmPath(t)
	want, err := render(t.Context(), t, "agent-kourier", "agent-kourier", "-f", values("cma"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := render(t.Context(), t, "agent-kourier", "agent-kourier", "-f", values("cma"),
		"--set", "addons.cma.managedAgents.maxAgents=3,addons.cma.managedAgents.maxRunningTurnsPerAgent=2",
		"--set-json", `addons.cma.managedAgents.allowlist={"team-a":{"agentIds":["agent_x"]}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("managedAgents settings changed the render with managedAgents off:\n%s", firstDifference(want, got))
	}
}

// TestCMANotes: helm install and upgrade print a deprecation note when the single agent is on, and none otherwise.
func TestCMANotes(t *testing.T) {
	t.Parallel()
	helmPath(t)
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"the single agent", []string{"-f", values("cma")}, true},
		{"the single agent beside managed agents", []string{"-f", values("cma-managed"), "--set", cmaLegacy}, true},
		{"managed agents alone", []string{"-f", values("cma-managed")}, false},
		{"no add-on", []string{"-f", values("minimal")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := helm(t.Context(), t, append([]string{"install", "agent-kourier", chartDir, "--namespace", "agent-kourier", "--dry-run=client", "-o", "json"}, tc.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			var release struct {
				Info struct {
					Notes string `json:"notes"`
				} `json:"info"`
			}
			if err := json.Unmarshal([]byte(out), &release); err != nil {
				t.Fatalf("helm install -o json: %v", err)
			}
			got := strings.Contains(release.Info.Notes, "deprecated")
			if got != tc.want {
				t.Errorf("notes %q; want a deprecation note %v", release.Info.Notes, tc.want)
			}
			if tc.want && !strings.Contains(release.Info.Notes, "addons.cma.managedAgents") {
				t.Errorf("notes %q; want the way off the single agent, addons.cma.managedAgents", release.Info.Notes)
			}
		})
	}
}

// TestCMAManagedAgentsObjectsAreTheAddOns: every object that managed agents add is labelled and named as the add-on's, apart from the
// CRD, whose name its group fixes; and none carries app.kubernetes.io/name=agent-kourier, which Agent Kourier's selectors match.
func TestCMAManagedAgentsObjectsAreTheAddOns(t *testing.T) {
	t.Parallel()
	helmPath(t)
	base := map[string]bool{}
	for _, o := range mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma")) {
		base[o.kind()+"/"+o.name()] = true
	}
	var added []string
	for _, o := range mustRender(t, "agent-kourier", "agent-kourier", "-f", values("cma-managed")) {
		if base[o.kind()+"/"+o.name()] {
			continue
		}
		added = append(added, o.kind()+"/"+o.name())
		labels := sub(sub(o, "metadata"), "labels")
		if labels["app.kubernetes.io/name"] != "agent-kourier-cma" || labels["app.kubernetes.io/component"] != "cma-addon" {
			t.Errorf("%s %s: labels %v; want the add-on's", o.kind(), o.name(), labels)
		}
		if o.kind() != "CustomResourceDefinition" && !strings.HasPrefix(o.name(), "agent-kourier-cma-") {
			t.Errorf("%s %s: want a name of the add-on's, agent-kourier-cma-...", o.kind(), o.name())
		}
	}
	slices.Sort(added)
	if want := []string{"ClusterRole/agent-kourier-cma-agent-kourier", "ClusterRoleBinding/agent-kourier-cma-agent-kourier",
		"ConfigMap/agent-kourier-cma-allowlist", "CustomResourceDefinition/" + cmaCRD}; !slices.Equal(added, want) {
		t.Errorf("managed agents added %v; want %v", added, want)
	}
}

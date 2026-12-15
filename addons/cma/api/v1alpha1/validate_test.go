package v1alpha1

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
)

// Digests of obviously fake tokens, for the tests only.
const (
	digestA = "sha256:de7b3ff4fe2c0d2f03e9077723f14a24911c1e6a4a849da8c49ac54699ab8d25"
	digestB = "sha256:1f890ac296a3cd5942a236fe5ed5beeb76bdd7861661a01f6d37f57c702973b3"
	digestC = "sha256:b521a26b073d788ee231b7425913c3a540d94c8f71642b923fe98e40d82c7f19"
	digestD = "sha256:fc7d9958b91d05932ab9543a564ddf83209fe79f020816a04d75b5f2031623f1"
	digestE = "sha256:3984d616795bb2b164931c8bc4d34cd0c674068651a21fd73d4b933d528404df"
)

// valid returns an agent that Validate accepts, with every optional field set.
func valid() *ClaudeManagedAgent {
	return &ClaudeManagedAgent{
		TypeMeta:   metav1.TypeMeta{APIVersion: APIVersion, Kind: Kind},
		ObjectMeta: metav1.ObjectMeta{Name: "pr-reviewer", Namespace: "team-a"},
		Spec: ClaudeManagedAgentSpec{
			AgentID:            "agent_011CZkYpogX7uDKUyvBTophP",
			EnvironmentID:      "env_011CZkZ9X2dpNyB7HsEFoRfW",
			VaultIDs:           []string{"vlt_011CZkZDLs7fYzm1hXNPeRjv"},
			CallerTokenDigests: []string{digestA},
			TurnLimits:         &TurnLimits{MaxListCost: "20", Timeout: &metav1.Duration{Duration: time.Hour}},
		},
	}
}

// vaults returns n distinct vault IDs.
func vaults(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("vlt_%d", i)
	}
	return out
}

// prReviewer is the agent that the PR reviewer of the change's examples defines: every field of spec.agent, both kinds
// of tool, and a domain list. Its tools[0] is the agent toolset, whose configs are bash, web_search and web_fetch, and
// its tools[1] the mcp_toolset of its one server, github.
func prReviewer() *AgentDefinition {
	return &AgentDefinition{
		Name:        "team-a PR reviewer",
		Description: "Reviews pull requests for team-a's services.",
		Model:       &AgentModel{ID: "claude-sonnet-5-5", Effort: "high"},
		System:      "You review pull requests for team-a.\nRead the diff, run the tests with bash, and reply with a verdict.\n",
		MCPServers:  []MCPServer{{Type: "url", Name: "github", URL: "https://mcp.github.example.com/mcp"}},
		Tools: []AgentTool{
			{
				Type:          AgentToolsetType,
				DefaultConfig: &ToolDefaultConfig{PermissionPolicy: &PermissionPolicy{Type: "always_allow"}},
				Configs: []ToolConfig{
					{Name: "bash", PermissionPolicy: &PermissionPolicy{Type: "always_ask"}},
					{Name: "web_search", Enabled: ptr(false)},
					{Name: "web_fetch", AllowedDomains: []string{"docs.example.com", "pkg.go.dev"}},
				},
			},
			{
				Type:          MCPToolsetType,
				MCPServerName: "github",
				DefaultConfig: &ToolDefaultConfig{PermissionPolicy: &PermissionPolicy{Type: "always_ask"}},
				Configs:       []ToolConfig{{Name: "get_pull_request", PermissionPolicy: &PermissionPolicy{Type: "always_allow"}}},
			},
		},
	}
}

// codingAssistant is Anthropic's example agent, as a spec.agent.
func codingAssistant() *AgentDefinition {
	return &AgentDefinition{
		Name:   "Coding Assistant",
		Model:  &AgentModel{ID: "claude-opus-5-5"},
		System: "You are a helpful coding assistant. Write clean, well-documented code.",
		Tools: []AgentTool{{Type: AgentToolsetType, Configs: []ToolConfig{
			{Name: "web_search", Enabled: ptr(false)},
			{Name: "web_fetch", Enabled: ptr(false)},
		}}},
	}
}

func ptr[T any](v T) *T { return &v }

// defined returns a change to valid() that defines prReviewer() in place of agentId, and then makes change to it.
func defined(change func(*AgentDefinition)) func(*ClaudeManagedAgent) {
	return func(a *ClaudeManagedAgent) {
		a.Spec.AgentID, a.Spec.Agent = "", prReviewer()
		change(a.Spec.Agent)
	}
}

// servers returns n MCP servers, s0 to s<n-1>, and an mcp_toolset tool for each, which names it.
func servers(n int) ([]MCPServer, []AgentTool) {
	s := make([]MCPServer, n)
	t := make([]AgentTool, n)
	for i := range n {
		name := fmt.Sprintf("s%d", i)
		s[i] = MCPServer{Name: name, URL: "https://mcp.example.com/" + name}
		t[i] = AgentTool{Type: MCPToolsetType, MCPServerName: name}
	}
	return s, t
}

// objectName returns a valid object name of n characters (at least 1): labels of 63 letters joined by dots.
func objectName(n int) string {
	var b strings.Builder
	for b.Len() < n {
		if b.Len() > 0 && b.Len()%64 == 63 && b.Len() < n-1 {
			b.WriteByte('.')
			continue
		}
		b.WriteByte('a')
	}
	return b.String()
}

// toolConfigs returns n configs of MCP tools, t0 to t<n-1>.
func toolConfigs(n int) []ToolConfig {
	c := make([]ToolConfig, n)
	for i := range c {
		c[i] = ToolConfig{Name: fmt.Sprintf("t%d", i)}
	}
	return c
}

// domains returns n distinct domains, each of length characters (at least 7).
func domains(n, length int) []string {
	out := make([]string, n)
	for i := range out {
		d := fmt.Sprintf("d%03d", i)
		for len(d) < length {
			label := min(63, length-len(d)-1)
			if label < 1 {
				d += "a"
				continue
			}
			d += "." + strings.Repeat("a", label)
		}
		out[i] = d
	}
	return out
}

// atEveryCap returns an agent definition at every cap of spec.agent: each text at its most characters (in a letter of
// two bytes, as the schema counts characters), the most servers and tools, the most configs of each toolset, and the
// most domains, each as long as it may be.
func atEveryCap() *AgentDefinition {
	long := func(n int) string { return strings.Repeat("é", n) }
	d := &AgentDefinition{
		Name:        long(maxName),
		Description: long(maxDescription),
		Model:       &AgentModel{ID: "claude-" + strings.Repeat("a", MaxModelIDLength-len("claude-")), Effort: "max", Speed: "fast"},
		System:      long(maxSystem),
	}
	d.MCPServers, d.Tools = servers(maxMCPServers)
	for i := range d.MCPServers {
		name := fmt.Sprintf("%02d", i) + long(maxMCPServerName-2)
		d.MCPServers[i].Name, d.Tools[i].MCPServerName = name, name
		url := "https://mcp.example.com/"
		d.MCPServers[i].URL = url + strings.Repeat("a", maxURL-len(url))
	}
	d.Tools[0].Configs = toolConfigs(maxMCPToolConfigs)
	d.Tools[0].Configs[0].Name = long(maxToolName)
	agentConfigs := make([]ToolConfig, len(agentToolNames))
	for i, name := range agentToolNames {
		agentConfigs[i] = ToolConfig{Name: name, Enabled: ptr(true), PermissionPolicy: &PermissionPolicy{Type: "auto"}}
	}
	agentConfigs[6].AllowedDomains = domains(maxDomains, maxDomainLength)
	agentConfigs[7].BlockedDomains = domains(maxDomains, maxDomainLength)
	d.Tools = append(d.Tools, AgentTool{Type: AgentToolsetType, Configs: agentConfigs})
	return d
}

// validateCase is a change to valid() and the paths of the problems Validate reports of the result, in order; none for
// a valid agent.
type validateCase struct {
	name   string
	mutate func(*ClaudeManagedAgent)
	want   []string
}

// validateCases are TestValidate's table, which TestAPIServerAgreesWithValidate also sends to a real API server.
var validateCases = []validateCase{
	{"valid", func(*ClaudeManagedAgent) {}, nil},
	{"no vaults", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = nil }, nil},
	{"16 vaults", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = vaults(maxVaultIDs) }, nil},
	{"4 digests", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{digestA, digestB, digestC, digestD} }, nil},
	{"IDs at the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID = "agent_" + strings.Repeat("a", MaxIDLength-len("agent_"))
		a.Spec.EnvironmentID = "env_" + strings.Repeat("a", MaxIDLength-len("env_"))
		a.Spec.VaultIDs = []string{"vlt_" + strings.Repeat("a", MaxIDLength-len("vlt_"))}
	}, nil},
	{"short IDs, as the SDK's fixtures write them", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID, a.Spec.EnvironmentID, a.Spec.VaultIDs = "agent_1", "env_1", []string{"vlt_1"}
	}, nil},

	{"agentId missing", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "" }, []string{"spec.agentId"}},
	{"agentId with another kind's prefix", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "env_011CZkZ9X2dpNyB7HsEFoRfW" }, []string{"spec.agentId"}},
	{"agentId with only its prefix", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "agent_" }, []string{"spec.agentId"}},
	{"agentId with a dash", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "agent_01-2" }, []string{"spec.agentId"}},
	{"agentId with a trailing newline", func(a *ClaudeManagedAgent) { a.Spec.AgentID = "agent_012\n" }, []string{"spec.agentId"}},
	{"agentId past the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID = "agent_" + strings.Repeat("a", MaxIDLength-len("agent_")+1)
	}, []string{"spec.agentId"}},
	{"environmentId missing", func(a *ClaudeManagedAgent) { a.Spec.EnvironmentID = "" }, []string{"spec.environmentId"}},
	{"environmentId ill-shaped", func(a *ClaudeManagedAgent) { a.Spec.EnvironmentID = "environment_1" }, []string{"spec.environmentId"}},
	{"environmentId past the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.EnvironmentID = "env_" + strings.Repeat("a", MaxIDLength-len("env_")+1)
	}, []string{"spec.environmentId"}},

	{"an agent reference", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID, a.Spec.AgentRef = "", &LocalRef{Name: "sre-incident-supervisor"}
	}, nil},
	{"an environment reference in the resource's namespace", func(a *ClaudeManagedAgent) {
		a.Spec.EnvironmentID, a.Spec.EnvironmentRef = "", &Ref{Name: "flatcar-sre"}
	}, nil},
	{"an environment reference in another namespace", func(a *ClaudeManagedAgent) {
		a.Spec.EnvironmentID, a.Spec.EnvironmentRef = "", &Ref{Name: "shared-sandbox", Namespace: "platform"}
	}, nil},
	{"references at the length caps", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID, a.Spec.AgentRef = "", &LocalRef{Name: objectName(MaxObjectNameLength)}
		a.Spec.EnvironmentID, a.Spec.EnvironmentRef = "", &Ref{Name: objectName(MaxObjectNameLength), Namespace: strings.Repeat("a", MaxNamespaceLength)}
	}, nil},
	{"agentId and agentRef both", func(a *ClaudeManagedAgent) { a.Spec.AgentRef = &LocalRef{Name: "supervisor"} }, []string{"spec.agentId"}},
	{"agent and agentRef both", func(a *ClaudeManagedAgent) {
		defined(func(*AgentDefinition) {})(a)
		a.Spec.AgentRef = &LocalRef{Name: "supervisor"}
	}, []string{"spec.agentId"}},
	{"agentId, agent and agentRef", func(a *ClaudeManagedAgent) {
		a.Spec.Agent, a.Spec.AgentRef = prReviewer(), &LocalRef{Name: "supervisor"}
	}, []string{"spec.agentId"}},
	{"an agent reference with no name", func(a *ClaudeManagedAgent) { a.Spec.AgentID, a.Spec.AgentRef = "", &LocalRef{} }, []string{"spec.agentRef.name"}},
	{"an agent reference in upper case", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID, a.Spec.AgentRef = "", &LocalRef{Name: "Supervisor"}
	}, []string{"spec.agentRef.name"}},
	{"an agent reference past the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.AgentID, a.Spec.AgentRef = "", &LocalRef{Name: objectName(MaxObjectNameLength + 1)}
	}, []string{"spec.agentRef.name"}},
	{"environmentId and environmentRef both", func(a *ClaudeManagedAgent) { a.Spec.EnvironmentRef = &Ref{Name: "flatcar-sre"} }, []string{"spec.environmentId"}},
	{"an environment reference with no name", func(a *ClaudeManagedAgent) {
		a.Spec.EnvironmentID, a.Spec.EnvironmentRef = "", &Ref{Namespace: "platform"}
	}, []string{"spec.environmentRef.name"}},
	{"an environment reference starting with a dash", func(a *ClaudeManagedAgent) {
		a.Spec.EnvironmentID, a.Spec.EnvironmentRef = "", &Ref{Name: "-sre"}
	}, []string{"spec.environmentRef.name"}},
	{"an environment reference in a namespace that is not a DNS label", func(a *ClaudeManagedAgent) {
		a.Spec.EnvironmentID, a.Spec.EnvironmentRef = "", &Ref{Name: "flatcar-sre", Namespace: "team.b"}
	}, []string{"spec.environmentRef.namespace"}},
	{"an environment reference in a namespace past the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.EnvironmentID, a.Spec.EnvironmentRef = "", &Ref{Name: "flatcar-sre", Namespace: strings.Repeat("a", MaxNamespaceLength+1)}
	}, []string{"spec.environmentRef.namespace"}},

	{"17 vaults", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = vaults(maxVaultIDs + 1) }, []string{"spec.vaultIds"}},
	{"17 bad vaults are one problem", func(a *ClaudeManagedAgent) {
		a.Spec.VaultIDs = make([]string, maxVaultIDs+1)
	}, []string{"spec.vaultIds"}},
	{"a vault with another kind's prefix", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = []string{"vlt_1", "agent_1"} }, []string{"spec.vaultIds[1]"}},
	{"an empty vault", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = []string{""} }, []string{"spec.vaultIds[0]"}},
	{"a vault past the length cap", func(a *ClaudeManagedAgent) {
		a.Spec.VaultIDs = []string{"vlt_" + strings.Repeat("a", MaxIDLength-len("vlt_")+1)}
	}, []string{"spec.vaultIds[0]"}},
	{"a repeated vault", func(a *ClaudeManagedAgent) { a.Spec.VaultIDs = []string{"vlt_1", "vlt_2", "vlt_1"} }, []string{"spec.vaultIds[2]"}},

	{"no digests", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = nil }, []string{"spec.callerTokenDigests"}},
	{"an empty digest list", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{} }, []string{"spec.callerTokenDigests"}},
	{"5 digests", func(a *ClaudeManagedAgent) {
		a.Spec.CallerTokenDigests = []string{digestA, digestB, digestC, digestD, digestE}
	}, []string{"spec.callerTokenDigests"}},
	{"a digest in upper case", func(a *ClaudeManagedAgent) {
		a.Spec.CallerTokenDigests = []string{"sha256:" + strings.ToUpper(strings.TrimPrefix(digestA, "sha256:"))}
	}, []string{"spec.callerTokenDigests[0]"}},
	{"a digest one digit short", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{digestA[:len(digestA)-1]} }, []string{"spec.callerTokenDigests[0]"}},
	{"a digest one digit long", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{digestA + "0"} }, []string{"spec.callerTokenDigests[0]"}},
	{"a digest without its algorithm", func(a *ClaudeManagedAgent) {
		a.Spec.CallerTokenDigests = []string{strings.TrimPrefix(digestA, "sha256:")}
	}, []string{"spec.callerTokenDigests[0]"}},
	{"a digest of another algorithm", func(a *ClaudeManagedAgent) {
		a.Spec.CallerTokenDigests = []string{"sha512:" + strings.TrimPrefix(digestA, "sha256:")}
	}, []string{"spec.callerTokenDigests[0]"}},
	{"a token where its digest goes", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{"test-token-team-a"} }, []string{"spec.callerTokenDigests[0]"}},
	{"a repeated digest", func(a *ClaudeManagedAgent) { a.Spec.CallerTokenDigests = []string{digestA, digestB, digestA} }, []string{"spec.callerTokenDigests[2]"}},

	{"no turn limits", func(a *ClaudeManagedAgent) { a.Spec.TurnLimits = nil }, nil},
	{"empty turn limits", func(a *ClaudeManagedAgent) { a.Spec.TurnLimits = &TurnLimits{} }, nil},
	{"turn limits at their lower bounds", func(a *ClaudeManagedAgent) {
		a.Spec.TurnLimits = &TurnLimits{MaxListCost: "0.01", Timeout: &metav1.Duration{Duration: minTurnTimeout}}
	}, nil},
	{"turn limits at their upper bounds", func(a *ClaudeManagedAgent) {
		a.Spec.TurnLimits = &TurnLimits{MaxListCost: "1000.00", Timeout: &metav1.Duration{Duration: maxTurnTimeout}}
	}, nil},
	{"a list cost of nothing", func(a *ClaudeManagedAgent) { a.Spec.TurnLimits.MaxListCost = "0" }, []string{"spec.turnLimits.maxListCost"}},
	{"a list cost past the cap", func(a *ClaudeManagedAgent) { a.Spec.TurnLimits.MaxListCost = "1000.01" }, []string{"spec.turnLimits.maxListCost"}},
	{"a list cost with three decimals", func(a *ClaudeManagedAgent) { a.Spec.TurnLimits.MaxListCost = "0.015" }, []string{"spec.turnLimits.maxListCost"}},
	{"a list cost that is not a number", func(a *ClaudeManagedAgent) { a.Spec.TurnLimits.MaxListCost = "twenty" }, []string{"spec.turnLimits.maxListCost"}},
	{"a list cost with a leading zero", func(a *ClaudeManagedAgent) { a.Spec.TurnLimits.MaxListCost = "020" }, []string{"spec.turnLimits.maxListCost"}},
	{"a list cost with no whole part", func(a *ClaudeManagedAgent) { a.Spec.TurnLimits.MaxListCost = ".5" }, []string{"spec.turnLimits.maxListCost"}},
	{"a timeout under a minute", func(a *ClaudeManagedAgent) {
		a.Spec.TurnLimits.Timeout = &metav1.Duration{Duration: 30 * time.Second}
	}, []string{"spec.turnLimits.timeout"}},
	{"a timeout past a day", func(a *ClaudeManagedAgent) {
		a.Spec.TurnLimits.Timeout = &metav1.Duration{Duration: 25 * time.Hour}
	}, []string{"spec.turnLimits.timeout"}},

	{"a defined agent", defined(func(*AgentDefinition) {}), nil},
	{"Anthropic's example agent", defined(func(d *AgentDefinition) { *d = *codingAssistant() }), nil},
	{"a defined agent with only a model", defined(func(d *AgentDefinition) { *d = AgentDefinition{Model: &AgentModel{ID: "claude-opus-5-5"}} }), nil},
	{"a defined agent at every cap", defined(func(d *AgentDefinition) { *d = *atEveryCap() }), nil},
	{"a defined agent with blocked domains", defined(func(d *AgentDefinition) {
		d.Tools[0].Configs[2].AllowedDomains, d.Tools[0].Configs[2].BlockedDomains = nil, []string{"ads.example.com"}
	}), nil},

	{"agentId and agent both", func(a *ClaudeManagedAgent) {
		defined(func(*AgentDefinition) {})(a)
		a.Spec.AgentID = "agent_1"
	}, []string{"spec.agentId"}},
	{"no model", defined(func(d *AgentDefinition) { d.Model = nil }), []string{"spec.agent.model"}},
	{"a model with no ID", defined(func(d *AgentDefinition) { d.Model.ID = "" }), []string{"spec.agent.model.id"}},
	{"a model ID past the cap", defined(func(d *AgentDefinition) { d.Model.ID = strings.Repeat("a", MaxModelIDLength+1) }), []string{"spec.agent.model.id"}},
	{"a model ID in upper case", defined(func(d *AgentDefinition) { d.Model.ID = "Claude-opus-5-5" }), []string{"spec.agent.model.id"}},
	{"an effort the API has not", defined(func(d *AgentDefinition) { d.Model.Effort = "extreme" }), []string{"spec.agent.model.effort"}},
	{"a speed the API has not", defined(func(d *AgentDefinition) { d.Model.Speed = "slow" }), []string{"spec.agent.model.speed"}},
	{"a name past the cap", defined(func(d *AgentDefinition) { d.Name = strings.Repeat("é", maxName+1) }), []string{"spec.agent.name"}},
	{"a description past the cap", defined(func(d *AgentDefinition) { d.Description = strings.Repeat("é", maxDescription+1) }), []string{"spec.agent.description"}},
	{"a system prompt past the cap", defined(func(d *AgentDefinition) { d.System = strings.Repeat("é", maxSystem+1) }), []string{"spec.agent.system"}},

	{"21 MCP servers", defined(func(d *AgentDefinition) { d.MCPServers, d.Tools = servers(maxMCPServers + 1) }), []string{"spec.agent.mcpServers"}},
	{"an MCP server of another type", defined(func(d *AgentDefinition) { d.MCPServers[0].Type = "sse" }), []string{"spec.agent.mcpServers[0].type"}},
	{"an MCP server name past the cap", defined(func(d *AgentDefinition) {
		d.MCPServers[0].Name = strings.Repeat("a", maxMCPServerName+1)
		d.Tools[1].MCPServerName = d.MCPServers[0].Name
	}), []string{"spec.agent.mcpServers[0].name", "spec.agent.tools[1].mcpServerName"}},
	{"an MCP server name on two lines", defined(func(d *AgentDefinition) {
		d.MCPServers[0].Name = "git\nhub"
		d.Tools[1].MCPServerName = d.MCPServers[0].Name
	}), []string{"spec.agent.mcpServers[0].name"}},
	{"an MCP server with no URL", defined(func(d *AgentDefinition) { d.MCPServers[0].URL = "" }), []string{"spec.agent.mcpServers[0].url"}},
	{"an MCP server over http", defined(func(d *AgentDefinition) { d.MCPServers[0].URL = "http://mcp.github.example.com/mcp" }), []string{"spec.agent.mcpServers[0].url"}},
	{"an MCP server URL with user information", defined(func(d *AgentDefinition) {
		d.MCPServers[0].URL = "https://user:fake-password@mcp.github.example.com/mcp"
	}), []string{"spec.agent.mcpServers[0].url"}},
	{"an MCP server URL with no host", defined(func(d *AgentDefinition) { d.MCPServers[0].URL = "https:///mcp" }), []string{"spec.agent.mcpServers[0].url"}},
	{"an MCP server URL past the cap", defined(func(d *AgentDefinition) {
		d.MCPServers[0].URL = "https://mcp.example.com/" + strings.Repeat("a", maxURL)
	}), []string{"spec.agent.mcpServers[0].url"}},
	{"two MCP servers of one name", defined(func(d *AgentDefinition) { d.MCPServers = append(d.MCPServers, d.MCPServers[0]) }), []string{"spec.agent.mcpServers[1]"}},

	{"22 tools", defined(func(d *AgentDefinition) {
		d.MCPServers, d.Tools = nil, make([]AgentTool, maxTools+1)
		for i := range d.Tools {
			d.Tools[i].Type = AgentToolsetType
		}
	}), []string{"spec.agent.tools"}},
	{"a tool with no type", defined(func(d *AgentDefinition) { d.Tools[0] = AgentTool{} }), []string{"spec.agent.tools[0].type"}},
	{"a custom tool", defined(func(d *AgentDefinition) { d.Tools[0] = AgentTool{Type: "custom"} }), []string{"spec.agent.tools[0].type"}},
	{"two agent toolsets", defined(func(d *AgentDefinition) { d.Tools = append(d.Tools, AgentTool{Type: AgentToolsetType}) }), []string{"spec.agent.tools"}},
	{"an mcp_toolset with no mcpServerName", defined(func(d *AgentDefinition) { d.Tools[1].MCPServerName = "" }),
		[]string{"spec.agent.tools[1]", "spec.agent", "spec.agent"}},
	{"an agent toolset with an mcpServerName", defined(func(d *AgentDefinition) { d.Tools[0].MCPServerName = "github" }), []string{"spec.agent.tools[0]"}},
	{"an mcpServerName past the cap", defined(func(d *AgentDefinition) {
		d.Tools = append(d.Tools, AgentTool{Type: MCPToolsetType, MCPServerName: strings.Repeat("a", maxMCPServerName+1)})
	}), []string{"spec.agent.tools[2].mcpServerName", "spec.agent"}},
	{"an mcp_toolset that names a server mcpServers does not declare", defined(func(d *AgentDefinition) {
		d.Tools = append(d.Tools, AgentTool{Type: MCPToolsetType, MCPServerName: "gitlab"})
	}), []string{"spec.agent"}},
	{"a server that no mcp_toolset names", defined(func(d *AgentDefinition) {
		d.MCPServers = append(d.MCPServers, MCPServer{Name: "gitlab", URL: "https://mcp.gitlab.example.com/mcp"})
	}), []string{"spec.agent"}},
	{"a server that two mcp_toolsets name", defined(func(d *AgentDefinition) { d.Tools = append(d.Tools, d.Tools[1]) }), []string{"spec.agent"}},

	{"an agent toolset config that names another tool", defined(func(d *AgentDefinition) { d.Tools[0].Configs[0].Name = "browser" }), []string{"spec.agent.tools[0]"}},
	{"an agent toolset config named twice", defined(func(d *AgentDefinition) {
		d.Tools[0].Configs = append(d.Tools[0].Configs, ToolConfig{Name: "bash"})
	}), []string{"spec.agent.tools[0].configs[3]"}},
	{"an MCP tool config named twice", defined(func(d *AgentDefinition) {
		d.Tools[1].Configs = append(d.Tools[1].Configs, ToolConfig{Name: "get_pull_request"})
	}), []string{"spec.agent.tools[1].configs[1]"}},
	{"65 MCP tool configs", defined(func(d *AgentDefinition) { d.Tools[1].Configs = toolConfigs(maxMCPToolConfigs + 1) }), []string{"spec.agent.tools[1].configs"}},
	{"an MCP tool config with no name", defined(func(d *AgentDefinition) { d.Tools[1].Configs[0].Name = "" }), []string{"spec.agent.tools[1].configs[0].name"}},
	{"an MCP tool name past the cap", defined(func(d *AgentDefinition) { d.Tools[1].Configs[0].Name = strings.Repeat("é", maxToolName+1) }),
		[]string{"spec.agent.tools[1].configs[0].name"}},
	{"a permission policy the API has not", defined(func(d *AgentDefinition) { d.Tools[0].DefaultConfig.PermissionPolicy.Type = "never" }),
		[]string{"spec.agent.tools[0].defaultConfig.permissionPolicy.type"}},
	{"a permission policy with no type", defined(func(d *AgentDefinition) { d.Tools[1].Configs[0].PermissionPolicy = &PermissionPolicy{} }),
		[]string{"spec.agent.tools[1].configs[0].permissionPolicy.type"}},

	{"allowedDomains and blockedDomains both", defined(func(d *AgentDefinition) { d.Tools[0].Configs[2].BlockedDomains = []string{"ads.example.com"} }),
		[]string{"spec.agent.tools[0].configs[2]"}},
	{"an empty allowedDomains", defined(func(d *AgentDefinition) { d.Tools[0].Configs[2].AllowedDomains = []string{} }),
		[]string{"spec.agent.tools[0].configs[2].allowedDomains"}},
	{"65 allowed domains", defined(func(d *AgentDefinition) { d.Tools[0].Configs[2].AllowedDomains = domains(maxDomains+1, 12) }),
		[]string{"spec.agent.tools[0].configs[2].allowedDomains"}},
	{"a domain past the cap", defined(func(d *AgentDefinition) { d.Tools[0].Configs[2].AllowedDomains = domains(1, maxDomainLength+1) }),
		[]string{"spec.agent.tools[0].configs[2].allowedDomains[0]"}},
	{"a domain with a scheme", defined(func(d *AgentDefinition) { d.Tools[0].Configs[2].AllowedDomains = []string{"https://docs.example.com"} }),
		[]string{"spec.agent.tools[0].configs[2].allowedDomains[0]"}},
	{"a domain in upper case", defined(func(d *AgentDefinition) {
		d.Tools[0].Configs[2].BlockedDomains, d.Tools[0].Configs[2].AllowedDomains = []string{"Ads.example.com"}, nil
	}),
		[]string{"spec.agent.tools[0].configs[2].blockedDomains[0]"}},
	{"a wildcard domain", defined(func(d *AgentDefinition) { d.Tools[0].Configs[2].AllowedDomains = []string{"*.example.com"} }),
		[]string{"spec.agent.tools[0].configs[2].allowedDomains[0]"}},
	{"a repeated domain", defined(func(d *AgentDefinition) { d.Tools[0].Configs[2].AllowedDomains = []string{"pkg.go.dev", "pkg.go.dev"} }),
		[]string{"spec.agent.tools[0].configs[2].allowedDomains[1]"}},
	{"blockedDomains on bash", defined(func(d *AgentDefinition) { d.Tools[0].Configs[0].BlockedDomains = []string{"ads.example.com"} }),
		[]string{"spec.agent.tools[0]"}},
	{"allowedDomains on an MCP tool named web_fetch", defined(func(d *AgentDefinition) {
		d.Tools[1].Configs[0] = ToolConfig{Name: "web_fetch", AllowedDomains: []string{"docs.example.com"}}
	}), []string{"spec.agent.tools[1]"}},

	{"no name", func(a *ClaudeManagedAgent) { a.Name = "" }, []string{"metadata.name"}},
	{"a name that is not a DNS subdomain", func(a *ClaudeManagedAgent) { a.Name = "PR_Reviewer" }, []string{"metadata.name"}},
	{"no namespace", func(a *ClaudeManagedAgent) { a.Namespace = "" }, []string{"metadata.namespace"}},
	{"a namespace that is not a DNS label", func(a *ClaudeManagedAgent) { a.Namespace = "team.a" }, []string{"metadata.namespace"}},

	{"every problem at once", func(a *ClaudeManagedAgent) {
		a.Spec = ClaudeManagedAgentSpec{VaultIDs: []string{"x", "x"}}
	}, []string{"spec.agentId", "spec.environmentId", "spec.vaultIds[0]", "spec.vaultIds[1]", "spec.callerTokenDigests"}},
}

func TestValidate(t *testing.T) {
	for _, tc := range validateCases {
		t.Run(tc.name, func(t *testing.T) {
			a := valid()
			tc.mutate(a)
			a.Default()
			got := problemPaths(a.Validate())
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Errorf("Validate problems at %q, want %q\nerror: %v", got, tc.want, a.Validate())
			}
		})
	}
}

// problemPaths returns the field path of each problem in err, in order.
func problemPaths(err error) []string {
	if err == nil {
		return nil
	}
	var paths []string
	for line := range strings.SplitSeq(err.Error(), "\n") {
		path, _, _ := strings.Cut(line, ": ")
		paths = append(paths, path)
	}
	return paths
}

// TestValidateNeverQuotesAValue holds the problems to fixed text: the add-on writes them to the status, which more
// people read than the object's writers, and a value there could be another team's ID or a token pasted by mistake.
func TestValidateNeverQuotesAValue(t *testing.T) {
	const marker = "Zq7Xv"
	a := valid()
	a.Name, a.Namespace = "bad_"+marker, "bad_"+marker
	a.Spec = ClaudeManagedAgentSpec{
		AgentID:            "agent-" + marker,
		EnvironmentID:      "env-" + marker,
		VaultIDs:           []string{"vlt-" + marker, "vlt-" + marker},
		CallerTokenDigests: []string{"test-token-" + marker, "test-token-" + marker},
		TurnLimits:         &TurnLimits{MaxListCost: marker, Timeout: &metav1.Duration{Duration: 7777 * time.Hour}},
		AgentRef:           &LocalRef{Name: marker},
		EnvironmentRef:     &Ref{Name: marker, Namespace: marker},
	}
	a.Spec.Agent = &AgentDefinition{
		Name:  strings.Repeat(marker, maxName),
		Model: &AgentModel{ID: marker, Effort: marker, Speed: marker},
		MCPServers: []MCPServer{
			{Type: marker, Name: marker + "\n", URL: "http://" + marker},
			{Name: marker + "\n", URL: "https://" + marker + "@" + marker},
		},
		Tools: []AgentTool{
			{Type: marker, MCPServerName: marker},
			{Type: AgentToolsetType, MCPServerName: marker, DefaultConfig: &ToolDefaultConfig{PermissionPolicy: &PermissionPolicy{Type: marker}},
				Configs: []ToolConfig{
					{Name: marker, AllowedDomains: []string{marker, marker}, BlockedDomains: []string{marker}},
					{Name: marker},
				}},
			{Type: AgentToolsetType},
			{Type: MCPToolsetType, MCPServerName: marker + "x"},
		},
	}
	a.Default()
	err := a.Validate()
	if err == nil {
		t.Fatal("Validate accepted an agent with every field bad")
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("a problem quotes a value of the object:\n%v", err)
	}
}

// TestReferenceShapesAreKubernetesNames holds the shapes and caps of a reference's name and namespace to
// k8s.io/apimachinery's own checks of an object's name (a DNS subdomain) and a namespace (a DNS label), and the
// namespace's optional shape to the same one but for the empty string, which reads as left out.
func TestReferenceShapesAreKubernetesNames(t *testing.T) {
	names := every([]string{"a", "0", "-", ".", "A", "_"}, 3)
	for _, n := range []int{62, 63, 64, MaxObjectNameLength - 1, MaxObjectNameLength, MaxObjectNameLength + 1} {
		names = append(names, strings.Repeat("a", n), objectName(n))
	}
	names = append(names, "a\n", "a.b\n", " a", "é", "a..b", "a.-b")
	shaped := func(v string, maxLen int, shape *regexp.Regexp) bool { return len(v) <= maxLen && shape.MatchString(v) }
	for _, v := range names {
		if got, want := shaped(v, MaxObjectNameLength, objectNamePattern), len(validation.IsDNS1123Subdomain(v)) == 0; got != want {
			t.Errorf("object name %q: ObjectNamePattern and MaxObjectNameLength say %v, IsDNS1123Subdomain %v", v, got, want)
		}
		if got, want := shaped(v, MaxNamespaceLength, namespacePattern), len(validation.IsDNS1123Label(v)) == 0; got != want {
			t.Errorf("namespace %q: NamespacePattern and MaxNamespaceLength say %v, IsDNS1123Label %v", v, got, want)
		}
		if got, want := optionalNamespacePattern.MatchString(v), v == "" || namespacePattern.MatchString(v); got != want {
			t.Errorf("namespace %q: the optional pattern says %v, want %v", v, got, want)
		}
	}
}

func TestDefaultChangesNothing(t *testing.T) {
	a, b := valid(), valid()
	b.Spec.VaultIDs, b.Spec.CallerTokenDigests = nil, nil
	a.Default()
	if !reflect.DeepEqual(a, valid()) {
		t.Errorf("Default changed a full agent: %+v", a)
	}
	b.Default()
	if b.Spec.VaultIDs != nil || b.Spec.CallerTokenDigests != nil {
		t.Errorf("Default filled lists left empty: %+v", b.Spec)
	}
	// A defined agent's fields left out stay left out: the add-on, not Default, names an agent with no name, and the
	// API fills the rest.
	sparse := func() *AgentDefinition {
		return &AgentDefinition{Model: &AgentModel{ID: "claude-opus-5-5"}, MCPServers: []MCPServer{{Name: "s", URL: "https://s"}}}
	}
	for _, newDefinition := range []func() *AgentDefinition{prReviewer, sparse} {
		c := valid()
		c.Spec.AgentID, c.Spec.Agent = "", newDefinition()
		c.Default()
		if want := newDefinition(); !reflect.DeepEqual(c.Spec.Agent, want) {
			t.Errorf("Default changed a defined agent: %s, want %s", specText(t, c), specText(t, &ClaudeManagedAgent{Spec: ClaudeManagedAgentSpec{Agent: want}}))
		}
	}
}

// A list cost reads as an exact number of cents, with no float on the way: one decimal is tens of cents.
func TestMaxListCostCents(t *testing.T) {
	for _, tc := range []struct {
		cost  string
		cents int64
		ok    bool
	}{
		{"20", 2000, true},
		{"0.5", 50, true},
		{"0.05", 5, true},
		{"0.01", 1, true},
		{"19.99", 1999, true},
		{"1000.00", 100000, true},
		{"9999.99", 999999, true},
		{"0", 0, true},
		{"", 0, false},
		{"0.015", 0, false},
		{"1e3", 0, false},
		{"-1", 0, false},
	} {
		cents, ok := (&TurnLimits{MaxListCost: tc.cost}).MaxListCostCents()
		if cents != tc.cents || ok != tc.ok {
			t.Errorf("MaxListCostCents(%q) = %d, %v; want %d, %v", tc.cost, cents, ok, tc.cents, tc.ok)
		}
	}
	if cents, ok := (*TurnLimits)(nil).MaxListCostCents(); cents != 0 || ok {
		t.Errorf("no turn limits read as %d cents, %v", cents, ok)
	}
	if d := (*TurnLimits)(nil).TimeoutDuration(); d != 0 {
		t.Errorf("no turn limits read as a timeout of %s", d)
	}
}

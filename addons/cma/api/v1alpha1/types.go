package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ClaudeManagedAgent declares one Claude Managed Agents agent for the CMA add-on to serve as an A2A agent of its own,
// at /a2a/agents/<namespace>/<name>, to the callers whose token digests it lists. It names an agent made in the
// workspace (agentId), defines one (agent), or references one that Crossplane's provider-claude-managed-agents makes
// (agentRef). The add-on serves it only when the operator's allowlist lets its namespace use every ID it names, and make
// each reference, and writes the outcome to its status.
//
// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Accepted",type=string,JSONPath=`.status.conditions[?(@.type=="Accepted")].status`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Synced",type=string,JSONPath=`.status.conditions[?(@.type=="Synced")].status`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.url`
type ClaudeManagedAgent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`

	Spec ClaudeManagedAgentSpec `json:"spec"`
	// Status is the observed state of the agent, written by the add-on through the status subresource.
	// +optional
	Status ClaudeManagedAgentStatus `json:"status,omitzero"`
}

// ClaudeManagedAgentList is a list of ClaudeManagedAgent.
//
// +kubebuilder:object:root=true
type ClaudeManagedAgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`

	Items []ClaudeManagedAgent `json:"items"`
}

// ClaudeManagedAgentSpec is the desired state of a ClaudeManagedAgent: the Managed Agents agent each new session runs,
// named or defined, the environment and vaults each new session is created with, and who may call it. Set exactly one
// of agentId, agent and agentRef, and exactly one of environmentId and environmentRef.
//
// +kubebuilder:validation:XValidation:rule="[has(self.agentId), has(self.agent), has(self.agentRef)].exists_one(x, x)",message="set exactly one of agentId, agent and agentRef",fieldPath=".agentId"
// +kubebuilder:validation:XValidation:rule="has(self.environmentId) != has(self.environmentRef)",message="set exactly one of environmentId and environmentRef",fieldPath=".environmentId"
type ClaudeManagedAgentSpec struct {
	// AgentID is the Managed Agents agent, made in the workspace, that each new session runs: agent_ and then letters
	// and digits, at most 128 characters. Set exactly one of agentId, agent and agentRef.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^agent_[A-Za-z0-9]+$`
	// +optional
	AgentID string `json:"agentId,omitempty"`
	// Agent defines the Managed Agents agent that each new session runs, in the structure of the Agents API's create
	// request with its names in camelCase. The add-on makes the agent in the workspace and keeps it as this field says.
	// Set exactly one of agentId, agent and agentRef.
	// +optional
	Agent *AgentDefinition `json:"agent,omitempty"`
	// AgentRef names an Agent of managedagents.anthropic.m.agentkourier.dev in this resource's namespace. Each new
	// session runs the agent whose ID is in the Agent's crossplane.io/external-name annotation, and follows it when it
	// changes. The namespace must hold the ID: the add-on gives it to the first namespace in which an Agent that is Ready
	// carries it, and to none while several carry it and it cannot tell which was the first. The operator's allowlist must
	// allow the agent too: the add-on reads it in the workspace before it serves it, and every 5 minutes after. Set exactly
	// one of agentId, agent and agentRef.
	// +optional
	AgentRef *LocalRef `json:"agentRef,omitempty"`
	// EnvironmentID is the Managed Agents environment that each new session runs in: env_ and then letters and digits,
	// at most 128 characters. Set exactly one of environmentId and environmentRef.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^env_[A-Za-z0-9]+$`
	// +optional
	EnvironmentID string `json:"environmentId,omitempty"`
	// EnvironmentRef names an Environment of managedagents.anthropic.m.agentkourier.dev, in this resource's namespace or
	// in another. The operator's allowlist must let this namespace reference it: its own Environments as a whole, and each
	// of another namespace by name. Each new session runs in the environment whose ID is in the Environment's
	// crossplane.io/external-name annotation, as agentRef has it. Set exactly one of environmentId and environmentRef.
	// +optional
	EnvironmentRef *Ref `json:"environmentRef,omitempty"`
	// VaultIDs are the vaults that each new session is created with, in order: each vlt_ and then letters and digits,
	// at most 128 characters, at most 16 of them, with no repeat. A session keeps the vaults it was created with. The
	// list is atomic, since its order matters: a writer replaces it whole.
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=128
	// +kubebuilder:validation:items:Pattern=`^vlt_[A-Za-z0-9]+$`
	// +kubebuilder:validation:XValidation:rule="self.all(v, self.exists_one(w, w == v))",message="must not repeat a vault ID"
	// +listType=atomic
	// +optional
	VaultIDs []string `json:"vaultIds,omitempty"`
	// CallerTokenDigests are the SHA-256 digests of the tokens that may call the agent, each sha256: and then 64
	// lower-case hex digits: 1 to 4 of them, with no repeat. A digest can be read by anyone who can read this object,
	// so each token must be random and long (at least 32 random bytes): a short or guessable one can be found from its
	// digest.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=4
	// +kubebuilder:validation:items:Pattern=`^sha256:[0-9a-f]{64}$`
	// +listType=set
	CallerTokenDigests []string `json:"callerTokenDigests"`
	// TurnLimits bound each turn of the agent's sessions, in spend and in time. Left out, a turn has neither bound.
	// +optional
	TurnLimits *TurnLimits `json:"turnLimits,omitempty"`
}

// TurnLimits bound each turn of a ClaudeManagedAgent's sessions; a field left out bounds nothing. Each turn gets the
// bounds anew: they are not shared by the turns of a session.
type TurnLimits struct {
	// MaxListCost is the most one turn may spend, in US dollars at list price, as a decimal string with at most two
	// decimal places: 0.01 to 1000. Each new session is created with a Managed Agents budget of that amount, and before
	// each later turn the add-on sets the session's budget to what it has spent so far plus that amount. At the
	// ceiling the session makes no more model requests, and the turn fails.
	// +kubebuilder:validation:MaxLength=7
	// +kubebuilder:validation:Pattern=`^(0|[1-9][0-9]{0,3})(\.[0-9]{1,2})?$`
	// +kubebuilder:validation:XValidation:rule="double(self) >= 0.01 && double(self) <= 1000.0",message="must be between 0.01 and 1000"
	// +optional
	MaxListCost string `json:"maxListCost,omitempty"`
	// Timeout is how long one turn may run, as a duration such as 60m: 1m to 24h. Past it the add-on interrupts the
	// session and fails the turn with the code timeout. The session stays, and its next turn starts as usual.
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^([-+]?0|[-+]?([0-9]*\.?[0-9]*(ns|us|µs|μs|ms|s|m|h))+)$`
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m') && duration(self) <= duration('24h')",message="must be between 1m and 24h"
	// +optional
	Timeout *metav1.Duration `json:"timeout,omitempty"`
}

// ClaudeManagedAgentStatus is the observed state of a ClaudeManagedAgent.
type ClaudeManagedAgentStatus struct {
	// URL is the agent's A2A URL, for the url of an a2a AgentBackend, set once the agent is accepted.
	// +optional
	URL string `json:"url,omitempty"`
	// AgentID is the Managed Agents agent the resource is served on: spec.agentId, the agent the add-on made for
	// spec.agent, or the one spec.agentRef resolves to.
	// +optional
	AgentID string `json:"agentId,omitempty"`
	// EnvironmentID is the Managed Agents environment the resource is served in: spec.environmentId, or the one
	// spec.environmentRef resolves to.
	// +optional
	EnvironmentID string `json:"environmentId,omitempty"`
	// AgentVersion is the version of the defined agent that the add-on last wrote; absent for a named agent.
	// +optional
	AgentVersion int64 `json:"agentVersion,omitempty"`
	// Conditions are the agent's states, one per type: Accepted, Ready and, for a defined agent, Synced. The
	// observedGeneration of a condition is the generation of the object it describes.
	// +kubebuilder:validation:MaxItems=16
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// The CEL rules of a spec and an agent definition copy rules of Validate and refuse nothing that Validate accepts, with
// one known exception: an agentId written as "" beside agent or agentRef, or an environmentId written as "" beside
// environmentRef, is refused, by the ID's pattern and the one-of rule, and Validate, which cannot tell "" from a field
// left out, accepts it. A string that Validate reads as unset counts as unset here
// too: a missing field, or an empty string where the rule says so. Each rule walks bounded lists only (the tools, their
// configs and the MCP servers) and none reads system, so the cost an apiserver estimates for them stays small. A tool's
// type, an MCP server's type, an effort, a speed and a permission policy are written as patterns and not as enums, and
// a name's least length as a pattern and not as minLength, so that crd_test.go's evaluation of the schema needs no
// keyword beyond those it applies. (Not in the doc comments below, which kubectl explain prints.)

// LocalRef names an object in the ClaudeManagedAgent's own namespace.
type LocalRef struct {
	// Name is the object's name: at most 253 lower-case letters, digits, '-' or '.', starting and ending with a letter
	// or digit.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
}

// Ref names an object by its name and, when it is not in the ClaudeManagedAgent's own namespace, by its namespace.
type Ref struct {
	// Name is the object's name: at most 253 lower-case letters, digits, '-' or '.', starting and ending with a letter
	// or digit.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
	// Namespace is the object's namespace: at most 63 lower-case letters, digits or '-', starting and ending with a
	// letter or digit. Left out, the ClaudeManagedAgent's own.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?)?$`
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// AgentDefinition is a Managed Agents agent as a ClaudeManagedAgent defines it: the Agents API's create request, field
// for field, with its names in camelCase (mcp_servers is mcpServers, default_config is defaultConfig). The API's other
// fields (skills, multiagent, executionIdentity, metadata, the model's inferenceGeo, the web tools' other settings)
// are not taken. Each mcp_toolset tool names a server of mcpServers, and each server is named by exactly one.
//
// +kubebuilder:validation:XValidation:rule="!has(self.tools) || self.tools.all(t, t.type != 'mcp_toolset' || (has(t.mcpServerName) && has(self.mcpServers) && self.mcpServers.exists(s, s.name == t.mcpServerName)))",message="every mcp_toolset tool must name a server of mcpServers"
// +kubebuilder:validation:XValidation:rule="!has(self.mcpServers) || self.mcpServers.all(s, has(self.tools) && self.tools.exists_one(t, t.type == 'mcp_toolset' && has(t.mcpServerName) && t.mcpServerName == s.name))",message="every server of mcpServers must be named by exactly one mcp_toolset tool"
type AgentDefinition struct {
	// Name is the agent's name in the workspace: at most 256 characters. Left out, the add-on names the agent
	// <namespace>/<name> of this resource, cut to 256 characters.
	// +kubebuilder:validation:MaxLength=256
	// +optional
	Name string `json:"name,omitempty"`
	// Description says what the agent does: at most 2048 characters.
	// +kubebuilder:validation:MaxLength=2048
	// +optional
	Description string `json:"description,omitempty"`
	// Model is the model that runs the agent, and how.
	Model *AgentModel `json:"model"`
	// System is the agent's system prompt: at most 100000 characters.
	// +kubebuilder:validation:MaxLength=100000
	// +optional
	System string `json:"system,omitempty"`
	// MCPServers are the MCP servers the agent connects to: at most 20, each with a name of its own. Anthropic
	// connects to them, not the agent's environment, so each must be reachable from Anthropic. A vault of spec.vaultIds
	// supplies a server's credential.
	// +kubebuilder:validation:MaxItems=20
	// +listType=map
	// +listMapKey=name
	// +optional
	MCPServers []MCPServer `json:"mcpServers,omitempty"`
	// Tools are the agent's tools, at most 21: at most one agent_toolset_20260401, the built-in tools, and one
	// mcp_toolset for each server of mcpServers. Left out, the agent has no tools.
	// +kubebuilder:validation:MaxItems=21
	// +kubebuilder:validation:XValidation:rule="size(self.filter(t, t.type == 'agent_toolset_20260401')) <= 1",message="must have at most one tool of type agent_toolset_20260401"
	// +listType=atomic
	// +optional
	Tools []AgentTool `json:"tools,omitempty"`
}

// AgentModel is the model that runs an agent, in the object form of the Agents API's model.
type AgentModel struct {
	// ID is the model's ID, such as claude-opus-5-5: lower-case letters, digits, '.' and '-', starting with a letter or
	// digit, at most 128 characters.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9.-]*$`
	ID string `json:"id"`
	// Effort is how hard the model works on each call: low, medium, high, xhigh or max. Left out, the model's default.
	// +kubebuilder:validation:Pattern=`^(low|medium|high|xhigh|max)?$`
	// +optional
	Effort string `json:"effort,omitempty"`
	// Speed is standard or fast; not every model has fast. Left out, standard.
	// +kubebuilder:validation:Pattern=`^(standard|fast)?$`
	// +optional
	Speed string `json:"speed,omitempty"`
}

// MCPServer is an MCP server an agent connects to, by URL.
type MCPServer struct {
	// Type is url, the only type. Left out, url.
	// +kubebuilder:validation:Pattern=`^(url)?$`
	// +optional
	Type string `json:"type,omitempty"`
	// Name is the server's name, which an mcp_toolset tool names: 1 to 255 characters, on one line.
	// +kubebuilder:validation:MaxLength=255
	// +kubebuilder:validation:Pattern=`^.+$`
	Name string `json:"name"`
	// URL is the server's endpoint: https:// and then a host, with no user information and no white space, at most
	// 2048 characters.
	// +kubebuilder:validation:MaxLength=2048
	// +kubebuilder:validation:Pattern=`^https://[^\s/?#@]+([/?#]\S*)?$`
	URL string `json:"url"`
}

// AgentTool is one entry of an agent's tools, told apart by its type: agent_toolset_20260401, the built-in tools
// (bash, edit, read, write, glob, grep, web_fetch and web_search), or mcp_toolset, the tools of the server of
// mcpServers that mcpServerName names.
//
// +kubebuilder:validation:XValidation:rule=`(self.type == 'mcp_toolset') == (has(self.mcpServerName) && self.mcpServerName != "")`,message="mcpServerName is required with type mcp_toolset and not allowed with any other type"
// +kubebuilder:validation:XValidation:rule="self.type != 'agent_toolset_20260401' || !has(self.configs) || self.configs.all(c, c.name in ['bash', 'edit', 'read', 'write', 'glob', 'grep', 'web_fetch', 'web_search'])",message="each config of an agent_toolset_20260401 tool must name bash, edit, read, write, glob, grep, web_fetch or web_search"
// +kubebuilder:validation:XValidation:rule="!has(self.configs) || self.configs.all(c, !(has(c.allowedDomains) || has(c.blockedDomains)) || (self.type == 'agent_toolset_20260401' && c.name in ['web_fetch', 'web_search']))",message="allowedDomains and blockedDomains are allowed only on the web_fetch and web_search configs of an agent_toolset_20260401 tool"
type AgentTool struct {
	// Type is agent_toolset_20260401 or mcp_toolset.
	// +kubebuilder:validation:Pattern=`^(agent_toolset_20260401|mcp_toolset)$`
	Type string `json:"type"`
	// MCPServerName names the server of mcpServers whose tools an mcp_toolset tool gives the agent: at most 255
	// characters. Required with type mcp_toolset, and not allowed with agent_toolset_20260401.
	// +kubebuilder:validation:MaxLength=255
	// +optional
	MCPServerName string `json:"mcpServerName,omitempty"`
	// DefaultConfig applies to every tool of the set that configs does not name.
	// +optional
	DefaultConfig *ToolDefaultConfig `json:"defaultConfig,omitempty"`
	// Configs set single tools of the set apart from defaultConfig, each named once: for agent_toolset_20260401, one of
	// the eight built-in tools; for mcp_toolset, at most 64 of the server's tools.
	// +kubebuilder:validation:MaxItems=64
	// +listType=map
	// +listMapKey=name
	// +optional
	Configs []ToolConfig `json:"configs,omitempty"`
}

// ToolDefaultConfig is what applies to the tools of a set that no config names.
type ToolDefaultConfig struct {
	// Enabled says whether the tools are available to the agent. Left out, they are.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
	// PermissionPolicy says whether a call of the tools runs at once or waits for approval. Left out, the API's default:
	// always_allow for agent_toolset_20260401, always_ask for mcp_toolset.
	// +optional
	PermissionPolicy *PermissionPolicy `json:"permissionPolicy,omitempty"`
}

// ToolConfig is the configuration of one tool of a set.
//
// +kubebuilder:validation:XValidation:rule="!has(self.allowedDomains) || !has(self.blockedDomains)",message="set at most one of allowedDomains and blockedDomains"
type ToolConfig struct {
	// Name is the tool's name: 1 to 128 characters, on one line. In agent_toolset_20260401 it is bash, edit, read, write,
	// glob, grep, web_fetch or web_search.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^.+$`
	Name string `json:"name"`
	// Enabled says whether the tool is available to the agent. Left out, defaultConfig says.
	// +optional
	Enabled *bool `json:"enabled,omitempty"`
	// PermissionPolicy says whether a call of the tool runs at once or waits for approval. Left out, defaultConfig says.
	// +optional
	PermissionPolicy *PermissionPolicy `json:"permissionPolicy,omitempty"`
	// AllowedDomains are the only domains web_fetch or web_search reaches, and their subdomains: 1 to 64 lower-case DNS
	// names of at most 253 characters, with no repeat. Only on web_fetch and web_search of agent_toolset_20260401, and
	// not with blockedDomains.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`
	// +listType=set
	// +optional
	AllowedDomains []string `json:"allowedDomains,omitzero"`
	// BlockedDomains are domains web_fetch or web_search never reaches, nor their subdomains: 1 to 64 lower-case DNS
	// names of at most 253 characters, with no repeat. Only on web_fetch and web_search of agent_toolset_20260401, and
	// not with allowedDomains.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`
	// +listType=set
	// +optional
	BlockedDomains []string `json:"blockedDomains,omitzero"`
}

// PermissionPolicy says whether a tool's call runs at once or waits for approval, in the object form of the Agents
// API's permission_policy.
type PermissionPolicy struct {
	// Type is always_allow, always_ask or auto.
	// +kubebuilder:validation:Pattern=`^(always_allow|always_ask|auto)$`
	Type string `json:"type"`
}

// Default fills the fields left empty. A ClaudeManagedAgent has none to fill; the method keeps the shape that the
// root module's kinds have, Default and then Validate.
func (a *ClaudeManagedAgent) Default() {}

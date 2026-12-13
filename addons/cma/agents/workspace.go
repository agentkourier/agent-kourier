package agents

import (
	"context"
	"fmt"
	"time"
)

// Workspace is the Claude Managed Agents workspace's agents, as the leader defines and checks them: it creates an agent
// for a ClaudeManagedAgent that defines one, writes the definition to it again, lists the workspace's agents to find its
// own, and archives those it no longer needs; and it reads each agent that a ClaudeManagedAgent references. A call the
// workspace fails or refuses is a *WorkspaceError; Create and Update fail with another error, before any call, for a
// definition they cannot write as it is.
type Workspace interface {
	// List is every agent of the workspace that is not archived, the add-on's and others', with the tags each carries.
	List(ctx context.Context) ([]WorkspaceAgent, error)
	// Get reads agent id at its current version, archived or not. An agent the workspace does not hold is a
	// *WorkspaceError with the Status 404 and the Type not_found_error.
	Get(ctx context.Context, id string) (AgentDetail, error)
	// Create makes an agent of def, tagged with its Owner and Install.
	Create(ctx context.Context, def Definition) (WorkspaceAgent, error)
	// Update writes def to agent id, every field, whatever the agent holds, and resets the fields a Definition does
	// not have (skills, execution identity, multiagent) to the API's defaults, so that the definition wins over an
	// edit made elsewhere. An edit of the effort survives when def has no Effort: the API has no way to clear it.
	Update(ctx context.Context, id string, def Definition) (WorkspaceAgent, error)
	// Archive archives agent id, for good: it takes no update and no new session afterwards. An agent the workspace no
	// longer holds counts as archived.
	Archive(ctx context.Context, id string) error
}

// WorkspaceAgent is an agent of the workspace as the add-on reads it.
type WorkspaceAgent struct {
	// ID is the agent's ID, which a session names.
	ID string
	// Version is the agent's current version: 1 when it is created, one more each time a write changes it.
	Version int64
	// Owner and Install are the agent's kourier_owner and kourier_install metadata: empty on an agent the add-on did
	// not tag.
	Owner, Install string
	// Created is when the agent was created.
	Created time.Time
}

// AgentDetail is an agent of the workspace as Get reads it: beside what a WorkspaceAgent holds, what the operator's
// allowlist bounds of an agent that a ClaudeManagedAgent references. What the add-on cannot tell of it is said, and never
// left out, so that it can be refused.
type AgentDetail struct {
	WorkspaceAgent
	// Archived is whether the agent is archived, which is for good: it takes no new session.
	Archived bool
	// Model is the ID of the model the agent runs on; empty when the answer names none.
	Model string
	// MCPHosts are the hosts of the URLs of its MCP servers, with no port.
	MCPHosts []string
	// UnknownMCP is set when the add-on cannot tell the host of one of its MCP servers: it is not reached by URL, or its
	// URL is not an http or https one with a host, or the answer does not list the servers as the API documents.
	UnknownMCP bool
	// Multiagent is set unless the answer says that the agent has no multiagent setting: one of any kind, known to the
	// add-on or not, may let it call other agents.
	Multiagent bool
}

// The types of a Definition's tools.
const (
	// ToolTypeAgentToolset is the built-in toolset (bash, edit, read, write, glob, grep, web_fetch, web_search).
	ToolTypeAgentToolset = "agent_toolset_20260401"
	// ToolTypeMCPToolset is the tools of one of the definition's MCP servers.
	ToolTypeMCPToolset = "mcp_toolset"
)

// Definition is an agent as the add-on writes it to the workspace: a ClaudeManagedAgent's spec.agent, in the Agents
// API's structure, with the tags that make the agent the add-on's. A string or list left empty, and a pointer left nil,
// is absent: the write clears it, or leaves the API's default; an absent Model.Effort alone keeps the agent's.
type Definition struct {
	// Name is the agent's name, which the API requires: the caller sets it (a default included), and a write of a
	// Definition without one fails before any call.
	Name string
	// Description and System are the agent's description and system prompt.
	Description, System string
	// Model is the model the agent runs on.
	Model Model
	// MCPServers are the MCP servers the agent connects to, by URL; each is named by one mcp_toolset of Tools.
	MCPServers []MCPServer
	// Tools are the agent's toolsets: at most one ToolTypeAgentToolset, and one ToolTypeMCPToolset per MCP server.
	Tools []Tool
	// Owner is the agent's kourier_owner metadata: the ClaudeManagedAgent's "<namespace>/<name>/<uid>".
	Owner string
	// Install is the agent's kourier_install metadata: the UID of the ClaudeManagedAgent CRD of the add-on's cluster.
	Install string
}

// Model is the model an agent runs on, in the API's object form.
type Model struct {
	// ID is the model's ID, such as claude-sonnet-5-5.
	ID string
	// Effort is low, medium, high, xhigh or max; empty is the model's default.
	Effort string
	// Speed is standard or fast; empty is standard.
	Speed string
}

// MCPServer is an MCP server an agent connects to by URL, the only type the API has.
type MCPServer struct {
	// Name is the name its mcp_toolset names it by.
	Name string
	// URL is the server's https URL.
	URL string
}

// Tool is one toolset of an agent.
type Tool struct {
	// Type is ToolTypeAgentToolset or ToolTypeMCPToolset.
	Type string
	// MCPServerName is the MCP server an mcp_toolset's tools come from; empty for the agent toolset.
	MCPServerName string
	// DefaultConfig applies to every tool of the toolset that Configs does not name; nil is the API's default.
	DefaultConfig *ToolDefaults
	// Configs override DefaultConfig for the tools they name.
	Configs []ToolConfig
}

// ToolDefaults are a toolset's default configuration.
type ToolDefaults struct {
	// Enabled says whether the tools are on; nil is the API's default (on).
	Enabled *bool
	// PermissionPolicy is whether a tool call needs approval; nil is the API's default for the toolset.
	PermissionPolicy *PermissionPolicy
}

// ToolConfig is the configuration of one tool of a toolset.
type ToolConfig struct {
	// Name is the tool's name: one of the agent toolset's eight, or an MCP server's tool.
	Name string
	// Enabled says whether the tool is on; nil is the toolset's default.
	Enabled *bool
	// PermissionPolicy is whether a call of the tool needs approval; nil is the toolset's default.
	PermissionPolicy *PermissionPolicy
	// AllowedDomains and BlockedDomains bound the hosts of the agent toolset's web_fetch and web_search; at most one is
	// set, and only on those two tools.
	AllowedDomains, BlockedDomains []string
}

// PermissionPolicy is the API's permission policy object.
type PermissionPolicy struct {
	// Type is always_allow, always_ask or auto.
	Type string
}

// WorkspaceError is a failed call to the workspace. It never holds a value of the definition or of the API's answer
// but its status and error type.
type WorkspaceError struct {
	// Refused is set when the API answered with a 4xx other than 408, 409 and 429: the same call would be refused
	// again. Any other failure is worth retrying.
	Refused bool
	// Status is the HTTP status the API answered, or 0 when it did not answer.
	Status int
	// Type is the API's error type, such as invalid_request_error, when it matches ^[a-z_]{1,64}$; empty otherwise.
	Type string
	// Err is the cause when the API did not answer (Status 0), such as a network error or ctx's end; nil when it did,
	// so that the API's answer, which may quote the definition, is never kept.
	Err error
}

// Error implements error: the status and the type, or Err's text when the API did not answer.
func (e *WorkspaceError) Error() string {
	if e.Status == 0 {
		if e.Err != nil {
			return "the workspace call failed: " + e.Err.Error()
		}
		return "the workspace call failed"
	}
	what := "the workspace call failed"
	if e.Refused {
		what = "the workspace refused the call"
	}
	if e.Type == "" {
		return fmt.Sprintf("%s (HTTP %d)", what, e.Status)
	}
	return fmt.Sprintf("%s (HTTP %d, %s)", what, e.Status, e.Type)
}

// Unwrap is Err.
func (e *WorkspaceError) Unwrap() error { return e.Err }

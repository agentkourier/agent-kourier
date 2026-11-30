package adapter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
)

// The agent metadata keys the add-on sets on the agents it defines: kourierOwnerKey holds the ClaudeManagedAgent's
// "<namespace>/<name>/<uid>", and kourierInstallKey the UID of the cluster's ClaudeManagedAgent CRD.
const (
	kourierOwnerKey   = "kourier_owner"
	kourierInstallKey = "kourier_install"
)

// listPageSize is how many agents one page of the workspace's listing asks for: the most the API gives.
const listPageSize = 100

// errorTypePattern is an API error type SDKAgents keeps in a WorkspaceError; any other is dropped, as it may be text
// of the answer.
var errorTypePattern = regexp.MustCompile(`^[a-z_]{1,64}$`)

// SDKAgents is the agents.Workspace over the Anthropic Go SDK: the agents of the client's workspace. Create and Update
// send every field of the definition, every time, so that the workspace holds the definition and nothing else: an
// absent description or system prompt is sent as null, absent tools or MCP servers as an empty list, and an absent
// speed as standard. An absent effort is left out, which on an update keeps the agent's effort: the API has no way to
// clear it. Update sends no version, so it applies whatever the agent holds.
//
// A definition with no Owner or Install, or with a tool, tool config or permission policy the API does not have,
// fails before any call with an error that is not a *agents.WorkspaceError.
type SDKAgents struct {
	Client anthropic.Client
}

var _ agents.Workspace = (*SDKAgents)(nil)

// List implements agents.Workspace: it pages through the agents the workspace lists, which leaves the archived out.
func (s *SDKAgents) List(ctx context.Context) ([]agents.WorkspaceAgent, error) {
	pager := s.Client.Beta.Agents.ListAutoPaging(ctx, anthropic.BetaAgentListParams{Limit: anthropic.Int(listPageSize)})
	var out []agents.WorkspaceAgent
	for pager.Next() {
		if agent := pager.Current(); agent.ArchivedAt.IsZero() {
			out = append(out, workspaceAgent(&agent))
		}
	}
	if err := pager.Err(); err != nil {
		return nil, workspaceError(err)
	}
	return out, nil
}

// Create implements agents.Workspace.
func (s *SDKAgents) Create(ctx context.Context, def agents.Definition) (agents.WorkspaceAgent, error) {
	tools, err := writable(def)
	if err != nil {
		return agents.WorkspaceAgent{}, err
	}
	params := anthropic.BetaAgentNewParams{
		Name:        def.Name,
		Description: text(def.Description),
		Model:       model(def.Model),
		System:      text(def.System),
		MCPServers:  mcpServers(def.MCPServers),
		Tools:       make([]anthropic.BetaAgentNewParamsToolUnion, 0, len(tools)),
		Metadata:    tags(def),
	}
	for _, t := range tools {
		params.Tools = append(params.Tools, anthropic.BetaAgentNewParamsToolUnion{OfAgentToolset20260401: t.agent, OfMCPToolset: t.mcp})
	}
	agent, err := s.Client.Beta.Agents.New(ctx, params)
	if err != nil {
		return agents.WorkspaceAgent{}, workspaceError(err)
	}
	return workspaceAgent(agent), nil
}

// Update implements agents.Workspace.
func (s *SDKAgents) Update(ctx context.Context, id string, def agents.Definition) (agents.WorkspaceAgent, error) {
	tools, err := writable(def)
	if err != nil {
		return agents.WorkspaceAgent{}, err
	}
	params := anthropic.BetaAgentUpdateParams{
		Name:        anthropic.String(def.Name),
		Description: text(def.Description),
		Model:       model(def.Model),
		System:      text(def.System),
		MCPServers:  mcpServers(def.MCPServers),
		Tools:       make([]anthropic.BetaAgentUpdateParamsToolUnion, 0, len(tools)),
		Metadata:    tags(def),
	}
	for _, t := range tools {
		params.Tools = append(params.Tools, anthropic.BetaAgentUpdateParamsToolUnion{OfAgentToolset20260401: t.agent, OfMCPToolset: t.mcp})
	}
	agent, err := s.Client.Beta.Agents.Update(ctx, id, params)
	if err != nil {
		return agents.WorkspaceAgent{}, workspaceError(err)
	}
	return workspaceAgent(agent), nil
}

// Archive implements agents.Workspace. An agent that no longer exists counts as archived.
func (s *SDKAgents) Archive(ctx context.Context, id string) error {
	_, err := s.Client.Beta.Agents.Archive(ctx, id, anthropic.BetaAgentArchiveParams{})
	if apiErr := (*anthropic.Error)(nil); errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return workspaceError(err)
	}
	return nil
}

// workspaceAgent is what the add-on reads of agent.
func workspaceAgent(agent *anthropic.BetaManagedAgentsAgent) agents.WorkspaceAgent {
	return agents.WorkspaceAgent{ID: agent.ID, Version: agent.Version, Owner: agent.Metadata[kourierOwnerKey],
		Install: agent.Metadata[kourierInstallKey], Created: agent.CreatedAt}
}

// workspaceError classes err, an SDK call's: refused for a 4xx but 408, 409 and 429, and with the API's error type
// only when it matches errorTypePattern. An answer's text is never kept; err itself only when the API did not answer.
func workspaceError(err error) *agents.WorkspaceError {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) {
		return &agents.WorkspaceError{Err: err}
	}
	status := apiErr.StatusCode
	out := &agents.WorkspaceError{Status: status,
		Refused: status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusConflict &&
			status != http.StatusTooManyRequests}
	if kind := string(apiErr.Type()); errorTypePattern.MatchString(kind) {
		out.Type = kind
	}
	return out
}

// tags is the metadata that makes an agent def's.
func tags(def agents.Definition) map[string]string {
	return map[string]string{kourierOwnerKey: def.Owner, kourierInstallKey: def.Install}
}

// text is s, or null when it is empty, which clears the field.
func text(s string) param.Opt[string] {
	if s == "" {
		return param.Null[string]()
	}
	return anthropic.String(s)
}

// model is m in the API's object form; an empty speed is standard, and an empty effort is left out.
func model(m agents.Model) anthropic.BetaManagedAgentsModelConfigParams {
	out := anthropic.BetaManagedAgentsModelConfigParams{
		ID:    anthropic.BetaManagedAgentsModel(m.ID),
		Speed: anthropic.BetaManagedAgentsModelConfigParamsSpeed(cmp.Or(m.Speed, string(anthropic.BetaManagedAgentsModelConfigParamsSpeedStandard))),
	}
	if m.Effort != "" {
		out.Effort.OfBetaManagedAgentsModelConfigsEffortBetaManagedAgentsEffortLevel = anthropic.String(m.Effort)
	}
	return out
}

// mcpServers are servers in the API's form, never nil, so that none clears the agent's.
func mcpServers(servers []agents.MCPServer) []anthropic.BetaManagedAgentsURLMCPServerParams {
	out := make([]anthropic.BetaManagedAgentsURLMCPServerParams, 0, len(servers))
	for _, srv := range servers {
		out = append(out, anthropic.BetaManagedAgentsURLMCPServerParams{Name: srv.Name, URL: srv.URL})
	}
	return out
}

// toolset is one of a definition's tools in the API's form: the agent toolset or an MCP toolset, whichever is set.
type toolset struct {
	agent *anthropic.BetaManagedAgentsAgentToolset20260401Params
	mcp   *anthropic.BetaManagedAgentsMCPToolsetParams
}

// writable is def's tools in the API's form, or an error if def cannot be written as it is: it lacks a tag, without
// which the add-on would never find the agent again, or it names a tool type, a tool or a permission policy the API
// does not have, or domains on a tool other than web_fetch and web_search.
func writable(def agents.Definition) ([]toolset, error) {
	if def.Owner == "" || def.Install == "" {
		return nil, errors.New("an agent definition needs its owner and install tags")
	}
	out := make([]toolset, 0, len(def.Tools))
	for i, tool := range def.Tools {
		var t toolset
		var err error
		switch tool.Type {
		case agents.ToolTypeAgentToolset:
			t.agent, err = agentToolset(tool)
		case agents.ToolTypeMCPToolset:
			t.mcp, err = mcpToolset(tool)
		default:
			err = fmt.Errorf("type %q is not a toolset the add-on writes", tool.Type)
		}
		if err != nil {
			return nil, fmt.Errorf("tools[%d]: %w", i, err)
		}
		out = append(out, t)
	}
	return out, nil
}

// agentToolset is tool, the built-in toolset, in the API's form.
func agentToolset(tool agents.Tool) (*anthropic.BetaManagedAgentsAgentToolset20260401Params, error) {
	out := &anthropic.BetaManagedAgentsAgentToolset20260401Params{}
	if d := tool.DefaultConfig; d != nil {
		out.DefaultConfig.Enabled = enabled(d.Enabled)
		p := &out.DefaultConfig.PermissionPolicy
		var err error
		if p.OfAlwaysAllow, p.OfAlwaysAsk, p.OfAuto, err = policy(d.PermissionPolicy); err != nil {
			return nil, fmt.Errorf("defaultConfig: %w", err)
		}
	}
	for i, c := range tool.Configs {
		config, err := agentToolConfig(c)
		if err != nil {
			return nil, fmt.Errorf("configs[%d]: %w", i, err)
		}
		out.Configs = append(out.Configs, config)
	}
	return out, nil
}

// agentToolConfig is c, the configuration of a built-in tool, in the API's form: a variant per tool.
func agentToolConfig(c agents.ToolConfig) (anthropic.BetaManagedAgentsAgentToolConfigParamsUnion, error) {
	var out anthropic.BetaManagedAgentsAgentToolConfigParamsUnion
	allow, ask, auto, err := policy(c.PermissionPolicy)
	if err != nil {
		return out, err
	}
	on := enabled(c.Enabled)
	if (c.AllowedDomains != nil || c.BlockedDomains != nil) && c.Name != "web_fetch" && c.Name != "web_search" {
		return out, fmt.Errorf("tool %q takes no domains", c.Name)
	}
	switch c.Name {
	case "bash":
		v := &anthropic.BetaManagedAgentsBashToolConfigParams{Enabled: on}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfBash = v
	case "edit":
		v := &anthropic.BetaManagedAgentsEditToolConfigParams{Enabled: on}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfEdit = v
	case "read":
		v := &anthropic.BetaManagedAgentsReadToolConfigParams{Enabled: on}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfRead = v
	case "write":
		v := &anthropic.BetaManagedAgentsWriteToolConfigParams{Enabled: on}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfWrite = v
	case "glob":
		v := &anthropic.BetaManagedAgentsGlobToolConfigParams{Enabled: on}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfGlob = v
	case "grep":
		v := &anthropic.BetaManagedAgentsGrepToolConfigParams{Enabled: on}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfGrep = v
	case "web_fetch":
		v := &anthropic.BetaManagedAgentsWebFetchToolConfigParams{Enabled: on, AllowedDomains: c.AllowedDomains,
			BlockedDomains: c.BlockedDomains}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfWebFetch = v
	case "web_search":
		v := &anthropic.BetaManagedAgentsWebSearchToolConfigParams{Enabled: on, AllowedDomains: c.AllowedDomains,
			BlockedDomains: c.BlockedDomains}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfWebSearch = v
	default:
		return out, fmt.Errorf("%q is not a tool of the agent toolset", c.Name)
	}
	return out, nil
}

// mcpToolset is tool, an MCP server's toolset, in the API's form.
func mcpToolset(tool agents.Tool) (*anthropic.BetaManagedAgentsMCPToolsetParams, error) {
	out := &anthropic.BetaManagedAgentsMCPToolsetParams{MCPServerName: tool.MCPServerName}
	if d := tool.DefaultConfig; d != nil {
		out.DefaultConfig.Enabled = enabled(d.Enabled)
		p := &out.DefaultConfig.PermissionPolicy
		var err error
		if p.OfAlwaysAllow, p.OfAlwaysAsk, p.OfAuto, err = policy(d.PermissionPolicy); err != nil {
			return nil, fmt.Errorf("defaultConfig: %w", err)
		}
	}
	for i, c := range tool.Configs {
		if c.AllowedDomains != nil || c.BlockedDomains != nil {
			return nil, fmt.Errorf("configs[%d]: an MCP tool takes no domains", i)
		}
		config := anthropic.BetaManagedAgentsMCPToolConfigParams{Name: c.Name, Enabled: enabled(c.Enabled)}
		p := &config.PermissionPolicy
		var err error
		if p.OfAlwaysAllow, p.OfAlwaysAsk, p.OfAuto, err = policy(c.PermissionPolicy); err != nil {
			return nil, fmt.Errorf("configs[%d]: %w", i, err)
		}
		out.Configs = append(out.Configs, config)
	}
	return out, nil
}

// enabled is b as the API's optional flag: left out when nil.
func enabled(b *bool) param.Opt[bool] {
	if b == nil {
		return param.Opt[bool]{}
	}
	return anthropic.Bool(*b)
}

// policy is p as the variants of the API's permission policy unions, of which every toolset and tool config has its
// own type with the same three fields: at most one is set, none when p is nil.
func policy(p *agents.PermissionPolicy) (*anthropic.BetaManagedAgentsAlwaysAllowPolicyParam,
	*anthropic.BetaManagedAgentsAlwaysAskPolicyParam, *anthropic.BetaManagedAgentsAutoPolicyParam, error,
) {
	if p == nil {
		return nil, nil, nil, nil
	}
	switch p.Type {
	case "always_allow":
		return &anthropic.BetaManagedAgentsAlwaysAllowPolicyParam{}, nil, nil, nil
	case "always_ask":
		return nil, &anthropic.BetaManagedAgentsAlwaysAskPolicyParam{}, nil, nil
	case "auto":
		return nil, nil, &anthropic.BetaManagedAgentsAutoPolicyParam{}, nil
	}
	return nil, nil, nil, fmt.Errorf("permission policy %q is not one the API has", p.Type)
}

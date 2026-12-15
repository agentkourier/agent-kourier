package adapter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/respjson"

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
// write every field of the definition, every time, and reset the fields the definition does not have, so that the
// resource wins over an edit made elsewhere:
//   - absent tools and MCP servers are sent as empty lists, which clears them;
//   - an absent description or system prompt is left out on a create and sent as null on an update, which clears it;
//   - an absent speed is sent as standard, the API's default;
//   - skills are sent as an empty list, which clears them (SDK v2.15.0 betaagent.go:6791);
//   - the execution identity is sent as service_account, which the API documents as storing its default
//     (betaagent.go:6522-6523 for a create, :6797-6798 for an update);
//   - on an update, multiagent is sent as null, which the API documents as clearing it (betaagent.go:6805-6806); a
//     create leaves it out, so the agent has none.
//
// One field survives an edit made elsewhere: an absent effort is left out, and on an update that keeps the agent's
// effort, as the API documents no way to clear it (betaagent.go:3366-3368). Update sends no version, so it applies
// whatever the agent holds.
//
// A definition with no Name, Owner or Install, or with a tool, tool config or permission policy the API does not have,
// fails before any call with an error that is not a *agents.WorkspaceError and that names positions, never values.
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

// Get implements agents.Workspace. An answer that is not agent id's is a failed call, and says nothing of the agent.
func (s *SDKAgents) Get(ctx context.Context, id string) (agents.AgentDetail, error) {
	agent, err := s.Client.Beta.Agents.Get(ctx, id, anthropic.BetaAgentGetParams{})
	if err != nil {
		return agents.AgentDetail{}, workspaceError(err)
	}
	if agent.ID != id {
		return agents.AgentDetail{}, &agents.WorkspaceError{Err: errors.New("the answer is not the agent asked for")}
	}
	return agentDetail(agent), nil
}

// Create implements agents.Workspace.
func (s *SDKAgents) Create(ctx context.Context, def agents.Definition) (agents.WorkspaceAgent, error) {
	tools, err := writable(def)
	if err != nil {
		return agents.WorkspaceAgent{}, err
	}
	params := anthropic.BetaAgentNewParams{
		Name:              def.Name,
		Model:             model(def.Model),
		MCPServers:        mcpServers(def.MCPServers),
		Tools:             make([]anthropic.BetaAgentNewParamsToolUnion, 0, len(tools)),
		Skills:            []anthropic.BetaManagedAgentsSkillParamsUnion{},
		ExecutionIdentity: defaultIdentity(),
		Metadata:          tags(def),
	}
	if def.Description != "" {
		params.Description = anthropic.String(def.Description)
	}
	if def.System != "" {
		params.System = anthropic.String(def.System)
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
		Name:              anthropic.String(def.Name),
		Description:       clearable(def.Description),
		Model:             model(def.Model),
		System:            clearable(def.System),
		MCPServers:        mcpServers(def.MCPServers),
		Tools:             make([]anthropic.BetaAgentUpdateParamsToolUnion, 0, len(tools)),
		Skills:            []anthropic.BetaManagedAgentsSkillParamsUnion{},
		ExecutionIdentity: defaultIdentity(),
		Metadata:          tags(def),
	}
	for _, t := range tools {
		params.Tools = append(params.Tools, anthropic.BetaAgentUpdateParamsToolUnion{OfAgentToolset20260401: t.agent, OfMCPToolset: t.mcp})
	}
	// The multiagent union has no null variant, so the null that clears it is set in the body.
	agent, err := s.Client.Beta.Agents.Update(ctx, id, params, option.WithJSONSet("multiagent", nil))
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

// agentDetail is what the add-on checks of agent. The API documents mcp_servers as always there and multiagent as null for
// an agent that works alone, so any other answer is one the add-on cannot interpret, and counts as the most it may mean.
func agentDetail(agent *anthropic.BetaManagedAgentsAgent) agents.AgentDetail {
	out := agents.AgentDetail{WorkspaceAgent: workspaceAgent(agent), Archived: agent.JSON.ArchivedAt.Valid(), Model: string(agent.Model.ID),
		UnknownMCP: !agent.JSON.MCPServers.Valid() && agent.JSON.MCPServers.Raw() != respjson.Null,
		Multiagent: agent.JSON.Multiagent.Raw() != respjson.Null}
	for _, srv := range agent.MCPServers {
		host := ""
		if u, err := url.Parse(srv.URL); err == nil && (u.Scheme == "https" || u.Scheme == "http") && srv.Type == srv.Type.Default() {
			host = u.Hostname()
		}
		if host == "" {
			out.UnknownMCP = true
			continue
		}
		out.MCPHosts = append(out.MCPHosts, host)
	}
	return out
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

// defaultIdentity is the execution identity the API stores by default: the service account.
func defaultIdentity() anthropic.BetaManagedAgentsExecutionIdentityParamsUnion {
	return anthropic.BetaManagedAgentsExecutionIdentityParamsUnion{
		OfServiceAccount: &anthropic.BetaManagedAgentsServiceAccountExecutionIdentityParams{}}
}

// clearable is s, or null when it is empty, which clears the field on an update.
func clearable(s string) param.Opt[string] {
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
		out.Effort.OfBetaManagedAgentsModelConfigEffortBetaManagedAgentsEffortLevel = anthropic.String(m.Effort)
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

// writable is def's tools in the API's form, or an error if def cannot be written as it is: it has no name, or lacks
// a tag, without which the add-on would never find the agent again, or it names a tool type, a tool or a permission
// policy the API does not have, or domains on a tool other than web_fetch and web_search. The error names the field's
// position, never a value of the definition.
func writable(def agents.Definition) ([]toolset, error) {
	if def.Name == "" {
		return nil, errors.New("an agent definition needs a name")
	}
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
			err = errors.New("type: a toolset type the add-on does not write")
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
	if (len(c.AllowedDomains) > 0 || len(c.BlockedDomains) > 0) && c.Name != "web_fetch" && c.Name != "web_search" {
		return out, errors.New("domains on a tool that takes none")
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
		v := &anthropic.BetaManagedAgentsWebFetchToolConfigParams{Enabled: on, AllowedDomains: domains(c.AllowedDomains),
			BlockedDomains: domains(c.BlockedDomains)}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfWebFetch = v
	case "web_search":
		v := &anthropic.BetaManagedAgentsWebSearchToolConfigParams{Enabled: on, AllowedDomains: domains(c.AllowedDomains),
			BlockedDomains: domains(c.BlockedDomains)}
		v.PermissionPolicy.OfAlwaysAllow, v.PermissionPolicy.OfAlwaysAsk, v.PermissionPolicy.OfAuto = allow, ask, auto
		out.OfWebSearch = v
	default:
		return out, errors.New("name: not a tool of the agent toolset")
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
		if len(c.AllowedDomains) > 0 || len(c.BlockedDomains) > 0 {
			return nil, fmt.Errorf("configs[%d]: domains on an MCP tool, which takes none", i)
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

// domains is list, or nil when it is empty: the API refuses an empty list, and nil leaves the field out.
func domains(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	return list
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
	return nil, nil, nil, errors.New("permissionPolicy: a type the API does not have")
}

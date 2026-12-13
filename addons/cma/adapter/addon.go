package adapter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"k8s.io/client-go/dynamic"

	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/config"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/auth"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
	"github.com/agentkourier/agent-kourier/addons/kit/settings"
	"github.com/agentkourier/agent-kourier/addons/kit/telemetry"
)

// API is what the adapter calls outside itself.
type API struct {
	// NewBackend builds the Managed Agents API for an agent: the workspace's sessions, and the creator of the agent's
	// sessions, of agentID in environmentID with vaultIDs. The adapter calls it at start for the workspace's sessions
	// (with the single agent's IDs, or none without it), and for each ClaudeManagedAgent it serves, at each change of
	// its IDs or vaults. Required.
	NewBackend func(agentID, environmentID string, vaultIDs []string) Backend
	// Kubernetes is the client with which the adapter reads ClaudeManagedAgents and the objects they reference, and writes
	// the status of the first. The adapter calls it once, at start, when CMA_ALLOWLIST_FILE is set; it is required then.
	Kubernetes func() (dynamic.Interface, error)
	// NewWorkspace builds the Managed Agents workspace's agents, which the leader makes, writes and archives for the
	// ClaudeManagedAgents that define their agent (spec.agent). The adapter calls it once, at start, when
	// CMA_ALLOWLIST_FILE is set; it is required then.
	NewWorkspace func() agents.Workspace
	// Timings are the waits of the ClaudeManagedAgents' informer, restore and status writer; a zero field is its
	// default. A test's are shorter.
	Timings agents.Timings
}

// card is what the adapter's card says, and what each ClaudeManagedAgent's says beside its name.
var card = runtime.Card{Name: "claude-managed-agent", Description: "A Claude Managed Agents agent served over A2A",
	Extensions: []a2a.AgentExtension{{URI: HITLExtension, Description: "Tool approvals as structured pauses"}}}

// Addon is the adapter, version version, as the kit's runtime runs it: named cma (metrics agentkourier_cma_*, spans
// agentkourier.cma.*, its process "adapter"), with its own settings (package config), the token check alone, its store
// on SQLite or Postgres, and a backend, the Executor, whose calls to the Managed Agents API api builds, timed and traced
// (Observe). The executor serves the single agent (owner auth.Caller) at /a2a when the settings name it, and, when
// CMA_ALLOWLIST_FILE is set, each ClaudeManagedAgent of the cluster that the allowlist allows (package agents) at
// /a2a/agents/<namespace>/<name>, each turn of every agent on the Managed Agents API api builds for that agent.
//
// The caller check of /a2a is the single agent's, so the adapter starts with none when the settings name no single
// agent: the caller sets CallerCheckOptional then, which only the environment can tell before the settings are read.
func Addon(version string, api API) runtime.Addon[*store.Store] {
	return runtime.Addon[*store.Store]{
		Name: "cma", Noun: "adapter", Version: version,
		Telemetry: TelemetrySpec(),
		Settings:  config.Vars(),
		Card:      card,
		Open: func(ctx context.Context, cfg settings.Config, opts runtime.StoreOptions) (*store.Store, error) {
			o := store.Options{Log: opts.Log, OnDeposed: opts.OnDeposed}
			if cfg.Store == settings.StorePostgres {
				return store.OpenPostgres(ctx, cfg.PostgresDSN, o)
			}
			return store.OpenSQLite(ctx, cfg.SQLitePath, o)
		},
		Build: func(ctx context.Context, env runtime.Env[*store.Store]) (runtime.Backend, error) {
			return build(ctx, env, api)
		},
	}
}

// build is Addon's Build.
func build(ctx context.Context, env runtime.Env[*store.Store], api API) (runtime.Backend, error) {
	if api.NewBackend == nil {
		return nil, errors.New("the adapter has no Managed Agents API")
	}
	cfg := config.From(env.Config, env.Settings)
	publicBase, err := checkCallers(cfg)
	if err != nil {
		return nil, err
	}
	cfg.WarnDeprecated(env.Log)
	sessions := Observe(api.NewBackend(cfg.AgentID, cfg.EnvironmentID, cfg.VaultIDs), env.Telemetry)
	// Build's context is the one runtime.Run was given: runtime.Command's, which SIGINT and SIGTERM cancel. A stop
	// because the server failed does not cancel it (Executor.stopping).
	exec := &Executor{Sessions: sessions, Store: env.Store, MaxRunningTurns: cfg.MaxRunningTurnsPerAgent,
		IdleTTL: cfg.SessionIdleTTL, ToolResultTimeout: cfg.ToolResultTimeout, Log: env.Log, stopping: ctx.Err}
	attrs := []any{"tool_result_timeout", cfg.ToolResultTimeout, "max_running_turns_per_agent", cfg.MaxRunningTurnsPerAgent}
	if cfg.Legacy() {
		exec.ServeOwner(auth.Caller, Agent{AgentID: cfg.AgentID, EnvironmentID: cfg.EnvironmentID, Creator: sessions})
		attrs = append(attrs, "agent", cfg.AgentID, "environment", cfg.EnvironmentID)
	}
	b := &addonBackend{Executor: exec}
	var states func() map[string]int
	if cfg.Allowlist != nil {
		if b.agents, err = startAgents(ctx, env, cfg, api, exec, publicBase); err != nil {
			return nil, err
		}
		states = b.agents.States
		attrs = append(attrs, "max_agents", cfg.MaxAgents)
	}
	b.attrs = attrs
	if exec.Metrics, err = NewMetrics(env.Telemetry, exec, states); err != nil {
		b.closeAgents()
		return nil, fmt.Errorf("metrics: %w", err)
	}
	return b, nil
}

// checkCallers refuses settings whose callers cannot be told apart, and returns the public base of the
// ClaudeManagedAgents' URLs: PUBLIC_URL without its /a2a, when CMA_ALLOWLIST_FILE is set. AUTH_TOKEN_FILE checks the
// callers of the single agent alone, so it is refused without one: its tokens would open nothing, and a token meant
// for a ClaudeManagedAgent belongs in that agent's digests. Each ClaudeManagedAgent is at
// PUBLIC_URL's base plus /a2a/agents/<namespace>/<name>, so PUBLIC_URL must end in /a2a.
func checkCallers(cfg config.Config) (string, error) {
	if !cfg.Legacy() && cfg.AuthTokenFile != "" {
		return "", errors.New("AUTH_TOKEN_FILE is set without CMA_AGENT_ID and CMA_ENVIRONMENT_ID: its tokens check the callers of the single agent, " +
			"and each ClaudeManagedAgent checks its own callers against its spec.callerTokenDigests; unset AUTH_TOKEN_FILE")
	}
	if cfg.Allowlist == nil {
		return "", nil
	}
	base, ok := strings.CutSuffix(cfg.PublicURL, runtime.A2APath)
	if !ok {
		return "", fmt.Errorf("PUBLIC_URL %q does not end in %s: each ClaudeManagedAgent's URL is PUBLIC_URL's base followed by %s<namespace>/<name>",
			cfg.PublicURL, runtime.A2APath, runtime.AgentsPath)
	}
	return base, nil
}

// startAgents starts the serving of the ClaudeManagedAgents: their informer, after a probe of the API server that
// fails when the CRD is not installed or the add-on may not read them (agents.ErrCRDsAbsent, agents.ErrAccessDenied).
// The workspace's agents, which the leader writes for the ClaudeManagedAgents that define theirs, are timed and traced
// (ObserveWorkspace), and their writes and the agents of other installs are counted (Metrics.AgentWrite,
// Metrics.ForeignAgents). The claims of the IDs that their references resolve to are in the adapter's store.
func startAgents(ctx context.Context, env runtime.Env[*store.Store], cfg config.Config, api API, exec *Executor, publicBase string) (*agents.Manager, error) {
	if api.Kubernetes == nil {
		return nil, errors.New("CMA_ALLOWLIST_FILE is set, and the adapter has no Kubernetes client to read ClaudeManagedAgents with")
	}
	if api.NewWorkspace == nil {
		return nil, errors.New("CMA_ALLOWLIST_FILE is set, and the adapter has no client of the workspace's agents")
	}
	client, err := api.Kubernetes()
	if err != nil {
		return nil, fmt.Errorf("CMA_ALLOWLIST_FILE is set, and the Kubernetes client cannot be made: %w", err)
	}
	m, err := agents.New(agents.Options{Client: client, Allowlist: cfg.Allowlist, Claims: env.Store, Legacy: cfg.Legacy(),
		LegacyAgent: cfg.AgentID, MaxAgents: cfg.MaxAgents, PublicBase: publicBase, Card: card, Owners: managedOwners{exec: exec, api: api, tel: env.Telemetry}, OwnerOf: owner,
		Workspace: ObserveWorkspace(api.NewWorkspace(), env.Telemetry),
		Refused:   func(owner string, reason auth.Reason) { exec.Metrics.AuthRefused(owner, reason) },
		Wrote:     func(op, outcome string) { exec.Metrics.AgentWrite(op, outcome) },
		Foreign:   func(n int) { exec.Metrics.ForeignAgents(n) },
		Log:       env.Log, Timings: api.Timings})
	if err != nil {
		return nil, err
	}
	if err := m.Start(ctx); err != nil {
		m.Close()
		return nil, fmt.Errorf("ClaudeManagedAgents: %w", err)
	}
	return m, nil
}

// managedOwners serves the ClaudeManagedAgents on the executor, each as its owner (ManagedOwner), on the Managed Agents
// API built for its IDs and vaults.
type managedOwners struct {
	exec *Executor
	api  API
	tel  *telemetry.Telemetry
}

var _ agents.Owners = managedOwners{}

// owner is a's owner: its namespace, name and uid.
func owner(a agents.Agent) string { return ManagedOwner(a.Namespace, a.Name, string(a.UID)) }

// agent is a's agent, on a creator of its sessions, with its turn limits.
func (o managedOwners) agent(a agents.Agent) Agent {
	return Agent{AgentID: a.AgentID, EnvironmentID: a.EnvironmentID,
		Creator: Observe(o.api.NewBackend(a.AgentID, a.EnvironmentID, a.VaultIDs), o.tel), Limits: a.Limits}
}

func (o managedOwners) Serve(a agents.Agent) { o.exec.ServeOwner(owner(a), o.agent(a)) }

func (o managedOwners) Restore(ctx context.Context) error { return o.exec.Restore(ctx) }

func (o managedOwners) RestoreAgents(ctx context.Context, legacy bool, as ...agents.Agent) error {
	owners := make([]string, 0, len(as)+1)
	if legacy {
		owners = append(owners, auth.Caller)
	}
	for _, a := range as {
		owners = append(owners, owner(a))
	}
	return o.exec.RestoreOwners(ctx, owners...)
}

// Remove removes a's owner, and then forgets its series by agent, once its removal's archives are counted.
func (o managedOwners) Remove(ctx context.Context, a agents.Agent) error {
	err := o.exec.RemoveOwner(ctx, owner(a))
	o.exec.Metrics.ForgetAgent(owner(a))
	return err
}

func (o managedOwners) Retire(ctx context.Context, a agents.Agent) error {
	return o.exec.RetireOwner(ctx, owner(a), o.agent(a))
}

func (o managedOwners) Purge(ctx context.Context, a agents.Agent) error {
	return o.exec.PurgeOwner(ctx, owner(a))
}

// addonBackend is the executor as the runtime runs it, with the ClaudeManagedAgents it serves when
// CMA_ALLOWLIST_FILE is set, and what its "adapter listening" line reports. The executor's hooks are promoted.
type addonBackend struct {
	*Executor
	agents *agents.Manager // nil without CMA_ALLOWLIST_FILE
	attrs  []any
}

var (
	_ runtime.Restorer         = (*addonBackend)(nil)
	_ runtime.Interrupter      = (*addonBackend)(nil)
	_ runtime.MessageValidator = (*addonBackend)(nil)
	_ runtime.MessageAdmission = (*addonBackend)(nil)
	_ runtime.ContextReleaser  = (*addonBackend)(nil)
	_ runtime.TurnClassifier   = (*addonBackend)(nil)
	_ runtime.Describer        = (*addonBackend)(nil)
	_ runtime.AgentEndpoints   = (*addonBackend)(nil)
	_ runtime.LeaderWorker     = (*addonBackend)(nil)

	_ a2asrv.AgentExecutionCleaner = (*addonBackend)(nil)
)

// Restore is the takeover's: the ClaudeManagedAgents' (agents.Manager.Restore), which serves and restores them with
// the single agent, or the executor's alone.
func (b *addonBackend) Restore(ctx context.Context) error {
	if b.agents != nil {
		return b.agents.Restore(ctx)
	}
	return b.Executor.Restore(ctx)
}

// MountAgents mounts the ClaudeManagedAgents' dispatcher at runtime.AgentsPath, when CMA_ALLOWLIST_FILE is set.
func (b *addonBackend) MountAgents(mount func(prefix string, h http.Handler), build func(runtime.EndpointSpec) (*runtime.AgentEndpoint, error)) {
	if b.agents != nil {
		b.agents.Mount(mount, build)
	}
}

// RunLeader writes the ClaudeManagedAgents' status while this replica leads.
func (b *addonBackend) RunLeader(ctx context.Context) {
	if b.agents != nil {
		b.agents.RunLeader(ctx)
	}
}

// Close stops the ClaudeManagedAgents' informers and loop.
func (b *addonBackend) Close() error {
	b.closeAgents()
	return nil
}

func (b *addonBackend) closeAgents() {
	if b.agents != nil {
		b.agents.Close()
	}
}

// LogAttrs are the single agent's agent and environment, the tool result timeout, the bound of each agent's running
// turns, and the most agents served when CMA_ALLOWLIST_FILE is set.
func (b *addonBackend) LogAttrs() []any { return b.attrs }

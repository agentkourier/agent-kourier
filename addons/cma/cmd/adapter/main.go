// Command adapter serves Claude Managed Agents agents as A2A agents, on the kit's runtime (package runtime, which owns
// the command's flag, exit codes, settings, caller check, store, leader election and stop): the single agent of
// CMA_AGENT_ID and CMA_ENVIRONMENT_ID (deprecated) at /a2a, and, with CMA_ALLOWLIST_FILE, each ClaudeManagedAgent of the
// cluster that the allowlist allows at /a2a/agents/<namespace>/<name> (package agents), the agent each defines
// (spec.agent) made and kept in the workspace by the leader.
//
// It is configured through its environment (the kit's package settings holds the variables every add-on shares, package
// config the adapter's own, and package telemetry the OTEL_* ones) and reads credentials as the Anthropic Go SDK does
// (ANTHROPIC_API_KEY, or the active `ant auth login` profile), and the Kubernetes API's as a pod does (its
// ServiceAccount's token). A setting it cannot use stops it at start, with an error that names the variable. It takes
// one flag, --version.
//
// With SQLite it is the only replica and leads at once. With Postgres its replicas elect a leader through the store
// (package cluster). The leader restores each A2A context's session from the store and reconciles it with its agent's
// unarchived sessions in CMA, fails the tasks a restart or a takeover cut off, starts the store's upkeep, and only then
// serves A2A requests; a standby forwards them to it. Requests to /a2a and its card must carry one of the tokens in
// AUTH_TOKEN_FILE, and those to a ClaudeManagedAgent a token whose digest its spec lists; /healthz, /readyz and
// /metrics are open. A replica that loses the lease exits with cluster.ExitLeadershipLost (5).
package main

import (
	"os"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/agentkourier/agent-kourier/addons/cma/adapter"
	"github.com/agentkourier/agent-kourier/addons/cma/agents"
	"github.com/agentkourier/agent-kourier/addons/cma/store"
	"github.com/agentkourier/agent-kourier/addons/kit/runtime"
)

// version is set at build time: -ldflags "-X main.version=<value>".
var version = "dev"

func main() {
	runtime.Main(addon(os.Getenv, adapter.API{NewBackend: newBackend, Kubernetes: inCluster, NewWorkspace: newWorkspace}))
}

// addon is the adapter at version, over api, for the environment getenv reads. The caller check of /a2a is the single
// agent's: without CMA_AGENT_ID and CMA_ENVIRONMENT_ID the adapter starts with none, and /a2a answers 404.
func addon(getenv func(string) string, api adapter.API) runtime.Addon[*store.Store] {
	a := adapter.Addon(version, api)
	a.CallerCheckOptional = getenv("CMA_AGENT_ID") == "" && getenv("CMA_ENVIRONMENT_ID") == ""
	return a
}

// newBackend is the Managed Agents API over the Anthropic Go SDK, which reads its own credentials and
// ANTHROPIC_BASE_URL, for an agent in an environment with vaults.
func newBackend(agentID, environmentID string, vaultIDs []string) adapter.Backend {
	return &adapter.SDK{Client: anthropic.NewClient(), AgentID: agentID, EnvironmentID: environmentID, VaultIDs: vaultIDs}
}

// newWorkspace is the Managed Agents workspace's agents over the Anthropic Go SDK, as newBackend reaches the API, for
// the ClaudeManagedAgents that define their agent.
func newWorkspace() agents.Workspace { return &adapter.SDKAgents{Client: anthropic.NewClient()} }

// inCluster is the Kubernetes client of the adapter's ServiceAccount, from the token and the API server address the
// kubelet mounts.
func inCluster() (dynamic.Interface, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, err
	}
	return dynamic.NewForConfig(cfg)
}

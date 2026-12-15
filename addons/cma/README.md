# Claude Managed Agents add-on

Agent Kourier talks to agents over A2A. Claude Managed Agents (CMA) has no A2A endpoint: it runs the agent loop and
exposes sessions through the Anthropic API. This add-on is an A2A server in front of CMA agents, so a Binding drives
them with the existing `a2a` dialect and no change to Agent Kourier. It is a Go module of its own, released with Agent
Kourier as the image `ghcr.io/agentkourier/agent-kourier-cma`, and the chart runs it with `addons.cma`.

It serves two kinds of agent:

- **Managed agents** (`addons.cma.managedAgents.enabled`). A team declares each agent as a `ClaudeManagedAgent`
  (`cma.agentkourier.dev/v1alpha1`) in its own namespace: the CMA agent and environment, its vaults, and the SHA-256
  digests of the tokens that may call it. The add-on serves it at `/a2a/agents/<namespace>/<name>` once the operator's
  allowlist lets that namespace use those IDs, and writes the URL to the resource's `status.url`. Each agent has its own
  callers, its own sessions and its own bound on running turns. The add-on watches the resource and writes its status; it
  has no right to read Secrets through the Kubernetes API. A resource names an agent made in the Claude console
  (`agentId`), references an `Agent` of Crossplane's provider-claude-managed-agents (`agentRef`, resolved in
  `agents/references.go` to an ID that the namespace claims, `agents/claims.go`, whose agent the leader reads in the
  workspace and holds to the allowlist's `agentReferences`, `agents/check.go`), or defines one (`agent`): the leader
  then creates the agent in the workspace, tagged with the resource and the UID of the cluster's CRD, writes the
  definition to it on each change and every 5 minutes, and archives it once two sweeps at least 60 seconds apart find no
  resource that defines it (`agents/define.go`, over the workspace client in `adapter/agents_sdk.go`). The allowlist's
  `agentDefinitions` says which namespaces may define agents, with which models and MCP server hosts. The environment is
  an ID (`environmentId`) or a reference to an `Environment` of the same provider (`environmentRef`): one of another
  namespace that the allowlist's `environmentRefs` names, or, where `ownEnvironmentRefs` is `true`, one of the resource's
  own, on an ID that the namespace claims or that its `environmentIds` lists.
- **The single agent** (`addons.cma.agentId` and `environmentId`), served at `/a2a` behind the token in
  `addons.cma.auth.tokenSecret`. It is deprecated: it still works, the add-on logs a WARN at start and the chart prints a
  note, and it will be removed no earlier than two minor releases after the release that deprecated it.

It is experimental. The single agent was tested against a self-hosted CMA environment (the sandbox runs in your own
cluster) with a Haiku agent, and, on a build before the release (22 and 23 November 2026), on Postgres with two replicas,
where a leader killed during an approval left the standby to take over and complete the same task. It has not been run
against a cloud environment. Managed agents are tested here against client-go's fake dynamic client and a fake CMA, and
the chart's rendering of them against golden files. On a build before the release (1 December 2026), one defined Haiku agent
ran against a live self-hosted environment, installed from the published release candidate's chart on kind, with Slack:
a turn with a bash approval, an edit to a new version (the thread already open kept the old one, a new thread got the new
one), the 5-minute write undoing a console edit, a console archive replaced by a new agent about 2 minutes later, and
the archive about a minute after the resource was deleted. `livecheck` (`ONLY=define`) checks the agents API itself.

The documentation site has the user's pages:

- [Add-ons](../../docs/explanation/add-ons.md): what an add-on is.
- [Connect Claude Managed Agents](../../docs/how-to/connect-claude-managed-agents.md): the platform team installs it with
  the chart and an allowlist, and a team declares its ClaudeManagedAgent, AgentBackend and Binding;
  [the single agent](../../docs/how-to/connect-claude-managed-agents.md#the-single-agent-deprecated) and how to move from it.
- [Claude Managed Agents add-on](../../docs/reference/claude-managed-agents.md): how A2A maps to sessions and turns,
  [the ClaudeManagedAgent resource](../../docs/reference/claude-managed-agents.md#the-claudemanagedagent-resource), the
  allowlist, restarts, replicas, the caller check, RBAC, every setting and the telemetry.
- [Limits](../../docs/reference/limits.md#claude-managed-agents-add-on): the add-on's own limits, and
  [those every add-on shares](../../docs/reference/limits.md#every-add-on), each with its value.

This file keeps the developer's notes: running the add-on by hand, and its tests.

## Run it with Slack on kind

`kind/` holds what the end-to-end test used: Agent Kourier and the add-on in a kind cluster, both installed by the chart
(`addons.cma`) from images built here, with Agent Kourier's config in a ConfigMap. It runs the deprecated single agent;
for managed agents, follow the how-to above. Run the commands from the repository root.

1. Create a CMA agent with bash set to `always_ask` (so approvals show up) and a self-hosted environment whose worker
   runs in your cluster.
2. Create a Slack app from `kind/slack-app-manifest.yaml`, install it, create an app-level token with
   `connections:write`, and invite the bot to the test channel.
3. Build both images, `agent-kourier:dev` and `agent-kourier-cma:dev`, and load them into the cluster:

   ```sh
   make image cma-image
   kind load docker-image agent-kourier:dev agent-kourier-cma:dev --name <cluster>
   ```

4. Create the Secrets in the `agent-kourier` namespace: `slack` (the Slack app's tokens), `cma-anthropic` (the API key)
   and `cma-adapter-token` (the token Agent Kourier presents to the add-on):

   ```sh
   kubectl create namespace agent-kourier
   kubectl -n agent-kourier create secret generic slack \
     --from-literal=botToken="$SLACK_BOT_TOKEN" --from-literal=appToken="$SLACK_APP_TOKEN"
   kubectl -n agent-kourier create secret generic cma-anthropic --from-literal=apiKey="$ANTHROPIC_API_KEY"
   kubectl -n agent-kourier create secret generic cma-adapter-token --from-literal=token="$(openssl rand -hex 32)"
   ```

   `--from-literal` stores the token with no trailing newline: Agent Kourier sends the Secret's value as it is, and
   refuses one with a control character.
5. In `kind/config/kourier.yaml`, replace `C0123456789` with the chat channel's ID, and `C0ALERTS000` and `B0ALERTS00`
   with the alert channel's ID and the bot ID of the app that posts alerts there. Create the ConfigMap from it:

   ```sh
   kubectl -n agent-kourier create configmap cma-kourier-config \
     --from-file=kourier.yaml=addons/cma/kind/config/kourier.yaml
   ```

6. In `kind/values.yaml`, replace `agent_REPLACE` and `env_REPLACE` with the agent's and the environment's IDs, and
   install the chart. The release must be `agent-kourier`, because the AgentBackend in `kourier.yaml` names the add-on's
   Service, `agent-kourier-cma`:

   ```sh
   helm install agent-kourier charts/agent-kourier -n agent-kourier -f addons/cma/kind/values.yaml
   kubectl -n agent-kourier rollout status deployment/agent-kourier-cma
   ```

   The add-on keeps its state in SQLite on the claim `agent-kourier-cma-data`. If an MCP server of the agent needs a
   vault's credential, add the vault's ID to `addons.cma.vaultIds` in `kind/values.yaml` before you install: a session
   gets its vaults only when it is created.
7. Mention the bot in the chat channel. Replies in the thread continue the same session.

## Test it

Unit tests use a fake backend and spend nothing. The store's tests run on SQLite, and on Postgres too when
`AGENTKOURIER_POSTGRES_DSN` names one (each test makes and drops a schema of its own):

```sh
cd addons/cma && go test -race ./...
```

`livecheck` is a separate module that drives a running adapter with Agent Kourier's own A2A client and `a2a` dialect, the
code a Binding uses. `ADAPTER_URL` plays the AgentBackend's `url` and `ADAPTER_TOKEN` the Binding's token: `/a2a` and its
token for the single agent, as below, or a ClaudeManagedAgent's path and one of its caller tokens. Its offline test runs against a scripted backend, behind the caller check; its live scenarios (`text`, `allowed`, `approve`,
`continuity`, `deny`, `cancel`) need an agent with bash set to `always_ask` and spend model tokens. `ONLY=text,deny`
runs a subset.

```sh
cd addons/cma/livecheck
go test -race ./...
kubectl -n agent-kourier port-forward service/agent-kourier-cma 8090:8090 &
ADAPTER_URL=http://127.0.0.1:8090/a2a \
ADAPTER_TOKEN="$(kubectl -n agent-kourier get secret cma-adapter-token -o jsonpath='{.data.token}' | base64 -d)" \
go run .
```

The `define` scenario runs only when `ONLY` names it, and needs no adapter: it drives the workspace's agents API through
the add-on's own client (`adapter.SDKAgents`), with a throwaway install tag that no cluster's add-on has. It makes an
agent, runs a turn of it, checks that a changed update makes a new version and an unchanged one does not, that a session
keeps its version while a new one gets the new version, and that an update without `model.effort` keeps the effort, then
archives the agent and checks the workspace refuses its update. It archives what it made even when a check fails. It
refuses to start, before any call, unless `ANTHROPIC_API_KEY`, `DEFINE_ENVIRONMENT_ID` and `DEFINE_MODEL` are all set,
and spends model tokens and two sandbox sessions, one of which runs a turn; it archives both. Its offline test runs it
against `internal/fakecma`.

```sh
cd addons/cma/livecheck
ANTHROPIC_API_KEY=... DEFINE_ENVIRONMENT_ID=env_... DEFINE_MODEL=claude-haiku-4-5 ONLY=define go run .
```

CI runs the same through `make cma-test` (with Postgres), which also runs the tests of the shared kit's packages it
links (`addons/kit`) under the add-on's module graph, and `make cma-lint`, and `make cma-image` builds the image.

`make e2e-cma`, from the repository root, runs the add-on in a kind cluster of its own against `cmd/fakecma`, a fake
Managed Agents API, and spends nothing: two teams' `ClaudeManagedAgent`s under an allowlist that names one, each team's
token refused at the other's path, a `helm upgrade` that allows the second team with no restart of the add-on, an agent
defined in its resource (made, tagged, served, its prompt changed to a second version, and, once deleted, archived in the
fake only after the 60-second sweep gap, so the run takes a minute more), a delete, and the API types' validation table
and corpus sent to the API server, where Go and the CRD's schema must agree. It then runs
[references](../../docs/reference/claude-managed-agents.md#references) against the CRDs of Crossplane's
provider-claude-managed-agents (copies of its v0.1.0 in `hack/kind/cma/provider-crds`), with no provider: the script
writes the provider's objects itself. It covers the CRDs installed and deleted while the add-on runs, an external name
that changes, an ID that another namespace holds, before and after a restart, a model the allowlist does not list until a
`helm upgrade`, and a restart without the right to read the provider's kinds, which archives no session. It needs
Docker, kind, kubectl, Helm 4, Go and jq, and leaves the cluster up; `make e2e-cma-down` deletes it. `hack/kind/cma/run.sh`
lists the steps. CI does not run it.


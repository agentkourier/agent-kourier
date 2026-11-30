# Connect Claude Managed Agents

For a platform team that runs Agent Kourier, and the teams that have agents in Claude Managed Agents. At the end, the
chart runs the Claude Managed Agents add-on, each team declares its agent as a `ClaudeManagedAgent` in its own namespace,
and a Binding there sends its threads to that agent.

Each thread is one session of the agent, and a tool call whose permission policy asks first waits on Approve and Deny in
the thread. The add-on is experimental.

[Add-ons](../explanation/add-ons.md) says what an add-on is. The
[Claude Managed Agents add-on](../reference/claude-managed-agents.md) reference has how the add-on maps A2A to sessions,
the resource's fields and status, every setting, and what a restart keeps.

## Why Claude Managed Agents behind a Binding

Claude Managed Agents runs the agent: Anthropic runs the model loop, and an agent is a stored, versioned object with its
own tools, permission policies and skills. Each session gets a sandbox, which a self-hosted environment runs in your own
cluster, next to the systems it works on.

What it does not have is a way into chat: putting such an agent in a channel means writing a chat app, with its
threads, approval buttons and audit.

Agent Kourier is that way into chat. A Binding gives the agent a session per thread, audit, metrics and traces, and
triggers such as the alerts another app posts.

It runs on Slack, and on Microsoft Teams and webhooks (both experimental). On Slack and Teams, tool approvals are
buttons.

The add-on sits between the two: an A2A server in front of the agents, each at a path of its own, so the broker needs no
change. A tool set to `always_ask` in the agent's permission policy becomes Approve and Deny in the thread, so a command
in your cluster runs only after a person approves it.

## Who does what

- **The platform team** runs one add-on for the cluster, with an allowlist that says which agent, environment and vault
  IDs each namespace may name.
- **A team** makes a caller token, declares its agent as a `ClaudeManagedAgent` with the token's digest, and points an
  AgentBackend and a Binding at the URL the add-on writes to the resource's status. It needs no change to the release.

Every team's agent runs on the add-on's one Anthropic API key, so the teams share that workspace's billing and rate
limits.

## Before you start

- **An agent in Claude Managed Agents** for each team, and its ID. Give each tool that a person should approve first the
  `always_ask` permission policy.
- **A self-hosted environment whose worker runs in your cluster**, and its ID. Cloud environments have not been tested
  with the add-on and are not supported. The add-on does not refuse one.
- **An Anthropic API key** for the organization that holds the agents.
- **Agent Kourier installed with the Helm chart** ([Install with Helm](install-with-helm.md)) on custom resources, the
  chart's default route, so that a team can write its own Binding. Use a release whose
  [release notes](../release-notes.md) list the `ClaudeManagedAgent`.
- **For more than one replica of the add-on, a Postgres database of its own**, apart from Agent Kourier's.

The commands below use the release `agent-kourier` in the namespace `agent-kourier`, and a team in the namespace
`team-a`. The add-on's Service is then `agent-kourier-cma`. In general it is `<fullname>-cma`.

## The platform team: run the add-on

### 1. Create the API key's Secret

```sh
kubectl -n agent-kourier create secret generic anthropic \
  --from-literal=apiKey="${ANTHROPIC_API_KEY}"
```

With Postgres, create a second Secret with the add-on's DSN:

```sh
kubectl -n agent-kourier create secret generic cma-postgres \
  --from-literal=dsn='postgres://cma:...@postgres.example.internal:5432/cma'
```

### 2. Turn the add-on on, with managed agents

Add the block to your values file:

```yaml
addons:
  cma:
    enabled: true
    anthropicApiKeySecret: {name: anthropic, key: apiKey}
    sessionIdleTTL: 2160h # (1)!
    managedAgents:
      enabled: true
      allowlist: # (2)!
        team-a:
          agentIds: [agent_0123456789]
          environmentIds: [env_0123456789]
          vaultIds: [vlt_0123456789]
      maxAgents: 100 # (3)!
      maxRunningTurnsPerAgent: 8 # (4)!
```

1. Set it to the Bindings' `session.threadTTL` ([Match the session lifetimes](#match-the-session-lifetimes)).
2. Each namespace whose `ClaudeManagedAgent`s the add-on may serve, with the IDs they may name. A namespace left out may
   still create one, which is refused with `IDNotAllowed`. There are no wildcards. An edit needs an upgrade of the
   release and no restart of the add-on, and takes effect in two steps: the kubelet first updates the file mounted in
   the add-on's pod, after a sync delay of its own, and the add-on's next read of the file, every 5 seconds, then picks
   it up: about a minute on the repository's kind tier ([The allowlist](../reference/claude-managed-agents.md#the-allowlist)
   has the measurement). An edit that drops an agent's namespace or ID stops serving it: its running turns fail and its
   sessions are archived.
3. The most agents the add-on serves. An agent already served keeps its place, and a free place goes to the oldest
   waiting one ([Places at the cap](../reference/claude-managed-agents.md#places-at-the-cap)).
4. The most turns each agent runs at once. A message past it is answered busy; one agent at its bound holds back no
   other.

With `managedAgents.enabled` the chart also renders:

- **The `ClaudeManagedAgent` CRD**, kept on `helm uninstall` and when managed agents are turned off. If your CRDs are
  applied by GitOps, set `crds.install: false` and apply the file the chart carries,
  `files/addons/cma/crds/cma.agentkourier.dev_claudemanagedagents.yaml`, yourself, with `kubectl apply --server-side`.
  The add-on exits at start when the CRD is not installed.
- **The ClusterRole `<fullname>-cma-<namespace>`** and its binding, with `rbac.create`: `list` and `watch` on
  `claudemanagedagents`, `patch` on their status, and `get` on the CRD by name. No Secret. With `rbac.create: false`,
  grant the same rules yourself.
- **The ConfigMap `<fullname>-cma-allowlist`**, which holds the allowlist, and the ServiceAccount's token in the add-on's
  pod.

Turn managed agents on in one release per cluster: two add-ons would both serve every `ClaudeManagedAgent` and both write
its status.

For more than one replica, keep the state in Postgres. The replicas elect a leader through the database, and a standby
forwards what it receives to the leader:

```yaml
addons:
  cma:
    replicaCount: 2
    store:
      type: postgres
      postgres:
        dsnSecret: {name: cma-postgres, key: dsn}
```

With SQLite, the default, the chart refuses `replicaCount` above 1, keeps the database on a ReadWriteOnce volume, and
replaces the pod with the Recreate strategy.

With `networkPolicy.enabled`, the add-on gets a NetworkPolicy of its own, whose egress includes the Kubernetes API server
at `networkPolicy.kubeApiServer`, and Postgres needs `addons.cma.networkPolicy.postgres.to`.
[Helm values](../reference/helm-values.md#addons) has every value of the block.

Upgrade the release with the file, then wait for the add-on:

```sh
helm upgrade agent-kourier oci://ghcr.io/agentkourier/charts/agent-kourier --version <version> \
  -n agent-kourier -f my-values.yaml
kubectl -n agent-kourier rollout status deployment/agent-kourier-cma
kubectl -n agent-kourier logs deployment/agent-kourier-cma | grep 'adapter listening'
```

The add-on serves only after its start-up work: it reads every `ClaudeManagedAgent`, reads its store, checks each
thread's session against the sessions in Claude Managed Agents, and fails the turns a restart cut off. A setting it
cannot use stops it at start, with an error that names the variable.

### 3. Let the team write its resources

The chart aggregates no right on `claudemanagedagents` into a namespace's `admin` role, so a team cannot create one until
a Role gives it that right. Give it one in the team's namespace, beside the one for its Bindings and AgentBackends
([Let a team add its own Binding](migrate-config-source.md#let-a-team-add-its-own-binding)):

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: claude-managed-agents-writers, namespace: team-a}
rules:
  - apiGroups: [cma.agentkourier.dev]
    resources: [claudemanagedagents]
    verbs: [get, list, watch, create, update, patch, delete]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: claude-managed-agents-writers, namespace: team-a}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: claude-managed-agents-writers}
subjects:
  - {kind: Group, name: team-a, apiGroup: rbac.authorization.k8s.io}
```

The Role grants no right on the status subresource: only the add-on writes it.

## A team: connect its agent

### 1. Make a caller token, and let the broker read it

The token is what Agent Kourier presents to the add-on for your agent. Make it random and long: the digest you put in the
resource can be read by anyone who can read the resource, and a short or guessable token can be found from it.

```sh
token="$(openssl rand -hex 32)"
kubectl -n team-a create secret generic pr-reviewer-token --from-literal=token="$token"
```

`--from-literal` stores the value with no trailing newline. Keep it that way: Agent Kourier sends the token as the
Secret holds it, and refuses to send a value with a control character, a newline included.

Let the broker read the Secret, with a Role in your namespace that names it and a RoleBinding to the broker's
ServiceAccount (`agent-kourier` in `agent-kourier` for this release):

```sh
kubectl -n team-a create role agent-kourier-secrets-team-a --verb=list,watch --resource=secrets --resource-name=pr-reviewer-token
kubectl -n team-a create rolebinding agent-kourier-secrets-team-a --role=agent-kourier-secrets-team-a --serviceaccount=agent-kourier:agent-kourier
```

[Let a team add its own Binding](migrate-config-source.md#let-a-team-add-its-own-binding) says how to find the
ServiceAccount's name and check the grant. The add-on itself never reads the Secret.

### 2. Compute the token's digest

The digest is `sha256:` and then the 64 lower-case hex digits of the token's SHA-256, taken over the token exactly as the
Secret holds it:

```sh
echo "sha256:$(printf '%s' "$token" | sha256sum | cut -d' ' -f1)"
```

On macOS, use `shasum -a 256` in place of `sha256sum`.

### 3. Apply the ClaudeManagedAgent

```yaml
apiVersion: cma.agentkourier.dev/v1alpha1
kind: ClaudeManagedAgent
metadata:
  name: pr-reviewer
  namespace: team-a
spec:
  agentId: agent_0123456789 # (1)!
  environmentId: env_0123456789
  vaultIds: [vlt_0123456789] # (2)!
  callerTokenDigests:
    - sha256:<the 64 hex digits from step 2> # (3)!
```

1. The agent's ID, as Claude Managed Agents shows it. Sessions run its latest version. The allowlist must let your
   namespace name it, and the environment and each vault too.
2. Optional: the vaults each new session is created with, in order, for an MCP server that needs a credential. A session
   keeps the vaults it was created with ([Vaults](../reference/claude-managed-agents.md#vaults)).
3. One to four digests. Every token whose digest is listed is the same caller.

```sh
kubectl apply -f pr-reviewer.yaml
```

The CRD's schema refuses a resource with a malformed ID or digest, or too many of either.

### 4. Read its status

```sh
kubectl -n team-a wait --for=condition=Ready claudemanagedagent/pr-reviewer --timeout=120s
kubectl -n team-a get claudemanagedagent pr-reviewer
kubectl -n team-a get claudemanagedagent pr-reviewer -o jsonpath='{.status.url}'
```

The add-on's leader writes the status, at most every 10 seconds per resource:

- `Accepted=True` and `Ready=True` (reason `Served`): the add-on serves the agent, and `status.url` is its URL, such as
  `http://agent-kourier-cma.agent-kourier.svc:8090/a2a/agents/team-a/pr-reviewer`.
- `Accepted=False`: the reason says why, and the message names the fields. `IDNotAllowed` means the allowlist does not
  name your namespace or one of your IDs: ask the platform team. `AgentLimitReached` means every place is taken; the
  agent is served once one is free. `InvalidSpec` names the fields that are wrong.
- `Ready=False` with the reason `Pending`: accepted, and the add-on is still restoring the agent's sessions.

[Conditions](../reference/claude-managed-agents.md#conditions) has every reason.

### 5. Declare the AgentBackend and the Binding

The AgentBackend names the agent's URL, from `status.url`, with the `a2a` dialect. The Binding sends the token through
`identity.tokenSecretRef`, as `Authorization: Bearer`:

```yaml
apiVersion: agentkourier.dev/v1alpha1
kind: AgentBackend
metadata:
  name: pr-reviewer
  namespace: team-a
spec:
  dialect: a2a
  url: http://agent-kourier-cma.agent-kourier.svc:8090/a2a/agents/team-a/pr-reviewer # (1)!
---
apiVersion: agentkourier.dev/v1alpha1
kind: Binding
metadata:
  name: pr-review
  namespace: team-a
spec:
  agent:
    backendRef: {name: pr-reviewer}
    namespace: team-a # (2)!
    name: pr-reviewer
  identity:
    userId: agent-kourier-cma
    tokenSecretRef: {name: pr-reviewer-token} # (3)!
  chat:
    connectionRef: {namespace: agent-kourier, name: slack} # (4)!
    channel: C0123456789 # the channel's ID, not its name
    output: live
  interactions:
    toolApprovals: true # (5)!
  session:
    threadTTL: 2160h
```

1. The URL the agent card names too. Agent Kourier fetches the card at this URL plus `/.well-known/agent-card.json`.
2. On the `a2a` dialect `agent.namespace` and `agent.name` are labels: the URL selects the agent, and they are not
   sent.
3. The Secret of step 1, in the Binding's namespace.
4. A ChatConnection of another namespace must allow yours and be named with its namespace.
5. Without it, Agent Kourier denies every tool call that asks for approval, with the reason that the Binding does
   not allow tool approvals. `approverGroups` limits who may decide. See [Let the agent ask questions](agent-questions.md).

```sh
kubectl apply --dry-run=server -f pr-review.yaml
kubectl apply -f pr-review.yaml
kubectl -n team-a wait --for=condition=Ready akbinding/pr-review --timeout=120s
```

A token of another team's agent is refused at your agent's path, and yours at theirs, with 401: each agent accepts only
the digests its own resource lists.

### Or send the token in a header of your own

To keep `identity` for something else, the AgentBackend can carry the token in a header instead. The platform team names
the header for the whole add-on, and every agent reads its token from it:

```yaml
addons:
  cma:
    auth:
      header: X-Cma-Token
```

Your AgentBackend then has an entry with that name in `headers`, whose value comes from the Secret:

```yaml
spec:
  dialect: a2a
  url: http://agent-kourier-cma.agent-kourier.svc:8090/a2a/agents/team-a/pr-reviewer
  headers:
    - name: X-Cma-Token
      valueSecretRef: {name: pr-reviewer-token}
```

The header's value is then the whole token, with no `Bearer`. The header cannot be one that carries the Binding's
identity: `Authorization`, `Proxy-Authorization`, `Cookie`, `X-User-Id`, `X-Agent-Name`, `X-Share-Token` or
`X-Kagent-Insecure-Runtime-Identity`.

The Secret is read in the AgentBackend's namespace, and the Binding's `identity`
still needs a `userId` or a `tokenSecretRef`.

## Match the session lifetimes

Agent Kourier gives a thread a new A2A context once it has had no activity for the Binding's `session.threadTTL`
(default `2160h`).

The add-on archives a context's session once the context has had no activity, with no turn running, for
`sessionIdleTTL` (`SESSION_IDLE_TTL`, the same default), for every agent alike. For the add-on, activity is a message
accepted for the context, or a turn of it starting or ending. An archived session cannot be used again.

Keep the two equal:

- Shorter than `threadTTL`, the add-on archives sessions that a thread can still continue, and the thread's next turn
  starts a new session without the old history.
- Longer than `threadTTL`, sessions that no thread will use again stay unarchived until it passes.

`sessionIdleTTL` does not free an idle sandbox's memory: the environment's own idle timeout does that, and the session
stays resumable.

Set `toolResultTimeout` above your slowest command. A turn that waits on a tool the sandbox runs, or for the session to
resume after a `requires_action` idle that came straight after its result, with no event from the session for that long,
is interrupted and fails with Agent Kourier's timeout notice. That is how a sandbox that cannot be scheduled shows up,
and a command that runs silently for longer is cut off the same way.

## Check it

Mention the bot in the channel. The answer streams into the thread, and replies in the thread continue the same
session. Ask for something that runs a tool set to `always_ask`: the thread shows Approve and Deny, and the command runs
only after a press.

If the thread shows nothing, read the resource's status and the two logs:

```sh
kubectl -n team-a get claudemanagedagent pr-reviewer -o yaml
kubectl -n agent-kourier logs deployment/agent-kourier | grep 'session turn'
kubectl -n agent-kourier logs deployment/agent-kourier-cma
```

`refused an A2A request` in the add-on's log, with the reason `missing` or `invalid`, means Agent Kourier sent no token,
or one whose digest the agent's resource does not list. Compute the digest of the Binding's Secret again and compare,
and check that the Secret has no trailing newline. `agentkourier_cma_agent_auth_refused_total{agent="team-a/pr-reviewer"}`
counts these refusals.

## Rotate a caller token

The add-on accepts every digest the resource lists, so a new token can be added before the old one is removed:

1. Make a new token, and add its digest to `spec.callerTokenDigests`. The next request is checked against the new list.
2. Change the Binding's Secret to the new token ([Rotate the Binding token](rotate-binding-token.md)).
3. Remove the old digest. The next request with the old token is refused.

## Change or remove an agent

Each change applies without a restart of the add-on, and none cuts another agent's turns
([Changes while it is served](../reference/claude-managed-agents.md#changes-while-it-is-served)).

- **A new agent or environment ID** archives the agent's sessions, each once its running turns end. A thread's next turn
  runs in a new session under the same thread, without the old history and with no notice in the thread.
- **New vaults** reach the sessions created from then on.
- **Deleting the resource**, or an allowlist edit that no longer allows it, stops serving it at once: its running turns
  fail with "The agent was removed from the adapter, so the adapter ended this turn.", and its sessions are archived. A
  resource made again under the same name is a new agent, with none of the old one's sessions.

## The single agent (deprecated)

Before the `ClaudeManagedAgent`, the add-on served one agent, named in the release's values, at `/a2a`. It still does,
beside the managed agents or alone, and keeps every thread's session across the upgrade, but it is deprecated: it will be
removed no earlier than two minor releases after the release that deprecated it. While it is set, the add-on logs a
deprecation WARN at start, and `helm install` and `helm upgrade` print a note. Its turns count toward
`maxRunningTurnsPerAgent` and its place toward `maxAgents`, as any agent's.

Its values, which a new install should not use:

```yaml
addons:
  cma:
    enabled: true
    agentId: agent_0123456789
    environmentId: env_0123456789
    vaultIds: [vlt_0123456789]
    anthropicApiKeySecret: {name: anthropic, key: apiKey}
    auth:
      tokenSecret: {name: cma-token} # (1)!
rbac:
  secretNames:
    agent-kourier: [cma-token] # (2)!
```

1. The Secret, in the release namespace, of the tokens the single agent accepts, one per line. The add-on reads it again
   every few seconds. Any accepted token reaches every task of the single agent.
2. On custom resources, the chart grants Agent Kourier only the Secrets it can see. A Binding you apply yourself that
   names `cma-token` needs it granted here.

Its AgentBackend's `url` is `http://agent-kourier-cma.agent-kourier.svc:8090/a2a`, and its Binding sends one of those
tokens through `identity.tokenSecretRef`. Without managed agents, the chart requires `agentId`, `environmentId` and
`auth.tokenSecret`. With them, it refuses `auth.tokenSecret` and `vaultIds` when no `agentId` is set.

### Move from the single agent

1. Turn on managed agents beside the single agent, and allowlist the namespace with the same agent and environment IDs.
2. Apply a `ClaudeManagedAgent` with a new token's digest, and wait for its `Ready` condition.
3. Change the AgentBackend's `url` from `/a2a` to the resource's `status.url`, and the Binding's Secret to the new token.

A thread whose AgentBackend moves from `/a2a` to the new URL starts a new session in its next turn, without the old
history: the new agent is another caller, and has none of the single agent's sessions. Move when threads can start
fresh.

Once no AgentBackend uses `/a2a`, unset `agentId`, `environmentId`, `vaultIds` and `auth.tokenSecret`. When it restarts
without them, the add-on archives the single agent's stored sessions and forgets their contexts, as for any agent it no
longer serves, and `/a2a` answers 404.

## Turn it off

`addons.cma.replicaCount: 0` stops the add-on and keeps its volume or database. `addons.cma.enabled: false` removes its
objects. The SQLite volume's claim is kept unless `addons.cma.persistence.retainOnUninstall` is `false`, the
`ClaudeManagedAgent` CRD and resources are kept, and the sessions in Claude Managed Agents stay until they are archived
there.

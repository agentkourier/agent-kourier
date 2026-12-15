# Claude Managed Agents add-on

The Claude Managed Agents add-on is an A2A server in front of agents in Claude Managed Agents. It serves each
`ClaudeManagedAgent` resource that a team declares in its own namespace, and that the operator's allowlist lets in, as an
A2A agent of its own, at `/a2a/agents/<namespace>/<name>`. It can also serve one agent named in its settings at `/a2a`,
the single agent, which is deprecated. Agent Kourier reaches each agent through an AgentBackend with the `a2a` dialect.
The add-on turns each A2A turn into a turn of a session of that agent, through the Anthropic API. A `ClaudeManagedAgent`
names an agent made in the Claude console, defines one, which the add-on makes, keeps and archives in the workspace
([Defined agents](#defined-agents)), or references one that Crossplane declares ([References](#references)).

It is experimental: the single agent was tested against a self-hosted environment with a Haiku agent. On a build before
the release (22 and 23 November 2026) it was also tested on Postgres with two replicas, where a leader killed during an
approval left the standby to take over and complete the same task. The `ClaudeManagedAgent` resource is newer than those
tests. On a build before the release (1 December 2026), one defined agent ran against a live self-hosted environment
with Slack ([Defined agents](#defined-agents)). On a later one (13 December 2026), with provider-claude-managed-agents
v0.1.0 and a live workspace, the add-on resolved references to an existing agent and environment, and served the agent.
No turn ran, so the environment was not used. A turn of a referenced agent, and the move of a served resource to another
agent, have been tested only against a fake Managed Agents API. Cloud environments are untested.

[Connect Claude Managed Agents](../how-to/connect-claude-managed-agents.md) installs it.
[Add-ons](../explanation/add-ons.md) says what an add-on is.

```mermaid
flowchart LR
  thread[Thread] <--> binding["Binding<br/>a2a dialect"]
  binding <-- "A2A, streamed" --> addon["Add-on<br/>/a2a/agents/&lt;ns&gt;/&lt;name&gt;"]
  cr["ClaudeManagedAgent<br/>(team namespace)"] -- "watched; status written" --- addon
  addon --- store[("tasks, message IDs,<br/>context → session<br/>(SQLite or Postgres)")]
  addon <-- "send events,<br/>event stream" --> api["Claude Managed Agents<br/>sessions"]
  api <--> worker["Self-hosted worker"] --> sandbox["Sandbox pod<br/>per session"]
```

Agent Kourier owns the chat side: the thread, its session, approvals and their timeout, and audit. The add-on
translates. Claude Managed Agents owns the agent: the model loop, its tools and the sandbox they run in.

## How A2A maps to sessions and turns

| A2A (what Agent Kourier sees) | Claude Managed Agents (what the add-on does) |
|---|---|
| A context (one thread) | One session of the agent whose path the request reached, created on the context's first message, with the context ID in its `a2a_context_id` metadata and the title `A2A context <id>`. A `ClaudeManagedAgent`'s session also carries its owner in `a2a_owner` ([Caller check](#caller-check)). Sessions run the agent's latest version in its environment, with its [vaults](#vaults). Two agents' contexts with the same ID are two sessions. |
| A task | One turn of that session. A turn that sends a message translates only what the session sends after it takes that message (the message's `user.message` echo on the event stream): the output of earlier work that comes before it is not the turn's, and only some stops of the session before it end the turn ([When earlier work stops first](#when-earlier-work-stops-first)). |
| A message's text and data parts | One `user.message`. Data parts are sent as JSON text, and the parts are joined with newlines. A message with any other part, or with no text, is refused as invalid. |
| Artifact text | `agent.message` text. Content blocks that are not text are not shown. |
| ADK `function_call` and `function_response` data parts, which Agent Kourier renders as tool calls | `agent.tool_use` and `agent.mcp_tool_use`, and their results (`agent.tool_result`, `user.tool_result`, `agent.mcp_tool_result`). A result's text is cut to 4000 characters and marked with `…`. |
| `input-required` with kagent's human-in-the-loop `tool_approval_request` | A tool call whose evaluated permission is `ask` (the `always_ask` policy), once the session idles with `requires_action` on it. |
| `tool_approval_response` | One `user.tool_confirmation` per call. A denial passes its reason on as the deny message. |
| Cancel | `user.interrupt`, and the task is canceled. |
| `completed` | The session idles with the stop reason `end_turn`. |
| `failed` | The session terminates; idles with any other stop reason; idles on a call the turn cannot answer (below); its event stream ends before the turn does; or a sandbox tool, or a session that has not resumed after a `requires_action` idle that came straight after the tool's result, gets no event in time. |

Each agent has its own agent card, at its path plus `/.well-known/agent-card.json`: the single agent's at
`/a2a/.well-known/agent-card.json`, named `claude-managed-agent`, with the endpoint `PUBLIC_URL`; a `ClaudeManagedAgent`'s
named `<namespace>/<name>`, with the endpoint in its `status.url`. A card advertises streaming over JSON-RPC and text
input and output. It lists the human-in-the-loop extension, `https://kagent.dev/extensions/hitl/v1`, which is how Agent
Kourier's `a2a` dialect knows to read the add-on's pauses as tool approvals.

## A turn with an approval

```mermaid
sequenceDiagram
  participant K as Agent Kourier
  participant A as Add-on
  participant C as Session
  participant W as Worker and sandbox

  K->>A: SendStreamingMessage (the thread's text)
  A->>C: open the event stream, then user.message
  C-->>A: agent.tool_use bash (permission: ask)
  C-->>A: session.status_idle (requires_action)
  A-->>K: input-required + tool_approval_request
  Note over K: Approve and Deny in the thread
  K->>A: SendStreamingMessage (tool_approval_response)
  A->>C: user.tool_confirmation (allow)
  C->>W: run bash
  W-->>C: user.tool_result
  C-->>A: user.tool_result, agent.message
  C-->>A: session.status_idle (end_turn)
  A-->>K: artifacts, then completed
```

The add-on opens the session's event stream before it sends anything, because the stream delivers only the events
that happen after it opens.

An answer to a paused task must decide every call the pause named, once each, in a `tool_approval_response`. The add-on
refuses any other answer as invalid before the turn runs, a typed reply in the thread included, and the task stays
paused.

Agent Kourier sends one from the Approve and Deny buttons. If nobody decides before the Binding's
`interactions.timeout`, it denies the calls ([Agent contract](agent-contract.md#structured-questions-and-tool-approvals)).

On a self-hosted environment, a built-in tool's result comes from the worker as `user.tool_result`. A call the agent may
run without asking also idles the session with `requires_action` until that result arrives, and in multi-agent sessions
a trailing `requires_action` idle can still name a sandbox call whose result just arrived on the stream. The add-on
treats all of these as waits, not as questions: a pause asks only about the calls whose permission was `ask`.

A pause on anything else, such as a custom tool, or a call the turn did not see ask for approval, fails the turn with
"The agent is waiting on an action this adapter cannot answer."

## A sandbox that never starts

A self-hosted sandbox that cannot be scheduled sends no event at all, and the session waits.

When a turn waits on a built-in tool that the sandbox runs (one the agent may run, or one a person approved) — or waits
for the session to resume after an ignored trailing `requires_action` idle whose sandbox tool results already arrived —
and no session event arrives for `TOOL_RESULT_TIMEOUT`, the add-on sends the session `user.interrupt`. It fails the task
with the status metadata `code: timeout`, which selects Agent Kourier's timeout notice in the thread, and
`agentkourier_cma_turns_total` counts the turn `timeout`. A tool that runs silently for longer is cut off the same way.

MCP tools do not run in the sandbox, and a model that is thinking after the session has resumed is not waiting on a
tool, so neither is timed.

The add-on also sends a `working` update after each `60s`<!--addon-limit:cma.keepalive--> without a session event, so
that Agent Kourier, which cuts a stream silent for 5 minutes, keeps a slow turn's stream open.

## When earlier work stops first

A session can have work left from an earlier turn. After a turn that ended with `retries_exhausted`, for a billing error
for instance, the next message can make Claude Managed Agents try the old work again before it takes the message. If that
work fails again, the session goes idle and the message stays in its queue.

So a turn whose message the session has not taken ends on a `session.status_idle` with one of these stop reasons, once
the session has run (`session.status_running`) on the turn's event stream:

| Stop reason | The task fails with |
|---|---|
| `retries_exhausted` | "The agent stopped: retries_exhausted." |
| `budget_reached` | "The agent stopped: budget_reached." and `code: budget`. The add-on sets the budget again before the context's next turn ([Spend](#spend)). |
| `refusal`, or one the add-on does not know | "The agent stopped: " and the reason. |

An `end_turn` does not end the turn: earlier work ended, and the turn waits for the session to take the message. Neither
does a stop on a tool call (`requires_action`), whoever the call waits on. The turn goes on waiting until the session
goes on, the turn's [time limit](#time) passes, or the event stream closes, which fails the task with "The connection to
the agent's session was lost." An idle before the session has run on the turn's event stream does not end the turn
either, since it may be from before the message.

After `retries_exhausted`, the context's next message is sent to the same session at once; after a stop at the budget,
[Spend](#spend) says what comes first. The session may still read the message that the failed turn left in its queue. The add-on takes the first message the session reads as the turn's own, so if the session
answers the two apart, the thread gets the answer to the earlier one.

## Turn limits

A `ClaudeManagedAgent`'s `spec.turnLimits` bounds each turn of its sessions: what the turn may spend, and how long it
may run. Either may be set alone. The single agent has no turn limits.

```yaml
spec:
  turnLimits:
    maxListCost: "20" # US dollars of list cost each turn may spend
    timeout: 1h # how long each turn may run
```

A turn reads the limits as it starts, so a change reaches each context's next turn, and a turn already running keeps
the limits it started with ([Changes while it is served](#changes-while-it-is-served)).

### What the agent is told

The first message of each session the add-on creates for an agent with turn limits ends, after a blank line, with one
line that names them: how long a turn may run, what it may spend at list price, and, unless `TOOL_RESULT_TIMEOUT` is
`0`, how long the turn may wait for one sandbox command to return. The line asks the agent to put what it has found in
its reply before a limit is reached, and to say what is left undone. With `timeout: 1h`, `maxListCost: "20"` and the
default `TOOL_RESULT_TIMEOUT`, it reads:

```text
Each turn ends if it runs longer than 1h, spends $20.00 at list price, or waits more than 10m for one sandbox command to return. Before a limit is reached, put what you have found in your reply and say what is left undone.
```

The line goes in the session's first user message. A message that does not reach the session, because opening its
stream or sending to it fails, leaves the line to the next message that does, unless the adapter restarts in
between: a session restored after a restart is not told. The session's later turns do not repeat it, so a limit changed while the session lives runs its next turn
without telling the agent. A context whose session was archived gets a new session, and the line again. An agent
with no turn limits gets no line, and neither does an agent that has only `TOOL_RESULT_TIMEOUT`, which every agent has:
that timeout mostly ends a turn whose sandbox never started, which the agent cannot help.

### Spend

Claude Managed Agents caps a session's spend with a budget: a ceiling on the list cost the session accrues over its
whole life, at list price whatever discount the workspace has. The add-on turns `maxListCost` into a limit on each turn:

- A session the add-on creates for the agent is created with `maxListCost` as its budget.
- Before each later turn of a session, the answer to a paused approval included, the add-on reads the session
  (`get_session`) and sets its budget (`update_session`) to the list cost the session has consumed plus `maxListCost`.
  Each turn may so spend `maxListCost`, whatever the turns before it spent. While the API reports no consumed cost, the
  add-on adds `maxListCost` to the budget instead. A budget already at that value is left as it is.
- If the API refuses the new budget (it answers `400`), the add-on does not read the reason from the error; it reads
  the session again. A session that no longer has a budget, because it was removed since the first read, runs the turn
  with no spend ceiling, as described below.
  Otherwise the add-on tries once more, from what that second read reports: the larger of the budget and the consumed
  cost, plus `maxListCost`. A second refusal fails the turn, and so
  does a read or a write of the budget that fails. Each of these fails it before its message is sent to the session,
  with a fixed text that says which step failed.
- The turn of an answer to a paused approval is the exception for a read or a write that fails: the add-on answers with
  an error and sends nothing, so the task stays paused and Agent Kourier asks the person again, saying the answer could
  not be delivered. Failing the task would drop the answer while the session still waits for it. A budget refused
  twice still fails the task, since it would refuse every answer again.
- A session that reaches its budget stops with `budget_reached`. The task fails with "The agent stopped:
  budget_reached." and the status metadata `code: budget`, and the thread shows Agent Kourier's failure notice, which
  names no cause. The session is kept: before the context's next turn the add-on sets the budget again, to what the
  session has consumed plus `maxListCost`. After a turn that stopped in the middle of its work, it counts at least the
  old budget as consumed, because the cost the API reports can lag behind.
- A session can reach its budget in the middle of a turn's work, between two model requests, after a tool result for
  instance. Claude Managed Agents keeps that work, and resumes it by itself, with no message, once the budget is raised
  or removed. The add-on abandons it when the context's next message arrives: the task already failed, so the thread was
  told the turn stopped. The add-on opens the session's event stream, raises the budget (or removes it, with
  `maxListCost` removed), and waits for the session to resume the work (`session.status_running`) or to go idle
  (`session.status_idle`). An idle first means nothing was left, and the add-on sends the message. When the work
  resumes, the add-on sends the session `user.interrupt` and waits for the session's next idle, and only then sends the
  message. It sends no interrupt before the work resumes: Claude Managed Agents drops one that comes at the budget, or
  after the raise but before the work runs again, and answers one sent to an idle session with its echo alone. A session
  that does not settle (go idle, or resume and then stop) within `60s`<!--addon-limit:cma.abandon-wait--> fails the task
  with "The session did not settle within 1m0s after the adapter lifted its budget, so the adapter did not send the
  message.", and the context's next message is sent without the wait. No setting changes the wait, and `timeout` does
  not count it. An interrupt that cannot be sent, or an event stream that ends during the wait, fails the task too. The
  budget is lifted by then, so the context's next message waits only if the spend the API reports shows the session at
  its budget again; otherwise the add-on sends it at once, and work still running from before runs ahead of it in the
  session but stays out of its reply. A `budget_reached` idle before the work resumes was on its way before the raise,
  and does not end the wait. One after the work resumes means that the work used up the new budget before the interrupt
  stopped it: the task fails at once with "The work the session had left when it reached its budget resumed, and used up
  the new budget before the adapter could stop it, so the adapter did not send the message." and `code: budget`, and the
  context's next message waits again. This can happen when `maxListCost` is less than one model request costs. A
  `requires_action` idle after the work resumed does not end the wait either: the work paused on a tool call before the
  interrupt reached it, and the add-on interrupts it again when it runs again. Work that waits on a person's approval
  does not run again, and the wait ends at its bound. A turn that reached the budget as it ended left nothing, and the
  next message is sent without the wait. The add-on tells the two apart by the thread's idle
  (`session.thread_status_idle`), which says `budget_reached` for the first and `end_turn` for the second; with no
  thread idle it treats the turn as the first. It
  keeps this in memory only, so after a restart or a takeover, and after a turn that ended before its session went idle
  (one cut off, past its `timeout`, or whose event stream ended), the next message waits as if work were left, but only
  when the spend the API reports shows the session at its budget. A session whose spend the API does not report has
  tracked none, and counts as below its budget. An answer to a paused approval never waits.

The API takes a budget only when it creates a session. A session created without one cannot be given one, and a budget
removed from a session cannot be set again. A session created before the agent had `maxListCost` therefore runs each turn
with no spend ceiling. The add-on logs each such turn at WARN, with the agent and the session, and counts it in
`agentkourier_cma_uncapped_turns_total`. Once the add-on knows that a session has no budget, it does not read the session
again, so its turns cannot fail on a read. The session stays uncapped until it is archived, after `SESSION_IDLE_TTL` for
instance; a context's next session is created with the budget.

With `maxListCost` removed, the add-on removes the budget of each of the agent's budgeted sessions before that session's
next turn, so that a limit the agent no longer has does not stop it. A removal that fails is logged at WARN, and the
turn runs on the budget the session has; the next turn tries again. A removal resumes work that a session had left at
its budget, as a raise does, and the add-on abandons that work the same way. Without `maxListCost`, the add-on reads a
session's
budget only when it does not know that the session has none: once for a session it created with a budget, or restored
after a restart or a takeover.

The Anthropic Go SDK (v2.21.0) also documents that the API refuses a budget, as `model_not_budgetable`, unless every
model the session can run has a public list price. The add-on does not check this: when the API refuses a session's
create, the message that needed the session is answered with an error, and when it refuses a later budget, the turn
fails as above.

### Time

`timeout` bounds each turn from when its message is sent to the session. Past it, the add-on sends the session
`user.interrupt` and fails the task with "The agent ran past its turn limit of 1h0m0s, so the adapter interrupted it."
(the limit as Go writes a duration) and the status metadata `code: timeout` and `limit: timeout`. The code selects Agent
Kourier's timeout notice in the thread, as a [sandbox that never starts](#a-sandbox-that-never-starts) does, and the limit
counts the turn `time_limit_reached` in `agentkourier_cma_turns_total` rather than `timeout`. No session event resets
it, unlike `TOOL_RESULT_TIMEOUT`. A turn that pauses on an approval ends there:
the answer starts a turn with a whole `timeout` of its own. The session is kept.

## The ClaudeManagedAgent resource

`ClaudeManagedAgent`, group `cma.agentkourier.dev`, version `v1alpha1`, is namespaced and has a status subresource. A
team creates one in its own namespace for each agent it wants served. The add-on reads them only with `CMA_ALLOWLIST_FILE`
set (the chart's `addons.cma.managedAgents.enabled`), in every namespace.

```yaml
apiVersion: cma.agentkourier.dev/v1alpha1
kind: ClaudeManagedAgent
metadata:
  name: pr-reviewer
  namespace: team-a
spec:
  agentId: agent_0123456789
  environmentId: env_0123456789
  vaultIds: [vlt_0123456789]
  callerTokenDigests:
    - sha256:<64 lower-case hex digits>
status:
  url: http://agent-kourier-cma.agent-kourier.svc:8090/a2a/agents/team-a/pr-reviewer
  conditions:
    - {type: Accepted, status: "True", reason: Accepted, observedGeneration: 1}
    - {type: Ready, status: "True", reason: Served, observedGeneration: 1}
```

| Field | Required | What it is |
|---|---|---|
| `spec.agentId` | One of `agentId`, `agent` and `agentRef` | The agent each new session runs, made in the workspace: `agent_` and then ASCII letters and digits, at most `128`<!--addon-limit:cma.id-length--> characters. |
| `spec.agent` | One of `agentId`, `agent` and `agentRef` | The agent the add-on makes in the workspace and keeps as the field says ([Defined agents](#defined-agents)), in the structure of the Agents API's create request with its names in camelCase. Its fields are in [The agent definition](#the-agent-definition). |
| `spec.agentRef` | One of `agentId`, `agent` and `agentRef` | An `Agent` of `managedagents.anthropic.m.agentkourier.dev` in the resource's namespace, by its `name`: a Kubernetes object name of at most `253`<!--addon-limit:cma.ref-name--> characters. Each new session runs the agent whose ID is the `Agent`'s external name, its annotation `crossplane.io/external-name` ([References](#references)), once the add-on has [checked that agent](#the-check-of-a-referenced-agent). |
| `spec.environmentId` | One of `environmentId` and `environmentRef` | The environment each new session runs in: `env_` and then letters and digits, at most 128 characters. |
| `spec.environmentRef` | One of `environmentId` and `environmentRef` | An `Environment` of `managedagents.anthropic.m.agentkourier.dev`, by its `name`, a Kubernetes object name of at most 253 characters, and its `namespace`, of at most `63`<!--addon-limit:cma.ref-namespace--> characters, left out for the resource's own. Each new session runs in the environment whose ID is the `Environment`'s external name ([References](#references)). |
| `spec.vaultIds` | No | The [vaults](#vaults) each new session is created with, in order: each `vlt_` and then letters and digits, at most 128 characters, none twice, at most `16`<!--addon-limit:cma.vault-ids--> of them. A writer replaces the list whole. |
| `spec.callerTokenDigests` | Yes | The SHA-256 digests of the tokens that may call the agent ([Caller check](#caller-check)): each `sha256:` and then 64 lower-case hex digits, none twice, `1` to `4`<!--addon-limit:cma.caller-digests--> of them. |
| `spec.turnLimits.maxListCost` | No | The US dollars of list cost each turn of the agent's sessions may spend ([Turn limits](#turn-limits)), as a string: from `0.01`<!--addon-limit:cma.turn-list-cost-min--> to `1000`<!--addon-limit:cma.turn-list-cost-max-->, with at most two decimal places, such as `"20"` or `"0.50"`: `"020"` and `".5"` are refused. Left out, a turn's spend has no bound. |
| `spec.turnLimits.timeout` | No | How long each turn of the agent's sessions may run ([Turn limits](#turn-limits)), as a duration: from `1m`<!--addon-limit:cma.turn-timeout-min--> to `24h`<!--addon-limit:cma.turn-timeout-max-->. Left out, a turn's time has no bound. |
| `status.url` | Written by the add-on | The agent's A2A URL, for the `url` of an `a2a` AgentBackend: `PUBLIC_URL` without its trailing `/a2a`, then `/a2a/agents/<namespace>/<name>`. Written once the agent is accepted, and removed when it is not. |
| `status.agentId` | Written by the add-on | The agent the resource is served on: `spec.agentId`, the ID that `spec.agentRef` resolves to, or the agent the add-on made for `spec.agent`, once it has made one. Written once the agent is accepted, and removed when it is not. |
| `status.environmentId` | Written by the add-on | The environment the resource is served in: `spec.environmentId`, or the ID that `spec.environmentRef` resolves to. Written once the agent is accepted, and removed when it is not. |
| `status.agentVersion` | Written by the add-on | For a defined agent, the agent's version as the add-on's last write, or its last listing of the workspace, gave it. Absent for an agent the spec names or references. |
| `status.conditions` | Written by the add-on | `Accepted`, `Ready` and, for a defined agent once it is accepted, `Synced`, each with the `observedGeneration` of the object it describes. |

The CRD's schema refuses a create or update that breaks one of the rules above. The add-on checks the same rules again
before it serves an object, and refuses one that breaks them with `InvalidSpec`. `kubectl get claudemanagedagents` shows
the columns Accepted, Ready, Synced and URL.

### The agent definition

`spec.agent` mirrors the Agents API's create request field for field, with the names in camelCase (`mcp_servers` is
`mcpServers`, `default_config` is `defaultConfig`, `permission_policy` is `permissionPolicy`, `mcp_server_name` is
`mcpServerName`, `allowed_domains` is `allowedDomains`). [Define your agent](../how-to/connect-claude-managed-agents.md#define-your-agent)
has an example with every field.

| Field | Required | What it is |
|---|---|---|
| `name` | No | The agent's name in the workspace, at most `256`<!--addon-limit:cma.agent-name--> characters. Left out, `<namespace>/<name>` of the resource, cut to 256 characters. |
| `description` | No | At most `2048`<!--addon-limit:cma.agent-description--> characters. |
| `model.id` | Yes | The model: lower-case letters, digits, `.` and `-`, starting with a letter or digit, at most `128`<!--addon-limit:cma.agent-model-id--> characters. Only the API's object form: a bare string is refused. |
| `model.effort` | No | `low`, `medium`, `high`, `xhigh` or `max`. Left out, the model's default on a create; an update keeps the last effort set while `model.id` stays the same ([What a write sets](#what-a-write-sets)). |
| `model.speed` | No | `standard` or `fast`. Left out, `standard`. |
| `system` | No | The system prompt, at most `100000`<!--addon-limit:cma.agent-system--> characters. |
| `mcpServers` | No | At most `20`<!--addon-limit:cma.agent-mcp-servers--> servers, each `type: url` (the only type, and the default), a `name` of 1 to `255`<!--addon-limit:cma.agent-mcp-server-name--> characters on one line that no other server has, and a `url` of `https://` and then a host, with no user information and no white space, at most `2048`<!--addon-limit:cma.agent-mcp-server-url--> characters. Anthropic connects to them ([MCP servers](#mcp-servers)). |
| `tools` | No | At most `21`<!--addon-limit:cma.agent-tools--> entries, told apart by `type`. Left out, the agent has no tools. The agent may have at most 256 tools in all, its built-in tools and every tool its MCP servers expose: a limit of the Managed Agents API that its [API reference](https://platform.claude.com/docs/en/api/beta/agents/create) and the Anthropic Go SDK's documentation state, not yet tested here. Past it the workspace refuses the write, and `Synced` is `False` with the reason `AgentRefused` ([Limits](limits.md#claude-managed-agents-add-on)). |
| `tools[].type: agent_toolset_20260401` | | The built-in tools, at most one entry: `defaultConfig` (`enabled`, `permissionPolicy`) and `configs`, which name each of the `8`<!--addon-limit:cma.agent-toolset-configs--> tools (`bash`, `edit`, `read`, `write`, `glob`, `grep`, `web_fetch`, `web_search`) at most once, each with `enabled` and `permissionPolicy`. The `web_fetch` and `web_search` configs may carry `allowedDomains` or `blockedDomains`, not both: 1 to `64`<!--addon-limit:cma.agent-domains--> lower-case DNS names each, of at most `253`<!--addon-limit:cma.agent-domain-length--> characters, with no repeat. |
| `tools[].type: mcp_toolset` | | The tools of the server of `mcpServers` that `mcpServerName` names, with `defaultConfig` and at most `64`<!--addon-limit:cma.agent-mcp-toolset-configs--> `configs`, each with a `name` of 1 to `128`<!--addon-limit:cma.agent-tool-name--> characters that no other config of the set has. Each server is named by exactly one `mcp_toolset`. |
| `permissionPolicy` | No | `{type: always_allow}`, `{type: always_ask}` or `{type: auto}`. Left out, the API's default: `always_allow` for the built-in tools, `always_ask` for an MCP server's. A call whose evaluated permission is `ask` pauses the turn for Approve and Deny ([A turn with an approval](#a-turn-with-an-approval)). |

A tool of any other `type`, `custom` included, is refused. The schema has no field for the API's other settings
(`skills`, `multiagent`, `executionIdentity`, `metadata`, the model's `inferenceGeo`, the web tools' other settings):
`kubectl apply` refuses them under its default [strict field validation](https://kubernetes.io/docs/reference/using-api/api-concepts/#setting-the-field-validation-level), and the API server
[prunes](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/#field-pruning) them otherwise.

### Conditions

| Condition | Status | Reason | When |
|---|---|---|---|
| `Accepted` | `True` | `Accepted` | The spec is valid, the namespace may use each ID it names or references, and the agent holds a place. |
| `Accepted` | `False` | `InvalidSpec` | The object does not decode, or breaks a rule of the spec above. The message names each field and its problem. |
| `Accepted` | `False` | `IDNotAllowed` | The [allowlist](#the-allowlist) does not name the namespace, or does not let it name the ID in a field, or, for a defined agent, does not let it define agents or use its model or the host of an MCP server's URL; or, for a reference, does not let it reference agents, the `Environment`s of its own namespace, or the one named in another namespace. The message names the fields (`spec.agentId`, `spec.environmentId`, `spec.vaultIds[<i>]`, `spec.agent.model.id`, `spec.agent.mcpServers[<i>].url`, `spec.environmentRef`) or says `define agents (spec.agent)`, `use agent references (spec.agentRef)` or `reference its own Environments (spec.environmentRef)`, never an ID, a model or a host. Or the agent behind `spec.agentRef` is outside the namespace's bounds ([The check of a referenced agent](#the-check-of-a-referenced-agent)): the message names `spec.agentRef` and each bound, and nothing of the agent. A defined agent needs no entry in `agentIds`. |
| `Accepted` | `False` | `IDClaimed` | The object that `spec.agentRef` or `spec.environmentRef` names carries an ID that the namespace does not hold: another namespace holds it, or several carry it and the add-on cannot tell which was the first ([References](#references)). The message names the field, and never the ID or who holds it. |
| `Accepted` | `False` | `ReferenceNotReady` | `spec.agentRef` or `spec.environmentRef` gives no ID to serve: the provider's kind is not installed or cannot be read, or the object does not exist, is being deleted, has no external name of an ID's shape, or has not been `Ready` with the ID it has now. Or `spec.agentRef` gives an ID, and the leader has not read that agent in the workspace yet, or the workspace does not hold it, or holds it archived ([The check of a referenced agent](#the-check-of-a-referenced-agent)). The message names the field, the object and the cause. |
| `Accepted` | `False` | `AgentLimitReached` | Every place under `CMA_MAX_AGENTS` is held ([Places at the cap](#places-at-the-cap)). |
| `Ready` | `True` | `Served` | The add-on serves the agent at `status.url`. |
| `Ready` | `False` | `Pending` | Accepted, and the leader has not yet restored the agent's sessions, or, for a defined agent, not yet made its agent (the message then points at `Synced`). A restore that fails is tried again every `10s`<!--addon-limit:cma.retry-->, and the agent's path answers 404 until one succeeds. |
| `Ready` | `False` | `NotAccepted` | Not served, for the reason `Accepted` names. Its path answers 404. |
| `Synced` | `True` | `Synced` | A defined agent: the agent in the workspace holds the object's generation. |
| `Synced` | `False` | `Pending` | A defined agent: the leader has not yet written this generation, or its agent is gone from the workspace and it has not yet made another. |
| `Synced` | `False` | `AgentRefused` | A defined agent: the workspace refused the last write, with a 4xx other than 408, 409 and 429. The message is "The workspace refused the agent definition (HTTP <status>, <type>).", or without the type when the API's error type is not lower-case letters and `_`. It is tried again with the write back-off. Or the add-on could not make a request of the definition: "The add-on cannot write this agent definition.", tried again only for a new generation. |
| `Synced` | `False` | `WorkspaceError` | A defined agent: the last write failed otherwise (no answer, a 5xx, 408, 409 or 429): "The workspace call failed; the add-on tries again." |

`Synced` is written only for a defined agent that is accepted, and an agent the spec names or references never has it. A
defined agent whose agent has a version keeps being served on it while `Synced` is `False`; one with no agent yet is not
served.

An object is refused for the first of `InvalidSpec`, `IDNotAllowed`, `IDClaimed`, `ReferenceNotReady` and
`AgentLimitReached` that it meets, in that order. The agent behind `spec.agentRef` is checked last, once the references
resolve: its refusals come after those of the references, and before `AgentLimitReached`.
One object's refusal changes nothing for another.

Each message is fixed text that the add-on composes and that names fields, and no value of the spec but the name and
namespace of an object it references, cut to
`1024`<!--addon-limit:cma.status-message-bytes--> bytes at a character boundary and marked with `…`. A team reads its
agent's status in its own namespace and needs no access to the add-on's logs.

Only the leader writes status, with a server-side apply of the status subresource under the field manager
`agent-kourier-cma`, and only a status that differs from the one the object holds, at most once every
`10s`<!--addon-limit:cma.status-gap--> per object. A write that fails is tried again with a growing wait
([Limits](limits.md#claude-managed-agents-add-on)). An object being deleted gets no status.

### References

`spec.agentRef` and `spec.environmentRef` name an `Agent` and an `Environment` of Crossplane's
provider-claude-managed-agents, group `managedagents.anthropic.m.agentkourier.dev`, version `v1alpha1`. The add-on reads
two things of each: its ID, the annotation `crossplane.io/external-name`, and its `Ready` condition. It never writes one.

- **Which namespace holds an ID.** Whoever can write an object can write any ID into its annotation, so a reference is
  served only on an ID that the resource's namespace holds. Whoever may write these objects in a namespace decides which
  IDs it comes to hold, and any namespace can hold an ID that the operator lists for none, even a namespace that the
  allowlist does not name. The leader gives an ID to the first namespace in which it sees an object that is `Ready` with
  it, and keeps that in the add-on's store. From then on a reference to it from that namespace is served whether or not
  the object is `Ready`, and one from another is refused with `IDClaimed`.
- **When several carry an ID that none holds.** The add-on gives the ID to none of them, and refuses each reference to
  it with `IDClaimed`, when it cannot tell which namespace was the first. That is so when several carry the ID on `Ready`
  objects at the same reading. It is also so when several carry it, `Ready` or not, at the first reading after the
  replica starts, after it starts to lead, after the add-on could not read or write the store, or after the kind's CRD
  was gone. The store keeps no record of such a refusal, so the add-on cannot know then of an earlier one, or of which
  object was `Ready` first. The refusal lasts while more than one namespace carries the ID.
- **An ID written early by another namespace.** An object that carries another team's ID need not be `Ready` to have this
  effect: if no namespace holds the ID yet at such a first reading, the team it belongs to is refused too. An ID that a
  namespace already holds stays that namespace's.
- **How the refusal of several ends.** The operator lists the ID in the `agentIds` or `environmentIds` of the namespace
  it belongs to, which is then served on it. Or every other namespace lets go of the ID, by an object deleted or an
  annotation changed: the one left holds it once its object is `Ready`.
- **What the operator lists comes first.** An ID in `agentIds` or `environmentIds` belongs to the namespaces whose
  entries list it. A reference to it from any other is refused with `IDClaimed`, whatever the add-on saw, and one that
  is served on it when the operator lists it is refused from then on. An `Environment` in another namespace is served
  when `environmentRefs` names it, on whatever environment ID its annotation has, so the entry trusts whoever may write
  that object. Neither needs the object to be `Ready`.
- **An `Environment` in the resource's own namespace** needs [`ownEnvironmentRefs: true`](#the-allowlist) in the
  namespace's entry, also when `environmentIds` lists its ID, and an ID that the namespace holds. The key says nothing of
  which IDs: a namespace that has it, and that may write `Environment` objects, can have its agents run in any
  environment of the workspace whose ID nobody holds and the allowlist does not list. List an environment's ID in the
  `environmentIds` of the namespace it belongs to, to keep it from the others. A namespace comes to hold the
  IDs of its `Environment`s in the same way whether or not the key is set.
- **When an ID is free again.** Once nothing in its namespace has carried an ID for
  `24h`<!--addon-limit:cma.claim-lapse-->, the leader lets it go, at most about an hour later. It lets nothing go while it
  cannot read the kind, nor in the first `1h`<!--addon-limit:cma.claim-touch--> that it reads it.
- **A new ID, or none.** An object whose external name changes to another ID moves the resource to it, a retirement
  ([Changes while it is served](#changes-while-it-is-served)), once the namespace holds the new ID and the leader has
  [checked the new agent](#the-check-of-a-referenced-agent). Until the namespace holds it, and while the object does not
  exist, is being deleted or has no ID, the resource is not served, which is a removal: its path answers 404, its
  running turns fail and its sessions are archived. While the only cause is that the object has not been `Ready` with
  its new ID, the resource keeps its [place](#places-at-the-cap).
- **A reference that cannot be read.** A resource that is served, and whose spec changes to a reference that the add-on
  cannot read (the API server denies the kind, does not answer or does not serve it, its objects are not all read yet,
  or the store does not say who holds the ID), is refused and its path answers 404, but nothing is let go of: its
  sessions and its place are kept, and its running turns go on. The reason is `ReferenceNotReady`, or `IDClaimed` when
  the store cannot be read and its last reading shows that another namespace holds the ID, or that several carry it. Once
  the reference is read the resource is served again, or refused for what was read, which is a removal. It is a removal
  too when the allowlist no longer lets the namespace use what the resource was last served on: an ID it neither lists nor
  the namespace holds, an ID that the namespace holds and it does not list, once the entry has no `agentReferences` (an
  agent's ID) or no `ownEnvironmentRefs` (an environment's), an `Environment` it no longer names in `environmentRefs`, a
  vault, or what its definition uses; or when the agent it was last served on, if that was a referenced one, is one the
  check refuses.
- **Without the provider.** The add-on starts without the provider's CRDs, or the right to read them, and looks for them
  every `1m`<!--addon-limit:cma.provider-probe-->. It starts to read a kind that appears, with no restart. When a CRD is
  deleted, its references are refused with `ReferenceNotReady`.

Every replica reads which namespace holds each ID from the store every `1m`<!--addon-limit:cma.claims-refresh-->. A read
that fails keeps the last one.

### The check of a referenced agent

An agent that `spec.agentRef` names is made and edited outside the add-on, so the resource does not say what it may do.
The leader reads the agent in the workspace, with the add-on's one API key, before it serves it, and again every
`5m`<!--addon-limit:cma.agent-resync-->. It reads the agent's model, its MCP servers, its multiagent setting, whether it
is archived, and its tag `kourier_owner`. It refuses the resource with `IDNotAllowed` when one of these holds, and the
message names `spec.agentRef` and each that does:

| The agent | Served when its ID is in the namespace's `agentIds` |
|---|---|
| runs on a model that is not in the namespace's [`agentReferences.models`](#the-allowlist) | No |
| has an MCP server whose host is not in `agentReferences.mcpServerHosts` | No |
| has an MCP server that the add-on does not recognize: its type is not `url`, or its URL is not `http` or `https` with a host | No |
| is multiagent: its setting is anything but `null`, whether or not the add-on knows its type | Yes |
| is one that the add-on [made for another namespace](#making-the-agent-and-its-tags), by its tag | Yes |
| is the single agent, whose ID is `CMA_AGENT_ID` | Yes |

It checks nothing else of the agent: not its system prompt, its built-in tools, its skills, its execution identity or
its speed. Of a multiagent agent whose ID is listed it checks the agent's own model and MCP servers, and reads none of
its sub-agents. It reads nothing of an environment in the workspace. An agent that `spec.agentId` names is not read: the
operator listed its ID. So the bounds hold only while the resource uses `agentRef`: a namespace may name an ID of its
`agentIds` in `spec.agentId` instead, whatever the agent's model and MCP servers.

Nor does the check protect the workspace. The provider's README says that whoever may create its objects with a
ClusterProviderConfig can act on that configuration's workspace: they can adopt any agent by its ID, change it, and
archive it by deleting the object. That includes the agents the add-on made, and their tags: the provider sends the
metadata that an `Agent` declares (read in its source, not tested here), so the tag is no protection against whoever may
write one ([Let the team reference](../how-to/connect-claude-managed-agents.md#2-let-the-team-reference)).

The tag tells one namespace from another by its name alone, not one cluster from another. An agent that an add-on in
another cluster on the same workspace made for a namespace of the same name passes as this namespace's own. Nor does an
add-on know which IDs the namespaces of another cluster hold: each add-on keeps that in its own store.

- **An edit in the workspace.** An agent edited to what the allowlist refuses is served until the next read of it: for up
  to 5 minutes, and then at most the `10s`<!--addon-limit:cma.retry--> between two looks at what is due. It is then
  removed as any resource refused is ([Changes while it is served](#changes-while-it-is-served)): its running turns end,
  and its sessions are archived. An agent edited back is served again after the next read, with none of them.
- **A change of the allowlist.** It applies to what was last read, at once and with no new read, whether it narrows the
  lists or widens them. With one exception: an agent refused until then, and last read
  `5m`<!--addon-limit:cma.agent-resync--> ago or more, is read again before it is served, with `ReferenceNotReady` until
  a read succeeds.
- **A new external name.** Once the namespace holds the new ID, the new agent is read before it is served. Until then
  the resource is refused with `ReferenceNotReady` and its path answers 404. It keeps its place, and it keeps its
  sessions and its running turns while the allowlist still lets it use the old agent and the check does not refuse that
  one. When the leader has already read the old agent as archived, they have ended.
- **A workspace that does not answer.** A read that fails, for any answer but the API's own 404 (the error type
  `not_found_error`; another 404, such as a proxy's, is a failed read), says nothing of the agent. An agent that is
  served stays served on what was last read, however long ago. One that was never read by this leader is not served,
  with `ReferenceNotReady`, and nothing is let go of: its sessions and its [place](#places-at-the-cap) are kept, across
  a change of the leader too. The read is tried again after `10s`<!--addon-limit:cma.agent-write-backoff-->, then twice
  as long each time, up to `5m`<!--addon-limit:cma.agent-write-backoff-cap-->, and each is cut at
  `10s`<!--addon-limit:cma.workspace-timeout-->. An ID that the API rejects as not valid (400) is such a failed
  read too: a resource on one stays `ReferenceNotReady` until its reference gives an ID that the API knows.
- **An agent that is gone.** One such 404 changes nothing for an agent served. A second one, at least
  `60s`<!--addon-limit:cma.agent-sweep-gap--> after the first and with no answer in between that has the agent, is
  believed, as is one answer that says the agent is archived: the resource is refused with `ReferenceNotReady`, which is
  a removal.
- **A new leader.** It has read nothing, so the takeover reads the agents it needs before it restores the sessions, within
  its [one wait](#when-the-first-reading-is-slow). At most `10`<!--addon-limit:cma.reference-reads--> reads run at one
  time, so a hundred agents take ten rounds of the workspace's answer. While a place is free it reads the next agents that
  could take it, so it also reads every agent it then refuses: many references to agents that the allowlist refuses make
  the takeover longer, up to the whole wait of `30s`<!--addon-limit:cma.sync-wait-->. An agent not read by then is
  restored and served once it is.
- **What is read.** Each agent is read once, however many resources reference it, and only for a resource that has a
  place or that a free place would go to. Of the agents it refused, the leader reads at most `CMA_MAX_AGENTS` again every
  5 minutes, those read longest ago first. That bounds the reads after the first: each leader reads a refused agent once
  before it can refuse it.

Only the leader reads. A standby counts a resource that the leader refuses by this check as if it passed, in its gauge of
agents: it serves no request itself, and it checks every agent before it serves as the leader.

### Places at the cap

The add-on serves at most `CMA_MAX_AGENTS` agents, `100`<!--addon-limit:cma.max-agents--> by default, the single agent
included. The single agent takes the first place, and the accepted `ClaudeManagedAgent`s the rest.

- **Places are kept.** An agent already served keeps its place. A free place goes to the oldest waiting agent, by
  `creationTimestamp`, then namespace and name. A change to one agent, or to the allowlist, never takes another's place.
  An agent that is no longer accepted frees its place, unless its [reference](#references), or the
  [agent behind it](#the-check-of-a-referenced-agent), cannot be read now, or it names an object that has not been
  `Ready` with the ID it has now: then it keeps the place, unserved, for as long as that lasts and the same replica
  leads. In the first two cases it keeps it across a takeover too, as the next point says.
- **Across restarts and takeovers.** An agent whose `Accepted` condition, as the leader last wrote it, is `True` holds
  its place. An agent whose reference, or whose agent in the workspace, could not be read has the reason
  `ReferenceNotReady` instead, and the condition does not tell whether it held a place. So the places left go first to
  the agents with that reason that are accepted now or still cannot be read, oldest first, and then to the others: such
  an agent keeps its place and its sessions across any number of takeovers, unless more of them wait than places are
  left. A replica that restarts, or a standby that takes over, goes by that condition, even one the last leader wrote
  before a later change, and by its own reading only for an agent with no condition written.
- **The window before a status is written.** A change of places that the leader has not yet written to the status
  (writes come at most once every 10 seconds per object) is decided again by the replica that takes over, from its own
  reading of the cluster and the allowlist.
- **A lowered cap.** The setting is read at start, so a lower value takes effect when the add-on restarts with it. When
  more agents hold places than it gives, the oldest of them keep theirs. The rest get `AgentLimitReached`, and the
  restore archives their sessions and forgets their contexts, as of any agent not served ([Restarts](#restarts)).
- **Past the cap.** An agent left out has `AgentLimitReached` and its path answers 404, even when it is older than one
  served. It is served once a place is free and no older agent waits. A referenced agent that the leader has not read yet
  waits for its turn in the same way, and takes no place from one that can be served.

### Changes while it is served

Every change below takes effect without a restart, and none of them cuts a running turn of another agent.

- **Caller digests.** The next request is checked against the new list: a removed digest is refused from then on. A
  turn already running goes on.
- **Vaults.** Sessions created from then on carry the new list. Existing sessions keep theirs.
- **Turn limits.** Each context's next turn runs under the new limits, in the session it has
  ([Turn limits](#turn-limits)). A new `maxListCost` is the budget of each session created from then on, and sets the
  budget of each existing one before its next turn. A session created before the agent had `maxListCost` has no budget
  and cannot take one, so its turns run with no spend ceiling. An existing session is not told the new limits: only a
  session created from then on is ([What the agent is told](#what-the-agent-is-told)).
- **Agent or environment (a retirement).** The agent's sessions on the old agent or environment are archived: each one
  no turn holds at once, and each other one when its last running turn ends. The context's next turn runs in a new
  session on the new agent, under the same A2A context ID, so the thread carries on with no notice and without the old
  history. A session that fails to archive is logged, and the next restore archives it as superseded.
- **Deleted, or no longer accepted (a removal).** The path answers 404 from then on. Each running turn of the agent is
  interrupted in its session and fails with "The agent was removed from the adapter, so the adapter ended this turn."
  Each of its sessions is archived, a session a turn still holds once that turn ends, and its contexts are forgotten
  with their tasks. A session that fails to archive is logged, and the removal does not try it again: it keeps its
  context in the store, for the upkeep once it has been idle for `SESSION_IDLE_TTL`, or for the next restart or takeover
  ([When the first reading is slow](#when-the-first-reading-is-slow) says when that one leaves it too).
  An agent loses acceptance when an allowlist change drops its namespace or one of its IDs, when its spec turns invalid,
  when its [reference](#references) gives no ID any more, unless that is only because the add-on cannot read it, or when
  the [check](#the-check-of-a-referenced-agent) refuses the agent it references.
- **A defined agent's definition.** The leader writes it to the same agent, which ends no session: each session keeps
  the version it was created on, and new sessions get the new one ([Defined agents](#defined-agents)).
- **From one of `agentId`, `agent` and `agentRef` to another.** When the agent the resource is served on changes, this is
  a retirement, as a new agent ID is. Between `agentId` and an `agentRef` that gives the same ID it ends no session. A
  defined agent left behind is archived by the [sweep](#archiving-sweeps).
- **Deleted and made again under its name.** The new object has another uid, so it is a new agent: it takes no session,
  context or task of the old one, whether a leader runs throughout, a takeover comes between, or no replica leads
  meanwhile. It also has no status yet, so at the cap it waits for a free place like any other.
- **Accepted again with the same uid.** An object that loses acceptance and regains it during one leader's lead is the
  same agent. Before it is served again the leader archives every session that Claude Managed Agents still lists for
  it, and forgets its stored contexts with their tasks, so it resumes none of them. It stays `Ready=False` with the
  reason `Pending`, and its path answers 404, until that has succeeded. If a takeover comes between, a session that its
  removal failed to archive may be kept. A takeover while the object is still not accepted, whose first reading is in
  time, tries that archive again with the other agents not served, and keeps the session only if it fails again. A
  takeover once it is accepted again restores it as any served agent, and keeps the session.

### An answer to a paused task after a change

A retirement or a removal forgets the agent's tasks paused on an approval, since the sessions they paused in are
archived.

- **After a retirement** the path is still served, so an answer reaches the add-on and finds no task: A2A answers that
  the task was not found.
- **After a removal** the path answers 404 while the agent is not served. Once it is served again, under the same uid
  or as a new object under its name, an answer finds no task.
- **An answer whose turn already runs in its session** when the change comes keeps its task. On a retirement it ends in
  the old session; on a removal it fails as every running turn does.
- **An answer that reached the add-on before a retirement, but has no session yet,** either fails its task with "The
  agent's session for this task has ended, so the adapter could not take the answer.", or finds the task forgotten, as
  after a retirement. Before a removal, it gets an error and runs no turn.
- **A turn that pauses in a session being let go of** has its task forgotten once the pause is stored, so an answer to
  it finds no task.

## Defined agents

The leader makes, keeps and archives the agents that `ClaudeManagedAgent`s define in `spec.agent`, with the add-on's one
API key. A standby calls no workspace: it routes a defined agent's path as any other, and forwards its requests to the
leader. [Limits](limits.md#claude-managed-agents-add-on) has the waits below in one row.

### Making the agent, and its tags

A defined resource is written to the workspace only once it is accepted: valid, allowed, and within the cap. A resource
refused, or held out by `AgentLimitReached`, gets no agent until it is accepted.

The leader creates the agent with two metadata keys: `kourier_owner`, the resource's `<namespace>/<name>/<uid>`, and
`kourier_install`, the UID of the `ClaudeManagedAgent` CRD, which the add-on reads at start, and again when its leader
could not read it then. Only an agent that carries this install's tag and an owner is read as the add-on's own. Until the
install is known nothing is written and nothing archived. The add-on sets 2 of the 16 metadata keys that the
[API reference](https://platform.claude.com/docs/en/api/beta/agents/create) and the Anthropic Go SDK's documentation allow an agent, and
leaves the others alone: the [Claude Managed Agents documentation](https://platform.claude.com/docs/en/managed-agents/agent-setup#update-semantics) says the API
merges metadata key by key. In a run against a live workspace the listing had both tags on an agent the add-on made;
the merge and the limit of 16 keys have not been tested here.

Until the create succeeds the resource is not served: `Ready=False` with the reason `Pending`, `Synced=False`, and its
path answers 404. Once it succeeds the leader serves the resource on the new agent's ID and writes `status.agentId` and
`status.agentVersion`.

### Keeping it in sync

- **On a change.** A new generation of the resource is written to its agent at once, as an update that names no version,
  so it applies whatever version the agent is at ([update semantics](https://platform.claude.com/docs/en/managed-agents/agent-setup#update-semantics)).
- **On a timer.** Every agent is written again every `5m`<!--addon-limit:cma.agent-resync--> after its last write, whether
  or not the resource changed, so an edit made in the Claude console lasts at most that long. The
  [Claude Managed Agents documentation](https://platform.claude.com/docs/en/managed-agents/agent-setup#update-semantics) says an update that changes nothing
  makes no new version, which a run against a live workspace confirmed.
- **After a failure.** A failed write is tried again after `10s`<!--addon-limit:cma.agent-write-backoff-->, then twice as
  long each time, up to `5m`<!--addon-limit:cma.agent-write-backoff-cap-->. A write the workspace refused is tried again
  the same way. A new generation is written at once, whatever the wait. Each call to the workspace is cut at
  `10s`<!--addon-limit:cma.workspace-timeout-->. The first failure of a run is logged at WARN.
- **A refused update** keeps the resource served on the version its agent has, with `Synced=False`. A refused create
  leaves it not served.
- **Versions and sessions.** Each session is created with the agent's ID, which gives it the agent's
  [latest version](https://platform.claude.com/docs/en/managed-agents/sessions#creating-a-session) at that moment, and the session keeps
  that version; a run against a live workspace confirmed both. A definition change retires no
  session: a thread with a session goes on with the version it started on, and a new one gets the latest.

### What a write sets

Every create and update sends the whole definition, so the resource wins over an edit made elsewhere. The
[Claude Managed Agents documentation](https://platform.claude.com/docs/en/managed-agents/agent-setup#update-semantics) says a null or empty value clears a
field; this has not been tested here.

- `name`, `model.id` and the metadata tags, always;
- `description` and `system`, and on an update `null` for one left out, which clears it;
- `tools` and `mcpServers`, as an empty list when left out, which clears them;
- `model.speed`, `standard` when left out;
- no skills, and the default execution identity (the service account), on every write; and, on an update, a null
  multiagent.

`model.effort` is the exception: the [Claude Managed Agents documentation](https://platform.claude.com/docs/en/managed-agents/agent-setup#update-semantics)
says that an update without it keeps the agent's last effort while `model.id` stays the same, which a run against a
live workspace confirmed, and resets it to the new model's default when `model.id` changes, which has not been tested
here. Set another level instead of removing it.

### Archiving: sweeps

The leader archives an agent of its install when two of its sweeps, at least `60s`<!--addon-limit:cma.agent-sweep-gap-->
apart, both find that:

- no object in the informer's cache with the agent's owner tag defines an agent: the object is deleted, or made again
  under its name (another uid), or names its agent with `agentId` or `agentRef` now; or
- its owner is served on another agent: a duplicate from a create whose answer was lost and that was made again.

A sweep runs at a takeover, in the pass after an object that defined an agent is gone or no longer defines one, every
`5m`<!--addon-limit:cma.agent-resync-->, and once `60s`<!--addon-limit:cma.agent-sweep-gap--> have passed since an agent
first became a candidate. A deleted resource's agent is therefore archived about a minute after the delete.

The guards:

- A sweep runs only with the informer's cache synced and a successful listing of the workspace, and only with the
  install known. It goes by the install's tag alone.
- An object refused by the allowlist or held out by the cap still defines its agent, so neither ever archives it: allowed
  again, the resource is served on the same agent.
- An agent that carries no owner tag is never touched. One that carries an owner tag and another install's tag, or no
  install tag, is never touched either, and is counted in
  `agentkourier_cma_foreign_agents{state="orphaned"}`: an agent of an add-on in another cluster on the same workspace,
  or of this one before its CRD was made again. Re-creating the CRD
  [deletes every `ClaudeManagedAgent`](https://kubernetes.io/docs/tasks/extend-kubernetes/custom-resources/custom-resource-definitions/#delete-a-customresourcedefinition)
  with it, and leaves their agents, under the old UID, counted there.
- An archive is final: the [Claude Managed Agents documentation](https://platform.claude.com/docs/en/managed-agents/agent-setup#archive-an-agent) says it
  cannot be undone, that new sessions cannot reference the agent while its existing sessions go on running, and that
  the API rejects updates to it. The add-on archives a deleted resource's sessions itself, at the removal.
  An archive that fails is tried at the next sweep. A leader whose lead has ended sends none.

The sessions of an agent swept are already archived: the resource's removal archived them, or a takeover's restore did,
for an owner not served.

### A new leader

At its takeover the leader lists the workspace's unarchived agents once, and indexes those of its install by owner. An
owner with several takes the newest by creation, and the others are candidates for the sweep. A resource whose owner has
an indexed agent is served on it, and written to it, with no new create.

Until a listing succeeds the leader writes no agent and serves no defined agent; it tries the listing again with the
write back-off. If the first listing fails, the takeover keeps the defined agents' sessions, and restores them once a
listing succeeds and they are served. Such a restore leaves undone what a restore before the informer's first sync leaves
undone ([When the first reading is slow](#when-the-first-reading-is-slow)): a cut-off turn of an agent restored later is
failed, but its session is not interrupted, and the stored contexts of a resource deleted while no replica led wait for
`SESSION_IDLE_TTL`.

### An agent archived or deleted elsewhere

- **Archived elsewhere.** When two listings at least `60s`<!--addon-limit:cma.agent-sweep-gap--> apart do not list the
  agent a resource is served on, the leader drops it, logs a WARN, and makes a new agent. The resource is served on the
  new one, which retires its sessions on the old one. Between the two listings the workspace refuses an update of the
  archived agent with 400, and `Synced` reads `AgentRefused`. In a run against a live workspace, with no update due in
  between, the new agent was made about 2 minutes after the archive.
- **Gone.** An update the workspace answers with 404 drops the agent at once, and the next pass makes a new one, in the
  same way.

### Pacing

The leader's loop writes the creates due before it applies the served set, and at most one update after it, then the
sweep. Creates are not paced; updates go one per pass, and a pass that wrote one starts the next at once. So a removal (a
resource deleted or refused, a caller digest dropped) waits for the pass in flight: its creates, at most one update, and
its sweep, each call cut at `10s`<!--addon-limit:cma.workspace-timeout-->.

## The allowlist

The operator's allowlist says which Claude Managed Agents IDs each namespace's `ClaudeManagedAgent`s may name, and which
may define their agent or reference what Crossplane declares. The add-on reads it from the file `CMA_ALLOWLIST_FILE`
names, a JSON object of namespaces:

```json
{"team-a": {"agentIds": ["agent_0123456789"], "environmentIds": ["env_0123456789"], "vaultIds": ["vlt_0123456789"],
            "agentDefinitions": {"models": ["claude-sonnet-5-5"], "mcpServerHosts": ["mcp.github.example.com"]}},
 "team-b": {"agentReferences": {"models": ["claude-sonnet-5-5"], "mcpServerHosts": ["mcp.github.example.com"]},
            "environmentRefs": [{"namespace": "platform", "name": "shared"}], "ownEnvironmentRefs": true}}
```

- A `ClaudeManagedAgent` is accepted only when its namespace is a key and its `agentId`, its `environmentId` and every
  one of its `vaultIds`, as far as it names them, are in that namespace's lists. Any namespace may create one; one the
  allowlist does not name gets `IDNotAllowed`. There are no wildcards.
- A key is a namespace name. Each list is optional, names an ID once, and holds IDs of the shape and length a
  `ClaudeManagedAgent` may name. The other keys allowed are `agentDefinitions`, `agentReferences`,
  `environmentRefs` and `ownEnvironmentRefs`.
- **`agentDefinitions`** lets the namespace's `ClaudeManagedAgent`s define their agent (`spec.agent`); without it they may
  not. It has two keys, and no other:
    - `models`, required: the model IDs a defined agent may run on, `1` to `64`<!--addon-limit:cma.allowlist-models-->,
      each named once. A defined agent's `model.id` must be one of them, exactly.
    - `mcpServerHosts`, optional: the hosts its MCP server URLs may name, at most
      `64`<!--addon-limit:cma.allowlist-mcp-hosts-->, each a lower-case DNS name named once, with no scheme, port, path
      or wildcard. Only a URL's host is matched, exactly, ignoring ASCII letter case: its port is ignored, and a subdomain
      of a listed host does not match. Without it, a defined agent may name no MCP server.

    A defined agent needs no entry in `agentIds`; its `environmentId` and `vaultIds` are checked against the namespace's
    lists as any other's. Taking `agentDefinitions`, a model or a host away stops serving the agents that need it, as
    any refusal does, and keeps their agents in the workspace ([Archiving: sweeps](#archiving-sweeps)).
- **`agentReferences`** lets the namespace's `ClaudeManagedAgent`s reference an `Agent` of their own namespace
  (`spec.agentRef`). It has the keys of `agentDefinitions`, with the same rules, for the agent as the workspace holds it
  ([The check of a referenced agent](#the-check-of-a-referenced-agent)). A referenced agent needs no entry in `agentIds`;
  one that is listed there may be multiagent, made for another namespace or the single agent. It is held to `models` and
  `mcpServerHosts` all the same, but only while the resource uses `agentRef`: list an ID only for a namespace that you
  trust with any model and MCP server on that agent.
- **`environmentRefs`** lists the `Environment`s of other namespaces, each by its `namespace` and `name`, that the
  namespace's `ClaudeManagedAgent`s may reference (`spec.environmentRef`). An entry that names the namespace's own
  namespace is refused.
- **`ownEnvironmentRefs`**, `true`, lets the namespace's `ClaudeManagedAgent`s reference the `Environment`s of their own
  namespace, each on an ID that the namespace [holds](#references), which also says what this leaves open. Left out, or
  `false`, they may not. Any other value is refused, `null` and the string `"true"` included. Taking it away stops serving
  the agents that need it, as any refusal does.
- The add-on reads the file again every `5s`<!--addon-limit:cma.allowlist-reload-->. A mounted ConfigMap changes in
  place, so an edit needs no restart, but the kubelet updates the file only after a sync delay of its own, and the
  add-on's next read picks the change up after that. On the repository's kind tier the two took about a minute (67 to
  83 seconds from the `helm upgrade` to the agent's `Accepted` condition). A change that drops an agent removes it, as a
  deletion does.
- A file it cannot read, or that breaks a rule, stops the add-on at start (exit code 2, with an error that names
  `CMA_ALLOWLIST_FILE`). On a reload the last good allowlist stays, and the failure is logged at WARN once until it
  changes. An error never shows what the file holds: it names a namespace or an entry of one of its lists by its
  position, and a syntax error by its byte offset.

[Limits](limits.md#claude-managed-agents-add-on) has the most namespaces, IDs and bytes.

## Vaults

An MCP server that needs a credential, such as a token in a `static_bearer`, gets it from a vault. The Claude Managed
Agents documentation says that whoever holds the workspace makes a vault, in the Claude console or with the Vaults API,
and that a session matches a vault's credential to an MCP server by the server's URL. The Managed Agents API
takes a session's vaults only when it creates the session. The add-on creates each session of a `ClaudeManagedAgent` with
the vaults of its `spec.vaultIds`, and each session of the single agent with those of `CMA_VAULT_IDS`, in order, and with
none when the list is empty, which leaves its sessions no credential for such a server.

The add-on checks each ID's shape only: `vlt_` and then letters and digits, none twice, and at most
`16`<!--addon-limit:cma.vault-ids--> of them. Whether each vault exists is the API's to say when it creates a session. A
message whose session the API does not create, for a vault it does not know or any other reason, fails with the API's
error, and the context's next message tries again.

A session keeps the vaults it was created with. A change to a `ClaudeManagedAgent`'s `spec.vaultIds` reaches the sessions
it creates from then on. A change to `CMA_VAULT_IDS` needs a restart, and then reaches only the sessions created after
it: every session the add-on [restores](#restarts), from its store or adopted, keeps the vaults it had. To move a thread
to the new vaults, archive its session in Claude Managed Agents and restart the add-on: when no other session of the
agent carries the context, the restart forgets it, and its next message starts a new session, without the old history.

The Claude Managed Agents documentation says that a vault's credentials are re-resolved periodically, in running sessions
too, so a credential rotated in its vault reaches sessions that already carry the vault. The add-on plays no part in
that, and it has not been tested here.

## MCP servers

A defined agent's `mcpServers` name servers by URL. The Claude Managed Agents documentation says that Anthropic connects
to an agent's MCP servers, not the environment's worker, on a self-hosted environment too, so a server must be reachable
from Anthropic: at a public URL, or through an MCP tunnel, which the same documentation calls a research preview. A
server at a `.svc` name or another address private to the cluster is not reached, even though the agent's sandbox runs
beside it. The same documentation says that a session whose MCP server cannot be reached still starts, and the agent
finds that server's tools missing. None of this has been tested with the add-on.

The add-on checks only that each URL is `https://` and then a host the namespace's
[`mcpServerHosts`](#the-allowlist) lists. It does not refuse a private host name, which a tunnelled server may use. A
server's credential comes from a [vault](#vaults) of `spec.vaultIds`; the resource holds no credential.

## Restarts

The store keeps the A2A tasks, the message ID that started or joined each task, and each context's session, each under
its agent's owner ([Caller check](#caller-check)), so a restart loses none of them. It also keeps which namespace holds
each ID that [references](#references) go by. Its migrations are applied at start. A store that a release before the
`ClaudeManagedAgent` wrote opens as it is, and its rows are the single agent's.

A store that an earlier version of the add-on wrote, which kept each context's session in a table of its own, is
refused. The add-on logs that the store holds an earlier layout and exits with code 1, before it writes to the store.

Start the add-on on a new store: a new SQLite file, or an empty Postgres database or schema. The chart reuses the claim
`<fullname>-cma-data` while it exists, so for SQLite set `addons.cma.persistence.existingClaim` to a new claim of your
own, or delete that claim so that the chart makes a new one.

At start, before it serves, the add-on:

1. Waits for its first reading of every `ClaudeManagedAgent`, with `CMA_ALLOWLIST_FILE` set, and decides which it serves.
2. Lists the workspace's unarchived, unterminated sessions that carry a context ID, once, and groups them by the owner in
   their `a2a_owner` metadata. A session without one is the single agent's when it runs that agent in its environment,
   and otherwise none of this add-on's. Each agent served is checked against its own sessions only. It does not start if
   the store or the listing cannot be read.
    - A stored session that is still listed is kept, and the context's other listed sessions are archived.
    - A context the store lacks adopts the session listed for it (the one active last, when there are several; the
      others are archived).
    - A stored session that is no longer listed (archived, terminated, or on another agent or environment) is replaced:
      when another session is listed for its context, the context adopts that one (the one active last, when there are
      several; the others are archived) and keeps its tasks. When none is, the context is forgotten with its tasks, and
      its next message starts a new session.
    - A session of an agent served, on another agent or environment than the one it is served on, is archived as
      superseded.
    - The stored contexts of an owner not served, such as a `ClaudeManagedAgent` deleted while no replica led, are
      archived and forgotten, with that owner's other listed sessions.
    - Listed sessions of an owner that the store holds no context of are left alone: they may be another install's.
3. Fails each task left `submitted` or `working` with the agent message "Interrupted by an adapter restart." and sends
   its session `user.interrupt` (a failed interrupt is logged). Each task is failed in a write of its own.

    A task whose stored record does not decode is failed by its state alone, so that `TASK_RETENTION` deletes it, and
    is logged at WARN. A task that changed since it was read is logged at WARN and left as it is.

    The add-on does not start if the store cannot be read or written.

| Survives a restart | Is interrupted |
|---|---|
| A task paused on an approval (`input-required`): an Approve or Deny pressed after the restart reaches the paused calls | A turn that was running: its task fails, its session is interrupted, and Agent Kourier shows its fixed failure notice in the thread |
| Each context's session: the thread's next turn continues it | |
| The record of message IDs: a resend joins its first send's task | |

### When the first reading is slow

The wait in step 1 lasts at most `30s`<!--addon-limit:cma.sync-wait-->. Past it the add-on logs a WARN, restores the
single agent alone, if there is one, and serves. Each `ClaudeManagedAgent` is then restored once the add-on has read it,
and only then served: until then its path answers 404. Such a takeover leaves three things undone:

- **Cut-off turns of a later agent.** Its tasks are failed, but its sessions are not interrupted, and run on until they
  idle.
- **Agents deleted while no replica led.** Their stored contexts wait for the upkeep, which archives and forgets each
  once it has been idle for `SESSION_IDLE_TTL`.
- **Sessions the store never held.** A session that Claude Managed Agents lists for an owner not served, and that the
  store holds no context of, is not archived. A crash between creating a session and storing it leaves one, and so does
  a failed archive. This holds after a synced reading too.

The same wait covers the [provider's kinds](#references), when a `ClaudeManagedAgent` references one, and then the first
read of each [referenced agent](#the-check-of-a-referenced-agent) in the workspace. A resource whose reference cannot be
read by then, whose namespace's hold on an ID cannot be read from the store, or whose agent's first read has not ended,
failed or was answered 404, keeps its sessions and, at the cap, its place: it is restored once it can be, and the
takeover leaves the same things undone. A kind that the API server denies, or does not serve at `v1alpha1`, is not waited
for, and counts as one that cannot be read; a CRD that is not installed does not.

An API server that does not answer at start does not stop the add-on: it logs a WARN, and reads the
`ClaudeManagedAgent`s once the API server answers.

### Resends

Agent Kourier sends a message again, with the same ID, when it cannot tell whether the first send arrived. A message
whose ID the store has recorded for the same agent joins that message's task instead of starting a second turn. It gets
the task as it stands if the task has settled or paused, and the rest of its stream otherwise.

A resend that arrives before the first send's turn has answered anything waits for it, even when the first sender has
hung up, so the message reaches the session once. A resend that names another context or another task than its first
send's is refused as invalid.

## Sessions and their lifetime

A session holds its sandbox until it is archived. `SESSION_IDLE_TTL` archives a context's session once the context has
been inactive for that long with no turn running, checked every `1m`<!--addon-limit:kit.upkeep-interval-->. It also
deletes the context's tasks from before the archive with their message IDs. It applies to every agent alike.

The store keeps when each context was last active, so the clock survives a restart and a takeover. A context is active
when a message for it was accepted, or a turn of it started or ended. A message refused as invalid, or a resend of one
already accepted, does not count.

Archiving cannot be undone: the context's next message starts a new session without the old history. A session that
fails to archive is logged at WARN and tried again at the next check.

Each check first reads every context's last activity, then archives the idle contexts one at a time. It leaves a session
for a later check if, when it comes to that context:

- a message for the context has been accepted since the read,
- a turn is running in the session or creating it, or
- a turn of it started or ended after the read.

A message for the context that arrives while its session is being archived waits for the archive to end. Once the
session is archived, and the tasks from before deleted, the message starts a new session. If the archive failed, the
message continues the session.

Set `SESSION_IDLE_TTL` to the Binding's `session.threadTTL`, whose default,
`2160h`<!--addon-limit:kit.session-idle-ttl-->, is the add-on's default too. Past that, Agent Kourier gives the thread a
new context and never uses the old session again. A shorter value archives sessions a thread can still continue.

`SESSION_IDLE_TTL` does not free an idle sandbox's memory. The environment's own idle timeout does.

`TASK_RETENTION` deletes a settled task (completed, failed, canceled or rejected), with its message IDs, once its last
update is older than that, checked every `1m`<!--addon-limit:kit.upkeep-interval-->.

## Replicas

**SQLite** (the default) is one replica. The add-on holds an exclusive lock on the file `SQLITE_PATH` plus `.lock` while
it runs, so a second add-on on the same file stops at start ("another adapter has the SQLite file open"). The lock is the
kernel's, so it goes with a process that dies.

The chart refuses `addons.cma.replicaCount` above 1 with SQLite, puts the
file on a ReadWriteOnce volume, and replaces the pod with the Recreate strategy, so the old pod has released the volume
before the new one starts. The add-on refuses `LEASE_DURATION`, `LEASE_RENEW_DEADLINE` and `LEASE_RETRY_PERIOD` with
SQLite.

The file is in WAL mode, with FULL synchronous commits and a busy timeout of
`5s`<!--addon-limit:kit.sqlite-busy-timeout-->. The add-on's writes go through one connection, and its reads through a
pool of four beside it. Copy the file with its `-wal` file, which holds commits not yet written into it.

**Postgres** runs several replicas. Replicas that start together apply each migration once, under an advisory lock. The
chart gives them a rolling update that starts a new pod before it takes an old one away, and at 2 replicas and more a
PodDisruptionBudget with `maxUnavailable: 1`.

The replicas elect a leader through a lease row in the add-on's database, not a Kubernetes Lease, so the election needs
no RBAC. The leader serves A2A and writes the `ClaudeManagedAgent`s' status, and every write it makes to its store checks
the lease's epoch in the same transaction, so a leader that has lost the lease cannot write.

Every replica reads the `ClaudeManagedAgent`s and keeps its routes, so a standby that takes over serves at once. A
standby forwards each A2A request and agent card, of every agent, to the leader's `ADVERTISE_URL`, streaming the answer
through unbuffered. The caller check runs on the leader.

The add-on answers 503 with `Retry-After` (the election's retry period, at least 1 second):

- On a leader that has not finished taking over.
- On a standby that knows of no leader or cannot reach it.
- On a replica that is not serving when the request was already forwarded once: a request is forwarded once at most.

A leader that cannot renew the lease for `LEASE_RENEW_DEADLINE`, or whose renewal or write finds that another replica
has taken it, exits at once with code 5, without a drain, and Kubernetes restarts it. A leader that stops on SIGTERM:

1. Drains its requests for at most `5s`<!--addon-limit:kit.shutdown-timeout-->.
2. Cancels the turns still running and waits at most `5s`<!--addon-limit:kit.turn-stop-timeout--> for them, leaving
   their tasks for the next leader to fail.
3. Hands the lease over, for at most `3s`<!--addon-limit:kit.release-timeout-->. Past that, a standby takes over once
   the lease has run out.

A replica that takes over runs the same start-up work as a restart, so a turn that was running on the old leader fails,
and a paused approval survives.

## Caller check

Each agent has a check of its own, and tasks are kept apart by caller: the caller a request passes as owns the tasks,
contexts and message IDs it creates, and every read and write made for a request is limited to its caller's. A
`ClaudeManagedAgent` is the caller `claudemanagedagent:<namespace>/<name>/<uid>`, and the single agent is the caller
`agent-kourier`. So `tasks/get`, `tasks/list`, a resubscribe, a cancel and a message with a known context ID see only
the calling agent's tasks and contexts, whatever IDs the request names, and a context ID another agent knows starts a
new session.

- **A `ClaudeManagedAgent`'s callers** are the tokens whose SHA-256 digests its `spec.callerTokenDigests` lists. A
  request to its path, or to its card, must carry one. The add-on hashes the token it is given and compares the digest
  with each of the agent's in constant time. A token of another agent, or one in `AUTH_TOKEN_FILE`, is refused at its
  path. A change of the digests applies to the next request.
- **The single agent's callers** are the tokens in `AUTH_TOKEN_FILE`, at `/a2a` and its card. Every token in the file is
  the same caller, so any accepted token reaches every task of the single agent: the tokens exist to be rotated, not to
  tell callers apart. The add-on keeps only each token's SHA-256.
- **A refusal** is 401 (with `WWW-Authenticate: Bearer` when the header is `Authorization`), logged as
  `refused an A2A request` with the reason `missing` or `invalid`, never the value it was given.
- **The header.** With `AUTH_HEADER` unset, the token comes as `Authorization: Bearer <token>` (the scheme in any case),
  which is what a Binding's `identity.tokenSecretRef` sends. With another header name, the header's whole value is the
  token, which an AgentBackend `headers` entry with a `valueSecretRef` sends. The one header serves every agent. The
  add-on does not start, and the chart's values schema refuses `addons.cma.auth.header`, when the name is one of the
  other headers Agent Kourier reserves for the Binding's identity, in any case: `Proxy-Authorization`, `Cookie`,
  `X-User-Id`, `X-Agent-Name`, `X-Share-Token` or `X-Kagent-Insecure-Runtime-Identity`. An AgentBackend may not set
  them, so none of them would ever carry the token.
- **The token file.** One token per line. Lines that are blank or start with `#` are skipped, and trailing whitespace (a
  CR included) is stripped. The add-on does not start with a file it cannot read or that holds no token. It reads the
  file again every `5s`<!--addon-limit:kit.token-reload-->, because a mounted Secret changes by swapping a symlink. A
  read that fails or finds no token keeps the last good tokens, and is logged once until the failure changes.
- **Agent Kourier sends the token when it fetches the card**, as with every request to the endpoint. `/healthz`,
  `/readyz` and `/metrics` need no token.

**Weak tokens.** A digest is not a secret: anyone who can read the `ClaudeManagedAgent` can read it, and a short or
guessable token can be found from it offline. The add-on cannot tell a weak token from its digest. Make each token random
and long, at least 32 random bytes (`openssl rand -hex 32`).

### With managed agents alone

With `CMA_AGENT_ID` and `CMA_ENVIRONMENT_ID` both unset, the add-on serves only `ClaudeManagedAgent`s:

- `AUTH_TOKEN_FILE` is not needed. When it is set, the add-on exits with code 1: with
  `AUTH_TOKEN_FILE is set without CMA_AGENT_ID and CMA_ENVIRONMENT_ID` once it has opened its store, since its tokens
  would open nothing, or earlier, before it opens its store, when the file cannot be read or holds no token.
- `/a2a` and `/a2a/.well-known/agent-card.json` answer 404, on the leader and on a standby.
- `AUTH_DISABLED=true` opens nothing. It is still refused unless `LISTEN_ADDR` is a loopback address, and when it is
  accepted the add-on logs a WARN that it opens nothing. Each agent's path checks its digests whatever it is.

### Turning the check off

`AUTH_DISABLED=true` turns off the single agent's check, and is refused unless `LISTEN_ADDR` is a loopback address
(`127.0.0.0/8`, `::1` or `localhost`) and `AUTH_TOKEN_FILE` is unset. It never turns off a `ClaudeManagedAgent`'s. The
chart has the add-on listen on every interface of its pod and never sets it.

## Kubernetes API and RBAC

With `CMA_ALLOWLIST_FILE` set, every replica calls the Kubernetes API with its ServiceAccount's token. It needs, and the
chart's ClusterRole `<fullname>-cma-<namespace>` grants:

- `list` and `watch` on `claudemanagedagents` in every namespace, for the informer every replica runs;
- `patch` on `claudemanagedagents/status`, for the leader's status writes;
- `get` on the CRD `claudemanagedagents.cma.agentkourier.dev`, by name, so that it can tell at start that the CRD is
  missing, and read its UID, the install's tag on the [agents it defines](#defined-agents);
- `list` and `watch` on the `agents` and `environments` of `managedagents.anthropic.m.agentkourier.dev` in every
  namespace, for the [references](#references), and `get` on their two CRDs, by name, to tell whether they are installed.

It reads no Secret, in any namespace: a `ClaudeManagedAgent` holds digests, not tokens. With `rbac.create: false`, grant
the same rules yourself.

At start the add-on gets the CRD, lists one `ClaudeManagedAgent` and opens a watch, each within
`10s`<!--addon-limit:cma.probe-timeout-->. A CRD that is not installed, or a call the API server denies, stops it with
exit code 1 and an error that names the cause. Any other failure is logged at WARN, and the add-on starts. Neither holds
for the provider's two kinds, whose absence or denial is logged and stops nothing.

Turn managed agents on in one add-on per cluster. Two add-ons that read `ClaudeManagedAgent`s would both serve every
one, under the same owners, and both write its status.

Without `CMA_ALLOWLIST_FILE` the add-on never calls the Kubernetes API, and the chart mounts no token in its pod.

## One workspace, many teams

The add-on has one `ANTHROPIC_API_KEY`, so every agent it serves creates its sessions in that key's workspace, and the
teams behind them share that workspace's billing and rate limits. The add-on bounds each agent's running turns
(`CMA_MAX_RUNNING_TURNS_PER_AGENT`), not its use of the API. With the same key the leader creates, updates and archives
the [agents the resources define](#defined-agents), reads those they [reference](#the-check-of-a-referenced-agent), and
touches no other agent.

Two add-ons on one workspace, in two clusters, do not share a `ClaudeManagedAgent`'s sessions, even under the same
namespace and name: each object's uid is part of its owner, and a restore leaves alone the sessions of an owner its store
does not hold. Nor do they share a defined agent: each install's agents carry the UID of its own CRD, and an add-on
writes and archives only agents with its own. Two installs that serve the same single agent (the same
`CMA_AGENT_ID` and `CMA_ENVIRONMENT_ID`) on one workspace do share its sessions: a session without an owner on that agent is the single agent's in both, and a context
the store lacks adopts it.

## Endpoints

All on one port, 8090 in the chart, named `http` on the Service:

| Path | What it serves |
|---|---|
| `/a2a/agents/<namespace>/<name>` | A `ClaudeManagedAgent`'s A2A JSON-RPC, behind its digests; 404 while the agent is not served |
| `/a2a/agents/<namespace>/<name>/.well-known/agent-card.json` | Its agent card, behind its digests |
| `/a2a` | The single agent's A2A JSON-RPC, behind `AUTH_TOKEN_FILE`; 404 without a single agent |
| `/a2a/.well-known/agent-card.json` | The single agent's card, behind `AUTH_TOKEN_FILE`; 404 without a single agent |
| `/healthz` | 200 once the add-on listens: the process is alive. The chart's liveness probe asks it. |
| `/readyz` | 200 once the add-on serves, which on a leader is only after its start-up work, until it starts to stop. 503 before then. Once it stops, a request that was already read gets 503 while a new one is refused (the listener has closed). The chart's startup and readiness probes ask it. |
| `/metrics` | Prometheus metrics |

Any other path under `/a2a/agents/` answers 404. On Postgres, `/readyz` answers 200 on a standby too, since a standby
forwards to the leader, so every replica is behind the Service.

## Command line

The binary takes one flag, `--version`, which prints its version, and no argument. An argument, an unknown flag or a
setting it cannot use stops it with exit code 2. It exits with 1 for a failure once it runs, logged as
`adapter stopped`, with 5 when a leader on Postgres loses the lease, and with 0 once a stop has finished.

Some refusals of the settings come only once the add-on has opened its store, and exit with 1, logged as
`adapter stopped` with the error: `AUTH_TOKEN_FILE` set with no single agent; and, with `CMA_ALLOWLIST_FILE` set, a
`PUBLIC_URL` that does not end in `/a2a`, a Kubernetes client that cannot be made (outside a pod), a CRD that is not
installed, or an API server that denies the add-on.

## Settings

The add-on reads its settings from its environment, and an empty value is an unset one. A setting it cannot use stops it
at start with an error that names the variable, with exit code 2, or with 1 for the refusals that
[Command line](#command-line) names. The error never shows the value of `POSTGRES_DSN` or `AUTH_HEADER`, nor what the
allowlist file holds.

Every duration is a Go duration, such as `90s` or `720h`, of zero or more unless the row says otherwise.

### The add-on's own

The add-on serves the single agent, `ClaudeManagedAgent`s, or both. With neither `CMA_AGENT_ID` nor
`CMA_ALLOWLIST_FILE` it does not start, and its error names both ways.

| Variable | Default | What it does | Chart value |
|---|---|---|---|
| `CMA_ALLOWLIST_FILE` | None | The [allowlist](#the-allowlist) file. Set, the add-on serves the `ClaudeManagedAgent`s it allows, and needs the Kubernetes API ([RBAC](#kubernetes-api-and-rbac)) and a `PUBLIC_URL` that ends in `/a2a`. | Set to the file of the ConfigMap `<fullname>-cma-allowlist`, from `addons.cma.managedAgents.allowlist`, with `addons.cma.managedAgents.enabled` |
| `CMA_MAX_AGENTS` | `100`<!--addon-limit:cma.max-agents--> | The most agents served, the single agent included ([Places at the cap](#places-at-the-cap)). A whole number from 1 to `500`<!--addon-limit:cma.max-agents-ceiling-->. | `addons.cma.managedAgents.maxAgents`, with `managedAgents.enabled` |
| `CMA_MAX_RUNNING_TURNS_PER_AGENT` | `8`<!--addon-limit:cma.max-running-turns-per-agent--> | The most turns each agent runs at once, the single agent included. A message that would start one more is answered busy (`-32004`). Each agent counts apart, so one agent at its bound holds back no other. A whole number from 1 to `100`<!--addon-limit:cma.max-running-turns-per-agent-ceiling-->. | `addons.cma.managedAgents.maxRunningTurnsPerAgent`, with `managedAgents.enabled`; otherwise `addons.cma.extraEnv` |
| `ANTHROPIC_API_KEY` | None | The API key, read by the Anthropic Go SDK, for every agent. The SDK reads its other `ANTHROPIC_*` variables too, such as `ANTHROPIC_BASE_URL`. | `addons.cma.anthropicApiKeySecret`; the others through `addons.cma.extraEnv` |
| `TOOL_RESULT_TIMEOUT` | `10m`<!--addon-limit:cma.tool-result-timeout--> | How long a turn waits, with no session event, on a tool the sandbox runs, or for the session to resume after a `requires_action` idle that came straight after its result ([A sandbox that never starts](#a-sandbox-that-never-starts)). `0` waits for ever. Every agent alike. | `addons.cma.toolResultTimeout` |
| `CMA_AGENT_ID` | None | Deprecated. The single agent, served at `/a2a`. Sessions use its latest version. Set with `CMA_ENVIRONMENT_ID`, or neither. | `addons.cma.agentId` |
| `CMA_ENVIRONMENT_ID` | None | Deprecated. The environment the single agent's sessions run in. | `addons.cma.environmentId` |
| `CMA_VAULT_IDS` | None | Deprecated, with the single agent. The [vaults](#vaults) each new session of the single agent is created with, separated by commas, in order: the Claude Managed Agents documentation says the first vault with a credential for an MCP server wins (not tested here). Space around an ID is dropped. Each ID is `vlt_` and then letters and digits, none twice, at most `16`<!--addon-limit:cma.vault-ids-->. Refused without the single agent. | `addons.cma.vaultIds`, a list |

While the single agent is served, the add-on logs at WARN at start that it is deprecated
(`the single agent of CMA_AGENT_ID and CMA_ENVIRONMENT_ID is deprecated`), and `helm install` and `helm upgrade` print a
note. It will be removed no earlier than two minor releases after the release that deprecated it. `AUTH_TOKEN_FILE` is its
caller check alone, and is required with it, unless `AUTH_DISABLED=true`.

### Every add-on's

The variables every add-on reads. In the chart values, `<name>` is `cma`.

--8<-- ".addon-settings.md:settings"

The OpenTelemetry variables are the ones Agent Kourier reads (`OTEL_SERVICE_NAME`, `OTEL_TRACES_EXPORTER`,
`OTEL_EXPORTER_OTLP_ENDPOINT` and the rest; see [Logs and traces](logs-and-traces.md)), with the service name
`agent-kourier-cma` by default. The chart passes them through `addons.cma.extraEnv`.

## Telemetry

The add-on logs JSON lines on standard error at `LOG_LEVEL`, with durations written as text (`10m0s`) and an error's
text cut to `300 bytes`<!--addon-limit:kit.log-error-bytes--> ([Limits](limits.md#every-add-on)). It never logs a token
it was sent, a message's text or a tool's input.

Metrics are on `/metrics`, with the prefix `agentkourier_cma_`. With `serviceMonitor.enabled` the chart adds a
ServiceMonitor of the add-on's own. The families without an `agent` label count every agent together.

| Metric | Type | What it counts |
|---|---|---|
| `agentkourier_cma_turns_total{outcome}` | Counter | Turns, by how they ended: `completed`, `input_required` (paused on a tool approval), `failed`, `canceled`, `timeout` (no session event for `TOOL_RESULT_TIMEOUT` while the turn waited on a tool the sandbox runs, or on the session to resume after a `requires_action` idle that came straight after its result), `time_limit_reached` (past the agent's `spec.turnLimits.timeout`), `budget_reached` (the session reached its budget, the agent's `spec.turnLimits.maxListCost`), or `interrupted` (failed by the leader after a restart or a takeover) |
| `agentkourier_cma_operation_duration_seconds{operation,outcome}` | Histogram | Calls to the Managed Agents API, `create_session`, `stream` (timed while it opens), `send`, `list_sessions` or `archive`; `get_session` and `update_session`, which read and set a session's budget for [turn limits](#turn-limits); and, for the [defined agents](#defined-agents), `create_agent`, `update_agent`, `list_agents` or `archive_agent`; and `get_agent`, which reads a [referenced agent](#the-check-of-a-referenced-agent), by `success`, `cancelled`, `timeout`, the HTTP status the API answered, or `error` |
| `agentkourier_cma_auth_refused_total{reason}` | Counter | Requests a caller check refused, by `missing` or `invalid` |
| `agentkourier_cma_sessions` | Gauge | Contexts with a session: on the leader, every context the store holds; on a standby, 0 |
| `agentkourier_cma_sessions_archived_total{reason}` | Counter | Sessions the add-on let go of, by `idle` (archived after `SESSION_IDLE_TTL`), `superseded` (a context's extra session, or one on an agent or environment its agent no longer runs, archived at start or takeover), `gone` (a stored session no longer listed, forgotten at start or takeover, not archived), `removed` (a session of an agent the add-on stopped serving) or `retired` (a session of an agent whose agent or environment changed) |
| `agentkourier_cma_agent_turns_total{agent,outcome}` | Counter | Turns, by agent and by the outcomes of `agentkourier_cma_turns_total` |
| `agentkourier_cma_agent_sessions{agent}` | Gauge | Contexts with a session, by agent, as `agentkourier_cma_sessions` counts them |
| `agentkourier_cma_agent_sessions_archived_total{agent,reason}` | Counter | Sessions let go of, by agent and by the reasons of `agentkourier_cma_sessions_archived_total` |
| `agentkourier_cma_uncapped_turns_total{agent}` | Counter | Turns that ran with no spend ceiling although their agent has `spec.turnLimits.maxListCost`, because their session has no budget ([Turn limits](#turn-limits)) |
| `agentkourier_cma_agent_busy_total{agent}` | Counter | Messages answered busy (`-32004`) because their agent already ran `CMA_MAX_RUNNING_TURNS_PER_AGENT` turns |
| `agentkourier_cma_agent_auth_refused_total{agent,reason}` | Counter | Requests a `ClaudeManagedAgent`'s check refused, by the agent whose path they reached, and by `missing` or `invalid`. Refusals at `/a2a` are counted only in `agentkourier_cma_auth_refused_total`. |
| `agentkourier_cma_agents{state}` | Gauge | Agents by state: `served` (the single agent, and each `ClaudeManagedAgent` this replica routes to), `pending` (accepted, not yet restored by the leader, or, for a defined agent, whose agent it has not yet made), `invalid_spec`, `id_not_allowed`, `id_claimed`, `reference_not_ready` and `agent_limit_reached` (not accepted, for the reason its `Accepted` condition names) |
| `agentkourier_cma_agent_writes_total{op,outcome}` | Counter | The leader's writes to the workspace's agents for the defined agents, by `op` (`create`, `update` or `archive`) and `outcome`: `ok`, `refused` (a 4xx other than 408, 409 and 429, a 404 to an update included) or `error` (any other failure, or a definition the add-on could not send) |
| `agentkourier_cma_foreign_agents{state}` | Gauge | Agents of the workspace that carry the add-on's owner tag and another install's tag, or none, as the leader's last listing found them; one state, `orphaned`. The add-on never writes or archives them ([Archiving: sweeps](#archiving-sweeps)). |
| `agentkourier_cma_message_replays_total` | Counter | Resent messages that joined their first send's task |
| `agentkourier_cma_tasks_interrupted_total` | Counter | Tasks a restart or takeover failed |
| `agentkourier_cma_leader` | Gauge | 1 on the leader (on SQLite, the only replica), 0 on a standby |
| `agentkourier_cma_leader_takeovers_total` | Counter | Times this replica became the leader |
| `agentkourier_cma_forwarded_requests_total{outcome}` | Counter | Requests a standby forwarded to the leader, or could not: `forwarded`, `failed`, `cancelled`, `no_leader` or `loop` (a request another standby forwarded) |

No label of the two definition families carries a namespace, a name, an ID or a prompt. The `agent` label is `legacy`
for the single agent and `<namespace>/<name>` for a `ClaudeManagedAgent`. The series of an
agent the add-on removes are dropped from the families with that label; the families without it keep their counts.

Each turn is a span, `agentkourier.cma.turn`, a child of the trace context Agent Kourier sends with the request, with the
attribute `agentkourier.cma.agent` (the `agent` label's value), and each call to the Managed Agents API a span
`agentkourier.cma.backend.<operation>` under it.

## Limits

[Limits](limits.md#claude-managed-agents-add-on) has every limit of the add-on with its value. In short:

- **Text only.** Messages carry text and data parts; files and images are refused, and the agent's content blocks that
  are not text are not shown.
- **Approvals need the buttons.** A typed reply cannot approve or deny a tool call.
- **No custom tools.** A pause on a custom tool fails the turn.
- **Mixed pauses.** If one pause names both a call the sandbox runs and a call that needs approval, the turn that
  resumes after the approval did not see the first call start. If the session idles on that call again, the turn fails
  as an action the add-on cannot answer.
- **Session errors are only logged.** A `session.error` event is written to the add-on's log; the turn goes on until the
  session idles or terminates.
- **A restart fails the turns in flight**, and keeps paused approvals.
- **A spend limit is a session budget.** Claude Managed Agents caps a session, not a turn: the add-on sets the budget
  before each turn from the cost the API reports, and a session created before the agent had `maxListCost` runs with no
  ceiling ([Turn limits](#turn-limits)). Work a session had left when it reached its budget is abandoned when the next
  message arrives, after a wait of up to `60s`<!--addon-limit:cma.abandon-wait--> for the session to settle. `maxListCost` is from `0.01`<!--addon-limit:cma.turn-list-cost-min--> to
  `1000`<!--addon-limit:cma.turn-list-cost-max--> US dollars, and `timeout` from `1m`<!--addon-limit:cma.turn-timeout-min-->
  to `24h`<!--addon-limit:cma.turn-timeout-max-->.
- **A bounded number of agents and turns.** At most `CMA_MAX_AGENTS` agents, and `CMA_MAX_RUNNING_TURNS_PER_AGENT`
  running turns for each.
- **One workspace.** Every agent shares the add-on's API key.
- **One replica on SQLite.**
- **Self-hosted environments only.** Cloud environments are untested.
- **A defined agent's effort cannot be removed.** Once `model.effort` is set, an update without it keeps it while
  `model.id` stays the same, as the [Claude Managed Agents documentation](https://platform.claude.com/docs/en/managed-agents/agent-setup#update-semantics)
  says and a run against a live workspace confirmed.
- **A console edit of a defined agent lasts until the next write**, at most `5m`<!--addon-limit:cma.agent-resync-->.
- **A deleted defined agent is archived after two sweeps** at least `60s`<!--addon-limit:cma.agent-sweep-gap--> apart, and
  the archive is final.
- **A defined agent's MCP servers must be reachable from Anthropic**, not only from the cluster ([MCP servers](#mcp-servers)).

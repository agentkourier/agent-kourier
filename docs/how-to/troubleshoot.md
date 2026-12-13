# Troubleshoot an install

This page is for an operator whose install does not answer. Each entry starts from something you can see, in the pod log or in Slack, and gives
the cause and the fix. The entries are the problems a new install is likely to meet.

For the install itself, see [Install with Helm](install-with-helm.md).

## Where to look

- **The Agent Kourier pod log.** One JSON object per line. `msg` names the event, and `error`
  carries the full reason when something failed. This is where most answers are.
- **The agent's own pod log.** Look here for model provider errors, such as a rejected key or
  an exhausted balance.
- **The agent runtime's controller log**, when the agent is on kagent.
- **Metrics.** Agent Kourier's own metrics start with `agentkourier_`. See
  [Metrics](../reference/metrics.md). `agentkourier_binding_ready` says whether a Binding
  [can be served](#a-binding-is-not-ready).

Keep the pod log open while you reproduce a problem. The `session turn` lines say what the
turn did and why it stopped.

When the pod restarts in a loop, read the log of the run that ended and its exit code:

```sh
kubectl -n agent-kourier logs deploy/agent-kourier --previous
kubectl -n agent-kourier describe pod -l app.kubernetes.io/name=agent-kourier   # Last State: Terminated, Exit Code
```

The last line of that log is plain text, not JSON: `agent-kourier:` and the reason it stopped, cut after 300 bytes.
The sections below go by exit code.

## Slack says the agent's task failed

For recognized context-limit, rate-limit, authentication, timeout or permission failures, the Slack notice gives a
fixed cause and next step. Other failures get a generic notice. Agent Kourier does not copy the task's raw status text
or arbitrary metadata into Slack or its own logs.

Copy the `AK-` troubleshooting reference from the Slack notice and search the Agent Kourier pod log for that exact
`failure_ref`. The matching `session turn ended` entry includes the bounded `failure_category`, full `task` ID and
`session` context ID when one is available.

Use those IDs to find the corresponding agent or controller log entries. The backend's own logs may have details Agent
Kourier deliberately leaves out.

## The thread says the agent sent more than Agent Kourier can read or hold

```text
the agent sent more than Agent Kourier can read or hold, so the turn stopped
```

Agent Kourier reads a bounded amount of what an agent sends: 2 MiB of one event, 4 MiB of the answer to a call such as `GetTask`, and 341 KiB of the reply it holds for a
turn. The agent sent more than one of them, so the turn stopped, and no setting raises any of them.

**What to do.** Have the agent's tools return what the model needs: filter, summarise or page a result, and cap it in the tool. Keep a task's tool output well under 2 MiB in all.
If the `error` says `more than 4194304 bytes` after a restart, the task's history has grown past what is read, so trim the tools the same way. Agent Kourier cannot read that task, so it cancels it.

The sentence in the thread is the same whichever bound it was, and whatever the reply's size: it names no host and no size. What the thread had shown stays.

When the reply named a task, Agent Kourier cancels the task at the agent, once. A reply that is one message and no task, or a send whose first event was too large, names no task, and nothing is cancelled.

The turn of a person's answer to a paused task has a sentence of its own: `what the agent sent after the answer was more than Agent Kourier can read or hold, so the turn stopped and its task is being cancelled. The agent may have acted on the answer.`
Agent Kourier cancels the task that was answered. It cannot tell whether the agent took the answer, as what the agent sent after it was not read.

What it leaves in the log, the audit log and the metrics. The log lines below name the `binding` and the thread's `key`. The exception is the runner's ERROR `session turn failed`, which has the `key` and the `error`:

- WARN `session turn stopped: what the agent sent was more than Agent Kourier can read or hold`, with `task`, `turn` and an `error` that names the bound. When the cancel did not
  take, it is ERROR `session turn failed` with the same `error`, and WARN `session: could not cancel a task whose reply was too large; it stays recorded`.
- INFO `session turn ended` with `outcome=response_too_large`, and the counter `agentkourier_turn_outcomes_total{outcome="response_too_large"}`, which you can alert on.
- An audit row `cancel: failed response_too_large` when the cancel's own answer was too large to read. Agent Kourier counts that cancel as done and clears the task's record, **without verifying it**. A real a2a-go
  server answers every cancel with the whole task (shown in a test, not confirmed on kagent), but an error with a large body reads the same. A WARN says so: `session: the answer to a cancel was too large to read, so the cancel is counted as done without being verified`.

Read the `error` to find which bound it was:

| The `error` says | What passed it |
|---|---|
| `an agent card of more than 1048576 bytes` | Not an answer: the agent card, which is read when a connection is opened. Nothing was sent and nothing was read of any task; see below. |
| `an event of more than 2097152 bytes` | One event of the stream: a tool result, a chunk of text, or the final task, which holds the whole turn. |
| `more than 4194304 bytes` | The answer to a call: the task read back with its history after a lost stream or a restart, the answer to a cancel, or a page of the list of tasks. |
| `a reply of more than 349184 bytes` | The text the turn holds: the artifacts' text, tool results that wait for their call, and the bookkeeping of each tool part. |

**Few words shown, many tool steps before them, and `an event of more than 2097152 bytes`: the tool output added up.** Add up what the agent's tools returned in the turn (its own log has it).

On kagent 1.0 the final task holds every tool call and result of the turn again in its artifacts (read in `test/fixtures/kagent/approval/02-approve.response.sse`),
and it arrives as one event. No single result has to be large. In a test with results of 300 KiB, results adding up to 1800 KiB passed, and eight of them, 2400 KiB,
ended the turn at the final event with a reply of a few bytes.

A card that is too large is told apart from these. A follow that meets it, or the read of a task that comes before a follow, says `Agent Kourier could not connect to the agent: its agent card is too large to read, so the turn stopped. The task stays at the agent. Once the card is fixed, press Stop or restart Agent Kourier.`
It cancels nothing, and leaves the task recorded and followed by no one (the turn outcome is `refused`, as for any connection that fails on a follow). The notice carries a **Stop** button bound to that task.

Trim the card. A task that a follow met the card on is followed by no one: nothing follows it again by itself. Once the card is fixed, a channel member can press **Stop** on the notice to cancel the task and let queued replies proceed without interrupting other threads, or **restart Agent Kourier**.

If you restart Agent Kourier instead of pressing Stop, recovery reads the recorded task and follows it, and a reply that waited behind it goes out when the task ends. Until the task is stopped or the broker restarts, the reply stays queued.
A restart interrupts every turn of every tenant on that broker while it runs.

A lookup or a send that meets the card is retried like any that could not reach the agent.

After a restart, recovery looks up the queued reply of a thread that has a recorded task before it follows that task, and a card that is too large fails that lookup.
The lookup is asked again after each backoff, with no limit, and the task is not followed meanwhile. This lookup needs no restart: once the card is fixed it answers, and the task is followed without another restart.

Recovery logs one WARN, `recover: the agent's card is too large to read, so the queued head cannot be looked up; it is asked again until the card is fixed`, with the `head`, `task` and `binding`.
It logs it once for each thread in a run of recovery, whenever the card is first met: so again after each restart and each time a process becomes the leader, and not for each try.
The Binding's `BackendReachable` condition names the card.

## The thread says Agent Kourier could not tell if the agent already started this message

```text
Agent Kourier could not tell if the agent already started this message, as its task list could not be read in full, so it did not send it. The agent may be running it. To run it, post it again.
```

**What to do.** Look at the agent for a task for that message (for kagent, its task list for the context). If there is one, it is running or has ended and the thread needs nothing more. If there is not, post the message again.

Then keep the thread's tasks small: trim the tools' output, or start a new thread for a new investigation. Their histories are what made the list large.

Before it sends a message again (after a restart, or when the outcome of the first send was unknown), Agent Kourier lists the tasks of the thread's context and looks
for one that holds the message. Each task in a page of that list carries its history. A page of more than 4 MiB is not read: Agent Kourier asks again at half the size, down to
three tasks.

The walk is bounded as a whole: **five minutes**, **200 pages**, and a page token that comes again ends it. A server that does not answer at the size the walk lowered it to
ends it too, since whether a page token can be continued at another size is not known.

If the list cannot be read in full, and no page before it held the message, Agent Kourier does not know whether the agent has the message, so it does not send it.
A message sent again into a context is not deduplicated, and the agent could run it twice. The agent may be running it.

The same sentence is shown whichever of these it was, and the log's `error` says which.

A reply that Agent Kourier queued itself, and that the agent refused as busy or not ready, or that was held behind a task and never sent, is not failed. The agent does not have it,
so it is sent when the agent is free (a WARN says the list could not be read and the agent has not taken the turn).

What it leaves:

- WARN `session turn failed`, with `reason` set to the sentence above, the `binding`, and an `error` that says why: for a page past the bound it ends with `response from the backend is too large: more than 4194304 bytes`; for the others, `took more than 5m0s`,
  `ran past 200 pages`, `repeats page token`, or the failure at the lowered page size.
  After a restart there is a WARN `recover: the agent's list of tasks could not be read in full, so the queued head is not looked up` first.
- An audit row `find_task: failed lookup_incomplete`, with `response_too_large` or `deadline_exceeded` after it when that was the cause, and the context and message IDs as its subject.
- The turn outcome `lookup_incomplete`: `agentkourier_turn_outcomes_total{outcome="lookup_incomplete"}`. Any increase means a message was not sent for this reason, which is worth an alert.

An agent that cannot list tasks (A2A 0.3, kagent 0.9.x) does not give this notice. Agent Kourier sends the turn without asking, and it may run twice
(see [below](#an-agent-on-kagent-09x-answers-but-the-answer-can-appear-twice)).

The five minutes and the 200 pages are constants of the binary (`agent.DefaultLookupTimeout` and `maxListPages`), as the other bounds are. No setting changes them.

## The pod exits with code 1

```text
agent-kourier: slack rejected the tokens: invalid_auth
```

The chat platform (Slack; for a Teams connection, Microsoft Entra or the Bot Connector) refused the credentials of the broker's own
connection for good, so Agent Kourier stops rather than retry. A broker with no own connection never ends this way, since every connection
it serves is a team connection.

A team ChatConnection whose credentials the platform refuses does not end the process. That connection stops, its
`agentkourier_chat_connected` says 0, the log has a WARN that names it and the platform's code, and its Bindings show
`ChatCredentialsRejected` on `ChannelJoined`. It starts again by itself when its Secret or ChatConnection changes.

**Slack.** The word at the end is Slack's own code: `invalid_auth`, `not_authed`, `token_revoked`, `token_expired` or
`account_inactive`. The usual cause is a token copied incompletely or from another Slack app, or one that has been revoked since.

In HTTP mode only the bot token is sent to Slack: the signing secret is never checked by Slack, and a wrong one shows as Slack's
requests answered 401 ([below](#slacks-requests-are-answered-401)), not as this exit.

Agent Kourier checks the bot token before it opens the Socket Mode connection with the app token. At the default `info`
log level, if the last `slack:` line before the error is not `slack: socket mode connecting` (or `slack: socket mode reconnecting`),
Slack refused the bot token. If it is, look at the app token too.

The dry run in [Check the values before you install](install-with-helm.md#check-the-values-before-you-install)
tests the bot token on its own: it exits 1 when Slack refuses it.

Replace the Secret with the right tokens, then restart rather than wait out the crash loop's back-off:

```sh
kubectl -n agent-kourier create secret generic slack \
  --from-literal=botToken="$SLACK_BOT_TOKEN" --from-literal=appToken="$SLACK_APP_TOKEN" \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n agent-kourier rollout restart deploy/agent-kourier
```

**Microsoft Teams.** The line reads `agent-kourier: teams rejected the tokens: <code>`. It has `(reported by a call)` after it when a
post or another call found the refusal rather than the connection's start. This exit follows when:

- Microsoft Entra refuses a client secret, `spec.teams.appID` or `spec.teams.tenantID` (a 400 or a 401). The broker asks Entra for the
  bot's token as the connection starts, so this ends the start. The code is Entra's OAuth error code.
- The Bot Connector refuses the bot's token (401), or answers that an admin disabled the app (403 `BotDisabledByAdmin`). The code is the
  Bot Connector's.
- In socket mode, the socket's connect call is answered 401. The line has no code.

Entra's refusal of the token for Microsoft Graph does not end the process. A client secret stored with a newline at its end is sent with
it ([Store the client secret](configure-teams.md#2-store-the-client-secret)). The dry run reads only Slack, so it does not test these
credentials.

Replace the Secret `teams` as that step makes it, with the value pasted at a prompt that does not echo it, then restart:

```sh
read -rs TEAMS_CLIENT_SECRET   # paste the client secret's value and press Enter; nothing is echoed
printf %s "$TEAMS_CLIENT_SECRET" | kubectl -n agent-kourier create secret generic teams --from-file=clientSecret=/dev/stdin \
  --dry-run=client -o yaml | kubectl apply -f -
unset TEAMS_CLIENT_SECRET
kubectl -n agent-kourier rollout restart deploy/agent-kourier
```

## The pod exits with code 2

```text
agent-kourier: the broker cannot be wired: v1 serves exactly one ChatConnection, and the config has 2 [agent-kourier/slack, agent-kourier/slack2]
```

The resources loaded, but Agent Kourier cannot be put together from them, or an environment variable has a value
it cannot use. A restart fails the same way. The text after `the broker cannot be wired:` says which:

- `v1 serves exactly one ChatConnection, and the config has` a count other than 1: this is the files route
  (`config.source: files`), whose directory must hold exactly one. Keep exactly one entry under `config.chatConnections`. With
  `config.source: crds` a cluster may hold many: the broker serves its own, if it has one, and those of the namespaces it admits, so this message does not occur.
  A broker that is running does not exit for it. A reload whose directory holds other than the ChatConnection it started with is refused,
  and the log says `config reload failed; keeping the last good snapshot` with `the directory holds the ChatConnections [...], and the files route serves the ChatConnection it started with, ...`
  ([Which ChatConnections a broker serves](../explanation/config-routes.md#which-chatconnections-a-broker-serves)).
- `ChatConnection agent-kourier/slack was not found: AGENTKOURIER_CHAT_CONNECTION names the one connection this broker serves, and it must exist`:
  the custom resource route, with an own connection. The ChatConnection that `config.chatConnection` names, the broker's own, is not in the cluster. Apply it, or name the one that exists. The pod
  restarts until it does, and starts at the next restart after it exists. `ChatConnection agent-kourier/slack is invalid` says why instead, in the
  same way as the files' `load config` problems below. A broker with no own connection has no such start failure: an admitted namespace that holds no ChatConnection yet is not an error.
- `the custom resource definitions are not installed`: the custom resource route, and the CRDs are not in the cluster. Install them first, as in
  [Move the config between a ConfigMap and custom resources](migrate-config-source.md#1-install-the-crds-still-on-the-configmap-route).
- `AGENTKOURIER_CONNECTION_NAMESPACES is set and names no namespace (only commas and spaces): unset it, or name the namespaces`: the admission list
  holds nothing but commas and spaces. Read as no list, it would make a broker with no own connection and no selector serve the ChatConnections of
  every namespace, which is not what a list says. So the broker refuses it, with an own connection too. The chart does not render this (its values
  schema refuses an empty item), so it comes from `extraEnv` or a Deployment of your own. Name the namespaces, or unset the variable. No list is
  the broker's own connection alone, or, with no own connection and no selector, every namespace
  ([A broker with no connection of its own](team-slack-app.md#a-broker-with-no-connection-of-its-own)).
- `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR` followed by what is wrong with it, and `(its value is not shown)`: the selector is not a label selector the
  broker can read. The chart renders the variable as JSON from `config.connectionNamespaceSelector`, and its values schema refuses most of these before
  it renders, so a selector in `extraEnv`, or a Deployment of your own, meets them here. Fix the selector, or unset it for no selector. The message
  never quotes the value, a label or a field name. What it says:
    - `is not JSON; want a LabelSelector as a JSON object, such as {"matchLabels":{...}}, or {} for every namespace`, `has more after the selector; want one JSON object`,
      and `is not a JSON object; want a LabelSelector, or {} for every namespace (unset it for no selector)`: the value is not one JSON object. `null`,
      a list or a quoted string is refused; an empty value is no selector.
    - `has a field that a LabelSelector does not have; want matchLabels and matchExpressions, whose items have key, operator and values (names are case-sensitive)`,
      `has a field twice`, and `does not have the shape of a LabelSelector; want matchLabels an object of strings and matchExpressions a list of objects`:
      the object is decoded as the API server decodes one, so a misspelt field (`matchlabels`: names are case-sensitive), a field or a label given twice,
      or a label value that is not a string (`true` where `"true"` belongs) is refused.
    - `matchLabels holds a key or a value that is not a valid label key or value`,
      `matchExpressions item 1 has an operator that is not In, NotIn, Exists or DoesNotExist`, and
      `matchExpressions item 1 is not a valid requirement: its key or a value is not a valid label key or value, or its values do not suit its operator (In and NotIn need at least one, Exists and DoesNotExist none)`:
      Kubernetes' own rules for a label selector. The number is the item's place in `matchExpressions`, from 1.
    - `is not a valid label selector`: the selector as a whole fails those rules.
- `N outbox rows and M button presses were written before connections were recorded, and this broker has no ChatConnection of its own to give them to: set config.chatConnection (AGENTKOURIER_CHAT_CONNECTION) to the ChatConnection that served them, let the broker start once, then unset it`:
  a broker with no own connection became the leader on a store that holds rows written before migration 0029 recorded connections, or by an older image after a rollback. They have no connection, and an own
  connection is what gives them one. Do what the message says: set `config.chatConnection` to the connection that served them, upgrade, wait for the leader to log `store: gave the rows written before connections were recorded to this broker's own connection`,
  and unset it again. The message holds the two counts and no row. It ends the leader's start, so it comes after `ready` in the log. With Postgres, only a replica that has won the lease makes the check.
- `AGENTKOURIER_CHAT_CONNECTION is not namespace/name (its value is not shown)`, `ChatConnection is not a namespace that is a DNS-1123 label and a name that is a DNS-1123 subdomain ...`,
  `is set with AGENTKOURIER_CONFIG_SOURCE=files, which serves the one ChatConnection of its directory: unset it`, and
  `AGENTKOURIER_CONFIG_SOURCE is "...", want files or crds`: the variables disagree. The chart sets them from `config.source` and
  `config.chatConnection`; check `extraEnv` for one of your own.
- `AGENTKOURIER_CONNECTION_NAMESPACES item 2 is not a namespace name` (the position among the comma-separated items, never the value), and `AGENTKOURIER_CONNECTION_NAMESPACES is set with AGENTKOURIER_CONFIG_SOURCE=files`
  or `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR is set with AGENTKOURIER_CONFIG_SOURCE=files`: the admission list has an item that is not a DNS-1123 label (no wildcard), or the list or the selector is set on the files route, which serves the one ChatConnection of its directory. The chart sets them from `config.connectionNamespaces` and `config.connectionNamespaceSelector`, and refuses a non-empty list, or any selector, `{}` included, with `files` while it renders.
- `ChatConnection agent-kourier/slack is in Slack HTTP mode, and the broker has no chat listener for Slack to send to: set AGENTKOURIER_CHAT_LISTEN`:
  the broker's own connection sets `spec.slack.mode: http`, and the broker opens no chat listener, so Slack would have nowhere to send.
  Every replica refuses it, a standby too. Set `chatListener.enabled: true` in the chart's values (it sets the variable), or put the connection
  back in Socket Mode. A team connection in HTTP mode on such a broker does not stop it: that connection is not started, and the log has a
  WARN, `the ChatConnection cannot be started`, that names it and gives the same reason.
- `the leader label cannot be written on the pod agent-kourier/agent-kourier-6d9f-x2k4p: the broker needs patch on pods in its namespace, and
  AGENTKOURIER_POD_NAMESPACE and AGENTKOURIER_POD_NAME must name its own pod`: with the chat listener, the first write of the leader label
  (its removal, as the replica starts) was refused as forbidden, or for a pod the API server does not have. No retry mends either. The ERROR line
  `writing the leader label of the pod failed; trying again` just before has the API server's answer in full.
  Forbidden is the Role `<fullname>-leader-label` missing (`rbac.create: false`, or a Role of your own without `patch` on `pods`), or the chart's
  admission policy refusing the write. The policy's message says which rule, such as the pod not being the one the broker's token is bound to.
  That rule is what `AGENTKOURIER_POD_NAME` or `AGENTKOURIER_POD_NAMESPACE` set by hand to another existing pod meets.
  A pod not found is a name or namespace of a pod that does not exist. The chart sets both from the downward API. Without the chart's policy
  (`rbac.create: false`, with a Role of your own), a name set to another existing pod is not refused: that pod is labeled, and the chat Service
  sends it Slack's requests.
- `ChatConnection agent-kourier/slack: read botToken of Secret agent-kourier/slack:` (or `appToken`, or `signingSecret` in HTTP mode): the
  key is in the Secret but its value is empty. `kubectl create secret --from-literal=botToken="$SLACK_BOT_TOKEN"` stores an
  empty value when the variable is not set in that shell. Check that both variables are set, and replace the Secret as
  for [code 1](#the-pod-exits-with-code-1).
- A variable's name, its value and what it wants, such as
  `AGENTKOURIER_AUDIT_RETENTION is "1h", want keep, or a duration of at least 24h0m0s such as 8760h`. The chart sets these
  variables from its values (`auditRetention` here) and from `extraEnv`: fix the value there.

With the files route, a misspelt field, or a Secret that is missing or lacks a key, also exits 2, with `load config` after
`the broker cannot be wired:`. See [The pod exits with code 2 and the error says `load config`](#the-pod-exits-with-code-2-and-the-error-says-load-config).

With custom resources neither stops the broker, except the broker's own ChatConnection (above) when it has one. A bad
object is left out and says so in its status (see [A Binding is not accepted](#a-binding-is-not-accepted)).

## The pod exits with code 3

The API server refused the pod access to Secrets, or, with `config.source: crds`, to the custom resources. The pod reads
each Secret its config names through an informer of its own. What a refusal does depends on the route:

- **Files (`config.source: files`).** A `forbidden` or `unauthorized` answer for any Secret the config names ends the start at
  once with `the API server denied access to Secrets` and exit code 3. The same answer for a Secret that a later config change names does not
  stop the pod. That reload fails with the same message, the log says `config reload failed; keeping the last good snapshot`, and the last good
  config stays in force.
- **Custom resources (`config.source: crds`).** A refusal ends the start with exit code 3 only for the Secrets the broker itself needs (the
  connection's tokens and the Postgres DSN's), for the list of the custom resources, and, with a connection namespace selector that matches by
  label, for the list or watch of namespaces (`namespaces: the ServiceAccount needs list and watch on namespaces, which the connection namespace selector reads`).
  The chart grants that last one with the selector. With `rbac.create: false`, add `list` and `watch` on `namespaces` to your ClusterRole.

    A Secret that a team's Binding or AgentBackend names, and that the ServiceAccount may not read, stops nothing and fails no reload. The
    Binding stays served, and the log says its `BackendReachable` condition is false with the reason `CredentialsUnreadable`. The
    condition's `message` names the Secret when it is in the Binding's namespace, and says that Agent Kourier's ServiceAccount needs `list`
    and `watch` on it.

    The fix is a grant for that Secret. Either the team that owns the Secret makes a Role and RoleBinding in the Secret's namespace for the
    ServiceAccount ([Let a team add its own Binding](migrate-config-source.md#let-a-team-add-its-own-binding) has the two commands), or the
    platform team sets `rbac.secretNames` in the chart's values (namespace to Secret names).

Check the grant as the pod's ServiceAccount:

```sh
kubectl auth can-i list secrets -n agent-kourier --as system:serviceaccount:agent-kourier:<serviceaccount>
kubectl auth can-i watch secrets -n agent-kourier --as system:serviceaccount:agent-kourier:<serviceaccount>
```

A Role that names its Secrets (`resourceNames`, which the chart writes with `config.source: crds`, or you write yourself with `rbac.create: false`) answers `no` to
those two. Ask about one Secret instead:

```sh
kubectl auth can-i list secrets/<secret-name> -n agent-kourier --as system:serviceaccount:agent-kourier:<serviceaccount>
kubectl auth can-i watch secrets/<secret-name> -n agent-kourier --as system:serviceaccount:agent-kourier:<serviceaccount>
```

The chart grants `list` and `watch` in each namespace that holds a Secret the config names, and `rbac.secretNamespaces` adds more.
With `config.source: crds` it grants them for the Secrets named. That grant also names the broker's own ChatConnection's Secret, if it
has one, and takes `rbac.secretNames` for the other ones the chart cannot see.

A `config.existingConfigMap` whose Secrets are outside the release namespace needs `rbac.secretNamespaces`. The chart cannot read the
ConfigMap to find the namespaces, and grants only the release namespace when it finds none. With the AX add-on on, it does not grant
the release namespace that way: list the broker's Secrets there in `rbac.secretNames`, or the broker cannot read them.

## The pod exits with code 2 and the error says `load config`

```text
agent-kourier: bootstrap: the broker cannot be wired: load config: binding-my-binding.yaml#1 Binding agent-kourier/my-binding: spec.chat.chanel: unknown field
binding-my-binding.yaml#1 Binding agent-kourier/my-binding: spec.chat.channel: required
```

This is the files route (`config.source: files`): one resource file did not load, so none did. Each problem is on a line of its own: the file and the number of the document in it, the
resource, the field, and what is wrong with it. With a ConfigMap the chart writes, the file is named after the
resource's kind and name. The usual problems:

- `unknown field`: a misspelt or misplaced field. The chart passes each `spec` through as written, so `helm lint` and
  `helm template` accept it, and it shows only here, as a pod that restarts in a loop. (With custom resources the API server refuses
  it when Helm applies it: see [Unknown fields](../explanation/config-routes.md#unknown-fields).)
- `required`, or a value that does not match its pattern, such as a channel name where the channel ID belongs.
- `not found` on a reference: a Binding's `connectionRef` or `backendRef` that names no resource, or a Secret that
  does not exist in that namespace.
- `has no key "botToken"` (or `appToken`, or `signingSecret` in HTTP mode): the Slack Secret exists, but not with the key names of the
  connection's mode. They are case sensitive.
- `spec.slack: unknown field` on a ChatConnection: the broker is from a release before Slack HTTP mode, and the values are of a later one.
  Upgrade the chart, and the broker with it, before a ChatConnection sets `spec.slack.mode`
  ([Upgrade](upgrade.md#upgrade-to-the-release-that-serves-slack-over-http)). On custom resources, once the later release's CRDs are
  installed, such a broker ignores the field instead, runs the connection in Socket Mode, and for its own connection exits with
  ``read appToken of Secret ...`` (code 2, above) when the Secret holds the keys of HTTP mode. The CRDs of the earlier release do not have the field either, so the API server refuses it there (or drops it, for a client that does not ask for strict field validation).

The line is cut after 300 bytes, so with several problems you may see only the first. For the problems in the files
themselves, run `agent-kourier dry-run` against the rendered values, as in
[Check the values before you install](install-with-helm.md#check-the-values-before-you-install).

The dry run prints every problem in full and needs no cluster. It does not check references or Secrets, so for those, read the
names in the error against `kubectl -n agent-kourier get secret`.

## The pod exits with code 4 and never becomes ready

```
agent-kourier: bootstrap: start the secret resolver: secret caches for [agent-kourier/slack-main] are not synced: context deadline exceeded ...
```

The pod cannot reach the Kubernetes API server, so the informers never sync and the wait ends at its deadline. The list names
the Secrets whose caches did not sync. A refused grant looks different: it exits 3.

The usual cause is the NetworkPolicy, on Cilium. The chart asks for the control plane's address
in `networkPolicy.kubeApiServer.cidrs` and renders it as an `ipBlock`, which works on kind.

By default Cilium does not match a node address that way: it treats the API server as the
`kube-apiserver` entity. The `policy-cidr-match-mode` setting in `cilium-config` changes that,
and it can be empty on a new install. Add a policy that allows the entity:

```yaml
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata:
  name: agent-kourier-kube-apiserver
  namespace: agent-kourier
spec:
  endpointSelector:
    matchLabels:
      app.kubernetes.io/name: agent-kourier
  egress:
    - toEntities:
        - kube-apiserver
```

It adds to the chart's policy, so DNS, Slack and the agent stay fenced as before.

To confirm before you change anything, run two throwaway pods in the namespace. Give one the
pod labels of the Deployment, `app.kubernetes.io/name: agent-kourier` and
`app.kubernetes.io/instance: <release>`, because the chart's policy selects on both. Give the
other no labels.

Both call `https://kubernetes.default.svc/version`. The labelled pod times out
and the unlabelled one gets a 200. Only a policy does that.

## The thread says "I can't reach the agent right now, and I'm trying again."

Agent Kourier could not connect to the agent, or the send failed, and it is retrying with
backoff. The pod log has the reason in the `error` field of `session turn failed`. Find the
text below in it.

### `agent card lists no JSON-RPC interface`

The agent's card offers no JSON-RPC transport that Agent Kourier can use. There are two
causes.

- The agent serves an A2A 0.3 card, which has a `url` and a `preferredTransport` and no
  `supportedInterfaces`, and the image is older than the one that reads 0.3 cards. kagent
  0.9.x does this. Use a newer image that reads A2A 0.3 cards.
- The card lists only other transports, gRPC or REST. Agent Kourier uses JSON-RPC.

### `HTTP 307 Temporary Redirect`

The agent's router redirects a POST to the same path with a trailing slash, as the kagent 0.9.x installs this was
written against did. Write the slash on the AgentBackend's `url`: the `a2a` dialect sends to the URL exactly as written.

Agent Kourier follows no redirects, because a redirect could carry the Binding's token somewhere else.

### `HTTP 401` at the card fetch

The front door refused the Binding's token. Check the Secret named by `identity.tokenSecretRef` and the front door's own
configuration.

A send is not retried. The thread gets "This request failed, and I won't try it again" with the detail that the agent's
front door refused the Binding's credentials. The log's `session turn failed` line carries the reason, and
`agentkourier_credential_rejections_total` counts it.

An HTTP 403 on an A2A call, after the card was fetched, is handled the same way.

A lookup before a resend goes differently: it is not counted, the Secret is not read again, and the lookup is retried. The
thread says "I can't reach the agent right now, and I'm trying again", and the turn fails as unreachable after 15 minutes.

### `HTTP 403` at the card fetch

The agent does not exist, or does not permit the Binding's identity. Check the Binding's `agent.name` and
`agent.namespace`, then the rules that let the Binding's identity use the agent, in kagent and in the front door.

kagent 1.0.0-alpha5 answers both with 403, so a misspelt `agent.name` or `agent.namespace` in the Binding gets this
status. kagent 0.9.x answers an unknown agent with 404.

A send is not retried. The thread gets "This request failed, and I won't try it again" with the detail that the agent was
not found, or does not permit the Binding's identity, and the log's `session turn failed` line carries the reason. Other
requests go differently:

- An answer by a button leaves the pause open, and the thread is told the answer could not be delivered.
- A typed answer to a question on the `a2a` dialect waits and is tried again, with nothing said in the thread.
- A task already under way is not followed again, and the thread is told the agent refused to continue it. After a restart
  with a reply queued behind that task, recovery asks about the reply first and keeps asking, with nothing said in the thread.
- A lookup before a resend is retried, because the agent may already have the turn. The thread says "I can't reach the agent
  right now, and I'm trying again", and the turn fails as unreachable after 15 minutes. A turn held behind a task of the
  session, or one this process knows the agent took and did not record, is retried with no limit.

None of these is counted as a rejected credential.

### The host does not resolve, or the connection times out

Check the Service name first, with `kubectl get svc -n <namespace>`. Argo CD names the Helm
release after the Application, so an Application called `my-kagent` produced
`my-kagent-controller`, not `kagent-controller`. Then check the egress rule:
the chart's NetworkPolicy allows the agent only through `networkPolicy.extraEgress`.

## The thread says "The agent answered with an error, and I'm trying again."

Agent Kourier reached the agent, and the agent answered the send with a JSON-RPC error, such as `-32603`, before it named a
task. It may have started the work and failed on the way back, so the turn is
[looked up where it can be](../explanation/delivery.md#turns-that-may-run-twice), and sent again after a backoff. This message comes
after the second failure in a row.

The third send that the agent answers with an error fails the turn, since the agent may run it at each send. The thread gets
"This request failed, and I won't try it again" with the detail that the agent answered with an error, the turn is counted in
`agentkourier_turn_outcomes_total` with the outcome `agent_error`, and the next message of the thread is sent. That is about 3
seconds after the first error if the agent answers each send at once, and later if it works before it fails, or says it is busy
between. Until then a start of a trigger holds its place in the trigger's `rateLimit.maxConcurrent`, so with `1` every other
start is stopped for as long. A lookup that the agent answers with an error sends nothing, and is tried again for 15 minutes
before the turn fails the same way.

Neither the thread nor the log shows the agent's error text, which may hold what the model said or a credential. The `error` of
`session turn failed` names only the kind of error. The cause is in the agent's own log.

## The log says `slack connection ended; connecting again`

Agent Kourier lost its Socket Mode connection to Slack, or could not open one, and runs the connection again after a wait. While
this goes on, `agentkourier_chat_connected` is 0 for that connection and no event reaches Agent Kourier. Whether Slack sends an
event again that it could not deliver in the meantime is Slack's, and this page cannot tell you.

The line's fields:

- `after` is that wait (nanoseconds, in the JSON log).
- `error` says why. `slack socket mode connection attempt failed: ...` is an attempt to open the connection that failed (Slack could
  not be reached, or refused the call). `slack auth.test call: ...` is the check of the bot token at the start of the run.
- `connection` is the ChatConnection as `namespace/name`. The `slack: socket mode` lines have it too, so that the lines of two
  connections can be told apart.

The broker does not stop trying. A connection comes back within about a minute of Slack being reachable again, or, if Slack's
answer was a rate limit, after the Retry-After that Slack names, up to 5 minutes. If it does not, look for the cause in `error`:
egress, DNS or a proxy between the pod and `slack.com`, or Slack itself.

The waits start at 1 second and double up to 60 seconds, each cut at random by up to half.
[Limits](../reference/limits.md#run-the-broker) has the numbers.

A refresh that Slack asks for is not this line: it logs `slack: socket mode reconnecting` at INFO and connects again at once. A token
that Slack rejects is not this line either. The broker's own connection, if it has one, exits with code 1
([The pod exits with code 1](#the-pod-exits-with-code-1)), and a team connection stops.

## The mention gets no reply and the log shows no `session turn started`

Agent Kourier never saw the message. Check, in this order:

1. The bot is a member of the channel. An invite is separate from the app being installed.
2. The Binding's `chat.channel` is the channel ID (`C…`; `G…` for an older private channel), not the name.
3. The app subscribes to `app_mention`, `message.channels` and `message.groups`, and Socket
   Mode is on; or, for a connection with `spec.slack.mode: http`, Socket Mode is off and the Events request URL is the
   connection's, verified by Slack ([below](#slack-cannot-verify-the-request-url)).
4. In Socket Mode, only one process uses the app token. A second consumer receives a share of the events. That includes a second ChatConnection of the same Slack app: one broker serves the older and
   not the younger, whose Bindings say `ConnectionNotServed` ([Two connections of one Slack app](team-slack-app.md#two-connections-of-one-slack-app)).
   The `slack: socket mode connected` line has a `num_connections` field. A fresh start
   can read 8 with no other consumer and replies still arriving, so treat a
   number above 1 as a reason to look and not as proof.

## A webhook delivery or a bot's post starts nothing

The broker took it, and no turn started: a webhook connection answered `200`, or the bot's post raised
`agentkourier_trigger_unmatched_total`. Run the same input through the Binding on your machine with
`agent-kourier try`: a webhook delivery's body with `--body`, and with `--header` each header that a field of the
connection reads (copy both from the service's delivery log); a bot's post as Slack's API returns it, also with
`--body`. The report names the step that dropped the event, or each trigger's rule that turned the input away, and the
value it was tested against. Its `outcome` line says in one word what the input came to, such as `excluded` or
`unmapped` ([Try a sample before you go live](try-a-sample.md)). Each status and reason a webhook
connection answers is in [When nothing happens](receive-webhooks.md#when-nothing-happens).

## Slack cannot verify the request URL

Slack checks an Events request URL by sending a `url_verification` request to it. Agent Kourier answers it with its challenge once the
signature holds, but only on the replica that leads, while it runs the connection. Go along the path from Slack to the broker:

1. **The broker serves the connection.** The leader's log has `the chat listener serves the connection` with the `path`, such as
   `/chat/slack/agent-kourier/slack`. The URL in Slack must end in that path exactly: the namespace and name are the ChatConnection's.
   No such line means the leader does not run the connection: it is not in HTTP mode, it is not served (its Bindings say why), or the
   broker has no chat listener (exit code 2, [above](#the-pod-exits-with-code-2)).
2. **A pod carries the leader label and is Ready.** The chat Service selects the pod labeled `agentkourier.dev/role=leader`:

    ```sh
    kubectl -n agent-kourier get pods -l agentkourier.dev/role=leader
    kubectl -n agent-kourier get endpointslices -l kubernetes.io/service-name=agent-kourier-chat
    ```

    No such pod, or no ready endpoint, means no replica leads yet, or the leader's label write keeps failing
    (`agentkourier_leader_pod_label_writes_total{result="failed"}`, and an ERROR `writing the leader label of the pod failed; trying again`),
    or the pod is not Ready ([below](#readyz-fails-on-leader-label)). `agent-kourier-chat` is `<fullname>-chat`.
3. **The request reaches the chat listener.** On the leader, `agentkourier_chat_listener_requests_total` grows with each attempt. If it does
   not, the request stops before the pod: the host's DNS, the certificate, the Ingress (it sends only the prefix `/chat/`), or the
   NetworkPolicy, which admits only `networkPolicy.chatFrom` to the chat port. `not_found` is a path that is not
   `/chat/<platform>/<namespace>/<name>`, and `no_route` (503) is a connection that does not run on that replica. On the leader, the requests to
   a connection it serves carry `connection="<namespace>/<name>"`, whether the connection runs or not. A request URL that names a connection
   the leader does not serve, such as one with a misspelt namespace, is counted under `connection="unknown"` with `platform="slack"`:

    ```promql
    sum by (outcome, connection) (increase(agentkourier_chat_listener_requests_total{platform="slack"}[15m]))
    ```
4. **The signature holds.** `agentkourier_slack_http_requests_total{outcome="challenge"}` counts a check answered (once the connection's
   first run has started; one before is answered and not counted). `bad_signature` or `stale` (401) is the next section.

## Slack's requests are answered 401

`agentkourier_slack_http_requests_total` says which:

- `bad_signature`: the signature is not the one the connection's `signingSecret` makes, or the signature or timestamp header is missing.
  The usual cause is the signing secret of another app, or a value copied incompletely; the Secret must hold the **Signing Secret** of
  the app whose request URL this is, not its client secret or a token. Something between Slack and the broker that changes the body
  (a proxy that re-encodes it) or drops the `X-Slack-*` headers fails it too, since the signature covers the exact bytes.
- `stale`: `X-Slack-Request-Timestamp` is more than 5 minutes from the broker's clock, either way. Check the clock of the node the leader
  runs on. A request replayed later than that is refused the same way.

The broker's own connection reads its Secret when it starts: after you fix the Secret, restart the Deployment. A team connection restarts
by itself when its Secret changes.

## Slack's requests are answered 503

A 503 tells Slack to send the request again. Which part answered it says why:

- **Nothing in Agent Kourier counted it.** The chat Service had no endpoint: no replica leads, during a takeover or a SQLite rollout, or
  the leader's pod lacks the label or is not Ready. Whatever is in front of the Service, your Ingress controller or load balancer,
  answered it. See
  [High availability](../explanation/high-availability.md#slack-in-http-mode) for how long a takeover takes.
- **`agentkourier_chat_listener_requests_total`**, with `Retry-After`. The leader counts a request under the connection's name in
  `connection` while it serves the connection, running or not; a standby, and the leader for a connection it does not serve, count it under
  `unknown`:
    - `no_route`: the connection does not run on that replica. A standby answers so, and so does a leader whose connection is not
      started, has stopped (its credentials rejected, say) or is not served. A standby should get none: if it does, something other than
      the chart's chat Service sends requests to every pod.
    - `busy`: 32 requests were already being handled, or the bodies being read filled the listener's 32 MiB. A steady count means the
      handlers are slow to answer, or many clients send at once ([Limits](../reference/limits.md#run-the-broker)).
- **`agentkourier_slack_http_requests_total`**, from the Slack adapter of the connection:
    - `not_running`: the connection's run is not taking requests, as between two attempts to start it (its `auth.test` failed: the log
      has `slack connection ended; connecting again`).
    - `shed`: the adapter's lanes were full (`agentkourier_slack_events_shed_total` says which bound).
    - `withheld`: the broker did not take the event or the press (a WARN `slack: message not taken; left unacknowledged for Slack to send again`,
      or `slack: interaction not taken; left unacknowledged`, says why), or `timeout`: it had not taken it within 2 seconds.

## `/readyz` fails on `leader-label`

```text
not ready: leader-label: the leader label of the pod has not been written yet; it may still be on from an earlier process
```

With the chat listener, every replica takes the leader label off its own pod as it starts, and is not ready until a write of the label
has succeeded. Until then it is in no Service, the health and metrics Service included, and a rolling update on Postgres waits for it.

The log has an ERROR for each failed write, `writing the leader label of the pod failed; trying again`, with the API server's answer, and
`agentkourier_leader_pod_label_writes_total{result="failed"}` grows. The writes are tried again, up to every 30 seconds, for as long as
the broker runs.

A patch that times out or gets a server error is the API server, or something in front of it, that answers reads and
not this write. A write refused as forbidden, or for a pod that does not exist, fails the start instead ([exit code 2](#the-pod-exits-with-code-2)).

## A Binding is not accepted

With the config read from custom resources, `kubectl get akbinding -A` shows `False` in `READY` and `Accepted:<reason>` in `REASON`. This is
the broker saying that it did not take the Binding as you wrote it. [Binding status](../reference/binding-status.md) explains the conditions. Read the
reason and its message, which names the field:

```sh
kubectl -n team-a get akbinding team-a-chat -o yaml
kubectl -n agent-kourier logs deploy/agent-kourier | grep 'config: '
```

The log of the leader, which the operator reads, has `config: a Binding is not accepted as written` with the `reason` and the `problem`.
For an AgentBackend or ChatConnection that is invalid, it has `config: an object is refused`.

`agentkourier_config_binding_rejections{reason="..."}` counts the Bindings in each reason, `ConnectionNotServed` included. Only the
leader's series says it: a standby says 0, so read the leader's or sum over the replicas. `agentkourier_config_invalid_objects{kind="..."}`
counts the invalid objects.

With the files route none of this applies: a problem in one resource stops the whole config, as in
[The pod exits with code 2 and the error says `load config`](#the-pod-exits-with-code-2-and-the-error-says-load-config).

A Binding with no status at all, and empty `READY` and `REASON` columns, is either new (the broker writes its status within about 10 seconds)
or names a ChatConnection that exists and that no broker serves, so nothing reads it.

Point its `connectionRef` at a connection a broker serves. That is the one in that broker's `AGENTKOURIER_CHAT_CONNECTION` (a broker may
have none), or one in a namespace the broker admits: on its `config.connectionNamespaces`, or with labels that match its
`config.connectionNamespaceSelector`. A broker with no own connection and neither of them admits every namespace.

A team's own ChatConnection is in that state until the platform team admits its namespace
([Let a team bring its own Slack app](team-slack-app.md#3-the-platform-team-admits-the-namespace)). For a namespace that should match a
selector, see [A team's connection is not served on a label selector](#a-teams-connection-is-not-served-on-a-label-selector).

No metric counts such a Binding: this broker leaves it to the broker that serves its connection, and cannot tell whether one does.

A Binding that is refused after an edit keeps running as it was: `message` says `serving generation 1`, and the other conditions describe that
generation, while `Ready` is `False` with `Accepted:InvalidSpec` (or `Accepted:InvalidPlatformID` or `Accepted:UnsupportedOnPlatform`, for a
generation that its ChatConnection's platform does not take). A Binding with no earlier generation to serve is not served at all.

| `reason` | What happened | What to do |
|---|---|---|
| `InvalidSpec` | The Binding fails a check of the broker. `message` names each field and the problem, for example `spec.chat.triggers[1]: duplicate of spec.chat.triggers[0]`. | Fix the field. The next apply is a new generation and is checked again. `kubectl apply --dry-run=server` catches what the schema checks, and the rules only the broker has (see [What is checked, and where](../explanation/config-routes.md#what-is-checked-and-where)) show only here. |
| `BackendNotFound` | `spec.agent.backendRef` names an AgentBackend that does not exist: `AgentBackend team-a/nope not found`. | Check the name, and the namespace, which defaults to the Binding's. |
| `BackendRejected` | The AgentBackend it names is invalid. If it had a good generation, that one is what runs, and `message` says which. | Fix the AgentBackend. In your own namespace `message` carries its problems. For one of another namespace it does not, so ask its owner. |
| `ConnectionNotFound` | `spec.chat.connectionRef` names a ChatConnection that does not exist. No broker owns the Binding, so the leader of any broker that sees it writes this. Or `spec.chat.report.connectionRef` names one that does not exist, or that this broker does not read. | Check the name and the namespace. If a report's connection exists, ask the platform team whether the broker admits its namespace, and whether it is past the 16 chat connections the broker serves. |
| `ConnectionRejected` | The ChatConnection it names is invalid, as for `BackendRejected`. | Ask the owner of the ChatConnection. |
| `ConnectionNotServed` | `spec.chat.connectionRef` names a ChatConnection that exists, and this broker does not serve it: it stopped serving it, it serves at most 16 chat connections and left this one out, or the connection is a second connection of a Slack or Microsoft Teams app that an older one uses. `message` says which. | Ask the platform team whether another broker serves the ChatConnection, or whether its namespace is meant to be served here. For a second connection of an app, see [Two connections of one Slack app](team-slack-app.md#two-connections-of-one-slack-app). A broker that does serve it writes its own status over this one. After a restart or a change of leader, this status can appear for up to about 10 seconds over a Binding that another broker serves, until that broker writes its own words again. |
| `NamespaceNotAllowed` | The AgentBackend or ChatConnection is in another namespace and its `allowedNamespaces` does not list the Binding's. The answer is the same whether the object is valid or not. | Ask the owner to list your namespace, or use an object of your own. |
| `AgentNamespaceNotAllowed` | The AgentBackend it names sets `agents`, and `spec.agent.namespace` is not a namespace it allows: `spec.agent.namespace: AgentBackend team-a/kagent does not allow agents in namespace kagent`. The Binding is not served. The limit applied is that of the AgentBackend generation being served, which is an older one if the latest is invalid, and `message` then says so. | Name an agent in a namespace the AgentBackend allows. If the agent is in the Binding's own namespace, ask the owner to set `agents.sameNamespace: true`; otherwise ask the owner to list the agent's namespace in `agents.namespaces`. |
| `InvalidPlatformID` | A chat ID that the schema takes does not fit its ChatConnection's platform: it has the shape of another platform's ID and not this one's, or it has this platform's shape and is longer than this platform's cap (on Slack, a channel or a bot ID over 32 bytes: `spec.chat.channel: is 33 bytes, longer than the 32 byte limit of a channel ID on Slack, …`). For example, `spec.chat.channel: "19:a1b2c3d4e5f6@thread.tacv2" is not a channel ID on Slack, the platform of ChatConnection team-a/slack: use the channel's ID, such as C0123456789 (G… for an older private channel), not its name (see https://agentkourier.dev/reference/platforms/)`. The API server and the broker's load hold each chat ID to Slack's or Microsoft Teams' shape. The exception is the channel of a Binding whose triggers are all `webhookEvent`, which they hold to a webhook channel's. A value with none of those shapes, such as a channel's name `general`, or one past the field's cap, is refused by the API server when it is applied, and by the load on the files route. A `webhookEvent` Binding with the channel `acme/widgets` on a Slack connection has this reason too. The last good generation, if there is one, stays served. | Write the ID that `message` asks for. [What each platform supports](../reference/platforms.md#chat-ids) has each platform's shapes. |
| `UnsupportedOnPlatform` | The Binding asks for a feature, a trigger type or an output that the platform of its ChatConnection does not serve, and `message` names the field and what to change. Slack serves every feature that the broker checks, so a Binding of Slack's triggers on Slack never has it; on a teams connection `interactions.approverGroups` has it. On a webhook connection: `chat.output` left out or `live` (the default) or `final`, where only `none` is taken; a trigger that is not `webhookEvent` (with a webhook channel such as `acme/widgets`, the API server refuses that first); a `match` or `exclude` key that is not a field of the connection; a `promptTemplate` that reads a `text` field, or a name the connection does not have; and `interactions.askUser`, `toolApprovals` or `feedback.enabled` set. The last good generation, if there is one, stays served. | Change the field as `message` says, or use a ChatConnection of a platform that serves the feature ([What each platform supports](../reference/platforms.md#features)). For a webhook connection, see also [When nothing happens](receive-webhooks.md#when-nothing-happens) and [Triggers and output](../reference/platforms.md#triggers-and-output). |
| `ChannelConflict` | Another Binding on the same ChatConnection holds the channel. The older one holds it, by `creationTimestamp`. If that Binding is in another namespace, `message` says only `a Binding in another namespace`. When `message` starts with `spec.chat.report.channel`, a Binding of another namespace holds the channel that this one reports to: this Binding is served, and its reports are not posted. | Choose another channel. To find the holder, the operator reads the log line: it names it. [Who holds a channel](../explanation/config-routes.md#who-holds-a-channel) says how it is decided. |

## A team's connection is not served on a label selector

The platform admits namespaces by label (`config.connectionNamespaceSelector`), a team's namespace should match, and its ChatConnection is not
served: the leader logs no `serving a ChatConnection` for it, and its Bindings have no status, or the `ConnectionNotFound` written before the
connection existed.

Read what the broker was started with. The first line of its log, `config route`, has `connection_admission` (`selector`, or `list+selector`
with a list too) and `connection_namespace_selector`, the selector in Kubernetes' text form, such as `agentkourier.dev/serve=true`:

```sh
kubectl -n agent-kourier logs deploy/agent-kourier | grep '"config route"'
```

Then compare the namespace's labels with it. `kubectl get -l` takes the selector as the line writes it, and lists the namespaces it matches:

```sh
kubectl get namespace team-a --show-labels
kubectl get namespaces -l 'agentkourier.dev/serve=true'
```

- **The namespace does not have the label.** It is missing, or its key or value differs (a typo, or `True` for `true`: keys and values are
  matched exactly), or it is on another namespace. Label it: `kubectl label namespace team-a agentkourier.dev/serve=true --overwrite`. No restart is
  needed: the broker admits the namespace at its next read of the config, within about 10 seconds, and logs
  `a namespace is admitted by the connection namespace selector: its ChatConnections are served, up to the limit` with its name. A namespace that is on
  the list too gets no such line, since the list admits it already.
- **The broker has no selector.** `connection_admission` is `own` or `list`, and there is no `connection_namespace_selector` field: the values do not
  set `config.connectionNamespaceSelector`, or the change to them was not upgraded. The broker reads the selector at start: set it and upgrade. With
  `all` the broker admits every namespace already, and the cause is below.
- **The broker cannot read namespaces.** A selector that matches by label needs `list` and `watch` on namespaces, which the chart adds to its
  ClusterRole for such a selector (`{}` reads none and gets none). Without them at start the pod exits with [code 3](#the-pod-exits-with-code-3). If the
  right is taken away while the broker runs, it keeps the labels it last read, and `agentkourier_config_stale` is 1. A namespace labelled since is
  not admitted, and one whose label was removed since stays admitted. Check the right as the pod's ServiceAccount:
  `kubectl auth can-i watch namespaces --as system:serviceaccount:agent-kourier:<serviceaccount>`.
- **The namespace is admitted, and the connection is still not served.** It is past the 16 the broker serves, or a second connection of a Slack or Microsoft Teams app
  that an older connection uses: its Bindings say `ConnectionNotServed`, and `message` says which. Or it is served and has not started, because its
  Secret cannot be read: its Bindings say `ChatUnavailable`. [What the team sees in its Binding's status](team-slack-app.md#what-the-team-sees-in-its-bindings-status) has each.

## A Binding is not ready

`agentkourier_binding_ready{binding="<namespace>/<name>"}` is 0, or the leader's log has a line that starts with `binding verification:`.

The leader checks each Binding the broker serves: it fetches the agent's card, it reads the channel as the bot of the Binding's own ChatConnection, and, for a Binding that asks for tool approvals from user groups, it reads those groups. [Binding verification](../reference/metrics.md#binding-verification) says when. The result only reports: turns still run for a Binding that is not ready, and `/readyz` does not change.

The metric names the condition, and the log line has the reason:

```sh
curl -s localhost:8080/metrics | grep -E '^agentkourier_binding_condition.*status="(false|unknown)"} 1'
kubectl -n agent-kourier logs <leader pod> | grep 'binding verification:'
```

Port-forward to the leader's pod first, as in [Check the leader](high-availability.md#4-check-the-leader). A standby exports none of these series, and its log has none of these lines.

A line has `binding`, `condition`, `status`, `reason` and `detail`, and `cause` when a request or read failed, or when the answer was not an agent card. It is written when the result changes, not at each probe. If it has left the log, a restart of the leader logs each result that is not true again.

If you own a Binding and cannot read the broker's log, ask whoever runs Agent Kourier to read the `cause` of the line for your Binding. The Binding's status says only that the request for the card or the read of the channel failed, and that "the operator's log has the cause".

That is on purpose. The cause names hosts, addresses and ports, which can be another team's, so a status never carries it. The status does not say whether a name did not resolve, a connection was refused or a certificate was not trusted.

One failed probe holds the Binding at 0 until the next pass, up to about 5.5 minutes later, so a result during an agent's rollout can clear by itself. A fixed Secret or config is checked again sooner: a change starts a pass, at most one every 30 seconds.

### `BackendReachable`

| `reason` | Status | What happened | What to do |
|---|---|---|---|
| `CredentialsUnreadable` | false | The Binding's token, or a Secret behind a header of the backend, cannot be read, or the Binding requires a token and none was set. The `message` says which: the Secret `does not exist`, has `no key`, a key that `is empty`, or `holds a control character`, is `not of type Opaque`, `cannot be read: the API server denied` the ServiceAccount, with the grant it needs (only when the API server answered forbidden), or `cannot be read now; the operator's log has the cause`. It names the Secret and the key only when the Secret is in the Binding's namespace. A header's Secret in the AgentBackend's namespace, when that is another namespace, is not named: the message says only that it cannot be read, and the leader's log has the `cause`. | Do what the `message` says. For a denial, grant Agent Kourier's ServiceAccount `list` and `watch` on that Secret in the Binding's namespace. Otherwise check the Secret named by `identity.tokenSecretRef` or the header's `valueSecretRef`: it must exist, be type `Opaque` and have the key, and the value must not be empty or hold a control character, such as the trailing newline of `--from-file`. |
| `Unreachable` | false | The request for the card failed (`cause` has its error), or the backend did not answer within 8 seconds. | See [The host does not resolve](#the-host-does-not-resolve-or-the-connection-times-out). A backend that takes longer than 8 seconds to serve its card reads this too, although a turn's connect waits up to 30 seconds. |
| `CredentialsRejected` | false | The backend answered 401. It rejected the token, or the Binding has none and the backend needs one. | See [`HTTP 401`](#http-401-at-the-card-fetch). |
| `AgentForbidden` | false | The backend answered 403: the agent is not found, or not permitted for this identity. kagent's front door answers this for an agent that does not exist. | See [`HTTP 403`](#http-403-at-the-card-fetch). |
| `AgentNotFound` | false | The backend answered 404. | Check `agent.namespace` and `agent.name`, and the AgentBackend's `url`. |
| `AgentNotReady` | false | The backend answered 409. kagent's code answers this for an agent that is not ready (read from its code, not measured). | Check the agent's pod. |
| `BackendError` | false | The backend answered 5xx, or a 2xx other than 200. | Check the logs of the agent and the front door. |
| `UnexpectedStatus` | false | The backend answered a 3xx, often a redirect to a login page, or a 4xx no other reason names. Agent Kourier follows no redirects. | See [`HTTP 307 Temporary Redirect`](#http-307-temporary-redirect), and check that the `url` reaches the agent and not a login page. |
| `UnexpectedStatus` | unknown | The backend answered 408, 425 or 429, which says nothing about the agent. | Wait for the next pass. |
| `InvalidAgentCard` | false | The backend answered 200 with something that is not an agent card, such as a login page. | Check the AgentBackend's `url`. The log line's `cause` has what was wrong with the card. It can quote short parts of the card: text shaped like a token is redacted, other text is not, and a long cause is cut. |
| `StreamingUnsupported` | false | The agent's card does not advertise streaming, which Agent Kourier requires. | Turn on streaming in the agent. |
| `UnsupportedExtension` | false | The agent's card requires an extension Agent Kourier does not speak. | Make the extension optional in the agent. |
| `NoJSONRPCInterface` | false | The agent's card lists no JSON-RPC interface. | See [`agent card lists no JSON-RPC interface`](#agent-card-lists-no-json-rpc-interface). |

### `ChannelJoined`

| `reason` | Status | What happened | What to do |
|---|---|---|---|
| `NotInChannel` | false | The bot is not in the channel. | Send `/invite @Agent Kourier` in it. What Slack answers for a private channel the bot is in has not been measured: if Slack leaves out the membership flag there, that channel reads this too. |
| `ChannelNotFound` | false | The channel does not exist, or the bot cannot see it, as with a private channel the bot is not in. | Check `chat.channel`, which is an ID, then invite the bot. |
| `ChannelArchived` | false | The channel is archived. | Unarchive it, or point the Binding at another channel. |
| `MissingScope` | false | The Slack app lacks the scope to read the channel. | Add `channels:read` and `groups:read` and reinstall the app. See [Configure Slack](configure-slack.md). |
| `ChatCredentialsRejected` | false | Slack rejected the bot's token. A team ChatConnection (one that is not the broker's own) stops when any call or its Socket Mode connection finds this, and its probes make no call to Slack until it starts again. | Replace the token in the credentials Secret. The broker's own connection needs a restart of Agent Kourier; a team connection starts again by itself within about 5 seconds of Agent Kourier seeing the Secret change. |
| `ChatCredentialsChanged` | unknown | The ChatConnection's Secret holds other tokens than the ones in use, so the read was not made. | The broker's own connection: restart Agent Kourier to use the new tokens. A team connection restarts by itself within about 5 seconds of Agent Kourier seeing the change, and the reason clears at the next probe. |
| `ChatCredentialsUnusable` | unknown | The Secret, or a key of it, is gone or empty, or the Secret is of a type that is never read, so the read was not made. A running connection keeps the tokens it read. A team ChatConnection that has not started because of this is left out until the Secret can be used. | Mend the Secret. A restart of the broker's own connection fails until you do; a team connection starts, or restarts on other tokens, by itself. |
| `ChatUnavailable` | unknown | Slack rate-limited the read, did not answer in time, or the read failed (`cause` has why, such as `no_permission` or `connection refused`). Or the Binding's chat connection is not running (it has not started, or it stopped), so the bot was not asked and no call was made: `cause` is `chat: no platform is running the connection` and names it. | Wait for the next pass. If it stays, read the cause. For a connection that is not running, the leader's log has why it has not started: for a team ChatConnection, often a Secret the broker may not read yet (`kubectl auth can-i list secrets/<name> -n <namespace> --as system:serviceaccount:<release namespace>:<service account>`) or a Slack call that failed while it asked whose bot the token is. See [Let a team bring its own Slack app](team-slack-app.md#what-the-team-sees-in-its-bindings-status). |

### `ApproversReadable`

Only a Binding with `interactions.toolApprovals: true` and a non-empty `interactions.approverGroups` has this condition.

The leader reads the groups in order, one request each, and stops at the first it cannot read. So `GroupNotFound` and `GroupsUnreadable` name that group
in the `message` by its place in the list and its ID (`spec.interactions.approverGroups[1] (S0123456789)`), and another bad group is named once this one is mended. (`MissingScope` names no group: the app cannot read any.)

A press does not read this condition: it reads the groups itself, live. When that read finds the cause behind `GroupNotFound`, `MissingScope` or `GroupsUnreadable`, a person's press on a tool approval of this Binding
ends with a fixed message and decides nothing. The exception is a person in a group earlier in the list, which the check reaches first.

So until the next pass, a press can succeed while the status still shows the failure of a group fixed since. A press can also end while the status shows `True` for a group that broke since.

A press whose read fails for another cause (a rate limit, a timeout, a token Slack rejects) is kept and tried again, for up to an hour after it was recorded. Then it is given up, and the person is told to press again.

| `reason` | Status | What happened | What to do |
|---|---|---|---|
| `GroupNotFound` | false | The group does not exist, is disabled, or the bot cannot see it. On Slack that is the code `no_such_subteam`; Slack's answer for a disabled group has not been measured. | Check the ID against `usergroups.list` (see [Configure Slack](configure-slack.md#what-the-app-is-allowed-to-do)), enable the group, or take it out of the list. |
| `MissingScope` | false | The Slack app lacks `usergroups:read`. | Add `usergroups:read` and reinstall the app. See [Configure Slack](configure-slack.md). |
| `GroupsUnreadable` | false | Slack refuses the read for a reason no retry mends and the two above do not name: a workspace whose plan has no user groups (`plan_upgrade_required`), a token of a type the method does not take (`not_allowed_token_type`), a token without the permission (`no_permission`), or an Enterprise grid the method is restricted on (`enterprise_is_restricted`). `cause` has Slack's code. Which code a workspace gets for each cause has not been measured. | Read the `cause`. A workspace with no user groups cannot use `approverGroups`: remove it, or change the plan. |
| `ChatCredentialsRejected` | false | Slack rejected the bot's token. A team ChatConnection (one that is not the broker's own) stops when any call or its Socket Mode connection finds this, and its probes make no call to Slack until it starts again. | Replace the token in the credentials Secret. The broker's own connection needs a restart of Agent Kourier; a team connection starts again by itself within about 5 seconds of Agent Kourier seeing the Secret change. |
| `ChatCredentialsChanged` | unknown | The ChatConnection's Secret holds other tokens than the ones in use, so the read was not made. | The broker's own connection: restart Agent Kourier to use the new tokens. A team connection restarts by itself within about 5 seconds of Agent Kourier seeing the change, and the reason clears at the next probe. |
| `ChatCredentialsUnusable` | unknown | The Secret, or a key of it, is gone or empty, or the Secret is of a type that is never read, so the read was not made. A running connection keeps the tokens it read. A team ChatConnection that has not started because of this is left out until the Secret can be used. | Mend the Secret. A restart of the broker's own connection fails until you do; a team connection starts, or restarts on other tokens, by itself. |
| `ChatUnavailable` | unknown | Slack rate-limited the read, did not answer within the 8 seconds the read of all the groups is given, or the read failed (`cause` has why). Or the Binding's chat connection is not running, as for `ChannelJoined` above, and no call was made. | Wait for the next pass. If it stays, read the cause. |

### `AcknowledgmentShown`

Only a Binding whose `chat.acknowledgment` is enabled and names an `emoji`, on a ChatConnection whose platform has no reactions, has this
condition. It is never `True`: it is `False`, or `Unknown` with `Pending` after an edit until the next pass. A Binding on Slack never has it.

| `reason` | Status | What happened | What to do |
|---|---|---|---|
| `NoReactions` | false | The platform of the Binding's ChatConnection has no reactions, so the reaction that `chat.acknowledgment.emoji` names is never put on a message. Turns run as before. | Leave `emoji` empty, or set `enabled: false`. |

### Any condition

| `reason` | Status | What happened | What to do |
|---|---|---|---|
| `ProbeTimeout` | unknown | The probe did not end within 10 seconds. | Wait for the next pass. If it stays, check the leader's log. |
| `ProbeFailed` | unknown | The check could not tell. The line is `a probe failed`, with the error, and it is written at each probe. | Read the `error`. |

### The status of a Binding keeps changing

With the config read from custom resources, the leader writes the status of each Binding it serves, and writes it back if it differs. If something else keeps changing it, the two go on at each other once each gap, and `agentkourier_binding_status_writes_total{result="put_back"}` climbs steadily. After three put-backs in a row, each within five gaps of the one before, the leader's log says, once for the Binding, `something else keeps changing the status of a Binding, and this broker keeps putting it back`, and names it.

What else writes a Binding's status is either another Agent Kourier that serves the same Binding, or a controller of your own.

Another Agent Kourier writes it when two installs name the same ChatConnection (`AGENTKOURIER_CHAT_CONNECTION`), or admit the same namespace (on both lists, or matched by both selectors, or one of each). Each then serves that namespace's ChatConnections and writes the status of their Bindings. Each also opens Socket Mode on the app of every one of them, so Slack gives each event of the app to one of the two brokers and the other misses it, as in the warning in [Configure Slack](configure-slack.md).

A broker that serves every namespace (its `config route` line says `connection_admission` `all`) does this beside any other broker in the cluster, even one that serves its own connection alone, since it serves that connection too. Give each install its own connections and namespaces that no other install admits, and keep every namespace for a cluster with one broker, so that each serves its own Bindings.

For a controller of your own, look at the `managedFields` of the Binding (`kubectl get akbinding <name> -n <namespace> -o yaml --show-managed-fields`). The manager `agent-kourier` owns the conditions of the types `Accepted`, `BackendReachable`, `ChannelJoined`, `ApproversReadable`, `AcknowledgmentShown` and `Ready`, and any other manager that writes them is the one to stop.

A person's edit is put back once and is no fight. A controller that writes the status less often than once in five gaps stays below the three put-backs, and shows only in the metric. The numbers are on [Limits](../reference/limits.md#run-the-broker).

## An agent on kagent 0.9.x answers, but the answer can appear twice

A 0.3 agent has no task list, so Agent Kourier cannot ask whether the agent already has a turn
before it sends the turn again. After a restart that interrupted a turn, or after a send
whose outcome was unknown because the stream dropped before the first event, the turn may run
a second time and post a second answer.

For a read-only agent that wastes a model call and nothing else. An agent that changes things can do the change twice.

Slack tool approvals need `kagent-v1`, or `a2a` with kagent's human-in-the-loop extension. For any other agent, its own tool
list and the role behind its tools are the only fence on a write. See [Connect a generic A2A agent](connect-a2a-agent.md#what-works-on-this-dialect).

## `Multi-Attach error for volume` while the pod rolls

The SQLite volume is `ReadWriteOnce` and the pod's strategy is `Recreate`. The event usually
clears within a minute, while the storage driver detaches the volume from the old node. If it
persists, the volume is still attached to the old node: look at the `VolumeAttachment` for the
claim's volume.

## The agent answers, but tool calls do not show as step cards

Agent Kourier shows a tool call as a step card only when the agent marks the call as Google ADK or kagent does, on any
dialect. The mark is a data part whose metadata has `adk_type`, `kagent_type` or `kagent.dev/a2a/part-type` set to
`function_call` or `function_response`, and whose data has a `name`. An agent that reports its tool calls some other way,
or in a part without a `name`, shows none, and the answer text still renders.

The marked part must be in an artifact, or in a status update's message from the agent while the task is `working`. See
[Tool calls and results](../reference/agent-contract.md#tool-calls-and-results).

With the default `chat.progress` (`steps-and-activity`), a `Working…` card (a line in an alert thread's first post) still
appears when 3 seconds pass with no new text. See [Output](../explanation/threads-and-sessions.md#output).

## An alert thread shows no `is working…` status

Agent Kourier sets Slack's assistant status only on a turn whose reply does not stream, which on Slack is an alert
thread's, with `output: live` and `chat.progress` set to `steps-and-activity` (the default) or `activity`. A chat thread,
whose reply streams, never gets it, and neither does a Binding with `progress: steps` or `output: final`.

If Slack refused the call with a code that says the app, token or workspace cannot use the method, Agent Kourier logs this
once, at info level, with the connection (`conn`) and Slack's `code`:

```text
slack: Slack refused assistant.threads.setStatus, so threads are not shown as busy on this connection until restart
```

From then on it sets no status on any thread of that connection, and calls Slack for none, until its process restarts.
A likely cause is a missing scope: add `assistant:write` to the app's bot token scopes, reinstall the app, then restart
Agent Kourier ([Configure Slack](configure-slack.md#what-the-app-is-allowed-to-do) has the codes and what was tested).

Any other failure stops the status for that turn only, and the turn goes on. It is logged at warn level, with the error in
`err`:

```text
live: marking the thread as busy failed; the turn goes on without it
```

If taking the status off at the end of a turn fails, the warning is
`live: taking the busy mark off the thread failed; it stays until the next message in the thread`.
`agentkourier_chat_api_calls_total{operation="SetThreadStatus"}` counts the calls by outcome.

In our testing (October 2026, Slack's desktop web client; mobile not checked), Slack showed the status only to clients
that were open when it was set, and a reply the bot posted in the thread removed it. This is observed behaviour, not checked
against Slack's documentation. Agent Kourier sets the status again after each write of the message but the last, and clears it when the turn ends.

## The kagent install uses far more memory than expected

The chart's defaults run a UI, several MCP servers and ten bundled agents, about 2.3 GiB of
memory requests. Turn off what you do not use, and turn off the bundled `kagent-tools`, which
the chart binds to `cluster-admin`. See
[Connect a kagent agent](connect-kagent.md).

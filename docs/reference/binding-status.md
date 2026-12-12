# Binding status

With the config read from custom resources (`config.source: crds`), the elected leader of the broker that serves a Binding
writes the Binding's `status.conditions`. Its owner can then read what became of it with `kubectl`.

With the ConfigMap route nothing writes a status, and a Binding file that sets `status` is refused:
`status: a file may not set it, remove it`.

The field is in the [Binding reference](binding.md#bindingstatus). This page says what is in it. To act on a reason, see
[Troubleshoot an install](../how-to/troubleshoot.md#a-binding-is-not-accepted).

## What `kubectl get` shows

```sh
kubectl get akbinding -A
```

```text
NAMESPACE   NAME          READY   REASON                       CONNECTION   CHANNEL   AGE
team-a      team-a-chat   True    OK                           slack-main   C2        4m
team-a      late          False   Accepted:ChannelConflict     slack-main   C1        1m
```

- `READY` and `REASON` are the status and reason of the `Ready` condition.
- `CONNECTION` is the name of the ChatConnection that `spec.chat.connectionRef` names (not its namespace).
- `CHANNEL` is `spec.chat.channel`.
- `AGE` is the object's age.

A Binding that has no status yet shows empty `READY` and `REASON`.

## The conditions

A Binding that the broker serves has four conditions. It has five if it asks for tool approvals from user groups
(`interactions.toolApprovals: true` and a non-empty `interactions.approverGroups`). It has one more, `AcknowledgmentShown`,
only while `chat.acknowledgment` is enabled and names an `emoji` that the platform of its ChatConnection cannot show because
it has no reactions.

Slack has reactions, so a Binding on Slack never has `AcknowledgmentShown`. Each condition has `type`, `status` (`True`,
`False` or `Unknown`), `reason`, `message`, `lastTransitionTime` and `observedGeneration`.

A Binding that the broker does not serve has `Accepted` and `Ready` only. No other type is written.

| `type` | What it says | Written from |
|---|---|---|
| `Accepted` | The broker took the Binding as written. Its spec passes the broker's checks, the AgentBackend and ChatConnection it names exist, are valid and allow its namespace, and no older Binding holds its channel. | What the config source refused. |
| `BackendReachable` | A fresh fetch of the agent's card worked and the card is one Agent Kourier can use. | The leader's probe of the agent. |
| `ChannelJoined` | The bot is in the Binding's channel, which exists and is not archived. | The leader's read of the channel. |
| `ApproversReadable` | The bot can read every user group in `interactions.approverGroups`. A Binding that asks for no approvals, or for approvals from anyone, has no such condition. | The leader's read of the groups. |
| `AcknowledgmentShown` | Never `True`. `False` when `chat.acknowledgment.emoji` names a reaction and the platform of the Binding's ChatConnection has no reactions, so no message shows it. `Unknown` with `Pending` after an edit until the next pass. Any other Binding has no such condition. | What the leader knows of the platform; nothing is read. |
| `Ready` | Every other condition is `True`. | Derived. |

- `message` is one line of at most 1024 bytes, redacted, with `…` where it was cut. It is empty when the condition is `True`.

    A probe's message is a fixed sentence that never names a host, address, port or the text of another namespace's
    object, because the person who reads a status may not own what it probed. Two messages name something.
    `CredentialsUnreadable` names a Secret and a key of the Binding's own namespace, and never a Secret of another.

    `ApproversReadable` names a group of the Binding's own `approverGroups` by its place in the list and its ID.

    The leader's log has the cause (a `cause` attribute), and a status points there: "the operator's log has the cause".

- `lastTransitionTime` is when `status` last changed. A new reason or message with the same status does not move it.
- There is no `lastProbeTime`. A status that changed every few minutes would be watch traffic for everyone who watches
  Bindings, so a condition does not say when it was last probed.
  [`agentkourier_binding_probe_duration_seconds`](metrics.md#binding-verification) shows that probes still run.

### `Accepted`

`True` has the reason `OK`. `False` has one reason, and its `message` holds the problems of every reason the Binding has,
in the order below. So the reason does not depend on the order the broker listed them in.

A reason outside this set would read `Rejected`. None is written today.

| `reason` | What it means |
|---|---|
| `InvalidSpec` | The Binding fails the broker's checks, which are a superset of the schema's. [Choose a config route](../explanation/config-routes.md#what-is-checked-and-where) lists what only the broker checks. `message` names each field and what is wrong with it. |
| `BackendNotFound` | `spec.agent.backendRef` names no AgentBackend. |
| `BackendRejected` | The AgentBackend it names is invalid. If it had a good generation, that generation is what runs, and `message` says which. |
| `ConnectionNotFound` | `spec.chat.connectionRef` names no ChatConnection. No broker owns such a Binding, so the leader of any broker that sees it writes this. Or `spec.chat.report.connectionRef` names one that does not exist, or that exists and that this broker does not read: its namespace is not admitted, or it is past the 16 chat connections the broker serves. Either way the Binding is not served, and a webhook Binding's deliveries stop with its reports. `message` starts with the field. |
| `ConnectionRejected` | The ChatConnection it names, in `spec.chat.connectionRef` or `spec.chat.report.connectionRef`, is invalid. If it had a good generation, that generation is what runs, and `message` says which. If it had none, the Binding is not served. |
| `ConnectionNotServed` | For `spec.chat.report.connectionRef` it means one thing: the ChatConnection is a second connection of a Slack app that an older connection of this broker uses. The Binding is served and its deliveries run; its reports wait in the outbox, for at most `7d`, until that connection runs. For `spec.chat.connectionRef`, the Binding is not served: the field names a ChatConnection that exists and that this broker does not serve, for one of three causes. It served it before and does not now: its namespace is no longer admitted (it was taken off the list, it lost the label the selector matches, the selector changed, or a broker that admitted every namespace was narrowed to a list, a selector or its own connection alone), or it was the broker's own ChatConnection and the broker now has another or none, and its namespace is not admitted. It left it out because it serves at most 16 chat connections. Or the connection is a second connection of a Slack or Microsoft Teams app that an older connection of this broker uses, and an app is served once. `message` says which. The broker writes it when it first sees the Binding, or when its words change. It does not put it back if the status is changed, so that a broker that does serve the connection has the last word. It tells a Binding only if the ChatConnection admits the Binding's namespace (it is the connection's own, or listed in `allowedNamespaces`); to any other Binding it says nothing. Session retention keeps the sessions of the Binding, as it keeps those of a Binding that is not served for any other reason. A condition does not say which broker wrote it, so a broker cannot tell the words of another broker that serves the connection from the stale ones it exists to replace. After a restart or a change of leader, the broker that first sees a Binding of a connection it left out or stopped serving therefore writes `ConnectionNotServed` over a status that says anything else, another broker's `Ready=True` included. `Ready` is then `False` until the broker that serves the connection puts its own words back. It does so within about 10 seconds while it has a leader and its writes succeed: it checks each second, and waits 10 seconds after its last write to that Binding. After failed writes it backs off for up to 5 minutes. |
| `NamespaceNotAllowed` | The AgentBackend or ChatConnection, the one `spec.chat.report.connectionRef` names included, is in another namespace and its `allowedNamespaces` does not list this Binding's. The answer is the same for a valid object and an invalid one, so it says nothing of the object but that it exists. |
| `AgentNamespaceNotAllowed` | The AgentBackend it names sets `agents`, and `spec.agent.namespace` is neither the Binding's own namespace, with `sameNamespace: true`, nor listed in `namespaces`. The Binding is not served. `message` names the AgentBackend and the agent namespace, and nothing else of the AgentBackend's spec. When the AgentBackend's newest generation is invalid, or it was deleted and is held, `message` adds that the limit is that of the generation being served, and which generation that is. The problems of an invalid generation are added only for a Binding in the AgentBackend's own namespace. |
| `InvalidPlatformID` | A chat ID of the Binding (`spec.chat.channel`, a trigger's `from.id`, a mention's `user` or an approver group) does not have the shape of the IDs of its ChatConnection's platform, or has it and is longer than that platform's cap. The API server and the broker's load take Slack's or Microsoft Teams' shape up to the caps of the field. The exception is the channel of a Binding whose triggers are all `webhookEvent`, which they hold to a webhook channel's shape. So this is how the broker refuses a Microsoft Teams channel on a Slack connection, a Slack channel on a teams connection, a Slack channel or bot ID longer than Slack's 32 bytes (the schema takes up to 140 for a channel and 36 for a sender), and a `webhookEvent` Binding with the channel `acme/widgets` on a Slack connection. A value with none of those shapes, such as a channel's name `general`, or one past the field's cap, is refused by the API server when it is applied, and by the load on the files route. The broker refuses that generation as it refuses one with `InvalidSpec`. It keeps serving the last good generation and `message` says which (`serving generation 1`); a Binding with none is not served. `message` has one entry for each such ID, in the order of the fields, with the field, the value, the platform, the ChatConnection and the shape to use. [What each platform supports](platforms.md#chat-ids) lists the shapes. |
| `UnsupportedOnPlatform` | The Binding asks for a feature, a trigger type or an output that the platform of its ChatConnection does not serve, such as tool approvals on a platform that cannot ask for them, or a `webhookEvent` trigger on Slack. The broker refuses that generation as it refuses one with `InvalidSpec`, and serves the last good generation if there is one. `message` names the field, the platform, the ChatConnection and what to change. Slack serves every feature that the broker checks, so a Binding of Slack's triggers on Slack never has it. On a teams connection `interactions.approverGroups` has it. A Binding whose `spec.chat.report.connectionRef` names a connection that is not a Slack one has it too, and is not served, without a last good generation in its place. [What each platform supports](platforms.md#features) has the list. |
| `ChannelConflict` | Another Binding on the same ChatConnection holds the channel. The older one, by `creationTimestamp`, then by namespace and name, holds it. Or `message` starts with `spec.chat.report.channel`: a Binding of another namespace, older or not, holds the channel this one reports to. Then this Binding is served and its deliveries run, and its reports are not posted until the channel is free. |

A `message` about an AgentBackend or ChatConnection of another namespace never quotes that object's problems. A
`ChannelConflict` whose winner is in another namespace says `already bound by a Binding in another namespace`, without the
name. The log has it.

`Accepted` is `False` for some Bindings that are served: from a last good generation, or with their reports not posted
(`ChannelConflict` or `ConnectionNotServed` on a field of `spec.chat.report`). Those still have `BackendReachable` and
`ChannelJoined`, which a Binding that is not served does not, and `message` says what is withheld or which generation runs.

`Ready` is `False` with the reason `Accepted:<reason>` for a Binding that is not accepted, with `Accepted`'s message and
generation. Otherwise it is the probes' result (below), with the reason `<type>:<reason>` of the first condition that holds
it back, such as `BackendReachable:AgentNotFound`.

For about 15 seconds after a broker starts, before its prober has listed the Binding, `Ready` is `Unknown` with the bare
reason `Pending`. Then it is `BackendReachable:Pending` until the first probes end.

A Binding that an edit gives its first approver group is `Unknown` with `ApproversReadable:Pending` until the next pass
reads the group. That does not apply when `Ready` is already `False` for another reason, or already `Unknown` and Pending on
another condition (such as `BackendReachable:Pending`). So a Binding is never `Ready` on the word of a probe that did not
ask about its groups.

An edit that takes the last group away removes `ApproversReadable` from the status at the next write. Until the prober has
seen the edit, `Ready` reads `Unknown` with the reason `Pending` if the prober's `Ready` was held back by
`ApproversReadable`, rather than naming a group the Binding no longer has. After that, `Ready` does not count the condition.

### `BackendReachable`, `ChannelJoined` and `ApproversReadable`

Each has `OK` when `True`, `Pending` while its first probe has not ended, and a reason from a closed set. The reasons, what
each means and what to do are in [A Binding is not ready](../how-to/troubleshoot.md#a-binding-is-not-ready). `ProbeTimeout`
and `ProbeFailed` are the prober's own, and the same for all three.

A probe that could not tell is `Unknown` and not `False`. That covers the chat platform's rate limit or deadline, an
agent's 408, 425 or 429, and a probe that ran past the prober's own 10 seconds (`ProbeTimeout`).

A backend that does not answer is `False` with `Unreachable`. A card of more than 1 MiB is `False` with
`InvalidAgentCard`, and the probe stops reading at that size.

A Binding on a team ChatConnection (one that is not the broker's own; a broker with no own connection has only these) is
read as that connection's bot. When the connection does not run, the read is not made.

- If Slack rejected the connection's token, `ChannelJoined` is `False` with `ChatCredentialsRejected`, and so is
  `ApproversReadable` on a Binding that asks for approver groups. The connection starts again by itself when its
  credentials Secret or the ChatConnection changes.
- If its Secret is gone, empty or of a type that is never read, those conditions are `Unknown` with
  `ChatCredentialsUnusable` until the Secret can be used.
- Otherwise a connection that is not running (it has not started yet, it is waiting to learn whose bot its token is, or it
  stopped) is `Unknown` with `ChatUnavailable`, with the message that the bot was not asked. No call is made to Slack.

A rate limit, a deadline or a failed read of Slack gives the same reason. So `ChatUnavailable` alone does not say that a
connection is down. The `cause` in the leader's log does.

For `ChatCredentialsChanged`, the broker's own connection takes the new tokens at a restart of Agent Kourier. A team
connection restarts by itself, within about 5 seconds of Agent Kourier seeing the change. The reasons are listed in
[A Binding is not ready](../how-to/troubleshoot.md#a-binding-is-not-ready).

### `AcknowledgmentShown`

A message on a platform with no reactions shows no acknowledgment. The platform's own reaction is none, and a reaction the
Binding names is not put on either, since the platform would refuse it. This condition says so for a Binding that names
one, instead of saying nothing.

It is `False` with the reason `NoReactions`. `Ready` is `False`, with the reason `AcknowledgmentShown:NoReactions` unless an
earlier condition (`BackendReachable`, `ChannelJoined` or `ApproversReadable`) is `False` too.

An edit that names the reaction makes it `Unknown` with `Pending` until the next pass. An edit that takes `emoji` away or
sets `enabled: false` removes it at the next write. Until the leader has seen the edit, a `Ready` that cited it reads
`Unknown` with `Pending`.

The leader knows what a platform has only while its connection runs. So while the connection is not running the condition
is removed, and it comes back when the connection runs again. Slack has reactions, so a Binding on Slack never has it.

How a probe is made, and how often, is under [Binding verification](metrics.md#binding-verification). Probes run when the
leader starts, when the config or a Secret the Binding refers to changes (at most once every 30 seconds), and every 5
minutes.

## `observedGeneration`

Each condition says which generation of the Binding it describes. `metadata.generation` goes up with each change of the spec, and
the status does not. A condition whose `observedGeneration` is lower than the Binding's `metadata.generation` is about an older spec.

- **`Accepted`** is the newest generation the broker looked at. For a refused edit that is the refused generation, and the broker keeps serving
  the last good one: `message` says `generation 2 is invalid, serving generation 1`. The probes stay at the generation served.
- **A probe's condition** is the generation the pass began with, and it moves with every probe, even if the result did not change.
  A change made during a pass is not claimed.
- **`Ready`** when accepted is the oldest generation of the conditions it derives from. It says nothing newer than its evidence.

### After an edit

`Accepted` reaches the new generation within a few seconds, up to about 20. Meanwhile `BackendReachable`,
`ChannelJoined`, `ApproversReadable` and `Ready` still say what they said about the old spec, and the `READY` column still
says `True`. The probes catch up when the next pass runs, and that takes longer:

- A write of a Binding's status waits for 10 seconds from the end of the last one, and the writer looks for work each
  second.
- A pass does not begin within 30 seconds of the start of the last, and the prober looks for work each 5 seconds.
- The prober runs 4 probes at a time, two for each Binding (three for one with approver groups), each for up to 10
  seconds. So a pass over many slow backends takes longer than one over a few.

Add the write after the pass and the delay is up to about a minute for one Binding, and more for many. It is often much
less, when the last pass is long past. A Binding that was edited into something that can no longer work shows `False` only
after that.

`kubectl wait --for=condition=Ready` waits for the condition to describe the generation it is waiting on, with kubectl 1.37.1. A kubectl that ignores
`observedGeneration` would return at once on the old `True`.

### A Binding made again

A Binding that was deleted and created again with the same name is a new object, with generation 1 and no status. The
broker picks it up at its next look at the config, which is within about 10 seconds, and writes the new status then.

Until it does, the `READY` and `REASON` columns are empty. Then they show `Unknown` with the reason `Pending`, and
`BackendReachable:Pending` until the probes end. The broker never carries the old object's status over: a condition made
for another object is `Pending` for this one.

## Who writes it

Every replica reads the three kinds, so a standby can take over. Only the leader writes status, with a server-side apply
on the status subresource under the field manager `agent-kourier`. With SQLite there is no election and the one replica
writes.

- A write is made only when the status would change, at most once each gap for one Binding. A failed write is tried again
  after one gap, then after twice the wait before, up to the backoff cap. After that it is tried at that interval for as
  long as it fails.

    The writer looks for work each second. These values are on [Limits](limits.md#run-the-broker).

- If the status of a Binding the broker serves is changed by someone else, the broker writes its own words back. One edit
  is put back once. A status that is changed again and again is a fight: see
  [The status of a Binding keeps changing](../how-to/troubleshoot.md#the-status-of-a-binding-keeps-changing).
- The leader records the chat connections it serves in its store, when it starts and whenever the set changes. The record
  also keeps a connection it served before and that still exists.

    A leader that starts, on the same replica or on another, compares the record with the set it serves. It writes
    `ConnectionNotServed` once on the Bindings of a connection that is in the record, is not served now, and still exists,
    as it does for a Binding made on that connection later. The connection stays in the record, so every later start finds
    it stopped too, until it is served again or its ChatConnection is deleted.

    A deleted connection is not this: its Bindings say `ConnectionNotFound`.

- The API server ignores a `status:` in a manifest that is applied to the Binding itself, because status is a subresource.
- After a failover the new leader starts every probed condition at `Pending`, and does not write that over a good status
  of the generation it serves. Between one leader's last write and the next leader's first, the status is as it was. With
  no leader it goes stale.
- A Binding that was served by the ConfigMap route, or whose broker was rolled back to it, keeps the last status it had. See
  [Move the config between a ConfigMap and custom resources](../how-to/migrate-config-source.md#move-back-to-the-configmap).

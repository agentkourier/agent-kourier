# Upgrade

For an operator running the Helm chart: at the end, Agent Kourier runs a newer release with its sessions, outbox and
audit log intact, and you know how to roll back.

Each release publishes a signed multi-arch image and a chart whose default image is that image by digest, as
[Install with Helm](install-with-helm.md#the-release) describes. The current release is `0.14.0`. To run a build that is not
released, see [Build from source](install-with-helm.md#build-from-source).

The [release notes](../release-notes.md) say what each release changed and what is breaking. 0.2.0 makes custom resources the chart's default, so a
ConfigMap install must name its route before it upgrades: see [the release that makes custom resources the default](#upgrade-to-the-release-that-makes-custom-resources-the-default).

## Upgrade the chart

Pass the values file you installed with (`my-values.yaml` in [Install with Helm](install-with-helm.md#write-the-values)):
`helm upgrade` replaces the release's values with the ones you give it.

```sh
helm upgrade agent-kourier oci://ghcr.io/agentkourier/charts/agent-kourier --version <new version> \
  -n agent-kourier -f my-values.yaml
```

- **SQLite (the default).** The Deployment's strategy is `Recreate`. The old pod stops and releases the volume
  before the new one starts, so Agent Kourier is down for its start-up. Its volume carries the sessions, the outbox
  and the reply queue across, and recovery continues each conversation where it stopped.
- **Postgres with a standby.** The strategy is a rolling update. The leader hands the lease over when it stops, so
  the other replica takes over after the old leader's ordered shutdown (up to 25 s), at its next attempt.
- Agent Kourier applies its own database migrations at start.

Deploy by digest. A released chart pins its image by digest, so `--set image.tag=...` alone changes nothing: set
`image.digest`, or `image.digest=""` together with the tag.

## Roll back

Install the previous chart version, whose default image is that release's digest, or set `image.digest` back to the
previous release's digest. A bad release is not deleted or retagged: a new tag carries the fix.

**A Binding that sets `chat.progress` does not load on `0.1.2`.** That release has no `progress` field. Its loader
rejects a field it does not know, reporting `spec.chat.progress: unknown field` for the Binding.

One Binding that fails fails the whole config. At start-up the broker exits with [code 2](../reference/cli.md#exit-codes)
and the pod never becomes Ready. A running broker that reloads keeps its last good config, as
[the release that writes triggers in full](#upgrade-to-the-release-that-writes-triggers-in-full) describes.

Before you roll back to `0.1.2`, remove `progress` from every Binding, in `config.bindings` or in the ConfigMap you name
in `config.existingConfigMap`. `0.1.2` then shows no `Working…` card or line and sets no assistant status.

## Verify a release before you deploy it

Deploy only digests that `cosign verify` accepts: an unsigned digest is not a release. The repository's
[RELEASING.md](https://github.com/agentkourier/agent-kourier/blob/main/RELEASING.md#verify-a-release) has the commands
for the image's signature, SBOM and provenance, and for the chart.

## Upgrade across the rename

<!-- name-check: off -->
The chart was called `courier` before the project became Agent Kourier. A release installed under that name
(`helm install courier ...`) gets the fullname `courier-agent-kourier` from the renamed chart, so an upgrade makes a
new Deployment and, with SQLite, a new and empty `<fullname>-data` claim beside the old one.
<!-- name-check: on -->

The old claim survives, because `persistence.retainOnUninstall` defaults to true. To carry the data over, upgrade with
`persistence.existingClaim: <old release>-data`, or keep the old names with `fullnameOverride: <old release>`.

**The SQLite file.** The default `persistence.dbFile` is now `agent-kourier.db`. A database from before the rename is in
`courier.db`, whatever the release is called. Set `persistence.dbFile: courier.db` to keep it, or Agent Kourier starts
with an empty database: there is no fallback in the code.

**Postgres.** Nothing is stored in the chart's volume. Migration 0024 drops the old purge function and setting, and
renames the stored system user and the auto-deny decider.

With Postgres the Deployment rolls with `maxSurge: 1` and `maxUnavailable: 0` at any replica count, so the new pod runs
0024 while the old leader is still working. The new version then reads as a person's turn each alert's turn that the
old leader enqueues or runs before it stops. Scaling to one replica does not avoid that; stopping every old pod first does.

1. Upgrade once with `replicaCount: 0` (the kill switch). If `podDisruptionBudget` is enabled, switch it off or to
   `maxUnavailable` before scaling to zero (see the chart's values).
2. Wait until the old pods have terminated.
3. Upgrade again with `replicaCount` restored. Agent Kourier is down between the two upgrades.

## Upgrade to the release that verifies Bindings

This release has the leader check each Binding and report the result. No Binding fails to load for it, and it changes nothing about turns or `/readyz`.

- **New metrics and log lines.** See [Binding verification](../reference/metrics.md#binding-verification). To alert on it, see [Alert on what matters](export-telemetry.md#alert-on-what-matters).
- **New calls.** On each pass, the leader fetches each Binding's agent card and calls Slack's `conversations.info` for its channel. The scopes are `channels:read` and `groups:read`, which the manifest already asks for. An app without them reads `False/MissingScope`, and nothing else changes.
- **New log lines on the first start.** A Binding that was already broken logs a WARN. See [A Binding is not ready](troubleshoot.md#a-binding-is-not-ready).

## Upgrade to the release with step cards in alert threads

This release shows an alert thread's tool calls as step cards, as a chat thread does. No Binding fails to load for it.

- **An alert thread keeps a card for each tool call.** The reply's first post is unchanged: it shows the line of the latest
  tool call, or `Working…`. Every update after it shows a step card for each tool call above the text, in place of the
  line. The final message keeps them, so an investigation ends with the trail of what it checked.

    With `steps-and-activity` (the default) a gap of 3 seconds is a `Working…` card, which the next tool call takes over,
    as in a chat thread. The reply shows the latest 20 cards, under a line that counts the earlier ones.

- **One more update.** A reply that has cards when its first post is made makes one more update, once the throttle allows,
  to show them. The cards take the place of the post's line if it shows one.
- **A reply with cards and no text** ends with the cards, and no longer says `(no output)`.
- **Unchanged:** `progress: activity` (one counting line that names no tool), `output: final`, and a platform without step
  cards, which keeps the line. If Slack refuses an update with cards, it is sent again without them, and the reply shows the
  line from then on.

See [Output](../explanation/threads-and-sessions.md#output).

## Upgrade to the release that writes triggers in full

Change your Bindings before you upgrade: a Binding with a `botMessage` trigger fails to load until you change it. A
Binding with only `mention` triggers loads as before.

A `botMessage` trigger is written in full in this release:

- nothing fills it in from a preset
- it names its sender and the message fields it reads in terms that do not belong to one chat platform
- it must set its limits

A build from before these changes took a shorter trigger, so a trigger written for it meets them all together.

**What changed in a `botMessage` trigger.**

- **`preset:` is not a field.** Nothing reads or translates the old value. The trigger the preset stood for is written
  out in [Investigate Alertmanager alerts](investigate-alertmanager-alerts.md#add-the-trigger).
- **Limits are required.** A trigger without `limits.rateLimit` (all of `maxRuns`, `per` and `maxConcurrent`) or without
  `limits.maxRunsPerDay` fails to load. Before, such a trigger loaded and started with no limit. `maxRunsPerDay: 0` still
  means no daily cap, and now has to be written.
- **Three names changed, and their values did not.**

    | Before | Now | Where |
    |---|---|---|
    | `botId` | `id` | `from` |
    | `titleLink` | `link` | the keys of `match` and `exclude`, and `field` of an `extract` entry |
    | `attachmentText` | `body` | the keys of `match` and `exclude`, and `field` of an `extract` entry |

    `from.id` is still the bot ID (`B...`) on Slack. `link` still holds the first legacy attachment's `title_link` and
    `body` its `text`; `text`, `title`, `footer` and `fallback` keep their names.

- **`from.kind` is new and optional.** It is `bot`, the default and the only value. A trigger takes a message only when
  the sender's ID and kind both equal `from.id` and `from.kind`; every Slack bot is of kind `bot`.

**What an old trigger reports.** The loader names the file, the Binding and the field of each problem. A trigger written
for the last tag that sets only a bot ID (as `botId`) and a preset reports all of these, in one run:

```text
b.yaml#1 Binding sre/sre-alerts: spec.chat.triggers[0].from.botId: unknown field
b.yaml#1 Binding sre/sre-alerts: spec.chat.triggers[0].preset: unknown field
b.yaml#1 Binding sre/sre-alerts: spec.chat.triggers[0].from.id: required
b.yaml#1 Binding sre/sre-alerts: spec.chat.triggers[0].limits.rateLimit: required: set maxRuns, per and maxConcurrent; see the example in how-to/investigate-alertmanager-alerts (https://agentkourier.dev/how-to/investigate-alertmanager-alerts/)
b.yaml#1 Binding sre/sre-alerts: spec.chat.triggers[0].limits.maxRunsPerDay: required: set the cap for a day, or 0 for no cap; see the example in how-to/investigate-alertmanager-alerts (https://agentkourier.dev/how-to/investigate-alertmanager-alerts/)
b.yaml#1 Binding sre/sre-alerts: spec.chat.triggers[0].promptTemplate: required
```

A trigger that did not use a preset reports only some of these. One that still has a `match`, `exclude` or `extract` on
`titleLink` or `attachmentText` also reports `unsupported message field`, and the error lists the field names that exist.

**What the broker does with a Binding that does not load.** With the files route (the default, and the only one in this section's
releases), one Binding that fails fails the whole config, so none of them is served. With custom resources only that Binding is left out: see
[Choose a config route](../explanation/config-routes.md#what-a-bad-object-does).

- *At start-up*, the broker does not start. It prints the error to stderr and exits with
  [code 2](../reference/cli.md#exit-codes), and the pod never becomes Ready.

    With SQLite (the default) the Deployment's strategy is `Recreate`, so the old pod is already gone when the new one
    fails. No broker runs, and no alert is investigated, until you fix the Binding or [roll back](#roll-back).
    Your alerting tool still notifies people on its own.

    With Postgres the strategy is a rolling update with `maxUnavailable: 0`. The new pod that never becomes Ready does not
    take the old pod away, and the old pod keeps its config.

- *On a reload*, when a running broker finds the files changed, it keeps the last good config. It logs `config reload
  failed; keeping the last good snapshot`, counts `agentkourier_config_reload_errors_total`, and sets
  `agentkourier_config_stale` to 1. `/readyz` does not fail for it.

    With a ConfigMap the chart writes and `config.rollOnChange` on (the default), a change to the Bindings rolls the pod,
    so a bad Binding shows as a failed start. A reload happens with `config.existingConfigMap`, or when the mounted files
    change in a running pod.

The broker's log line, at start-up and on a reload, cuts the error text after 300 bytes. With several errors you may see
only the first, or part of it. Run `agent-kourier dry-run` (step 3 below) to see every error: it prints the whole text.

**Migrate each Binding that has a `botMessage` trigger.**

1. If it sets `preset:`, replace the trigger with the one in
   [Investigate Alertmanager alerts](investigate-alertmanager-alerts.md#add-the-trigger). Apart from `match.link`, it is
   the old preset written out: the same regexes, a 4 hour cooldown, 5 starts in 10 minutes with 2 at once, 40 a day, and
   the prompt.

    Keep `match.link` only if your preset trigger matched the receiver in the title's link, and set it to your receiver.
    It is not part of the old preset, and the alerts of your other receivers start nothing if you leave it in.

    Then carry over what you overrode, under the new names: an `exclude`, `thread`, `limits` or `promptTemplate`. A
    `match`, `exclude` or `extract` on `titleLink` or `attachmentText` becomes one on `link` or `body`.

2. If it does not set `preset:`, rename `botId`, `titleLink` and `attachmentText` as the table says, and add the
   `limits` you want.
3. Replay the channel's history with `agent-kourier dry-run` from the release you are upgrading to, against the edited
   Bindings ([Tune triggers with a dry run](tune-triggers.md)). It loads them with the broker's own loader, so it prints
   the same errors the broker would. Each message you expect to start an investigation should come out `matched`.

    The older release's binary proves nothing: it accepts `preset:` and `botId` and rejects the new keys.

**What else changes.**

- **The session source.** A trigger start records the source `botMessage`, in `sessions.origin_source` and in the
  prompt's `.Source`. A start from a preset trigger recorded `alertmanager`, so a `promptTemplate` that tested `.Source`
  against `alertmanager` needs the new value. Sessions created before the upgrade keep `alertmanager`, and a vote on
  their messages still counts under the alert's name ([Stored data](../reference/stored-data.md#feedback)).
- **The first prompt names the fields differently.** The block of untrusted data that follows a trigger's prompt has an
  element for each field the message has, named by the field: `<link>` and `<body>` where `<titleLink>` and
  `<attachmentText>` were. An agent instruction that names those elements needs the new names.

    A prompt template is unaffected: it reads extracted values through `.Fields.<name>`, which are your own extract names.

- **The dry run names the new fields,** for example `trigger 1: match link`. For a sender of the right ID and the
  wrong kind it says `sender kind`. Regexes are tried in the order of the field names, so a message that fails two of them
  can now show a different field first.
- **The acknowledgment reaction.** A Binding that left `chat.acknowledgment.emoji` out used to have
  `hourglass_flowing_sand` written into it when it loaded. It now stays empty, and Agent Kourier's Slack adapter supplies
  the same reaction, so nothing changes on Slack. An `emoji` you set is used as before.
- **Alerts that are firing keep their threads.** An alert thread opened before the upgrade is looked up by the same
  connection, channel, bot ID and key as before. A repeat of an alert whose thread is open finds that thread and adds a
  "Fired again" note to it, instead of starting a second investigation.
- **The actor names the platform.** The `agentkourier.dev/actor` metadata of a turn a person wrote gains `platform`
  (`slack`). On Slack the text prefix is unchanged, `[Slack: Name (U123) <email>]`
  ([Agent contract](../reference/agent-contract.md)).

## Upgrade to the release with progress modes

This release adds `chat.progress` to the Binding, and its default changes what a Binding that does not set it shows. No
Binding fails to load for it.

- **A chat thread gains `Working…` cards.** When 3 seconds pass with no new text and no tool call under way, a card titled
  `Working…` begins in the stream. What happens to the card next:

    - the next tool call takes it over, so it carries the tool's name
    - if text comes first, it is retitled `Wrote the answer`, and `Wrote an update` if a tool call follows that text
    - a card still open when the turn ends becomes `Finished`, or `Stopped` (an error) if the task failed or was
      cancelled

    A thread that used to show one card for each tool call can now show one more. Each gap longer than 3 seconds costs at
    most three more writes to Slack: the card's begin; its end, when no tool call takes it over; and its retitle, when text
    ended it and a tool call follows that text.

    This needs a platform with step cards. An agent that marks no tool parts (see
    [the next section](#upgrade-to-the-release-that-reads-tool-steps-on-every-dialect)) gets `Working…` cards alone.

- **An alert thread gains a `Working…` line.** After the same 3 seconds, the message the investigation updates shows
  `Working…` as a line of small print in place of the line of a tool call that returned. It sits under the text so far if
  there is some, and is the message's first post if nothing else has been said.

    The next text or tool call replaces it. Each gap costs one more message update. A turn that is silent for 3 seconds and
    then ends with nothing to show, or fails, now leaves a message saying `(no output)` where under `steps` it posted
    nothing.

- **An alert thread on Slack gains an assistant status.** Agent Kourier sets Slack's `is working…` status on the thread when
  the turn starts, and again after each write but the last, because a reply in the thread may take it off. It clears the
  status when the turn ends.

    If Slack answers that the app or workspace cannot use the method, Agent Kourier logs that once at info level and sets no
    status on that connection until it restarts. Any other error stops it for that turn only.

    The manifest now asks for `assistant:write`, with which we have seen the status render. An app made from an older
    manifest may get the status anyway or be refused, and a refusal is only logged. Which scope the call needs is
    unverified; see [Configure Slack](configure-slack.md#what-the-app-is-allowed-to-do).

    Each alert turn makes one `assistant.threads.setStatus` call when it starts, at most one after each write of its message
    before the last, and one to clear the status when it ends.

- **`output: final` is unchanged.** It posts once when the turn ends, whatever `progress` says.

To keep the cards and lines as they were, set `progress: steps` on the Binding. `activity` shows one counting card or line
that never names a tool (a tool approval prompt still does). See [Output](../explanation/threads-and-sessions.md#output).

**Add `assistant:write` to an existing Slack app.** An app made from an older copy of the manifest lacks the scope. Add
`assistant:write` to the app's bot token scopes and reinstall the app to the workspace. Without it, Slack may refuse the
call:

- A refusal whose code says the app, token or workspace cannot use the method (`missing_scope`,
  `not_allowed_token_type`, `not_allowed`, `access_denied`, `feature_not_enabled`, `no_permission` or `unknown_method`)
  turns the status off for that connection until the broker restarts, with one info log line.
- Any other error stops the status for that turn, with a warning.

Neither fails a reply. See
[An alert thread shows no "is working…" status](troubleshoot.md#an-alert-thread-shows-no-is-working-status).
`progress: steps` sets no status, and makes no call for it.

## Upgrade to the release that reads tool steps on every dialect

This release reads tool calls and results the same way on every dialect. No Binding fails to load for it.

A data part is a tool part, in an artifact or in a message from the agent, when both hold:

- its metadata holds exactly one of `adk_type` (Google ADK's A2A converter), `kagent_type` (kagent 0.9.x) or
  `kagent.dev/a2a/part-type` (kagent 1.0), set to `function_call` or `function_response`
- its data has a non-empty `name`

[Tool calls and results](../reference/agent-contract.md#tool-calls-and-results) lists where. Before, only the
`kagent-v1` dialect read tool parts, only those marked `kagent.dev/a2a/part-type`, and only in artifacts.

- **More threads show tool steps.** On the `a2a` dialect, an agent that marks its tool parts, such as kagent 0.9.x or an
  agent built on Google ADK's converter, now gets a step card for each tool call in a chat thread. In an alert thread it
  gets the line of the latest call. Each has a summary of the call's arguments from which secrets are redacted.

    Such a thread makes more writes to Slack than it did. The same holds on `kagent-v1` for a part marked with either of
    the other keys, and for a marked part in a message.

- **Some parts that showed no longer do.** A marked part whose data has no `name`, or an empty one, is not a tool part, and
  neither is a part whose metadata holds two of the keys with a marker value. On `kagent-v1` such a part showed as a step
  before.

For fewer cards, set `progress: activity`: one card (or, in an alert thread, one line) for the wait before the first
text, which counts the calls and names none. A tool approval prompt still names the tool.

`output: final` shows no cards or lines, and posts once when the turn ends. See
[Output](../explanation/threads-and-sessions.md#output).

## Upgrade to the release that reads kagent's extension on the a2a dialect

This release lets an `a2a` Binding use kagent's human-in-the-loop extension, `https://kagent.dev/extensions/hitl/v1`, when
the agent card lists it under `capabilities.extensions`, as kagent 1.0's does. No Binding fails to load for it.

An agent whose card does not list the extension sees no change. For one whose card does, such as a kagent 1.0 agent on
the `a2a` dialect:

- **Every A2A call carries `A2A-Extensions: https://kagent.dev/extensions/hitl/v1`**, and the agent sends its structured
  pauses.
- **A tool approval is an approval.** With `interactions.toolApprovals: true` it is posted with approval buttons, and
  `approverGroups` gate it. Without it the approval is denied through the dialect, with a notice in the thread, as on
  `kagent-v1`. It used to be posted as a text question (`askUser: true`) or cancelled as one (`askUser: false`).
- **A question with choices is shown with them**, and a structured question takes its answer from the prompt's controls
  only: a typed reply in the thread does not answer it, even a question with no choices.
- **A card that marks the extension `required` now connects**, where it failed with
  `agent requires an unsupported extension`.

See [Connect a generic A2A agent](connect-a2a-agent.md#what-works-on-this-dialect).

Before you roll back to an earlier release, let pending approvals and structured questions on `a2a` Bindings end. The
earlier release answers a pause on that dialect only with a plain text part, so for a pause this release stored:

- **A press on an approval, or on a question with choices, is not taken.** The person is told the decision could not be
  used, and the prompt stays pending until its timeout, when the agent's task is cancelled.
- **An answer to a question with no choices is sent as plain text**, without the extension's payload. kagent 1.0.0-alpha5
  takes it as an ordinary message, not as the question's answer: in the recorded case the task completed without it.

## Upgrade to the release that shows an agent's working updates

This release reads the status updates an agent sends in state `working` on every dialect, as
[Working updates](../reference/agent-contract.md#working-updates) describes. No Binding fails to load for it, and an
agent that sends no such update sees no change.

- **`steps-and-activity` shows the agent's progress line.** When no tool call is under way, the text of a working update
  titles the `Working…` card while it is open.

    In an alert thread with no card open it is a line of small print at the next write, where `Working…` used to wait 3
    seconds. A turn that then ends empty leaves `(no output)` where it might have posted nothing.

    Each change of line is one more write to Slack, by default at most one every 2 seconds for each reply. No card is
    begun for a line.

- **`activity` counts working updates.** Until the first tool call has its result, its card or line counts the updates
  (`Working… 5 updates`). An update does not begin it: it still begins at the first tool call or result, or after 3 seconds.
- **kagent 0.9.x** repeats its answer in a working update, so in `steps-and-activity` the start of the answer can title
  an open card, or be an alert thread's line, for a moment before the answer itself.

`progress: steps` shows no working update.

## Upgrade to the release that lets another bot's mention start a turn

This release adds `chat.botMentions`, and its default is `any`. No Binding fails to load for it.

At 0.1.6, a message from any other bot or app was ignored unless a `botMessage` trigger named its bot. Now, on a Binding
with a `mention` trigger (which an empty `chat.triggers` is), a mention of Agent Kourier by **any bot or incoming webhook
that can post in the channel** starts a turn in the mention's thread.

The platform cannot tell an agent from any other bot. Every existing Binding with a mention trigger takes such mentions
after the upgrade, with no change to its config.

- **To keep 0.1.6's behaviour,** set `chat.botMentions: none` on each Binding that should not take a bot's mention, in
  the config you upgrade with, in the same `helm upgrade`.

    With `config.existingConfigMap` the chart does not render your Bindings, so edit the ConfigMap right after the
    upgrade. Until you do, they take bots' mentions.

    Do not set it before: 0.1.6 refuses a field it does not know. A config that has `botMentions` fails to load on it, and
    a pod that restarts on it does not become Ready.

- **The turns are limited, per Binding and across every bot:** 3 in any 30 minutes, 1 at a time, and 20 in any 24 hours. A mention past a limit starts no turn and posts nothing in the thread. See
  [A bot's mention](../reference/chat-triggers.md#a-bots-mention) and [Limits](../reference/limits.md).
- **What it never takes:** Agent Kourier's own posts, an edit that adds a mention, a bot that a `botMessage` trigger of
  the Binding names (that trigger reads its posts), and any bot's mention in a channel shared with another workspace.
- **A session a bot's mention began** takes a person's reply as a turn only if it mentions Agent Kourier, whatever `chat.threadReplies` says.

[Let another agent start yours](any-bot-trigger.md#let-another-agent-start-yours) says what this does not bound.

## Upgrade to the release that bounds triggers, extract entries and headers

This release refuses a config that holds more than the bounds below, and loads a config within them as before. Agent
Kourier bounded none of these before. Nothing else about a Binding or an AgentBackend changes.

No example, recipe or kind tier config in this repository has more than two triggers, three `extract` entries or one
header, or a header name of more than 16 characters, so the bounds are far above what they use.
[Limits](../reference/limits.md) lists the limits you can run into.

| Where | Bound | The error |
|---|---|---|
| `spec.chat.triggers` of a Binding | 50 triggers | `spec.chat.triggers: has 51 items, maximum is 50` |
| `extract` of a `botMessage` trigger | 32 entries | `spec.chat.triggers[1].extract: has 33 entries, maximum is 32` |
| `spec.headers` of an AgentBackend | 32 headers | `spec.headers: has 33 items, maximum is 32` |
| The `name` of a header | 256 bytes | `spec.headers[0].name: is 257 bytes, longer than the 256 byte limit` |

A config over a bound is an invalid config. The broker treats it as it treats the Binding that does not load in
[the release that writes triggers in full](#upgrade-to-the-release-that-writes-triggers-in-full):

- at start-up it exits with [code 2](../reference/cli.md#exit-codes) and names the field, so the upgraded pod never
  becomes Ready
- on a reload it keeps its last good config

To find one before you upgrade, run `agent-kourier dry-run` of the new release against your config, as in
[Check the values before you install](install-with-helm.md#check-the-values-before-you-install). It loads the files
before it reads a token, so it reports the error without one.

An earlier release has none of these four bounds, so after a [rollback](#roll-back) a config over one loads again.

## Upgrade to the release that serves custom resources

This release can read `Binding`, `AgentBackend` and `ChatConnection` from custom resources instead of files. The
chart's default is that route: read
[the release that makes custom resources the default](#upgrade-to-the-release-that-makes-custom-resources-the-default) first.
Release 0.1.6 has none of it.

With `config.source: files`, the chart renders the objects it always has, and the route adds nothing to the pod's
template. (A release that also sets `GOMEMLIMIT` moves the template for that reason: see
[the release that sets GOMEMLIMIT](#upgrade-to-the-release-that-sets-gomemlimit).)

- **New values.** `config.source` (`crds`, the default, or `files`), `config.chatConnection`, `crds.install` and
  `rbac.secretNames`. To move, see [Move the config between a ConfigMap and custom resources](migrate-config-source.md).
  The route needs Kubernetes 1.33 or later, and only the route: the files route has no minimum.
- **`--reuse-values` from 0.1.6 works.** The chart reads the values it adds as unset when the old values lack them, and
  an unset `config.source` as `files`. A release made by the chart of 0.1.6 upgrades to this one with `--reuse-values`.
  What Helm hands the chart for the new chart's defaults under `--reuse-values` is not measured here.
- **A reload can add a Secret in a namespace the broker was not watching, with no restart.** The broker follows each
  Secret the config names with an informer of its own, so a new namespace works as long as its Role grants `list` and
  `watch` on the Secret. A Secret it may not read:

    - with the files route, fails the reload, and the last good config stays, as before
    - with custom resources, makes that Binding's `BackendReachable` say `CredentialsUnreadable` and stops nothing

- **New bounds on triggers, extract entries and headers** apply on both routes: see
  [the release that bounds them](#upgrade-to-the-release-that-bounds-triggers-extract-entries-and-headers), which also shows the check to run before you upgrade.
- **A `promptTemplate` may no longer loop, define a template or use a variable, and three strings are bounded.** See
  [the release that limits prompt templates](#upgrade-to-the-release-that-limits-prompt-templates).

After you move to custom resources, rolling back to a release without them leaves the CRDs and every custom resource
in the cluster, unread. Move back to the files route first, as in
[Move back to the ConfigMap](migrate-config-source.md#move-back-to-the-configmap), then roll the chart back.

## Upgrade to the release that makes custom resources the default

The chart's `config.source` now defaults to `crds`, and an unset `crds.install` follows the route: true with `crds`,
false with `files`. A values file that names no route gets custom resources and the three CRDs.

A new install should use it: [Install with Helm](install-with-helm.md#install-on-custom-resources) is the path, and the
ConfigMap is the quick route for a proof of concept. An install that reads a ConfigMap and upgrades with the values it
has gets the new default, so it must name its route.

**What an existing ConfigMap install must set to keep working.** In the values file:

```yaml
config:
  source: files
```

That is all. With `files`, `crds.install` is false unless you set it, so the render is 0.1.6's, plus the `GOMEMLIMIT`
variable that [this release sets](#upgrade-to-the-release-that-sets-gomemlimit), with no CRD (the chart's golden files
pin it).

Set `crds.install: true` only to have the chart install the CRDs with `files`, as step 1 of
[the move](migrate-config-source.md) does. That needs a right to create CustomResourceDefinitions, which are
cluster-scoped, and Helm refuses CRDs that `kubectl` made already (`invalid ownership metadata`).

**What the chart refuses, and with what message.** The render fails before anything is applied, so nothing changes:

| Your values | The message begins |
|---|---|
| `config.existingConfigMap`, and no `config.source` | `config.existingConfigMap is for config.source files, and config.source is crds (the chart's default unless your values set it): Agent Kourier would read custom resources, mount no ConfigMap and ignore it. To keep reading your ConfigMap, set config.source: files ...`, and it names [the move](migrate-config-source.md#move-a-configmap-you-manage-yourself) |
| `config.agentBackends`, `config.chatConnections` or `config.bindings`, on a cluster that does not serve the CRDs, which is every cluster that has not had them installed | `config.source crds needs the CRDs (group agentkourier.dev, version v1alpha1) to be installed before a release that renders config.agentBackends, config.chatConnections or config.bindings as custom resources, and the cluster does not serve them yet: ... To keep the ConfigMap route, set config.source: files ...` |
| A cluster older than Kubernetes 1.33 | `config.source crds needs Kubernetes 1.33 or later (it is the chart's default unless your values set it): the API server is v1.32.9 ... To install on this cluster, set config.source: files: the ConfigMap route has no minimum.` |
| `config.chatConnection`, `config.connectionNamespaces` and `config.connectionNamespaceSelector` unset (the name and the list empty, the selector `null`), and `config.chatConnections` with several entries (the charts before [the release that admits namespaces by label](#upgrade-to-the-release-that-admits-namespaces-by-label) refused no entry too) | `config.source crds (the chart's default unless your values set it) needs config.chatConnection: the namespace/name of the one ChatConnection this broker serves as its own, and config.chatConnections has ... A broker with no connection of its own leaves config.chatConnection empty and admits the namespaces whose ChatConnections it serves: by name in config.connectionNamespaces, or by label in config.connectionNamespaceSelector; with both unset and no entry in config.chatConnections it serves the ChatConnections of every namespace. To supply the config as a ConfigMap instead, set config.source: files ...` |

The messages are the chart's, run with `helm template` (the Kubernetes version of the third from `--kube-version`; a
real `helm upgrade` reads the cluster's). They say "the chart's default unless your values set it" because the chart
sees the same value whether your values file says `config.source: crds` or leaves it out, so it cannot tell which you
did.

The second row is the one an install of this kind meets when it upgrades with its inline config: setting
`config.source: files` is the fix.

**What it does not refuse.** With `config.*` resources and no `config.source`, on Kubernetes 1.33 or later and a cluster
that already serves the CRDs, the chart renders the resources as custom resources. The Deployment moves to
`AGENTKOURIER_CONFIG_SOURCE=crds`, its ConfigMap goes, and the pod restarts.

That is step 2 of [the move](migrate-config-source.md#2-switch-the-route), done by the upgrade, and a render cannot tell
it from a first install. A cluster serves the CRDs when you made the first step of that move or applied them yourself
(`kubectl get crd bindings.agentkourier.dev`).

Resources the chart creates have a new `creationTimestamp`, so by
[the age rule](../explanation/config-routes.md#who-holds-a-channel) they can lose a channel to a Binding that a team
already made. If you want to stay on the ConfigMap, set `config.source: files`. If you mean to move, run the
server-side check of [step 2](migrate-config-source.md#2-switch-the-route) before you upgrade.

**To move instead of staying,** follow [Move the config between a ConfigMap and custom resources](migrate-config-source.md):
two upgrades, the CRDs first with `config.source: files`, then the route. Its step 1 now says `config.source=files`,
since a values file from before names no route.

**Argo CD users should read the CRD note** in [Stop it and keep the data](install-with-helm.md#stop-it-and-keep-the-data).
On the route of custom resources an Application of the chart renders the CRDs. With prune, these may delete them and
every team's Binding, AgentBackend and ChatConnection:

- turning `crds.install` off later
- moving it to `files`, which stops rendering them unless `crds.install` says true
- deleting the Application

The chart sets `argocd.argoproj.io/sync-options: Prune=false,Delete=false` on each CRD, which Argo CD's documentation
says stops that. It is unverified, since Argo CD has not been run against this chart.

## Upgrade to the release that sets GOMEMLIMIT

The chart now gives the container `GOMEMLIMIT`, the Go runtime's soft memory limit, at 80% of
`resources.limits.memory`, in bytes: the default limit of 256Mi gives 214748364. The runtime then collects more often as
its memory nears the limit.

**This upgrade restarts the pod** with every values file that has a memory limit: the variable is part of the pod
template, and any change to the template restarts it. With SQLite (`Recreate`) there is a gap while the new pod starts.
With Postgres (`RollingUpdate`) the new pod starts beside the old one and takes over when the old one stops.

- **It is soft.** It caps nothing. Memory that is live stays, so a number of large replies from agents read at the same
  time can still pass the container's limit and be OOM-killed. Raise `resources.limits.memory` for that.

    Each event of up to 2 MiB takes from about four and a half times its size, for text, to about fifty, for many small
    objects, while it is decoded. A stream that is open keeps buffers of about twice the largest event it has carried:
    see [the release that lowers the bounds](#what-the-lower-bounds-buy-and-what-they-do-not).

- **Your own wins.** A `GOMEMLIMIT` in `extraEnv` is the only one rendered, as you wrote it. The runtime reads a number
  of bytes, optionally with `B`, `KiB`, `MiB`, `GiB` or `TiB` after it (`100MiB`). 9223372036854775807, its default,
  turns the limit off.
- **No variable** is rendered without a memory limit, for a limit that is an exponent or in milli-bytes, or under 1Mi.

## Upgrade to the release that limits prompt templates

A `promptTemplate` is run when a Binding loads, and again for each message a trigger matches. This release refuses a
template that could run for ever or build a string without bound, and bounds three strings that had no limit. A config
that does neither loads as before.

No example, recipe or kind tier config in this repository uses a construct below: they read `.Channel`, `.State`, `.Key`
and `.Fields.<name>`. The current values are on [Limits](../reference/limits.md#write-a-prompt-template).

**What a template may use.** Only these; a template with anything else fails to load, whatever the route:

- text and comments
- `if` (with `else if` and `else`) and `with`
- the view's fields (`.Channel`, `.State`, `.Key`, `.Link`, `.Source`)
- `.Fields.<name>` or `index .Fields "<name>"`
- the functions `and`, `eq`, `ge`, `gt`, `index`, `le`, `len`, `lt`, `ne`, `not`, `or` and `slice`

| Refused | Example | Rewrite |
|---|---|---|
| `range` | `{{ range 3 }}x{{ end }}` | There is nothing to range over: `.Fields` cannot be read whole. Name each entry. |
| `define`, `template`, `block` | `{{ define "a" }}...{{ end }}{{ template "a" }}` | Write the text where you use it. |
| A variable, declared or assigned, also in `if` and `with` | `{{ $k := .Fields.alertname }}{{ $k }}` | Read the value where you use it: `{{ .Fields.alertname }}`. |
| `print`, `printf`, `println` | `{{ printf "%s/%s" .Channel .Fields.alertname }}` | `{{ .Channel }}/{{ .Fields.alertname }}` |
| `html`, `js`, `urlquery`, `call` | `{{ .Fields.alertname \| html }}` | Drop the call: a value is checked, by its characters, before the template sees it. |

The error names the position and what is refused, as `dry-run` prints it for a template that starts with `{{ range 9000000000000000 }}{{ end }}`:

```text
b.yaml#1 Binding agent-kourier/ci-failures: spec.chat.triggers[0].promptTemplate: invalid template: promptTemplate:1:9: range is not allowed: a prompt template has no loops
```

The broker refuses the template before it runs it, so a template that would never return is refused at once.

**What the template may write.** The load runs the template once over placeholder values of 64 bytes, and each render
runs it over the message's values, through a buffer of 262144 bytes. A template that writes more fails, where before its
output was built and then cut:

- at load, the Binding is invalid
- at render, the trigger starts no turn, posts a note in the alert's thread, and is audited and counted in
  `agentkourier_trigger_refused_total` with the reason `render_error`

The prompt keeps only the first 4000 UTF-16 units of the template's output, so a template near the bound writes mostly
what is thrown away.

**Three strings are bounded.** They apply on both routes. On the custom resource route the API server refuses a longer
one when you create or update the object, with the CRD's `maxLength`, which counts characters where the broker counts
bytes.

| Where | Bound | The error |
|---|---|---|
| `promptTemplate` of a `botMessage` trigger | 8192 bytes | `spec.chat.triggers[1].promptTemplate: is 8193 bytes, longer than the 8192 byte limit` |
| `spec.agent.name` of a Binding | 253 bytes | `spec.agent.name: is 254 bytes, longer than the 253 byte limit` |
| `spec.identity.userId` of a Binding | 256 bytes | `spec.identity.userId: is 257 bytes, longer than the 256 byte limit` |

A template over its bound is refused without being parsed. No example, recipe or kind tier config here has a template
over 250 bytes, an agent name over 25 characters or a user ID over 25.

**Check before you upgrade.** Run `agent-kourier dry-run` of the new release against your files, as in
[the release that bounds triggers](#upgrade-to-the-release-that-bounds-triggers-extract-entries-and-headers). It loads
them with the broker's loader and reports each of these errors without a token. It reads files, never the cluster, so on
the custom resource route give it the YAML you applied.

A custom resource that fails these checks after you upgrade is judged as
[a bad object is](../explanation/config-routes.md#what-a-bad-object-does). The broker does not serve a new object that
is invalid, and keeps serving the last good generation of one that is.

## Upgrade to the release that lowers the bounds on what it reads

This release bounds what Agent Kourier reads from an agent, so that a backend that sends large events costs the broker
less memory. It does not bound the memory a backend can make it use: read
[What the lower bounds buy](#what-the-lower-bounds-buy-and-what-they-do-not) before you rely on it.

Release 0.1.6 had no bound of its own on any of these reads. The only limit was the A2A library's, which refuses one line
of a stream over 10 MiB (`MaxSSETokenSize` in a2a-go v2.7.0, `internal/sse/sse.go`), and an event is many lines. The
text a thread shows was cut at 12000 UTF-16 units, as it is now, but what the broker held of a reply was not bounded.

The bounds:

| What | At 0.1.6 | Now |
|---|---|---|
| One event of a stream (the lines of it, up to the blank line that ends it) | None on the event; 10 MiB on each line (a2a-go) | 2 MiB |
| The answer to a call that is not a stream: `GetTask`, `CancelTask`, `ListTasks`, or a JSON answer to a call that asked for a stream | None | 4 MiB |
| What one turn holds of the agent's reply (the text of its artifacts, tool results that wait for their call, the bookkeeping of each tool part) | None | 341 KiB |
| The agent card | None | 1 MiB |

**There is no setting for any of them**: they are constants of the binary, and no chart value, file or custom resource
field reaches them. A reply that is over them cannot be let through by configuration, and nothing in the chart's values
changes.

A backend that sends events of more than 2 MiB, or whose tasks grow past 4 MiB, needs a build with other constants. The
current values, and what else the broker bounds, are on [Limits](../reference/limits.md#what-the-broker-reads-and-holds).

**What an agent that sends more sees.**

- **An event over 2 MiB** is not read. The read fails as the event passes the bound, never as a shortened event that
  parses, and the turn ends with the outcome `response_too_large`. A tool result sits in one event, so one of more than
  2 MiB (a large log dump, say) ends the turn.

- **The tool output of a whole turn, on kagent 1.0, is limited to a little under 2 MiB, though no result is that large.**
  The final task of kagent 1.0 holds every tool call and result of the turn again in its artifacts, and it arrives as
  one event (read in the recorded fixture `test/fixtures/kagent/approval/02-approve.response.sse`).

    So what has to fit 2 MiB is the sum, and a turn that calls tools can pass it with a reply of a few bytes.

    Measured with 300 KiB results, in a test process: results adding up to 1800 KiB made a final task of 1907 KiB,
    which is read. 2400 KiB (eight results) made 2543 KiB, which is not, and the turn ended at its final event with the
    reply already shown.

    The `error` of the log line says `an event of more than 2097152 bytes`, as it does for one large result. That the
    text shown is short, and the tool steps before it are many, says it is the sum.

- **A reply that adds up to more than 341 KiB** in the text the turn holds ends the turn the same way, however many
  events it came in. At 0.1.6 the turn held a reply of any size.

- **A person's answer to a paused task** is held to the same bounds, with these differences.

    What it reads of the paused task first, to tell what is new in the answer (the tool calls and results of the turn
    that paused), is not counted against the 341 KiB. So the answer's own stream can be read for a task that paused
    after many tool steps.

    In a test (one artifact of call and result pairs with 40-byte call IDs), the old charge passed the budget at about
    600 pairs.

    That holds for the answer's stream only: **a follow reads the task with no such allowance**. A follow is what comes
    after a restart, after a lost stream past the reconnect limit, and after an answer that the agent refused as busy or
    whose outcome is unknown.

    In the same test a follow's first snapshot passed 341 KiB at about 350 pairs, and a live turn at about 400. So a
    task of some 350 pairs or more that paused and then met a restart is stopped as too large and cancelled.

    The notes the answer keeps of the paused task cost memory, held for the whole answer and for each answer in flight.
    Measured in a test process, they are 4.2 MiB or 5.2 MiB for a task of 53,847 of the smallest tool parts (78 bytes
    each on the wire, the most that 4 MiB holds), besides the memory to decode it.

    A reply to the answer that is too large before the agent names the task again ends the turn as any other does.
    Agent Kourier cancels the task that was answered, once, and the answer is not sent again. The task is not read
    first, and not parked again for a person to answer into the same reply.

    The thread is told a sentence of its own, `what the agent sent after the answer was more than Agent Kourier can read or hold, so the turn stopped and its task is being
    cancelled. The agent may have acted on the answer.`: the agent may have taken the answer, and what it sent after it
    was not read.

- **An answer over 4 MiB** is not read either. The answer to `GetTask` carries the task with its whole history, so a
  long task with large tool results can pass it. The turn ends in the same way wherever it reads its task:

    - after a lost stream
    - after a stream that ended with the task settled and no final task
    - when it follows a task again after a restart
    - when a person's answer or text reply to a paused task reads the task
    - when the read after an answer of unknown outcome meets it

    The task is read once and not tried again, since the same answer would come again. A person's answer to a paused
    task also reads the task first, to tell what is new in the reply: when that read is too large, the answer is sent
    without it.

- **A cancel whose answer is over 4 MiB** is counted as cancelled, and it is not verified. An a2a-go server answers every
  cancel, and a repeat of one that already took, with the whole task, and only a refusal is a small error (shown in a
  test against a real a2a-go handler; **not confirmed on kagent**).

    So Agent Kourier counts such a cancel as done, and so does the cancel of a pause that timed out or was cancelled.
    The task is ended and the record cleared; otherwise a thread held behind a task that was over for good would stay
    held.

    What it read of the answer is only that it was too large. An error that carries a large body (a 200 with a JSON-RPC
    error whose data is large, say) reads the same, so nothing is claimed of what became of the task.

    The audit log records the cancel as `failed response_too_large`, and a WARN says that the cancel is counted as done
    without being verified. The same goes for a cancel that the agent refuses as "cannot be cancelled" when the task is
    then too large to read.

- **A lookup that cannot read the list of tasks in full** does not send the turn. Before a message is sent again whose
  outcome is unknown, or that an earlier process queued, the agent's list of the context's tasks is read for one that
  holds it.

    Each task of a page carries its history, so a page over 4 MiB is asked for again at half the size, down to three
    tasks, and the pages after it at the size that fit. (Whether a backend continues a page token with another page size
    was not measured: an error on the first call after the size was lowered is taken as the list not read.)

    The lookup also gives up after **five minutes** for the whole walk, after **200 pages**, and on a page token that
    comes again. If an earlier page held the turn, that task is the answer.

    If none did, Agent Kourier does not know whether the agent already has the turn and cannot find out. So it **does
    not send the turn again**: it fails, and the thread is told.

    This is for an agent that can list tasks. An agent that cannot (A2A 0.3, kagent 0.9.x) is still sent the turn,
    which may run twice. Recovery after a restart follows the recorded task first, and the queued message then fails
    the same way; nothing is asked for again and again.

    A reply that this process queued, and that the agent refused as busy or not ready, or that was held behind a task
    and never sent, is not in this case. The agent does not have it, so it is sent when the agent is free, whatever the
    list says, and a WARN says so.

    A send that failed in any other way before a task was named (a JSON-RPC error such as -32603, say) is in this case,
    since the agent may have started the task and failed on the way back.

- **An agent card over 1 MiB** is no answer. It is read when a connection is opened, so a call that had to open one (a
  lookup, a cancel, a follow) can meet it, with nothing sent and nothing read of any task.

    A card over 1 MiB is not counted as an answer past a bound:

    - a cancel that met it is not done
    - a lookup that met it is retried like any lookup that could not reach the agent
    - a follow that met it tells the thread `Agent Kourier could not connect to the agent: its agent card is too large to read, so the turn stopped. The task stays at the agent. Once the card is fixed, press Stop or restart Agent Kourier.`

    The task stays recorded and nothing follows it again by itself. Once the card is fixed, a channel member can press
    **Stop** on the notice to cancel the task and release queued replies without restarting, or restart Agent Kourier
    so recovery reads and follows it (a restart interrupts every turn of every tenant on that broker while it runs).
    The Binding's `BackendReachable` condition reports the card.

**What the thread shows.** When a turn stops, text that arrived before the bound was passed stays shown, cut to what a
message holds as it always was (12000 UTF-16 units in the Slack adapter, with a mark where it is cut). Then the thread
gets one fixed sentence, `the agent sent more than Agent Kourier can read or hold, so the turn stopped`, and the turn has
no final answer.

The sentence is the same for a reply of sixteen bytes after tool results that add up to megabytes and for a reply of
megabytes. It names no host and no size.

The difference from 0.1.6 is for a reply over 341 KiB. It used to end as any turn does, with the cut text. Now the turn
stops with the sentence and, when the agent had named a task, Agent Kourier cancels that task at the agent, once and
within 30 seconds, so the agent's later work is lost.

A reply that named no task has none to cancel, and an agent card over 1 MiB cancels nothing (see above). The text past
12000 units was never in the thread: what the bound keeps out of it is the turn's ending.

For a message that was not sent because the lookup could not be read in full, the thread gets: `Agent Kourier could not tell if the agent already started this message, as its task list could not be read in full, so it did not send it. The agent may be running it. To run it, post it again.`
A person who posts it again sends a new message, which is sent without a lookup.

The sentence is the same whichever way the list could not be read (too large at every page size, too slow, too many
pages). It is short enough for a thread to show whole: a notice's detail is cut at 200 units, and a test holds every
sentence of these to that.

**What to do.** Make the agent send less in one piece:

- have its tools trim what they return to what the model needs (a result of 2 MiB is on the order of half a million
  tokens, an estimate that is past the context of most models)
- keep a reply to what a person will read

Keep a thread's tasks small if the lookup notice appears.

There is no counter of replies that are between the old bounds and the new ones before you upgrade. After it, three
signals say what happened, and
[Troubleshoot](troubleshoot.md#the-thread-says-the-agent-sent-more-than-agent-kourier-can-read-or-hold) reads them:

- the turn outcome `response_too_large` (a turn that stopped) and `lookup_incomplete` (a message not sent, since the list of tasks could not be read in full), in `agentkourier_turn_outcomes_total`, which you can alert on
- the log lines of the turn, with the `error` that names the bound
- the audit row of the call that failed with `response_too_large`

### What the lower bounds buy, and what they do not

The bounds are of the bytes read. The memory it takes to read them depends on the shape of the JSON, which the backend
chooses, so they do not bound the memory. **A backend that is hostile, or that sends a shape you did not test, can take
the broker past the chart's default limit of 256Mi with two or three responses at once.**

Trust each AgentBackend as you trust code that runs in the broker's pod, or give a backend you do not trust a broker of
its own. A restart recovers the sessions, but it interrupts every turn of every tenant on that broker while it runs. A
bound on memory, a token budget for what is decoded, is not built in this release.

All of this was measured in a test process, not a pod: the Go test binary on a laptop (macOS), with the fake agent and
the client in one process and a baseline of about 40 MiB of resident memory. It ran through the broker's own client path
(a `Pool`, the `generic` dialect and the transport that enforces the bounds).

Each stream sent one event of exactly the bound and stayed open, all at once. Each call read an answer of exactly the
bound, all at once. Three runs of each, with `GOMEMLIMIT` off, or at 214748364 bytes (80% of 256 MiB).

*Text, the shape the first table is of: one long string.* A pod's baseline and its cgroup accounting were not measured.
The columns headed "earlier" were measured with a 10 MiB event and a 16 MiB answer, the bounds of a build made before
this release; 0.1.6 had no bound on an answer.

| | Earlier bounds | Now |
|---|---|---|
| Heap one open stream keeps after one event of the bound | 20 MiB | 4 MiB |
| Heap at the peak of reading one event of the bound | about 50 MiB | about 9 MiB |
| Heap at the peak of reading one answer of the bound | about 56 MiB | about 18 MiB |
| Open streams that reach 256 MiB of resident memory, `GOMEMLIMIT` off | 5 | about 32 (a few runs of 32 were under, and 40 were over) |
| Open streams that reach 256 MiB, `GOMEMLIMIT` at 214748364 | 7 to 8 | about 40 to 48 |
| Answers read at once that reach 256 MiB, `GOMEMLIMIT` off | 4 | 17 to 24 |
| Answers read at once that reach 256 MiB, `GOMEMLIMIT` at 214748364 | 5 to 8 | 25 to 32 |

*A data part of many small objects (`{"a":0},` repeated), at the bound: the shape that took the most memory of those tried.* Resident memory, over three runs:

| At once | 2 MiB event, now | 4 MiB answer, now | 10 MiB event, earlier | 16 MiB answer, earlier |
|---|---|---|---|---|
| 1 | 136 to 142 MiB | 232 to 254 MiB | 563 to 612 MiB | 853 to 900 MiB |
| 2 | 238 to 254 MiB | 434 to 457 MiB | 1095 to 1197 MiB | 1676 to 1798 MiB |
| 3 | 342 to 385 MiB | 638 to 704 MiB | | |
| 4 | 448 to 502 MiB | | | |

One 2 MiB event of that shape peaks at about 106 to 111 MiB of heap, about fifty times its size. Two of them come within
a few MiB of the default limit, and one answer does too (232 to 254 MiB), and one more of either passes it. The bound on
bytes does not stop that.

Streams that ended right after their event, instead of staying open, were no better in the text shape. Some runs of 32
streams reached the limit, and others did not by 64, as the garbage collector's timing decided.

Nothing bounds how many streams or calls are open at once. The `rateLimit.maxConcurrent` of a `botMessage` trigger
limits only the investigations that trigger starts. Size `resources.limits.memory` for the number of agents that can
answer at once, with the worst shape in mind, and see [the release that sets GOMEMLIMIT](#upgrade-to-the-release-that-sets-gomemlimit).

## Upgrade to the release that bounds what a trigger's regular expressions cost

This release holds the program of each regular expression of a Binding to a size, and the programs of a Binding to a
total, and reads only the head of a long field. A config within them loads as before.

The 512 byte cap on a regular expression did not bound what it costs. A regular expression of 504 bytes, `.{0,1000}`
written 56 times, compiles to 112002 instructions (counted with Go 1.27). The time to try a regular expression on a
message grows with that size and the message's length.

The regular expressions of the example Bindings in this repository are 10 to 98 instructions each (measured), so no
example, recipe or kind tier config comes near a limit. The current values are on
[Limits](../reference/limits.md#write-a-binding-an-agentbackend-or-a-chatconnection).

| Where | Limit | The error |
|---|---|---|
| One regular expression of a trigger's `match`, `exclude` or an `extract` entry | 2000 instructions | `spec.chat.triggers[1].match.title: regular expression compiles to 2002 instructions, more than the 2000 instruction limit; the regular expressions after it are not checked` |
| All the regular expressions of a Binding | 5000 instructions | `spec.chat.triggers[1].extract.state.regex: the regular expressions of the Binding compile to 5005 instructions with this one, more than the 5000 instruction limit for a Binding; the regular expressions after it are not checked` |

The instructions are those of the program that Go compiles the expression to (`.{0,999}` is 2000 and `a` is 3), not its
length in bytes. The check ends at the first regular expression it refuses, so a Binding that fails shows one error.
Fixing it can show the next, such as an expression that does not compile.

The API server cannot count instructions, so on the custom resource route it still creates the object. The broker then
refuses it as it refuses any invalid spec.

**What changes beyond the refusal.**

- **A regular expression reads the first 16 KiB of its field.** `match`, `exclude` and `extract` see the same head, cut
  on a character boundary. Before, they read the whole field.

    A match on text past 16 KiB no longer matches, and an expression that ends in `$` ends at the end of the head. An
    alert message does not come near it.

- **The events of one Slack channel are handled one at a time and in order, and different channels at the same time.**
  Before, one event at a time across all channels, so a slow match delayed every channel's acknowledgments.

    The broker now holds at most 16 events for a channel and 256 in all (a channel with none held always gets its
    first). An event past a bound is left unacknowledged, so Slack may send it again, and is counted in
    `agentkourier_slack_events_shed_total` and logged at WARN.

    Slack's retries are finite (not verified here), so a shed event can be lost. One that comes back after a later event
    of its channel was taken is handled after it: order within a thread holds only while the bounds do.

    A crash loses no more than before: an event is still acknowledged only after the broker has written it. When the
    broker is stopping, the events still waiting on a lane are not handled and stay unacknowledged.

    `agentkourier_slack_ack_duration_seconds` now counts from the moment the broker took the event off the connection,
    so it includes the wait behind the channel's earlier events.

**Check before you upgrade.** Run `agent-kourier dry-run` of the new release against your files, as in
[the release that bounds triggers](#upgrade-to-the-release-that-bounds-triggers-extract-entries-and-headers). It loads
them with the broker's loader and reports each error above without a token. It reads files, never the cluster, so on the
custom resource route give it the YAML you applied.

- **On the files route**, a file over a limit fails the load of the whole config. At start the broker exits with
  [code 2](../reference/cli.md#exit-codes) and names the field, and on a reload it keeps the last good config.
- **On the custom resource route**, a Binding over a limit is not served after the upgrade, since a restarted broker has
  no earlier good generation of it. It has `Accepted=False` with the reason `InvalidSpec`, and its channel has no
  Binding until you edit it.

An earlier release has none of these limits, so after a [rollback](#roll-back) such a config loads again.

**What the limits do not make small.** They cap the cost, and the cost they allow is a fraction of a second to a second
for each message. Go's regular expression engine does work in proportion to the instructions of the program times the
length of the text, so the time grows with both, and it grows when the CPU is shared with other work.

The benchmark `BenchmarkRegexCost` in `internal/trigger` measures it on 16 KiB fields, which is all a regular expression
reads. Run it on your own hardware with `go test ./internal/trigger -run '^$' -bench BenchmarkRegexCost -benchtime 3x`
(it is not part of `make test`).

One process, `GOMAXPROCS=1`, three runs of three iterations each, on an Apple M2 laptop with 8 CPUs (macOS arm64, Go
1.27, `-race` off). The load average was 14.3 before the runs and 10.4 after, which is not an idle machine. The times are
the median of the three, for one message whose six fields are 16 KiB each:

| | `.{0,n}` | `\pL{0,n}` |
|---|---|---|
| One regular expression of about 2000 instructions that finds no match (`one_regex_miss`) | 0.38 s | 0.62 s |
| The same, finding its match at the last byte (`one_regex_hit`) | 0.27 s | 0.30 s |
| A Binding at the budget of 5000 instructions: two matches of about 2000 that find their match at the last byte, and an exclude of about 1000 that finds none (`binding_at_budget`) | 0.67 s | 0.81 s |

The Binding took 1.8 times (`.`) and 1.3 times (`\pL`) the time of one regular expression that misses. It took 2.5 and
2.7 times the time of one that hits, which is about the 2.5 that its instructions say (5000 over 2000). A miss costs more
than a hit at the last byte, and a Unicode class costs more than the dot.

The figures swing with the load: an earlier run of the same benchmark, at a load average of 7 to 12, gave 1.5 seconds
for the dot's miss. They are for comparing the cases, not for sizing a machine; measure your own.

The time runs on the lane of the channel, so the channel's own events wait behind it first. But it is CPU: many busy
channels slow the acknowledgments of healthy ones too.

Validating a Binding at every cap, with 2156 regular expressions of 512 bytes, took 7 to 20 milliseconds
(`TestValidateOfAHostileBindingIsCheap` logs it with `-v`). Compiling every one of them with `regexp.Compile` took about
19 seconds in one measurement at a load average of about 3. Keep Bindings of channels that people you do not trust can
post in well under the limits.

## Upgrade to the release that caps the pause timeout and the thread TTL

This release refuses a config that sets `interactions.timeout` or `session.threadTTL` over its cap, and loads a config
within the caps as before. Both had a lower bound and no upper one. No example, recipe or kind tier config in this
repository sets either over its cap.

[Limits](../reference/limits.md) lists both.

| Field | Cap | The error |
|---|---|---|
| `spec.interactions.timeout` of a Binding | 168 hours (7 days) | `spec.interactions.timeout: 169h0m0s is out of range, must be at most 168h0m0s` |
| `spec.session.threadTTL` of a Binding | 8760 hours (365 days) | `spec.session.threadTTL: 8761h0m0s is out of range, must be at most 8760h0m0s` |

Both apply on both routes. On the custom resource route the API server also refuses a Binding over a cap when you
create or update it, with a rule of the CRD (`is out of range, must be at most 168h`, or `8760h`).

The retention of sessions needs the cap. It holds the sessions of a Binding that has left the config to the longest
`threadTTL` of any Binding that is in it, so a very long one made every tenant's orphaned sessions live as long.

!!! warning "Lowering a `threadTTL` deletes sessions"
    A `threadTTL` over the cap has to come down to 8760h or less, and that shortens how long the Binding's threads
    live. A thread that has been idle for longer than the new `threadTTL` expires: a reply in it gets the notice that
    the conversation has expired.

    A session idle for longer than the new `threadTTL` plus the 90 days of grace is deleted at the next sweeps of the
    retention, with its reply queue, interactions and outbox rows and the rest in
    [Stored data](../reference/stored-data.md#sessions-and-what-belongs-to-them). Only its votes are kept. A deleted
    session does not come back, and a [rollback](#roll-back) does not restore it.

    Lowering a Binding from 5 years to 8760h deletes the sessions of its threads that were idle for more than 455 days.
    Check how long the Binding's threads have been idle before you change the value.

**With the files route**, a Binding over a cap fails the config as any invalid file does. At start-up the broker exits
with [code 2](../reference/cli.md#exit-codes) and names the field, so the upgraded pod never becomes Ready. A running
broker that reloads keeps its last good config.

**With custom resources**, a Binding already in the cluster over a cap is not removed or changed. The upgrade restarts
the broker, which has no earlier generation of it to keep serving, so it does not serve that Binding. Its status says
`Accepted=False` with the reason `InvalidSpec` and the error above, and it takes no message until you lower the value.

Its own sessions are not deleted while it is not served. A broker that was already running when you edit a Binding over
a cap keeps serving the last good generation (the status says `InvalidSpec` and `serving generation N`). The next
restart takes the Binding out of routing, as
[what the custom resource route does not promise](../explanation/config-routes.md#what-the-custom-resource-route-does-not-promise) says.

Whether the API server lets you edit another field of such a Binding before you lower the value depends on how it
treats a stored value that breaks a rule. An ordinary update of such a Binding is accepted from Kubernetes 1.30 (see
[the chart's README](https://github.com/agentkourier/agent-kourier/blob/main/charts/agent-kourier/README.md)). Lower the
value in the same edit anyway.

**Other Bindings' sessions can be deleted by this, with no one editing them.** The sessions of a Binding that is not in
the config (one that was deleted) are held to the longest `threadTTL` of the Bindings that are served, and to at least
the default, plus the 90 days. A Binding that is not served drops out of that longest.

So while a Binding with a `threadTTL` of 5 years is not served, the sessions of deleted Bindings that it was keeping,
those idle for more than 180 days (the default, plus the 90), are past deleting at the next sweeps. Upgrading with such
a Binding does this, because the upgrade stops serving it.

Lower its `threadTTL` before you upgrade, with the warning above in mind. Or accept that the sessions of deleted
Bindings that were idle for more than 180 days, and for less than the old longest `threadTTL` plus 90 days, go.

**Check before you upgrade.** Run `agent-kourier dry-run` of the new release against your files, as in
[the release that bounds triggers](#upgrade-to-the-release-that-bounds-triggers-extract-entries-and-headers). It reports
each of these errors without a token. It reads files, never the cluster, so on the custom resource route give it the
YAML you applied, and list the Bindings in the cluster for a `threadTTL` or `timeout` over a cap
(`kubectl get akbinding -A -o yaml`).

An earlier release has no cap, so after a [rollback](#roll-back) a config over one loads again. Sessions deleted after you lowered a `threadTTL` stay deleted.

## Upgrade to the release that bounds namespaces, chat IDs, URLs, header values and durations

This release refuses a config over the bounds below and loads a config within them as before. These fields had no bound
in the schema or in the broker's own validation. One namespace writer could store an object as large as the API server
allows, and every broker keeps each object in memory.

No example, recipe, kind tier config or test fixture in this repository comes near one:

- the longest URL is under 100 characters
- a header value is under 20
- an `allowedNamespaces` list has one namespace
- a channel, a sender and a user group ID are 11 characters
- a duration is written in at most 5 (`2160h`)

[Limits](../reference/limits.md) lists every limit you can run into, and
[Security](../explanation/security.md#what-the-people-who-write-these-objects-can-do) says what the bounds do and do not
cap.

| Where | Bound | The error |
|---|---|---|
| `spec.allowedNamespaces` of an AgentBackend or a ChatConnection | 256 namespaces | `spec.allowedNamespaces: has 257 items, maximum is 256` |
| `spec.url` of an AgentBackend | 2048 bytes | `spec.url: is 2049 bytes, longer than the 2048 byte limit` |
| `spec.url` of an AgentBackend | no `?` and no `#` | `spec.url: must not have a query or fragment` |
| The `value` of a header | 4096 bytes | `spec.headers[0].value: is 4097 bytes, longer than the 4096 byte limit` |
| `spec.chat.channel` of a Binding | 32 bytes | `spec.chat.channel: is 33 bytes, longer than the 32 byte limit` |
| `from.id` of a trigger | 32 bytes | `spec.chat.triggers[1].from.id: is 33 bytes, longer than the 32 byte limit` |
| An entry of `spec.interactions.approverGroups` | 32 bytes | `spec.interactions.approverGroups[0]: is 33 bytes, longer than the 32 byte limit` |
| `spec.chat.acknowledgment.emoji` | 100 bytes | `spec.chat.acknowledgment.emoji: is 101 bytes, longer than the 100 byte limit` |
| The name of an `extract` entry, and so of a `closeWhen` key | 63 bytes | `spec.chat.triggers[1].extract: entry 1, in name order, is named with 64 bytes, longer than the 63 byte limit` |
| A value of `thread.closeWhen` | 256 bytes | `spec.chat.triggers[1].thread.closeWhen.state: is 257 bytes, longer than the 256 byte limit` |
| The text of a duration: `interactions.timeout`, `session.threadTTL`, `thread.cooldown`, `thread.maxIdle`, `rateLimit.per` | 64 characters | `spec.session.threadTTL: is 65 characters, longer than the 64 character limit` |

A mention's `name` over 63 characters and its `user` over 21 were refused before, by their patterns. The message now says the length, as the rows above do, and shows no value.

**The text of a duration.** The schema's pattern let through any run of numbers and units (`0h0h0h` and on), and the
broker read the value whatever the length of the text, so a duration could be as long as the object.

The broker now reads the text of the five durations before it becomes a duration, on both routes. It refuses one of
more than 64 characters, whatever its value, without showing it. A duration that is written the usual way is a few
characters.

**A `url` with a query or a fragment.** Before, such an AgentBackend loaded and passed the API server, and every
connection to it failed when the broker built the endpoint, so no probe and no turn on it could succeed. It is now
refused when it is read or written.

The rule is wider than the connection's: a `?` or a `#` anywhere in the `url` is refused, even one with nothing after
it. A bare `?` failed before too: the endpoint check kept it, and the card was fetched at a URL whose query held the
path. A bare `#` worked, because the endpoint drops it, and is now refused.

If the agent accepts it, move a token that rode in a query to a header with `valueSecretRef`. Drop a fragment, which an
HTTP client does not send.

A config over a bound is an invalid config, and the broker treats it as it treats the one in
[the release that bounds triggers](#upgrade-to-the-release-that-bounds-triggers-extract-entries-and-headers):

- **With files**, it exits at start-up with [code 2](../reference/cli.md#exit-codes) and names the field, and on a
  reload it keeps its last good config.
- **With custom resources**, the API server refuses the object when you create or update it, and an object already
  stored over a bound is not removed or changed.

The broker judges it one object at a time, as [What a bad object does](../explanation/config-routes.md#what-a-bad-object-does) says:

- a Binding over a bound that the broker has no earlier generation of is not served (`Accepted=False`, `InvalidSpec`)
- a Binding that names an AgentBackend over a bound is dropped with `BackendRejected` unless the broker holds that
  AgentBackend's last good generation
- the broker's own ChatConnection over a bound stops the start with exit code 2

Edit such an object before you upgrade. Whether the API server lets you change another field of a stored object that
breaks a rule depends on its version (see
[the chart's README](https://github.com/agentkourier/agent-kourier/blob/main/charts/agent-kourier/README.md)), so lower
the value in the same edit.

**Check before you upgrade.** Run `agent-kourier dry-run` of the new release against your files, as in
[the release that bounds triggers](#upgrade-to-the-release-that-bounds-triggers-extract-entries-and-headers). It reports
each of these errors without a token. It reads files, never the cluster, so on the custom resource route give it the
YAML you applied, and look in the cluster for a URL with a query or fragment
(`kubectl get akbackend -A -o yaml | grep -E 'url: .*[?#]'`).

An earlier release has none of these bounds, so after a [rollback](#roll-back) a config over one loads again. An
AgentBackend with a query or a fragment in its `url` loads again too, and fails each connection unless the fragment is a
bare `#`.

## Upgrade to the release that grants the ChatConnection's Secret

On `config.source: crds`, the chart now grants `list` and `watch` on the one Secret that the served ChatConnection reads,
by name, from `config.chatConnection` alone. The chart cannot read a ChatConnection that you apply yourself, so it takes
the Secret's name from the connection's: the Secret `slack` for `config.chatConnection: agent-kourier/slack`, in the
connection's namespace (the release's, when the value has no namespace).

The new value `config.chatConnectionSecret` names the Secret when it is called something else. The `rbac.secretNames`
entry for that Secret is no longer needed, and is not harmful: a name listed twice is granted once.

- **A new grant on upgrade.** An install on `crds` that sets `config.chatConnection` gains `list` and `watch` on one more
  Secret by name: the one named like the connection, or `config.chatConnectionSecret`. Nothing changes when
  `rbac.secretNames` already lists it or when `config.chatConnections` renders that connection (its
  `credentialsSecretRef` is granted instead, and no second Secret is added).

    The Secret may not exist, for instance when the connection reads a Secret of another name that `rbac.secretNames`
    lists. The broker never reads that Secret, because only the chart knows the derived name and the broker reads the
    ChatConnection's own `credentialsSecretRef`. So the grant goes unused and covers no Secret until one of that name is
    created in that namespace.

    Set `config.chatConnectionSecret` to the real name, so that the grant is on the Secret that is read. Check the
    render with `helm template ... | grep -A8 'kind: Role'`.

- **A connection in another namespace.** With `config.chatConnection: other-ns/name`, the chart now renders a Role and
  RoleBinding named `<fullname>-secrets` in `other-ns`, which it did not before when nothing else of yours named a
  Secret there.

    If a Role of that name exists there already, made by hand, the upgrade fails with `invalid ownership metadata`.
    Delete the hand-made Role first, or give it another name (the name the chart uses is `agent-kourier-secrets` for a
    release called `agent-kourier`).

- **Nothing else derives a grant.** A Binding's token Secret and a header's Secret on a resource you apply yourself
  still need `rbac.secretNames`, a Role of your own, or the team's own Role in its namespace: see
  [Let a team add its own Binding](migrate-config-source.md#let-a-team-add-its-own-binding).
- **A clearer status.** A Binding whose Secret cannot be read still says `CredentialsUnreadable`, and its message now
  says which cause it is. For a Secret in the Binding's namespace it names the Secret and, when the API server denied
  the read, the `list` and `watch` that Agent Kourier's ServiceAccount needs: [Binding status](../reference/binding-status.md).

Remove `config.chatConnectionSecret` from the values before a [rollback](#roll-back) to a release without the derived
grant: that release's values schema refuses a `config` key it does not have.

An install that dropped the `rbac.secretNames` entry for the ChatConnection's Secret has no Role for it after the
rollback. Restore the entry in the same change, or the pod exits with [code 3](../reference/cli.md#exit-codes) in a
loop. Keeping the entry until you are sure not to roll back avoids both steps.

## Upgrade to the release that limits the agents a Binding may name

An AgentBackend on `dialect: kagent-v1` can now set `spec.agents` to list the agent namespaces its Bindings may name in
`spec.agent.namespace`. The field is optional, and an AgentBackend without it behaves as before, so nothing changes
until you set it. [Security](../explanation/security.md#what-the-people-who-write-these-objects-can-do) says what it
bounds and what it does not.

```yaml
spec:
  dialect: kagent-v1
  agents:
    sameNamespace: true        # a Binding may name an agent in its own namespace
    namespaces: [shared]       # and any Binding that may use this backend may name one in shared
```

- **Set it only after the CRDs and the image are both new.** On the custom resource route the AgentBackend CRD changes
  (its schema hash with it). The chart applies it with the release when `crds.install` is true, or unset on
  `config.source: crds`. If you apply the CRDs yourself, apply `charts/agent-kourier/files/crds` again.

    A CRD that does not have the field refuses it from `kubectl` and Helm 4, and drops it silently from a client that
    does not ask the API server to refuse unknown fields ([Unknown fields](../explanation/config-routes.md#unknown-fields)).

    A broker older than this release ignores `spec.agents` on custom resources, so the Bindings are served with no
    limit: check `agentkourier_crd_schema_state` and the broker's version before you rely on it. On the files route an
    older broker refuses the file as a whole, because it does not know the field.

- **A Binding that no longer matches stops being served, on custom resources.** Setting or narrowing `agents` takes
  effect when the broker next reads the config. A Binding whose `agent.namespace` is not allowed is left out and says
  `AgentNamespaceNotAllowed` ([Binding status](../reference/binding-status.md)), and the others keep running.

    List every namespace your Bindings name before you apply it:
    `kubectl get akbinding -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,BACKEND-NS:.spec.agent.backendRef.namespace,BACKEND:.spec.agent.backendRef.name,AGENT-NS:.spec.agent.namespace`.

    **On the files route** nothing is dropped, because the config resolves all or nothing. A broker that starts on it
    exits with [code 2](../reference/cli.md#exit-codes) and serves nothing. A broker that reloads it keeps serving
    every Binding under the last good config, with the old limit or none, and sets `agentkourier_config_stale` to 1.

    Make sure every Binding's `agent.namespace` is allowed before you change the file.

- **A value that allows nothing is refused.** `agents: {}`, or `sameNamespace: false` with no `namespaces`, is invalid,
  and so is the field on an `a2a` AgentBackend. Both are refused by the API server and at load. The list holds at most
  256 namespaces ([Limits](../reference/limits.md)).
- **Before a rollback to an earlier release, remove `agents` and expect the limit to end.** An earlier broker ignores
  the field on custom resources and serves every Binding the AgentBackend would have admitted, in any agent namespace.

## Upgrade to the release that serves team connections

A team can bring its own Slack app. The platform team lists the team's namespace in the new value
`config.connectionNamespaces`, and the broker serves the team's ChatConnection beside its own
([Let a team bring its own Slack app](team-slack-app.md)).

The broker serves nothing new until that list admits a namespace. The chart renders `AGENTKOURIER_CONNECTION_NAMESPACES`
only for a non-empty list, and a broker without it serves its own connection alone.

A broker may also have no connection of its own, with `config.chatConnection` empty and the list set
([A broker with no connection of its own](team-slack-app.md#a-broker-with-no-connection-of-its-own)).
[A later release](#upgrade-to-the-release-that-admits-namespaces-by-label) adds a selector, and a broker that serves
every namespace. Some changes below apply to every install, list or not.

### Before you upgrade

- **Bring the CRDs to this release with the image.** All three CRDs changed, and each has a new schema hash:

    - the AgentBackend CRD gains `spec.agents`
      ([the release that limits the agents a Binding may name](#upgrade-to-the-release-that-limits-the-agents-a-binding-may-name))
    - the Binding CRD's trigger `type` enum gains `personMessage`, with rules (CEL) that say which fields that trigger
      takes ([A person's message](../reference/chat-triggers.md#a-persons-message))
    - the ChatConnection CRD's description changed (its fields did not)

    The chart applies them with the release when `crds.install` is true, or unset on `config.source: crds`. If you
    apply the CRDs yourself, apply `charts/agent-kourier/files/crds` first. Until all three match,
    `agentkourier_crd_schema_state` reports a mismatch, and an older Binding CRD refuses a `personMessage` trigger.

- **If you ran 0.3.0-rc.1 with an empty `config.chatConnection`, check your values.** Under rc.1 an empty
  `config.chatConnection` with exactly one `config.chatConnections` entry made that entry the broker's own connection,
  even with `config.connectionNamespaces` set.

    Now, with the list non-empty and `config.chatConnection` empty, the broker has no own connection, and that entry is
    a team connection. It is served as one if its namespace is on the list, and the chart refuses to render if it is
    not.

    The fix is to set `config.chatConnection` to the entry (`namespace/name`), which keeps it the own connection
    ([Release notes](../release-notes.md#a-broker-with-no-connection-of-its-own)). Values with `config.chatConnection`
    set, or with the list empty, mean what they meant.

- **Change the queries that match six series one to one.** `agentkourier_intake_total`,
  `agentkourier_chat_api_calls_total`, `agentkourier_slack_events_shed_total`, `agentkourier_slack_ack_duration_seconds`,
  `agentkourier_outbox_pending` and `agentkourier_outbox_oldest_age_seconds` gain a `connection` label. A query that sums
  over them, or selects by the labels it names, gives what it did.

    An expression that matches one of them with a series that has no `connection` label, such as
    `agentkourier_outbox_pending + agentkourier_reply_queue_depth`, returns nothing from the first scrape. Add
    `ignoring(connection)` or aggregate first ([Metrics](../reference/metrics.md#series-by-connection)).

- **Change log alerts on the reconnect line.** The WARN `connection attempt failed; retrying` is gone. A failed reconnect now logs `slack connection ended; connecting again`, with the error and the wait, once for
  each attempt ([Troubleshoot](troubleshoot.md#the-log-says-slack-connection-ended-connecting-again)).
- **Expect a new outcome on the approvals counter.** `agentkourier_approval_outcomes_total` gains `outcome="orphaned"`, and `agentkourier_interaction_timeouts_total` does not count those (see below).
  A dashboard that lists the outcomes by name needs the new one.

### What changes for every install

- **A database migration, 0029, runs at the first start.** On SQLite and on Postgres it:

    - adds a `connection` column to `outbox` and to `interaction_presses`, `NOT NULL DEFAULT ''`
    - replaces the index on the outbox's channel and thread with one that starts at the connection
    - makes the table `served_connections`

    The migration adds columns and a table, replaces one index, and rewrites no row. A row written before it, or by an older image
    after a rollback, has the empty connection. The leader gives such rows to the broker's own connection each time it
    starts.

    A broker with no own connection has none to give them to, and its leader refuses to start while any exist (exit
    code 2). Set `config.chatConnection` once so they get an owner, then unset it
    ([Troubleshoot](troubleshoot.md#the-pod-exits-with-code-2)).

- **Reconnects are paced by the broker.** After a failed attempt the broker waits 1 second, doubling to 60, each wait cut
  at random by up to half. A Retry-After from Slack is honoured up to 5 minutes ([Limits](../reference/limits.md#run-the-broker)).
  Before, the Slack library retried by itself up to 5 minutes apart.
- **`token_expired` on a reconnect stops the broker's own connection.** The process exits with
  [code 1](../reference/cli.md#exit-codes), as it does for the other rejected tokens; it used to retry without end. New
  tokens apply at a restart, as before.
- **A pause whose Binding is gone ends.** An approval or a question still waiting after its Binding was deleted used to
  stay pending, with its session, for as long as the broker ran.

    The sweep now ends it 5 minutes after the first sweep that finds it both past its deadline and without a Binding.
    It posts nothing, records it as `timed_out` in the store and as `orphaned` in the audit log and the metric, and
    leaves the agent's task waiting for input at the agent.

    Such pauses left by an earlier release, already past their deadline, are ended about 5 minutes after the new leader
    starts, and their sessions can then be purged.

- **`Ready` also needs `ApproversReadable`.** A Binding with `interactions.toolApprovals: true` and
  `interactions.approverGroups` has a new condition, which the leader sets by reading each group with the connection's
  bot.

    A bot that cannot read a group (the app lacks `usergroups:read`, or the group does not exist; Slack's answer for a
    disabled group has not been measured) makes the Binding `READY` `False` and `agentkourier_binding_ready` 0, where
    0.2.1 had it `True`. Turns still run.

    Read the Slack scopes in [Configure Slack](configure-slack.md#what-the-app-is-allowed-to-do) and the reasons in
    [Troubleshoot](troubleshoot.md#approversreadable) before you upgrade a broker whose alerts fire on
    `agentkourier_binding_ready == 0`.

- **Changing the broker's own connection tells the old one's Bindings.** This applies when you change
  `config.chatConnection` to another ChatConnection, or empty it, and all of these hold:

    - the broker served the old one before
    - the old one still exists
    - its namespace is not admitted (on `config.connectionNamespaces`, or, from
      [the release that admits namespaces by label](#upgrade-to-the-release-that-admits-namespaces-by-label), matched by
      the selector or every namespace)

    The old connection's Bindings then say `Accepted` `False` with `ConnectionNotServed`, and the leader counts them in
    `agentkourier_config_binding_rejections{reason="ConnectionNotServed"}`. So
    `sum(agentkourier_config_binding_rejections) > 0` fires until that ChatConnection is deleted or this broker serves it
    again, even when another release serves it.

    This happens with the list empty too. If the old one's namespace is admitted, it is served as a team connection and
    its Bindings are not told.

### Admit team namespaces in a second change

1. Upgrade with `config.connectionNamespaces` empty first, and check that the broker runs as before (below).
2. Then set the list in its own `helm upgrade`.

Until a team connection has been served, a rollback is the ordinary one. After, it needs the steps under
[Roll back](#roll-back-from-this-release).

Before you set the list:

- **Each app the broker serves needs `users:read`, the broker's own included, if it has one.** With a team connection to
  serve, the leader asks Slack which app each bot belongs to (`auth.test`, then `bots.info`), its own first if it has
  one, so that it serves one connection for each Slack app.

    Slack's documentation says `bots.info` needs `users:read` (not verified here). The manifest in
    [Configure Slack](configure-slack.md#what-the-app-is-allowed-to-do) has it, for the audit log's `users.info`.

    If the broker cannot tell whose bot its own token is, no team connection starts, and the leader logs that the
    identity of the own connection is not known yet. The own connection runs either way. A broker with no own
    connection has no such wait: it asks for each team connection's identity on its own.

- **One broker for each namespace.** Two brokers that admit one namespace both open Socket Mode on its apps, and Slack
  hands each event to one of them ([Troubleshoot](troubleshoot.md#the-status-of-a-binding-keeps-changing)).
- **Know how to see a Binding that is not served.** These connections have Bindings that say `Accepted` `False` with
  `ConnectionNotServed`:

    - a connection that is past the 16
    - one whose namespace was taken off the list after this broker served it
    - one that was the broker's own and is not now (and whose namespace is not on the list)
    - a second connection of a Slack app the broker already serves

    The leader counts those Bindings in `agentkourier_config_binding_rejections{reason="ConnectionNotServed"}` (a
    standby reads 0 for it, so sum over the replicas), which `sum(agentkourier_config_binding_rejections) > 0` includes
    ([Metrics](../reference/metrics.md)). `kubectl get akbinding -A` shows which Bindings. The Bindings of a connection
    in a namespace that was never on the list get no status and no count.

- **Size for the connections.** Each further connection adds about 0.4 MiB. At 16, the most one broker serves, the
  container's memory charge was 29 MiB under load
  ([chart README](https://github.com/agentkourier/agent-kourier/tree/main/charts/agent-kourier#footprint)). The default
  request of 64 MiB covers it.

### Check the upgrade

- The pod runs the new image and is ready:
  `kubectl -n agent-kourier get deploy agent-kourier -o jsonpath='{.spec.template.spec.containers[0].image}'` shows the
  release's digest.

    The namespace is your release's, and so is the Deployment's name. The chart makes it `<release>-agent-kourier`, or
    the release name itself when that already contains `agent-kourier`, or `fullnameOverride` when it is set.

- `agentkourier_chat_connected{connection="<namespace>/<name>"}` is 1 for the broker's own connection, if it has one, and
  for each team connection once its Secret is granted. A broker with no own connection that serves only team
  connections has an alert to add: [Metrics](../reference/metrics.md#alert-rules-for-a-broker-with-no-connection-of-its-own).
- `kubectl get akbinding -A` shows each Binding `READY` `True`, as before the upgrade, with two kinds of exception:

    - A Binding with `interactions.approverGroups` whose bot cannot read a group reads `READY` `False` with an
      `ApproversReadable` reason (and `agentkourier_binding_ready` is 0 for it), because `Ready` now needs that
      condition too.
    - A Binding on a ChatConnection that this broker does not serve says `Accepted` `False` with `ConnectionNotServed`.
      The connection is past the 16, is a second connection of one Slack app, or its namespace was taken off the list
      after this broker served it. Or it was the broker's own and `config.chatConnection` now names another or is
      empty, and its namespace is not on the list.

    One whose namespace was never on the list has no status from this broker
    ([Binding status](../reference/binding-status.md)).

### Roll back from this release

- **No team connection was ever served.** Roll back as [above](#roll-back), and take `config.connectionNamespaces` off
  the values if you set it: the chart of the earlier release refuses a `config` key it does not have.

    The earlier image ignores the new column and table, and writes its rows with the empty connection, which a later
    upgrade gives back to the broker's own connection.

    The new index stays. The earlier release deletes the settled outbox rows of an expired session by channel and
    thread, which an index that starts at the connection does not serve.

    So on SQLite each of those deletions reads the whole `outbox` table until you upgrade again. It costs time, not
    data (Postgres was not measured).

- **A broker with no connection of its own does not roll back in place.** 0.2.0, 0.2.1 and 0.3.0-rc.1 exit with
  [code 2](../reference/cli.md#exit-codes) on `config.source: crds` without `AGENTKOURIER_CHAT_CONNECTION` (read in their
  source, not run). A move to the ConfigMap route needs exactly one ChatConnection in its directory and refuses the list.

    Set `config.chatConnection` first (the move back is at the end of
    [Move a broker from its own connection to none](team-slack-app.md#move-a-broker-from-its-own-connection-to-none)),
    and follow the bullets here.

- **A team connection was served.** Do not roll back while any team connection has an unposted row. The guard is those
  rows, not whether a connection is served now.

    The outbox of an earlier release posts every unposted row through its one chat platform, so a post waiting for any
    team's connection would go out through the platform's app. A connection that was served and is not now (its
    namespace was taken off the list, or its ChatConnection was deleted) keeps its unposted rows for up to 7 days.

    While the connections are still served:

    1. End the team's pending interactions.
    2. Delete its Bindings.
    3. Check again that none is pending. One left after the delete is ended by the sweep 5 minutes after the first
       sweep that finds it both past its deadline and without a Binding.
    4. Check that no button press waits (the table `interaction_presses`, by `connection`).
    5. Wait until `agentkourier_outbox_pending{connection!="<own>"}` is 0 or absent on the leader while
       `agentkourier_outbox_pending{connection="<own>"}` is present (a failed scrape has no series at all). `<own>` is
       the broker's own connection as `namespace/name`, the value of `AGENTKOURIER_CHAT_CONNECTION` in the pod.

    The store says it directly: no row of the table `outbox` has `message_ref = ''`, an unset `abandoned_at` (`IS NULL`
    on Postgres, `= 0` on SQLite) and a `connection` that is neither `<own>` nor empty.

    Then take `config.connectionNamespaces` off the values in the same change as the rollback.

    To clear the rows of a connection that is no longer served, admit its namespace again so that they post. If its
    ChatConnection was deleted, have the team make it again under the same name, for the same Slack app (the rows post
    through whatever app the new object's tokens belong to).

    Or wait out the 7 days: the outbox abandons a row older than that, which drops its text and keeps the row.

    The steps are in [Let a team bring its own Slack app](team-slack-app.md#take-it-back).

- **Remove every `personMessage` trigger from every Binding** before a rollback to 0.2.1 or earlier, as `progress` is
  removed [above](#roll-back). Those releases know only the trigger types `mention` and `botMessage`.

    On the files route one `personMessage` trigger fails the whole config: the broker exits with
    [code 2](../reference/cli.md#exit-codes) at start, and a running broker that reloads keeps its last good config. On
    custom resources the older broker refuses that Binding as invalid (`Accepted` `False` with `InvalidSpec`) and does
    not serve it.

- **Remove `spec.agents` from every AgentBackend** before a rollback, as [that section](#upgrade-to-the-release-that-limits-the-agents-a-binding-may-name) says.

## Upgrade to the release that admits namespaces by label

A broker on custom resources can now admit the namespaces whose ChatConnections it serves by their labels, with the new
value `config.connectionNamespaceSelector`, beside or instead of `config.connectionNamespaces`. A broker with no
connection of its own and neither of them serves the ChatConnections of every namespace
([Let a team bring its own Slack app](team-slack-app.md#3-the-platform-team-admits-the-namespace)).

```yaml
config:
  connectionNamespaceSelector:
    matchLabels: {agentkourier.dev/serve: "true"}   # the namespaces labelled agentkourier.dev/serve=true
```

- **Values that work now need no change, and mean what they meant.** An own connection (`config.chatConnection`, or the
  one `config.chatConnections` entry) with no list is served alone. A list admits its namespaces, with an own connection
  or without.

    The new value defaults to `null`, which is no selector. The chart renders
    `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR` only for a selector, and adds `list` and `watch` on namespaces to its
    ClusterRole only for one that matches by label (`{}` matches every namespace and reads none).

- **Values with nothing set now install.** With `config.chatConnection` empty, no list and no `config.chatConnections`
  entry, the chart refused to render (`config.source crds ... needs config.chatConnection`). It now renders a broker with
  no connection of its own that serves every namespace, which is what `agent-kourier init` writes.

    Two or more entries with nothing else set are still refused. A Deployment of your own that sets neither
    `AGENTKOURIER_CHAT_CONNECTION` nor `AGENTKOURIER_CONNECTION_NAMESPACES` used to exit with
    [code 2](../reference/cli.md#exit-codes), and now serves every namespace.

- **A list of nothing but commas and spaces is refused.** A Deployment that sets `AGENTKOURIER_CONNECTION_NAMESPACES` to
  one exits with [code 2](troubleshoot.md#the-pod-exits-with-code-2) (`AGENTKOURIER_CONNECTION_NAMESPACES is set and names no namespace (only commas and spaces): unset it, or name the namespaces`),
  with an own connection or without.

    Before, a broker with an own connection read it as no list and served its own connection alone. The chart renders
    no such value.

- **Every namespace is for a cluster with one broker.** A broker on every namespace serves every ChatConnection of the
  cluster, another broker's own connection included. The two write the status of the same Bindings, and each opens
  Socket Mode on the same Slack apps, which splits their events
  ([Troubleshoot](troubleshoot.md#the-status-of-a-binding-keeps-changing)).

    Beside another broker, give each a list, a selector or its own connection alone.

- **A selector hands the choice to whoever sets namespaces' labels.** The broker reads the selector at start and follows
  the labels. A namespace that gains a matching label is admitted at the next read of the config, with no restart. One
  that loses it stops being served, and the Bindings of its connections say `ConnectionNotServed` once.

    Decide who may set that label before you set the selector.

- **The first log line says more.** On custom resources the `config route` line gains `connection_admission` (`all`, `list`, `selector`,
  `list+selector` or `own`) and, for a selector that matches by label, `connection_namespace_selector` ([Check it](install-with-helm.md#check-it)).

### Roll back from the release that admits namespaces by label

- **Take `config.connectionNamespaceSelector` off the values in the same change.** The chart of an earlier release refuses a `config` key it
  does not have (its values schema, read in the charts of 0.3.0 to 0.3.2, not run).
- **A broker with no connection of its own on every namespace, or on a selector alone, does not roll back in place.**
  In the same change, list the namespaces it serves now in `config.connectionNamespaces`, or set `config.chatConnection`.

    An earlier chart refuses values with no `config.chatConnection`, no list and no `config.chatConnections` entry
    (`config.source crds ... needs config.chatConnection`; read in their `_helpers.tpl`, not run).

    An earlier broker given neither `AGENTKOURIER_CHAT_CONNECTION` nor `AGENTKOURIER_CONNECTION_NAMESPACES` exits with
    code 2 at start. It does not read `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR` (read in the source of 0.3.0 to
    0.3.2, not run).

- **A broker with a selector beside an own connection or a list rolls back to those alone.** The connections it admitted
  by label are no longer served after the rollback, and their Bindings say `ConnectionNotServed` (read in the source of
  0.3.2, not run). Put their namespaces on the list in the same change to keep serving them.

## Upgrade to the release that serves Slack over HTTP

A Slack ChatConnection can now take its events and button presses over HTTP instead of over Socket Mode:
`spec.slack.mode: http`, with the chat listener that the chart's `chatListener` values open
([Configure Slack](configure-slack.md)). They arrive as Events API and interactivity requests that Slack signs with the
app's signing secret.

### What changes for every install

These apply whether or not any connection moves to HTTP mode.

- **A database migration, 0030, runs at the first start.** On SQLite and on Postgres it adds the table
  `press_deliveries`, which keeps a key of each button press for at least an hour. A press Slack sends again is then
  recorded once, in Socket Mode as in HTTP mode ([Stored data](../reference/stored-data.md)). It only adds a table.
- **The chart refuses `podLabels` that set `agentkourier.dev/role`**, with the chat listener on or off
  (`podLabels must not set agentkourier.dev/role: ...`). The leader writes that label on its own pod, and the chat
  Service selects it. Take the key out of `podLabels` in the values you upgrade with.
- **`AGENTKOURIER_POD_NAMESPACE` needs `AGENTKOURIER_CHAT_LISTEN`.** A Deployment of your own that sets the new variable
  without the chat listener exits with [code 2](troubleshoot.md#the-pod-exits-with-code-2). The chart sets it only with
  `chatListener.enabled`.
- **Socket Mode is unchanged.** A ChatConnection that does not set `spec.slack.mode` is in Socket Mode, as before, and its
  Secret keeps `botToken` and `appToken`. `chatListener.enabled` is false by default, so the upgrade adds no port,
  Service, Role or admission policy.

### Move a connection to HTTP mode

- **The chat listener needs cluster-scoped objects.** With `chatListener.enabled` and `rbac.create` the chart installs a
  ValidatingAdmissionPolicy (`admissionregistration.k8s.io/v1`) and its binding, `<fullname>-<namespace>-leader-label`,
  beside a Role that may patch the release namespace's pods ([Security model](../explanation/security.md#the-chat-port)).
  Whoever runs `helm upgrade` needs the right to create both kinds.
- **Run the chat listener on Kubernetes 1.33 or later.** The chart checks no Kubernetes version for the admission policy,
  on either route, and its tests run the policy on 1.33 and 1.37 only. The custom resource route requires 1.33 already.
  On the ConfigMap route, check the cluster's version yourself.
- **Upgrade first, then set the mode.** Upgrade the chart, with the broker and the CRDs, before any ChatConnection sets
  `spec.slack.mode`. A broker of an earlier release does not know the field:

    - on the ConfigMap route it refuses it (`spec.slack: unknown field`, exit code 2)
    - on custom resources, once the later release's CRDs are installed, it ignores it and runs the connection in Socket
      Mode, which needs `appToken` ([Troubleshoot](troubleshoot.md#the-pod-exits-with-code-2))

    CRDs of an earlier release do not have the field either, so the API server refuses it there (or drops it, for a
    client that does not ask for strict field validation).


To move a connection that runs in Socket Mode to HTTP mode, after the upgrade:

1. Add `signingSecret` to its Secret. Keep `appToken` there until the move is done, so that you can go back by removing
   the mode.
2. In one `helm upgrade`, set `chatListener` (and its Ingress, and `networkPolicy.chatFrom` if the policy is on) and the
   connection's `spec.slack.mode: http`. A team's ChatConnection is the team's to change, on a broker whose chart has the
   chat listener on.
3. In the app's settings, turn Socket Mode off, and set the Events and Interactivity request URLs. Slack checks them
   against the broker that now serves them ([Configure Slack](configure-slack.md), steps 2 and 7).

Between steps 2 and 3 the broker takes nothing over Socket Mode, and Slack does not yet send over HTTP. What Slack does
with the events of that time is Slack's, and not checked here. Make the two changes close together, at a quiet time.

Run HTTP mode on Postgres with two replicas. With SQLite every rollout leaves Slack nothing to answer it until the new
pod leads ([High availability](../explanation/high-availability.md#slack-in-http-mode)).

### Roll back from the release that serves Slack over HTTP

- **Put every connection back in Socket Mode first**: remove `spec.slack` from its ChatConnection, with `appToken` in its
  Secret, and turn Socket Mode back on in the app. A broker of an earlier release cannot run a connection in HTTP mode,
  and on the ConfigMap route refuses `spec.slack` whatever it holds (above).
- **Take `chatListener` and `networkPolicy.chatFrom` off the values in the same change.** The chart of an earlier release
  refuses keys it does not have (its values schema, read in the chart of 0.4.0, not run).
- **The table `press_deliveries` stays, unread.** 0.4.0 does not read it and records each delivery of a press, as it did.
  At start it logs at WARN `the database schema is newer than this build of Agent Kourier`, with
  `newest_known_migration` 29 and `newest_in_database` 30, and starts (read in the source of 0.4.0, not run).

## Upgrade to the release that shows each Binding's connection

The chat IDs of a Binding are checked as in 0.4.0, so every Binding that 0.4.0 took loads as it did. The schema and the
broker's load hold `chat.channel`, a `botMessage` trigger's `from.id`, a mention's `user` and
`interactions.approverGroups` to Slack's shapes and to the same length caps, with the same messages. What changes:

- **New columns in `kubectl get`.** `kubectl get akbinding` shows `CONNECTION`, the name of the Binding's ChatConnection,
  before `CHANNEL`. `kubectl get akconnection` shows `PLATFORM` between `NAME` and `AGE`; it showed `NAME` and `AGE`
  alone before. A script that reads the columns by position needs the new order.

    The Binding and ChatConnection CRDs change, and their schema hashes with them. The chart applies them with the
    release when `crds.install` is true, or unset on `config.source: crds`. If you apply the CRDs yourself, apply
    `charts/agent-kourier/files/crds` again.

- **Two more reasons a Binding can be refused for.** The broker checks a Binding once more against the platform of its
  ChatConnection when it reads the two together. It refuses one that names an ID of another shape with
  `InvalidPlatformID`, or that asks for a feature the platform does not serve with `UnsupportedOnPlatform`
  ([What each platform supports](../reference/platforms.md)).

    The schema holds Slack's shapes already and Slack serves every feature the broker checks, so no Binding on Slack
    gets either. `agentkourier_config_binding_rejections` has a series for each, at 0.


**Roll back.** No stored object depends on this release: the chat ID rules are 0.4.0's. The CRDs of 0.4.0 have neither column.

## Upgrade to the release that takes webhooks

A ChatConnection can take signed webhooks from another service: `spec.platform: webhook`, on the chat listener
([Start agents from webhooks](receive-webhooks.md)). The platform is experimental. A config of Slack connections loads as
it did in 0.5.0.

What changes for every install:

- **Apply the CRDs again.** The ChatConnection CRD changes for the platform `webhook` and `spec.webhook`. The Binding CRD
  changes for the trigger type `webhookEvent`, the output `none` and a webhook Binding's channel. Their schema hashes
  change with them.

    The chart applies them with the release when `crds.install` is true, or unset on `config.source: crds`. If you
    apply the CRDs yourself, apply `charts/agent-kourier/files/crds` again.

    Until then the API server refuses a webhook ChatConnection. A broker on custom resources logs at WARN
    `the schema hash of a CRD is not the one this broker was built with` and sets
    `agentkourier_crd_schema_state{state="mismatch"}` to 1 for the two CRDs. The same apply takes the changes for
    Microsoft Teams ([below](#upgrade-to-the-release-that-takes-microsoft-teams-chatconnections)).

- **`agentkourier_chat_listener_requests_total` has two new labels**, `platform` and `connection`
  ([Metrics](../reference/metrics.md)). A rule that sums the counter, or selects by `outcome` alone, reads as before. A
  rule or a recording rule that keeps every label gets more series: one for each platform and connection the leader
  serves, and `unknown`.
- **Webhooks add no database migration** and no chart value. The migrations of this release are Microsoft Teams'
  ([below](#upgrade-to-the-release-that-takes-microsoft-teams-chatconnections)).

### Roll back from the release that takes webhooks

- **Delete the webhook ChatConnections and their Bindings first**, and turn the webhooks off at each service, which
  otherwise send to a URL that no longer runs. On the ConfigMap route, take them out of the config in the same change.

    A broker of 0.5.0 takes `spec.platform` `slack` alone, and neither the trigger type `webhookEvent` nor the output
    `none`:

    - on the ConfigMap route it does not load a config that holds them and exits with
      [code 2](troubleshoot.md#the-pod-exits-with-code-2)
    - on custom resources it refuses the connection and the Bindings that name it, and the refused connection still
      takes one of the 16 places (read in the source of 0.5.0, not run)

- **Then roll back the broker and the CRDs.** The CRDs of 0.5.0 do not have the platform `webhook`, so the API server
  refuses a webhook ChatConnection written after they are applied. What it does with one that is still stored is
  Kubernetes's own behaviour, not checked here.
- **Rules that select the listener counter by `platform` or `connection`** match nothing on 0.5.0, which has neither label.
- **The sessions that webhook events started stay in the store**, as the sessions of any deleted Binding do; 0.5.0 has no table to undo.

## Upgrade to the release that takes Microsoft Teams ChatConnections

A ChatConnection may now say `spec.platform: teams`, with a `spec.teams` block
([ChatConnection](../reference/chatconnection.md)), and the schema and the broker's load take Microsoft Teams' chat IDs
beside Slack's. The broker runs a Microsoft Teams connection in `http` mode, on its chat listener, or in `socket` mode.
[What each platform supports](../reference/platforms.md) lists what it does not do yet.

The platform is experimental. What changes:

- **A Teams ChatConnection runs in `http` or `socket` mode.** Its fields:

    - `spec.teams.tenantID` and `spec.teams.appID` are required, each a GUID in lowercase hex
    - `spec.teams.mode` is `http` or `socket`, and `http` when left out
    - `spec.teams.notificationURL` is optional, an `https` URL whose path is the connection's own route,
      `/chat/teams/<namespace>/<name>`

    A Teams ChatConnection's Secret needs the key `clientSecret`, in either mode. `spec.teams` on a Slack connection, and `spec.slack` on a
    Teams one, are refused.

    A Teams ChatConnection in `http` mode needs the chat listener (`AGENTKOURIER_CHAT_LISTEN`); with none it is not run.
    As the broker's own connection it stops the broker's start with a wiring error that says why. As a team's
    connection it is not started, and the broker logs why.

    In `socket` mode it needs no chat listener: the leader opens a WebSocket to Microsoft Teams, which Microsoft calls a
    public preview. Nothing changes for a Slack connection.

- **Other apps' posts come through Microsoft Graph.** Microsoft Teams sends a bot no post of another app, so a Teams
  connection reads the bound channels' posts from Microsoft Graph, in either mode:

    - by Graph's notifications at `spec.teams.notificationURL` when it is set, which needs the chat listener and a
      public HTTPS route to it
    - by polling the channels when it is not
      ([Alerts on Microsoft Teams](../reference/platforms.md#alerts-on-microsoft-teams))

    That is how an alert that Alertmanager posts through a Workflows webhook reaches a `botMessage` trigger. Graph reads
    under the resource-specific permission `ChannelMessage.Read.Group`, which the Teams app's manifest asks for and its
    install in the team grants. [Configure Microsoft Teams](configure-teams.md) sets up the bot, the app, the connection
    and the alert route.

- **Wider chat IDs at apply and load.**

    - `chat.channel` takes a Microsoft Teams channel ID, `19:…@thread.tacv2` or `@thread.skype`, and its cap goes from
      32 bytes to 140.
    - A `botMessage` trigger's `from.id` and a mention's `user` take a Microsoft Entra ID, a GUID in lowercase hex, and
      their caps go to 36 bytes (a Slack user ID is still bounded at 21 by its pattern).
    - `interactions.approverGroups` keeps Slack's shape and its 32 bytes.

    The messages of an ID with neither platform's shape now name both shapes, for example
    `spec.chat.channel: invalid channel "general": must be a channel ID such as C0123456789 (Slack) or 19:…@thread.tacv2 (Microsoft Teams), not a name`.
    A script that matches the earlier message needs the new one.

- **The broker holds each Binding to its own platform.** When the broker reads the Binding with its ChatConnection, it
  refuses these with `InvalidPlatformID`:

    - a Microsoft Teams ID on a Slack connection
    - a Slack ID on a Teams connection
    - a Slack channel or sender ID of 33 to 140 bytes (36 for a sender), which the schema now takes

    `approverGroups` on a Teams connection is refused with `UnsupportedOnPlatform`
    ([What each platform supports](../reference/platforms.md)).

    A Binding that 0.5.0 took has Slack's shapes within Slack's caps, and loads as it did. `agent-kourier dry-run` holds
    a Binding to Slack's shapes and caps, as before.

- **The Binding and ChatConnection CRDs change**, and their schema hashes with them. The chart applies them with the
  release when `crds.install` is true, or unset on `config.source: crds`. If you apply the CRDs yourself, apply
  `charts/agent-kourier/files/crds` again. [Limits](../reference/limits.md#write-a-binding-an-agentbackend-or-a-chatconnection)
  has the new caps.
- **A database migration, 0031, runs at the first start.** On SQLite and on Postgres it adds the table
  `teams_conversations`. It keeps, for each channel of a Teams connection, where to post to it and which team it is in,
  so that a restart or a change of leader posts where the channel's last activity said
  ([Stored data](../reference/stored-data.md)).

    The leader writes it from the activities of a Teams connection, and on custom resources deletes a connection's rows
    when its ChatConnection is deleted. It only adds a table. A broker of an earlier release, after a rollback, does not
    read the table or delete from it, and logs at start that the database schema is newer than its build.

- **A database migration, 0032, runs at the first start.** On SQLite and on Postgres it adds the table
  `teams_poll_positions`. It keeps where the polls of each channel of a Teams connection with no `notificationURL`
  stand, so that a restart or a change of leader resumes them ([Stored data](../reference/stored-data.md)).

    It only adds a table. A broker of an earlier release, after a rollback, does not read it or delete from it, and logs
    at start that the database schema is newer than its build.

### Roll back from the release that takes Microsoft Teams ChatConnections

**Delete every Teams ChatConnection, and every Binding that names a Microsoft Teams ID, before you roll back.** A broker
of an earlier release refuses `spec.platform: teams` and a Microsoft Teams ID as invalid.

- **On the ConfigMap route** it also refuses `spec.teams` as an unknown field, and the config does not load (exit
  code 2).
- **On custom resources** a Binding with a Microsoft Teams ID is refused with `InvalidSpec` and not served. A Teams
  ChatConnection, which has no status, is refused when the broker reads it. As the broker's own connection it stops the
  start (exit code 2); as a team's it is not served and each of its Bindings says `ConnectionRejected`.

The CRDs of an earlier release do not have `spec.teams` and hold each chat ID to Slack's shape and caps, so the API
server refuses a new write of such an object. No other stored object depends on this release.

On custom resources, a Teams ChatConnection deleted while this release still runs also takes its rows of
`teams_conversations` and `teams_poll_positions` with it. On the ConfigMap route, and for one deleted after the
rollback, the rows stay, and an earlier release does not read them.

## Upgrade to the release with the Stop button

An ordinary upgrade: no values key, migration or metric is added, removed or renamed.

- **The Binding CRD changes in a field's description only** (`chat.mentions`), and its schema hash with it. The chart
  applies it with the release when `crds.install` is true, or unset on `config.source: crds`. If you apply the CRDs
  yourself, apply `charts/agent-kourier/files/crds` again. Until you do, the broker logs a warning, `the schema hash of a
  CRD is not the one this broker was built with`, and `agentkourier_crd_schema_state` says the same; that stops nothing.
- **Threads show a Stop button** on running replies in alert and bot-trigger threads on Slack, and on failure notices
  that leave a task at the agent, on Slack and on Microsoft Teams ([What each platform supports](../reference/platforms.md)).
  It uses the Slack app's interactivity, which the question and feedback buttons already need, so the app needs no new
  scope or setting.
- **People declared in `chat.mentions` can now be mentioned from a delivered question**, not only from a reply
  ([Write a Binding](write-a-binding.md)). A Binding that declares people an agent may name in its questions notifies
  them after the upgrade; take a person out of `chat.mentions` if that is not wanted.

**Roll back.** No stored object depends on this release. A Stop button that this release posted stops nothing once the
broker runs the release before it: on Slack the press is dropped and the presser is told nothing; on Microsoft Teams
the presser is told `Agent Kourier received your press.` and nothing happens. A Stop press still waiting in the press
table when the broker goes back is deleted, and on Slack its presser is told `This question is no longer available.`

## Replace the experimental ADK add-on with the AX Task launcher

Keep the `addons.ax` block, the A2A address, and the add-on's SQLite volume or Postgres database.
Remove the old model-provider and model-credential settings before upgrading the chart. Set the
AX control-plane address, Task template, and dedicated callback credential. The agent image now
supplies its own model configuration. Set up the Gateway and HTTPS endpoint using
[Connect the AX add-on](connect-ax.md) before switching over.

The launcher's callback Secret lives in the release namespace and stays out of the broker's Secret grants. With the
add-on on and `rbac.create` on (the default), the chart therefore refuses `rbac.secretNamespaces` that lists the
release namespace: take it out and list the broker's own Secrets there in `rbac.secretNames`. With `config.source: files`,
the broker's Role in the release namespace now names single Secrets, those of `config.*`, the Postgres DSN
(`store.postgres.dsnSecret`) and `rbac.secretNames`, instead of every Secret there; add any other Secret there that the
broker reads to `rbac.secretNames`.

The replacement removes `ask_user`, ADK session memory, and the route that ran without AX. It
also retires the old image that served A2A from inside an AX Task. Point those Bindings to the new
add-on Service. If you ran only the old in-AX image, the launcher does not move the database out
of that sandbox. Keep a backup of the existing database before changing deployments.

On the first startup or takeover, submitted and working turns fail as interrupted. Legacy
questions waiting in `input-required` fail with a prompt to send a new message. Their task and
message IDs remain replayable under the configured retention, and a stale answer starts no AX
Task. Completed tasks and results stay readable under the same retention. The upgrade leaves
the old ADK session and event tables on disk. With Postgres, stop the old add-on replicas before
starting the replacement so the previous backend cannot take the same lease during the change.

## Upgrade to the release that ships the add-ons

This release adds two add-ons, both experimental, which the chart runs beside Agent Kourier only when their blocks under
`addons` turn them on ([Add-ons](../explanation/add-ons.md)). For the broker it is an ordinary upgrade:

- **No CRD changes, no migration and no changed values.** The CRDs are those of 0.6.0, and the broker's database schema
  is unchanged. The chart's new values are all under `addons`, with every add-on off, and a values file without them
  renders the objects it rendered on 0.6.0. No metric, label or log line of the broker changed.
- **An answered tool approval's ending changes**, on Slack and on Microsoft Teams. It shows one line for each tool, and
  the tool's name alone when the reply's card shows its arguments ([Tool approvals](agent-questions.md#tool-approvals)).
  An approval that paused before the upgrade and ends after it keeps the arguments on its line.
- **To turn an add-on on**, follow [Connect Claude Managed Agents](connect-claude-managed-agents.md) or
  [Connect the AX add-on](connect-ax.md). With `networkPolicy.enabled`, Agent Kourier's NetworkPolicy then also allows
  egress to the add-on's pods on port 8090.

### Move from the AX example of 0.6.0

For a new installation, use the [AX Task launcher](connect-ax.md). The old ADK example is retained
in the source for its release tag.

### Roll back from the release that ships the add-ons

- **Take `addons` out of the values first.** The values schema of 0.6.0 has no `addons` and refuses it, so
  `helm upgrade` to 0.6.0 with a values file that holds the block fails to render.

    Rolled back, the release no longer has the add-ons' Deployments, Services and other objects. Each SQLite claim,
    `<fullname>-<name>-data`, stays unless `persistence.retainOnUninstall` was `false`, and an add-on's Postgres
    database is not touched.

- **Delete or repoint the AgentBackends and Bindings that name an add-on's Service** before the rollback: once the add-on is gone they
  have no agent to reach.
- **An approval prompt that this release posted and 0.6.0 ends** gets 0.6.0's ending, with each tool's arguments in
  full. 0.6.0 reads the stored request and ignores the mark this release adds to it (read in the source of 0.6.0, not
  run).

## Upgrade to the release that serves many Claude Managed Agents

This release changes only the experimental Claude Managed Agents add-on. Agent Kourier itself, its CRDs and its database
schema are 0.10.1's ([release notes](../release-notes.md#version-0110)).

- **The single agent runs at most 8 turns at once.** If the agent of `addons.cma.agentId` may run more turns than that
  at once, raise the bound before the upgrade: with managed agents off, set `CMA_MAX_RUNNING_TURNS_PER_AGENT` in
  `addons.cma.extraEnv`, from 1 to 100; with them on, set `addons.cma.managedAgents.maxRunningTurnsPerAgent`. A new
  message past the bound is answered busy, and Agent Kourier sends it again after a backoff; an answer to an approval
  past it is not sent again: the approval reopens and the person answers again.
- **Nothing else to do.** With `addons.cma.managedAgents.enabled` off, the default, the add-on keeps serving the single
  agent with its store, its sessions and its threads. The single agent is deprecated: to move it, see
  [Move from the single agent](connect-claude-managed-agents.md#move-from-the-single-agent).
- **To serve many agents**, follow [Connect Claude Managed Agents](connect-claude-managed-agents.md).

### Roll back from the release that serves many Claude Managed Agents

- **Take `addons.cma.managedAgents` out of the values first.** The values schema of 0.10.1 has no such key under
  `addons.cma` and refuses it, so `helm upgrade` to 0.10.1 with a values file that holds it fails to render. With
  managed agents alone, 0.10.1 has no agent to serve: name the single agent (`addons.cma.agentId` and
  `environmentId`), or set `addons.cma.enabled: false`.
- **The `ClaudeManagedAgent` CRD and its resources stay**, since the chart keeps the CRD, but 0.10.1 serves none of them.
  Repoint or delete the AgentBackends and Bindings that name a resource's `status.url`.
- **Agents the add-on made for resources that define them stay in the workspace**, unarchived: 0.10.1 neither reads
  nor archives them. Delete the resources and wait for the archive before the rollback: the add-on logs
  `archived an agent the add-on made that no object defines` for each, and counts it in
  `agentkourier_cma_agent_writes_total{op="archive",outcome="ok"}` ([Archiving: sweeps](../reference/claude-managed-agents.md#archiving-sweeps)).
  Or archive the agents in the Claude console afterwards.

## Upgrade to the release with turn reports and turn limits

An ordinary upgrade: no values key, metric or label is removed or renamed, and Agent Kourier runs no migration
([release notes](../release-notes.md#version-0130)).

- **The Binding CRD gains `chat.report`**, and its schema hash changes. The chart applies it with the release when
  `crds.install` is true, or unset on `config.source: crds`. If you apply the CRDs yourself, apply
  `charts/agent-kourier/files/crds` again. Until you do, the API server does not know the field, the broker logs a warning,
  `the schema hash of a CRD is not the one this broker was built with`, and `agentkourier_crd_schema_state` says the same.
- **With managed agents on, the `ClaudeManagedAgent` CRD gains `turnLimits`, `agentRef` and `environmentRef`**, and
  `environmentId` is no longer required on its own: each resource names exactly one of it and `environmentRef`. Every
  resource you have stays valid. The chart applies this CRD with the release, whatever `config.source` is, unless
  `crds.install` is `false`. If you apply it yourself, apply `charts/agent-kourier/files/addons/cma/crds` **before** you upgrade the
  release. With the old CRD the add-on still serves your resources, but the API server refuses its writes of their status,
  which now has `environmentId`: a new resource gets no `url` and no `Ready` condition, and the add-on logs
  `a ClaudeManagedAgent status write failed`.
- **The Claude Managed Agents add-on migrates its own database** at its first start: it adds `id_claims`, which says
  which namespace holds an ID that a reference gives, and `cma_schema_migrations`, which records the migration.
- **With managed agents on, the add-on's ClusterRole gains rights**: `list` and `watch` on `agents` and `environments` of
  `managedagents.anthropic.m.agentkourier.dev`, and `get` on those two CRDs by name. The chart grants them. With
  `rbac.create: false`, grant them yourself before a resource uses `agentRef` or `environmentRef`: without them the add-on
  serves every other resource, and refuses those with `ReferenceNotReady`. It also logs a warning for each of the two kinds,
  whether or not the provider is installed. It finds the rights within a minute once they are granted, with no restart.
- **An agent with declared people is told its mention cap** in the first prompt of each new session. Nothing to do.
- **An alert on the outcome `unreachable`** of `agentkourier_turn_outcomes_total` needs `agent_error` beside it, to see the turns
  given up on because the agent answered with an error.

### Roll back from the release with turn reports and turn limits

- **Take `maxListCost` away first, if you set it.** A session keeps the budget it has, and 0.12.0 never raises one: once the
  session's whole spend reaches it, each later turn of that session fails. With `maxListCost` removed while this release
  runs, the add-on removes a session's budget before that session's next turn. A session that gets no message before the
  rollback keeps its budget: archive it in Claude Managed Agents before you roll back, and its context's next message starts a
  new session, without the old one's history. Claude Managed Agents takes a budget only when a session is created, so after
  a later upgrade a session whose budget was removed runs without a spend ceiling until it is archived.
- **Turn limits stop.** 0.12.0 does not read `turnLimits`: it serves the agent without them, and no turn has a time limit.
- **Name the IDs again**, if a `ClaudeManagedAgent` uses `agentRef` or `environmentRef`. 0.12.0 does not know them: it refuses
  the resource with `InvalidSpec`, and archives its sessions. Do this while this release still runs, in this order:

    1. Note the `agentId` and `environmentId` in each such resource's status. In one upgrade of the release, list them in
       the `agentIds` and `environmentIds` of every namespace that uses them: an ID listed for one namespace is refused to
       another that reaches it through its own `Agent` or `Environment`.
    2. Wait until every replica of the add-on logs `reloaded the allowlist`, which takes about a minute. A resource edited
       before that is refused with `IDNotAllowed`: its running turns fail, and its sessions are archived.
    3. In each resource, set `agentId` in place of `agentRef`, and `environmentId` in place of `environmentRef`, in one edit.
       A move to the same IDs ends no session and no running turn.

    Keep the IDs in the values you roll back with. `helm rollback` takes the old revision's values, whose allowlist does not
    list them: use `helm upgrade` with the chart of 0.12.0 instead.
- **Then take `agentReferences`, `environmentRefs` and `ownEnvironmentRefs` out of the allowlist**, if you set them. The values schema of 0.12.0
  refuses them, so the chart does not render.
- **Reports stop.** 0.12.0 does not read `chat.report`, and serves the Binding without it.
- **The databases need nothing.** The add-on of 0.12.0 opens the database this release has written.

## Upgrade to the release with the authoring page

An ordinary upgrade: no values key, metric or label is removed or renamed, and Agent Kourier runs no migration
([release notes](../release-notes.md#version-0140)).

- **The ChatConnection CRD gains `webhook.thread.whenMissing`**, and its schema hash changes. The chart applies it with
  the release when `crds.install` is true, or unset on `config.source: crds`. If you apply the CRDs yourself, apply
  `charts/agent-kourier/files/crds` again. Until you do, the API server does not know the field: `kubectl` refuses a
  ChatConnection that sets it, and a client that does not ask for that has it dropped, so the connection runs as `drop`
  and nothing on the object shows it ([Unknown fields](../explanation/config-routes.md#unknown-fields)). The broker logs a
  warning, `the schema hash of a CRD is not the one this broker was built with`, and `agentkourier_crd_schema_state`
  says the same.
- **A webhook connection drops an event without its thread, as before,** unless you set `whenMissing: keep`. The
  webhook recipes set it: if you copied a recipe's ChatConnection before this release, your copy still drops such events.
- **`agent-kourier try`** reports warnings, and the `try/v1` report gains `warnings`, `decode.droppedFrom` and
  `verdict.thread.missing`; `expect.from` can be `example`, and some of its words change
  ([release notes](../release-notes.md#version-0140)). A script that reads the report and refuses fields or values it does
  not know needs them; the exit codes are unchanged.

### Roll back from the release with the authoring page

- **Take `whenMissing` out of every webhook ChatConnection's thread first, on the ConfigMap route.** 0.13.0 refuses the
  field there (`spec.webhook.thread.whenMissing: unknown field`), and one object that fails fails the whole config, as
  [Roll back](#roll-back) describes. On custom resources 0.13.0 does not read the field, and drops events without their thread
  again.
- **The kept example events stay where they are.** 0.13.0's `try` does not read `examples/`, and the broker of either
  release never reads it.

## Upgrade the AX add-on to AX v0.4.0

This section is for releases of the experimental AX add-on up to 0.14.0, which build on AX v0.4.0-rc.2, when the add-on
moves to AX v0.4.0. If `addons.ax.enabled` is off, there is nothing to do.

AX v0.4.0 numbers two fields of a Task differently from v0.4.0-rc.2, the Gateway binding and the session ID. A launcher and
an AX control plane of different versions misread each other's Tasks, so a turn that starts while they differ fails. Move both
with the launcher stopped:

1. Let running AX turns finish. The launcher fails the turns that it finds unfinished when it starts again.
2. Set `addons.ax.replicaCount: 0` and run `helm upgrade` with the chart version you have. Agent Kourier cannot reach the
   add-on until step 4.
3. Upgrade the AX control plane to v0.4.0 with that release's `ax install`.
4. Restore `replicaCount` and run `helm upgrade` to the new chart version.

What changes with it:

- **AX's own runner runs every Task.** AX v0.4.0 always mounts the runner volume image that `ax install` configures, by
  default the one of its release, and ignores a runner inside the agent image.
- **`AX_SESSION_FILE` is gone.** AX sets `AX_SESSION_ID` to the session ID itself. An agent image that reads the file needs
  the change; the result wrapper reads neither.
- **`AX sandbox queued.` is no longer posted.** AX v0.4.0 has no queued state. `AX sandbox running.` is posted as before.
- **Failed Tasks kept for inspection stay under the launcher's control.** It recognizes the Tasks that the earlier release
  launched, and deletes them when `addons.ax.keepFailed` ends.

<!-- name-check: off -->
**Roll back.** Stop the launcher in the same way, and move AX and the chart back together. The earlier launcher does not
recognize the Tasks that this release launched and leaves them in AX: delete those with
`ax delete task <name> -a <atespace>`, with the value of `addons.ax.atespace`. Their names start with `kourier-`.
<!-- name-check: on -->

# Recipes

A recipe is a worked example of one use case: the Agent Kourier resources that connect a Slack or Microsoft Teams channel,
or a service's signed webhooks, to an agent, the agent they talk to (for three of the Slack recipes; `prompt-agent-teams`
reuses `prompt-agent`'s), and checks that show the mapping does what the recipe says. There are nine: the five chat
recipes and the four webhook recipes below. [`echo-agent`](echo-agent/agent/README.md) is not one of them: it is a plain
A2A agent with no model, with Agent Kourier files for it, which other guides use to try a connection, and it has no
recipe README of its own.

**A new team should start with [`docs-agent`](docs-agent/README.md).** It needs a model key and any cluster, and it
shows the whole path: a mention in a channel, an agent, an answer in the thread. **A team that wants its own agent
from a prompt, a model and a few MCP tools, without writing one, should start with
[`prompt-agent`](prompt-agent/README.md).**

## Pick a recipe

| Recipe | Starts from | You need | Runs on |
|---|---|---|---|
| [`docs-agent`](docs-agent/README.md) | An `@mention` in a help channel. A mention trigger, thread replies and feedback buttons. | A model provider's key, Docker to build the image, and Slack. The agent is an ADK (Agent Development Kit) program that speaks plain A2A (the Agent2Agent protocol) and searches a Markdown corpus through an MCP tool, citing the pages it used. | Any Kubernetes cluster that can reach the model provider. |
| [`prompt-agent`](prompt-agent/README.md) | An `@mention` in a channel. A mention trigger, thread replies and the agent's questions. | A model provider's key, an MCP server with the tools the agent may call, and Slack. The agent is defined in one YAML file in Pydantic AI's agent spec format (a prompt, a model, the MCP tools it may call), behind a small Python A2A server that refuses anything else; switching provider is a change to the `model:` line. | Any Kubernetes cluster that can reach the model provider and the MCP server. |
| [`prompt-agent-teams`](prompt-agent-teams/README.md) | An `@mention` in a Microsoft Teams channel, or an Alertmanager alert that a Workflows webhook posts there. A mention trigger, and a `botMessage` trigger for the card of Alertmanager's `msteamsv2` receiver, one thread per alert group. Experimental. | The `prompt-agent` recipe's agent, a bot registered in your Microsoft Entra tenant with its Teams app installed in the team, and, for alerts, a Workflows flow and Alertmanager 0.28.0 or later. | Any Kubernetes cluster that runs `prompt-agent`, with Agent Kourier 0.6.0 or later (0.5.x refuses `platform: teams`). |
| [`custom-bot-trigger`](custom-bot-trigger/README.md) | Another bot's post, such as a failed CI run. A hand-written `botMessage` trigger: `match`, `exclude`, `extract`, `thread` with a cooldown and `closeWhen`, `limits` and `promptTemplate`. | Your own A2A agent, and Slack. The recipe ships Agent Kourier resources only. Its `identity.userId` works only if your agent trusts the `X-User-Id` header. | Wherever your agent is. |
| [`sre-triage`](sre-triage/README.md) | An Alertmanager alert posted to Slack. A `botMessage` trigger written in full for Alertmanager's posts, one thread per alert group, and a read-only kagent agent that reads the cluster and can ask a question. | For the agent half: kagent 1.0.0-alpha5, Agent Substrate, a verifying front door and an OIDC token. Plus an Alertmanager Slack receiver, a model, and Slack. | The agent half runs only on this repository's kind full tier (a local cluster; `make e2e-full-up`). The Agent Kourier resources work with any agent. |

Four recipes start from a service's signed webhooks instead of a chat channel, through a ChatConnection of the `webhook`
platform. They are experimental, and need Agent Kourier 0.6.0 or later (0.5.x refuses `platform: webhook`). Agent Kourier
posts nothing on the service: the agent posts there with its own tools. `webhook-github` ships its agent too; the other
three ship the Agent Kourier resources only, and no agent: you run an A2A agent with that service's tools. Each needs the chart's chat listener reachable over HTTPS from
the service. Each README points at its page under [Start agents from webhooks](../../docs/how-to/receive-webhooks.md),
which has the steps from an empty account to a tested agent.

| Recipe | Starts from | The agent |
|---|---|---|
| [`webhook-github`](webhook-github/README.md) | A repository's webhook: a pull request opened or pushed to, and a comment that mentions the agent's machine user. | Reviews the pull request, and replies to the mention, as the machine user; the recipe ships it (the prompt agent's image and github-mcp-server). |
| [`webhook-bitbucket`](webhook-bitbucket/README.md) | A Bitbucket Cloud repository webhook: a pull request created or updated, and a comment that mentions the agent. | Reviews the pull request, and replies to the mention. |
| [`webhook-jira`](webhook-jira/README.md) | A Jira Cloud admin webhook: an issue created, and an edit of its summary or description. | Comments with a plan, and with a revised plan. |
| [`webhook-linear`](webhook-linear/README.md) | A Linear webhook: an issue created, an edit of its description, and a comment that mentions the agent. | Comments with a plan, a revised plan, and a reply. |

The [glossary](../../docs/reference/glossary.md) defines kind full tier, Agent Substrate, front door, dialect and A2A.
Each recipe's README defines them again where it first uses them.

The four Slack recipes also need a Slack app with a bot token and an app-level token, and the bot invited to the channel:
[Configure Slack](../../docs/how-to/configure-slack.md). `prompt-agent-teams` needs a Microsoft Teams bot instead:
[Configure Microsoft Teams](../../docs/how-to/configure-teams.md). The recipes use Socket Mode; to run one with Slack's Events API
instead, see [Slack in HTTP mode](#slack-in-http-mode). The recipes call the Slack Secret `slack`, as that guide and
[Install with Helm](../../docs/how-to/install-with-helm.md) do; each recipe's
Secret step says so.

## How the resources reach Agent Kourier

Each recipe applies its `kourier/` files as custom resources (`kubectl apply -f <recipe>/kourier/`), and the chart has
Agent Kourier read them from the cluster: `config.source: crds`, the chart's default route, which installs the
CustomResourceDefinitions with the release.
That needs a chart release that has custom resources, and Kubernetes 1.33 or later. Release 0.1.6 does not have that
route: `crds` and `config.source` are not among its values. Each recipe's README has the values and the commands, in
order. On 0.1.6, or to stay on a ConfigMap, the same files load as one (`config.existingConfigMap`, with
`rbac.secretNamespaces`, and `config.source: files` on a release that has custom resources); [Move the config between a ConfigMap and custom
resources](../../docs/how-to/migrate-config-source.md) moves an install from one to the other.

## Placeholders

A recipe's files load as they are. Where a value has to be yours, the file holds a placeholder that still passes the
resource's validation. Replace each one before you apply the recipe. `agent-kourier try` warns of, and `agent-kourier ui`
lists to fill, every value that holds `REPLACE` in upper case: the channels, the bot IDs and the agent's host below. The
other example values hold no `REPLACE`, so neither flags them; replace them all the same.

| Placeholder | Where | Replace it with |
|---|---|---|
| `CREPLACESRE`, `CREPLACECI`, `CREPLACEDOCS`, `CREPLACEPROMPT` | the channel in each Slack recipe's `kourier/binding.yaml` | The channel's ID (a Slack channel ID must match `^[CG][A-Z0-9]+$`, so the placeholder starts with `CREPLACE` and ends with the recipe). Each recipe has its own, so that recipes applied together never put two Bindings on one channel. |
| `B0REPLACEME` | `sre-triage` and `custom-bot-trigger`: `from.id` in the Binding, and the `bot` of the cases in `evals/triggers.yaml` | The `bot_id` of the bot whose posts the trigger reads. The dry run in the recipe's README prints it. |
| `19:REPLACE-prompt-teams@thread.tacv2` | `prompt-agent-teams`: the channel in `kourier/binding.yaml` | The Microsoft Teams channel's ID, `19:…@thread.tacv2`. |
| `11111111-1111-4111-8111-111111111111` | `prompt-agent-teams`: `tenantID` in `kourier/chatconnection.yaml` | Your Microsoft Entra tenant (directory) ID, in lowercase. Not flagged: a tenant ID must be a GUID, so it cannot hold `REPLACE`. |
| `22222222-2222-4222-8222-222222222222` | `prompt-agent-teams`: `appID` in `kourier/chatconnection.yaml`, and the bot's ID in `bots` and `webApplicationInfo.id` in `teams-app/manifest.json` | The bot's Microsoft Entra application (client) ID, in lowercase. Not flagged, as the tenant ID. |
| `33333333-3333-4333-8333-333333333333` | `prompt-agent-teams`: `id` in `teams-app/manifest.json` | A new GUID of your own, the Teams app's ID. Not flagged: the manifest is not a file the broker loads. |
| `REPLACE-ME` | `custom-bot-trigger` and the webhook recipes: the host in the AgentBackend's `url` (`http://REPLACE-ME.agents.svc.cluster.local:8080`) | Your A2A agent's URL. |
| `acme-...`, `acme/widgets`, `OPS`, `ENG`, and the zero account IDs | the webhook recipes: the agent's `identity` in `kourier/chatconnection.yaml`, the repository, project or team in `kourier/binding.yaml`'s `channel`, and the names the mention regexes look for | Your account, repository, project or team, as step 5 of the recipe's page under [Start agents from webhooks](../../docs/how-to/receive-webhooks.md) lists. Not flagged: they hold no `REPLACE`, and the recipe's example events are written with them, such as the repository, project or team the channel names. |

Other values are meant to be changed too (the receiver in `sre-triage`, the regexes in `custom-bot-trigger`, the model
name in `docs-agent`, the whole `agent.yaml` in `prompt-agent`); each recipe's "What to change" lists them.

## Applying several recipes

Each chat recipe installs the chart with `config.chatConnection` set (`agent-kourier/slack`, or `agent-kourier/teams` for
`prompt-agent-teams`) and neither `config.connectionNamespaces` nor `config.connectionNamespaceSelector`, so its
broker serves that one ChatConnection, with the Bindings whose `connectionRef` names it. The webhook recipes each ship a
ChatConnection of their own, in the namespace `acme-webhooks`, which a broker serves beside its own when it admits that
namespace (`config.connectionNamespaces`): [Before you start](../../docs/how-to/receive-webhooks.md#before-you-start) says how. To run more than one chat recipe
on one broker, apply each recipe's `kourier/` directory. Then:

- **The Slack and Teams recipes on two brokers.** Installed as these recipes install it, a broker serves its own
  ChatConnection alone (`config.chatConnection` set, and no namespace list or selector), so the broker of the Slack
  recipes does not serve `prompt-agent-teams`' ChatConnection, `teams` in the namespace `agent-kourier`. To run both in
  one cluster, install the Teams recipe's broker as a second release in the same namespace, named apart
  (`agent-kourier-teams`), with `crds.install: false`, since the CRDs are the first release's: its README's
  [Apply it](prompt-agent-teams/README.md#apply-it) step says how. Each broker then serves its own ChatConnection and
  writes the status of its own Bindings only. What follows is for the Slack recipes.
- **One ChatConnection.** Every Slack recipe ships the same one: `slack` in the namespace `agent-kourier`, whose Secret
  `slack` holds the keys `botToken` and `appToken` (`botToken` and `signingSecret` in [HTTP mode](#slack-in-http-mode)).
  The copies are one object, so applying a second recipe leaves it as it is (in HTTP mode, only once every copy you
  apply has `slack: {mode: http}`: see below). You create the Secret once.
- **One channel each.** A channel of a ChatConnection belongs to at most one Binding. The older Binding keeps it, and a
  second one for the same connection and channel is not served: `kubectl get akbinding -A` shows it `False` with the
  reason `Accepted:ChannelConflict`. Each recipe ships its own channel placeholder, so replace each with a channel of
  its own, and invite the bot to each channel.
- **The other objects are named apart.** No two recipes use the same kind, namespace and name.
- **Grant every Secret.** The chart grants `slack` itself, from `config.chatConnection`: it is the Secret that has the connection's name. Nothing derives
  the others, so `rbac.secretNames` lists the Secrets that the recipes you apply name besides it: `sre-triage-token` for `sre-triage` and `prompt-agent-bearer` for `prompt-agent`.

A Binding that is not served stops only itself; the others stay served, and its status says why. If you want a
ChatConnection of another name, change it in every recipe you apply, and in `config.chatConnection`. If its Secret has another name than the
connection's, change it in every recipe too, and set `config.chatConnectionSecret` to it.

On a ConfigMap, the files of several recipes go in one directory under names that do not collide
(`sre-triage-binding.yaml`, not `binding.yaml` twice), with one copy of the ChatConnection: the load refuses a second
(`duplicate of <file>#<n>`).

## Slack in HTTP mode

Every Slack recipe connects to Slack over Socket Mode, where Agent Kourier opens a WebSocket to Slack. Any of them can use
Slack's Events API instead, where Slack sends the app's events and button presses to Agent Kourier as signed HTTPS
requests. HTTP mode is experimental and needs 0.5.0 or later: the 0.4.0 chart's values schema refuses
`chatListener`, and its broker does not know `spec.slack.mode`. The Bindings, the agents and the checks stay as they are;
four things change, and
[Configure Slack](../../docs/how-to/configure-slack.md), on its **Events API (HTTP)** tab, has each step in full:

1. **The Slack app** has no app-level token. It has a signing secret, Socket Mode off, and the request URL
   `https://<host>/chat/slack/agent-kourier/slack` under both Event Subscriptions and Interactivity: the path is the
   recipes' ChatConnection, `slack` in `agent-kourier`.
2. **The ChatConnection** gets `slack: {mode: http}` in its spec, in `kourier/chatconnection.yaml`:

    ```yaml
    spec:
      platform: slack
      credentialsSecretRef: {name: slack}
      slack: {mode: http}
    ```

    Make the change in the `kourier/chatconnection.yaml` of every recipe you apply. The copies are one object, and a
    `kubectl apply` of a copy without the field removes it from that object again.
3. **The Secret `slack`** holds `botToken` and `signingSecret`, and does not need `appToken`.
4. **The chart's values** open the chat listener and expose it over HTTPS: `chatListener.enabled: true`, and an Ingress
   (`chatListener.ingress.enabled`, with its host and TLS) or another way to reach the chat Service. With
   `networkPolicy.enabled`, the chart also requires `networkPolicy.chatFrom`: the peers that pass Slack's requests on to
   the chat port (an ingress controller's pods, or an `ipBlock`).

Slack's check of the request URL succeeds only once Agent Kourier serves the connection, so set the URL after the install,
as Configure Slack's step 7 says.

## Writing or changing a recipe

This part is for people who edit a recipe or add one. You do not need it to apply one.

### Layout

```
examples/recipes/
  README.md          this page
  <recipe>/
    README.md        what the recipe does, how to apply it, what to change; sections in this order:
                     What it does / What you'll see in Slack / Prerequisites / Files / Apply it / What to change /
                     Checks / Limits, then any reference appendix
    kourier/         the Agent Kourier resources: AgentBackend, ChatConnection, Binding
    teams-app/       a Microsoft Teams recipe's app package: manifest.json (you add the two icons)
    agent/           the agent the Binding talks to
    evals/
      triggers.yaml  messages and what the Binding must make of each
      scenarios/     quality cases for the agent, as data for a person to read an answer against; nothing runs them yet
```

`kourier/` and `agent/` are separate so that `kubectl apply -f <recipe>/kourier/` applies Agent Kourier's three kinds and
nothing else, and so that the same directory also loads as a ConfigMap. Agent Kourier's file loader, which the tests
use, reads every `*.yaml` and `*.yml` file directly inside its config directory (subdirectories are not read) and
refuses any document whose `apiVersion` is not `agentkourier.dev/v1alpha1` or whose `kind` is not `AgentBackend`,
`ChatConnection` or `Binding`. A kagent `Agent`, a `RemoteMCPServer`, a `Role` or a Deployment in that directory makes
the whole load fail. So the files you give to Agent Kourier live in `kourier/`, each with `apiVersion`, `kind`,
`metadata.name`, `metadata.namespace` and `spec`, and everything the agent needs lives in `agent/` and is applied by its
own tooling.

A Secret is not one of the three kinds either, so a recipe cannot ship one. Its README names the Secrets the resources
refer to, and you create them yourself.

### What the tests check

`go test ./test/recipes` loads the `kourier/` directory of every recipe with the loader Agent Kourier itself uses, and
then resolves it with the same reference check. Each Binding's `agent.backendRef` and `chat.connectionRef` must name
an AgentBackend and a ChatConnection in that directory. With no namespace in the reference, the object must be in the
Binding's namespace; with another namespace, the object must list the Binding's namespace in `allowedNamespaces`. The
test fails, naming the file or directory, for a field the resources do not have, a document of another `apiVersion` or
`kind`, a reference that resolves to nothing, a recipe without a `kourier/` directory, or a `kourier/` directory with no
Binding. It does not check the Secrets, since you create them, and it does not check anything in `agent/` (a recipe's
own tests may: `go test ./test/kindmanifests` pins the manifests in `sre-triage/agent/`).

A chat recipe you add follows the rules above: the `slack` ChatConnection as it is (or, on Microsoft Teams, a
ChatConnection of its own), names no other recipe uses, and a channel placeholder of its own. The test also groups the
recipes by the platform of their ChatConnection and, for each chat platform, copies the group's files into one directory,
keeping one copy of a ChatConnection that is identical in several (the decoded objects are compared, so comments and
layout do not matter), then loads and resolves them and has the broker choose its one ChatConnection. It fails on a
recipe with ChatConnections of two platforms, a different ChatConnection under the same name, a second ChatConnection,
any other duplicate, and two Bindings on one channel. A recipe whose `kourier/` holds a ChatConnection of the `webhook`
platform is checked alone in the same way, since it ships its own. `go test ./internal/broker -run TestWebhookRecipe`
also runs each webhook recipe's files end to end, with a fake of its service and a stub agent.

### Trigger evals

An eval is a message and what the Binding must make of it. A recipe whose Binding has a `botMessage` trigger can pin
what that trigger takes in `evals/triggers.yaml`. The test builds the Binding from the recipe's `kourier/` directory,
with the loader's defaults applied, and hands each case's message to the same matcher the intake uses for a live message
(the one `agent-kourier dry-run` replays history through). A case whose result differs from `expect` fails the test; the
failure names the recipe, the case, what was expected and what came out, and, for a message of a named bot that no
trigger took, each trigger and the field whose regex turned it away (or the extract that found nothing). A recipe
without the file is not tested for this, and the test notes it in its verbose output.

```yaml
cases:
  - name: a firing alert
    binding: recipe/alerts          # namespace/name of a Binding in kourier/
    message:
      bot: B0REPLACEME              # the poster's bot ID; leave out for a person's message
      title: 'FIRING (1) - KubePodCrashLooping'
      link: 'https://alertmanager.example.com/#/alerts?receiver=slack-critical'
      fallback: '[FIRING:1] KubePodCrashLooping shop (critical) | https://alertmanager.example.com/#/alerts?receiver=slack-critical'
    expect:
      outcome: matched
      trigger: 0                    # zero-based index in the Binding's chat.triggers: 0 is the first trigger
      fields: { state: FIRING, alertname: KubePodCrashLooping, key: KubePodCrashLooping shop }
```

- A bot's message can set `text`, `title`, `link`, `fallback`, `footer` and `body`, the fields a trigger's regexes read,
  and `inThread: true` for a reply inside a thread. It needs at least one of the six: the Slack adapter drops a bot's
  message with none before any trigger sees it. A person's message sets `user` and `text` and needs both, for the
  adapter drops a person's message that lacks either.
- Each value is the raw string from the message's JSON as Slack delivers it, not what the Slack client displays: `text`
  is the message's top-level `text`, and the other five are the `title`, `title_link`, `fallback`, `footer` and `text`
  (the `body`) of the message's first legacy attachment (the others are not read). The adapter neither renders nor
  unescapes them. Copy the values from a real message's JSON, for example a `conversations.history` response, rather
  than from the screen.
- On Microsoft Teams, `bot` is the Microsoft Entra application ID of the app that posts, and `user` a person's Microsoft
  Entra object ID. Another app's post comes through Microsoft Graph, and its `body` is the text of its cards: each
  `TextBlock`, and each fact of a `FactSet` as `title: value`, one per line. A Workflows card's `text` is empty
  ([Alerts on Microsoft Teams](../../docs/reference/platforms.md#alerts-on-microsoft-teams)).
- `outcome` is one of `matched` (a trigger takes the message), `unmatched` (a bot the Binding names, but no trigger takes
  the message), `excluded` (all the match regexes of a trigger matched and its exclude regex turned the message away),
  `other_bot` (no trigger names the bot), `person` (a person's message, which no `botMessage` trigger sees) and `ignored`
  (a reply inside a thread by a bot the Binding names).
- `trigger` and `fields` apply to `matched` only. `trigger` is the zero-based index in the Binding's `chat.triggers`, so
  the recipes that list their `botMessage` trigger first use `trigger: 0`. `fields`, when given, must equal the
  extracted values exactly.
- A key the format does not have, a repeated key or a case name used twice fails the test, as does a Binding that is not
  in `kourier/`.

These evals judge one message at a time. They do not evaluate the thread cooldown, thread keys across messages (a case
sees the `key` it extracts, not whether a second message joins the first one's thread), the rate limit, the daily cap or
`closeWhen`, and they do not evaluate a `mention` trigger: on a Binding with no `personMessage` trigger, a person's message is always `person`. Those are covered by
the tests of the intake itself.

### Scenarios

`evals/scenarios/*.yaml` holds quality cases for the agent. Each file is one scenario, as data for a person to read an
agent's answer against; nothing runs them yet, so their shape may change. `go test ./test/recipes` checks every
scenario file of every recipe for that shape:

```yaml
name: checkout crashes at start   # what the case is about
app: checkout                     # the workload it is about
alert: KubePodCrashLooping        # what starts the case: an alert name, or `question:` with a person's question; exactly one
cause: '...'                      # what a good answer must name
evidence:                         # what a good answer cites
  - '...'
```

The test fails, naming the file, for a field the shape does not have, a missing or blank `name`, `app`, `cause` or
`evidence`, a blank evidence item, or neither or both of `alert` and `question`. A recipe without scenarios is not tested
for this. What a field refers to is for the recipe's own tests: `go test ./test/kindmanifests` requires `sre-triage` to
have exactly one scenario for each Deployment of its `faults.yaml`, and each of its alerts to be one the sandbox fires
for that app.

## Planned recipes

None of these exists yet.

| Recipe | Starts from | Shows |
|---|---|---|
| `sre-remediation` | A follow-up in a triage thread | Per-tool-call approval with approver groups |

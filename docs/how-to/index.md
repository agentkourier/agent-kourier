# How-to guides

For engineers who know what they want done: each guide is one task, with the steps to finish it on your own cluster.
The guides assume you know Kubernetes and Helm, and link to [explanation](../explanation/index.md) pages for the why.

## Install and connect

- [Install with Helm](install-with-helm.md): the chart, the Secrets and a first answer in a thread.
- [Configure Slack](configure-slack.md): the Slack app, its tokens and the ChatConnection.
- [Configure Microsoft Teams](configure-teams.md): the bot and its Teams app, its client secret, the ChatConnection, and
  Alertmanager's alerts through a Workflows webhook (experimental, 0.6.0 or later).
- [Create the Binding identity](create-binding-identity.md): choose a user ID or issue and store a bearer token.
- [Write a Binding](write-a-binding.md): your agent in your channel.
- [Let a team bring its own Slack app](team-slack-app.md): the team's ChatConnection and Secret, and how the platform admits the namespace: by name, by label, or every namespace.
- [Move the config between a ConfigMap and custom resources](migrate-config-source.md): the two upgrades, what to check,
  a team's own Secret grant, and the way back.

## Agents

- [Connect a kagent agent](connect-kagent.md): kagent 1.0 or 0.9.x.
- [Connect a generic A2A agent](connect-a2a-agent.md): any agent that streams A2A over JSON-RPC.
- [Connect the AX add-on](connect-ax.md): a launcher the chart runs beside Agent Kourier that starts a Google AX Task
  from your template, with your agent image, for each turn (experimental).
- [Connect Claude Managed Agents](connect-claude-managed-agents.md): agents in Claude Managed Agents, one per ClaudeManagedAgent a
  team declares, through the add-on the chart runs beside Agent Kourier (experimental).
- [Write an add-on on the kit](write-an-add-on.md): a new add-on in this repository, from the kit's reference backend
  to the tests that drive it on SQLite and Postgres.
- [Let the agent ask questions](agent-questions.md): answers from the thread.

## Alerts

- [Investigate Alertmanager alerts](investigate-alertmanager-alerts.md): an investigation in each alert's thread,
  with a trigger written in full.
- [Start investigations from any bot's messages](any-bot-trigger.md): a trigger written in full for another tool's
  bot.
- [Tune triggers with a dry run](tune-triggers.md): replay a channel's history before going live.
- [Try a sample before you go live](try-a-sample.md): run one input through a Binding on your own machine and see
  what the broker would do with it.
- [Author in the browser](author-in-the-browser.md): write a Binding, its connection and its backend in a page on your
  computer, with the broker's checks after each change (experimental).

## Webhooks

- [Start agents from webhooks](receive-webhooks.md): a signed webhook from another service starts a session of your agent,
  which answers on that service with its own tools, with what each HTTP answer to the service means and how to follow a
  delivery (experimental, 0.6.0 or later). One page for each service the recipes cover:
  [GitHub](webhooks/github.md), [Jira Cloud](webhooks/jira.md), [Bitbucket Cloud](webhooks/bitbucket.md) and
  [Linear](webhooks/linear.md).

## Recipes

- [Start from a recipe](recipes.md): a worked example with its Agent Kourier resources, its checks and, for some of
  them, its agent. Four recipes for Slack: `sre-triage`, Alertmanager alerts to a read-only kagent agent,
  `custom-bot-trigger`, a CI bot's failure posts to an agent of your own, `docs-agent`, answers from documentation, and
  `prompt-agent`, an agent defined by a prompt. One for Microsoft Teams (experimental), `prompt-agent-teams`, that agent
  with Alertmanager's alerts in a Teams channel. Four for webhooks (experimental), from GitHub, Jira Cloud, Bitbucket Cloud
  and Linear, of which only GitHub's ships an agent yet, each walked through from [Start agents from webhooks](receive-webhooks.md).

## Security

- [Put a verifying front door before kagent](front-door.md): verify the Binding's token and strip identity headers.
- [Rotate the Binding token](rotate-binding-token.md): by hand or on a schedule.

## Operate

- [Run two replicas (high availability)](high-availability.md): Postgres, two replicas on separate nodes, a budget
  for drains, and a failover drill.
- [Export metrics and traces](export-telemetry.md): Prometheus, OpenTelemetry and alerts worth having.
- [Upgrade](upgrade.md): a new build, a rollback, the move across the rename, the trigger changes (presets removed,
  limits required, fields renamed), and the release that takes Microsoft Teams and webhooks.
- [Troubleshoot an install](troubleshoot.md): from what you see to the cause and the fix.

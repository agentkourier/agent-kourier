---
description: >-
  Write the agent, not the chat integration. Agent Kourier carries messages between team chat and streaming A2A
  agents, one session per thread: it streams replies, relays the agent's questions and people's answers, starts
  sessions from alerts and other apps' posts, and recovers after a restart or failover. Slack is supported; Microsoft
  Teams, and webhooks from GitHub, Jira, Bitbucket and Linear, are experimental.
hide:
  - navigation
  - toc
  - footer
---

<div class="ak-hero" markdown>
<div class="ak-hero__lockup">
<img src="assets/brand/agent-kourier-mark.svg" alt="" class="ak-logo--light" width="88" height="88">
<img src="assets/brand/agent-kourier-mark-dark.svg" alt="" class="ak-logo--dark" width="88" height="88">
<h1 class="ak-hero__name">Agent Kourier</h1>
</div>

<p class="ak-hero__headline">Write the agent, not the chat integration.</p>

<p class="ak-hero__pitch">Agent Kourier carries messages between your team's chat and your agents, one session per
thread. Replies and questions come back in the same thread, and the session survives a restart or failover.</p>

<div class="ak-hero__actions">
<a class="md-button md-button--primary" href="tutorials/first-agent-in-slack/">Try it in a kind sandbox</a>
<a class="md-button" href="how-to/install-with-helm/">Install with Helm</a>
</div>
</div>

<div class="ak-strip">
<div class="ak-strip__group">
<p class="ak-strip__label">Chat</p>
<span class="ak-strip__name">Slack</span>
<span class="ak-strip__name">Microsoft Teams <small>(experimental)</small></span>
</div>
<div class="ak-strip__group">
<p class="ak-strip__label">Webhooks <small>(experimental)</small></p>
<span class="ak-strip__name">GitHub</span>
<span class="ak-strip__name">Jira</span>
<span class="ak-strip__name">Bitbucket</span>
<span class="ak-strip__name">Linear</span>
</div>
<div class="ak-strip__group">
<p class="ak-strip__label">Agents</p>
<span class="ak-strip__name">A2A</span>
<span class="ak-strip__name">kagent</span>
<span class="ak-strip__name">Claude Managed Agents <small>(add-on)</small></span>
<span class="ak-strip__name">Google AX <small>(add-on)</small></span>
</div>
</div>

!!! note "Status: v0.14.0"
    The current release is `0.14.0`: install the published chart and image with [Install with Helm](how-to/install-with-helm.md).
    The `v1alpha1` resource format can change before 1.0. The [release notes](release-notes.md) say what changed in each release.

    New in 0.14.0: `agent-kourier ui`, which is experimental, serves a page on your own computer for writing a Binding,
    its ChatConnection and its AgentBackend, with the broker's checks and example events run after each change
    ([Author in the browser](how-to/author-in-the-browser.md)), and each release carries `agent-kourier` for macOS and
    Linux ([The release](how-to/install-with-helm.md#the-release)). In 0.13.0 a webhook Binding began reporting how each
    of its turns ended to a Slack channel
    ([Report each turn's ending to Slack](how-to/receive-webhooks.md#report-each-turns-ending-to-slack)), and a `ClaudeManagedAgent`
    could limit what each turn spends and how long it runs
    ([Turn limits](reference/claude-managed-agents.md#turn-limits)) and reference an agent that Crossplane declares
    ([Reference agents that Crossplane declares](how-to/connect-claude-managed-agents.md#reference-agents-that-crossplane-declares)).
    In 0.12.0 `agent-kourier try` began running a Slack
    bot's message or a webhook delivery through a Binding on your own machine, with the broker's own code, to show which
    trigger matches it and the first turn the agent would get
    ([Try a sample before you go live](how-to/try-a-sample.md)). In 0.11.0 one experimental Claude Managed Agents add-on
    began serving the agents of many teams, each declared as a `ClaudeManagedAgent` in its team's namespace, and a
    resource could define its agent, which the add-on then makes and keeps in sync
    ([release notes](release-notes.md#version-0110)). In 0.10.1 the add-on stopped failing a turn whose
    session idles on a sandbox tool call that has already returned ([release notes](release-notes.md#version-0101)). In 0.10.0 the add-on began
    creating its sessions with the vaults you name, so an MCP server of the agent can get its credential from a vault
    ([release notes](release-notes.md#version-0100)). In 0.9.0 a **Stop** button in the thread cancels the agent's task,
    and a question the agent asks can notify the people a Binding declares ([release
    notes](release-notes.md#version-090)). In 0.8.0 the experimental AX add-on became a Task launcher that runs your own
    agent image in an AX Task ([Connect the AX add-on](how-to/connect-ax.md)). The Claude Managed Agents and AX
    [add-ons](explanation/add-ons.md) arrived in 0.7.0, both experimental. Microsoft Teams ([Configure Microsoft
    Teams](how-to/configure-teams.md)) and webhooks ([Start agents from webhooks](how-to/receive-webhooks.md)) arrived
    in 0.6.0, both experimental.

## What Agent Kourier handles

Without a broker, every agent that talks to chat needs its own code for threads, streaming, questions, restarts and
alerts. Agent Kourier does that work once for every agent you bind. It:

- keeps a session per thread
- queues replies that arrive while the agent works
- streams the answer into one message
- posts the agent's questions in the thread
- recovers each conversation after a restart
- holds the thread while a suspended agent is not running

The agent keeps its tools and task logic. A Binding connects a channel to any agent that serves streaming A2A.

A webhook connection (experimental, since 0.6.0) starts sessions from another service's signed events instead of chat
messages, and posts nothing. The agent answers on that service with its own tools.

An [add-on](explanation/add-ons.md) is an optional component released with Agent Kourier and run by its chart. It is
either an A2A front for an agent that has none or an agent of its own. Both add-ons are experimental:

- The [Claude Managed Agents add-on](how-to/connect-claude-managed-agents.md) puts each thread in a session of an agent
  there, with its tool approvals as buttons in the thread.
- The [AX add-on](how-to/connect-ax.md) starts a Google AX Task with your agent image for each accepted turn, and
  returns the command's output, which Agent Kourier posts in the thread.

The platform team runs Agent Kourier and owns the agent backends and the broker's own chat app. Each application team
connects its own agent to its own channel with a namespaced Binding, committed next to the agent's manifests.

With custom resources, a team whose namespace the platform admits can bring its own chat app as well
([Let a team bring its own Slack app](how-to/team-slack-app.md)). [Why a broker](explanation/why-a-broker.md) explains
the split.

<figure class="ak-film">
<video controls preload="none" playsinline poster="assets/film/agent-kourier-teaser-poster-16x9.jpg" aria-label="Agent Kourier teaser, 20 seconds, narrated">
<source src="https://media.agentkourier.dev/agent-kourier-teaser-16x9.0dc9f043ba9a.mp4" type="video/mp4">
<track kind="captions" src="assets/film/agent-kourier-teaser.en.vtt" srclang="en" label="English" default>
<a href="https://media.agentkourier.dev/agent-kourier-teaser-16x9.0dc9f043ba9a.mp4">Download the teaser (MP4, 20 seconds)</a>.
</video>
<figcaption>The teaser, 20 seconds, narrated with captions. <a href="demo/">Watch the full demo</a> (116 seconds), or <a href="demo/#a-cross-team-incident">a cross-team incident</a> (3 minutes).</figcaption>
</figure>

<div class="grid cards ak-home-cards" markdown>

-   :material-play-circle-outline:{ .lg } **Try it**

    ---

    Run Agent Kourier in a kind cluster against your own Slack workspace and a read-only kagent agent, and get your
    first answer in a thread.

    [:octicons-arrow-right-24: Your first agent in Slack](tutorials/first-agent-in-slack.md)

-   :material-kubernetes:{ .lg } **Install**

    ---

    Install the Helm chart on a cluster you already run, connect Slack, and bind your first agent to a channel.

    [:octicons-arrow-right-24: Install with Helm](how-to/install-with-helm.md)

-   :material-transit-connection-variant:{ .lg } **How it works**

    ---

    A thread is a session that resumes after a restart; two replicas on Postgres fail over. See what a
    [restart](explanation/delivery.md) or [failover](explanation/high-availability.md#the-duplicate-that-can-still-happen)
    can repeat.

    [:octicons-arrow-right-24: Architecture](explanation/architecture.md)

-   :material-new-box:{ .lg } **Microsoft Teams and webhooks**

    ---

    Experimental. Bind an agent to a Teams channel, or start a session per pull request or issue from a service's
    signed webhook.

    [:octicons-arrow-right-24: Microsoft Teams](how-to/configure-teams.md) · [Webhooks](how-to/receive-webhooks.md)

</div>

## A thread is a session

An alert lands in the channel. Agent Kourier opens a thread under it and hands it to the agent, which investigates and
answers there. People reply in the same thread and the same agent session continues.

<div class="ak-thread" role="figure" aria-label="An illustrated alert thread">
<div class="ak-thread__channel">#payments-alerts</div>
<div class="ak-thread__post ak-thread__post--alert">
<span class="ak-thread__who">Alertmanager</span>
<span><span class="ak-thread__alert-state">FIRING (1)</span> - PaymentsApiErrorRate</span>
</div>
<div class="ak-thread__post ak-thread__post--reply">
<span class="ak-thread__who">Agent Kourier</span>
<span>The 5xx rate rose at 14:02, two minutes after the 14:00 rollout of payments-api. The new pods fail their
readiness probe and restart. The last crash log ends with "pool size must be &gt;= 5".</span>
</div>
<div class="ak-thread__post ak-thread__post--reply">
<span class="ak-thread__who">Engineer</span>
<span>what changed in that rollout?</span>
</div>
<div class="ak-thread__post ak-thread__post--reply">
<span class="ak-thread__who">Agent Kourier</span>
<span>The ConfigMap payments-api-env changed DB_POOL_SIZE from 20 to 2. Nothing else in the Deployment differs from the
previous revision.</span>
</div>
</div>
<p class="ak-thread-label">An illustration of one alert thread, not captured output. The answers come from your agent;
Agent Kourier carries them.</p>

A repeat of the same alert attaches to its thread, and its resolve posts a note there. Agent Kourier reads the alert
your alerting tool already posts to the channel, on Slack or Teams, so your alerts arrive as before, whether or not Agent Kourier is running.

The docs have a [worked trigger for Alertmanager](how-to/investigate-alertmanager-alerts.md).
[Another tool's bot](how-to/any-bot-trigger.md) needs a trigger of its own.

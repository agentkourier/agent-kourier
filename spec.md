# Agent Kourier: Specification

| | |
|---|---|
| Status | Draft v0.3, revised after judge review and grilling session (Appendix B) |
| Date | 2026-09-29 |
| Owner | Travis Bickford |
| Distribution | Internal first, designed to be open-sourced later |

## 1. Summary

Agent Kourier is a Kubernetes-native broker that sits between the outside world and
A2A-speaking agents. It does three things:

1. Turns alerts (Alertmanager first) into agent investigations. An alert enters as the
   message Alertmanager already posts to Slack, read by a `botMessage` trigger (8.1, 8.2).
   Agent Kourier is not an Alertmanager receiver (D39).
2. Lets people talk to agents from a messaging app (Slack first), including answering
   the agent's questions.
3. Turns signed JSON webhook events of other services (a pull request opened, an issue
   commented) into agent sessions, through the `webhook` platform (D55). There the agent
   posts on the service with its own tools, and Agent Kourier posts nothing.

The first two paths meet in one place: an alert gets a thread under its message, the agent
posts its findings there, and anyone in the channel can reply in that thread to continue
the same agent session.

Agent Kourier is not an alert receiver. It reads the message Alertmanager already posts
to Slack, so existing alert notifications are untouched and an Agent Kourier outage never
loses a page.

Agent Kourier is always on. Agents may be suspended, scaled to zero, or restarting; Agent Kourier
holds the connection to Slack and wakes the agent by calling it.

The first deployment is a four-week pilot: one team, a read-only investigation agent,
and a separate kagent 1.0 alpha environment alongside the production kagent 0.10
install (section 12).

## 2. Problem and gap

Research on 2026-09-29 (sources in Appendix A) found:

- **kagent** has no webhook trigger (issue #2185, open, with a community `WebhookTrigger`
  CRD proposal and no maintainer progress since) and no Alertmanager, Grafana, or
  PagerDuty ingestion. Upstream has no maintained Slack integration: a full Slack bot PR
  (#1017) was closed unmerged, and the Slack template repo is a single-agent demo, last
  pushed 2025-08. Native `channels` support in 0.10.x applies only to OpenClaw/Hermes
  harness backends and is absent from the 1.0 types.
- A kagent maintainer stated that a third-party broker is needed for events that arrive
  while an agent is asleep, and that they are redesigning this area. The issue (#2261)
  was closed as not planned on 2026-09-27.
- **google/ax** is a sandbox orchestrator with a gRPC lifecycle API. It has no chat,
  webhook, or conversation concept. `TaskStatus.pending_approval` exists in its proto,
  but no code uses it; approval policies are a roadmap item. Agent Kourier reaches ax through
  an A2A server running as an ax task (6.3).

### 2.1 Prior art

| Project | Covers | Why Agent Kourier is still needed |
|---|---|---|
| giantswarm/klaus-gateway | Slack front door for kagent 1.0: A2A v1, HITL cards, streaming, per-user identity | Refuses any turn without a person's token, so alert-triggered runs are excluded by design. Coupled to Giant Swarm's platform. See 2.3. |
| apexlnc/kslack | kagent's closed Slack PR (#1017), moved to its own repo | Org transfer never happened; last push 2025-11 |
| eliasecchig/a2a-gateway | Generic A2A bridge to Slack, Discord, Telegram, Google Chat | No alert ingress, no kagent HITL, no Kubernetes resource model |
| gke-labs/kube-agents `a2a/gateway` | Backend-neutral chat adapter interface with a Slack adapter | Chat only. Worth reading for adapter interface shape. |
| zanglang/kagent-slack-bridge, a2a-slack-template | Minimal Socket Mode bridges | Targets kagent 0.10 URLs, single agent, no HITL |
| khook | Kubernetes events to kagent, with dedup | Kubernetes events only, targets the 0.x session API, last push 2026-01 |
| HolmesGPT, Robusta, argus, SherlockOps | Alert investigation with Slack output | Each is its own agent, not a gateway to arbitrary A2A agents |
| agentgateway | A2A and MCP proxy with auth, RBAC, rate limits | No chat or alert ingress. Complementary: recommended in front of the backend. |

### 2.2 The gap

The chat half of this problem is partly solved (klaus-gateway). The unsolved part, and
Agent Kourier's reason to exist, is the combination:

1. An Alertmanager alert, as the message Alertmanager posts to Slack, gets a thread that is also a live agent session.
2. Humans continue that session and answer agent interactions in the thread.
3. It works with any A2A agent, not one platform's roster.
4. It is configured declaratively and runs independently of the agents.

### 2.3 Why build Agent Kourier, not extend klaus-gateway or contribute upstream

Verified against source on 2026-09-29.

**Versus extending klaus-gateway**

| # | Benefit of Agent Kourier | Evidence |
|---|---|---|
| K1 | **Alert-driven runs are possible.** klaus-gateway makes every call as a person and states that "a turn without a person's token is refused instead of running as a machine identity." An alert has no person. Adding alert ingress there would reverse one of its core design principles, not just add a feature. | klaus-gateway `docs/kagent-a2a.md`, Identity section |
| K2 | **No platform prerequisites.** klaus-gateway requires Dex account linking, muster, agentgateway as the data plane, Giant Swarm roster annotations (`ui.giantswarm.io/*`), and a Harness admission label before an agent is offered. Agent Kourier needs an A2A endpoint and a Slack app. | `docs/deployment.md`, `docs/kagent-a2a.md` |
| K3 | **Public protocol, not private APIs.** klaus-gateway compiles against stubs generated from kagent's controller protos (`AgentTemplateService`, `AgentInstanceService`) and never fetches an agent card. Agent Kourier uses public A2A plus one published extension. kagent's A2A gateway creates a session when no `contextId` is sent, so nothing kagent-internal is needed. This means Agent Kourier works with non-kagent agents and is insulated from kagent's internal API churn during the 1.0 alphas. | klaus-gateway `pkg/kagent/gen`; kagent `docs/architecture/a2a-gateway.md` |
| K4 | **Team self-service.** klaus-gateway is configured through Helm values with one default agent. Agent Kourier's namespaced `Binding` lets application teams wire their own channel to their own agent without touching platform configuration. | `docs/deployment.md` |
| K5 | **Roadmap control.** klaus-gateway has four human contributors, all at Giant Swarm, and its design decisions trace to their internal platform plans. It has one star. Contributions would be judged against their platform's needs. | GitHub contributors; issue #350 |

**Versus contributing to kagent**

| # | Benefit of Agent Kourier | Evidence |
|---|---|---|
| U1 | **Upstream has declined chat in core.** On the Slack bot PR, a maintainer said it "should probably be in a separate repo, instead of having it in the main repository." The issue asking for a Slack bot (#475) was closed as not planned. The separate repo (kslack) was never adopted into the org and went stale. There is no in-core path to contribute to. | kagent PR #1017, issue #475 |
| U2 | **Backend neutrality.** Code in kagent serves only kagent. Agent Kourier serves any A2A agent, including one running as an ax task, which is the only route by which the ax side of the original goal can be served at all. | 6.3 |
| U3 | **Independent lifecycle.** A broker has to stay up while agents are suspended. A kagent maintainer stated this needs "a 3rd party to act as a broker." | kagent issue #2261 |
| U4 | **Delivery on our schedule.** kagent 1.0 shipped five alphas in nine days. Landing a large feature into that moving target means repeated rebases and maintainer review cycles. Internal-first delivery (D1) needs a shorter path. | kagent releases |

google/ax is not a contribution target: it is a sandbox orchestrator with no conversation
model, and the one proposal to add one (#430) has had no maintainer response.

**What we give up**

- **Per-user identity.** klaus-gateway already solves per-person OBO tokens and session
  shares. Agent Kourier deliberately does not (D14). If per-person tool authority becomes a
  requirement, klaus-gateway's approach is the reference.
- **Working code.** klaus-gateway has a tested Slack HITL surface, idempotent instance
  creation, sealed share storage, and restart resumption. Agent Kourier starts from zero.
  Read `docs/slack-hitl-surface.md` and `docs/kagent-a2a.md` before Phase 1 and borrow
  the designs; both projects are Apache-2.0.
- **Upstream alignment.** Upstream is redesigning the broker area (#2261). A native
  kagent solution could overlap Agent Kourier's chat path (R9). Agent Kourier's hedge is backend
  neutrality and the alert-to-session model, which upstream has not proposed.
- **Shared maintenance.** Everything Agent Kourier does, we maintain alone until it is
  open-sourced and adopted.

Where upstream contribution still makes sense: bug reports and fixes found while
building against kagent's A2A gateway and HITL extension, and feedback on #2185 so any
upstream webhook trigger stays compatible with Agent Kourier.

## 3. Goals

- G1. An Alertmanager alert, read from the Slack message Alertmanager already posts, to an
  agent investigation, with a cooldown per alert key, rate limits, and a daily cap. Agent
  Kourier is never in the paging path.
- G2. Slack conversations with agents through @mention, thread replies, and DMs, and, where a Binding has a
  `personMessage` trigger, a person's message at the top level of the channel (D51). DMs arrive with
  Phase 4 (D40); the Slack adapter drops them today.
- G3. One thread per alert, conversational, sharing a session with the investigation.
- G4. Agent interactions answered from Slack: questions with choices as selects in the
  MVP; tool approvals as buttons once a write-capable agent is bound (Phase 5, D25, D40).
- G5. Live-updating agent output in Slack.
- G6. Declarative configuration, suitable for GitOps: the same resource schema is
  served as CRDs, which is the chart's default route (amended 2026-11-06, owner decision; D50), or loaded from files, the quick route for a proof of concept.
- G7. Backend-neutral: any A2A agent, 1.0 or 0.3, works for chat and alerts.
  Backend-specific behavior is isolated in a dialect.
- G8. Every inbound event, agent call, and interaction decision is audit logged.
- G9. Every investigation collects a useful or not-useful rating, so value is measured,
  not assumed.

## 4. Non-goals (v1)

- A separate google/ax dialect or adapter. ax is a supported backend through the `a2a` dialect (section 6.3).
- kagent 0.10.x support. The pilot uses a separate kagent 1.0 alpha environment (D24).
- Replacing existing alert notifications or sitting in the paging path. A mention an agent asks for is a convenience post, and no user group can be mentioned (D48).
- Tool approvals before a write-capable agent is bound (Phase 5).
- Chat platforms other than Slack and Microsoft Teams, and alert sources other than Alertmanager.
  The broker runs Slack and Microsoft Teams connections (section 7); the chat interface and the
  `botMessage` trigger (8.2) allow more. The API also takes the `webhook` platform (D55), which is
  not a chat platform: it takes events and posts nothing. The broker runs a webhook connection on
  its chat listener; a broker with no chat listener refuses one as a wiring error (`ErrWiring`):
  as the broker's own connection it fails the start, and a team's is not started.
- A direct Alertmanager webhook receiver. Dropped for good, not deferred (D39). Alertmanager
  is not a supported source of the `webhook` platform either: alerts enter only through
  `chat.triggers` (D55).
- Per-user or group-based authorization. Access is channel-scoped.
- Per-user identity at the backend. Every turn runs as the Binding's service identity
  (D14).
- Being an auth proxy for A2A. Use agentgateway for that.
- Building or hosting agents, prompts, or tools.
- A hosted or in-cluster web UI. `agent-kourier ui` serves a page on the person's own computer, on `127.0.0.1`,
  for writing files (D61), and nothing else of Agent Kourier serves a page.

## 5. Decisions

| # | Topic | Decision |
|---|---|---|
| D1 | Audience | Internal first, clean seams for later OSS release |
| D2 | Backend coupling | Protocol-first, A2A only |
| D3 | ax | Supported through the `a2a` dialect: an A2A server running as an ax task, reached via `atenet-router` |
| D4 | kagent version | 1.0 alpha, A2A 1.0 (see D24 for where it runs) |
| D5 | MVP scope | Thin slice of both ingress paths |
| D6 | Deployment | Kubernetes-native; CRDs and controller arrive in hardening (see D30). **Amended 2026-11-04 (D50).** The CRDs arrive as an optional second route to the config, beside the ConfigMap, which stays supported; there is no separate controller. (Owner, 2026-11-04.) |
| D7 | Resource shape | Separate composable resources: `AgentBackend`, `ChatConnection`, `Binding` (`AlertSource` removed in v0.3, see D29, which D39 supersedes) |
| D8 | Alert source | Alertmanager. Since D39 its source is the message it posts to Slack, read by a `botMessage` trigger; the direct webhook is dropped |
| D9 | Alert flow | Thread per alert, conversational, in a dedicated investigation channel (see D22). Since D39 the thread is under the alert's own message, in the channel Alertmanager posted it to |
| D10 | Alert noise | Dedup by group key plus per-binding rate limits and daily cap. Since D39 the dedup is a trigger's thread key and cooldown (8.2), and the limits are a trigger's `limits` |
| D11 | On resolve | Post a note; the session stays open for the thread's lifetime (see D28) |
| D12 | Authorization | Channel-scoped bindings |
| D13 | Approvals | Slack buttons, any non-bot channel member may approve when the Binding names no groups, narrowed to members of the Binding's `approverGroups` when it names any (R1, option 2 reconfirmed 2026-10-13). The Phase 5 implementation is covered by direct pinned-kagent evidence and the broker full-tier suite with fake Slack, including audited approve/deny, timeout, group authorization, mixed decisions and stale presses (2026-10-14). |
| D14 | Identity | One service identity per Binding for every turn; the Slack user is carried as attribution (revised in v0.2, was per-user email) |
| D15 | State | Pluggable store, SQLite default, Postgres for HA |
| D16 | Slack transport | Socket Mode and Events API over HTTP, both supported. Only Socket Mode is served today (D40); HTTP mode arrives in Phase 4. **Amended 2026-11-15.** Both are served: a connection in HTTP mode takes Slack's signed requests on the broker's chat listener (D40) |
| D17 | Invocation | @mention, replies in Agent Kourier-owned threads, DMs. DMs arrive in Phase 4 (D40); the Slack adapter drops them today. Since D51 also a person's top-level message, through a `personMessage` trigger |
| D18 | Output | Live-updating message |
| D19 | Language | Go |
| D20 | Positioning | Build Agent Kourier rather than extend klaus-gateway or contribute to kagent; rationale in 2.3 (added v0.2) |
| D21 | Reply while busy | Queue the reply and send it when the active task finishes or a pause ends (answered, timed out or cancelled); a reply never lands while an interaction is pending (added v0.2; pause rule from the WP-28 split) |
| D22 | Alert path | Agent Kourier is an additional Alertmanager receiver (`continue: true`). Existing notifications are unchanged. Investigation threads go to a dedicated channel and link back to the alert. (v0.3) **Superseded by D39:** Agent Kourier is no longer an Alertmanager receiver, and the thread is under the alert's own message. What holds is that existing notifications are unchanged and Agent Kourier is never in the paging path. |
| D23 | First agent | Read-only investigation agent: queries metrics, logs, and Kubernetes state; recommends, never changes. (v0.3) |
| D24 | Pilot environment | Production runs kagent 0.10.x. The pilot uses a separate kagent 1.0 alpha install with a read-only agent holding production read credentials, fed by production Alertmanager. Agent Kourier moves to production kagent at 1.0 GA. (v0.3) |
| D25 | Interactions scope | Ask-user (including nested ask-user) ships in the MVP, because an unanswered pause stalls a thread. Tool approvals move to Phase 5, with the first write-capable agent. (v0.3) Phase 5 now carries `toolApprovals` and `approverGroups`; approvals remain denied by policy unless `toolApprovals` is true. |
| D26 | Rate-limited alerts | One digest line per window in the investigation channel plus a metric; no per-alert message. (v0.3) |
| D27 | Value signal | Useful and not-useful buttons on each investigation, stored per alert name and agent. (v0.3) |
| D28 | Session lifetime | Agent Kourier keeps the thread-to-session mapping for 90 days and resumes the same `contextId`; kagent handles suspend and resume. No Agent Kourier idle timeout. (v0.3) |
| D29 | Alert routing | Teams route alerts to their Binding through their own prometheus-operator `AlertmanagerConfig`. The webhook token is a Secret in the Binding's namespace. Cluster-level alerts go to a platform-team Binding through the central Alertmanager config. (v0.3) **Superseded by D39:** there is no webhook, no webhook token and no route to Agent Kourier. An alert reaches a Binding through the channel Alertmanager's Slack receiver posts it to. |
| D30 | Config loading | Resources are Go types with kubebuilder markers from day one, loaded from YAML files in Phases 1 to 3. CRDs and the controller land in hardening. (v0.3) Since D40 `Binding.status` and its conditions land with the controller; the file loader reports a problem as a load error (7). **Amended 2026-11-04 (D50).** CRDs do not replace the files: both routes stay supported, and `AGENTKOURIER_CONFIG_SOURCE` picks one (the `crds` source is built, CK-8, and the chart installs the CRDs and sets the route, CK-10, and the leader writes `Binding.status`, CK-9). There is no separate controller: the elected leader of the broker writes `Binding.status`, and only when the source is `crds`. In CR mode a problem with a Binding is a condition on it, not a load error (7). (Owner, 2026-11-04.) |
| D31 | Spend cap | `maxRunsPerDay` per Binding, in addition to the rate limit. (v0.3) Since D39 it is a trigger's `limits.maxRunsPerDay` (8.2); since D41 every `botMessage` trigger must set it. |
| D32 | Pilot security | kagent 1.0 alpha runs in OIDC mode with per-Binding service tokens. Agent Kourier calls kagent only through a token-verifying front door (oauth2-proxy or agentgateway), never the controller port directly, because kagent's OIDC mode decodes but does not verify JWTs (WP-01 finding). NetworkPolicies restrict the controller port to that front door and kagent's own components, and fence each relay to the controller (the kagent UI) to its own verifying proxy (the chart's oauth2-proxy), which must not accept the Binding's audience. The front door strips `X-Agent-Name`, `X-User-Id`, `X-Share-Token` and `X-Kagent-Insecure-Runtime-Identity` from every request, because kagent lets them select the acting user or session (WP-03, WP-01d; implemented and proven in the full tier by WP-01d). The cluster's CNI must enforce NetworkPolicy. (v0.3, corrected after WP-01, WP-01b, WP-03, WP-01d and their reviews) |
| D33 | Pilot exit | Four weeks, one team. Continue if at least half of rated investigations are useful and engineers use threads unprompted. (v0.3) |
| D34 | Binding token source | For the pilot, a Binding's bearer token is read from `identity.tokenSecretRef` on every call (cached from a watch, never stored elsewhere), and rotated outside Agent Kourier before it expires (Dex: 24 h). A rejected credential (`ErrCredentialsRejected`: HTTP 401 at the front door, or HTTP 403 on an A2A call) fails the turn, re-reads the Secret, is audited and raises a metric; Agent Kourier never falls back to `userId`. An HTTP 403 at the agent card fetch is `ErrAgentForbidden`, not a rejected credential: kagent 1.0 answers it for an agent that does not exist, so the Secret is not re-read and the metric does not count it. Minting with the client-credentials grant plugs in behind the same `TokenSource` interface once H-02 picks a provider that supports it (Q9). Secret values are held in a type whose every formatting path redacts. Secrets Agent Kourier reads are type `Opaque`; the watch keeps values for Opaque Secrets only (key names for every other type), in the namespaces Agent Kourier is granted. After the pilot, narrow to one watch per referenced Secret (a `metadata.name` field selector plus RBAC `resourceNames`). (Resolves Q10, after WP-03; narrowed by the WP-21e1 review.) **Narrowing decided 2026-11-04 (D50), built.** The narrowing is no longer left for after the pilot: Agent Kourier watches one Secret per reference, started and stopped as the references in the config change, on the file route today, and on the CR route too (D50, built). (Owner, 2026-11-04.) Taken at review of the build: a turn keeps the Binding of the snapshot it began under, so a read of a Secret that a reload dropped follows that Secret again for as long as the turn reads it. That needs a live API and a Role that still grants the Secret: if the Role is revoked or the API is out meanwhile, the turn gets an error, where the namespace-wide watch served its cache. |
| D35 | Chat-neutral model | Slack sits behind one platform-neutral seam, `chat.Platform` (6.2), so a second chat platform is one adapter and no change to session, interact, render, outbox or store. The model carries literal text with no markup field; each adapter neutralises markup for its platform and passes a shared hostile-text conformance suite before it ships. The outbox stores the versioned neutral message and the adapter renders it at delivery; a payload of the earlier, Slack-shaped form is abandoned as invalid with a log line, not migrated. Abandon metrics use neutral reasons (channel_gone, too_long, invalid_content, other), with the platform's own code in the log. The Slack message ID string is unchanged (`slack:<connection>:<channel>:<ts>`), and the store's columns keep their names. (Owner-approved 2026-10-02; WP-37.) |
| D36 | Bot messages | A bot's message counts only through an explicit `botMessage` trigger in the Binding's `chat.triggers` (8.2) that matches the sender by ID and kind (`from.id`, `from.kind`; D42, which amends this row's "bot ID"), never by display name, or, since D49, as a mention of Agent Kourier. Agent Kourier's own messages, and the other messages of every bot without a trigger, stay ignored. Since D49 what stops two bots answering each other is the receiving Binding's limits, not this row. The whole message is untrusted text (R2). (Proposed 2026-10-04 for the Slack-sourced alerts trial, CT-1; accepted by the owner 2026-10-04.) |
| D37 | HA | Active/passive: a Kubernetes Lease picks the one replica that does work, and epoch fencing in Postgres refuses a deposed leader's writes; a leader that loses its lease or meets a stale epoch exits at once, and one whose lease is past its renew deadline refuses every write to the chat and exits. (Owner, 2026-10-04; H4-4. The refusal of chat writes: owner, 2026-10-05, H4-5b.) |
| D38 | Thread replies | A Binding's `chat.threadReplies` is `all` (default) or `mention`. In `mention`, only a reply that mentions Agent Kourier is a turn, and it carries the unmentioned replies since the last turn as untrusted data; a typed answer to a question that takes text replies needs no mention. (Owner, 2026-10-05; mention-only thread replies, TM-8.) |
| D39 | Direct webhook dropped | Agent Kourier has no Alertmanager webhook endpoint and is not an Alertmanager receiver. The Binding has no `alerts` field and no `status.webhookPath`. Alerts reach a Binding only through `chat.triggers`: a `botMessage` trigger reads the message Alertmanager already posts to Slack (8.2, D36), and alert-specific behaviour lives in the trigger and its prompt template, not in the API (a preset held it until D41). Dropped for good, not deferred. Supersedes D22 and D29, and the webhook parts of D8, D9, D10 and D31. A Binding with an `alerts:` block no longer loads (the decoder is strict), so a deployed config drops the block first. (Owner, 2026-10-10; DA-1, DA-2.) **Amended 2026-11-18 (D55).** Signed JSON webhooks of other services (GitHub, Jira Cloud, Bitbucket Cloud, Linear) enter through the `webhook` platform, a ChatConnection of its own. This row still holds for alerts: they enter only through `chat.triggers`, Agent Kourier is no Alertmanager receiver, and Alertmanager is not a supported source of the `webhook` platform; its docs say so. (Owner, 2026-11-17 and 2026-11-18.) |
| D40 | Fields that work | The API carries only fields that work. Phase 5 added `Binding.spec.interactions.toolApprovals` and `approverGroups`; `toolApprovals` defaults to false, and `approverGroups` is validated and used when approvals are enabled. Three feature areas remain out of the types until their phase: `ChatConnection.spec.directMessages` with its `defaultBindingRef` (Phase 4; a direct message is not routed), `ChatConnection.spec.mode` and the `signingSecret` Secret key (Phase 4; only Socket Mode is served), and `Binding.status` with its conditions (Phase 4, with the controller of D30; nothing sets it). A config that sets one of those three still fails strict decoding. **Amended 2026-11-04 (D50).** `Binding.status` arrives with CR mode, not with a separate controller: the elected leader writes it when `AGENTKOURIER_CONFIG_SOURCE` is `crds`. A file that sets `status:` stays refused: the type has the field now (CK-4), so strict decoding no longer does it and an explicit rule in the file loader does (`internal/config`; not in `Validate`, since the CR source decodes objects that carry a status through the same `Default` and `Validate`), so the file route is unchanged. With the `crds` source the leader writes the status (CK-9). The other two areas wait as before. (Owner, 2026-11-04.) **Amended 2026-11-15.** The HTTP mode field is `ChatConnection.spec.slack.mode` (`socket` or `http`), in Slack's platform block (D42), and not `spec.mode`. It has no apiserver default, and unset is Socket Mode. It is in the types, and the Secret key `signingSecret` returns with it: HTTP mode needs `botToken` and `signingSecret`, and Socket Mode `botToken` and `appToken`. Until the HTTP transport is built the broker refuses `http`: its own connection in HTTP mode fails the start as a wiring error, and a team connection in HTTP mode is not started, and one that runs is stopped when its ChatConnection moves to HTTP mode. On the file route the Secret's keys are checked when the config loads, before the broker looks at the mode, so an HTTP mode connection whose Secret lacks `signingSecret` is first reported for the missing key; the owner accepts that order. `ChatConnection.spec.directMessages` waits as before. (Owner, 2026-11-15.) **Amended 2026-11-15 (the transport).** The HTTP transport is built and the refusal of `http` is gone. A connection in HTTP mode takes Slack's requests on the broker's chat listener (`AGENTKOURIER_CHAT_LISTEN`), so a broker with no chat listener does not run one: its own fails the start as a wiring error, and a team connection is not started. A team connection whose ChatConnection moves between the modes is restarted in the new mode, as for any change of its generation and credentials. |
| D41 | Presets removed | Trigger presets are removed. A preset hid the regexes, thread rules, limits and prompt of a known sender behind one word, and it does not carry to a second chat platform, where each platform would need its own regex set. Alert-specific behaviour is a `botMessage` trigger written in full, from an example the docs carry (Alertmanager's Slack receiver is the canonical one). A `botMessage` trigger must set `limits.rateLimit` (all three fields) and `limits.maxRunsPerDay`; the preset was what gave an alert trigger a spend cap (D31), so without it the cap is explicit. An explicit `maxRunsPerDay: 0` still means no cap and is allowed, because the choice is written in the config. A config that sets `preset:` fails strict decoding, as D39 and D40 did for their fields, so a deployed config drops the key and pastes the example. Every trigger start reports source `botMessage` (the prompt view's `.Source` and the session's origin source); votes on sessions created before this change keep the `alertmanager` source they were stored with. (Amended by D51: a `personMessage` trigger's start reports `personMessage`.) Supersedes the preset parts of D31 and D39. (Owner, 2026-10-15.) |
| D42 | Second platform, additively | The API takes a second chat platform without breaking a Slack Binding. Renaming a field, changing its meaning, or changing a default that an apiserver would persist is breaking. Loosening validation, widening an enum, adding an optional field or a `spec.<platform>` block, and adding a metadata key are not. So four changes are made before release and the rest waits for the second adapter. (1) `from.botId` becomes `from.id` plus an optional `from.kind`. `kind` is an enum that holds only `bot` and defaults to `bot`; a later platform widens it (research: a Mattermost webhook post carries its owner's `user_id`, and Teams has application identity types, upstream behaviour not measured by us). D36 still applies: an ID, never a display name. A trigger accepts a message only when the sender's ID and kind both equal `from.id` and `from.kind`. The Slack adapter gives every bot sender kind `bot`, so Slack behaviour is unchanged. The kind is not part of the thread key hash. A thread open at the upgrade is still found. The consequence of leaving the kind out of the hash is that two triggers in one channel that name the same ID with different kinds would share key threads, so a second adapter with more than one kind per ID (for example, a Mattermost bot that also owns a webhook) must revisit this. (2) The trigger message fields `attachmentText` and `titleLink` become `body` and `link`; `text`, `title`, `footer` and `fallback` keep their names. Each name is defined by what it holds, and each adapter documents how it flattens its native message into them (8.2). The names the untrusted block gives the fields follow. (3) The API has no Slack default for the acknowledgment reaction: `chat.acknowledgment.emoji` has no default marker and `Default()` does not fill it, and the platform supplies its own when it is unset (Slack: `hourglass_flowing_sand`), because once CRDs ship an apiserver default is written into every stored object. `enabled` still defaults to true. (4) The agent contract names the platform: the `agentkourier.dev/actor` metadata gains `platform`, the platform's ID (`slack`), and the text prefix is `[<Platform>: Name (id) <email>]` with the platform's display name, so it stays `[Slack: …]` on Slack (8.5). Two conventions go with them, with nothing built for them yet. A `ChatConnection` keeps credentials in `credentialsSecretRef`, with keys fixed per platform (Slack: `botToken` and `appToken`); non-secret settings go in a `spec.<platform>` block that is added along with the platform, and Slack has none. A doc comment that says "Slack channel ID", "Slack bot ID" or "Slack user group" says "the platform's ID (Slack: `C…`)" instead; the ID regexes in the types stay until a second adapter moves them to per-platform checks at resolution, and loosening them then breaks nothing. A config that sets `botId`, `attachmentText` or `titleLink` fails strict decoding, as D39, D40 and D41 did for their fields, so a deployed config renames them. Amends D36 (bot ID becomes sender ID and kind); the rows that name the old fields stay as history. (Owner, 2026-10-15.) **Amended 2026-11-04 (D50): what a removed field does on the CR route.** "Fails strict decoding", said above and in D39 to D41 for a field that was removed, holds on the file route only. An apiserver drops the fields a CRD's schema does not name before it stores an object (Kubernetes documentation, not measured here), so a client that does not ask for strict field validation stores a CR without a removed field, and the broker, which reads the stored object, never sees it and cannot refuse it. **Measured 2026-11-04 (CK-12; Kubernetes 1.37.0):** `kubectl` 1.37.1 refuses a Binding with an unknown field by default, for `apply` and `create` (`strict decoding error: unknown field`) and for `apply --server-side` (`field not declared in schema`); with `--validate=warn` it stores the object without the field and warns, and with `--validate=false` it stores it without the field and says nothing. Helm 4.3.0 refuses it, since it applies server-side (`field not declared in schema`), and the release goes to `failed` with its objects as they were. Argo CD was not run. The owner accepts the loss. A rename or removal that this row calls breaking is still breaking; on the CR route its upgrade note must say that a stale field is ignored without an error. (Owner, 2026-11-04.) **Amended 2026-11-15 (D40).** Slack has a block now, `spec.slack`, which holds `mode`, and a Slack connection's Secret keys depend on the mode: `botToken` and `appToken` for Socket Mode, `botToken` and `signingSecret` for HTTP mode. (Owner, 2026-11-15.) **Amended 2026-11-16 (issue #342): the ID checks move to resolution.** The schema and `Validate` hold `chat.channel`, a `botMessage` trigger's `from.id`, `mentions[].user` and `approverGroups` to the union of Slack's shapes and GitHub's (a repository `owner/name`, a login with an optional `[bot]`, a team `org/team-slug`), so a value that is no platform's ID (`general` as a channel) is still refused at apply. `chat.channel`, `from.id` and an approver group are capped at 140 bytes, and a mention's `user` at 44. Binding resolution in `internal/config` holds each ID to its ChatConnection's platform (`v1alpha1.ChatPlatformOf`, one entry per platform; Slack keeps its old shapes and its 32-byte cap) and rejects a Binding whose ID has another shape with the new reason `InvalidPlatformID`, and one that asks for a feature its platform does not serve (today only `toolApprovals`, which Slack serves) with `UnsupportedOnPlatform`; each message links the reference page "What each platform supports". On custom resources the source makes the same check (`config.RefusedOnPlatform`) of each valid Binding whose ChatConnection it reads, and refuses a generation that fails it as it refuses one that fails `Validate`. Owner decision, 2026-11-16: "Keep the last good generation": on the custom resource route, a Binding that a platform-ID check rejects keeps serving its last good generation, as an `InvalidSpec` edit does, with its status saying why the new generation was rejected. The reason is `InvalidPlatformID`; the same check gives `UnsupportedOnPlatform`, which is refused the same way. So a Slack ID typo with a login's shape (`from.id: alertmanager`) in an edit of a serving Binding does not take, as before; only the refusal moves from apply to the status. A new Binding that fails the check has no generation to serve and is not served. On files a Binding that fails it fails the resolution of the whole config, at start (exit code 2) or on a reload (the last good config stays), as an invalid edit does. `agent-kourier dry-run`, which reads only Slack and may be given a directory with the Binding alone, holds the Binding to Slack's shapes itself. The per-Binding conditions of `internal/bindingcheck` need no check of their own: a rejected Binding is not served and has no probe. Loosening only: no stored object stops loading, and a stored Slack Binding's IDs are Slack's. GitHub is not a platform yet (`spec.platform` takes only `slack`). **Amended 2026-11-16 (issue #344): the `web` platform and its profiles.** Owner, 2026-11-16: one `web` platform whose integrations are in-process profiles, a ChatConnection picks one in `spec.web.profile`, the built-in ones are `kourier-v1` (Agent Kourier's signed JSON contract) and `github`, and the profile decides the outbound: `kourier-v1` posts the reply, signed, to a fixed URL, and `github` has none, since the agent posts on GitHub itself. This supersedes the 2026-11-15 plan for GitHub as its own platform. The API takes it, and the sentence above that GitHub is not a platform no longer holds. `spec.platform` takes `slack` or `web`. A web connection must set `spec.web` (`profile`, and `url`), and no other connection may, as `spec.slack` is Slack's alone. `url` is required by `kourier-v1` and refused on `github`; it is `https`, or `http` only to `localhost`, a loopback address or a host that ends in `.svc` or `.svc.cluster.local`, with no credentials, query or fragment, at most 2048 bytes. The Secret keys are the profile's: `signingSecret` for `kourier-v1`, `webhookSecret` for `github` (`v1alpha1.CredentialKeys`). `ChatPlatformOf` takes the connection's spec, so a Binding's IDs and features are checked against the profile and not the platform alone: `github` has the repository, login and team shapes above, and `kourier-v1` an opaque ID of letters, digits, `.`, `_` and `-` that starts with a letter or a digit, at most 64 bytes, which for a channel or an approver group must have a digit, so that `general` stays refused at apply; `:` (which `chat.MessageID` joins with) and `/` are not in it. The union gains that shape, and a mention's `user` cap rises from 44 to 64 bytes. `Binding.spec.chat.output` gains `none`, nothing posted, for a platform where the agent replies itself. Its default moves to resolution (owner, 2026-11-15: defaults that vary by platform drop their default markers and are filled from the platform at resolution, as (3) did for the acknowledgment reaction; "this is not 'changing a persisted default', and stored Slack Bindings keep their values"): the CRD has no default and `Default()` leaves it empty, and resolution fills in `live` on Slack and `kourier-v1` and `none` on `github`, on the Binding it serves. A platform serves `live` and `final` when Agent Kourier posts its replies, and `none` only when it does not: `none` is `UnsupportedOnPlatform` on Slack and `kourier-v1`, and `live` and `final` are on `github`. `askUser`, `toolApprovals` and `feedback.enabled` are `UnsupportedOnPlatform` on both profiles, which have no buttons; this is WEB-0's choice and not the owner's, made so that a profile serves nothing it has not been given, and a later change can loosen it without breaking a stored object (the owner's 2026-11-15 answer that text replies answer questions on a platform without buttons is a later work package). No broker runs a web connection until its adapter lands: the broker's connection start refuses a platform it has no adapter for (`ErrWiring`), so a web connection as the broker's own stops the start and a team's is not started, while resolution accepts its Bindings. Until then the API carries a platform that no broker runs, which D40 ("only fields that work") does not foresee; the signed-off plan puts the API (WEB-0) before the adapter (WEB-1), and the owner has not ruled on D40 for it. Loosening only: every stored object loads, and a stored Slack Binding (with the `output: live` its apiserver stored) resolves as before. **Amended 2026-11-16 (issue #357): an ID's characters at apply, its shape at resolution, and one identity field.** No release has carried the web platform, the union of shapes, `spec.web.github.login` or `output: none`, so this changes them in place. The schema and `Validate` hold the four chat ID fields to their caps and to printable ASCII with no space and no `:` (`^[!-9;-~]+$`), and no longer to the union: `:` because `chat.MessageID` joins with it, white space and control characters because no platform's ID has one, and every non-ASCII character so that no ID holds an invisible character, a bidirectional override or a look-alike letter; the rest of ASCII's punctuation, `/` and `[ ]` among it, stays. `:` is kept out for now, and Teams will need it: its channel IDs look like `19:…@thread.tacv2` and its Bot Framework user IDs like `29:…` (Microsoft's documentation, unverified here). Taking it then needs the message-ID part that the ID gives to stay free of `:`, or `chat.MessageID` to escape it; widening the set then is a loosening, which this row does not count as breaking. The per-platform shape is checked at resolution alone (`ChatPlatformOf`, `PlatformMismatches`, `InvalidPlatformID`), so `general` as a Slack channel is now stored and then refused by the broker on both config sources, and a stored Slack Binding is held to Slack's shapes as before: the check moves, and nothing is loosened for Slack. `kourier-v1` drops its digit rule, which existed only to keep `general` refused at apply. A profile without replies (`github`) takes no sender, mention user or approver group, and refuses each with `UnsupportedOnPlatform`. `spec.web.github` and its `login` are replaced by `spec.web.identity`, required on `github` and refused on `kourier-v1` (implementer's choice, so that a field no profile reads cannot be set), each profile holding it to its own shape within a cap of 128 bytes for any profile. The ChatPlatformOf entry of each profile also names the display name of its users (`ActorName`, `GitHub` on `github`), and the broker hands the entry to the web platform and its profile, which hold what they decode to its shapes. **Amended 2026-11-17: the `github` profile removed before release.** Owner, 2026-11-17: the `github` profile is removed before any release carried it, in favour of a generic webhook profile, and with it what it alone needed. `spec.web.profile` takes `kourier-v1` alone, so every web connection posts replies and `spec.web.url` is required on each; `webhookSecret`, the GitHub ID shapes and their caps, and `ChatPlatform.MentionsOnly` and `Replies` are gone. `spec.web.identity` is removed: no remaining profile reads it. `Binding.spec.chat.output` loses `none`, which only `github` served, so the reason above to move its default to resolution is gone: the CRD's default is `live` again and `Default()` fills it, as before the web platform, on both config sources; `none` is refused by the schema and `Validate` as an unknown value, not as `UnsupportedOnPlatform`. The 8.2 rule that replaced an ended session on a platform without replies is withdrawn. A stored Slack Binding is unchanged: one stored with `output: live` keeps it, and one stored with none while the CRD had no default resolves to `live`, as it did. Only unreleased values are refused, so no released object stops loading. **Amended 2026-11-17: the `web` platform withdrawn before release.** Owner, 2026-11-17, of the `kourier-v1` profile and the web platform: "I think it just adds confusion no? Let's remove it". No release carried the web platform, so it is removed in place: `spec.platform` takes `slack` alone, as before issue #344; `spec.web`, its profile and URL rules, the `signingSecret` key of `kourier-v1`, the `kourier-v1` ID shape and the ChatConnection's `PROFILE` column are gone, and so are the web adapter, its CommonMark writer, the broker's case for it and its end-to-end fakes. The amendments of 2026-11-16 and 2026-11-17 above stay as history. What they built that is not the web platform's stays: the chat listener and its chart objects (Slack's HTTP mode uses them); the chat IDs held at apply to their characters and caps and at resolution to the shape of the connection's platform, with `InvalidPlatformID` and `UnsupportedOnPlatform`; `ChatPlatformOf` taking the connection's spec, and the features a platform may lack (`AskUser`, `ToolApprovals`, `Feedback`), which Slack serves. This removal changes no cap (a mention's `user` stays at 64 bytes, set for `kourier-v1`); the owner decided the same day that 0.5.0 restores Slack's patterns and 0.4.0's caps in the schema and `Validate`, as a change of its own. A stored Slack ChatConnection and Binding load and resolve as before. **Amended 2026-11-17: Slack's chat ID shapes back in the schema.** Owner decision, 2026-11-17 ("Restore Slack's"): the schema and `Validate` hold `chat.channel`, a `botMessage` trigger's `from.id`, a mention's `user` and `interactions.approverGroups` to Slack's patterns (`^[CG][A-Z0-9]+$`, `^B[A-Z0-9]+$`, `^[UW][A-Z0-9]{2,20}$`, `^S[A-Z0-9]+$`) and 0.4.0's caps (32 bytes, a mention's `user` 21) again, with 0.4.0's messages. This supersedes the character set and the caps of 140 and 64 bytes of the 2026-11-16 amendment (issue #357), and its "the per-platform shape is checked at resolution alone": the beneficiary of the loosening was the web platform, which was withdrawn, and with it the API server stored a Slack typo such as `chat.channel: general`, so `kubectl apply --dry-run=server` no longer caught it, and on custom resources, where the last good generation lives only in memory, a typo'd edit dropped the Binding at the next restart. No release carried the loosening, so 0.5.0 has no chat ID change from 0.4.0. The check at resolution stays as a second line (`ChatPlatformOf`, `PlatformMismatches`, `config.RefusedOnPlatform`, `InvalidPlatformID`, `UnsupportedOnPlatform`), with the `CONNECTION` and `PLATFORM` printer columns; with Slack alone it refuses nothing that `Validate` passed. `agent-kourier dry-run` drops its own Slack check, since its load makes it. A later platform whose IDs Slack's patterns refuse (Teams) loosens the schema again when it lands, which this row does not count as breaking. **Amended 2026-11-18: the `webhook` platform is the second platform (D55).** Owner, 2026-11-18: `spec.platform` takes `slack` or `webhook`, and a webhook connection's settings are its `spec.webhook` block (`identity`, `verify`, `channel`, `actor`, `thread`, `fields`, `delivery`), required on `webhook` and refused on any other platform, as `spec.slack` is Slack's alone. `kourier-v1`, `spec.web` and profiles do not return: there is no profile field, and a later integration is a recipe of `spec.webhook`, not a platform or a profile. The Secret keys are the scheme's (`v1alpha1.CredentialKeys`): `webhookSecret` for `verify.scheme: hmac-sha256`, `token` for `verify.scheme: token`. A Binding of a webhook connection has `webhookEvent` triggers alone (8.2), whose `match` and `exclude` keys are the connection's field names (a lower-case letter, then letters and digits, at most 63 bytes, at most 6 entries, as for the message fields); that they are fields of the connection, and that the template reads its id fields alone, is checked at resolution (`UnsupportedOnPlatform`), since a Binding does not hold its connection. `chat.channel`: owner decision 5, a CEL rule on `spec.chat` replaces the field's Pattern marker. It takes Slack's `^[CG][A-Z0-9]+$` within 32 bytes, or, on a Binding whose triggers are all `webhookEvent` (and at least one), a webhook channel: letters, digits, `.`, `_` and `-`, starting with a letter or a digit, with `/` between parts (`acme/widgets`, `OPS`), within 140 bytes; `Validate` makes the same choice, so a Slack Binding keeps its pattern and its cap, and `Validate` keeps its messages; the field's schema `maxLength` is 140, so the API server refuses the same Slack Bindings with new text (a bad channel, or one of 33 to 140 bytes, is refused by the rule on `spec.chat` and not by the field's pattern or length). `chat.output` gains `none`, nothing posted. Owner decision 8: the CRD's default stays `live`, and `Default()` fills it as before, so a webhook Binding writes `output: none`; resolution refuses `live` and `final` on a webhook connection (`UnsupportedOnPlatform`, with a message that says to write `none`) and `none` on Slack. `none` is refused by the schema and `Validate` on a Binding that is not all `webhookEvent` triggers, so `Validate` refuses it on a Slack Binding with the message it gave before; the API server refuses it too, with the rule's text in place of the enum's. `ChatPlatformOf` has a webhook entry: the channel shape above, no sender, mention user or approver group, `Replies` false, `Triggers` (the trigger types a platform takes; Slack's are `mention`, `botMessage` and `personMessage`) of `webhookEvent` alone, `WebhookFields` the connection's fields, and no `AskUser`, `ToolApprovals` or `Feedback`; `PlatformMismatches` refuses on it a trigger other than `webhookEvent`, mentions, approver groups and the features it lacks, and `webhookEvent` on Slack. The broker runs a webhook connection on its chat listener at `POST /chat/webhook/<namespace>/<name>`. A broker with no chat listener refuses one as a wiring error (`ErrWiring`): as the broker's own connection it fails the start, and a team's connection is not started. Loosening only: the platform and output enums widen, a field and a block are added, and a stored Slack ChatConnection and Binding load and resolve as before. |
| D44 | Progress modes | A Binding's `chat.progress` is `steps`, `steps-and-activity` (default) or `activity`: how much of the agent's work a live reply shows before its text, so that no mode leaves a long stretch with nothing moving. The idle title is `Working…` in every mode, since the model's reasoning is never read and a gap promises nothing about what the agent is doing (amended by D45: in `steps-and-activity` the agent's progress line can title it, and only reasoning that a framework marks is left out of that line). The 3 s delay is the renderer's (`live.Config.ActivityDelay`), not the API's. `output: final` ignores the field. The default changes what a Binding that sets none shows (owner, 2026-10-18, after the real-Slack probes of 8.3). |
| D45 | Progress is read the same way on every dialect | Seeing an agent's progress is not a dialect's job. A dialect owns protocol mechanics (A2A version, endpoint, front door, credentials, pauses and answers); how an agent shows that it is working is read the same way whatever the dialect, so a backend gets tool step cards and activity counts without a dialect of its own. (1) **Plain A2A.** Every `TaskStatusUpdateEvent` in state `working` after the turn's first is one unit of activity on every dialect, whether or not anything in it is understood: it ends a gap as a tool call or text does, and the `activity` progress mode counts it when the turn has no decoded tool calls. When a `working` status message holds text and no tool part, its text is the agent's own progress line: it titles the `Working…` card and the alert-thread line until the next event, as untrusted text, redacted and cut like a tool summary, and it is never part of the answer. kagent 0.9.4 sends its final answer in a status message as well as an artifact, so the start of an answer can show as that title for one write window before the final event ends the card; accepted, to be measured. (2) **Known tool-part conventions.** One decoder, shared by every dialect, classifies a data part as a tool call or result when its metadata holds exactly one of these keys with the value `function_call` or `function_response`: `adk_type` (Google ADK's A2A converter, `google/adk-python` `a2a/converters/utils.py` `ADK_METADATA_KEY_PREFIX = "adk_"` and `part_converter.py` `A2A_DATA_PART_METADATA_TYPE_KEY = "type"`, read at commit `e2dbc0f`), `kagent_type` (the same converter with kagent's prefix, kagent 0.9.x, measured on 0.9.4) and `kagent.dev/a2a/part-type` (kagent 1.0, WP-02). A key that is absent, null or holds another value does not count, and two keys that hold a marker decode nothing. The data must carry a non-empty `name` (and `id`, `args` or `response` as ADK writes them); a part with the marker and another shape stays opaque. Parts are read from artifacts and from the messages of an agent that is `working`, in a status update or a task snapshot's status, once each (8.3): ADK's newer converter (`from_adk_event.py`) and kagent 1.0 put tool parts in artifacts, ADK's older one (`event_converter.py`) and kagent 0.9.x in status messages. ADK's other part types (`tool_call`, `tool_response`, `executable_code`, `code_execution_result`) stay opaque until a case needs them. ADK notes in that converter that A2A has not yet defined how to carry tool calls, so these are conventions, not a standard. (3) **Follow-up, not built: a declared extension.** An agent that lists a progress extension under `capabilities.extensions` in its card is read by that extension's schema instead of by convention. The candidate is the A2A samples' traceability extension (`a2aproject/a2a-samples` `extensions/traceability/v1`, a sample, not part of the protocol), which records steps with tool invocations in Message or Artifact metadata; whether it fits a live stream is to be checked before anything of Agent Kourier's own is defined. Consequences: `Dialect.ToolPart` leaves the dialect interface for the shared decoder; tool step cards (S13) work on the `a2a` dialect for kagent 0.9.x and any ADK agent, so no kagent-0.9 dialect is added; structured tool approvals (S11) stay `kagent-v1` only, because they depend on kagent 1.0's pause payload (amended by D46: also `a2a` for an agent whose card lists that payload's extension). Trust is unchanged: names and arguments were already untrusted, redacted text, and an agent that fakes a tool part could already write the same words into its answer. Amends 6.2, 6.3 (tool step cards were kagent-only) and 8.3. (Proposed 2026-10-18; accepted by the owner 2026-10-19. Layers (1) and (2) are built.) **Amendment as built (proposed 2026-10-29; accepted by the owner 2026-11-01).** Layer (1) differs from the text above in six ways, which 8.3 states in full. (a) "After the turn's first" is read as: the update that makes the task `working` (at the start of a turn or after a pause) counts only if it has text, so an agent's first progress line is not lost. (b) An update whose message is the agent's and holds a tool part is told by its tool events and is no unit of its own; an update whose message is anyone else's counts, its parts unread. (c) "Ends a gap" holds in `activity`, where an update before the first text begins the card or line at once. In `steps-and-activity` an update with no text shows nothing and leaves the gap running, because restarting the gap would keep `Working…` from ever showing for an agent that sends empty updates more often than the delay; an update with text titles the open `Working…` card or the one the delay begins, and on the update path is also a line at the next write while no card is open, but begins no card, because a card once sent stays, and a line that text follows within the delay would leave a `Wrote the answer` card on every kagent 0.9.4 turn. In `steps` an update shows nothing. (d) `activity` counts updates only until the first tool call has its result, as `N updates`, and shows no progress line, since that mode names nothing the agent does. (e) A text part marked as the model's reasoning (`adk_thought`, `kagent_thought` or `kagent.dev/a2a/thought` set to true; ADK's older converter sends reasoning in working updates) is not part of the progress line, so that the progress line never shows the reasoning (D44); the answer's text parts are not filtered so. (f) A line that comes while a call with an ID is under way is discarded, not held for when the call returns, so it never shows during a long tool, nor for the rest of a turn after a call with no result. Consequences beyond D45: D44's "the model's reasoning is never read" narrows to the part of it a framework marks, since unmarked reasoning in a working update shows as a progress line; R17's "new progress" includes a live working update, so a task that sends them keeps renewing its age. **Further change (proposed and accepted by the owner 2026-11-01).** After a review against recorded traffic, four changes to that amendment, which 8.3 states in full. (g) The user's message echoed back is no unit of activity, replacing the second half of (b): it says nothing of the agent. (h) In `activity` an update begins no card or line and leaves the gap running, as in `steps-and-activity`, replacing the first sentence of (c): the card begins at the first tool call or result or at the delay, so a turn answered within the delay leaves no card. (i) A message marked `kagent_adk_partial` true is a fragment of the model's output and no working update, so a token is never a progress line, a unit of activity or new life; kagent 0.9.4 sends them with streaming on (read in its source at tag v0.9.4, not measured). (j) A repeat is judged only where a stream opens: later on a stream every update counts, whatever it says, so that R17's "keeps renewing its age" holds for an agent that sends the same words with nothing to tell them apart. |
| D46 | a2a negotiates kagent's HITL extension | The `a2a` dialect offers `https://kagent.dev/extensions/hitl/v1`; a2a-go's activator sends `A2A-Extensions` only for a card that lists it (Q1), so an agent whose card does not is sent nothing new. A pause whose status message names the extension in its `extensions` and carries its payload is parsed and answered as `kagent-v1` does it (ask-user with choices, tool approval, nested); one whose message carries the payload without naming the extension is read as before: a text question when its parts are text alone, unusable otherwise. An answer always carries the header. Such a question is not marked as taking text replies, so a typed reply never answers it. The interaction records the extension it was read through, and the answer follows it. The approver warning at load is the same on both dialects, because the card is not known at load. Reason: A2A carries approvals only as extensions, and negotiating from the card is how A2A means an extension to be used; without it, a kagent agent on this dialect paused for an approval with prose alone, which nothing can approve (owner, 2026-10-20). Amends D45 (its S11 consequence), 6.3, 7 and 8.4. |
| D47 | One approval contract | Agent Kourier reads tool approvals and structured questions in one format, kagent's HITL extension (`https://kagent.dev/extensions/hitl/v1`), on both dialects, and no framework's own format. An agent built on another framework speaks the extension through an adapter of its own, as kagent's runtime does for ADK; anything else is a text question at most. Reason: A2A 1.0 defines no approval shape, and the A2A project has said such forms belong in an extension (a2a-python#412, 2025-08-28; the TSC closed A2A#2149, the core elicitation proposal, on 2026-09-22) but has published none. A survey of framework A2A servers on 2026-10-20 found each structured approval in a shape of its own and undeclared in the card (ADK's `adk_request_confirmation` data part, LangGraph's `Interrupt` artifact, Mastra's `suspendPayload`, Strands' `interrupts`), two declared extensions (kagent's, and Agent Stack's `interactions/approval/v1`), and frameworks that send text only or complete without asking (AG2, CrewAI, Microsoft Agent Framework, Pydantic AI's fasta2a). Reading each would tie the broker to formats that change with each framework's release. kagent's is declared in the card, carries each tool's ID, name and arguments and a decision per tool, and is used in front of more than one framework. Cost: a dependency on an extension kagent maintains; Agent Kourier holds to `v1` as `docs/reference/agent-contract.md` describes it, and reads an A2A standard approval extension too if one is published (owner, 2026-10-20). |
| D48 | Agents mention declared people | An agent notifies a person by writing `@name` in its reply, for a name in the Binding's `chat.mentions`; Agent Kourier then posts a message of its own for each person, of a `chat.Mention` part and fixed words only, after the reply and through the outbox, on every output path. A turn that completes or pauses mentions; one cut short, failed, stopped or rejected does not. Both the turn's text and the question text of a delivered pause prompt are read (tool approvals carry no agent question text and are not read); a question mention posts fixed words naming "the question above", runs only after the prompt is posted and recorded (so a refused or undelivered prompt mentions nobody), and shares the turn's `<turn>/mention/<user>` state, cap and per-turn serialization with the reply. A task that pauses and runs on under the same turn has its later text read too: it mentions only people the turn has not, and the cap holds across both. The state is one row per person (`<turn>/mention/<user>`), found by its existence, because the store clears a row's payload on delivery; an abandoned row counts as made, so a person is mentioned at most once a turn. Only people still declared are counted, so a list changed in between can take the turn over the cap. A turn whose final text could not be written mentions nobody, even if a stream had shown the name. The row's ID holds the user ID, as do the logs and traces that name the row. A crash after a row is queued, or a timeout, can leave it with no audit row, since a row found is not recorded again. No text is rewritten, `chat.Mention` and the conformance suite do not change (D35 now forbids a masked link rather than any link, which is what the code already did), and `chat.Mention` stays a whole message because a mention beside a body did not register in a test against Slack (probe in `docs/spikes/slack-mention-probe.md`). **Not allowed, by design, and not configurable:** broadcasts (`here`, `channel` and `everyone` are refused at load), a user ID or markup from the model, a name not declared, a user group (Agent Kourier stays out of the paging path; a later group mention is a decision of its own that amends the non-goal in section 4, shared with #101), and the model's words in the message that mentions. Each turn notifies at most `chat.maxMentionsPerTurn` people (default 2). No link code is added: Slack makes a bare URL a link that shows its own address (the concession `AllowAutolink` already records) and a workspace message URL its own reference; a link cannot be masked and nothing unfurls. Limiting links to the workspace would stop agents' dashboard and runbook links, so it is a separate, opt-in issue if anyone asks. A stale user ID notifies nobody with no error, so operators declare lasting owners, not a rota. |
| D49 | Bots' mentions start turns | A mention of Agent Kourier by another bot or incoming webhook starts a turn in the thread that holds it, on any Binding with a `mention` trigger (an empty `chat.triggers` is one), unless `chat.botMentions: none`, whose default is `any`. On by default, by the owner, against the recommendation to make it opt-in, on the understanding that every Binding changes on upgrade and that Slack cannot tell an agent from any other bot. The mention is read from the platform's mention event alone (Slack: `app_mention`, probe in `docs/spikes/slack-mention-probe.md`); a bot's message event is never a mention. **Limits:** fixed and per Binding, across every bot: 3 turns in any 30 minutes, 1 at a time, 20 in any 24 hours. They count messages, not threads, and a mention in a thread the Binding already owns counts, so two bots trading mentions in one thread are held to them. There is no hop count or visited set, because that needs state across separate processes, so nothing else bounds an exchange. **Prompt:** fixed text, with the mention and the thread so far in the untrusted block (R2): a turn marked to carry the thread reads what opened it and every author's messages since, except Agent Kourier's own and what was already a turn. **Never taken:** Agent Kourier's own mention; an edit that adds one; a bot a `botMessage` trigger of the Binding names, whose posts that trigger reads, so a token in an alert's text does not reach the agent this way from that bot; any bot's mention in a channel shared with another workspace (Slack: `is_ext_shared_channel`; the shared case itself is not probed). A turn nobody wrote never answers a pending question. A session a mention began takes a person's reply only if it mentions Agent Kourier, whatever `chat.threadReplies` says, because the thread was people's and another agent's mention must not make every later word in it a prompt; a thread already owned keeps its Binding's rule. A limit that stops a mention posts nothing in the thread, and it is counted, audited and in the digest. A mention `chat.mentions` makes counts as made once posted, because the two sides are separate processes and nothing reports back. Works only between separate Slack apps: Agent Kourier never reads its own posts and a channel belongs to at most one Binding per connection. Amends D36. (Owner, 2026-11-03.) |
| D50 | CRDs beside the ConfigMap route | Decided 2026-11-04. **Built so far (CK-8, CK-9, and the chart, CK-10; the docs and the migration how-to are CK-12's, `docs/how-to/migrate-config-source.md`):** a broker reads the three kinds from the cluster when `AGENTKOURIER_CONFIG_SOURCE=crds`, one object at a time, serving the Bindings whose `connectionRef` names the connection that `AGENTKOURIER_CHAT_CONNECTION` gives; the source keeps the last good generation of an object in memory, leaves an object out when it has none, and exposes what it refused (`config.Report`: each rejection with its reason and the generations observed and served) for the status writer. **Unknown fields (amended 2026-11-04, after the final review of the delivery).** On this route the API server's schema is the arbiter of what an object may hold, so the decoder of the source (`config.DecodeObject`) does not refuse a field that the broker's types lack, in the `spec`, the `status` or the `metadata` of any of the three kinds; it returns the paths of such fields and the source ignores them. The file route keeps strict decoding unchanged, `decodeBindingFile`'s refusal of a `status` included. The reason is a skew that cannot be fixed afterwards in a binary already shipped: the docs say to apply the CRDs first, and an image-only rollback leaves them new, so a broker is routinely older than its CRDs, and a later release that adds a field with `+kubebuilder:default` makes the API server add it to every stored object it serves, with no change of generation. A broker that refused the field read no Binding and no ChatConnection (each refused as `spec.chat.futureField: unknown field` and `spec.futureField: unknown field`; measured on kind 1.37.0 with the Binding and ChatConnection CRDs patched to default a new field, by `TestAFreshBrokerServesUnderCRDsThatAreNewerThanItself` with the old decoder), and a broker without its own ChatConnection exits 2 at start (`ownConnection`, read in the code and not run); a field of a future `status` or `metadata` left the whole object `Served: 0`, so that session recovery skipped its sessions and queued replies were dropped with `NoticeBindingGone` (measured on a fake client, and read in the code). The source logs each ignored field once for each generation of an object, as a warning that names the kind, namespace, name and generation and the path of the field (at most ten fields a line), never a value. What shows an operator that the CRDs and the broker differ is `agentkourier_crd_schema_state`, with the limit that the check has: it reads `mismatch` only when the CRD's annotation is another hash than the broker's, so a CRD edited by hand keeps its hash and reads `match`, and one with no annotation reads `unannotated`. An older broker ignores a field it does not know and does not apply it. Tolerance is for fields the types lack: a field they have, with a value they cannot read or that `Validate` refuses, is still refused. The informers also drop `metadata.managedFields` and the `kubectl.kubernetes.io/last-applied-configuration` annotation before they cache an object, and the last good generation is the cached object itself and no longer a second JSON copy of it (150 Bindings of 1.4 MB each: 617 MiB of live heap after the first read before the change, 415 MiB after, with the Set the caller holds; 410 and 208 MiB without it; measured against kind 1.37.0). The elected leader writes `Binding.status` (CK-9; `internal/broker`, the status writer, which reads that report and the Prober's conditions and never the spec): `Accepted` is composed from the report, and `BackendReachable`, `ChannelJoined`, `ApproversReadable` (only for a Binding that asks for tool approvals from `approverGroups`) and `Ready` are the Prober's, each with its `observedGeneration`. The Prober's `Target` carries the Binding's generation and each of its conditions the generation its pass began at, which moves with every probe whether or not the result changed, and a pass ends with a hook that tells the writer so. A Binding with several rejections has one `Accepted` reason, the first of `InvalidSpec`, `BackendNotFound`, `BackendRejected`, `ConnectionNotFound`, `ConnectionRejected`, `NamespaceNotAllowed`, `AgentNamespaceNotAllowed` and `ChannelConflict` that it has, with every message of the Binding in that order, so that the reason and the message do not depend on the order the source listed them in; a reason outside that set (none is today) would be `Rejected`. A message is redacted and cut to one line of at most 1024 bytes, with a mark where it was cut, before it is written. A status is read by the Binding's owner, so what reaches it from the probes is one sentence for each reason: the cause that a failed card request or chat read found (a host that may be in another namespace, the broker's own address, an ephemeral port that would change at each pass) goes to the `cause` attribute of the log line of the change and never to a status; the sentence ends with "the operator's log has the cause". It hides the cause and the address, and no more: a status still tells whether the backend answered (and with which status code), whether it did not answer in time, and whether the request failed some other way, so a tenant can tell those apart; it names no further class of cause (a name that does not resolve, a connection refused, a certificate not trusted), which would let a tenant tell more of which internal hosts answer. The message of a `ChannelConflict` names the Binding that holds the channel only when it is in the losing Binding's own namespace, and says "a Binding in another namespace" when it is not; the log and the report keep the whole text. How the writer writes is in (5). **Built in the chart (CK-10):** the chart renders the CRDs from the generated files (`make crds` writes `charts/agent-kourier/files/crds`, and `templates/crds.yaml` renders them as they are, adding the chart's labels and `helm.sh/resource-policy: keep`; the files themselves carry the annotation `agentkourier.dev/schema-sha256`, the SHA-256 of the file without that line, which `make crds` adds after controller-gen, so that Helm and `kubectl apply` apply it (measured), and a GitOps tool should (unverified: none has been run)) when `crds.install` is set, which was built to default to off and, amended 2026-11-06, follows the route when unset; `config.source` (built as `files` by default, amended 2026-11-06 to `crds`; with `files` the pod's template and every rendered object of the seven values files of `charts/agent-kourier/ci` are what release 0.1.6 renders, apart from its stamped version and image) and `config.chatConnection`, which become `AGENTKOURIER_CONFIG_SOURCE` and `AGENTKOURIER_CHAT_CONNECTION` only for `crds`; with `crds` the `config.*` values rendered as custom resources and no ConfigMap or mount, a ClusterRole (`list` and `watch` on the three kinds, `patch` on `bindings/status`, `get` on the three CRDs by name), and Secret Roles that name the Secrets the chart can see (`resourceNames`, with `rbac.secretNames` for the ones it cannot). The chart refuses `crds` when `.Capabilities` says the API server is older than Kubernetes 1.33 and when the cluster does not serve `agentkourier.dev/v1alpha1` yet. **Built in the broker (CK-10): the schema check.** With `crds` only, after Bootstrap (so that an API server that does not answer, or CRDs that are absent, are met first where they are named clearly), at once and then every minute until the broker stops, the broker gets each of the three CRDs by name (the dynamic client it has, under the ClusterRole's rule), reads the annotation `agentkourier.dev/schema-sha256` and compares it with the hash of the schema it was built with (`v1alpha1.SchemaSHA256`, written by `make crds` into `api/v1alpha1/crd_schema_hashes.go` together with the annotation in the generated files, and held to them by a test in `api/v1alpha1`; a chart test holds what the chart renders to the same value). It starts in its own goroutine, so a slow API server holds nothing up, and the shutdown waits for it. The gauge is set on every pass; the log speaks only when a CRD's result changes: a mismatch logs a warning that names the CRD and both hashes, when the CRD's result changes to it (so again after `unknown` and back; during an outage the series is `unknown`, so an alert on `mismatch` resolves and fires again); a CRD with no annotation (from a chart or file older than the annotation, or made by something else) is logged at info and is not a fault; a CRD that cannot be got (RBAC, an outage, absent) is a warning; and a CRD that is brought back in step is told, once. None of them stops the broker. **The annotation is a statement by whoever wrote the CRD, not proof of what the API server serves**: a CRD edited by hand keeps its hash, and one applied from a changed file under an unchanged hash would match; comparing the served schema itself is not built. The result is the gauge `agentkourier_crd_schema_state{crd,state}` (`match`, `mismatch`, `unannotated`, `unknown`), whose series exist only once set, so a broker on files has none and makes no call. **What a reader of a status sees, measured for the docs (CK-12, kind, Kubernetes 1.37.0):** after an edit `Accepted` is at the new generation within seconds while the probed conditions and `Ready` still say what they said of the old one, and the `READY` column still says `True`, until the next pass: it cannot begin within `minRevisionGap` (30 s) of the start of the last, the loop looks each 5 s and a probe may take 10 s, so by those constants about 56 s for one Binding once the status writer's 10 s from the end of its last write and its 1 s tick are added, and more with many slow backends, since a pass probes 4 at a time; `Accepted` itself lags up to about 21 s (the poll, the gap and the tick). 12 s and 23 s were measured, an edit made just after a pass; `kubectl` 1.37.1's `wait --for=condition=Ready` waited for the new generation. A Binding made again has no status for up to one poll (4 s measured), then `Unknown` with `BackendReachable:Pending`. `agentkourier_binding_ready` is the prober's alone: a Binding refused after an edit and served from its last good generation reads `Ready=False` in its status and 1 in the metric, and one that is not served has no series, so the alert on a refusal is `agentkourier_config_binding_rejections`. **Not built:** the broker reads no Kubernetes version (the minimum of Kubernetes 1.33 for CR mode, below, is enforced by the chart, from the version Helm is given). Taken at review of the build: a generation that is refused does not decide whose Binding it is, the last good one does, so an invalid edit that names another broker's connection does not take a Binding out of routing unreported; the broker's own ChatConnection is kept whatever uid it is made again with, deleted or invalid, and while it is deleted its Bindings and their backends that are gone are held with it; a Binding's rejection never quotes the text of an object of another namespace (the owner's text stays in the log and in `Report.Invalid`), and for an object that does not allow the Binding's namespace it answers as for a valid one, `NamespaceNotAllowed`; the source says its cache may lag while the API server cannot be reached or an informer cannot list or watch, which makes `agentkourier_config_stale` 1: a probe that lists one object of each kind every 30 s, with a 10 s timeout, sees an outage from its first failed probe to its first good one (a refused or throttled connection and a timeout reach no informer handler, so only the probe sees them), and an error status that an informer does report, such as a revoked Role, holds it for 90 s after the report; the probe is three small lists per 30 s on the source's own client, which has the informers' rate limiter (client-go's default of 5 requests a second); and the leader's Lease has its own client and rate limiter, so that the Secret informers cannot delay a renewal. What follows is the design, and the writer is built to it. Agent Kourier is to read `Binding`, `AgentBackend` and `ChatConnection` from CRDs as well as from files. `AGENTKOURIER_CONFIG_SOURCE` is to be `files` (the default, and the meaning of unset) or `crds`. There is no fallback and no merging: an unknown value fails the start, and a broker on `files` ignores any CRs in the cluster. Both routes stay fully supported. **The chart's default (amended 2026-11-06, owner decision):** `config.source` defaults to `crds`, which is the route to run on Kubernetes; an unset `config.source` reads as `files`, so a values set that lacks the key (`helm upgrade --reuse-values` from a release that had none) keeps the route it had; and an unset `crds.install` follows the route (true with `crds`, false with `files`), an explicit true or false always winning, so true with `files` is the first step of the move. The broker binary's own default stays `files`. Inline `config.*` with the CRDs already served stays allowed, and the chart refuses the cases it can tell are wrong for an install of the ConfigMap route that upgrades with its old values (`config.existingConfigMap`, a cluster below 1.33, `config.*` whose CRDs are not served, no ChatConnection to serve), each with a message that names `config.source: files`. The ConfigMap is the simple route for one team and for a proof of concept, and CRs are for many teams that own their Bindings. Before that amendment an install that set nothing new was meant to behave as before, and the one way it could refuse what it accepted before was a cap named in (2). **(1) Failure model.** File mode stays all-or-nothing (7): one owner and one reviewed artifact, so a bad config is a start failure, or the last good config marked stale. CR mode is per object, because different teams own Bindings and one team's typo must not freeze everyone else's. The same `Default`, `Validate` and resolution code runs on both routes; only what the broker does with a rejection differs. In CR mode an invalid update leaves the last good generation of that object serving, and its status says which generation is served; an invalid new object is not served; a deleted object is removed; a Binding whose backend or connection reference is missing or not allowed is dropped from routing with a condition; of two Bindings on one channel the older (`creationTimestamp`, then namespace and name) is served and the other is not, so a Binding created later cannot take a channel from an older one, but age alone decides, so an older Binding edited onto a younger one's channel displaces it, as does an older Binding whose broken reference heals; a Binding whose Secret is missing stays routed and the prober reports it. Caches that have not synced publish nothing, so an empty or failed cache is never read as every object removed. Leaving the routing table is not free (a dropped Binding's messages are ignored, its queued replies are dropped, its sessions are not recovered), which is why a Binding stays routed whenever it can. An invalid `AgentBackend` or `ChatConnection` follows the same last-good rule, and since only a Binding has a status, each Binding that refers to it gets `Accepted=False` with the reason `BackendRejected` or `ConnectionRejected`, naming the object and the generation served, along with a log line and a metric. The last good generation is kept in memory; that is a default taken at sign-off, reversible until it is built, and it means a restart during an invalid generation leaves that Binding unserved until it is fixed; retention must not treat a rejected Binding's sessions as an unknown Binding's and expire them early. **(2) One authoritative validator.** `Default` and `Validate` stay authoritative on both routes. A CRD's schema and CEL rules are a copy that fails fast at `kubectl apply` and may cover less than `Validate` does; a rule that cannot be written there, or that the apiserver's cost budget refuses, stays broker-only and shows as `Accepted=False` (7). The one thing that the broker accepts and a client can have refused is a field its types lack, which the source ignores (Unknown fields, above). The CRDs carry 57 CEL rules (`+kubebuilder:validation:XValidation` markers in `api/v1alpha1`: 10 on `AgentBackend`, 47 on `Binding`, none on `ChatConnection`; counted 2026-11-08, with D51's), and each is written to refuse only what `Validate` refuses; what holds it to that is the corpus and its generated variations, and for the URL rules a test that needs no cluster, not the text of the rule. **Budget, measured on a Kubernetes 1.37.0 apiserver** (`make crd-corpus` applies the CRDs to one, so a rule over budget fails there): the budget is per CRD. When `Binding` had 35 rules they were about 1.1% of it (the whole set copied 91 times was accepted, 92 times was not; the rules added since were not measured apart, and `make crd-corpus` applies them all), because the lists and maps they walk have `maxItems` or `maxProperties`, and the reserved-header rule has a `maxLength` on the header name. The 7 rules that `AgentBackend` had then were about 7 to 8% of that CRD's (13 copies accepted, 14 not), because `url` has no `maxLength`. A URL of 1.1 to 1.2 MB is refused by an apiserver with `actual cost limit exceeded` where `Validate` alone accepts it; the file route refuses such a file first (`maxFileSize`, 1 MiB, in `internal/config/config.go`), so nothing breaks, and `url` gets no cap, which would reach ConfigMap installs for nothing. The budget refused two candidates, which are left out: a byte count, `size(bytes(v))`, over the values of `match` and `exclude`, which have no `maxLength` (9.4 times the limit for one rule; the rules count characters instead, which is never more than the bytes), and the refusal of a duplicate trigger, which compares each of the 50 triggers with every other (78.7 times the limit for the rule, and 7.9 times the whole CRD's). **Where CEL is not Go.** CEL's `url()` is `url.ParseRequestURI`, not the `url.Parse` the broker uses: it throws on `http://host#fragment`, which the broker accepts, and `getHostname()` is empty for `http://:8083`, which the broker accepts too (measured on 59 716 URLs, of which the broker accepts 2 687: `isURL()` refuses 538 of those, `url()` throws on the same 538, and `getHostname()` is empty for 141 more; this count and the duration count below come from a harness that is not in this repository, and `TestCELURLRulesRefuseOnlyWhatURLParseRefuses` in `api/v1alpha1` is what holds the URL regexes to `url.Parse` now). A throw refuses the object, so the URL rules are regular expressions that copy only what `url.Parse` is certain to refuse: no `http://` or `https://` and an authority, userinfo (an `@` in the authority), a control character before any `#` (`url.Parse` cuts the fragment off before it checks, so one after the `#` loads), and a space, backslash, caret, backtick, brace or bar in the host; a bad percent escape, a bad port or an unclosed bracket is left to the broker. `duration()` is evaluated as `time.ParseDuration` is: of 22 657 strings (every string of 4 pieces of the grammar, and the edge cases of the ranges), the 282 that `ParseDuration` accepts did not make it throw, and each had the same sign, the same zero-ness and the same place against every range, so the duration rules use it (measured on 1.37.0 only, by the same harness). A regex that must compile is not copied. CEL has no compile check of its own, but `''.matches(v)` throws on a pattern that does not compile (measured on 1.37.0), which would refuse the object; it compiles with the apiserver's Go, though, whose syntax differs from the broker's across versions (a named group written `(?<name>...)` needs Go 1.22, so an older apiserver would refuse what the broker accepts), so the rule stays broker-only. The rule that an extract's regex has a group named like the entry looks for the text `(?P<name>` or `(?<name>`, which a named group of that name needs. **What an update does to an object that a rule refuses** (measured on 1.37.0 with the CRD applied after the object was stored, and read in the apiserver's source, `apiextensions-apiserver` 0.37.0): a rule is ratcheted. An update that leaves the value under the rule as it was is let through, and the rule's message comes back to the client as a warning; an update that changes it is refused. A rule on an object is evaluated again when any field of that object changes (an `approverGroups` that is refused blocks a change to `askUser` in the same `interactions`), and a list that is not a set or map list (`triggers`, `headers`) is one value, so an invalid trigger that is left as it is blocks adding another trigger, and fixing one of two bad triggers is refused: a repair must fix them all in one write. A write to `status` evaluates every rule of the schema, those of the spec included (`status_strategy.go`); the spec is the stored one, so from Kubernetes 1.33 they are ratcheted and a status write is not refused, but each carries one warning for every rule that the stored spec breaks, which the status writer's own `WarningHandler` counts instead of logging them: the writer says so once for the Binding, for as long as it leads, with how many warnings a write carried and the text of the first. **Corrected 2026-11-04 (CK-10), measured on kind:** a `Binding` stored invalid by a CEL rule (the CRD applied with that rule as `true`, the object created, then the real CRD applied) has its ordinary updates ratcheted on 1.30.13, 1.31.0, 1.32.0, 1.32.5, 1.33.1, 1.35.0 and 1.37.0 (a label update and a change of `spec.chat.channel` pass with a Warning), but a server-side apply to `/status` of that object is refused with `Invalid` (`spec.identity: set userId, tokenSecretRef, or both`) on 1.30.13, 1.31.0, 1.32.0 and 1.32.5, and passes with a Warning on 1.33.1, 1.35.0 and 1.37.0 (1.34 was not tried). So a status write ratchets from 1.33, not from 1.30. Ratcheting is on by default from Kubernetes 1.30 and cannot be turned off from 1.33 (the feature gate table has it off in 1.29, and an in-process 1.29 validator refused an unchanged stored-invalid `Binding`, which no 1.29 cluster confirmed). **CR mode requires Kubernetes 1.33 or later** (owner, 2026-11-04, who chose it over 1.30, where ordinary updates ratchet but the status write of such an object, which only a later tightening of a rule can produce, is refused and would be reported as failed and retried with backoff while the Binding is still served), which the chart checks. The first chart that ships these CRDs is the first that has them, so no stored object predates a rule. What can store an object invalid is tightening a rule later (loosening one is safe), so a rule is tightened only if every object an earlier release accepted passes it, or is shipped knowing the above. The invariant is that every object the schema refuses, the broker refuses too, so nothing the schema refuses is accepted on the file route. `test/crdcorpus` is what proves it, and `make crd-corpus` runs it: a kind cluster with only the CRDs, to which every entry of the corpus is sent as a server-side dry-run create. The valid half is every resource in the repository's API fixtures, examples, recipes and kind tiers, and the edges of what the markers and the CEL rules allow, such as a duration at each end of its range, a header name of 256 bytes in 128 characters, and a URL with a fragment; the invalid half has an entry for each rule of `api/v1alpha1/validate.go`, with whether the schema refuses it and, if it does not, why only the broker does, so a rule that moves from the broker alone into the schema changes its flag and a reason that stops being true is a rule to write. A generator also makes thousands of variations of valid objects (a boundary, a case, a field left out or written empty), and the schema must accept each that the broker accepts (a CI job runs it). **Broker-only, as built.** The schema refuses 196 of the 217 invalid entries (counted 2026-11-08 from the corpus's `# schema:` verdicts, which the crd-corpus job checks against an apiserver). Of the 21 it does not, 2 are metadata that an apiserver handles before the schema (an entry cannot be sent), and 19 are left to the broker: a Binding file that sets `status` (a rule of the file loader and not of `Validate`: on the CR route the object carries a status); a `match` value of 512 characters or fewer that is over 512 bytes (below); a regex that does not compile, in `match`, `exclude` and `extract` (above), and in a `personMessage` trigger's `match`; a regex of `match`, `exclude` or `extract` that compiles to more than 2000 instructions, and a Binding's regexes that compile to more than 5000 together (the schema sees a regex's text, not the program Go makes of it); a `promptTemplate` that does not parse, names an extract the trigger lacks (a `personMessage` trigger's too, which has none), fails when it runs, or holds a range, a variable, a define or a function that makes a string longer (`text/template`, which CEL cannot do); and a duplicate trigger (over the budget). Parts of other rules are broker-only as well, and have no entry of their own: a URL that `url.Parse` refuses for a bad percent escape, port or bracket, and an `exclude` value of 512 characters or fewer that is over 512 bytes. Three things keep the copy faithful. The schema counts characters where the broker counts bytes, so a length in the schema is never the stricter. A field that `Default` fills, or that `Validate` tests only when it is set, accepts the empty string in the schema as the broker does: `""` stays allowed in the five enums `Default` fills (`output`, `progress`, `threadReplies`, `botMentions` and `from.kind`), in `thread.by`, which `Validate` reads as unset when it is empty, and in `acknowledgment.emoji`, and is not in the enums that `Validate` refuses it for (`dialect`, `platform`, a trigger's `type` and an `extract` entry's `field`). And a `metav1.Duration`, which generates as a plain string, carries a pattern that accepts every string `time.ParseDuration` accepts and some it does not (a bare unit such as `s` or `.s`, an overflow), which the broker refuses. A bound the schema has is a cap `Validate` enforces too, so a config over a cap is refused on the file route as well. There are four, each far above any config in the repository (two triggers, three `extract` entries, one header, a header name of 16 characters): `maxTriggers`, 50 triggers in a Binding's `chat.triggers`; `maxExtract`, 32 entries in a trigger's `extract` (which also bounds `thread.closeWhen`, whose keys must be extracts); `maxHeaders`, 32 headers in an AgentBackend; and `maxHeaderNameLen`, 256 bytes in a header's name. They apply on both routes. An install over one exits 2 at start (the same as any config that does not load), and a running broker that reloads a config over one keeps its last good config; `dry-run` finds one before an upgrade, and `docs/how-to/upgrade.md` says so. The other bounds a rule of `Validate` already had are in the schema as well (`maxMentions`, `maxApproverGroups`, and `maxTriggerRegexLen` for an `extract` regex); a `match` or `exclude` has at most six entries, one for each message field. Rules that span objects (a reference exists, `allowedNamespaces`, the target's dialect, one Binding per channel, a Secret's keys) are resolution rules and never schema; in CR mode they become conditions. **(3) Packaging.** The CRDs are generated from the API types and ship in the chart's `templates/`, not its `crds/` directory, because Helm does not upgrade or delete what `crds/` holds (Helm documentation, not measured here) and a stale CRD silently drops new fields. They are kept on uninstall (`helm.sh/resource-policy: keep`) and installed only when a value says so, which was built to default to off and, amended 2026-11-06, follows the route when unset, so an installer who may not create CRDs sets it to false. **Measured with Helm 4.3.0 on kind, Kubernetes 1.37.0 (and 1.30.13 where said):** a release that renders a CRD and custom resources of it fails on a first install (`resource mapping not found ... ensure CRDs are installed first`), by server-side apply, which Helm 4 uses by default, by client-side apply (`--server-side=false`) and in a server dry run, and creates nothing. So the chart renders the custom resources only when `.Capabilities.APIVersions` has `agentkourier.dev/v1alpha1`, and otherwise fails with what to do: one release with `crds.install=true` on the files route, then one with `config.source=crds`, which works (the ConfigMap and its mount go, the custom resources appear). An upgrade applies a changed CRD from `templates/` (its schema and annotation changed), and turning `crds.install` off, or uninstalling, leaves the CRDs. Going back to `files` makes Helm delete the custom resources the chart rendered, and keeps the ones made by hand, unread, and the CRDs; `helm uninstall` deletes the rendered ones and the ClusterRole, and keeps the CRDs. Helm refuses `crds.install` over CRDs that `kubectl` made (`invalid ownership metadata`; 1.30.13 too), and over the kept CRDs of a release of another name, and adopts them under the same name; so a platform that applies the CRDs itself leaves `crds.install` off. `helm template` and `helm lint` see only the versions they are given: `helm template` takes `--kube-version` and `--api-versions`, which Argo CD passes (`util/helm/cmd.go` in its source, read and not run here; where the values come from, and how it treats `helm.sh/resource-policy: keep`, are not verified here), and `helm lint` takes no API versions but, in lint mode, logs a template's `fail` and goes on (measured), so it passes a values file for `crds` without having checked the CRDs. The largest CRD is 40 KB, far under the 256 KiB of client-side apply, so Argo CD needs no `ServerSideApply` option for it. **(4) No admission webhook.** It would add TLS, certificates and an availability dependency to the path a team uses to fix a Binding. Rules that only the broker can check surface as `Accepted=False`. **(5) No separate controller, and no controller-runtime.** Every replica reads the three kinds with informers, as every replica loads files, so a standby can take over; only the elected leader writes `Binding.status`, with client-go (built, CK-9). The apiserver's status subresource is applied server-side, forced, under one fixed field manager (`agent-kourier`), so there is no write-conflict retry loop; a write that fails is tried again after 10 s, then 20 s, and so on up to 5 minutes, and is said once in the log until one succeeds and counted by `agentkourier_binding_status_writes_total`. Each call to the API server is given up on after 3 s, or after half of the margin that the election leaves between its renew deadline and its lease duration if that is less, and never after less than 250 ms (both are chart values, and the margin is 5 s at the defaults; a margin under half a second is one that the writer cannot keep), so that a request that hangs holds up no other Binding's write and a write that the fence let through is given up before another replica can lead; the client stops waiting, and a request that was sent is not unsent. An apply to `/status` does not check `metadata.uid` (measured on 1.30.13, and in the review of CK-9 on 1.33.1 and 1.37.0: an apply with a wrong uid, and one with the uid of the object before it was made again, are both taken, and the status lands on the new object), so the apply carries none. What keeps a status from landing on an object that was made again is the rule below that leaves such a Binding alone, and it works only once the cache has seen the new object: during a watch outage the old object's words can land on a new one, until the cache recovers. The writer reads the status that each Binding has from the cache of the Binding informer that the source keeps, which every replica has, and makes no list of its own; it writes nothing while that cache has not synced, and says so once. It looks at each tick (1 s), and makes a pass over every Binding only if something moved: the Prober's hook, a report that is another, an event of the Binding informer, a write that was held back and is due, or the slow pass (every 10 s). A broker that serves a Binding (it is in the broker's snapshot) says what it serves, and puts the status back if it says anything else, whoever changed it, a person included, at most once every 10 s for a Binding (counted from the end of its last write); each put-back is counted apart (`result="put_back"` of `agentkourier_binding_status_writes_total`), and the third in a row, each within a few gaps of the last, is said once in the log with the Binding's name. A Binding that was deleted and made again has an empty status and a new uid, which the informer shows at watch latency and the snapshot does not until the next reload (up to 10 s later): until then the writer writes nothing for it, since what the snapshot and the Prober say is the old object's, and the new object's status comes with the reload, as Pending until its first probe. The writer leaves a Binding alone while the cached object has another uid than the one the snapshot serves. A broker that only reports a Binding (the source refused it, so it is not in the snapshot) writes when it first sees the Binding, when its own words change, and when the status holds none of the types it writes; it does not answer back to a status that differs from the one it wrote, except where the rejection can only be its own: a backend that is not found or rejected, a connection that is rejected, a namespace that is not allowed or a channel that is taken names a connection that exists, which only that connection's broker reports, so there it puts its words back like a server. A reporter of a refused spec (`InvalidSpec`) or of a connection that does not exist (`ConnectionNotFound`) does not, since another broker may report those too. It leaves a reported Binding whose cached generation is below the one its rejection was made for (the object was made again): for generation 1 again the cached generation cannot tell, and the old rejection may show on the new object for one reload. There is no periodic heartbeat and no `lastProbeTime`, so a status write is not watch traffic for every consumer. It uses a client of its own, with its own rate limit (20 requests a second, burst 40), so that a burst of status writes cannot delay a Lease renewal. A standby writes nothing; a deposed leader must not write (D37), so each write is checked against the lease fence that the chat writes pass, and a write it refuses ends the process. A new leader does not overwrite a good status with the `Unknown` (reason `Pending`) that its conditions start from before their first probe: such a condition, and one that the Prober has not listed yet, is replaced by what the status already says of its type when that is of the generation served, and is written as Pending when the status says nothing of it or says it of another generation, an older one or one above the generation served, which cannot be of this object (a `Ready` that a rejection wrote, `Accepted:<Reason>`, is never carried over to a Binding that is accepted now). A probed condition that the Prober made for another object of the same name (a different uid: the Binding was deleted and made again, which restarts its generation at 1) or at a generation above the one served is Pending as well, so no status says an `observedGeneration` above the one served and a `kubectl wait` is not told that a condition of the old object is met. A condition whose status is unchanged keeps its `lastTransitionTime`; one whose status differs from the status's is dated when the writer saw it change, or by the date this writer already gave the same status of the type while the cache is behind. With no leader, status goes stale. A SQLite broker has no election and is its own leader, so it writes. **Two writers of one Binding.** Two brokers can both report one Binding, and the one that serves it has the last word. A broker owns a Binding whose `connectionRef` names its connection or names no connection that exists (below), read from the raw object, so a refused edit counts: an edit that names broker B's connection while the last good generation names broker A's is reported by both (A says the generation refused and the one it serves, B says the generation refused and none served), and so can a Binding whose connection was made again with `--force`, when another broker's poll falls in the gap and finds no such connection (it reports `ConnectionNotFound`). A, which serves it, puts its words back; B, which only reports it for a refused spec or a connection that does not exist, writes once and does not answer back. So the two do not fight, A's own writes are bounded by the gap, and a wrong status of a Binding that a broker serves, or that it reports for a reason that is its own, lasts a watch event and a gap and not for ever. A stray `ConnectionNotFound` over the words of a broker that reports the Binding as `InvalidSpec` stays until that broker's words change. Two brokers that both serve a Binding (two releases that name the same ChatConnection) put it back at each other every gap for as long as they differ, which nothing in the writer can tell from a controller that writes the status; it is counted, said once in the log, and for the operator to end (`docs/how-to/troubleshoot.md`). No broker ranks another's report beyond that, since B cannot know which broker serves: the rule is by role, which the snapshot says. Among the replicas of one broker the fence leaves one writer at a time, and a new leader sets right the status it finds, at once if it serves the Binding and at first sight if it reports it: the previous leader's may say what that leader held in memory (a served generation), and the new leader says what it serves, which is the truth once it leads. **(6) One connection per broker.** CR mode requires `AGENTKOURIER_CHAT_CONNECTION=<namespace>/<name>` (**Amended by D53:** required unless `AGENTKOURIER_CONNECTION_NAMESPACES` is set; the hold applies when there is an own connection), and a broker owns only the Bindings whose `connectionRef` names that connection: only those are routed and probed, and, but for the case below, written. Otherwise any team's second `ChatConnection` would stop the broker, which fails on anything other than exactly one; naming it also lets two releases share a cluster. A Binding whose `connectionRef` names no existing connection is owned by no broker, so the elected leader of any broker that sees it writes `Accepted=False` with the reason `ConnectionNotFound`, with the same content from each, and a reference to a connection another broker serves is left to that broker. The ownership of a refused edit is read from its raw object, so an edit that names another existing connection than the last good generation does is reported by both brokers, and the one that serves the last good generation has the last word (5). File mode keeps its rule of exactly one `ChatConnection`. The broker's own connection, if it is missing or invalid at start, is a start failure, as today. While the broker runs, including when the connection is deleted, it keeps the last good generation, with a log line and a metric, and the Bindings that refer to it say so in their status; a takeover by another replica uses its last good too, and a process restart fails at start. The connection's Bindings are held with it (decided by the owner after a rollback from CRs to a ConfigMap lost answers in the kind tier): while the own connection is deleted and held, the Bindings that named it and are gone from the cluster too, and the AgentBackends that those Bindings, and the Bindings of it that are still there, name and that are gone, are held at their last good generation, so that Helm deleting what it rendered (the AgentBackend, then the Bindings by name, the connection last, while the old pods still run) does not stop a pod that is still answering. A read can fall between those deletes, and over a slow API server it often does (measured: from the first deletion to the connection's, 1.8 to 5.6% of the 10 s read with no added latency and 50 Bindings, 47% with a 40 ms round trip), so a deletion takes effect only at a read that finds nothing newly gone, which makes Helm's whole run of deletes one change. A read that finds an object gone that the read before found there changes nothing: that object, and every one gone before it whose deletion has not taken effect, stays served at its last good generation as if it were still there, with no word in `Report.Invalid` and no object for its status (the writer finds none, as for a held Binding). At the first read that finds nothing newly gone, and no sooner than `settleFloor` (8 s: the 10 s poll less its jitter, so that the next regular read settles and one a moment after the last, such as the minute's recheck, does not) after the last read that found something newly gone, those deletions take effect together: the objects are not served, and are kept, not served, for a minute more (`goneGrace`), so that a connection deleted inside it takes them into the hold. A stream of deletions cannot keep an object served for ever: one first found gone `goneGrace` ago takes effect whatever else is found. A connection that is gone at any read takes all of them into the hold at that read, deferred or not. The source's fingerprint carries a mark while a deletion is due, so that the Reloader reads again at its next poll and not at its recheck of a minute. This bounds the split and does not close every case: a deletion that goes on longer than `goneGrace` between its first object and the connection can still lose what went first. A held Binding is served and probed as before, its Secrets stay followed, it has no object and so no status (the writer finds none and writes, says and counts nothing), and each held object counts in `agentkourier_config_invalid_objects`, in `agentkourier_config_held_objects` and in `Report.Invalid` as deleted; a held Binding that cannot be served (it lost its channel to an older Binding, or its backend is gone) is counted there and not served, and is no rejection to count. The source says once, at Warn, that the hold began, how many Bindings and backends it holds and how many held Bindings have no backend, and at Info when it ended. The hold ends when the connection is back, when what is still gone goes, or when the broker restarts, which has no last good and fails at start as above; every replica's source holds as the leader's does, so a failover during the hold keeps routing. **The cost:** deleting the connection on purpose does not stop routing until a restart, and a Binding deleted alone, while the connection exists, stops at the first read, no sooner than 8 s after the read that found it gone, that finds nothing newly gone (about 10 to 20 s with the reads every 10 s, and later behind a stream of other deletions, `goneGrace` at most, where it was 10 s), and comes back, held, if its connection is deleted within the grace after that. While the connection is held, a Binding that is deleted stays held: it stops when the connection is back and the Binding is deleted. A held Binding keeps its channel against a newer one, which is told that the Binding it names is deleted and held. A Binding made again during the hold is the new object with its new uid and generation, never the held one. Nothing of this is in the file route, whose source holds nothing. D37 is unchanged. Amends D6, D30, D34, D40 and D42. (Owner, 2026-11-04.) **Amended by D52 (2026-11-07):** in (6), a broker also serves the team connections in the namespaces its admission list names. |
| D51 | People's messages start turns | A `personMessage` trigger starts a turn on a message a person posts at the top level of the bound channel, with no mention, for a channel where people report things and an agent should read every report (an incident channel). It is a trigger type beside `mention` and `botMessage` (8.2), with the `botMessage` trigger's fields where a person's message has them: `match` and `exclude` read `text` alone, `promptTemplate` and `limits` are required (D41, D31), and `from`, `extract` and `thread` are refused, because a person's message has no sender to name, no structured part and no key, and each message is a thread of its own. **The turn is the person's.** It is anchored to the message and answers in its thread, and it names the person who wrote the message, so it is attributed as any turn a person writes (8.2, 8.5): the prefix and the actor metadata, audit rows that name them (a refused prompt's too), the answer streamed to them, and rating buttons only with `feedback.enabled`, as an answer to a person has (8.7). Its source is `personMessage` (amends D41), to which feedback attributes no alert. **Its thread takes only mentions**, as one a bot's mention began does (D49), whatever `chat.threadReplies` says: people discuss a report under it, and with `all` every reply would be a turn that no limit of the trigger holds. A mentioned reply carries the unmentioned replies since the previous turn as untrusted data (D38). **Limits:** they count starts, not turns (owner, 2026-11-08): a mentioned reply in the thread is a turn that no limit counts, as a person's reply in any thread Agent Kourier owns is (an alert's included) and a person's mention is (a `mention` trigger has no limits), so on a Binding with a `personMessage` trigger and no `mention` trigger one report opens a thread in which anyone in the channel can ask follow-ups, one turn at a time. A start that a limit stops is audited under the person (`trigger_refused`, ref `personMessage`, reason `limit_` and the limit), by message ID and never its text, so a member who spends the limits for everyone can be found: once for each person, trigger and window of `rateLimit.per`, which the first stopped message opens, so a flood of one person's messages is one row a window while the metric and the digest count them all. The windows are held in memory, at most 4096, so a restart or a change of leader may write one more row; a row that could not be written opens no window; and past the bound they are forgotten, which writes more rows, never fewer. A bot's mention's is audited under nobody, each time. A start holds its concurrency place for its own turn alone, while that turn is queued or its task runs (`sessions.turn_mention`, through an answer too), and a later turn of its thread holds none, as for a bot's mention. **Never taken:** Agent Kourier's own posts, a bot's message, Slackbot's (Slack sends a reminder under the user `USLACKBOT` with the bot ID `B01` in the workspace probed, so a reminder is a bot's message and one that mentions Agent Kourier a bot's mention (D49); a custom response comes with no bot ID as subtype `slackbot_response` and is dropped as a subtype, and a plain Slackbot post with no bot ID, which the probe did not see, is dropped as no person's; probe in `docs/spikes/slack-user-token-and-slackbot-probe.md`), a reply in a thread (a `thread_broadcast` too), an edit or deletion, a direct message, and a subtype other than a plain message and a `file_share` with text (the same list as for a reply, unconfirmed against Slack). A top-level message that mentions Agent Kourier is the `mention` trigger's where the Binding has one, whatever the order of the list, and uses no place in the `personMessage` limits; where the Binding has none it is a message like any other. On Slack a mention is Agent Kourier's token in the text or where Slack registers one in the blocks (a rich_text user element, a section or context block's text), as Slack's `app_mention` has it, so the message event and the `app_mention`, in either order, decide alike. A message no trigger takes is not remembered, so the `app_mention` of the same message can still be the mention trigger's, and a redelivery is counted unmatched again. A message the trigger took is remembered whatever the decision, in memory and so for one leader's term, so a second delivery is a dedup: a `limited` one does not start late once capacity is back, and a `not_started` one is not refused, audited and counted again. Where the Binding has a `mention` trigger, an event that says a `limited` message mentions Agent Kourier (an `app_mention` for a mention the adapter did not see in the message event) is still the mention trigger's, if the Binding still has one when it arrives: nothing was posted, so the person's mention is answered. After `not_started` it is not, because the thread already has the note that says so. Where the Binding has no `mention` trigger, the `app_mention` is the same report. `match` and `exclude` read the raw text: they filter noise and are no access control (a zero-width character inside a word gets past an `exclude`). **Who can start one:** anyone who can post in the channel, held to the trigger's limits. That includes a person of another workspace in a channel shared with it, as a person's mention does today: D49 refuses another workspace's bot because nothing bounds what a bot posts, and a person of another workspace is a member of the channel like any other, which the channel's trust (section 10) already covers. An app that posts with a person's user token is a bot to Agent Kourier, not that person: Slack sends its post, immediate or scheduled, and its `app_mention` with the app's bot ID, `app_id` and `bot_profile` (measured for one app with granular scopes, same probe; a classic app and a legacy token were not), so a `botMessage` trigger can name it and its mention is a bot's. A post made with a person's client session token would be theirs, and nothing in it would tell the two apart (not measured). A trigger is a thing the Binding's writer adds, so nothing changes for a Binding that does not. It needs no scope or event the app has not: `message.channels` and `message.groups` already carry the replies in threads (`channels:history`, `groups:history`). The digest line says "messages" for every trigger, a person's or a bot's, because a window is named by its trigger's place in the list, which a reload can give another type before the line is posted (amends the wording of 8.1 and D49). `agent-kourier dry-run` replays the trigger with the intake's own matcher and the same test of which message it is tried against. The text is untrusted (R2), in the same block as a bot message's. (Owner, 2026-11-08.) |
| D52 | Team-owned chat connections | Decided 2026-11-07 (owner). **Amended by D54:** a namespace may also be admitted by a label selector, and with no own connection and nothing set every namespace is. **Built 2026-11-08, unreleased until 0.3.0.** Numbered D51 while its pull request was open, which the code's comments of that work also said; renumbered because D51 is the `personMessage` trigger. Amends D50 (6), and D50 (1)'s hold, which stays the own connection's alone. Amended the same day, at the review of its build plan against the code (owner): the store migration, no hold for a team connection, the bound, the status of a connection no longer served and the rules across connections. A team that manages its own chat app owns its `ChatConnection` as a resource, as it owns a Binding, and does not run a broker for it: the platform's broker serves it. **Served set.** A broker serves its own connection, if it has one (D53), named by `AGENTKOURIER_CHAT_CONNECTION` as today (missing or invalid at start is still a start failure), and every `ChatConnection` in the namespaces of `AGENTKOURIER_CONNECTION_NAMESPACES` (chart `config.connectionNamespaces`), the platform's admission list; unset, the broker serves its own connection alone, as today. The list is the platform's consent: without it any namespace that may create a `ChatConnection` would make the broker hold a chat connection on tokens nobody reviewed. A connection outside the served set is another broker's, as in D50 (6), so per-team brokers stay possible for a team that wants its own failure domain (open question Q11). The number of served connections, the own one included, is bounded by a constant that no setting changes (16 until the work that builds it measures what a connection costs): the own connection, when there is one, always counts first, team connections are served oldest first (`creationTimestamp`, then namespace and name), and the Bindings of one that is left out say so (`ConnectionNotServed`, below). **Each served connection** gets what the one connection gets today: its own chat platform and Socket Mode client in the leader half, its verification of its Bindings, its `connection` label on the metrics, and its own event bounds (the adapter's per-channel and total backlog are per connection). **Stored state.** Sessions, interactions, the reply queue, trigger runs and feedback already key on `connection` (`internal/store/*/migrations`); the outbox and the button presses do not, and two apps in one workspace share channel IDs, so a migration gives both a `connection` column. Rows written before it are the own connection's when there is one (D53), and the leader attributes them to it when it starts (again at each start, for rows that an older image wrote after a rollback). Every query that names a conversation by channel and thread names its connection too, the session retention's purge of the outbox included. (The first text of this entry said no migration was needed, which the review of the code found wrong.) Bindings name a team connection by `connectionRef`; one from another namespace still needs the connection's `allowedNamespaces`; channels stay held per connection. The connection's credentials Secret is in the team's namespace, and the team grants it to the broker's ServiceAccount with a `resourceNames` Role, as it grants its Binding tokens today. **Failure isolation.** A team connection never stops the broker or another connection. Today a credential rejection ends the process (`ErrChatAuth`, exit `exitChatAuth`); for a team connection it stops that connection only, with a log line, the `agentkourier_chat_connected` gauge at 0 and the status of its Bindings, and the connection starts again when its Secret or spec changes. A team connection that is invalid or whose Secret cannot be read is left out, its Bindings reporting why, and the own connection keeps D50's start-failure rule, while a team connection whose Secret has not synced when a replica takes over is started once it has, and never fails the takeover. The parts of the leader that every connection shares (the outbox, the renderer, the session manager, the interactions and the sweeps) hold nothing that one connection's failure can hold for the others: the outbox delivers each connection's rows on its own, a stopped connection's rows wait unposted (until the outbox's retention abandons them), its turns are not resumed until it runs, and a token that any call of a team connection finds rejected, not only the outbox's, stops that connection. The cap on button presses waiting to be handled is per connection. A team connection that is deleted stops at the read that settles the deletion, as any object does (D50 (1)), and has no hold, which stays the own connection's alone (owner, 2026-11-07): a team stops the platform's broker using its app by deleting its connection, and the platform stops it at once by taking the namespace off the list. **Status of a connection no longer served.** A connection that exists and that no broker serves would leave its Bindings with the last status a broker wrote, `Ready=True` perhaps. So a broker that stops serving a connection that still exists (its namespace taken off the list, or left out by the bound) writes `Accepted=False` with the reason `ConnectionNotServed` on its Bindings, once, and does not put it back, as for `ConnectionNotFound`, so that a broker that serves the connection has the last word. Since the admission list is read at start, taking a namespace off it is a restart, so the broker records the connections it serves in its store (a table of the same migration), and its leader compares that record with what it serves when it starts and whenever the set changes (owner, 2026-11-07). Their sessions are kept, as an unserved Binding's are. **Across connections.** A press is taken only on the connection of the interaction its button belongs to. Two ChatConnections of one Slack app (the app ID that `bots.info` gives for the bot `auth.test` names, so one app installed in two workspaces counts once) are not both served: the older is, since Slack gives each event of an app to one of its Socket Mode connections and two intakes of one app would each miss events (measured in one workspace on 2026-11-03; across the workspaces of one app, unverified upstream). A message posted by the bot of another connection the broker serves starts nothing unless a Binding's trigger names that bot, so two of its apps in one channel cannot answer each other in a loop. The own connection's tokens still apply at a restart (D50 (6)); only team connections start again on a change. **Rejected.** A broker per team as the way to own a chat app: the team then runs a store, leader election and a ClusterRole that a namespace admin cannot create, its broker's CR access is cluster-wide (the CR source watches `metav1.NamespaceAll`), and its CRD schema is pinned to whichever release installed the CRDs. The tokens argument against one broker holding every team's app does not hold: the broker already reads every team's Binding tokens. **Unverified.** Slack's limits on Socket Mode connections and API calls per app and per workspace across many apps in one process, whether Slack spreads one app's events across its sockets, and what an app receives of another app's posts in a channel (upstream); memory and goroutines per served connection, which set the bound |
| D53 | Optional own connection | Decided 2026-11-09 (owner), for 0.3.0. Amends D50 (6) and D52. On the custom-resource route a broker may have no ChatConnection of its own: with `AGENTKOURIER_CHAT_CONNECTION` unset (the chart's `config.chatConnection` empty) it serves the ChatConnections of the namespaces in `AGENTKOURIER_CONNECTION_NAMESPACES`, each as D52 serves a team connection; with it set nothing changes. Neither set is a start failure (exit 2): the list is read at start, so such a broker could serve nothing. **Amended by D54:** neither set (and no selector) now serves every namespace, and the chart renders that when `config.chatConnections` has no entry. The file route keeps its one connection and still refuses both variables. **Failure.** Without an own connection no chat failure ends the process and readiness is unchanged: with every token rejected the broker stays up and Ready, each connection's `agentkourier_chat_connected` is 0 and its Bindings say `ChatCredentialsRejected`, and the docs give an alert rule on the metric. Readiness never depended on a connection, so a standby, which holds none, needs no rule of its own. **Rows with no connection** (written before D52's migration, or by an older image after a rollback) are the own connection's when there is one; without one the leader refuses to start while any exist (exit 2), and says to set the own connection once so they get an owner and then unset it. A broker that never had an own connection has none. **Hold.** None without an own connection: its connections are team connections, which D52 leaves unheld, and the rollback the hold exists for (custom resources to a ConfigMap, D50 (6)) is not a move such a broker can make in place. **Order.** The own connection, if there is one, takes the first of the 16 places and claims its Slack app first; otherwise all 16 places and every claim go by age (`creationTimestamp`, then namespace and name). **Served set.** A connection this broker served and no longer does, while it exists, is told `ConnectionNotServed` as D52 says, a former own connection included, unless its namespace is admitted, when it is served as a team connection. **Chart.** An empty `config.chatConnection` with a non-empty `config.connectionNamespaces` renders no variable, and the chart refuses a rendered ChatConnection outside the admitted namespaces; with both empty, the one rendered ChatConnection is the own one, as before. **Rejected.** Readiness tied to a connected chat connection (a standby holds none); an exit when no connection is up (a restart mends no rejected token, and hides which team's is at fault); dropping the rows with no connection (settled ones would never be purged, since the session retention names the connection); a variable that names a default connection for them; an explicit chart switch for "no own connection" (the empty value says it). |
| D54 | Namespace admission by selector, and all by default | Decided 2026-11-14 (owner), for 0.4.0 (issue 260). Amends D52 (the list is no longer the only admission) and D53 (neither set is no longer a start failure). **Selector.** Beside `AGENTKOURIER_CONNECTION_NAMESPACES`, `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR` holds a `metav1.LabelSelector` as JSON (the chart's `config.connectionNamespaceSelector`, rendered with `toJson`). JSON because `{}`, which selects every namespace, must differ from unset, and an empty variable reads as unset. It is decoded strictly (an unknown field is refused) and validated as Kubernetes validates a selector; an error says what is wrong and never shows the value. A namespace is admitted when it is on the list or its labels match the selector. The list stays read at start; the selector is read live, from an informer on `namespaces` (list and watch, never get, in the ClusterRole only when a selector is set). A namespace that gains a matching label is admitted at the next read, and one that loses it stops being admitted: its connections are told `ConnectionNotServed` as D52 says (`stopped`), with no restart. The admitted set is part of the source's fingerprint, so a label change reloads at the next poll, and part of each read's listing, so the read and its fingerprint agree. A namespace cache that cannot reach the API server keeps its last state, as the three kinds' caches do: an outage is not every label removed. **All.** With no own connection, an empty list and no selector, the broker serves the ChatConnections of every namespace; an explicit `{}` means all too, with or without an own connection. Nothing that worked before changes meaning: that combination was a start failure. With an own connection and nothing else, the broker serves its own alone, as before. The cap of 16 then applies across the cluster, by the order of D53, and a connection past it is told so in its Bindings' status. **Several brokers.** "All" is a single-broker setting, documented and not enforced: a second broker in the cluster, even one with only an own connection, has its connection served by the "all" broker too, two Socket Mode connections of one app splitting its events. The status put-back detection (`agentkourier_binding_status_writes_total{result="put_back"}` and its log line) already shows two brokers serving one Binding, and the troubleshooting page names "all" as a cause. **Consent.** Under "all" the gate on attaching a Slack app is the right to create a ChatConnection, which the chart aggregates to no `admin` or `edit` role, and the team's own Role granting its Secret to the broker; the security page says so. **Chart.** With no own connection, no list and no selector: no `config.chatConnections` entry renders "all"; exactly one is the own connection, as before (owner, 2026-11-14), and the docs warn that adding a sole entry to an "all" install makes it "own alone"; two or more are refused, as before. The sole entry is read as the own connection only when the list and the selector are both unset. A rendered team ChatConnection is checked against the list only when no selector is set and the install is not "all", since labels are unknown at render. `agent-kourier init` writes a values file of comments only. **Rejected.** A regex on namespace names (an unanchored pattern matches more than meant, a name is no one's consent, and it is awkward in a comma-separated variable); `*` in the list; requiring an explicit `{}` for all (it keeps a line in the quick install that does nothing on a one-broker cluster); an opt-out namespace label to fence a second broker (cost without a user who asked); the kubectl selector string in the variable (it cannot say "everything" in a non-empty value). |
| D55 | The webhook platform | Decided 2026-11-17 and 2026-11-18 (owner). Amends D39 and D42. A ChatConnection with `spec.platform: webhook` takes signed JSON webhooks of one service (GitHub, Jira Cloud, Bitbucket Cloud, Linear: a recipe each) on the broker's chat listener and turns them into agent sessions. The agent posts on the service with its own tools; Agent Kourier posts nothing there (`chat.output: none`, 8.2). **API (D42).** `spec.webhook` holds `identity` (the agent's own account on the service), `verify` (`scheme: hmac-sha256` over the raw body, with an optional `prefix` and an optional body `timestamp` within a window of at most 10 minutes, or `scheme: token`, a header that must hold the prefix and then the Secret's `token`; a signature is in hex, after the prefix), `channel` (a first-of list of JSON Pointers, or a fixed `value`), `actor` (a first-of list of pointers, `whenMissing: drop` or `keep`, or `none: true`), `thread` (an `id` field, with an optional prefix, and `whenMissing: drop` or `keep`), `fields` (at most 32, each from a first-of list of pointers or a header, `kind: id` or `text`) and `delivery` (the header that names a delivery, read for the logs alone). A header that carries a credential (`verify.header`, `Authorization`, `Proxy-Authorization`, `Cookie`) is never a field or the delivery header. The language is JSON Pointer and a first-of list, nothing more: client-go JSONPath parses the whole body and CRD CEL cannot check it, CEL is a new dependency, and JSONata is rejected. No new kind holds a mapping: the recipes give the reuse. **Steps.** Before the connection sees a request, the chat listener answers 413 to a body over its cap, and the connection answers 400 (malformed, `unreadable`) to a body it cannot read. Then a request goes through these, in order, and no step runs after one that ends it: (1) verify the raw bytes, and then the body timestamp if the connection has one (401, unverified: `unsigned`, `bad_signature` or `stale`); (2) parse, in one pass that collects only the named pointers, with a depth cap and a duplicate key on the way to a wanted value refused (400, malformed: `schema`, `depth` or `duplicate_key`); (3) the channel, the first of its pointers that resolves or the fixed value, which must have the channel shape (200, unmapped `no_channel` when it does not); (4) the actor, for the self-drop below (200: outcome `self` when an actor value is `identity`, ignored `no_actor` when none resolves and `whenMissing` is `drop`); (5) the fields, then the thread from its field (200, unmapped: `bad_id` when the thread's field has no value that passes the id check, or the thread, with its prefix, holds `:`, which chat message IDs join with; `no_thread` when it does not resolve or is empty and the thread's `whenMissing` is `drop`, the default; with `keep` the event goes on as a thread of its own); (6) the Sink, after the connection's events before it (200, accepted, once it has taken the event; 503 with a `Retry-After` when it has not: `not_running`, `withheld`, `timeout`, or `cancelled` when the sender hung up). Every outcome after parsing answers 200 except that 503, since a service such as Linear counts any other answer as a failure (the spike's reading of Linear's docs, not measured here). **Self-drop.** The agent posts with the service account `identity` names, and the service sends a webhook for that post too; so before the Sink an event whose actor equals `identity` (ASCII case-insensitive, no other folding) is dropped, and one with no actor value is dropped (`whenMissing: drop`, the default) or kept (`keep`). `actor: {none: true}` turns the self-drop off and then takes no `identity`, `from` or `whenMissing`; otherwise `identity` and `actor.from` are required. **Invalid id fields.** An `id` field's value must pass the prompt's key set (ASCII letters, digits and `_.-:/`, within a byte cap). The first-of list moves past a value that does not; a field whose every value fails is `Invalid`, not absent. Only an invalid thread field unmaps the event (`bad_id`); an `Invalid` field named in a trigger's `match` or `exclude` makes that trigger miss (it fails closed), and one the prompt template reads refuses the start. A text field reaches the agent only in the untrusted block, so a template reads `.Channel` and id fields alone: `Validate` refuses one that reads `.Key`, `.State`, `.Link` or `.Source`, which an event does not have, and resolution one that reads a text field or a name the connection lacks. **A limited event.** An event that a trigger's limits stop is answered 200 and logged at WARN with the delivery ID, the Binding, the trigger, the limit and the thread; the body is not remembered, so a redelivery is decided again, and the docs say the event is lost. So is an event whose thread's session withholds its replacement (8.2, "Webhook events"): it is not_started, and not remembered. No digest line is posted, since the platform has no replies. **Amended 2026-11-19 (owner): an unmatched event is not remembered.** An event that no `webhookEvent` trigger of its channel's Binding matches is not remembered either, as a limited one is not, so its redelivery after a fix of the trigger, from the service's log or by hand, is decided again and is counted unmatched again while no trigger matches it. A channel of a connection belongs to one Binding at most, so an event its Binding's triggers did not match was taken by no Binding. An event whose start was made, or refused, stays remembered, and its redelivery is a `dedup`. A bot's message that no trigger matched, on Slack or Microsoft Teams, stays remembered. **Amended 2026-12-17 (owner): an event without its thread.** `thread.whenMissing` takes `drop` (the default, the behaviour before) or `keep`, the type and words of the actor's: with `keep`, an event whose thread field does not resolve or is empty is a thread of its own, as when the connection names no thread (the session key is the channel and the body's SHA-256), and goes on to the triggers; a thread field with no value that passes the id check, or a thread that holds `:`, is still `bad_id`. The broker, `try` and the page decode alike (one decode). The four webhook recipes set it, so an event of a kind a recipe does not cover (a GitHub release, a ping that carries the repository) reaches the triggers, where no trigger matching it is the outcome until one is written; a trigger with no `match` then takes every such kind, which the catch-all warning names (D59), and the triggers' limits bound the sessions they start. Additive under D42: an optional field whose zero value is the behaviour before. Rejected: a first-of list of thread fields, or one per kind of event (the person must still find a pointer for each kind, and the language stays one first-of list); a page-only offer to add a pointer to the thread's field (a release's tag would land in a pull request's `number` behind its prefix). **Alertmanager** is not a supported source (D39): alerts enter only through `chat.triggers`. **Rejected.** Profiles of a `web` platform (one platform and profile field for `kourier-v1` and webhooks, which differ in kind: withdrawn 2026-11-17, D42); a kind of its own for a mapping; fixed caps in place of required trigger limits. |
| D56 | The root of a thread a person's mention opens | Decided 2026-11-18 (owner, "Root only, any mode"). The first turn of a session that a person's mention opened inside an existing thread carries the message that opened the thread, whoever wrote it, a person or another app, on a platform that declares it (`chat.Caps.RootContext`, which the broker gives the session with each Binding's backend from the platform of its connection): Microsoft Teams, where an alert is a card that another app (Workflows) posts and that Teams never sends the bot, so no trigger takes it and the person's mention is the first turn that can show it to the agent. The first turn is the session's turn with no row before it in the reply queue, a person's, whose message is not the thread's root, not a bot's mention (D49). It carries the root alone, in an untrusted block of its own (R2), whatever `chat.threadReplies` says: no reply of the thread, a person's or another app's, goes with it, and a later person's turn reads at most what came after the turn before it, so no later person's turn carries the root again (a bot's mention reads back to the last turn that carried the thread, or the thread's start, and may carry it, D49). The root is left out if it is Agent Kourier's own, a message the adapter would drop, blank once its invisible characters are deleted, or a turn already. Where the platform does not declare it (Slack, whose alerts reach `botMessage` triggers, which start their session with the alert itself), the turn goes with the person's message alone, as before: the session does not ask for the root, so the platform is not read and the turn is not counted, and a turn reads from the store only what it read before. On Teams the root is read alone, in one call to Microsoft Graph (`chat.RootReader`), whatever the thread's length. Whether a turn takes the root is decided at its first send and kept for its resends, and the window is read from stored rows, which a restart reads again. Rejected: including other apps' replies as well (they stay out, D36), and keying the rule on the platform's name in the broker. |
| D57 | Add-ons may own a namespaced resource | Decided 2026-11-29, amended 2026-12-08 (owner). An add-on's contract with the broker stays A2A alone: the broker reads nothing an add-on defines. An add-on may watch one kind of its own, in its own API group (the CMA add-on's `ClaudeManagedAgent`, `cma.agentkourier.dev/v1alpha1`), with `list` and `watch` on that kind in every namespace, `patch` on its status subresource and `get` on its CRD by name, and never a Secret. **An external provider's kinds (amended 2026-12-08).** An add-on may also read, and never write, the kinds of one named external provider that its resource references, with `list` and `watch` on them in every namespace and `get` on their CRDs by name: for the CMA add-on, the `Agent` and `Environment` of Crossplane's provider-claude-managed-agents (`managedagents.anthropic.m.agentkourier.dev/v1alpha1`), of which it goes by the external name and the `Ready` condition alone. The provider stays optional: a kind that is absent, denied or not served stops nothing but the references to it, and is looked for again every minute. Its types live in the add-on's module, not `api/v1alpha1`, which is the broker's contract. It follows D50 for the rest: Go `Default`/`Validate` are the authority and CEL copies the single-object rules, the CRD is generated and shipped by the chart (kept on uninstall, skipped when `crds.install` is explicitly `false`), each object is refused on its own, and every replica runs a client-go informer while only the leader writes status, by server-side apply under one field manager, with section 7's conditions (`Accepted`, `Ready`, `observedGeneration`, messages that name fields and never values, cut to 1024 bytes). The add-on's ServiceAccount token is mounted only when it watches its kind. The AX add-on owns none and never calls the Kubernetes API. Alternative rejected: the broker watches the resource and pushes it to the add-on, which is a broker change, ties the broker to one vendor's add-on and needs a new channel to it. |
| D58 | One CMA add-on serves many agents | Decided 2026-11-29, revised 2026-11-30 twice, 2026-12-05, 2026-12-08 and 2026-12-13 (owner), and 2026-12-12 during the build. A team declares a CMA agent as a `ClaudeManagedAgent` in its own namespace, naming an agent made in the workspace (`agentId`), defining one (`agent`) or referencing one that Crossplane declares (`agentRef`, exactly one of the three), with `environmentId` or `environmentRef` (exactly one of the two), up to 16 `vaultIds`, 1 to 4 `callerTokenDigests`, each `sha256:` and 64 lower-case hex digits. **Serving.** An accepted object is served at `/a2a/agents/<ns>/<name>` with its own card, named `<ns>/<name>`, and its URL (`PUBLIC_URL`'s base plus that path) is written to `status.url`; a Binding reaches it through an `a2a` AgentBackend with that URL and sends a token through `identity.tokenSecretRef` (D34), so the broker does not change. **Callers.** A request to an agent's path is accepted only if the SHA-256 of its token is one of the object's digests; the add-on reads no Secret. **Consent.** Any namespace may create one (D54's all-by-default for creation), and the add-on serves it only when the operator's allowlist (a file from the chart's values, re-read every 5 s, no wildcards) lets that namespace name each of its IDs (D52's platform consent); a namespace may define agents only when its entry carries `agentDefinitions`, a right that is not an ID, bounded by exact model IDs (1 to 64) and exact MCP server host names (up to 64), still with no wildcards, and a defined agent needs no `agentIds`; a namespace may use `agentRef` only when its entry carries `agentReferences` (bounds of the same shape), and reference an `Environment` of another namespace only when its entry names that object in `environmentRefs`, and one of its own only when its entry sets `ownEnvironmentRefs: true`, also when `environmentIds` lists the ID, and then only on an ID that the namespace holds; refusals are `InvalidSpec`, `IDNotAllowed`, `IDClaimed`, `ReferenceNotReady` and `AgentLimitReached`, in that order. **Cap.** At most `CMA_MAX_AGENTS` (100, 1 to 500) agents, the legacy agent included and first; places are sticky: an agent served keeps its place, across restarts and takeovers through the `Accepted=True` the leader last wrote, a free place goes to the oldest waiting object, and after the cap is lowered the oldest holders keep theirs. **Partition.** Each object is its own store owner, `claudemanagedagent:<ns>/<name>/<uid>`, carried in its sessions' `a2a_owner` metadata, so a re-created object (new uid) adopts nothing of its predecessor on any path, and add-ons in two clusters on one workspace do not share sessions; the metrics `agent` label and the path stay `<ns>/<name>`. Restore makes one workspace-wide listing and reconciles each owner with its own sessions. **Defined agents.** `spec.agent` mirrors the Agents API's create request in camelCase (name, description, model, system, the built-in toolset, MCP servers by URL); the leader creates the agent once the object is accepted, tags it `kourier_owner=<ns>/<name>/<uid>` and `kourier_install=<the CRD's UID>`, serves the object on it, writes the whole definition again on each generation and every 5 minutes (the resource wins over a console edit; skills, execution identity and multiagent are reset; a set `effort` cannot be cleared), retries a failed write with back-off from 10 s doubling to 5 minutes (a served agent stays on its version, `Synced=False`), and archives an agent of its install once two sweeps at least 60 s apart find its owner gone, no longer defining, or served on another agent; sweeps need a synced cache and a listing, never act on an allowlist or cap refusal, and never touch an agent of another install or an untagged one. A definition change retires no session: a session keeps the version it was created on. A new leader lists the workspace and re-indexes by owner. Status gains `agentId`, `agentVersion` and `Synced`. **References.** `agentRef` names an `Agent` of the provider (D57) in the object's own namespace only, `environmentRef` an `Environment` there, with `ownEnvironmentRefs`, or one that `environmentRefs` names in another namespace; the ID is the object's external name, and status gains `environmentId`. *Claims:* the external name is written by whoever may write the object, so a reference is served only on an ID its namespace holds. The leader gives an ID to the first namespace in which it sees a `Ready` object carry it, and records that in the add-on's store; `Ready` is needed to take an ID and not to be served on one held. Several namespaces that carry an ID none holds, seen `Ready` at one reading, or at the first reading of a process, of a lead, or after the store or the kind could not be read, get it none of them (`IDClaimed`), for as long as more than one carries it. A claim lapses once nothing in its namespace has carried the ID for 24 h, and nothing lapses while the kind cannot be read. The operator comes first: an ID in `agentIds` or `environmentIds` belongs to the entries that list it and is refused to every other namespace, whoever held it, and an `environmentRefs` grant needs no claim; an `environmentRefs` entry that names its own namespace is refused, since that namespace writes the external names there; `ownEnvironmentRefs` decides only whether the namespace may reference its own, and changes no claim. *The workspace check:* before it serves a referenced agent, and every 5 minutes after, the leader reads it in the workspace and refuses it (`IDNotAllowed`) when its model or an MCP server's host is outside `agentReferences`, whatever `agentIds` lists; and, unless `agentIds` lists its ID, when it is multiagent, carries the `kourier_owner` tag of another namespace, or is the legacy agent. An agent gone (two 404s at least 60 s apart) or archived is `ReferenceNotReady`. It bounds nothing else, and an agent named by `agentId` is not read, so a listed ID escapes the bounds that way (R22). *Unreadable is not absent:* a kind, a claim or an agent that can no longer be read counts as it was last read, and an object that only an unread one keeps from being served answers 404 and keeps its sessions, its running turns and its place. *Replacement:* a new external name moves the object to the new ID: a change of agent as below once the namespace holds the ID and the agent is checked; a loss of acceptance that keeps the object's place while the new ID has not been `Ready`; and a loss of acceptance that frees the place when the leader reads the old agent as archived before the object has a new ID. Running turns survive only the first. **Load.** Each agent runs at most `CMA_MAX_RUNNING_TURNS_PER_AGENT` (8, 1 to 100) turns at once, past which a message gets -32004. **Turn limits.** `spec.turnLimits` may bound each turn: `maxListCost` (US dollars of list cost, a decimal string, 0.01 to 1000, at most two decimals) and `timeout` (1m to 24h), each optional. A new session is created with a CMA budget of `maxListCost`, and before each later turn, an approval's answer included, the add-on sets the budget to the consumed list cost plus `maxListCost` (the budget plus it while CMA reports none), on any refusal (a 400; the add-on does not read the reason from the error) reads the session again, runs the turn uncapped as below when the session has no budget any more, and otherwise tries once more from the larger of the budget and the consumed cost that read reports, plus `maxListCost`, and fails the turn before sending it when the budget cannot be read or set or is refused twice (except that an approval's answer whose budget cannot be read or set is refused with an error, leaving the task paused to be answered again); a session that reaches its budget fails the turn with `code: budget` (outcome `budget_reached`). CMA takes a budget only at create, so a session created before the limit, or whose budget was removed, runs uncapped, with a WARN and `agentkourier_cma_uncapped_turns_total{agent}`, and once known to have no budget is not read again; with `maxListCost` removed, a budgeted session's budget is removed before its next turn. `timeout` runs from when a turn's message is sent, is reset by no event, and on expiry interrupts the session and fails the turn with `code: timeout` and `limit: timeout` (outcome `time_limit_reached`; a `TOOL_RESULT_TIMEOUT` stall has `code: timeout` alone and stays `timeout`, and both show the broker's timeout notice); the session stays. The first message to reach a session the add-on created for an agent with turn limits ends with one line naming them, and `TOOL_RESULT_TIMEOUT` with them, and asking the agent to reply with what it found and what is left before a limit is reached; it is user text, the session's later turns do not repeat it, and an agent with no turn limits gets none. **Changes.** A change of digests applies to the next request, of vaults to sessions created afterwards, of turn limits to each context's next turn in the session it has; a change of the agent or environment the object is served on, by an ID, by a reference, or between `agentId`, `agent` and `agentRef`, archives the agent's sessions after their running turns, and the next turn runs in a new session under the same context ID with no notice; a deletion or loss of acceptance stops the path at once, fails the running turns with fixed text and archives the sessions; an object accepted again with the same uid within a lead is purged first. Paused tasks of an archived session are forgotten. No change cuts another agent's turns. **Legacy.** `CMA_AGENT_ID`/`CMA_ENVIRONMENT_ID` (owner `agent-kourier`, path `/a2a`, `AUTH_TOKEN_FILE`) keep working, deprecated, removed no earlier than two minor releases after the release that ships the resource; with no legacy agent, `AUTH_TOKEN_FILE` is refused and `/a2a` answers 404. One add-on with managed agents per cluster. Builds on D3, D34, D42 (metrics are additive families with an `agent` label), D46/D47, D50, D52, D57. Appendix B, "One CMA add-on, many agents", "The CMA agent defined in its resource" and "Agents that Crossplane declares". |
| D59 | Try a sample offline | Decided 2026-11-27, 2026-12-01, 2026-12-02 and 2026-12-03 (owner). `agent-kourier try` runs one input against one Binding of a config of local files and says what the broker would do with it, step by step through the code the broker runs: the config is loaded and resolved as on the files route (`config.LoadFiles`, `config.ResolvePartial`), so a Binding the broker refuses is refused with the broker's reason; a webhook body goes through its connection's decode without the signature (`DecodeOffline`: the platform's steps 2 to 5, documented as offline only, and a lint rule keeps every caller but `try` and tests off it), a Slack message through the adapter's own conversion (a message case, in the shape of one case of a recipe's `evals/triggers.yaml`, or one message as `conversations.history` returns it); the triggers through the intake's own matcher (`trigger.Replay`); and the first turn through the trigger start's own render. The pieces that were unexported are moved or exported, never copied. **Inputs.** `--input` (a message case), `--body` (a raw body, with `--header` for a webhook's headers; `Authorization`, `Proxy-Authorization` and `Cookie` are refused, and the signature header is ignored), or `--sample` (built-in samples embedded in the binary, `internal/samples`, one source that the recipe tests also run). A person's message, a mention and a Teams message are not inputs. **Effects.** It reads local files only: no cluster client, no store, no leader. It posts nothing, starts no session, and sends no request unless `--agent` is given; then it fetches the agent card with the Binding's own credentials, as `BackendReachable` does (same bound, reasons and messages, less the pointer to the operator's log, since the report prints the cause), reading Secrets from files under `--secrets` with the dry run's file rules (a missing `--secrets` names each file to create), and `--agent-url` may name only a loopback host. It never sends the agent a turn, and the report says so. `--print-sample`'s `run it with:` line names `--config`, so it runs once its placeholders are filled in. **Output.** Text, or one JSON report, schema `try/v1`, in which a section that does not apply is `null`, never left out; a field may be added, and a renamed or removed one is `try/v2`. One top-level `outcome`, a word and the trigger that took the input, says what the input came to, for every input: `matched` only when a turn would start, `closed`, `refused`, the triggers' `unmatched`, `excluded`, `other_bot` or `ignored`, the connection's `ignored`, `self`, `unmapped` or `malformed`, or `other_channel`; the triggers' verdict carries no word of its own. **Warnings.** (owner, 2026-12-16) A config that loads may hold what the broker accepts as written and that is not finished: a string value that holds `REPLACE` in upper case, anywhere in it, as the placeholders of the recipes and of `agent-kourier ui`'s starting texts do (2026-12-17: one token, so that the recipes' channels `CREPLACE…` and `19:REPLACE-…@thread.tacv2` count beside `B0REPLACEME` and `REPLACE-ME`; it was `REPLACE-ME` or `REPLACEME`; example values with no `REPLACE`, such as the webhook recipes' `acme/widgets` and the Teams recipe's GUIDs, are not placeholders), and a `webhookEvent` trigger with no `match`, which matches every event on its Binding's channel. The engine finds them in the loaded objects (`tryout.Inspect` and `tryout.Run`, so `try` and the page say the same), each with the part, file, document and path a problem has, and in the field a problem gives the broker's reason in, which of the two it is, `placeholder` or `catchAll` (2026-12-16), so that a reader, the page included, can count them without reading their words; `try/v1` carries them in a top-level `warnings` field (`[]` for none, and on a report of problems, which outrank them), and the text lists them after the rest. They never change the exit code, so a recipe copied as it is checks as it did. **A drop's field and a kept thread.** (owner, 2026-12-17) `try/v1` gains `decode.droppedFrom`: for `no_thread` and `bad_id`, where the thread's field reads its value, its JSON Pointers in order or `header` and the header's name, and `null` for any other outcome; and `verdict.thread.missing`: the event has no value in the connection's thread field and the connection keeps it as a thread of its own (`thread.whenMissing: keep`, D55), whose `value` is then the event's own ID. Both are added fields, so `try/v1` stands, and a reader, the page included, can say what dropped an event from the engine's report (D61). **A close** (a message whose fields satisfy its trigger's `thread.closeWhen`, by the intake's own rule, `trigger.Match.Closes`) is taken by its trigger, comes to `closed` and starts no turn: the report has no first turn, and says both cases, since whether the key's thread is open is not evaluated: the broker posts the resolved note in it and closes it if it is open and started, and otherwise posts nothing. **Expect.** A case or a sample may carry one and `--expect` replaces it; the report says which. It is compared with the `outcome`: its word, the trigger where it names one (only `matched`, `closed` (messages only) and `refused` may), and a case's or a sample's the fields. **Exit codes.** (owner, 2026-12-02) With an expect: `0` when it holds and the agent check, if asked, is `OK`, `5` when it does not hold, `6` when it holds and the agent check is not `OK`. Without one: `0` when a turn would start and the agent check, if asked, is `OK`, `5` when no turn would start, which wins over `6`, a turn whose agent check is not `OK`. `2` and `4` as the broker's. **Kept example events.** (owner, 2026-12-16) A set may keep example events of its own, each with the expect it should hold to, in `examples/` inside its directory, which the broker's load never reads (it reads only the files directly in the directory). They have the built-in samples' format, read by the same loader with a kept option: `examples/index.yaml`, and `examples/cases/<name>.json` for a webhook body or `.yaml` for a message case, `<name>` being `<binding>/<event>`. A kept entry names no recipe, builder or summary (`try` makes the summary from the event and the expect), carries no credential header, and has a one-line description of 1 to 120 bytes; a set keeps at most 64, each held to an input's bounds. `try --config <dir> --examples` runs each against its own Binding and compares its expect, whose `from` in `try/v1` is `example`; `try/v1` is otherwise unchanged. The text is one line for each event (held, missed and how, or not run and why) and a count; `--json` prints one `try-examples/v1` object, a `try/v1` report for each event (a field may be added; a renamed or removed one is `try-examples/v2`). It reads only the index and the files it names, regular files reached through no symbolic link, each bounded. Exit `0` when every expect holds or the set loads and keeps none, `5` when one does not, `2` when the set or its kept events do not read or load, or an event cannot be run on the set (its Binding is not there, or the broker refuses it), and `4` for anything else. **D55 is unchanged:** in the broker no step runs after one that ends a request; `try` runs steps 2 to 5 without step 1, offline, on a file, and nothing in the broker calls that decode. Not checked: the signature and its window, cooldowns, rate limits, daily caps, session state, whether a key's thread is open, and the broker's network path to the agent. Alternatives rejected: a `dry-run` flag (the dry run's contract is a channel's history read with a bot token, and it has no webhook input); copies of the broker's steps in the command (they would drift); a YAML case for a webhook input (the raw body with its headers is what the service sends); any host for `--agent-url` (a typo would send a real credential elsewhere). |
| D60 | Report each webhook turn's ending to Slack | Decided 2026-12-09 (owner). A Binding with `output: none` (so one whose triggers are all `webhookEvent`) may set `chat.report: {connectionRef, channel}`, a channel ID (Slack's shape, `C…` or `G…`, at most 32 bytes) of a Slack ChatConnection. When a turn of the Binding ends, the broker posts one top-level message in that channel: a header of the Binding, the thread and the turn's outcome; the agent's final text, joined and cleaned as a reply's is, cut at a line past 3000 UTF-16 units with `…` on a line of its own; and, for a turn that did not complete or completed with no text, the sentence the broker writes in a thread for that ending with its detail (a failed task's never carries the agent's status message, 8.4). Nothing else of the turn is posted. The post goes through the outbox under the source `turn-report/<turn ID>`, so it is durable, posted once per turn, and survives a restart and a change of leader; its text is escaped, so no mention or broadcast resolves. Refused, so that the Binding is not served and its deliveries stop: `report` with `output` other than `none` (at load and by the API server); a connection that is not there, or that the broker does not read because its namespace is not admitted or the cap of D52 left it out (`ConnectionNotFound`, as for `chat.connectionRef`), that does not admit the Binding's namespace (`NamespaceNotAllowed`), or that is not a Slack one (`UnsupportedOnPlatform`). Two faults of a report leave the Binding served, with its deliveries running, and show in its status (`Accepted` is `False`; the probes' conditions stay). While a Binding of another namespace holds the channel on that connection, whichever is the older, it says `ChannelConflict`, which names the holder to no other namespace, and the turns that end are not reported, then or later, unless a turn is tried again because its ending could not be recorded, and ends once the channel is free: a report may not post in another team's channel, and a team that takes the channel may stop the reports and not the deliveries. A report holds no channel, and one with no holder, or a holder of the same namespace, takes the reports of any number of Bindings. A Slack connection that the broker reads and does not run (a second connection of an app) says `ConnectionNotServed`, and the reports wait in the outbox as a down connection's do. The files route serves one ChatConnection, so a Binding there cannot report. D55 holds: the broker still posts nothing on the service. Alternatives rejected: a Slack tool in each agent (every agent needs one, and an agent that died cannot post its own death); an alert on `agentkourier_turn_outcomes_total` (generic text, no final text, and a second path). Appendix B, "Turn-ending reports for webhook Bindings". |
| D61 | A local authoring page | Decided 2026-12-13, amended 2026-12-14, 2026-12-16, 2026-12-17 and 2026-12-18 (owner). `agent-kourier ui`, experimental, serves one page from the binary on `127.0.0.1` only (IPv4; no flag changes the address) for writing the Binding, AgentBackend and ChatConnection files of one directory (`--config`, read as `try` reads it; one that does not exist is an empty set that a save creates). It holds the set in memory and checks it after each change with the engine of `try` (D59: `tryout.Inspect`, `tryout.Run`, `tryout.CheckAgent`): the server and the page decide no problem, verdict, field value or prompt, and for every built-in sample and its recipe the report the page gets equals `try --json`'s. Each problem is placed at the line of its path in the file. It starts from the recipes embedded in the binary (`examples/recipes` as a Go package, held equal to the directories by a test) or from nothing; edits any object as YAML, and a Binding, and a webhook ChatConnection's fields and thread (2026-12-17: the thread's field, one of the connection's `id` fields or none, its prefix, and what happens to an event without it; a report of an event the connection drops leads with "Dropped by the connection", keeps the engine's outcome and reason, says what dropped it from the report's `droppedOn` and `droppedFrom`, and leads to the thread's setting, or to the channel's line in the YAML view, since the channel has no form), through a form that offers what the broker's own lists allow, whose edits change only the lines they set and are proven by a parse-and-compare check that refuses any other result, triggers moved up or down by such an edit included (2026-12-16: a move swaps the two triggers' lines, is refused in a list written in flow style, and rewrites in the same change the expectations of the Binding's kept example events that name either trigger, which recipes' built-in samples do not follow; 2026-12-17: the copies a recipe keeps of them do), and a trigger added (2026-12-18: the server builds the trigger added for each type the Binding's platform offers, and the page sends the chosen one whole: a `mention` trigger is its type alone, which takes no template and no limits; any other type carries the placeholder prompt `REPLACE-ME: say what the agent should do with this event.` and the limits of the Binding's last trigger that sets `rateLimit` and `maxRunsPerDay`, else those of the webhook Binding's starting text, 10 runs an hour, one at once and 40 a day, and loads, except a `botMessage` trigger, which loads once the person fills its sender ID, which no placeholder can stand for; the add offers no type whose new trigger would duplicate a trigger already there by the API's duplicate rule, as the server finds it, and says which trigger and why); adds a ChatConnection, an AgentBackend or a Binding in a file of its own from a starting text; and tries the built-in samples of the Binding's platform and one event of the person's own, held for the run or until it is kept. It reads the set's kept example events (D59) at start with `try --examples`' reader and its rules, runs them on every change, and keeps an event of the person's own among them, keeps one again, or removes one (2026-12-16): the expectation a kept event is written with is the engine's report of it, read by the server, and the page sends none (2026-12-17: the keep form says what will be kept, in the server's words, and for an event that starts no run says so and its button reads "Keep it as an event that should not start a run"; such a kept event is marked neutral, not green; once kept, the own event is listed only as the kept event; using a recipe copies its built-in samples, each expected for one of its Bindings, into the set's kept example events under the samples' own names, with their bodies, headers and expectations, after any the directory holds, a name already kept not copied, and a recipe whose copies pass the kept events' bounds is refused; a built-in sample whose name one of its Binding's kept events has is not listed on that Binding; in a set with no copies, Keep what it comes to now on a built-in sample expected for a Binding of the set keeps it as a kept event, under its name, with what it comes to now); a kept webhook event keeps only the headers its connection reads (the fields' and the delivery's), marked read, and a keep whose event comes to anything else without the others is refused; kept index and case files with YAML anchors or aliases are refused, and every kept change is held to `try --examples`' bounds. Teams, and `mention` and `personMessage` triggers, are checked and not previewed. **To fill** (2026-12-17): a warning of reason `placeholder` (D59) is a value of the person's own left to fill, and the page lists those apart from the other warnings, under "To fill before you deploy", one line each with its object, what the value is in plain words from a table of the page's keyed by the field's path (the path itself for a field it does not know) and the value it holds, which leads to its control or line; the field in the Binding form says "To fill:" and a trigger's heading "to fill". All in a neutral tone: amber is kept for the other warnings, and when nothing fails and no other warning is left the header says "Works with its example events · N values to fill" (or "N values to fill" with no example event), so that a recipe that works reads neither as failing nor as ready. A set no file of which was read from the directory or saved to it, a recipe or an empty start just taken, says "Not saved yet"; one read or saved and since changed says "Changed, not saved". **Save** shows a diff first, writes inside `--config` only, and writes every changed file or none, the set's and those of its kept example events under `examples/` together, with two exceptions: a file that a failed rename leaves replaced or removed and that cannot be put back, such as one in a directory under `examples/` moved, replaced or made a link during the save, keeps the new text, with its old text, if it had one, in the dot copy beside it, or, removed, is in that copy, and the error names it (the command's log line can cut the name off, at its bound on an error's text); the dot files a save wrote in a directory so moved stay where it went; and the process dying or the computer stopping mid-save can leave some files new and others old. It keeps permission bits, and the group when the person is in it (else the file takes a new file's group and loses group access); it never replaces a symbolic link, follows none on any path under `examples/`, and deletes no file but the file of a kept example event removed on the page, under `examples/cases/`, which the diff shows. It writes nothing while a file differs on disk from what was read or last saved, checked before and after the new texts are written beside the files; a file changed after that second check and before the rename onto it is overwritten. **It never** reads a cluster or a chat platform or sends a turn, and shows no Secret's value it read, unless the agent rewrote it (R23). **What protects it** (R23): a 32-byte token per run in the printed address's fragment, never on a command line (the browser is opened through a redirect file only the user can read), required in a header on every API call and compared in constant time; `Host` exactly `127.0.0.1:<port>` or `localhost:<port>`; any other `Origin` refused; JSON bodies only, bounded; a content security policy of the page's own origin with no inline script or style and no framing. **The agent check** (2026-12-14) exists only with both `--secrets` and `--agent-url`, which must be a loopback URL as for `try`; it calls that URL alone, never an AgentBackend's own, because the set is unsaved text that any holder of the run's token can change through the API, so the backend's own URL would let a token holder send any Secret under `--secrets` to any host. An agent at another address is checked with `try --agent`. Of the agent's words the page shows the card's name and what a failure's cause quotes of its answer, both cleared of every value read and redacted by shape; the engine does it, so `try --agent` shows no more. The names the set chose in a cause are redacted by shape only, since clearing them would tell the page whether one is a Secret's value (R23). The page's HTTP API is private to the page in the same binary and has no version. Alternatives rejected: a hosted or in-cluster UI, and reading a cluster from the page (section 4); checks of the page's own (they would drift from the broker); the token in a cookie (a browser sends one on its own); for the agent check, URLs the directory named at start, the page's text with a confirmation (a confirmation does not bind the API), and no check at all. Appendix B, "A local authoring page". |

## 6. Architecture

### 6.1 Components

```
                  ┌──────────────┐      ┌───────────────┐
 Slack ◄─────────►│   Ingress    │─────►│    Router     │  resolves Binding,
  Socket Mode     │  adapters    │      │  + policy     │  matches triggers,
  or Events API   └──────────────┘      └─┬──────────▲──┘  cooldown, rate limit,
                  ┌──────────────┐        │          │     daily cap
                  │ Config loader│────────┼──────────┘
                  │ (files|CRDs) │        │
                  └──────────────┘        │
                                        ┌─▼─────────────┐     A2A 1.0
                  ┌──────────────┐      │ Session mgr   │────────────► Agent backend
                  │    Store     │◄────►│ + A2A client  │◄──stream──── (kagent 1.0, or any
                  │ SQLite / PG  │      │ + dialect     │              A2A agent)
                  └──────────────┘      └──────┬────────┘
                                               ▼
                                        ┌───────────────┐
                                        │   Renderer    │──► Slack (post, edit, buttons)
                                        └───────────────┘
```

Alertmanager is not a component: its alerts arrive as Slack messages and enter through the Slack ingress (8.1).
Only Socket Mode is served today; the Events API over HTTP, which the diagram also shows, arrives with HTTP mode in Phase 4 (D40).

| Component | Responsibility |
|---|---|
| Ingress adapters | Authenticate the inbound request, normalize it to an internal event, persist it, acknowledge fast. Slack requires a response within 3 seconds, so no agent call happens on the request path. For chat messages the persist step is the session manager's `Submit`: a local, idempotent (by messageId) write of the turn, after which the adapter acknowledges; a failed Submit is not acknowledged, so Slack redelivers (WP-29). The Slack adapter hands each event to its sink on a lane of the event's channel (`internal/chat/lanes`, which the Teams adapter shares): the events of one channel are handled one at a time and in the order they arrived, and those of different channels at the same time, so a sink that is slow for one channel holds up that channel's events and not the reading of the connection. A lane holds 16 events (the one being handled and those waiting) and all lanes 256, past which a channel that already has an event held is refused another; a channel with none always gets its first. An event that is refused is not queued but left unacknowledged, so Slack may send it again and it can be lost; it is counted in `agentkourier_slack_events_shed_total`. The Microsoft Teams adapter (`internal/chat/teams`), which the broker runs for a ChatConnection in either mode (`spec.teams.mode`: `http`, on its chat listener, or `socket`, on the outbound sockets the leader opens, section 7), and refuses as a wiring error only when the broker has no chat listener and the connection is in http mode or sets `spec.teams.notificationURL` (`needsChatListener`, `internal/broker/platform.go`), acknowledges first and persists after: Teams gives a message activity about 25 seconds and an invoke about 14, and, measured on a test tenant on 2026-11-18, never sends again an activity answered 200 or one whose request it held until it gave up, and sends one answered 503 at once again once, about 0.6 seconds later (other status codes were not measured). So the adapter answers 200 once the token, tenant and dedup checks pass and the activity is on its channel's lane, and the lane hands it to the session manager after, retrying a `Submit` that fails a bounded number of times, since no redelivery will; an activity it sheds is answered 503 and its dedup key released, so the one redelivery can be taken. |
| Event queue | Durable table in the store, with a worker, for at-least-once processing across restarts. It was built for the webhook; since D39 no ingress adapter writes to it, and a chat message persists through the session manager's `Submit` (above). It is not in the diagram for that reason. |
| Config loader | Validates references and builds the in-memory routing table. Two sources, picked by `AGENTKOURIER_CONFIG_SOURCE` (D50). `files` (the default): reads YAML files and reloads on change, and a problem in the config is a load error (7). `crds`: informers on the three kinds, and the elected leader writes `Binding.status` conditions (D40); a problem with one Binding is a condition on it, and the rest keep serving; a problem with a backend or connection is a condition on each Binding that refers to it. There is no separate controller. The `crds` source is built (CK-8), and so is the leader's writing of the status (CK-9). Both produce the same Go types and run the same `Default`, `Validate` and resolution code. |
| Router | Finds the Binding for a message, then applies the trigger's cooldown, rate limits, and daily cap. In the code the chat intake does this for a trigger (8.2). |
| Session manager | Maps a conversation key to an A2A `contextId`. Owns task lifecycle, stream reconnects, and the reply queue. |
| Dialect | Per-backend differences: URL layout, agent card location, identity header, HITL payload. |
| Renderer | Turns A2A stream events into Slack messages, edits, and interactive blocks. Posts through the outbox (8.6). |
| Store | Sessions, event queue, outbox, dedup keys, pending interactions, feedback, audit log. |

### 6.2 Interfaces

Three Go interfaces carry the extension points. Only one implementation of each ships in v1,
except Store.

An alert source is not an interface. An alert is a bot's message in the Binding's channel, and
a `botMessage` trigger (8.2) turns it into the trigger's view (`.Channel`, `.State`, `.Key`,
`.Fields`, `.Link`, `.Source`), the only thing a prompt template sees. A second source is a
trigger written in full (D41), not code behind an interface.

```go
// chat.Platform is the one seam between Agent Kourier and a chat platform (Slack in v1; package
// internal/chat, the adapter in internal/chat/slack, selected by ChatConnection.spec.platform).
// Run delivers what people write (Inbound) and press (Interaction, already decoded into
// question-indexed answers) to the sink, and nothing else in Agent Kourier names a platform. What
// Agent Kourier says goes out as an Outgoing: a Message (header, body, context, tool line, note,
// mention, buttons), a Prompt (questions, each free text or choices) or an Ending (a
// prompt's replacement). The adapter lays it out and renders it at delivery. The outbox
// stores the same Outgoing, versioned, so a restart needs no knowledge of Block Kit.
type ChatPlatform interface {  // Slack; the Go name is chat.Platform
    Run(ctx context.Context, sink Sink) error // Sink: Message(Inbound), Interaction(Interaction)
    Post(ctx context.Context, t Target, o Outgoing, tag string) (Ref, error)
    Find(ctx context.Context, t Target, tag string, since time.Time) (ref Ref, found bool, err error)
    Update(ctx context.Context, r Ref, o Outgoing) error
    Stream(ctx context.Context, t Target, to, markdown string) (Stream, error) // ErrNoStreams if none
    StreamAt(r Ref) Stream                 // a stream another run started, found again by its Ref
    Ephemeral(ctx context.Context, t Target, user string, m Message) error
    React(ctx context.Context, r Ref, name string) error
    IsMember(ctx context.Context, channel, user string) (bool, error) // fails closed
    IsInAnyGroup(ctx context.Context, groups []string, user string) (bool, error) // fails closed; reads in order, no cache
    IsBot(ctx context.Context, user string) (bool, error)             // fails closed
    ResolveUser(ctx context.Context, id string) (User, error)
    RefAt(channel, thread, id string) Ref  // a Ref from the parts a caller recorded
    Fits(p Prompt) error                   // pure; ErrTooLarge if one message cannot hold it
    Classify(op Op, err error) Verdict     // Transient, Permanent (with a neutral Reason) or FatalAuth
    Capabilities() Caps                    // streams, edits, ephemerals, inline inputs, text limits
}

// Interaction is a pause the agent needs a human to answer. Its kind is ToolApproval
// (one or more tool calls with arguments) or AskUser (questions, each with optional
// choices and multi-select). Either kind may be nested: raised by a sub-agent, in which
// case it also carries the path to that sub-agent (name, task, and context).
type Dialect interface {       // a2a (generic), kagent-v1
    Endpoint(backend *AgentBackend, agent AgentRef) (url string, err error)
    // Sets the Binding identity (bearer token, else X-User-Id, never both) and the
    // backend's static headers; refuses reserved static headers and leaves req unchanged.
    Authenticate(req *http.Request, creds Credentials) error
    Attribute(msg *a2a.Message, actor User)            // who actually typed or clicked
    // Fetches the card through the front door and returns a JSON-RPC client whose
    // credentials are pinned to the front door host; follows no redirects, no proxies.
    Connect(ctx context.Context, backend *AgentBackend, agent AgentRef, creds Credentials) (*a2aclient.Client, error)
    // nil, nil: no structured pause (free text only where the dialect allows it).
    // ErrUnusablePause: paused but unanswerable, so report it and cancel the task.
    ParseInteraction(task a2a.Task) (*Interaction, error)
    BuildResponse(in Interaction, answer Answer) (a2a.Message, error) // errors if incomplete
}

type Store interface { /* sessions, queue, dedup, interactions, audit */ }
```

`Credentials` holds the Binding identity (token or user ID) and the AgentBackend's static
headers with Secret values resolved. It never formats or marshals its values. The caller
applies `Authenticate` last, on a clone of each outgoing request.

A tool call or tool result is not read through the dialect. `dialect.DecodeToolPart` is one decoder that every dialect
shares (D45): a data part is a call or a result when its metadata holds exactly one of `adk_type`, `kagent_type` and
`kagent.dev/a2a/part-type` with the string value `function_call` or `function_response` and its data has a non-empty
`name`; any other part is opaque. The agent client (8.3) applies it to artifacts and to the status messages of an agent
that is working.

**The chat-neutral contract (D35; spec 8.4, R2).** The model carries literal text only: a
header, context line, note, button label, hint, question, choice, answer, tool name or argument
holds characters, never markup, and the one rich field, `Body.Markdown`, is untrusted
CommonMark in which an adapter may allow emphasis, code and lists and must not allow a mention,
broadcast, masked link, image, HTML or date (a bare URL is a link that shows its own address; D48). There is no field for a platform's own markup, so no
caller can bypass an adapter's escaping. Each adapter neutralises markup for its platform,
removes hidden characters, cuts every field at the platform's limit with a marker, keeps
requests inert, and shows a user as a mention only for an ID of its platform's own shape. A
hostile-text corpus runs against every adapter (`chattest.Conformance`) in every place text can
go and by every method that sends; an adapter ships only if it passes. Agent Kourier's own code keeps
what no platform differs on: redaction, truncation policy, and the fixed words of notices. The
trigger table of 8.2 is the neutral `trigger.Intake`, which a platform's `Run` feeds. The broker
builds the adapter named by `ChatConnection.spec.platform`; a platform with no adapter is a
wiring error, and a lint rule denies every package except the adapter, the broker and cmd (tests
aside) the Slack adapter and its client library, so a new package is covered from its first file.

### 6.3 Backends

Agent Kourier speaks A2A 1.0 over JSON-RPC: `SendStreamingMessage`, `GetTask`,
`SubscribeToTask`, `CancelTask`. It also speaks A2A 0.3 JSON-RPC to an agent whose card is a
0.3 card, such as kagent 0.9.x, through the SDK's compatibility transport. A 0.3 transport has
no `tasks/list`, so a lookup of a turn on such an agent cannot be answered. Recovery then
takes the queued turn as not the recorded task's own, so the task is followed first and that
turn is sent after it, and a resend treats the turn as absent: it is sent, behind a recorded
task if one runs. A turn may therefore run twice.

A2A lets an agent answer a send with one `Message` and no task. Agent Kourier takes such a
message as the whole turn when it answers a new turn (not an answer to a question), comes from
the agent (role `agent`) and names no `taskId`: its text parts are the reply and the turn ends
as completed; a message with nothing to read gets the same notice as a task that completed
with no output. The session records the reply's `contextId` (a message with none leaves the
recorded context as it was) and no task, so there is nothing to reconcile, follow, stop or
cancel. Any other `Message` is ignored: one that names a task, one from the user, one after
the agent has named a task, and one in reply to an answer, whose task is known and is read
with `GetTask` as after any unknown outcome; a task that still waits for input reopens the
pause, and since the agent did reply, the thread is told the answer was not taken. A send
lost before its reply arrives cannot be looked up (no task holds its `messageId`), so it is
sent again and may run twice. A crash after the reply arrives and before it is posted loses
it once the turn has left the queue (no task is recorded, so it is neither posted nor sent
again); a crash before the turn leaves the queue sends it again. The same holds for the unary
`SendMessage` that a2a-go v2.6.0 falls back to when a card does not advertise streaming
(source), though the agent pool refuses such an agent. kagent answers every recorded send
with a task (WP-02 fixtures).

| Dialect | Chat and alerts | Approvals | Notes |
|---|---|---|---|
| `a2a` | Yes | Free-text questions from any agent. An `input-required` pause with no recognized extension is shown as text. Replies enqueued after the question pass the same authorization, audit, and deadline checks as Submit before being sent as plain messages. Also what `kagent-v1` reads, from a status message that names `https://kagent.dev/extensions/hitl/v1` in its `extensions` and carries its payload; the card listing the extension is what gets the agent asked for one (D46). | A2A 1.0 and 0.3 agents, with a card at the exact RPC URL plus `/.well-known/agent-card.json`, as AX serves it |
| `kagent-v1` | Yes | Yes: tool approvals, ask-user questions, and nested sub-agent interactions, through extension `https://kagent.dev/extensions/hitl/v1` | `POST /agents/{ns}/{name}`, card at `.well-known/agent-card.json`. Auth by bearer token in OIDC mode, or `X-User-Id` in insecure mode. |

kagent 1.0.0-alpha5 validates HITL responses far less than assumed (WP-02, measured). Too
few answers, or an answer outside the offered choices, is accepted. An empty answer list
or a wrong request id returns JSON-RPC `-32603`, as an SSE event after a `WORKING` update
over HTTP 200, and leaves the task in `WORKING`: still so after 20 s, when a valid answer,
a plain-text message to the task, and a new turn in the context each get `-32004`;
`CancelTask` clears it. An unknown tool-approval id also returns `-32603`, and the task was
still `WORKING` 3 s later. A tool-approval reply with no decisions is treated as plain user
text, and the tool does not run. Not measured: waits beyond 20 s, recovery across a
restart, or any recovery other than `CancelTask`. The `kagent-v1` dialect therefore
validates every answer itself before sending (completeness, choice membership, known
request id), never uses the free-text fallback, and uses `CancelTask` to recover a wedged
task. For both ask-user and tool approval, the structured payload appears only when the
request carries `A2A-Extensions: https://kagent.dev/extensions/hitl/v1`; without it the
pause is still `input-required`, with the question (or ADK's approval hint) as text.
a2a-go v2.6.0's `a2aext.NewActivator` puts that header on the wire only when the agent card
lists the URI under `capabilities.extensions` (Q1, measured with controls). Whether a reply
must also carry the header is not measured. The payload's presence is fixed when the pause
is created, not when it is read: a later `ListTasks` without the header still shows each
pause as its creating request left it (WP-03 fixture oidc-identity/16, measured), and
a2a-go returns stored tasks unfiltered on `GetTask` too (source). So the `kagent-v1`
dialect sends the header on every send, resend and answer, the `a2a` dialect does the same
for an agent whose card lists the URI (D46), and a pause re-read after a restart (WP-33) has
its payload only if the turn that made it carried the header.

**Google AX.** Agent Kourier sends turns over the generic `a2a` dialect. The broker does
not call the AX control plane. The AX add-on uses that API to manage one Task per accepted
turn from an operator-supplied template. The AX runner claims the command and reports its
exit code and bounded output to a separate authenticated HTTPS route. The Gateway injects the
callback credential without placing it in the Task. AX reports sandbox progress. The result
determines the command outcome.

The launcher persists the A2A task, its AX association, and receipt before publishing a result.
The leader fails unfinished turns on restart or takeover and reconciles cleanup. Each Task
maintains its own runner identity. Agent Kourier can also reach an A2A agent deployed separately
in AX, or a kagent agent that delegates work to AX.

**Claude Managed Agents.** Agent Kourier sends turns over the generic `a2a` dialect to the
CMA add-on, which maps each A2A context to one CMA session and each task to one turn, and
lists kagent's HITL extension on its cards, so a tool call whose permission is `ask` is a
structured tool approval (D46, D47). The broker does not call the Anthropic API. One add-on
serves many agents (D58): each `ClaudeManagedAgent` a team declares, at
`/a2a/agents/<ns>/<name>`, behind the token digests the object lists, and the deprecated
single agent at `/a2a`. Each agent is a store owner of its own, so its tasks, contexts and
sessions are its own. The add-on watches its own kind and writes its status (D57), and
never reads a Secret. Beside sessions, its leader creates, updates and archives the agents
that `ClaudeManagedAgent`s define (`spec.agent`), with the same API key, and only those
tagged with its install, the UID of its CRD (D58). A `ClaudeManagedAgent` may instead
reference an `Agent` and an `Environment` that Crossplane's provider-claude-managed-agents
declares: the add-on watches the two kinds and never writes them (D57), serves the object on
their external names when its namespace holds those IDs or the operator grants them, and has
its leader read the agent in the workspace against the operator's bounds, before it is served and every 5 minutes after
(D58). It persists the A2A tasks, the message IDs, each context's session and which namespace
holds each referenced ID, and the leader reconciles them with the workspace's sessions, per
owner, before it serves and fails the turns a restart or takeover cut off.

Structured tool approvals (S11) need kagent's HITL extension: `kagent-v1`, or `a2a`
for an agent whose card lists it (D46). A generic A2A agent without it, on ax or
elsewhere, asks questions as plain text and leaves other pause data opaque. Tool step
cards (S13) are not kagent-only (D45): one decoder, shared by every dialect, reads
Google ADK's and kagent's tool-part markers (6.2), so an ADK agent or kagent 0.9.x on the
`a2a` dialect shows tool steps, and no kagent-0.9 dialect exists. A `working` status update is activity, and its
text the agent's progress line, on every dialect too (D45, layer 1; 8.3). A separate ax dialect is revisited if ax ships durable interactions
(issue #430, an outside proposal with no maintainer response yet) or makes
`pending_approval` functional.

## 7. Resource model

API group `agentkourier.dev/v1alpha1` (placeholder, to be confirmed). All resources are
namespaced. Cross-namespace references are denied unless the target resource lists the
referring namespace in `spec.allowedNamespaces`. These resources are loaded from YAML files,
the default, or are to be served as CRDs generated from the same types (D30, D50), which the broker reads when `AGENTKOURIER_CONFIG_SOURCE` says `crds` (built, CK-8 and CK-10) (9).

An AgentBackend can also limit the agents its Bindings may name. On `kagent-v1`, the optional `spec.agents` has
`sameNamespace` (a Binding may name an agent in its own namespace) and `namespaces` (DNS-1123 labels, at most 256, that any
Binding which may use the backend may name). Left out, a Binding may name an agent in any namespace, as before. Set, a Binding's
`agent.namespace` must be its own namespace, with `sameNamespace`, or listed; any other Binding is rejected with the
resolution reason `AgentNamespaceNotAllowed` at `spec.agent.namespace`, in the same way as `NamespaceNotAllowed` (CRs: not
served and `Accepted=False`; files: resolution fails, so the config fails as a whole; `dry-run` only loads and does not see it). The message names the AgentBackend and the agent namespace and nothing
else of the backend's spec, except that when the backend's newest generation is invalid, or it was deleted and is held, the
CR source adds that the limit is that of the generation being served, with the problems of the invalid generation only for a
Binding in the backend's own namespace. A Binding the backend's `allowedNamespaces` does not admit is told only `NamespaceNotAllowed`. A value that
allows nothing is invalid, and so is the field on an `a2a` backend, where the URL names the agent and `agent.namespace` is never sent.

Ownership split: the platform team owns `AgentBackend` and `ChatConnection`. Application
teams own `Binding`. A team that manages its own chat app owns its `ChatConnection`, which the platform's broker serves once the platform admits the team's namespace (D52).

There is no alert resource and no alert field on a Binding. An alert is a bot's message in
the Binding's channel, and a trigger of the Binding matches it (D39, 8.2). v0.2's
platform-owned `AlertSource` held a webhook token; it was removed in v0.3 (D29), and the
webhook itself was dropped in D39.

```yaml
apiVersion: agentkourier.dev/v1alpha1
kind: AgentBackend
metadata: { name: kagent-pilot, namespace: agent-kourier-system }
spec:
  dialect: kagent-v1                 # a2a | kagent-v1
  url: https://kagent-frontdoor.kagent-pilot     # verifying proxy, never :8083 (D32)
  headers: []                        # static headers, values may come from Secrets;
                                     # identity headers are reserved; see section 7
  allowedNamespaces: ["sre", "payments"]
  agents:                            # optional, kagent-v1 only: the agent namespaces a Binding may name
    sameNamespace: true              # the Binding's own namespace
    namespaces: ["kagent"]           # and these; omitted, any namespace. Must allow one; invalid on a2a
---
apiVersion: agentkourier.dev/v1alpha1
kind: ChatConnection
metadata: { name: slack-main, namespace: agent-kourier-system }
spec:
  platform: slack
  credentialsSecretRef: { name: slack-main }   # keys botToken and appToken
  allowedNamespaces: ["sre", "payments"]
---
apiVersion: agentkourier.dev/v1alpha1
kind: Binding
metadata: { name: sre-alerts, namespace: sre }
spec:
  agent:
    backendRef: { namespace: agent-kourier-system, name: kagent-pilot }
    name: k8s-agent
    namespace: kagent
  identity:                          # every turn in this binding runs as this identity
    userId: agent-kourier-sre-alerts       # insecure mode: sent as X-User-Id
    tokenSecretRef: { name: agent-kourier-sre-alerts-oidc }  # OIDC mode (pilot default, D32)
  chat:
    connectionRef: { namespace: agent-kourier-system, name: slack-main }
    channel: C0123456789             # investigation channel ID, not name (Slack: C…)
    output: live                     # live | final
    progress: steps-and-activity     # steps | steps-and-activity | activity; see 8.3
    threadReplies: all               # all | mention; see 8.2
    mentions:                        # who an agent may notify by writing @name; empty means nobody (D48)
      - { name: payments-owner, user: U0123456789 }
    maxMentionsPerTurn: 2            # default 2, at most 10
    triggers:                        # empty means [{type: mention}]; see 8.2
      - type: mention
      - type: botMessage             # alerts Alertmanager itself posts to this channel
        from: { id: B0123456789 }    # the sender's ID, never its display name (D36); kind defaults to bot (D42)
        # The title keeps out Grafana's "FIRING: <rule>" and anything else not shaped "FIRING (n) - <alertname>"
        # or "RESOLVED - <alertname>", optionally behind a bracketed tag. Alertmanager's default fallback text
        # carries the group's label values. Every match entry must match and no exclude entry may.
        match:
          title: '^(?:\[[^\]]{1,32}\] )?(?:FIRING \(\d+\)|RESOLVED) - '
          fallback: '^\[(?:FIRING(?::\d+)?|RESOLVED)\] '
          # $ anchors the receiver: without it, receiver=slack-critical also matches ...-kind
          link: 'receiver=slack-critical$'
        exclude: { title: '^Prometheus heartbeat$' }
        extract:                     # the named group carries the entry's name
          state: { field: title, regex: '^(?:\[[^\]]{1,32}\] )?(?P<state>FIRING|RESOLVED)' }
          # the group's label values without the count, so repeats of an alert share a thread
          key: { field: fallback, regex: '^\[[A-Z]+(?::\d+)?\] (?P<key>[^(|]*[^(|\s])' }
          alertname: { field: title, regex: '^(?:\[[^\]]{1,32}\] )?(?:FIRING \(\d+\)|RESOLVED) - (?P<alertname>.+)$' }
        thread: { by: key, cooldown: 2h, closeWhen: { state: RESOLVED } }
        limits:                      # required on a botMessage trigger (D41)
          rateLimit: { maxRuns: 5, per: 10m, maxConcurrent: 2 }
          maxRunsPerDay: 20          # 0 would mean no cap
        promptTemplate: |
          An alert is {{ .State }} in channel {{ .Channel }}: {{ .Fields.alertname }}.
          Investigate it with your read-only tools. Report the likely cause, the evidence you
          checked, and the next steps a person should take.
  interactions:
    askUser: true
    toolApprovals: false             # true enables kagent-v1 approval prompts
    # approverGroups: [S0123456789]  # optional Slack user groups for approvals
    timeout: 30m                     # at most 168h (7 days)
  feedback:
    enabled: true
  session:
    threadTTL: 2160h                 # 90 days; at most 8760h (365 days)
```

The three documents above (`AgentBackend` `kagent-pilot`, `ChatConnection` `slack-main`, `Binding`
`sre-alerts`) load as one config with the file loader. The interaction approval fields are part of the
API and are resolved into the intake policy. The remaining fields in this table are designed for later phases and
are refused as unknown fields by the strict decoder:

| Field | Arrives with | What it will do | Today |
|---|---|---|---|
| `Binding.spec.interactions.toolApprovals` | Phase 5 | Allows a tool-approval pause (kagent-v1, or a2a with kagent's HITL extension, D46) to be rendered and decided from Slack (8.4) | Defaults to false: every tool-approval pause is denied through the dialect, with a notice in the thread and an `auto_denied` outcome |
| `Binding.spec.interactions.approverGroups` | Phase 5 | Names the Slack user groups whose members may approve a tool call; omitted or empty means any non-bot member of the Binding's channel (R1). It gates tool approvals only, not ask-user answers, and an approver must also be a channel member and not a bot. A Binding with `toolApprovals: true` and no group loads with a warning | A nonempty list requires `toolApprovals: true`; a configured list is checked at press time and a member outside every group receives `denied_not_approver` |
| `ChatConnection.spec.directMessages.defaultBindingRef` | Phase 4 | Routes a DM to the named Binding, which may be in any namespace and must use the same connection, because the platform team owns connections; DM access is gated on membership in that Binding's channel (8.2, R8) | A DM is not routed: the Slack adapter drops it, and the intake finds a Binding by channel only |
| `ChatConnection.spec.slack.mode` (`socket` or `http`; `spec.mode` until 2026-11-15, D40) and the Secret key `signingSecret` | Phase 4 | HTTP mode, with signing-secret verification (10) | In the types (owner, 2026-11-15). Unset is Socket Mode, whose `credentialsSecretRef` needs `botToken` and `appToken`; `http` needs `botToken` and `signingSecret`. Both modes are served; a connection in HTTP mode needs the broker's chat listener (D40) |
| `Binding.status.conditions` (`Ready`, `BackendReachable`, `ChannelJoined`, `ApproversReadable`, `AcknowledgmentShown`, `Accepted`) | Phase 4, with CR mode (D50) | In CR mode only, the elected leader writes each Binding's state: the probe results `BackendReachable`, `ChannelJoined` and, for a Binding that asks for tool approvals from `approverGroups` (and for no other), `ApproversReadable` (reasons `GroupNotFound`, `MissingScope`, `GroupsUnreadable`, and the chat reasons `ChatCredentialsRejected`, `ChatUnavailable`, `ChatCredentialsChanged` and `ChatCredentialsUnusable`), for a Binding whose acknowledgment names a reaction its platform cannot show
(and for no other) `AcknowledgmentShown`, `False` with `NoReactions` and set with no probe, `Ready`, which is derived from the other conditions and not probed, and `Accepted` (reasons `InvalidSpec`, `BackendNotFound`, `BackendRejected`, `ConnectionNotFound`, `ConnectionRejected`, `NamespaceNotAllowed`, `AgentNamespaceNotAllowed`, `InvalidPlatformID`, `UnsupportedOnPlatform`, `ChannelConflict`), which says whether the broker took the object into routing. A Binding the broker rejects is `Accepted=False`, and its `Ready` is `False` with the reason `Accepted:<Reason>`. Each condition carries `observedGeneration`. A rejected Binding that is still served from its last good generation says which generation it serves. No time of the last probe is written, because a periodic write is watch traffic for every consumer. | With files nothing sets a status, and a problem with the config is a load error (below); with `crds` the leader writes it (built, CK-9). A file that sets `status:` is refused by a rule in the file loader (the type has the field), and stays refused |

Alertmanager needs no route to Agent Kourier: its Slack receiver posts to the Binding's
channel as it does for people today. The trigger above follows the documented example
(`docs/how-to/investigate-alertmanager-alerts.md`; 4h cooldown, 5 starts in 10m, 2 at once, 40 a day,
and an optional receiver match, `match.link`). It keeps the receiver match, overrides the cooldown (2h)
and the daily cap (20), and adds an `exclude` for the heartbeat. It needs the receiver's title in the shape `FIRING (n) - <alertname>` or `RESOLVED - <alertname>`
(optionally behind a bracketed tag), with Alertmanager's default fallback text (8.2).
Alertmanager's default Slack title begins `[FIRING:n]` and does not match, so a receiver that
keeps it needs its title changed, or the trigger's `match` and `extract` entries written for
the title it has. `agent-kourier try` checks one post of either (D59), `agent-kourier ui` runs the same checks in a
local page after each edit of the files (D61), and `agent-kourier dry-run` checks the channel's history.

Rules:

- **Secret keys.** A single-value Secret reference (`identity.tokenSecretRef` and a header's
  `valueSecretRef`) takes an optional `key` that defaults to `token`. `ChatConnection.spec.credentialsSecretRef` names one Secret with
  keys fixed per platform and mode (D42); Slack's are `botToken` and `appToken` in Socket Mode and `botToken` and `signingSecret`
  in HTTP mode. Non-secret settings of a platform go in a `spec.<platform>` block that is added along with the platform (D42);
  Slack's is `spec.slack`, whose `mode` is `socket` or `http` and is Socket Mode when unset (D40). Microsoft Teams' Secret key is
  `clientSecret`, the Microsoft Entra app's client secret, in either mode. A webhook connection's Secret has one key, by
  `spec.webhook.verify.scheme`: `webhookSecret` for `hmac-sha256` and `token` for `token` (D55).
- **Microsoft Teams.** `ChatConnection.spec.platform` takes `teams` (owner, 2026-11-16; scope revised 2026-11-17). Its
  `spec.teams` block is required on a teams connection and refused on any other: `tenantID` and `appID`, each a GUID in lowercase hex,
  are required; `mode` is `http` or `socket` and is `http` when unset, because Microsoft recommends an HTTPS messaging endpoint in
  production and calls Socket mode a public preview (Microsoft's "Connect an agent without the SDK" page, read 2026-11-17): in `http` Teams
  sends activities to `POST /chat/teams/<namespace>/<name>` on the chat listener, and in `socket` the broker opens an outbound WebSocket
  and needs no public endpoint. `notificationURL` is optional in either mode, an `https` URL (Microsoft Graph's subscription resource
  requires https) whose path must be the connection's own route, `/chat/teams/<namespace>/<name>`; set, alerts arrive by Graph
  change notifications (TEAMS-7, below), and unset, the leader polls Graph for them (TEAMS-7P, below). A Binding of a teams connection takes questions, tool approvals, feedback and
  `botMessage` triggers in either mode, and is refused `approverGroups` and `webhookEvent` triggers (`UnsupportedOnPlatform`). The
  chat IDs of a Binding are held, by the schema and `Validate`, to the union of Slack's and Teams' shapes (a channel
  `19:…@thread.tacv2` or `@thread.skype`; a sender, the posting app's Microsoft Entra application ID; a mention's user, the person's
  Microsoft Entra object ID), with the union's caps: 140 bytes for a channel, 36 for a sender and a user, 32 for an approver group,
  which keeps Slack's shape alone; the channel of a Binding whose triggers are all `webhookEvent` takes a webhook channel's instead
  (D55). GUIDs are lowercase hex
  only, since chat IDs are compared byte for byte. Which platform's shape an ID must have is checked where the broker has the
  connection (`InvalidPlatformID`, D42). The broker runs a teams connection in either mode, and posts, replies and edits through the
  Bot Connector with a token that Microsoft Entra issues for `clientSecret`. In `http` mode it needs a chat listener, and the leader
  takes Teams' requests on the connection's route; with no chat listener the broker's own teams connection is a wiring error at start
  and a team's is not started. In `socket` mode (TEAMS-2S, built 2026-11-18) the leader alone opens a socket in each region (`amer`,
  `emea`, `apac`): the region's `/v3/websockets/connect` with the bot's token, Azure SignalR's negotiate and its JSON hub protocol,
  SocketReady within 30 s, each `Activity` envelope handed to the same take as an HTTPS request (no JWT: the socket is the
  authentication) and answered in its reply frame within the envelope's `deadlineMs`, an invoke's body in the frame. A socket is
  replaced a minute before its token expires (600 s measured) by one that names it in `x-ms-socket-replaces-connection-id`, and the
  old is closed once its envelopes are answered. Connects back off 1, 2, 4, 8, then 15 s with jitter; a 429 waits its `Retry-After`;
  a 401 is a rejected credential; a 403 (measured: `apac` on the test tenant) is retried every 5 minutes, and ends the run only when every
  region's last answer is a 403 and none is ready; the run is then retried as any transient failure. A region's socket is closed when the
  run's context ends, so a leader that loses its Lease (the process exits) or stops stops its sockets. What Teams sends while no
  region's socket is ready is lost (measured, 2026-11-18: the newest socket takes all traffic, and nothing is queued for later); each
  such interval is logged (the first, from the run's start, as the time to the first ready socket; each later one with its start and
  end), observed in `agentkourier_teams_socket_gap_seconds`, and given to
  `teams.Config.OnSocketGap`; a connection with no `notificationURL` reads every channel back to the gap's start (TEAMS-7P, below). A change of mode is an edit of the
  ChatConnection: a team's connection is restarted in the new mode, and the broker's own takes it when the broker restarts (as any
  edit of it). A run told to stop closes a socket still in its handshake at once, so a stopped run's socket never becomes ready after
  the next run's and takes its traffic. A failed replacement waits as a connect does after the same failure (a 429's Retry-After, a
  403's slow wait), and a connect that answers no positive `expiresIn` is a failure. An envelope past the 32 being handled is answered
  503 and counted in `agentkourier_teams_activities_shed_total` as `socket_busy`. A question, a tool approval and a message's
  buttons are Adaptive Cards 1.5 whose `Action.Execute` Teams sends as an `adaptiveCard/action` invoke, which Teams does not send
  again (measured on a test tenant, November 2026). Its service holds the invoke's request about 13.9 s, but the client shows an
  answer only up to 12.5–13 s after the invoke reached the server, and past that shows the presser "Something went wrong" (test
  tenant, web client, 2026-11-18). The chat listener gives the Teams route an 8 s handler deadline in place of 3 s
  (`chat.HTTPDeadline`): with its 2 s read and 1 s write, 11 s, a margin for the network; a token still waits for the signing keys at
  most 3 s. The adapter hands the press to the sink in the request, which records it and waits up to 6 s for the press worker to
  decide it (`chat.InlineDecider`: the worker stays the only decider, and publishes each press's outcome to the waits for it; at
  most 16 wait at once, and all are let go, undecided, as the chat listener begins its drain at shutdown), and answers with a
  message response for the presser: what the press came to when it was decided in the wait and the decision has words (recorded,
  already recorded, not a member, not an approver, gone, answered by another, invalid, not recorded); received, when it was not
  decided in the wait or is to be tried again; may not be recorded; or not a press of Agent Kourier's. The roster read that decides
  membership keeps its 10 s bound on the worker's own context, so a slower read is decided after a "received" answer. The card's
  replacement is the outbox's PUT, apart from the answer: the banner attached in either order, and a press whose answer came too
  late for the client was still recorded and decided and its card replaced (test tenant, web client, 2026-11-18). The message response (`application/vnd.microsoft.activity.message`) shows the presser a banner under the card
  and resets its inputs; TextRuns and choice titles show literally (no mention, markdown or link); the input styles, the
  positive and destructive actions and the verb render or arrive as sent; a choice of several arrives comma-joined; the
  ending's PUT replaces the card ("Edited"); the decider's mention notifies the person and shows the entity's text, so the adapter
  writes the decider's name in it, read from the roster of the channel's team, and "someone" when it cannot be read
  (all measured on a test tenant, web client, channel thread, November 2026, except a name in the mention, which was not shown). A PUT that omits `text` keeps the message's old
  text, so every Teams edit sends its text; whether one with no attachments drops a card is not measured. Refusals decided by
  the press worker after the answer reach nobody, as there are no ephemeral messages. The press worker decides a press
  as on Slack: the adapter's IsMember reads the Bot Connector's roster of the channel's conversation (`pagedmembers`, the team's
  members) at each press, uncached, by the presser's Entra object ID; IsBot and ResolveUser read the account from the rosters of the
  teams the bot has heard from (a 28: Teams ID is a bot), kept an hour. The roster's paging, shape and errors are Microsoft's
  documentation, not measured. A channel's archive is not known on Teams. There are no streams, reactions or ephemeral messages.
  A thread's earlier messages (the thread context of 8.2) are read through Microsoft Graph with a second token of the same app and
  client secret (scope `https://graph.microsoft.com/.default`), kept by the Bot Framework token's rules and sent to Graph alone:
  `GET /teams/{group}/channels/{channel}/messages/{root}/replies`, `$top` 50, paged by `@odata.nextLink` (a link off Graph's own
  scheme, host and path, or one already read, fails the read), at most 20 pages, 8 MiB an answer and 10 s a read, under the
  resource-specific permission `ChannelMessage.Read.Group` that the manifest asks for and the team grants at install. The group is the
  team's Microsoft Entra group ID (`aadGroupId`) that the receiver stores from the channel's activities (`teams_conversations`); a
  channel none of whose activities named it is not readable, and the turn goes with the fixed line (it is an error, not
  `chat.ErrNoThreadReads`). Graph bounds the replies by page size alone, so the adapter reads the whole thread and cuts the window by
  message ID, compared as a number; a thread past 20 pages is `chat.ErrThreadTooLong` whatever the window. A message is decoded as live:
  the bot's own app's is Own, a person's (from.user) carries its HTML read as text and Mentioned from Graph's mentions list, another
  app's (from.application, Workflows' alert card) is a bot's message whose body is its Adaptive Cards' text, and a system event, a
  deleted message or one with no sender is Ignored.
  Teams carries a thread's root (`chat.Caps.RootContext`, D56): the first turn of a session that a person's mention opened in a thread
  carries the message that opened it, so an alert's card that Workflows posted goes with the first mention in its thread. The adapter
  reads it alone (`chat.RootReader`): one `GET /teams/{group}/channels/{channel}/messages/{root}` and no page of replies, within the same
  10 s and 8 MiB, a 404 being a root that is gone (nothing to carry), classified as the thread read is.
  No refusal of Graph is FatalAuth, since a
  thread read must not stop the connection: Graph's 404 is ChannelGone; its 401, 403 and 400, and Entra's refusal of the Graph token
  alone (a scope or a consent), are Permanent (the 403's error names the permission and the install); a 429 is Transient with its
  Retry-After (at least a second), and a 5xx Transient. A wrong or revoked client secret is still FatalAuth, through the bot's token.
  Alerts reach a teams connection through Graph change notifications when `notificationURL` is set (TEAMS-7, built 2026-11-18): Teams
  sends a bot no other app's post, Workflows' among them, and Graph tells of every post. The URL needs the chat listener in either mode
  (`needsChatListener`), and the connection's route serves Graph's requests in both: in `http` mode before the Receiver, which takes
  the rest, and in `socket` mode alone, anything else 400. Graph's requests are told apart without a token, since Graph sends none: the
  validation handshake by its `validationToken` query (200, the token decoded, `text/plain`, whether or not the run is up), and a body
  of notifications by its shape (`{"value":[…]}` with no `type`, which every activity has), capped at 256 KiB and 1000 notifications
  (400 past it, since anyone may send one; a clientState mismatch is one WARN line a body, paced as the Receiver's token refusals). The leader, while it
  runs the connection, keeps one subscription per bound channel (`chat.ChannelLister`: the channels of the Bindings that name the
  connection) on `/teams/{group}/channels/{channel}/messages`, `created,updated`, `includeResourceData` false, the notification and
  the lifecycle URL both `notificationURL` (Microsoft documents that they may be the same; the lifecycle body has `lifecycleEvent`),
  24 h, renewed within 12 h of its expiry or half the lifetime Graph granted if shorter, each call cut at 30 s (create 8.0 s and renew 7.1 s measured, the handshake's time), compared
  with the Bindings every minute. A channel whose `aadGroupId` the store does not hold waits, logged once at WARN with the fix and
  counted. At the start of each run, with nothing bound too, the app's subscriptions are listed: those to the connection's URL with its lifecycle URL, change
  types, a bound channel and a future expiry are adopted (one per channel), the rest to that URL deleted, and those to other URLs left;
  a 409 on a create lists again at the next reconcile (not at once), keeping what the run holds; while that listing fails, the held
  subscriptions are still renewed and only creates wait. Graph lets an app have one subscription
  per resource, so one to another URL (a changed `notificationURL`, another broker of the app) blocks a bound channel: failing, one WARN
  with its URL (scheme, host, path) and expiry and the fix, tried again after 10 min or at its expiry; no alerts of that channel until it expires (up to
  24 h) or is deleted. The `clientState` is HKDF-SHA256 of the client secret under `agent-kourier/teams/graph-client-state/v1`
  and the connection, the same on every replica and across a failover (a listing gives it back as null, so it cannot be read again),
  compared in constant time; a mismatch is dropped, counted, and remakes the subscription it names (a secret's rotation). Each `created`
  is answered 202 and put on its channel's lane, where its message is read (`GET …/messages/{id}`, or `…/messages/{root}/replies/{id}`)
  and decoded as a thread's message is (historyOf): Own and Ignored (a system event's `unknownFutureValue`, a deleted message) are
  dropped, another app's post is a bot's message handed on only if the sink's BotFilter (BotMentionFilter for a mention) takes it,
  and a person's is the person's; `updated` and `deleted` are dropped. A message is deduplicated with its activity by one key
  (`message`, channel, ID) in the receiver's recent set: the Graph intake checks it before the read and claims it after, so a read that
  fails takes nothing from the activity, and an activity that comes second still records its channel. Lifecycle: `reauthorizationRequired`
  renews at once, `subscriptionRemoved` remakes, and `missed` is logged, told to `teams.Config.OnNotificationsMissed`, and
  starts one catch-up read of that channel (TEAMS-7P). A notification that comes before the run, before the listing, or that its lane sheds is 503, for
  Graph to send again; a read that fails after 3 tries (429, 5xx, timeout) is dropped and counted.
  Polling (TEAMS-7P): with no `notificationURL`, the leader reads each bound channel every 10 s through Graph's channel
  `messages/delta`. A run's first reads page to the `deltaLink`, at most 5 pages a poll and 500 in all, keeping none of the pages'
  messages; until the channel has its `deltaLink`, each poll makes a catch-up read of it, and past 500 pages the channel is failing and
  read by its catch-up read alone. Each poll reads the newest replies of the 3 newest threads it saw begin within the last hour, and of
  those read at the poll before (at most 6 reads); a reply is new when no read gave it and it was made at most 30 s before the newest
  read in its thread. Reads are one at a time, 250 ms apart, and a 429 pauses them all. The read position of each channel is kept in the
  store (`teams_poll_positions`, TEAMS-PP, built 2026-11-19; it was in memory only before): the `deltaLink` of the channel's last delta
  read whose messages the channel's lane has handed on, and when that poll began, written by the leader (fenced) at most once a minute
  while the `deltaLink` changes and once its stored time is 10 minutes old while it does not. A run's first poll of a channel resumes its
  delta from the stored position, unless it is more than an hour old or its time more than the 30 s skew ahead of the broker's clock (then
  WARN, and the channel is read anew); a stored `deltaLink` that Graph refuses is a reset, as at any poll. A stored position that cannot
  be read fails the poll (backoff); a write refused because the broker no longer leads stops the polls (`teams.ErrNotLeader` over
  `store.ErrDeposed`); another failed write is a WARN, retried a minute later. A read put on the lane before Graph refused the channel's
  `deltaLink` is not recorded after the reset (a generation per channel), nor a read that Serve's stop cut. The poller deletes an
  unbound channel's position, and, at a run's first round, those of the connection's channels that no Binding names
  (`DeleteTeamsPollPositionsExcept`, fenced; a failure, of it or of one channel's delete, is a WARN, retried a minute later and each
  minute while it fails, and never holds the polls; a channel that no Binding named at the run's first round, or whose delete failed, is
  read anew when bound in the run); the leader deletes a deleted ChatConnection's with its `teams_conversations`. The replies read of each thread stay in memory: a run's start, a
  socket gap's end and a `missed` notification each make a catch-up read of the 20 newest threads with their replies and hand on what
  was posted within the last 10 minutes (the receiver's dedup window), never further back, a retried catch-up included; at a run's start
  it is kept beside a resumed delta, which gives no reply in an older thread. A repeat (the stored position is a minute or more behind what
  was handed on) is dropped by the receiver's recent set and, across a restart, in the store: a keyed trigger finds its thread
  (`DecisionDedup`); an unthreaded start's `Submit` carries `MessageID = chat.MessageID(ref)`, and `reply_queue`'s `ON CONFLICT (id) DO
  NOTHING` queues no second turn (`intake_total{reply_queue,duplicate}`); a limited start is `Again`. No trigger fires a second
  investigation; `trigger_matched_total` and `trigger_decisions_total` count the re-read again.
  Post carries its tag where people do not see it: `kourier` and the first 16 bytes of the tag's SHA-256 in hex, as an empty
  `<span title>` in a paragraph of its own at the end of a text (after the closing fence of a block; a zero-width tag at the start
  changed how Teams parsed the first line, and the span was measured only at the end), or as the `id` of the first element of a card's
  body that has none when the post is a card alone (a prompt's and an ending's first element is a RichTextBlock or a TextBlock, the two
  types whose `id` was measured). A message with text and buttons is two posts (owner, 2026-11-18): Teams answers one activity of
  text and a card 202 with no ID and shows it as two messages, the text with the span and the buttons' card with no tag (measured), so
  Post sends the text alone (its ID is the Ref, it keeps its markdown and carries the tag), then the buttons as a card alone in the
  text's thread, whose actions' data name the text (`of`) with `mac`, an HMAC-SHA256 of the connection, channel, card's thread root,
  text ID and button value (each length-prefixed), keyed by HKDF-SHA256 of the connection's client secret with the info
  `agent-kourier/teams/button-mac/v1`, never logged or stored (review, 2026-11-18: the data comes from the presser's
  client, so `of` is bound to the card with no lookup, and the bind holds after a restart and on every replica). A press of that card
  whose MAC is not the one the Client computes makes no press ("cannot take this press"); a rotation of the client secret refuses the
  presses of the cards posted before it. A press that is taken is an Interaction whose At is the text, in the card's thread, so that
  the feedback check of the press's message against the outbox row holds; the press's key stays the invoke's. The feedback handler
  also refuses a vote on an answer while its Binding's `feedback.enabled` is off (an investigation's vote does not depend on it; a
  Binding the config no longer has takes votes as before), on every platform. A text ID that a card cannot name (longer than 64 bytes,
  or with `:`) gets no buttons, with a WARN. A message of buttons and no text is one card post, as a prompt is. Each post has the
  80 KiB budget; the card is sized naming a text ID of the longest (64 bytes) and the longest MAC, and one over it refuses the message
  before any post. A post of the buttons that fails for this try only is tried once more after its 429's wait, when that is at most
  5 s, or 1 s when it names none; one that still fails is logged at WARN and counted as `PostButtons`, and Post returns the text with
  no error (an error would have the outbox adopt the text and post nothing more); a crash between the posts leaves the text, which the
  lookup adopts. Update edits the text with no attachment and shows its buttons once, by the cards the Client remembers (4096, in
  memory, oldest first out): posted by the first update that has them (a live reply's last edit), PUT when they change, no call when
  they are the same; a failed post fails the update, which the caller retries; a card Teams took with no ID is remembered. A PUT that
  Teams answers 404 forgets the card and posts it anew; if Teams refuses that for good, the update logs it at WARN and succeeds, since
  the text was edited, and a failure for this try only fails the update, whose retry posts the card. After a restart, on another replica or past the bound, an update with buttons posts them again. A message has one writer at
  a time (the turn's live run), so the cards' record takes no lock per message. No edit follows a button's press (the presser's words are the invoke's answer), and nothing takes buttons off.
  Measured on a test tenant (web client, November 2026) for a post that opens a thread: the text and the card each got an ID, the
  card went in as the text's reply, and the client showed the text, then the card (the reply only after a page reload). The card's
  press came with replyToId the card's ID, the conversation naming the text's thread, and the data whole (button, value, of, mac);
  the press check took it as the text's and refused it with `of` changed; the invoke's answer showed as a banner under the card.
  Not measured: a post into a thread already open, an Update that posts or PUTs the card, a 429 on the card, mobile and desktop
  clients.
  No `<` of the agent's, a person's or an alert's text reaches Teams raw, so only the adapter writes a span. Find reads the thread's
  replies with the same bounds, or for a post with no thread the channel's messages (`GET …/channels/{channel}/messages`, at most 4
  pages, the first that Graph gives: Microsoft documents them as sorted by each thread's last change, not in which direction, and the
  order was not measured), stops
  at the page that holds the post, and matches only a message of the bot's own app (`from.application.id`), by a span tag in its
  body's HTML (not the text, which has no tags) or an id among its cards' body elements. Update sends no tag: the outbox looks a post up
  only before its ID is recorded, and nothing edits a post before that. What no retry mends (a post past the pages, a channel whose
  team is not known, a read cut by its time after a page came back, a next page off Graph or already read, an answer past 8 MiB, a
  Permanent refusal of Graph or of its token) is not found, logged at WARN, so the post is sent and may show twice rather than
  abandoned; a Transient error (a 429, a 5xx, an answer that is not JSON, a read cut before any page) is returned and the outbox looks
  again. Measured on a test tenant, November 2026, web client: the span and the `id` of a TextBlock and of a RichTextBlock come back
  through the replies list and a message's GET, the span after a PUT that sent the tag again, and a root's span through the channel's
  messages; a reply was in the replies at the first look, 1.4 s after it was posted; channelData, entities, summary, an HTML comment, `data-` attributes, an attachment's name and a card's unknown keys are
  dropped; the client shows no carrier, and the span's paragraph adds a little space. Not measured: Teams' mobile and desktop clients,
  screen readers, and Teams' search and notifications. Measured on a test tenant, November 2026: the Graph token, a 200 for a channel's messages under the
  permission alone, the path form, the message shapes (HTML body, from.user and from.application, a card's JSON as a string, a system
  event), and message IDs that were each post's time in milliseconds. Microsoft's documentation, not measured: the replies endpoint,
  its `$top`, paging and order (the adapter sorts and does not rely on it), its errors and the body of its 403, the HTML of other
  formatting, and that message IDs order as their posts (Microsoft calls them opaque).
- **Webhook connection (D55).** `spec.platform: webhook` requires `spec.webhook`, which no other platform takes. Its fields
  map an event onto a channel (`channel.from`, the first JSON Pointer that resolves, or a fixed `channel.value`), an actor
  for the self-drop (`identity` and `actor.from`, or `actor: {none: true}`), a thread (`thread.field`, an `id` field) and
  named fields (`fields`, at most 32, each from pointers or a header). A field or `delivery.header` never reads a credential
  header: `verify.header`, `Authorization`, `Proxy-Authorization` or `Cookie`. Its Bindings have `webhookEvent` triggers
  alone, `output: none`, and a `chat.channel` of the webhook shape (8.2); they take no mentions, approver groups, questions,
  tool approvals or feedback, which resolution refuses as `UnsupportedOnPlatform`. Such a Binding may set
  `chat.report: {connectionRef, channel}`, a Slack ChatConnection and a channel ID in it, where the broker posts the ending
  of each turn (D60); `report` is refused with any `output` but `none`, and resolution refuses a report connection that the
  broker does not have (`ConnectionNotFound`), that does not admit the namespace (`NamespaceNotAllowed`) or is not a Slack one
  (`UnsupportedOnPlatform`). While a Binding of another namespace holds the report's channel, the Binding is served without its
  reports and says `ChannelConflict`.
- An empty namespace in a reference means the referring resource's namespace.
- **One bearer token per request.** The Binding identity (D14) owns the `Authorization`
  header. `AgentBackend` has no credentials of its own; a gateway in front of the
  backend, such as agentgateway, validates the Binding's OIDC token. Static headers may
  not set any header that carries or selects identity: `Authorization`,
  `Proxy-Authorization`, `Cookie`, `X-User-Id`, `X-Agent-Name`, `X-Share-Token`, or
  `X-Kagent-Insecure-Runtime-Identity` (D14, D32; kagent alpha5 honours the last four,
  WP-03 and the WP-20c review). If a Binding sets `identity.tokenSecretRef` and the token
  cannot be read, the turn fails; it never falls back to `userId` alone. A Binding with
  `tokenSecretRef` must target an OIDC-mode backend: kagent's insecure mode ignores the
  token and, with no `X-User-Id`, runs every turn as `admin@kagent.dev` (source).
- One channel maps to at most one Binding. A second Binding for the same connection and
  channel is a config error that names both ("`<channel>` on `ChatConnection <ns>/<name>` is
  already bound by `Binding <ns>/<name>`"). What happens depends on the route (D50). **Files:**
  the load fails as a whole: at start-up Agent Kourier does not start, and while it runs it
  keeps the last good config, which the reload status marks stale. **CRs:** the Binding with the
  oldest `creationTimestamp` is served (then the lower namespace and name), and the other is not
  served and has `Accepted=False` with the reason `ChannelConflict`, whose message names the
  winner when it is in the same namespace and says "a Binding in another namespace" when it is not (the log and the
  report keep the full text, and the file route's load error names both Bindings); every other object keeps serving. A later Binding therefore cannot take a channel from
  an earlier one.
- Which alerts reach a channel is Alertmanager's routing, through its Slack receiver, and
  not Agent Kourier's. Which of a bot's messages in that channel start an investigation is
  the trigger's `match` and `exclude` (8.2).
- Agent Kourier is not an Alertmanager receiver, so it is on no route and cannot be in the
  paging path. It only reads what Alertmanager already posted to Slack (D39). Alertmanager is not a
  supported source of a webhook connection either (D55).

## 8. Flows

### 8.1 Alert to thread

An alert reaches a Binding only as a message in the Binding's channel (D39). Alertmanager's
Slack receiver posts it, as it does for people today. Agent Kourier is on no Alertmanager
route and reads the message afterwards, so an Agent Kourier outage loses no notification.

1. Alertmanager posts the alert to the Binding's channel through its existing Slack
   receiver. That post is unchanged by Agent Kourier and reaches people whether or not
   Agent Kourier is running.
2. Slack delivers the message to Agent Kourier like any other message in the channel. The
   Slack adapter hands on a bot's message only if a `botMessage` trigger of the channel's
   Binding names the sender by ID and kind (D36, D42, 8.2). The intake acknowledges Slack once its local
   writes are done; an event it fails to take is not acknowledged, and Slack redelivers it.
3. The trigger matches the message and extracts its `state` and `key`. For a trigger with
   `thread.by: key` (the documented example's key is the alert group's label values) the
   decision table of 8.2 says what follows:
   - **No thread for the key (`started`):** the investigation runs in a thread under the
     alert's own message, which is the link back to the alert. The Slack permalink of that
     message is available to the prompt template as `.Link`; the documented example's template does
     not use it.
   - **The alert fires again while its thread is open or inside the cooldown (`repeat`):**
     a note "Fired again at `<time>`." in that thread. No turn.
   - **The alert resolves (`closed`):** a note "Resolved at `<time>`." in that thread, and
     the thread is closed. No turn, and the in-flight task is not cancelled. The session
     stays open for the thread's lifetime (D28).
4. When a limit of the trigger stops a start, Agent Kourier posts nothing in the alert's
   thread. It counts the start and, once per window, posts a single digest line at the top
   level of the channel: "7 messages not investigated in the last 10m (rate limit)."
   (8.2). The alert itself already reached people through Alertmanager's own post.
5. The A2A `messageId` is the alert message's own ID, `slack:<connection>:<channel>:<ts>`,
   so a redelivered event is the same turn and cannot start a second conversation.
6. When the investigation's task completes, its final message carries Useful and Not
   useful buttons (8.7).

There is no catch-up. An alert Alertmanager posts while Agent Kourier is down past Slack's
retry window (8.2; Slack's exact Socket Mode retry behaviour is unverified here) gets no
investigation until it fires again, and that repeat finds no thread and is `started`.

Agent Kourier posts no root message of its own for an alert and updates none: the alert's
message is Alertmanager's, and a repeat is a note in its thread. A person's reply in the
thread continues the session as in any thread Agent Kourier owns (8.2).

Alert message content is inserted into the prompt inside a delimited block labelled as
untrusted data. See risk R2.

### 8.2 Chat

These are the defaults, which a Binding with no `chat.triggers` gets. `chat.triggers` extends
them (below the table).

| Trigger | Behavior |
|---|---|
| @mention in a bound channel (not in a thread) | New thread, new session |
| Reply in a thread Agent Kourier owns | Continues that session. With `chat.threadReplies: mention` (D38), only a reply that @mentions Agent Kourier does; the rest are ignored, except a typed answer to a pending question that takes text replies (8.4). A thread that a bot's mention (D49) or a person's message (D51) began goes so whatever the mode |
| @mention inside a thread Agent Kourier doesn't own, in a bound channel | New session anchored to that thread; Agent Kourier owns it from then on. On a platform that carries a thread's root (Microsoft Teams), its first turn carries the message that opened the thread (D56) |
| Reply without an @mention in any other thread | Ignored |
| Any message posted by Agent Kourier itself (including `message_changed` from its own edits) | Ignored, always: Agent Kourier would otherwise answer itself without end |
| A message posted by any other bot or app | Ignored, unless a `botMessage` trigger names its sender (`from.id` and `from.kind`; D36, D42): bot text is untrusted (R2) |
| A person's message outside a thread that does not mention Agent Kourier | Ignored, unless a `personMessage` trigger takes it (D51): the person's turn, in a thread of its own anchored to the message, within the trigger's limits |
| A mention of Agent Kourier by any other bot or app, on a Binding with a `mention` trigger and `chat.botMentions: any` (the default) | A turn in the thread that holds it, new or owned, held to fixed limits (D49, below). Not if a `botMessage` trigger names the bot |
| An edit or deletion of any message (`message_changed`, `message_deleted`), or another non-message subtype | Ignored. Plain messages, `thread_broadcast` and `file_share` (its text only) count as messages |
| DM (Phase 4, D40) | Routed to the connection's `defaultBindingRef`. Allowed only if the user is a member of that Binding's channel. One session per DM thread. Today a DM is not routed: the Slack adapter drops it, and the intake finds a Binding by channel only |

**`chat.triggers` (D36).** An empty list is `[{type: mention}]`, the table above. A list that
names triggers is the whole list: a Binding that lists only `botMessage` triggers starts no session
from an @mention, in or out of a thread (the intake says so once, at info). The row for a reply in
a thread Agent Kourier owns is no trigger and holds whatever the triggers say; whether it needs a mention is
`chat.threadReplies` (below). A Binding adds
triggers; v1 has three chat types, `mention` (the @mention rows), `botMessage` and `personMessage` (D51), and the `webhookEvent` type of a webhook connection (D55, below). Triggers are tried in
order and the first that matches handles the message. A `botMessage` trigger accepts messages
from one sender, named by `from.id` and never by display name, and then:

- `from.kind` says what kind of sender `from.id` is (D42). It is an enum that holds only `bot`
  and defaults to `bot`, so a Binding that leaves it out names a bot. A later platform widens the enum
  with the kinds it has; that loosens validation and breaks no Binding. A trigger accepts a message only when the sender's ID and kind both equal `from.id` and `from.kind`. The Slack adapter gives every bot sender kind `bot`, so Slack behaviour is unchanged. The kind is not part of the thread key hash.
- `match` and `exclude` map a message field to a regex. The fields are `text`, `title`, `link`,
  `fallback`, `footer` and `body`. Each name is defined by what it holds (D42): `text` is the
  message's top-level text, outside any attachment or card. `title`, `link`, `body`, `footer` and
  `fallback` are the heading, the heading's URL, the main text, the small print and the plain-text
  summary of the message's structured part (Slack: its first legacy attachment). Each adapter documents how it flattens its native message
  into them (the Slack adapter does, below). Every `match` entry must match and no `exclude` entry may.
- `extract` names values taken from a field by a regex, whose named group carries the entry's
  name. A message in which an extract does not match does not match the trigger.
- `thread.by: key` gives messages with the same extracted `key` one thread, anchored as for an
  @mention inside a thread Agent Kourier doesn't own. `cooldown` (1m to 168h) allows no new turn for a
  key inside the window, `closeWhen` (`{state: RESOLVED}`) posts a note and starts no turn, and
  `maxIdle` (twice the cooldown to 720h; default the larger of 24h and twice the cooldown) abandons
  an open thread that has had no message of its key for that long.
- `promptTemplate` is a Go template over the trigger's view of the message. It is parsed and run
  once at load against a placeholder view, so a mistyped field name rejects the Binding.
- `limits` bounds how many investigations the trigger starts (below): `rateLimit` (`maxRuns`
  starts in any `per`, and `maxConcurrent` investigations running at once; `maxRuns` and
  `maxConcurrent` are at least 1, and `per` is 10s to 24h) and `maxRunsPerDay` (at least 0;
  0 is no cap). A `botMessage` or `personMessage` trigger must set `limits.rateLimit`, all three of its fields, and
  `limits.maxRunsPerDay` (D41, D51): a trigger that leaves either out does not load, and the error names the field.
  An explicit `maxRunsPerDay: 0` loads and means no cap, because the choice is written in the config.
  `limits` on a `mention` trigger is refused.
- A known sender, such as Alertmanager's Slack receiver, is a trigger written in full, from the
  example the docs carry for it; nothing is filled in from a name (D41). The
  example matches Alertmanager's title `FIRING (n) - <alertname>` or `RESOLVED - <alertname>` and its
  default fallback with the group label values (Alertmanager's default title, `[FIRING:n] ...`, does
  not match, so the receiver sets its title). A fix to the example reaches a Binding only when
  its author copies it. `agent-kourier try` checks it against one post (D59), `agent-kourier ui` against the built-in
  samples and a post of the author's own in a local page after each edit (D61), and `agent-kourier dry-run` against the
  channel's history.

Regexes are RE2 (linear time), at most 512 bytes, and compile at load, as do the named groups
and the template: a Binding that fails any of them is rejected. A bot message that no trigger
matches is ignored and counted (`agentkourier_trigger_unmatched_total{binding}`, plus a debug log line
that names no message text).

How a bot message reaches the triggers:

- The Slack adapter hands one on only if the intake says a `botMessage` trigger of that channel's
  Binding names the bot, so the bots no trigger names never reach it, and an intake that cannot
  say gets none. It flattens the message's first legacy attachment into `title`, `link` (its
  `title_link`), `fallback`, `footer` and `body` (its `text`), and `text` is the message's own text: all raw, as
  delivered, neither rendered nor unescaped (`mrkdwn_in` changes how Slack shows text, not the
  text). Later attachments are not read, so that a trigger matches the fields of one attachment.
  Both an incoming webhook's `bot_message` and an app's own post count as a bot's message.
- Agent Kourier's own messages, by user ID or by bot ID, are never handed on, even if a trigger names
  Agent Kourier's own bot ID; that mistake is logged once, at warn, since load cannot know the ID.
- An edit or a deletion of a bot's message, and any other subtype, is ignored as it is for a person.
  A bot's reply inside a thread is ignored and not counted: a trigger is about a message that opens
  its own thread. A bot's message event is never a mention, whatever its text says.

A `personMessage` trigger (D51) is tried against a person's message that is not in a thread, or is the root of one, and is no direct message, in a channel whose Binding has
one; the Slack adapter already hands on a person's message, so it asks the intake nothing, and it drops a Slackbot post with no bot ID (`USLACKBOT`), which is no person (a custom response as its subtype, `slackbot_response`). Slackbot's reminders carry a bot ID (`B01` in the workspace probed) and are a bot's posts (D51). It takes the fields above that a person's message has: `match` and `exclude` read
`text` alone, and `promptTemplate` and `limits` are required. `from`, `extract` and `thread` are refused at load and by the CRD, because there is no sender to name and no key to thread by, so every
fire is a start, held only by the limits, and the turn is anchored to the message as an alert's is. A top-level message that mentions Agent Kourier is the `mention`
trigger's where the Binding has one, so that it uses no place in the limits of the `personMessage` trigger, and is tried against the triggers like any other where it has none. The Slack adapter
counts a mention in the message's blocks as well as in its text, as Slack's `app_mention` does, so the two events of a message decide alike. A message no trigger
takes is ignored, counted as unmatched only where the Binding has a `personMessage` trigger, logged without its text, and not remembered: the `app_mention` of the same message may still be the
mention trigger's, and a redelivery is counted again. A message the trigger took is remembered, whatever the decision; where the Binding has a `mention` trigger, a mentioned
event of a message that a limit stopped is still the mention trigger's (D51). The first prompt is the template's output and the whole message in the untrusted
block (R2), and its source is `personMessage`. Unlike a bot's message, the turn is the person's: it names them, so it carries their attribution (8.5) and its audit rows, a refused prompt's
included, name them, the answer is streamed to them as to a mention, and it is rated as an answer (8.7). Its session goes by `chat.threadReplies: mention` whatever its Binding says, as a
bot's mention's does (D49), and the start holds its concurrency place for its own turn alone (below). A start that a limit stops posts nothing in the thread, is in the window's digest line, and is
audited under the person. The limits count starts: a mentioned reply in the thread is a turn that no limit counts (D51).

A bot's mention (D49) is not a trigger and has no fields but `chat.botMentions`. The Slack adapter reads it from `app_mention`, which
Slack sends where a mention registers, including a token only in a context or section block (`docs/spikes/slack-mention-probe.md`), and
hands it on only if the intake says the Binding takes it. Its `limits` are fixed: 3 turns in any 30 minutes, 1 at a time and 20 in any 24
hours, per Binding, counted by message and under the mention trigger's index. Its first prompt is fixed, and the turn carries the thread so far
in an untrusted block (below `chat.threadReplies`' context, by the same path), whatever `chat.threadReplies` says: from the thread's start or the last turn that carried it, since a turn between them carried no bot's post. A session past its `threadTTL`, or
whose Binding has left the config, takes no turn from a bot, with no note. The intake asks the session manager first, reading only, so such a mention is `not_started` before the limits: it records no start, posted nothing for the limits to hold back, and must not stop a mention in a live thread or be reported as stopped. Its decisions are `started`, `limited`, `not_started` and, for a redelivery, `dedup`, as for a trigger's. "1 at a time" counts a mention while its own turn is queued or began the session's task (`sessions.turn_mention`, which a person's typed answer leaves), not a later turn of its session; an alert's run does not count while a mention's turn is queued or running in its thread. A session a mention began goes by `chat.threadReplies: mention` whatever its Binding says (D49). The post the turn carries is its text, its first attachment's fields and, if that has no text, the words of its section and context blocks; a bot's message in the thread block reads the same. The block keeps what opened the thread, with the newest messages, read in the one call that reads the window. A bot's turn queued during a pause is no answer, so it neither answers the question nor holds it back from its timeout.

What a matched bot message does to its thread, for a trigger with `thread.by: key`. The key is
hashed (with the connection, channel and the sender's ID, not its kind; D42) and the store holds that hash, one row per key with
its thread, when it opened, was last seen and closed, and when its cooldown ends (unset until the
turn has started); the logs name a
key by the first eight characters of the hash. A *close* is a message whose extracted fields all
equal `closeWhen`; any other match is a *fire*. The time is when Agent Kourier took the message.

| Message | The key has | Decision | What happens |
|---|---|---|---|
| fire | no thread, or a closed one whose cooldown has ended, or one whose turn never started and is over a minute old, or an open one idle past `maxIdle` | `started` | Reserve the thread, anchored to this message. Render the first prompt and queue it as a turn of a session anchored to this message (below); once that is taken, mark the thread started, which is when the cooldown begins. |
| fire | an open thread that is not idle past `maxIdle`, or a closed one inside its cooldown | `repeat` | Note "Fired again at `<time>`." in that thread, and reopen it. No turn. |
| fire | this very message as its thread (a redelivery), and its turn started | `dedup` | Nothing. |
| fire | this very message as its thread, and its turn never started (an earlier attempt failed) | `started` | Ask for the start again: the limits are checked again, and a run admitted before passes, as it is the same start. Once the turn is taken, mark the thread started. |
| fire, key empty | (no thread: the key came out empty) | `empty_key` | An investigation of its own, with no cooldown and no note. A warning, once for the trigger. |
| close | an open thread whose turn started | `closed` | Note "Resolved at `<time>`." in that thread, and close it. No turn. The cooldown goes on. |
| close | no thread, a closed one, or one whose turn never started | `close_unknown` | Ignored and counted. |
| fire | would be `started`, and a limit of the trigger is reached (`limits`, below) | `limited` | No turn, nothing posted in the alert's thread, and the reservation is given back, so the key holds nothing: its next fire starts once there is capacity. Counted, and in the digest of its window. |
| fire | the turn was refused: the session hook returned `trigger.ErrNotStarted` (the first prompt failed its check, or its template could not run) | `not_started` | The event is acknowledged and not delivered again. The thread stays reserved and unmarked: no cooldown, and the key's next fire takes it over after a minute. The hook has already posted the note, audited and counted the refusal (below). |

The cooldown runs from the message that started the turn, not from the last message, so a key
starts at most one turn in each window however often it fires and resolves (a flapping alert is
one investigation). An open thread takes its key's messages, so an alert that keeps repeating
(Alertmanager's `repeat_interval`) stays one thread; but one with no message of its key for
`thread.maxIdle` is abandoned, whatever the cooldown, and the next fire starts a new
investigation. That is what mends a resolve that never registered: Agent Kourier down past Slack's
retry window, or a resolve that arrived before its fire. `maxIdle` is at least twice the
cooldown, at most 720h, and unset it is the larger of 24h and twice the cooldown. It must also
be longer than the sender's repeat interval (Alertmanager's `repeat_interval`), or an alert
that is still firing is counted abandoned between two of its repeats and gets a second
investigation. With the documented example's 4h cooldown the default `maxIdle` is 24h,
longer than Alertmanager's default 4h `repeat_interval`; a `repeat_interval` of 24h or more
needs `maxIdle` set above it. The cooldown begins when the turn has started and not
when the thread is reserved, so a turn that could not start holds no key. A session hook that
fails for a reason that will pass (a store error) returns an ordinary error, and the redelivery
asks again; one that will not start the turn (a refused prompt) returns `trigger.ErrNotStarted`,
which acknowledges the event and counts `not_started`. Either way the next fire, a minute after
the reservation, takes the key over. The
notes are fixed text and a time, never any of the message; each is one outbox row named after
the message that caused it, so a redelivered event adds none. Each step is idempotent and a note
is queued before the change it goes with, so an error returns to Slack as an unacknowledged
event and the redelivery finishes the work; all of it is local writes, as it runs on the
acknowledgement path. A trigger with no `thread` has none of this: every match starts a turn.
A sweep deletes the rows that no longer do anything once an hour: a closed thread past its
cooldown, and an open one with no message of its key for 720h, which is the longest any `maxIdle`
can be, so it never deletes a thread that some trigger still counts as live. A key whose row is
gone starts afresh, as one with no row does.
Every decision is counted as `agentkourier_trigger_decisions_total{binding,decision}` once it is
taken: an attempt that returns an error counts nothing (the intake counts the error), and its
redelivery is decided and counted then. So `started` counts the turns that started, and the
redelivery of a start that failed, which finds its own unstarted reservation and starts the turn,
is `started`; `dedup` is a redelivery of a message whose decision was taken, which does nothing.
A turn that was queued but whose thread was never marked started, and whose event no redelivery
mended, is counted `started` when a later fire of its key adopts it (marks its thread started
instead of taking the key over).

**Webhook events (D55).** On a webhook connection the event, not a message, is what a trigger reads. The platform verifies,
parses and maps each delivery (D55's steps) into a channel, a thread, an actor and the connection's named fields, and hands
it to the intake of the Binding that holds the channel. A Binding of a webhook connection has `webhookEvent` triggers alone
(a Binding that lists none has the default `[{type: mention}]`, which is refused there), and a `webhookEvent` trigger
takes no `from`, `extract` or `thread`: the connection's `actor` and `thread` stand in for them. Its `match` and `exclude`
name the connection's fields (each a regex over the field's value; an `invalid` id field makes the trigger miss), its
`promptTemplate` reads `.Channel` and the connection's `id` fields (`.Fields.<name>`), never a `text` field, which reaches the agent only
in the untrusted block, and its `limits` are required, as for `botMessage`. The thread key is the thread field's value with
its prefix (`pr-42`), so later events of one pull request or issue go to the same session. An event without the thread's field
(none of its pointers resolves, or its value is empty) is dropped (`no_thread`), or, with the thread's `whenMissing: keep`, is a
thread of its own, keyed by the channel and the body's SHA-256 as when the connection names no thread, and goes on to the
triggers (D55, amended 2026-12-17). **No replies.** Agent Kourier
posts nothing on a webhook connection (`chat.output: none`): no acknowledgment, reply, notice or digest line, since the agent
posts on the service with its own tools. So a thread there is not expired for good as on Slack, where the notice says so:
an event that may start a turn in a thread whose session has expired or whose Binding is gone replaces that session with a
fresh one, with no notice, and the agent's earlier context is lost. The replacement is not made, and the event is dropped
as a notice would be, while the old session records a task or the thread holds a reply not yet delivered (a turn of the old
session that may be in flight), or when the event's body was queued before (a body the broker already took). Such an event
is answered 200 and decided `not_started` before the limits, so it spends no place in them, and, like a limited event, it is
not remembered: the withholding is transient, and a redelivery once the session has settled is decided again. An event that no
trigger matches is not remembered either, so a redelivery once the trigger is fixed is decided again (D55, amended 2026-11-19). This restores,
for the webhook platform, the rule of 2026-11-16 that the thread lifetime paragraph below records as withdrawn.

**Limits of a trigger (D26, D31).** `limits` holds a start to the trigger's `rateLimit.maxRuns` in
any `rateLimit.per`, `rateLimit.maxConcurrent` investigations running at once and `maxRunsPerDay`
in any 24 hours. The documented Alertmanager example's are 5 in 10m, 2 at once and 40
a day (the cooldown folds an alert's repeats into its thread already, so they bound distinct
alerts, a storm). `per` is 10s to 24h. Only a start is limited: a repeat, a close and a note are
never. The check is the last step before the turn is asked for, and when it stops a start the
decision is `limited`: no turn, no note (D26), the key's reservation is given back so that it
holds nothing, and `agentkourier_trigger_limited_total{binding,trigger,limit}` is counted, where
`limit` is `rate`, `concurrent` or `daily` (when several are reached, the daily is reported
first, then the rate, then the concurrency). A stopped alert reached people through Alertmanager's
own post. Giving the reservation back, rather than holding the key with no investigation behind
it, means a repeat of that alert, or a re-fire after the storm, starts an investigation as soon as
there is a place, and no thread of the key says "fired again" about an alert nobody looked at.

The counts are durable (`trigger_runs`, section 9), so they hold across a restart. Rate and daily
are sliding windows over the starts of the Binding's trigger (a start counts from the moment it
is decided until the window passes it); a fixed window would let twice the limit through at a
boundary. A start is one row for its message, so a redelivered event is counted once. A start whose turn
was refused (`not_started`) stays counted for the rate and the daily cap, since the refusal posts a
note of its own: a template that stops fitting during a storm is held to the limits like any other
start, and its alerts past them are `limited`, silent and in the digest. It is no running
investigation, so it uses no concurrency place. Concurrency counts the
trigger's started investigations whose session has an active task (running, or paused for a
person) or a turn that is queued and not yet delivered: a start that was taken has a place at
once, not when the agent gets to it. A `personMessage` trigger's start, like a bot's mention, counts only while its own turn
is queued or began the session's task (`sessions.turn_mention`, which an answer leaves), so a mentioned reply's turn in its
thread holds no place (D51). An investigation that never ends is counted for at most 24
hours, after which its row is purged. The trigger's place in the list names it, so a Binding that
reorders its triggers shares counts across the two for up to 24 hours. The check is a local read
and write, as the acknowledgement path allows. A trigger with no thread rules is limited the same
way.

**The digest line (D26).** Once for each window and each trigger, Agent Kourier posts one line at the top
level of the Binding's channel through the outbox: "7 messages not investigated in the last 10m
(rate limit)." (more than one limit in a window: "(rate limit: 5, daily cap: 2)"). A window
opens with the first stopped start after the last digest and lasts the trigger's `rateLimit.per`
(a loaded trigger always has a rate limit); the line is posted when it has ended, within
15 seconds, so that it can count. The row it asks the outbox for is named after the connection,
Binding, trigger and the start of the window, so a crash or a failed write between queueing it
and recording that it was queued posts it once. The line holds a count, a length and a limit and
never any text of an alert. It counts alert messages, not distinct alerts: a repeat of a stopped alert that is stopped
again is another. A window that ended while Agent Kourier was down is posted when it is up.

**The first turn of a started thread.** The broker renders the trigger's `promptTemplate` over
the trigger's view of the message (`.Channel`, `.State`, `.Key`, `.Fields`, `.Link`, `.Source`)
and appends the whole message, normalized and with its secrets taken out (redaction), in the untrusted block (R2). `.Link` is the Slack
permalink that Agent Kourier builds from the workspace address `auth.test` returned when it connected,
the channel and the message's ts (`https://<workspace>.slack.com/archives/<channel>/p<ts without
the dot>`); it is never a field of the message, so a sender's `link` cannot reach the
instructions. The rendered prompt is submitted through the session manager's own intake, the path
a mention takes (the session row, the queued turn and a wake, all local writes), with the alert
message's ts as the thread and its ID as the turn's `messageId`, so a redelivery is the same
turn. For a `botMessage` trigger nobody wrote the turn, so it names no user: it is filed under the manager's system user
and carries no attribution prefix, which is for what a person wrote, and its audit rows name no
person. A `personMessage` trigger's turn names the person who wrote the message, and is attributed as theirs (D51). A person's reply in an alert's thread then continues the session as in any thread
Agent Kourier owns (with `threadReplies: mention`, only one that mentions Agent Kourier); in the thread of a person's message only one that mentions it does. The text of a
template reads `.Fields` entries, not `.Key`: the documented example's key is the group's label values, which hold spaces, and a value in the instruction part must be
name-shaped, so a template that reads `.Key` is refused.

A prompt that fails its check (a value outside the name shape, too long, a `.Link` that is no
link) or cannot be rendered (a template that reads an entry the trigger does not extract, or
fails to run) starts no turn. The thread gets a fixed note, "Not investigated: `.Fields.alertname`
failed the prompt check." (or "the prompt template could not be rendered."); the audit log gets an
event that names the message, the trigger, the value's name, the reason and the value's length and
never the value; and `agentkourier_trigger_refused_total{binding,trigger,ref,reason}` is counted, where
`ref` and `reason` are from closed sets. The hook then returns `trigger.ErrNotStarted`.

One window remains between queueing a turn and marking its thread started: a failed write or a
crash there, with the event not delivered again, leaves a reservation whose turn was taken. A later
fire that finds it stale would take the key over and start a second turn. So before taking over
a stale, unmarked reservation of another message, the intake asks the reply queue whether that
message's turn exists (queued or sent); if it does, it marks that thread started, with the cooldown
running from its own message, and the fire is a repeat in it.

Conversation key: `(connection, channel, thread_ts)` maps to `contextId`. The `messageId`
is derived from the Slack message itself, `(channel, message ts)`, not the event ID:
Slack delivers an @mention as both an `app_mention` and a `message` event with different
event IDs, and both must map to one turn.

The session row is written before the first A2A call, holding the key and the Binding;
`contextId` is filled in from the backend's first response. If Agent Kourier crashes in
between, the retried send reuses the same `messageId`, with no `contextId`, as on the first
send. kagent deduplicates on it (WP-02, measured). While the task still runs, the replay
is itself a live stream of the same task and context: a `WORKING` snapshot with the text
so far, then the remaining deltas, the `lastChunk` chunk and the final task. After the
task has ended, the replay returns one snapshot of that task. Either way the task shows a
single run (one history message, one artifact); whether the model was called a second
time is not measured. A resend carrying a `contextId` (a crash during a thread reply) is not
deduplicated (WP-03): while the task runs it gets `-32004`, not a live join, and after the
task ends it starts a second full task. Agent Kourier never blindly resends into an existing
context, except to an agent that cannot list tasks (6.3); an agent whose list cannot be read is not one of those: see below. Before resending a turn whose task it has not recorded, it calls `ListTasks` with
the `contextId`, follows `nextPageToken` to the end, and looks for a task whose history
holds the turn's `messageId` (kagent records it there). Found: reconcile as in 8.3
(`GetTask`, then `SubscribeToTask` if not terminal). Absent: send. A `-32004` on that send
means some task is active, possibly an `input-required` pause, so the turn is queued as
below and the lookup repeats when the active task ends. A page of the list past the bound on a response (4 MiB; each task carries its
history) is asked for again at half the size, down to 3 tasks, and the pages after it at the size that fit. The walk has 5 minutes and 200 pages,
a page token that comes again ends it, and a call that fails at a page size the walk lowered is taken as the list not read (whether a page token
continues at another size is not known). A holder found on an earlier page is the answer when the list cannot be read in full. When no holder
is known and the list cannot be read in full, the turn is not sent, since the agent may have it and a resend into a context is not deduplicated:
it fails (the turn outcome `lookup_incomplete`), the thread is told that Agent Kourier could not tell and that the agent may be running it, and
that posting the message again runs it, the lookup is audited as failed with `lookup_incomplete` (and its cause, such as `response_too_large`),
and recovery does not ask again. A reply that this process queued and that the agent refused (-32004, not ready, not sent) or that was held behind a
task and never sent is not such a turn, since the agent does not have it: it is sent, whatever the list says. An agent card past its bound is
no answer (`dialect.ErrCardTooLarge`): a lookup that meets it is retried as any that cannot reach the agent. A send that ends in any other way
before the agent names a task has an unknown outcome too, a JSON-RPC error such as `-32603` included, since the agent may have started the task and
failed on the way back: it is looked up and sent again with the backoff, as after a lost stream, and given up on after `sendGiveUp` (section 11). An agent
that answers with an error may have run the turn, and a stock a2a-go server stores no task for it and does not deduplicate its `messageId`, so at most 3 sends of one turn may be answered with an error, whether or not a lookup is possible: the
third fails the turn. Busy answers, lost streams and lookups between do not start that count over, and it also ends a turn that `sendGiveUp` does not
(one the agent took and that could not be recorded, whose lookup failed). Until the turn is given up on, its row is undelivered, so a trigger's start
holds its place in `maxConcurrent`; once the turn has failed, the row is marked delivered and the place is free. Whether the model runs twice for a
duplicate task is not measured; the second task runs in full. An expired session is kept for a grace period (90 days) after its threadTTL has run out, so that
Agent Kourier can tell a reply in an expired thread (notice) from a reply in a thread it never owned (ignored). After the grace the
session is deleted with every row that belongs to it, and the thread is one Agent Kourier never owned: a reply without an @mention is
ignored, and an @mention starts a new session anchored to the thread (as in "@mention inside a thread Agent Kourier doesn't own"). A
session is never deleted while it has an active or paused task, a pending interaction, a reply that was not delivered, or an
outbox row that was neither posted nor abandoned. The one exception is a task that a crash left recorded on a session already
past the deletion horizon (its Binding's threadTTL plus the grace): retention first asks the agent to cancel it, bounded and
best effort, then clears it and cancels its pending interactions, so that the session is then deleted as any whose work has
ended; a task a runner of the leader still holds is left to that runner. A session whose Binding has left the config is held to the longest threadTTL of
any Binding (and at least the default) plus the grace.

**Thread lifetime.** The mapping is kept for `threadTTL` (90 days; at most 8760h, which `Validate` and the CRD both refuse to exceed, as they do an `interactions.timeout` over 168h) after the last
activity, and a reply at any point in that window resumes the same `contextId`. kagent
suspends and resumes idle sessions on its own. If the backend reports that the session
no longer exists, Agent Kourier says so in the thread, clears the stored context, and the next
message in the thread starts a fresh context. Agent Kourier treats `TaskNotFound` for a recorded
task, or a first response whose `contextId` differs from the stored one, as the session no
longer existing (UNCONFIRMED: kagent's signal for a lost session is not measured). After
`threadTTL` the thread is expired for good: every later reply in it gets a fixed notice
saying the conversation has expired and that a new mention in the channel starts a new
one. The mention's two events (app_mention and message) give one notice. In `mention`, a reply in an expired thread that
does not mention Agent Kourier gets no notice. A reply in a thread whose Binding is gone gets the notice if it mentions
Agent Kourier, or if the Binding that now owns the channel takes all replies, or when no Binding owns the channel (the
default mode is `all`). **Amended 2026-11-16, withdrawn 2026-11-17.** The rule that replaced an ended session with a
fresh one, with no notice, on a platform with no replies of Agent Kourier's (the web platform's `github` profile) was
removed with that profile before any release, and the web platform after it (D42): every platform posts replies, so an ended thread gets its notice on
each, as above. **Amended 2026-11-18 (D55).** The webhook platform posts no replies, and the rule returns for it (8.2, "Webhook events").

**Reply while a task is running.** kagent allows one active task per session and
rejects a new message while one runs, with JSON-RPC `-32004` "resource conflict" (inside
the SSE stream for streaming sends; WP-02). A rejected message is not recorded: resending
it unchanged, with the same `messageId`, after the active task ends (cancelled or
completed) starts a new task in the same context (WP-02, measured). A queued reply
therefore keeps its `messageId`, and a resend that still gets `-32004` stays queued. Agent Kourier queues the reply per session, marks it
with the configured acknowledgment reaction when enabled, and sends queued replies in order, one per turn, when the active task
reaches a terminal state, or when a pause ends (answered, timed out or cancelled). A reply
sent while an interaction is pending is held the same way, and is not its answer, unless the question takes
text replies (the `a2a` dialect's single free-text question): then the first such reply after the question is
its answer, decided with a button's checks and audit (8.4), and never sent as a turn. A channel member (not a bot, D12) can stop
the active task from the thread with the Stop button. While a task runs, Stop appears on live messages updated in place on platforms
whose message edit replaces buttons in place (on Slack, alert and bot-trigger threads and non-streaming updates; Slack live streams
do not carry blocks mid-stream, and Microsoft Teams posts buttons as a separate card that edits do not remove), and the final or
cut-short update removes it. On every platform with buttons, Stop also appears on failure notices that leave a task recorded at the
agent (an oversized agent card, a refused follow, rejected credentials, or an uncancellable wedged task). Presses go through the
neutral `chat.Interaction` seam under the shared per-connection press limits (default 1000 waiting per connection, 10 per user),
serialized per conversation, and are processed asynchronously by the press worker off the platform acknowledgement path;
`Manager.Stop` calls `CancelTask` (three attempts in all—two retries—on transient failures, auditing `OpCancel` under the presser),
posts `NoticeStopped` or `NoticeStopUnverified` (when the cancel answer is too large to read) for paused or stranded tasks while
letting streaming tasks end with `NoticeTaskCanceled`, clears the recorded task, and lets queued replies proceed. A turn's `messageId` is
`slack:<connection>:<channel>:<ts>`, so the `app_mention` and `message` events for one
message are one turn. When `-32004` comes from a task Agent Kourier did not record, Agent Kourier
resends with backoff (at most 60 s apart), repeating the lookup before each resend, and
never drops the reply, except that a lookup whose list cannot be read fails the turn with a notice (8.2).

**Failed task notices.** A failed task always gets a notice, even if it streamed a partial answer. Agent Kourier reads at
most 4096 bytes of the status message's text and recognizes only known context-limit, rate-limit, authentication,
timeout and permission signals, including exact supported metadata codes. A generic backend error code does not
identify a cause. The notice uses a fixed explanation and next step for a recognized category; an unknown failure gets
a generic explanation and operator next step. Both include a bounded `AK-` reference derived from the thread and task
IDs. The same reference is recorded as `failure_ref` with `failure_category` on the turn-end log, where the full task ID
is also available. Raw status text and arbitrary metadata are never included in chat or logs.

**Message acknowledgment.** `chat.acknowledgment` defaults to `{enabled: true}`. The API has no default emoji (D42): an unset `emoji`
is the platform's own default reaction, which on Slack is `hourglass_flowing_sand`. The emoji is a reaction name in the form the platform takes; on Slack it is bare, without colons. Every accepted message gets the reaction while waiting or
processing, including the first message in a session. The reaction is removed when its turn ends or the agent pauses
to ask a question; an accepted typed answer gets its own reaction while the continuation runs. `enabled: false` suppresses
the reaction for newly accepted messages, including queued replies. Ignored messages are not marked. The original emoji
and message reference are persisted with the reply and active turn so cleanup uses those values after reload or recovery.
Adds and removals share the original source identity in the outbox, so a delayed add cannot undo a removal. A platform
with no reactions (an empty `chat.Caps.AckReaction`) shows no acknowledgment: no message gets a reaction, the one a Binding names
included, and such a Binding has the condition `AcknowledgmentShown`, `False` with `NoReactions`, so the setting is not dropped
silently. The reaction that marks a reply queued behind a task is the platform's own too, and none on a platform without reactions.
(SEAM-1, 2026-11-15.)

**Mention-only thread replies (D38).** `chat.threadReplies` is `all` (the default: any person's reply in a thread
Agent Kourier owns is a turn) or `mention`. In `mention`, a reply is a turn only if it mentions Agent Kourier, whether the thread
was started by a mention or by a trigger. The adapter decides what a mention is: on Slack, what Slack reports as one
(an `app_mention`), which includes Agent Kourier's user token anywhere in the text, in a quote or in code; plain text such as
`@agent_kourier` is not one, and a mention added by an edit does not count. Direct messages (Phase 4) will need none. An unmentioned reply is
ignored: nothing is written, no reaction is added, and the thread's `threadTTL` is not extended. It is counted
(`agentkourier_thread_unmentioned_total{binding}`). The one exception is a reply while the agent waits on a question that
takes text replies (8.4): it is that question's answer, and never a turn. It
counts only while the session's current task waits on a question whose prompt Agent Kourier has posted; a typed reply at any
other time is ignored like any other unmentioned reply. A mentioned turn carries the unmentioned replies since the
session's previous turn: Agent Kourier reads the thread between the previous turn's message and this one (both exclusive) when it
sends the turn, and appends them after the person's text, oldest first, in a hashed `thread-replies` block of untrusted
data (R2), each with its author's display name (`<from>`) and, apart from it, the platform's user ID (`<id>`), which
alone says who wrote it; each reply's text is cleaned, read through a 4000-byte window, redacted, escaped and cut (in that
order), and a reply with no white space keeps its start. Agent Kourier's own posts, other bots' messages, messages that were
themselves turns or answers, and replies that are blank once their invisible characters are deleted are left out. At most the newest 50 replies, 1000 UTF-16 units each and
6000 for the block with its lead sentence, are kept; the block says how many were left out. The window comes from the
reply queue, so it is the same after a restart or a failover, and a reply posted after a mention falls in the next
mention's window. A platform that cannot read a thread sends the mentioned message alone; a read that fails, or a
thread whose window is longer than the adapter reads (on Slack, more than 5 pages, 1000 messages; on Microsoft Teams, a thread of
more than 20 pages of 50 replies, whatever the window), sends it with a fixed
line saying the earlier replies could not be read (`agentkourier_thread_context_total{binding,outcome}`).
The first turn of a session that a person's mention opened inside an existing thread (no row before it in the reply queue, and its
message is not the thread's root) has no previous turn, and carries no reply. On a platform that carries a thread's root
(`chat.Caps.RootContext`: Microsoft Teams), whatever `chat.threadReplies` says, it carries the message that opened the thread, a
person's or another app's, in a `thread-replies` block of that one message whose lead sentence says so, cleaned and cut as a reply is
(D56); Agent Kourier's own post, a message the adapter would drop, a blank one and one that was a turn are left out. A platform that
reads a root alone (`chat.RootReader`; Microsoft Teams, in one call, reading no reply) is asked for it alone; any other is read from the
thread's start up to the mention, for one reply, which is left out, where a thread too long to read whose root came back carries the
root and no line. A root the platform no longer has is nothing to carry; a read that fails, or a thread too long whose root did not
come back, carries the line; a short rate limit is waited out once, as for the replies. What a turn takes is decided at its first send
and kept for its resends. On a platform that does not (Slack) the turn carries the person's message alone: it does not ask for the root, the
platform is not read and the turn is not counted.
In `mention`, the final message of each turn (not one that ends in a question, not a turn with no output) carries, under
its text and above the feedback question when there is one (8.7), the context line "Mention me in this thread to ask a
follow-up." (owner's decision 6b; added with TM-9).

**Attribution is load-bearing (WP-36h, measured on kagent).** kagent keeps Agent Kourier's
attribution at the start of the text a person wrote (`[Slack: <name> (<user id>)] ...`; `[<Platform>: ...]` with D42), and
it replays the agent's own earlier replies to the model as role `user` messages. The
attribution prefix is therefore the only thing that tells the model a person's message
from its own earlier output. Agent Kourier must prefix every message a person wrote; removing or
making the prefix optional breaks multi-turn context.

### 8.3 Streaming and long-running tasks

- Agent Kourier calls `SendStreamingMessage` and edits one Slack message as text arrives.
  kagent streams each artifact as chunks keyed by `artifactId` (WP-02, measured). A live
  `SendStreamingMessage` opens with two `SUBMITTED` task events and a `WORKING` update;
  the first text chunk has no `append` flag, later deltas carry `append: true`, and one
  final `lastChunk: true` chunk carries the artifact's full text with no `append` flag.
  `SubscribeToTask`, and a replayed in-flight send, open instead with a task snapshot
  holding the text so far, followed by `append: true` deltas, the `lastChunk` chunk and
  the final task. `GetTask` during a run returns `WORKING` with the text so far. Tool
  calls and results arrive as separate data-part artifacts, each a single
  `lastChunk: true` chunk. kagent 0.9.x, and Google ADK's older A2A converter, send them
  instead as data parts of `working` status-update messages. The client reads both places
  on every dialect (D45), with the one decoder of 6.2. It reads the artifacts (every chunk and
  snapshot), the message of a status update when the agent sent it and the task is `working` (not the user's message
  echoed back, not the message of a pause), a task snapshot's `status.message` on the same terms, and the
  agent's messages in a snapshot's `history` since the user's last message, whatever the task's state, since a history message
  has none (a pause message there that held a marked tool part would show too). Each part is delivered
  once. Within a message a part is its `messageId` and index, and a message with no `messageId` is told by what it
  says. Within an artifact a chunk with `append: true` adds parts after the ones sent, so each is new though its index
  restarts at 0 (adk-go's default output is one artifact for a run, every call and result an appended chunk), and a chunk
  that replaces the artifact, or a snapshot, holds its parts again: a part is new only past the number of its
  saying (kind, call ID, name, arguments or response) that the artifact has delivered, wherever it sits. kagent 1.0 sends
  two results for one call ID, as two artifacts, when a call is approved. Across the sources what a part says is its
  identity, so a part sent as an artifact and again as a status message is one part, while a part of the same
  kind and call ID that says something else is another and is delivered. A task snapshot is history and the live
  events are the news: the snapshot that ends an approving turn replays the paused turn's call and its "requires
  confirmation" error, so a snapshot's result for a call whose result a live event of the same source delivered is
  dropped, and the last result of a call in one snapshot is its outcome. A result is delivered after its call. An
  answer is about a task that goes on, whose snapshots hold the paused turn's tool parts too, so before it sends the
  answer the client reads the paused task (`GetTask`, one unary call per answer; an unreadable task is answered
  without it) and counts every tool part in it as delivered: the answer shows its own steps. The turn that approves a call
  streams only the result, the call being the paused turn's, so when the dialect reads the paused task as a tool approval,
  a live result whose call the send has not delivered makes the client deliver that call, and only the call, from the
  task it read, before the result and the text after it, so the approved call is one step that begins before the answer
  and ends done. An answered question's call (kagent's `ask_user`) is a step of the paused turn only, which showed it as
  it asked: the client takes no call from the task, and the question's result, which the answer streams, waits and is
  delivered as the send ends, where it is no step's. When the call is nowhere, the result waits, and is delivered when
  the send ends or fails; a send that fails and is followed starts over from the snapshot,
  so a follow may deliver a result again, and the card keeps the first.
  Known gap: if the stream drops on an approving turn before the real result streams, and `GetTask`
  returns only the call and the stale error, the error is delivered and the step ends failed, and the real
  result that follows is ignored (the first result decides the card). Without timeline data, which kagent
  puts in each artifact's `kagent.dev/a2a/timeline-position` metadata and the assembler does not read, history cannot be
  told from news. Also not covered: a follow after a restart
  of an answered task has no paused snapshot, so the artifacts of an earlier turn replay as steps of the turn that is
  running (its history is cut at the user's last message), and the same call in two artifacts of one source is
  delivered twice (adk-go's partial artifact and its main one, if a call is ever sent in a partial; unverified).
  The client appends on `append: true` and otherwise replaces, per artifact.
- A reply that is one `Message` and no task (6.3) arrives whole: its text parts, joined, are
  one artifact keyed by the message's `messageId`, and the turn ends with it.
- Edits are throttled per message (default one edit per 2 seconds, configurable) and
  coalesced. In a chat thread (a stream with progress steps) a tool call is a step, begun when the call is made
  and finished when its result arrives. Where the message is updated instead, as in an alert thread, its first post
  shows the latest tool call as a short status line, which a result moves to the past tense: `Calling name(summary)`
  while the call is under way, `Ran name(summary)` once its result has arrived, `name(summary) failed` if the result
  reports a failure (`render.Failed`). The outbox stores no `chat.Steps`, so the post cannot carry cards. On a platform
  with progress steps every update after the post carries a `chat.Steps` part before the text instead of the line: a
  step per tool call (`render.Step`, the line's redacted, capped name and summary), begun when the call is made and
  ended or failed when its result arrives, in call order, the final update included. It holds the latest 20 steps;
  when there are more, a `chat.Context` line above them counts the earlier ones (`k earlier steps are not shown.`), so a
  long run never crowds out the text or the buttons. A platform with progress steps and no streams (Microsoft Teams) has every
  live reply, a mention's as an alert's, on this edit path, so its step list is shown in the edits of the reply; Teams writes
  it under the text, as a quoted list. An update with no fallback of its own takes the status line while the
  turn shows one, or else the last step's title, so a stale line is not left as the message's text. A platform that refuses such an update as
  content it cannot show gets it again without the steps, and the turn shows the line from then on. On a platform
  without steps every write shows the line: a returned call's line is written even when no text has arrived, so a line
  that said `Calling` is replaced; it is shown only while the turn has no text, and goes when text arrives. A call
  under way keeps its line beside the text, and the final message has no line.
- `chat.progress` (D44) chooses what a live reply shows while the agent is silent. kagent emits a tool call only once the
  model has finished writing it, so each card lands already finished, and the seconds the model spends deciding the next
  step would look like a stall (measured on a real cluster, 2026-10-18: 16 tool calls over 206 s, the longest unchanged
  stretch 22 s). The renderer's run loop wakes on a timer as well as on events. A gap is the time since the last text, the
  last tool result with no other call under way, or the start of the turn; no gap runs while a call with an ID is under
  way. When a gap has run `Config.ActivityDelay` (3 s) with nothing new, the renderer shows that the agent is working, once
  for the gap; every other write follows an event. So a gap longer than the delay costs at most three writes more than `steps`
  spends in a chat thread (each `Step` is its own `chat.appendStream`: the card's begin; its end, when no tool call takes it
  over; and its retitle, when text ended it and a tool call follows that text), and one more `chat.update` in an alert thread. A progress line (D45 (1), below) adds a write per change of the line, in
  either path, at most once a window. The `activity` mode writes its card when a result or a working update
  changes a count, at most once a window (the actual `chat.appendStream` rate tier is unverified). The modes:
  - `steps`: a card per tool call, in a chat thread and in the updates of an alert thread, whose first post has the
    status line above.
  - `steps-and-activity` (the default): the same, and a gap longer than the delay adds one `Working…`. In a stream it is a
    card begun in the running state with no detail. The next tool call takes that card over: the card's title becomes the
    tool's, the tool's detail is shown then, and the result finishes it with its status alone (one card; the gap cost the begin).
    A card no call took is ended under a title of its own, so that no card ticks on `Working…`: `Wrote the answer` if text
    came while it was open, retitled `Wrote an update` when a tool call follows that text, which was then not the answer; at the end of the turn, `Finished` for a completed task, `Waiting for your answer` for a
    pause for input, and `Stopped`, an error and not a tick, for a task that failed, was cancelled or was rejected. A card
    that was never sent when the turn ends with no text is not sent at all: no stream is made for it. A call that arrives
    before the delay begins its card directly. On the update path the updates show the same card; a first post, which
    carries no steps, shows `Working…` as a line of small print that replaces the line of a call that returned, under the
    text if there is some, and so does every write on a platform without steps; the next text or call replaces it.
  - `activity`: one card `Working…`, begun at the first tool call or result or at the delay, whichever is first, and only
    if no text has come. No card or line of the reply names a tool or holds an argument (an approval prompt still names the tool, 8.4). Its title carries the counts of the tool calls that
    have a result, `Working… 12 steps, 3 failed`; at the first text, or at the end of a completed task, it is done as
    `Worked`, with the summary `Took 3 min 26 s, 16 steps (7 failed)` as its detail, sent once; a pause for input ends it as
    `Waiting for your answer` and a failed, cancelled or rejected task as `Stopped`, an error, with the same summary. On the
    update path the line is `Working… (2 min, 12 steps, 3 failed)`, the minutes only from one, rewritten only by a write
    that an event causes, and replaced by the first text.
  - On Slack a `task_update` with an ID the stream has seen updates that card: its title and status replace the card's, and
    its details and output are appended, so the adapter sends a card's detail and output once, in every mode (the claiming
    call's detail goes with the claim, and the chunks after it carry none on the wire). Stopping a stream turns a card still
    running into an error, so every card, an unclaimed `Working…` card included, is finished before the stop.
  - A turn whose send ends with no final event (the agent refused the send, or did not take an answer, and the thread gets
    the failure notice as a message of its own) ends what it showed as a failed task's: a stream is stopped with an
    unclaimed `Working…` card and the `activity` card as `Stopped`, and a call with no result ended; on the update path the
    status line goes, the steps its updates carry are ended the same way, and a message with no text and no step says
    `(no output)`. Neither carries the feedback buttons. A turn that
    showed nothing posts nothing. A turn whose task goes on is not ended: when its stream was lost and the task is followed
    again, its send's outcome is unknown and the turn is looked up and followed or sent again (until the agent takes the
    turn or it ends: a resend that never left, or that the agent refuses as busy or not ready, keeps the outcome unknown,
    since the first send may be the task that keeps the agent busy), or Agent Kourier is shutting down and recovery
    follows the task, its stream or message is left as it is, and the turn that follows the task, or sends it again,
    takes it over (stopped and updated to its text, or to `(no output)` when it has none). A send that the agent never
    had (not sent, busy, not ready), with no unknown outcome before it, is ended. The renderer is given recovered the attempt
    after one that handed its message on, and the first attempt in this process at a turn that an earlier process
    queued; a later attempt that posts under the turn's row and finds it made already writes the message again, since
    the post returns the earlier message. A follow or resend that ends with no final event
    and nothing of its own (refused, or ended without following, the task gone or cancelled as wedged, or the turn given
    up on before it was sent again) ends the message the earlier turn left as that turn would have been ended: stopped,
    its text kept, its status line gone. The session gives the renderer such a turn even when it never streamed, when a
    turn that an earlier process may have sent is given up on before it is sent or followed, and when its runner
    stops with the turn still queued (a store read failed). A message that an
    earlier process left is taken over by a later attempt that has something to show, or a final event; otherwise a
    stream is stopped with nothing more (its text kept, the card that was under way shown by the platform as ended),
    and a message that is updated, as in an alert thread, is left as the earlier process left it, its content not
    being known. A
    second run of the same turn in one process (the task followed again while the send that lost it has not returned)
    writes only once the first has ended, and the first leaves the message to it.
  - On the update path only (no stream recipient, as in an alert thread), and only when `output` is `live` and `progress` is
    not `steps`, the renderer also marks the thread busy, through `chat.BusyMarker` when `Caps.Busy` says it can. On Slack
    that is `assistant.threads.setStatus` with the status `is working…` and no loading messages. The mark is set when the turn
    starts, set again after each write the run makes anyway (a post in the thread takes it off), and cleared with an empty
    status when the run ends: final, failed, paused for input, cancelled or the turn's context ending. It has no timer and
    no write of its own, each call is bounded to 5 s, no failure of it fails the turn, and a chat thread (a stream) never
    uses it. Probed 2026-10-18 in a channel thread the app did not open, in a workspace whose app has
    `assistant:write`: it renders as a bot-avatar row with a spinner at the bottom of the thread, and under the parent in
    the channel view when the parent has no replies; a bot reply in the thread clears it; it coexists with an open stream;
    it reaches only clients that are open when it is set; and none expired in 2 min 45 s. An app without the scope was
    answered `ok` in another workspace, and whether it showed there is unverified. A refusal whose code says the app or
    workspace cannot (`missing_scope`, `not_allowed_token_type`, `not_allowed`, `access_denied`, `feature_not_enabled`,
    `no_permission`, `unknown_method`; UNCONFIRMED(WP-04): none has been recorded from Slack) turns the status off for the
    connection for the life of the process, logged once at info level, and every later call says `chat.ErrNoBusy` without a
    request. Any other error is logged at warn level, ends the marking for that turn alone, and the turn still clears what
    the failed call may have set. The manifest asks for `assistant:write`, the scope with which the status was seen to render (also with Slack's agent app
    feature off, 2026-10-18). slack-go's documentation of the method says it accepts `chat:write` or `assistant:write`, and that
    `assistant:write` is being deprecated (unverified against Slack); that the status shows with `chat:write` alone is
    unverified, because Slack kept `assistant:write` on a token after it was removed from the app and the app reinstalled.
    An app made from an older manifest may get the status anyway or be refused, and a refusal is only logged.
  - `output: final` ignores `progress`; the acknowledgment reaction is then the only signal until the answer is posted. A
    stream that has no steps (a platform without them, or Slack's markdown mode, or a platform that refused a step) shows
    no card in any mode; the status line of the update path is not put on a stream, since appended stream text cannot be
    taken back. An agent that marks no tool part (6.2) has no tool events: `steps` shows nothing until text,
    `steps-and-activity` shows a `Working…` card in each gap, or its progress line, and `activity` shows its card with no
    step count, counting its working updates if it sends any.
  - Working updates (D45 (1)). The client delivers a live `TaskStatusUpdateEvent` in state `working` whose message holds no
    tool part as `agent.ProgressEvent`: one unit of activity, whether or not anything in it is understood. Its text is the
    text parts of the message joined by line breaks, when the message is the agent's own; otherwise it has none. A text part marked as the model's reasoning
    (`dialect.IsThought`: `adk_thought`, `kagent_thought` or `kagent.dev/a2a/thought` set to true) is left out, so the
    progress line never shows the model's reasoning (D44); an artifact's text parts are not filtered so, and the answer
    shows a marked part as text (unmeasured on a real agent). The update that makes the task `working` is the
    change of state, and a ProgressEvent only if it has text. An update that holds a tool part is told by its tool events,
    and a task snapshot by what it changed: neither is one. Nor is the user's message echoed back (kagent 1.0 does so on an
    approving turn), which says nothing of the agent, or a message marked `kagent_adk_partial` true (`dialect.IsPartial`), a
    fragment of the model's output, which kagent 0.9.4 sends with streaming on (read in its source at tag v0.9.4, not
    measured) and then says whole in an update of its own. Nor is a repeat, which a server may send when a stream is
    resubscribed, and which would otherwise renew the reconnects for ever on a stream that always drops after it: an update
    that opens a resubscribed stream with the timestamp, message ID and text of the update before it. Later on a stream every
    update counts, whatever it says. The comparison is with the last update read, never a snapshot, so a line sent during a
    drop is delivered once. The session compares across follows, whose assemblers are new: an update that opens a stream
    and is the status last seen does not renew the task's age, and at worst one live update is not counted. The renderer redacts the text (`redact.FreeTextLine`), puts it
    on one line and caps it as a tool summary (160 units): that is the agent's progress line, untrusted literal text that is
    never part of the answer.
    - `steps`: a working update shows nothing.
    - `steps-and-activity`: an update with a progress line stands for `Working…` where `Working…` may show, that is when no
      call with an ID is under way and the turn is not final. Any update, with a line or without, ends a call with no ID that
      was under way until the next event, beginning the gap that such a call held off. In a stream it titles the open `Working…` card at the next write, or the card the delay begins while it
      stands; it begins no card itself, because a card once sent stays in the stream, and a line that text follows within
      the delay (kagent 0.9.4 repeats its answer so) would leave a `Wrote the answer` card on every turn. On the update path
      it titles a card the same way, and with no card open it is the line of small print in place of `Working…`, in a
      first post and in the updates after it, under the cards and the text, at the next write, until the card the delay begins takes it as its title. It stands until the
      next event of any kind: an update with no text puts `Working…` back, a tool call takes the card over, and text ends
      the card as it ends any `Working…` card. An update with no progress line shows nothing and leaves the gap running,
      so `Working…` still shows at the delay.
    - `activity`: every working update counts. It begins no card or line and leaves the gap running: a server may send one or
      two just before the answer (kagent 1.0 on an approving turn, kagent 0.9.4 with the answer itself), and a card once sent
      stays. The count shows
      as `N updates` (`Working… 5 updates`, `Working… (2 min, 5 updates)`, `Took 42 s, 5 updates`) only until the first tool
      call has its result; from then, the steps are counted instead. No progress line shows, since this mode
      names nothing the agent does.
    - A working update is new life of the task to the session (R17's age).
    - kagent 0.9.4 repeats its answer in a status message before the artifact that holds it. In `steps-and-activity` the
      start of the answer can title a `Working…` card that is open, or be the update path's line, for one write window,
      until the artifact's text ends it (D45); it makes no card of its own.
    - The client tells a working update by its message: an agent's message that holds a tool part is told by its tool
      events, the user's is no working update, and any other message's tool parts are not read (6.2), so its update is a working
      update with no text.
- Slack's `chat.startStream` requires a recipient user in channels. Chat threads use
  it with the requesting user as recipient. Alert threads have no requesting user, so
  they use throttled `chat.update`. Rate limits for both are verified in Phase 0.
- kagent 1.0 rejects A2A push notifications, and there is no replay cursor. On a dropped
  stream Agent Kourier calls `GetTask` to reconcile state, then `SubscribeToTask`.
- On Agent Kourier restart, non-terminal tasks found in the store are reconciled the same way. The
  session records the turn whose output the task belongs to, in the same write as the task (the
  turn that began it, and after a button answer the answer's), and recovery renders the task's output
  under it, so a stream that the stopped process left open is ended and replaced with the whole output
  and no half-written message stays in the thread; with no recorded turn it is posted anew. The
  replacement keeps the steps: Slack drops a stream's cards from a message it updates, so every update
  of a stream taken over, and the update that corrects a stream whose text diverged, carries the turn's
  steps as cards before the text, a step with no result ended as a stop ends it. If Slack refuses the
  update for its cards, or as too long, it is sent again without them, so the steps never cost the answer.
- A stream that Slack refuses to add text to for good (`msg_too_long`: a turn with many cards fills its message)
  is stopped with nothing added and keeps its cards, and the whole reply is posted through the outbox under a row
  of its own, which a later run of the turn goes on with. So is a final text that failed on its stream, or on
  the update of a stream taken over, for good or as many times as a write is tried, and one whose stream could not
  be started in as many tries. What the stream had shown of
  the text is then in the thread twice, which is accepted: a finished answer that never shows is worse. A final
  refused for its footer alone is sent without it. A stream found ended at its stop is updated to the whole reply.
  Slack documents 12,000 characters of text and 10 minutes for a whole stream (chat.startStream, read 2026-12-26) and
  gives no figure for its cards together, so Agent Kourier acts on the refusal and counts nothing beforehand;
  Slack takes the empty stop of a full stream (probed 2026-12-26 in a sandbox workspace, on a stream filled with text and on
  one filled with cards: `TestLiveFullStream`), and the reply is posted if it does not. In that probe Slack took 45 cards
  with 3,000 characters of details each, and then refused a text of about 2,700 characters.
  A turn that ends after a restart with no final event and nothing of its own leaves such a post as it is, since what
  it says is not known and an update would replace it: it may keep its status line, and Agent Kourier logs a WARN.
  One whose final event comes with nothing to show updates the post to "(no output)", as it does any message left.

### 8.4 Interactions

Ask-user and nested ask-user ship in the MVP. The Phase 5 implementation provides tool approvals for the
`kagent-v1` dialect, and for an `a2a` agent whose card lists kagent's HITL extension (D46). `Binding.spec.interactions.toolApprovals` defaults to false, so
an approval on a Binding that does not enable it is denied through the dialect, the
thread receives a fixed notice, and the approval outcome metric is raised. The
generic `a2a` dialect accepts from any other agent only text-only questions; a structured
pause from one is unusable and cancels the task.

1. The task enters `input-required`. The dialect parses it into an `Interaction`. A pause
   the dialect can't use (for `kagent-v1`: a missing or malformed payload) is reported in
   the thread with its reason, audited, and the task is cancelled (6.3). A task in
   `auth-required` is refused the same way on every dialect, before any parsing: no dialect
   can answer it from the thread, and without an interaction it would have no timeout.
   For a stored interaction whose prompt is too large or permanently abandoned, the
   `unusable_pause` audit is written before the fixed notice is queued and the interaction
   is closed. Recovery retries the cancellation of that closed row and records only a
   result it knows: `ErrNotPaused` does not create a successful cancellation row. A crash
   after a successful cancellation but before its audit can therefore leave that success
   row absent; recovery does not invent it.
2. Agent Kourier stores it as pending and renders it in the thread:
   - **Ask user:** each question with its choices as a select (multi-select where
     allowed), or a free-text input when there are no choices, and a Submit button.
   - **Text replies (`a2a` dialect):** a single question with no choices also takes a typed reply in the thread, and its
     prompt says so. While the session's task waits on it and its prompt is posted, the first reply after the question is
     its answer, checked and audited as a Submit is (steps 3 to 5), and never sent as a turn; in a Binding with
     `chat.threadReplies: mention` it needs no mention (D38). A question read from kagent's HITL extension takes no
     typed reply, even one of that shape: its prompt invites none (D46).
   - **Tool approval (kagent's HITL extension):** each tool name and its redacted,
     normalized JSON arguments are shown as literal rich text. One tool gets
     **Approve** and **Deny** buttons. Several tool calls get one radio choice per
     tool, plus **Submit**, **Approve all** and **Deny all**. The adapter refuses a
     name or argument that cleaning would change, that contains an unsupported
     value or control, or that does not fit in the message; it never truncates the
     approval evidence. `[redacted]` means the approver has not seen that original
     value.
   - **Nested:** rendered as its inner kind, labelled with the sub-agent that raised it.
   - All agent-originated text is untrusted (R2): escaped (`&`, `<`, `>`), stripped of
     control and format characters, rendered as `plain_text` where Slack allows, and
     truncated to Slack's limits. The one exception is code in a markdown body: Slack shows
     code literally (probe of 2026-10-04, `docs/spikes/slack-code-rendering.md`), so the
     fences and code spans that Agent Kourier itself writes carry their text raw, except `<`
     before `!`, `@` or `#`, which is still written `&lt;`; every other backtick, and every
     run of three or more `~`, is escaped, so Slack opens no code of its own. A stream that
     Agent Kourier resumes after a restart escapes everything, code included. Tool approval
     arguments use a rich-text preformatted element rather than markdown, so agent text stays
     literal; secrets are redacted by key name and token shape before the request is stored.
     A choice list over Slack's select limit falls back visibly; no choice is ever dropped.
   - Every Agent Kourier post, update and stream is sent with `parse` unset (or `none`), no
     `link_names`, and `unfurl_links=false` and `unfurl_media=false`. Escaping alone does not
     stop `@here` under `link_names`, and an unfurl makes Slack fetch an agent-written URL
     with no click, a zero-click way to leak data (R2). Text is rendered once, at the last
     step, never twice and never unescaped (WP-32b review).
3. On submit, Agent Kourier verifies the request came from Slack, confirms the user is a
   channel member and not a bot, and checks the answer is complete. An incomplete
   answer is rejected in Slack; nothing is sent to the backend. For a tool approval
   on a Binding that names `approverGroups`, the user must also be in one of
   them (R1); the groups do not gate an ask-user answer. Membership is read in the
   configured order without caching, and the first group-read error ends the check.
   A channel member outside all groups is audited as `denied_not_approver`. A
   permanent group-read failure ends that press with a fixed message and an operator
   error naming the Binding, makes no decision or audit row, and leaves the interaction
   pending; a transient read failure keeps the press for retry.
4. Agent Kourier records the decision and sends it through the dialect under the Binding's
   identity, with the Slack user as attribution. A denial carries the dialect's fixed
   rejection reason, not free text from Slack.
5. First complete submission wins. The message is updated to show who decided and
   when, and the controls are removed. A failed update leaves the controls for the
   repair loop; it does not resend the already recorded decision. A person whose
   press loses is told who decided first; a late press is told it was not taken.
6. On timeout, an enabled tool approval is audited as `timed_out` before Agent
   Kourier denies every tool through the dialect. The prompt is replaced with a
   timed-out ending and a fixed notice is queued. If the agent does not take that
   denial, a later sweep cancels the task. Questions are cancelled with `CancelTask`
   and use their question notice. The first-complete store decision wins a
   person/sweep race; the thread notice or ending can reflect the sweep's work even
   when the person's row wins, while the task receives one accepted answer. When a
   person's answer wins after the timeout audit, the sweep appends a `superseded`
   audit for its timeout, logging a failed compensation write. Recovery reuses a
   durable timeout audit, repairing a missing audit before it retries denial.
   **An interaction that cannot be ended this way** is ended without a word from the sweep.
   Its Binding is not in the config (deleted, or not served), or the broker does not serve the
   chat connection its thread is on (D51): it is a second connection of a Slack app another
   connection uses, or it is not among the ChatConnections of the config (deleted, say, after
   the Binding was pointed at another connection). `CancelTask` needs the Binding's backend, which
   a Binding that is not in the config has not got, and a timeout that retried it would never end;
   no platform runs a connection that is not served, to edit the prompt or post the notice. A connection that is in the config and does not run for now
   (its credentials rejected, or not started yet) is served and is not this: its
   interactions wait for it. A Binding pointed at another connection does not end a pause on
   the first while that connection is served: the agent is still reached through the Binding and
   the first connection's platform edits the prompt, so the timeout ends it as it ends any.
   Once a sweep has found an interaction past its timeout so for five minutes, without a
   sweep that found it otherwise in between (the count is in the sweeper's memory), the sweep
   ends it. A Binding that is gone is not called: the runner parked
   on the task is released, or the session's record of the task is cleared when there is none (after a
   restart), and the agent's task is left at the agent until the agent expires it. For
   a connection that is not served whose Binding is in the config the task is cancelled with `CancelTask`, once
   (a transient failure is tried up to three times); if that fails, the pause is released as for
   a Binding that is gone. The sweep edits no prompt and queues no notice (the repair of ended
   prompts edits the prompt if the connection's platform runs). The interaction is recorded as
   `timed_out`, audited as `orphaned`, and counted as the outcome `orphaned`; it is not counted
   as a timeout. A press recorded by the deadline holds this off as it holds off a timeout. A
   denial the session took and the agent did not, whose Binding was then deleted, has its cancel tried
   again at each sweep for the same five minutes (a Binding that is back lets it through, and the
   notice says the task is being cancelled), and then its pause is released without the agent, and
   the notice says the task is left with the agent. This is what lets the session be purged at its horizon.

The audit row for an answered approval names the Binding, person and time, counts
approved and denied tools, and lists cleaned tool names in request order, capped by
the audit row limit. It never stores arguments or rejection reasons. The metric
`agentkourier_approval_outcomes_total{binding,outcome}` records `approved`,
`denied`, `partially_approved` and `timed_out`; policy refusals use `auto_denied`
and `ask_user_cancelled`; a pause of either kind ended as described in step 6 for
a Binding or connection that is gone uses `orphaned`.

**Measured in a direct run against pinned kagent 1.0.0-alpha5.**
- kagent always calls the model with `stream=true` and always offers `ask_user` as a tool.
- An `ask_user` answer reaches the model as a tool message holding a JSON list, one entry
  per question in order: `[{"answer":["PostgreSQL","MySQL"],"question":"..."}, ...]`.
- A denied tool approval reaches the model as an empty assistant message followed by a
  tool message `{"error":"error tool \"<name>\" call is rejected"}`, so the model can
  continue knowing the call was refused.
- A multi-tool approval pause emitted one input-required request with two distinct
  tool call IDs and approval IDs. Sending one response that approved `add_numbers`
  and denied `check_status` completed the task; only `add_numbers` executed.
- A paused task's final event posts no message of its own (D8, measured on kagent and the
  stub): the prompt is the only message carrying the question.
- Not measured: a non-streaming model call, and a nested sub-agent's ask. The
  multi-tool evidence covers the pinned kagent 1.0.0-alpha5 fixture. The broker full-tier
  suite with fake Slack also passed on 2026-10-14, including approval/denial audit
  and outcome metrics, timeout, group authorization, mixed decisions and a stale press.

### 8.5 Identity

kagent binds a session to the identity that created it and refuses turns from any
other identity. Agent Kourier therefore runs every turn in a Binding, chat or alert, as the
Binding's single service identity (`spec.identity`).

- **Backend identity:** the Binding identity, as a bearer token in OIDC mode or
  `X-User-Id` in insecure mode. The owner is the token's `userIdClaim` (`email` in the
  pilot), else its `sub`, so the token must carry the same owner claim on every mint.
- **Ownership is not a boundary on its own.** kagent lets any caller that sends
  `X-Agent-Name` choose the acting user with `X-User-Id` or `?user_id=`, even alongside a
  valid token (WP-03). Isolation between Bindings holds only because the front door strips
  both headers (D32) and Agent Kourier never sends them.
- **Attribution:** the user who typed or clicked is resolved (on Slack, `users.info`,
  cached) and attached by the dialect as message metadata and a prefix the agent can
  see. The metadata is under the key `agentkourier.dev/actor` and always carries the user's `id`, carries
  `name` and `email` only when known and, with D42, carries the `platform`: the platform's ID (`slack`). The prefix is
  `[<Platform>: Name (id) <email>]` with the platform's display name, so on Slack it is
  `[Slack: Name (U123) <email>]` as before. Agents should read the actor from the metadata and not
  parse the prefix. The prefix is informational; agents must not treat it as authorization, which is
  always the Binding identity. Agent Kourier's audit log records the user, email, and Binding identity together. For a chat
  turn the prefix goes at the start of the first text part, never as a part of its own.
  For HITL answers, attribution is metadata only: kagent rebuilds an answer into tool
  confirmation parts and drops the message text and metadata (alpha5 source,
  `go/adk/pkg/a2a/hitl.go` `BuildResumeHITLMessage`; not measured), so the agent never
  sees who answered. The audit log and the updated Slack message (8.4 step 5) record it.
- **Consequence:** kagent's logs and any tools the agent calls see the Binding identity,
  not the person. This is consistent with channel-scoped authorization (D12): the
  channel is the access boundary, and the Binding identity should hold only the
  permissions every channel member is trusted with.
- **Future:** per-user identity through kagent session shares (`READ_WRITE` share
  tokens) remains possible behind the same dialect method, if per-person tool authority
  is needed later.

### 8.6 Delivery guarantees

Inbound delivery is at-least-once (Slack redelivers an event that is not acknowledged), and `chat.postMessage` has no idempotency key. A crash
between posting and recording the result would otherwise post twice. Agent Kourier prevents
this with an outbox:

1. Before posting, Agent Kourier writes an outbox row with a deterministic ID derived from
   the event and the message's role (reply, digest, notice; reactions in step 4). The store still accepts a `root` role; nothing in production has ever posted one, because it was for the webhook's root message, which was never built (D39).
2. Every post carries Slack message metadata (`event_type: agentkourier_message`, payload
   holding the outbox ID).
3. On recovery, an outbox row with no recorded message ref is reconciled first: Agent Kourier
   reads recent channel or thread history with metadata included and adopts a matching
   message instead of posting again. Any queued row is looked up this way before it is posted,
   except one that the leader queued itself since its drain loop started and has not tried yet:
   a lookup can find a message only after an attempt, or after another process delivered the row,
   so such a row is posted at once. The row stops being one when its first attempt begins, so a
   row whose attempt failed or timed out is looked up before the next. Which rows are untried is
   kept in memory, so after a crash or a takeover every row queued before it is looked up.
4. Edits (`chat.update`) are naturally idempotent and need no reconciliation. Reactions
   (role `reaction`, e.g. the acknowledgment marker of 8.2) also go through the outbox for
   durability but need no reconciliation: `reactions.add` on a message that already has
   the reaction answers `already_reacted`, which counts as delivered.
5. Interaction prompts (8.4) are posts too, so they go through the outbox with role
   `reply` and the interaction ID as the source ID. Outbox IDs derive from source and
   role, so they cannot collide with agent replies.
6. Streamed messages (8.3) are the exception to step 3. `chat.startStream` creates the
   message, but metadata can be attached only when the stream stops (to be confirmed
   in WP-04). Agent Kourier records the stream's ts in the outbox immediately after
   `startStream` returns. A crash inside that window cannot be reconciled from history
   and is accepted as an at-least-once duplicate, with the orphaned stream left to
   Slack's stream timeout. If WP-04 finds `startStream` accepts metadata, the window
   closes and this exception is removed.
7. **Audit writes are never dropped silently.** A record that authorizes an action is
   written first and fails the action if the write fails: an interaction decision before
   the answer is sent (an unaudited approval never takes effect). The inbound-event record
   (`audit.Writer.Event`) was the webhook's, written before the event was queued so that a
   failed write answered 5xx; nothing calls it now, and a chat message or a trigger match
   writes no audit row before it is taken. A record of something already done (an agent call,
   an unusable pause and its cancel, a feedback vote, a refused trigger start, a stale task
   ended at retention) is logged, metered and returned, but never blocks the follow-up, above
   all the cancel. A decision
   records who, when and the answer's shape (counts), never its choices or free text.

### 8.7 Feedback

- The final message of every investigation that a trigger started carries Useful and Not useful buttons;
  the final message of an answer to a person, to a person's message that a `personMessage` trigger took (D51), or to a bot's mention (D49), carries them when the Binding has `feedback.enabled`. A message that ends
  on a question to a person (input-required or auth-required) carries none; the answer that follows does.
- A vote counts only from a member of the bound channel and never from a bot, and only for the message that was
  pressed (its turn, channel and thread must match Agent Kourier's record of that post). A person has one vote on each
  rated message; the latest press wins, and the vote is acknowledged to them alone, in an ephemeral.
- A vote is stored in `feedback` with the Binding, agent, alert name, session and turn. The Binding and agent are
  those of the session when it was created, so a changed or removed Binding neither relabels nor blocks votes on
  earlier investigations. Votes are audited by IDs and verdict only, and counted in
  `agentkourier_investigation_feedback_total{binding, agent, alertname, verdict}`: a counter of votes cast (a change is one
  more vote under its new verdict). The alert name is the trigger's `alertname`, kept only in the name shape; the
  session origin records the bounded source and subject that caused the thread (a `botMessage` trigger's start reports `botMessage`, D41, and a `personMessage` trigger's `personMessage`, D51), while the feedback adapter maps the
  `botMessage` source, the `alertmanager` source of sessions created before D41, and `legacy` values migrated from the older schema to alert attribution.
  A subject from another source is generic metadata, so the label is `none` for an answer or `unknown` for an investigation. A Binding has at most
  100 names in a process, then `other`.
- The pilot exit decision (D33) is computed from the rows, not the metric (owner, 2026-10-05): each investigation
  counts once, useful when most of its investigation votes say Useful (a tie is not useful); "rated" means at least
  one vote. The query is in `docs/reference/stored-data.md`.

## 9. State

| Table | Key | Purpose |
|---|---|---|
| `events` | event ID | Durable inbound queue with processing status. Built for the webhook; since D39 nothing writes to it |
| `outbox` | outbox ID | Intended Slack posts and their resulting message refs (8.6) |
| `sessions` | conversation key | `contextId`, current task ID, binding, generic origin source and subject, agent at creation, the bot's mention, or since D51 the person's message of a `personMessage` trigger, whose turn began the task (`turn_mention`, since D49), last activity (expires at `threadTTL`; deleted 90 days later, with its replies, interactions, presses and outbox rows) |
| `trigger_threads` | binding, key hash | The thread of each key of a Binding's chat triggers (8.2): its thread, when it opened, was last seen and closed, and when its cooldown ends. The key is stored only as a hash. Swept hourly |
| `trigger_runs` | connection, channel, alert or mention ts (`session_thread_ts` holds the session's thread on a mention's row, since D49, and on a person's message's, since D51, and only there) | The starts of a Binding's chat triggers (8.2): one row for each alert message that started an investigation or that a limit stopped, with the window of the digest it belongs to. Kept 24 hours |
| `interactions` | interaction ID | Kind, request, state, answer, decider, timestamps. The request is stored normalized (invisible characters deleted) and with the agent's secrets redacted (hint, question text, tool arguments), except a question's choices; request and answer are cleared 25 hours after the decision (7 days for an answer not yet delivered to the session). The row stays until its session is deleted (below). |
| `reply_queue` | session, sequence | Thread replies waiting for the active task to finish. Text is cleared on delivery; a reply undelivered for 30 days whose session has no active task is dropped, text cleared. |
| `feedback` | session, turn, Slack user | Verdict, kind (investigation or answer), alert name, agent, binding, timestamps. Kept (not deleted with its session) |
| `audit` | sequence | Append-only record of events, agent calls, decisions. Append-only except for a purge of entries older than `AGENTKOURIER_AUDIT_RETENTION` (default `keep`: never purged; otherwise at least 24h). |

Retention (hourly, leader only): a session, and the rows of `reply_queue`, `interactions`, `interaction_presses` and `outbox`
that belong to it, are deleted when its last activity is older than its Binding's `threadTTL` plus 90 days, unless it holds work
as listed in 8.2 (a task older than that horizon is ended first, counted as `stale_tasks`); only rows already settled (delivered, decided, posted or abandoned) are deleted. `feedback` is kept until the
pilot's review (D33). The counts are in `agentkourier_retention_removed_total`. Kept with no rule yet: the outbox rows of a digest or
a root post (a role the store accepts and nothing in production has ever posted), and a notice posted into a thread after its session was deleted.

- **SQLite** (default): single replica, PersistentVolume, WAL mode.
- **Postgres**: required for more than one replica.
- **Choosing.** The store is Agent Kourier's own setting, not a resource: it is process-wide, and a reload cannot swap a database
  under a running broker. `AGENTKOURIER_STORE` is `sqlite` (default; `AGENTKOURIER_DB_PATH`) or `postgres`, and with Postgres
  `AGENTKOURIER_POSTGRES_DSN_SECRET` is `namespace/name/key` of the Secret that holds the DSN, read through the same Secret caches as
  every other Secret (D15, section 10). The DSN is never logged, shown in an error, `/readyz` or a metric; an unreadable or empty
  Secret fails the start. Agent Kourier cannot see its replica count, so R7 is enforced by the Helm chart, which refuses more than one
  replica with SQLite. With Postgres the replicas elect a leader (section 11, D37): `AGENTKOURIER_LEASE_NAMESPACE`,
  `AGENTKOURIER_LEASE_NAME` and `AGENTKOURIER_POD_NAME` say where the Lease is and who the replica is, and
  `AGENTKOURIER_LEASE_DURATION`, `AGENTKOURIER_LEASE_RENEW_DEADLINE` and `AGENTKOURIER_LEASE_RETRY_PERIOD` set its timings (15 s, 10 s, 2 s).
  There is no election with SQLite.
- **Choosing a config route (built, CK-8 and CK-10).** Which
  resources a broker serves is also its own setting (D50): `AGENTKOURIER_CONFIG_SOURCE` is
  `files` (the default, and the meaning of unset), which reads `AGENTKOURIER_CONFIG_DIR`, or `crds`, which reads the three kinds from the
  cluster. An unknown value fails the start; so does `crds` with the CRDs not installed. The two are never merged and there is no
  fallback: CRs in a cluster are ignored by a broker on `files`, and a config directory is ignored on `crds`. `crds` requires
  `AGENTKOURIER_CHAT_CONNECTION=<namespace>/<name>`, and the broker owns only the Bindings whose `connectionRef` names that
  connection; if that connection is missing or invalid at start the broker does not start, and while it runs it keeps the last good one, and its Bindings with it (D50). The broker has no kubeconfig option on either route: it reaches the cluster through its in-cluster credentials only,
  because a kubeconfig on a workstation can name any cluster and Agent Kourier reads Secrets. The route is chosen at start; a reload
  cannot switch it. A change to the config is checked every 10 s once the broker can see it; for files that is after the kubelet has updated the mounted ConfigMap, and the chart's default values roll the pod on a change instead. The interval is not a setting.

## 10. Security

| Concern | Control |
|---|---|
| Bot message authenticity | A bot's message counts only through a `botMessage` trigger that names the sender by the ID and kind the platform reports (on Slack, the bot ID and kind `bot`), never by display name (D36, D42). Several senders can share one bot ID (an incoming webhook that carries Alertmanager, Grafana and a heartbeat), so `match` and `exclude` narrow what counts, and anyone who can post as that bot can start investigations, held to the trigger's limits, when it has any. The message is untrusted text (R2). Since D49 any bot or webhook that can post in a bound channel can start a turn by mentioning Agent Kourier, held to fixed limits, unless the Binding sets `chat.botMentions: none`. |
| People's message authenticity | A `personMessage` trigger takes a message from any person who can post in the channel, with no check of who wrote it beyond the platform's user ID, which attributes the turn (8.5) and authorizes nothing, so it is as open as the channel: the Binding's identity has only the permissions every member of the channel is trusted with, a person of another workspace in a shared channel is such a member, and the message is untrusted text (R2). The trigger's limits bound how many starts, and so how many first turns, a flood of top-level messages can cause (D51). They do not bound the turns that follow: a mentioned reply in a report's thread is a turn no limit counts, as a person's reply in any thread Agent Kourier owns and a person's mention are, one at a time in each thread, so the model quota and pages of a member who keeps asking are bounded by the channel's membership and the agent's own quotas, not by the trigger. A start that a limit stops is audited under the person who posted it. `match` and `exclude` read the raw text and are noise filters, not access control: a zero-width character inside a word gets past an `exclude`. |
| Pilot environment | The kagent 1.0 alpha install holds production read credentials. Agent Kourier reaches it only through a verifying front door; NetworkPolicies restrict the controller port to that door and kagent's own components, and fence the kagent UI to its own verifying proxy (the UI's nginx relays `/mcp` and `/api` to the controller). The pilot cluster's CNI must enforce NetworkPolicy, or none of these fences exist; whose nginx forwards `/mcp` and `/api` with `Authorization` intact (D32). The agent's credentials are read-only. |
| Paging path | Agent Kourier is not an Alertmanager receiver and is on no alert route. It only reads what Alertmanager already posted to Slack, so it cannot sit in the paging path and its outage loses no page (D39, which replaces D22's `continue: true`). |
| Slack authenticity | Socket Mode, the only mode served today, uses the app token. HTTP mode (Phase 4, D40) will verify the signing secret with a timestamp check. |
| Backend trust | kagent's controller port (8083) trusts identity without verifying it: in insecure mode via `X-User-Id`, and in OIDC mode by decoding the JWT without checking its signature (a forged `alg: none` token was accepted in WP-01). It also takes the acting user from `X-User-Id` or `?user_id=` whenever `X-Agent-Name` is present, even with a valid token (WP-03). Agent Kourier must therefore call a verifying front door (oauth2-proxy or agentgateway) that validates the Binding's token and strips `X-Agent-Name`, `X-User-Id`, `X-Share-Token` and `X-Kagent-Insecure-Runtime-Identity`, never 8083 directly. The chart's UI nginx already strips both in trusted-proxy mode (source). A NetworkPolicy limits 8083 to that front door and kagent's own components (UI, Substrate egress for TaskStore traffic), and a second policy fences the UI (8080) to its own oauth2-proxy, because its nginx relays `/mcp` and `/api` to 8083 with `Authorization` intact. That UI proxy must not accept the Binding's audience; otherwise the Binding token is valid through a second, wider door (WP-01b removed `oidc-extra-audience: agent-kourier-binding` for this reason). |
| Binding identity scope | Each Binding identity gets only the permissions every member of its channel is trusted with. Separate Bindings, not one shared identity, for channels with different trust levels. |
| Secrets | Read from Kubernetes Secrets by reference. Never written to CRD status, logs, or the audit table. An agent's tool arguments, hint and question text are normalized and redacted before a request is stored; a question's choices and a person's answer are stored as given until the interaction is cleared. Text written to logs and to the audit table is normalized and redacted the same way. **One watch per Secret (D34, D50).** Agent Kourier holds one informer per Secret the config references, selected by `metadata.name`, in place of one per namespace. A reload starts the informers of the Secrets it adds, and once it publishes a snapshot it stops those the snapshot no longer names; a reload that fails keeps the last good snapshot's informers and leaves its own to the next reload. A turn keeps the Binding of the snapshot it began under, so a read of a Secret that a reload dropped follows it again, on demand, for as long as the turn needs it (a stream that retries, a pause that waits for a person's answer); that informer lasts until the next reload. This needs a live API and a Role that still grants the Secret: if the Role is revoked or the API is out meanwhile, a turn still reading it gets an error, where a namespace-wide watch would have served its cache. Two things follow. A reload that adds a Secret in a namespace the broker may read works with no restart. And RBAC can name a Secret (`resourceNames`) instead of a namespace. Kubernetes authorizes list and watch by `resourceNames` when the request carries the matching name field selector; this was measured on a kind cluster (v1.37.0) with an informer under a Role that names one Secret: it syncs, relists with its selector and follows writes, and a list or watch without the selector, and a Secret the Role does not name, are forbidden. The chart's namespace-wide Roles (`rbac.secretNamespaces`) keep working on both routes (`crds` is built, D50). With `config.source: crds` the chart's Role of a namespace names the Secrets it can see (`resourceNames`: those of its `config.*` values and the Postgres DSN's, and `rbac.secretNames`), unless the namespace is in `rbac.secretNamespaces`; Secrets of the teams' own Bindings are granted by the teams, with a Role of their own bound to the ServiceAccount, since the chart cannot see them. The semantics were measured through the chart's own Role, as the broker's ServiceAccount, on Kubernetes 1.30.13 and 1.37.0 (a `list` and a raw `watch` carrying `metadata.name` are allowed for a named Secret; without the selector, for a Secret not named, and `get` are forbidden). A Secret always lives in the namespace of what references it. The routes differ (`crds` is built, D50) in what a Secret the broker may not read does: with `files`, as before, it fails the start, and a reload fails and keeps the last good config; with `crds` it makes the Binding's credentials unreadable and the prober says so, and the rest keep serving. A Secret that the API server denies and that never synced does not make `/readyz` fail: on `files` such a Secret fails the start or the reload before the broker follows it for good, and on `crds` it is the Binding's to report. Only the broker's own Secrets, the store's DSN and the connection's tokens, are fatal at start on both routes (`crds` is built, D50); a running connection keeps the tokens it has. **Who can have a Secret sent where.** A Binding or an AgentBackend names Secrets only in its own namespace (`tokenSecretRef` and `valueSecretRef` have a name and a key and no namespace), and the broker sends a Binding's token, and an AgentBackend's header values, to the `url` of the AgentBackend, which the writer of that AgentBackend chooses; the prober sends them too, to fetch the agent card, with no Slack traffic. So whoever may write both a Binding and an AgentBackend in a namespace A, or an AgentBackend in A that a served Binding uses, can have any Opaque Secret of A that the broker may read sent to a URL they choose, and that right is in effect the right to read what the broker can read in A. Narrower: a writer of Bindings alone in A can name any key of any Opaque Secret of A that the broker may read as the Binding's token (`tokenSecretRef` has a name and a key, and nothing checks what the key is) and have it sent, as the token, to the URL of an existing AgentBackend that allows A, a URL someone else chose; and the writer of an AgentBackend receives the token of every served Binding, of any namespace that it allows, that uses it. An AgentBackend that no served Binding uses is not probed or called. A Binding is served, and so is probed and called, only if its ChatConnection is in its namespace or allows it (`allowedNamespaces`). Narrow per-Secret RBAC (`resourceNames`) is what limits it. It holds on the files route for whoever edits the files. **CMA caller tokens (D58).** A team's caller token lives in an Opaque Secret in its namespace, which its Binding's `identity.tokenSecretRef` names and which the team grants the broker with a Role of its own; the add-on reads no Secret, only the token's SHA-256 digest in the team's `ClaudeManagedAgent`. A digest is readable by whoever can read the object, so it is not a secret, and a weak token behind it can be guessed offline (R20). |
| Tenancy | Namespaced Bindings with explicit `allowedNamespaces` on shared resources. A broker's RBAC on the three kinds is cluster-wide, so a broker a team runs is not confined to its namespaces (Q11). **CMA add-on (D57, D58).** A team's `ClaudeManagedAgent` lives in its namespace, which another team cannot write; the add-on serves it only when the operator's allowlist lets that namespace name or reference each of its CMA IDs, so a team can never attach another namespace's allowed vault. Each agent is a caller and store owner of its own: a token of team A at team B's path fails B's digest check (401), even through an AgentBackend team A writes for B's URL, and no task, context or session crosses owners. A team that copies another's digest into its own object only lets the other team's token reach its own agent. **References (D58).** The ID behind an `agentRef` or an `environmentRef` is an annotation that its namespace writes, so it is trusted only as a claim: first come, first held, per ID, across every namespace of the cluster, whether or not the allowlist names the namespace, and kept in the add-on's store. The right to write the provider's `Agent` or `Environment` objects in a namespace is therefore the right to claim for it, and an `environmentRefs` grant trusts whoever writes the named object. The operator's literal list overrides every claim. A refusal names the field and never the ID or its holder. What a referenced agent may do is bounded at the workspace check by model and MCP server host only (R22). The add-on's ClusterRole lets it list and watch every team's objects (digests and CMA IDs) and the provider's two kinds, which its workspace key already exceeds. Teams on one add-on share its one Anthropic workspace, and with it billing and rate limits; the add-on bounds each agent's running turns, and a team may bound its own agent's turns in spend and time (`spec.turnLimits`), but nothing bounds a team's use of the workspace as a whole. |
| Spend | Per-trigger rate limit, concurrency cap, and daily cap on the investigations a trigger starts, for every `botMessage` and `personMessage` trigger, which must set limits (8.2, D41, D51); an explicit `maxRunsPerDay: 0` lifts the daily cap only. |
| Audit | Every event, agent call, and approval is recorded with identity. Subject to retention (`AGENTKOURIER_AUDIT_RETENTION`; kept for ever by default). |

## 11. Operations

- **HA.** Two replicas on Postgres, active/passive. A Kubernetes Lease picks the leader, which runs
  all of Agent Kourier's work: Socket Mode, session runners, the outbox, sweeps and digests. The standby
  serves health and metrics and waits. A takeover is a restart to the new leader: the same recovery
  runs. Every write transaction checks the leader's epoch in Postgres and fails if it is stale, and
  a leader that loses its lease or a write to a stale epoch exits at once (D37). A leader whose
  lease was not renewed within its renew deadline (it was paused) refuses every write to the chat
  from then on and exits, so a paused, deposed leader cannot finish a stream it had open; each
  Slack call, or agent send, already in flight when the pause began (one for each concurrent writer)
  can still happen once more, and S16 measures it. The new leader renders a recovered task under the
  turn the session recorded for it, which ends and replaces a stream the old leader left open.
  Active/active (workers on all replicas) is deferred until one replica's throughput is not enough.
- **Observability.** Prometheus metrics: intake (`agentkourier_intake_total`), trigger
  decisions (`agentkourier_trigger_decisions_total`) and the starts a limit stopped
  (`agentkourier_trigger_limited_total`); agent
  call latency and errors; stream reconnects; approval outcomes; Slack API errors; and, for
  `chat.threadReplies: mention` (D38), `agentkourier_thread_unmentioned_total{binding}` (replies ignored for want
  of a mention) and `agentkourier_thread_context_total{binding,outcome}` (what a mentioned turn's thread read
  came to: `read`, `empty`, `cut`, `failed` or `unsupported`); and, for `chat.mentions` (D48),
  `agentkourier_mentions_total{binding,outcome}` (`made`, `undeclared` or `capped`).
  OpenTelemetry traces with the trace context passed to the backend. Structured logs.
- **Packaging.** Pilot: a single Deployment with a mounted config file and a
  PersistentVolume for SQLite. After hardening: a Helm chart containing RBAC, an optional
  NetworkPolicy and, optionally, the CRDs (D50).
- **Config route and CRDs (built, CK-10; default amended 2026-11-06, owner decision: `config.source` defaults to `crds`, an unset `config.source` reads as `files`, and an unset `crds.install` follows the route).** As built, the chart's default values rendered what they always had, with the config in a ConfigMap, and with `config.source: files` they still do: all seven values
  files of `charts/agent-kourier/ci` render objects identical to release 0.1.6's (its stamped version and image apart), and `AGENTKOURIER_CONFIG_SOURCE`
  is added to the Deployment only for `crds`, so the pod's template and `checksum/config` do not move. The CRDs are generated from the API types
  (`make crds`) into `charts/agent-kourier/files/crds`, and `templates/crds.yaml` renders those files as they are, in the chart's `templates/` and
  not its `crds/` (D50), with the chart's labels and `helm.sh/resource-policy: keep`; the files carry the annotation
  `agentkourier.dev/schema-sha256` (their SHA-256 without that line), which `make crds` adds. They render only when `crds.install` says so, which was off by default, since an installer limited to one
  namespace cannot create CRDs; a platform team can install them separately, so the choice of source (`config.source`, `files` or `crds`) is a second,
  independent value. With `crds` the chart renders the `config.*` values as custom resources instead of the ConfigMap and its mount (and refuses
  `config.existingConfigMap`, which nothing would read), sets `AGENTKOURIER_CONFIG_SOURCE=crds` and `AGENTKOURIER_CHAT_CONNECTION` (from
  `config.chatConnection`, or the one entry of `config.chatConnections`), and no longer rolls the pod on a config change, since the broker reloads
  custom resources in place. It renders the custom resources only when `.Capabilities.APIVersions` has `agentkourier.dev/v1alpha1`, because a CRD
  and its resources in one release's first apply fail, and otherwise fails with what to do (D50 (3), measured). The broker compares the CRD's `schema-sha256`
  annotation with the hash it was built with, after Bootstrap and then every minute (D50, built in CK-10: a mismatch warns when a CRD's result changes to it, so
  again after `unknown` and back, and sets `agentkourier_crd_schema_state`, which goes to `unknown` in an outage, so that an alert on `mismatch` resolves and fires again, an absent annotation is `unannotated` and no fault, an unreadable CRD is `unknown`, and nothing stops the
  broker; the hash is generated into `api/v1alpha1/crd_schema_hashes.go` by `make crds`, which also writes it into the CRD files, and tests hold
  both, and what the chart renders, to the files). It states which files were applied and is not proof of what the API server serves.
- **RBAC for CRs (built, CK-10).** With `crds` and `rbac.create` the chart adds a ClusterRole `<fullname>-<namespace>-crs`, bound to the ServiceAccount,
  that reads (`list`, `watch`) `Binding`, `AgentBackend` and `ChatConnection`, patches `bindings/status`, and gets the three CRDs by name for the
  schema-hash check, and grants nothing else; it renders only with `crds`. The reads are `list` and `watch` and not `get` as this section first
  said: `internal/config/crsource` never issues a `get` (its informers list and watch). The one `patch` on `bindings/status` is all a server-side
  apply of the status needs: measured as the ServiceAccount on Kubernetes 1.30.13 and 1.37.0, an apply to `/status` succeeds with it (no `create`,
  `update` or `get`), and an apply to the main resource is forbidden. A cluster-wide read is a default taken at sign-off and reversible; a namespace
  list instead would bring back the restart problem that one watch per Secret removes (10). The Secret Roles are as in section 10: with `crds` they name
  the Secrets. **The minimum for CR mode is Kubernetes 1.33 (owner, 2026-11-04, replacing the 1.30 of the review of the CEL rules):** 1.33 is the
  first minor tried on which a `/status` write of a stored-invalid Binding ratchets (D50 (2), corrected: refused on 1.30.13, 1.31.0, 1.32.0 and 1.32.5,
  accepted with a warning on 1.33.1, 1.35.0 and 1.37.0; 1.33.0 and 1.34 were not tried). The chart checks it only with `crds`, from
  `.Capabilities.KubeVersion` (which Helm sets from the cluster on `helm install`, measured: Helm 4.3.0 on kind 1.32.0 refused with `the API server is v1.32.0`; `helm upgrade` by Helm's documentation, not measured; a
  render that is given none gets Helm's own default, so `helm template` is given `--kube-version`), and a vendor suffix such as `v1.33.2-gke.1`
  passes; the ConfigMap route has no minimum (a render of it on Kubernetes 1.20 is tested), and a chart `kubeVersion` would bind it too, so the
  chart does not set one. `make crd-corpus` passed on 1.30.13 and on 1.33.1, with the same counts on both, when the corpus held 133 valid and 153 invalid
  entries. On 2026-11-07 it passes on 1.33.12 with 138 of 138 valid entries accepted, of 207 invalid entries 186 refused, 19 left to the broker
  and 2 not sent to an apiserver (the counts of D50 (2)), and 0 violations in 6000 variations. The
  CI job runs it on the kind tiers' node image, 1.37.0.
- **Migration, either way (built, CK-10; the how-to is `docs/how-to/migrate-config-source.md`, CK-12).** Each step is a working install: CRDs installed with the source still `files`
  (`crds.install=true`), so they are inert; then the source `crds` with `crds.install` still true (a release without it no longer holds the CRDs
  in its manifest, so no later chart upgrade changes them: `helm get manifest` goes from three CRDs to none, measured), with the same `config.*`
  values rendered as custom resources (a hand-managed ConfigMap's files are already valid manifests); and back to `files` as a rollback, with the
  same values: `config.chatConnection` and `rbac.secretNames` are ignored with `files`, not refused, so an operator rolling back in an incident is
  not stopped by the chart. That rollback needs the config to be in values or in a ConfigMap: with the config held only in custom resources (hand-applied, or a team's), `config.source=files` alone renders an empty ConfigMap and the pod exits 2 (`v1 serves exactly one ChatConnection, and the config has 0 []`; run in CK-12), so the Bindings that the CR route accepted are put into a ConfigMap first (one refused entry fails the whole file config at start, exit 2, and `dry-run` does not check references or channel claims) and named with `config.existingConfigMap`; a Secret outside the release namespace needs a grant there, a Role the team keeps or `rbac.secretNamespaces` listing the release namespace as well (that list replaces the release-namespace fallback; with only the team's namespace the pod exits 3), and `rbac.secretNames` is ignored with `files`. The ConfigMap returns from the values (a ConfigMap named by `config.existingConfigMap` was never touched), custom
  resources applied by hand stay in the cluster unread, and the ones the chart rendered stop being rendered, so Helm deletes them (measured, D50
  (3)); the CRDs alone carry `helm.sh/resource-policy: keep`, and the same values render the custom resources again. `--reuse-values` from release
  0.1.6 works: the chart reads the values it adds (`crds`, `config.source`, ...) as unset when they are missing. A reinstall under another release
  name or namespace is refused over the kept CRDs; the ways on are `crds.install=false`, or annotating the three CRDs with the new
  `meta.helm.sh/release-name` and `meta.helm.sh/release-namespace` (both when the namespace differs; measured), and never deleting a CRD, which
  deletes every team's resources. Names and namespaces stay the same, so session keys, audit entries and message IDs survive. A custom resource
  needs its namespace to exist, which a file does not.
- **Network path.** Alertmanager does not reach Agent Kourier (D39); it posts to Slack.
  Agent Kourier serves nothing that Alertmanager or Slack calls in Socket Mode: its only
  listener is the health and metrics port (`/healthz`, `/readyz`, `/metrics`). It calls Slack,
  the backend, the Kubernetes API, with Postgres the database and, when an OTLP endpoint is
  configured for tracing, the collector (OTLP over HTTP). During the pilot Agent
  Kourier runs alongside the kagent 1.0 alpha install.
- **Failure behavior.** If the backend is unreachable, Agent Kourier retries with backoff; the
  first failed send is retried silently (the first call of a new pod can fail where the next
  works), and if the retry fails too it posts a visible notice in the thread. After 15 minutes (`sendGiveUp`) the turn fails with a notice and the queue
  moves on. An agent that answers the send with a JSON-RPC error before it names a task (other than `-32004`, which waits, and `-31403`, which fails at
  once) is retried the same way, but the third such answer for a turn fails it without waiting for `sendGiveUp`; the notices then say that the agent
  answered with an error, never its text, and the turn's outcome is `agent_error` and not `unreachable`. A queue, a session or a Binding that cannot be
  read when a turn is taken up is read again with the backoff, and a turn that failed and cannot be marked delivered is marked again with the backoff, and
  not sent again; neither has an end, and the thread is told nothing of it. Events are never dropped silently.

## 12. Phases

| Phase | Scope | Exit criteria |
|---|---|---|
| 0. Pilot environment and spike | Stand up a pinned kagent 1.0 alpha in OIDC mode behind a NetworkPolicy, with a read-only investigation agent holding production read credentials. A2A client spike: send, stream, reconnect, ask-user and nested HITL, service-token auth, busy-session rejection. Slack streaming limits. | The agent answers a question about production over A2A with a Binding service token. Q1 to Q3 answered. |
| 1. Chat | Resource Go types with a file loader, Slack Socket Mode, @mention and thread replies, reply queue, live output, ask-user interactions, outbox, SQLite store | Two different users hold one multi-turn conversation that survives an Agent Kourier restart. An ask-user question is answered from Slack. A crash-during-post test produces no duplicate messages. |
| 2. Alerts | `botMessage` triggers (8.2) that read the message Alertmanager already posts to Slack: a trigger written in full for Alertmanager's receiver (D41), a thread under each alert with a cooldown per key and notes for repeats and resolves, rate limit, daily cap, digest line, the prompt template with the alert in the untrusted block, feedback buttons. Built as CT-1 to CT-7b; the webhook receiver was dropped (D39) | A firing alert produces one thread; repeats add a note to it; replies continue the session. A 50-alert burst yields capped investigations and one digest line, not 50 messages. Votes are recorded. |
| 3. Pilot | Four weeks, one team plus the platform Binding. Feedback dashboard. Weekly review of not-useful investigations. | Go or no-go recorded against D33 (section 13) |
| 4. Hardening (if go) | CRDs beside the ConfigMap route, with `Binding.status` written by the elected leader and no separate controller (D50); Postgres, HA, HTTP mode, DMs, Helm chart. These add back the fields that wait for them (D40): `ChatConnection.spec.slack.mode` (owner, 2026-11-15; named `spec.mode` before) and `signingSecret`, `ChatConnection.spec.directMessages`, and `Binding.status`. Move the backend to production kagent at 1.0 GA and retire the pilot install. | Two replicas pass a failover test with no lost or duplicated events |
| 5. Tool approvals | Bind the first write-capable agent. R1 is decided (2026-10-11, option 2 reconfirmed 2026-10-13): `approverGroups` is implemented. Approval buttons, timeout, audit, and the `toolApprovals` and `approverGroups` API fields are live. | A gated tool call is approved and denied from Slack, both audited, and R1 has a recorded decision |
| 6. OSS readiness | Docs, generic `a2a` dialect conformance tests, ax example (reference agent and AX kind tier shipped) | A non-kagent A2A agent works with no code changes |

### 12.1 Testing strategy

Every behavior in the exit criteria is proven end to end in a local kind cluster, with
simulated alert messages and a simulated Slack, before it reaches the pilot.

| Tier | Runs | Contents | Purpose |
|---|---|---|---|
| Unit | Every change | Go tests, no cluster | Logic, parsing, state transitions |
| E2E fast | Every change that touches a flow | kind; real Alertmanager (prometheus-operator); fake Slack; stub A2A agent; Agent Kourier; a sink receiver | Agent Kourier's flows, quickly and deterministically |
| E2E full | Phase gates, and when the kagent pin changes | kind; Agent Substrate (gVisor); pinned kagent 1.0 alpha; `kagent-dev/mockllm` as the model; Dex for OIDC; fake Slack; Alertmanager; Agent Kourier | Real kagent behavior: session ownership, busy rejection, HITL payloads, OIDC service identity |
| E2E AX | When the AX launcher or generic A2A changes | Separate kind cluster with AX, Substrate, Gateway, two launcher replicas on Postgres, fake Slack and a deterministic runner | Slack round trip and history, capacity and cancellation, failure, deadline, cleanup and stream recovery. |
| Live smoke | Pilot start, manually | Pilot environment, real Slack sandbox workspace | Things fakes cannot prove: Slack rate limits, real rendering |

Components:

- **Simulated alerts.** An alert is posted to the fake Slack's incoming-webhook endpoint as a
  bot, the way Alertmanager's Slack receiver posts it, and goes through the whole trigger path
  of 8.2 (S14, S15, S17). What a real Alertmanager renders from the receiver's template is
  exercised in the sandbox (CT-7a, CT-7b), where a kind cluster's Alertmanager posts through a
  real incoming webhook into a real channel.
- **Sink receiver.** A second webhook receiver on every test route, built to prove D22: an
  alert still reaches it while Agent Kourier is down. D39 removed Agent Kourier from
  Alertmanager's routes, so there is nothing left for it to prove. The kind tiers still deploy
  it, and their Alertmanager, as a routing check, until the owner decides to remove them.
- **Fake Slack.** A Go server implementing the Web API methods Agent Kourier uses and a Socket
  Mode WebSocket, plus a control API for tests to act as users (mention, reply, click,
  submit) and read what Agent Kourier posted. Agent Kourier points at it through slack-go's API URL
  option. Built from response fixtures captured against real Slack in Phase 0.
- **Stub A2A agent.** A scripted A2A server that replays scenarios, including kagent's
  HITL extension payloads, from fixtures captured against real kagent in Phase 0. The
  full tier catches drift between the stub and real kagent.
- **Deterministic model.** `kagent-dev/mockllm` (Apache-2.0), the scripted
  OpenAI-compatible server kagent uses in its own E2E suite. It returns fixed text and
  tool calls, including ask-user calls, so full-tier runs cost nothing and are
  repeatable.
- **AX fixture runner.** A deterministic command writes the AX goal to the output file, exits
  with a nonzero status, or waits for the test to exercise cancellation, deadlines or reconnect.
  The runtime uses the actual AX Gateway and TLS, with sandbox debug disabled and no model key.
  See `hack/kind/ax/README.md`.
- **Fault injection.** A build tag compiles hooks into test images only, for example
  crash-after-post for the outbox test (8.6). Production images do not contain them.

## 13. Success criteria

**Pilot go/no-go (D33).** At the end of four weeks, continue only if both hold:

- At least 50% of rated investigations are rated useful, with at least 20 rated, so
  the decision does not rest on a handful of votes.
- Engineers other than the pilot owner reply in investigation threads without being
  asked, in at least a fifth of investigation threads. (Threshold proposed; confirm at
  pilot kickoff.)

Otherwise stop, or re-scope using the not-useful ratings by alert name.

**Engineering criteria.**

- ~~Alert received to root message posted: under 5 seconds at p95.~~ **Void (D39):** Agent Kourier posts no root message for an alert; the alert's message is Alertmanager's. No replacement is set yet; whether to set one (for example alert message to the first post in its thread) is the owner's call at H-31.
- An Agent Kourier outage causes no missed alert notification.
- No duplicate agent runs for one alert key inside its cooldown (8.2).
- No lost events across an Agent Kourier restart.
- Adding a chat platform requires implementing `chat.Platform` in its own package,
  passing `chattest.Conformance`, and adding it to the broker's platform factory. It
  changes no package except the adapter and the broker, whose factory names it: a lint rule
  denies every other package the Slack adapter and its client library. Adding an alert
  source that posts to a chat channel is a `botMessage` trigger in the Binding, written in full (D41), and touches no router, session, or store code.
- Moving to a new kagent API revision changes the dialect package only.

## 14. Risks

| # | Risk | Severity | Mitigation |
|---|---|---|---|
| R1 | **Any channel member can approve write actions** (D13), and the backend sees only the Binding identity (D14). No named human is accountable at the backend before a change is made. | High | The Phase 5 implementation supports optional approver groups. Empty means any member of the Binding's channel may approve. A Binding with `toolApprovals: true` and no group loads, with a logged warning. The groups gate tool approvals only, not ask-user answers, and an approver must be in a group, a channel member and not a bot. The backend still sees only the Binding identity (D14); the audit row is the accountable record. **Residual risk:** a Binding with no group still lets any channel member approve a write action, and the backend cannot tell who. Direct pinned-kagent evidence and the broker full-tier suite with fake Slack cover a two-tool approval with one approved and one denied call; only the approved tool executes (2026-10-14). |
| R2 | **Prompt injection through alerts.** Labels and annotations are attacker-influenced text that reaches an agent with tools. | High | Untrusted-data delimiting, the sender-ID check (D36), rate limits. During the pilot the agent is read-only, so the impact is limited to data disclosure in the investigation channel. The same holds for a bot message a `botMessage` trigger accepts (D36): the whole message always goes in the untrusted-data block after the instruction text, never where a template would put it, and a value extracted from it reaches the instruction part only after a character check; a value that fails it refuses the render. The message's fields have their secrets taken out before they reach the agent. A person's message that a `personMessage` trigger takes (D51) is the same text in the same block. A bot's mention (D49) is the same text in the same block, with the thread so far, and a crafted alert can get one agent to mention another, which then wakes within its limits, so the fixed prompt tells it to check before it acts. |
| R3 | **kagent 1.0 is alpha.** Five alphas shipped in nine days. Paths and HITL payloads may change. | High | All kagent specifics live in the dialect. Pin a tested alpha. Contract tests run against the pinned version. |
| R4 | Anything that reaches kagent's controller port can claim any identity: `X-User-Id` in insecure mode, an unverified JWT in OIDC mode, and in OIDC mode `X-Agent-Name` plus `X-User-Id` or `?user_id=`, which selects the acting user even with a valid token (WP-03: oauth2-proxy forwards them). | High | Agent Kourier talks only to a verifying front door (oauth2-proxy or agentgateway) that strips `X-Agent-Name`, `X-User-Id`, `X-Share-Token` and `X-Kagent-Insecure-Runtime-Identity`; NetworkPolicies restrict port 8083 and fence the UI relay. Proven in the full tier (WP-01b, WP-01c): `verify.sh` shows tokens forged from a real token (payload altered; `alg: none`) and a foreign-audience token are rejected at the front door; A2A, HITL headers, and SSE work through it; path traversal (`..`, `%2F`) is refused; a canary shows the controller still accepts a forged token on `/mcp`; and pods spoofing the trusted labels from other namespaces are refused. Proven for the header path (WP-01d): through the door, B's valid token with `X-Agent-Name` plus `X-User-Id` or `?user_id=`, in any case, gets `-31403` on send, stream, `GetTask`, `SubscribeToTask` and `CancelTask`, and a bogus `X-Share-Token` is dropped, while the same spoof works at 8083 (canary) and the Binding's own send, SSE and `GetTask` still work. The `X-User-Id` and runtime-identity strips are defence in depth (config and source; no observable while `X-Agent-Name` is stripped). The pilot door must use the same config (WP-05). The risk stays High: the controller is unchanged, only mitigated. |
| R5 | No stream replay in kagent. Text produced during a disconnect may be lost from the live view. | Medium | Reconcile from `GetTask` on reconnect and render the final task output. |
| R6 | Slack rate limits on message edits under many concurrent streams. | Medium | Per-message throttle, global limiter, fall back to `final` output under pressure. |
| R7 | SQLite limits the default install to one replica. | Low | Documented. Postgres path for HA. |
| R8 | DMs (Phase 4) have no channel to scope access. | Low | Membership check against the default Binding's channel, when DMs arrive. Today the Slack adapter drops DMs, so none reaches a Binding. |
| R9 | kagent ships a native broker or `WebhookTrigger` (#2185, and the redesign mentioned in #2261), overlapping Agent Kourier. | Medium | No maintainer progress on #2185 yet. Watch both. If one lands, Agent Kourier keeps the alert-to-thread mapping and backend neutrality, and consumes kagent-triggered sessions instead of starting them. |
| R10 | klaus-gateway generalizes and adds alert ingress, overlapping Agent Kourier. | Low | Track it. Agent Kourier's differentiators are alert-to-session threads and backend neutrality. |
| R11 | **The pilot install holds production read credentials** on alpha software, and kagent's TaskStore trusts an unsigned identity header from agent actors (kagent #1660), so a compromised actor can act as another identity inside kagent. | High | Read-only credentials only; the verifying front door; NetworkPolicy; a pinned alpha; nothing in the pilot environment that isn't needed; torn down at the end of the pilot or at 1.0 GA. Revisit if kagent fixes #1660. |
| R12 | **Sparse or biased feedback.** Few votes, or votes only on bad answers, skew the go/no-go. | Medium | Minimum of 20 rated investigations. Weekly review. Engagement is measured alongside ratings. |
| R13 | **kagent 1.0 GA slips or changes shape**, stranding Agent Kourier on an alpha. | Medium | The pilot is explicitly disposable. Changes stay in the dialect. The go/no-go is about value, independent of GA timing. |
| R14 | ~~A team forgets `continue: true`, putting Agent Kourier in its paging path.~~ **Void (D39):** Agent Kourier is no longer an Alertmanager receiver, so no route to it exists. | Dropped | Nothing to check. Agent Kourier only reads what Alertmanager already posted to Slack, so it cannot sit in the paging path. |
| R17 | **A malformed HITL reply wedges the kagent task** in `WORKING` (WP-02: an empty answer list or a wrong request id; still `WORKING` after 20 s, and every send to the session, including a new turn, gets `-32004`). `CancelTask` recovers it; other recovery is untested. After an Agent Kourier crash, a wedged task is indistinguishable from a long-running one. | Medium | The dialect validates answers before sending (6.3); on `-32603` from an answer, Agent Kourier cancels the task and tells the thread; a maximum WORKING age (`maxWorkingAge`, default 1 h, measured on Agent Kourier's clock from the later of the task's status timestamp and the last new progress Agent Kourier saw for it (new text, a new tool call, a state change or a live working update; a replayed snapshot, or a working update that opens a stream and repeats the last, is not progress), so recent progress never looks wedged; with no timestamp, from that last progress or the stream loss). Agent Kourier's record of recent progress is in memory, so after a restart the age falls back to the status timestamp: a healthy task that has streamed for longer than maxWorkingAge since entering WORKING is cancelled at recovery (accepted limit; a restart-surviving progress signal such as kagent's per-artifact `timeline-position` is on the backlog) cancels a WORKING task as wedged at restart reconciliation, after a lost stream and when an answer gets `-32004`; it never cuts a live stream, which the inactivity watchdog covers. Consider an upstream issue. |
| R18 | **kagent has two agent runtimes that validate differently.** WP-02 measured the Go ADK runtime only. From alpha5 source (not measured), the harness runtime (`go/harness/runtime/a2a/executor.go`, `validateRequest`) refuses a plain user message unless it has exactly one text part. | Medium | Attribution goes into the first text part (8.5, WP-25c). The dialect's wire-shape tests pin the single-text-part shape. Measure against the harness runtime before any pilot agent uses it. |
| R19 | **kagent 1.0 cannot run on a cluster that does not serve the pod-certificate APIs.** kagent 1.0.0-alpha5 runs every session as an Agent Substrate actor, and Substrate 0.3.0-alpha1's chart requires the `ClusterTrustBundle`, `ClusterTrustBundleProjection` and `PodCertificateRequest` feature gates and the `certificates.k8s.io/v1beta1` API. Through Kubernetes 1.36 these are beta and off by default. Kubernetes 1.37 makes them GA in `certificates.k8s.io/v1` with the gates locked on (KEP-4317, KEP-3257), but Substrate 0.3.0-alpha1 calls ClusterTrustBundles through `v1beta1` only, so a 1.37 cluster still needs `--runtime-config=certificates.k8s.io/v1beta1=true`. Managed EKS sets neither feature gates nor runtime config; there the chart installs cleanly and every Substrate workload fails to start (kagent #3071). Found 2026-10-07 on a 1.35 cluster with the gates off. The kind tiers turn them on (`hack/kind/full/kind-config.yaml`), so no tier showed it. | High | Check the target cluster before any kagent 1.0 install (WP-50b): `kubectl api-resources --api-group=certificates.k8s.io` must list `clustertrustbundles` and `podcertificaterequests`, and `kubectl api-versions` must list `certificates.k8s.io/v1beta1`. Where they cannot be enabled (EKS through 1.36 at least), the pilot needs another cluster or a backend without Substrate through the generic `a2a` dialect (Q8). Unverified: whether Substrate 0.4.0-alpha1, kagent main's pin, moved to the `v1` APIs. |
| R20 | **A weak caller token behind a readable digest.** A `ClaudeManagedAgent`'s `callerTokenDigests` can be read by anyone who can read the object, and a short or guessable token can be found from its SHA-256 offline; the add-on cannot tell a weak token from its digest (D58). | Medium | The docs and the CRD's field description require a random token of at least 32 bytes (`openssl rand -hex 32`). A digest reaches one agent only, and that agent's path only. Rotation is two-step (add the new digest, change the Secret, remove the old). OIDC callers would remove the risk but need the broker to send a minted token, a broker change (Appendix B). |
| R21 | **The CMA add-on archives an agent it made by mistake.** An archive is final, and the leader archives defined agents on its own (D58). | Medium | Only agents tagged with this install (the CRD's UID); only with a synced informer cache and a successful listing; only after two sweeps at least 60 s apart agree; never on an allowlist or cap refusal, which keeps the agent. A re-created CRD leaves the old install's agents, counted in `agentkourier_cma_foreign_agents`, never archived. A duplicate from a lost create response is the one archived, never the agent the owner is served on. |
| R22 | **A reference reaches an agent its team should not have, or keeps a team from its own.** A namespace that may write the provider's objects can carry another team's agent or environment ID before the add-on has seen the owner's object: it then holds the ID, or no one does (D58). With `ownEnvironmentRefs: true` in its entry, a namespace that may write an `Environment` can run its agents in any environment whose ID nobody holds and the allowlist does not list. By the provider's README, whoever may create its objects with a ClusterProviderConfig can act on that configuration's whole workspace: adopt any agent by its ID, the add-on's own included, change it and its `kourier_owner` tag (the tag read in the provider's source, not tested), and archive it by deleting the object; the add-on decides only what it serves. The workspace check bounds a referenced agent's model and MCP server hosts only: not its built-in tools, skills, execution identity or speed, nor the sub-agents of a multiagent agent the operator lists; an edit that breaks a bound is served until the next read, about 5 minutes later; and a listed ID can be named in `agentId`, which is not read at all. The `kourier_owner` check compares namespace names and not installs, and claims are per store, so two clusters on one workspace do not keep their namespaces apart. | Medium | The operator lists a contested ID in `agentIds` or `environmentIds`, which overrides any claim, and lists an agent's ID only for a team trusted with any model and MCP server on it. The right to write the provider's kinds is given as the API key would be, or the platform team writes them; the provider's repository has an admission policy that keeps tenant namespaces off a ClusterProviderConfig. A tie is refused, never guessed, and the status says so. Without `agentReferences` a namespace uses no `agentRef`, without `ownEnvironmentRefs` it uses no `Environment` of its own, and a multiagent agent needs its ID listed. Clusters that share a workspace need distinct namespace names, or a workspace each. An admission policy on the provider's `Agent` can bound what the check does not read. The reference page names each of these. |
| R23 | **A local server with credentials behind it.** `agent-kourier ui` serves on `127.0.0.1`, where any program of the computer and any page of another site in the same browser can send it requests, and with `--secrets` it reads Secret files and sends them to an agent (D61). The page's origin also admits `localhost:<port>`: a person who types `localhost` where another local user has bound `[::1]:<port>` gives that server the origin and its session storage, the token included. The agent check shows the agent's own words, its card's name and what a failure's cause quotes of its answer, so an agent that rewrites a credential the check sent it (encodes it, or sends it in parts) can have the rewritten text shown when it has no shape the redaction knows. | Medium | Loopback only, over IPv4, with no flag to change it; the printed and opened address is `127.0.0.1`. A 32-byte token per run in the fragment, which a browser does not send and the page takes out of the address bar; never on a command line; required in a header on every API call and compared in constant time. `Host` exactly the server's own (DNS rebinding), any other `Origin` refused, JSON bodies only, bounded; a policy of the page's own origin with no inline script. The agent check exists only with `--secrets` and `--agent-url`, calls that loopback URL alone whatever the set says, and the engine (`tryout.CheckAgent`) clears the agent's words of every value it read. It keeps them apart from the names in a cause, which it does not clear, so that the page is not told whether a name its files chose is a Secret's value. |
| R16 | A crash between `chat.startStream` returning and Agent Kourier recording the stream's ts leaves a duplicate message and an orphaned stream (8.6 step 6). | Low | ts recorded immediately; window is one local write. WP-04 checks whether startStream accepts metadata, which would close it. |
| R15 | ~~kagent 1.0 needs Agent Substrate with gVisor, which may not run in kind on Docker Desktop for Mac.~~ **Resolved by WP-01:** the full tier runs on macOS on Apple silicon (arm64; gVisor uses the systrap platform, no KVM), about 1.9 to 2.1 GiB idle, up in about three minutes (148 to 180 s measured). amd64 and Linux are expected from kagent's own CI but not measured. Off kind, the cluster must serve the pod-certificate APIs (R19). | Low | Pins matter (kagent 1.0.0-alpha5, Substrate 0.3.0-alpha1). |

## 15. Open questions

| # | Question | Resolve in |
|---|---|---|
| Q1 | ~~Does the A2A Go SDK support negotiating the kagent HITL extension?~~ **Resolved (WP-02):** through a2a-go v2.6.0 with `a2aext.NewActivator`, the structured payload arrives; a2a-go v2.6.0's `a2aext.NewActivator` sends `A2A-Extensions` when, and only when, the agent card lists the URI; without the activator, or with a card listing no extension, no header is sent and no payload arrives (measured with controls; matches `a2aext/activator.go`). Payloads are untyped, so Agent Kourier defines its own structs. Pass the full `.well-known/agent-card.json` URL to `agentcard.Resolve`, and override the card's in-cluster URL with the front door. | Phase 0 |
| Q2 | What are the rate limits of `chat.startStream` and `chat.update` under many concurrent threads? (Method choice resolved in 8.3.) | Phase 0 |
| Q3 | How does kagent 1.0 OIDC mode authenticate a non-human service identity, and what claim becomes the session owner? **Answered (WP-02, WP-03):** kagent has no notion of a service identity. The session owner is a string from the token: the `userIdClaim` claim (`email` in the pilot), else `sub`. Through the front door with real Dex tokens, a second identity gets `-31403` on send, stream, `GetTask`, `SubscribeToTask`, `CancelTask` and `ListTasks` by `contextId`, including while the task runs. An unfiltered `ListTasks` lists only the caller's tasks. The same email with a different `sub` owns the same sessions. A token without `email` passes the door and is owned by its `sub`, so it and the same user's `email` token cannot touch each other's sessions: a Binding's token must carry the same owner claim on every mint. This isolation holds only while the front door strips `X-Agent-Name` and `X-User-Id` (R4). | Phase 0 (closed; door fix WP-01d) |
| Q4 | Final API group name ~~and project license~~ for the OSS release. **License resolved (owner, 2026-10-05):** Apache-2.0 (`LICENSE`). | Phase 6 |
| Q6 | Is one Binding per channel too restrictive for teams wanting several agents in one channel? | Pilot review |
| Q7 | ~~Which team runs the pilot, and which alerts (by name and severity) are routed first?~~ **Resolved (owner, 2026-10-05):** the owner's production critical-alerts channel; anyone in it rates; the owner reviews weekly for four weeks; first alerts `KubePodCrashLooping`, `KubePodNotReady`, `KubeContainerWaiting`, `TargetDown`, `KubeContainerOOMKilled`. | Before Phase 2 |
| Q8 | Where does the pilot kagent install run, ~~and how does production Alertmanager reach Agent Kourier over TLS~~ (void, D39: Alertmanager posts to Slack, not to Agent Kourier)? The cluster must serve the pod-certificate APIs that Substrate needs (R19). | Phase 0 |
| Q10 | How does Agent Kourier obtain and refresh the Binding's OIDC bearer token? A token stored in a Secret expires (Dex: 24 h) and needs external rotation; alternatively Agent Kourier holds client credentials and mints tokens itself (client-credentials grant; see Q9). Also: Agent Kourier needs Secret VALUES (Slack tokens, header values, identity credentials, and, before D39 dropped the webhook, webhook tokens), but the WP-21d resolver returns key names only by design. | **Resolved by D34.** |
| Q9 | Which OIDC provider issues Binding service tokens? It must support the client-credentials grant (Dex does not); otherwise a static service user with the password grant, which is weaker. Client-credentials tokens often lack an `email` claim. The front door accepts one with no configuration change (`oidc-email-claim` is not needed), and kagent then owns sessions by `sub` (WP-03, measured). From source only, for H-02 to check against the real provider: the token must be a signed JWT (an opaque access token fails at the door and at kagent); `aud` must contain the door's client ID or an `--oidc-extra-audience` (`--oidc-audience-claim` selects `azp` if the provider puts the client there); `email_verified: false` is refused unless `--insecure-oidc-allow-unverified-email` is set; the issuer must match discovery. | Phase 0 (H-02) |
| Q11 | A broker a team runs for its own failure domain (D52 keeps it possible) is not confined to its namespaces: the CR source watches `metav1.NamespaceAll`, and the chart's ClusterRole grants `list`/`watch` on the three kinds and `patch` on `bindings/status` cluster-wide. Is an opt-in namespace-scoped watch (one informer factory per listed namespace, an AgentBackend outside them watched alone by name as Secrets are, per-namespace Roles and no ClusterRole, the CRD schema check reporting `SchemaUnknown` on a 403 as it does today) worth building, and does a `resourceNames` Role authorize a by-name informer on a CR kind as it does on Secrets? | When a team asks for its own broker |

Q5 (queue rate-limited alerts) was resolved in v0.3 by D26: digest line, no queue.

## Appendix A: Research sources

Verified 2026-09-29.

- kagent: https://github.com/kagent-dev/kagent. Docs on main:
  `docs/architecture/a2a-gateway.md`, `a2a-transports.md`, `go/api/a2a/hitl.go`,
  `design/EP-476-OIDC-Authentication.md`, `design/EP-1270-scoped-authorization.md`.
  Issues #475, #2185, #2261, #2853. PRs #1017, #2741.
- kagent related: https://github.com/kagent-dev/khook,
  https://github.com/kagent-dev/a2a-slack-template
- google/ax: https://github.com/google/ax. `README.md`, `DESIGN.md`, `docs/concepts.md`,
  `docs/networking.md`, `docs/roadmap.md`, `pkg/apis/v1alpha1/ax.proto`.
  Issues #27, #128, #376, #394, #430.
- Adjacent: agentgateway, HolmesGPT, Robusta, Keep, Botkube, k8sgpt, Hermes Agent.
- Added in v0.2: https://github.com/giantswarm/klaus-gateway (README; issue #350
  documents kagent refusing a second user's turn in a session),
  eliasecchig/a2a-gateway, gke-labs/kube-agents `a2a/gateway`,
  zanglang/kagent-slack-bridge. kagent PR #2987 (session share expiry, open).
- Added for 2.3: klaus-gateway `docs/kagent-a2a.md` and `docs/deployment.md` and its
  contributor list; kagent PR #1017 review comments; kagent issue #475;
  https://github.com/apexlnc/kslack.

Not verified: the kagent roadmap project board, and whether push notification delivery
works in kagent 0.10.x. The kagent.dev docs site returned errors, so content was read
from the `kagent-dev/website` repository instead.

## Appendix B: Review history

### v0.1 judge review (2026-09-29)

An independent agent scored v0.1 against three criteria:

| Criterion | Score |
|---|---|
| Adaptability | 5 |
| Fit | 4 |
| Filling a needed gap | 5 |
| Overall | 5 |

Findings and their resolution in v0.2:

| Finding | Resolution |
|---|---|
| kagent refuses turns from a non-owner identity, breaking shared threads and approver-identity approvals | D14 revised to per-Binding service identity (8.5) |
| HITL model covered tool approval only; kagent also has ask-user and nested | `Interaction` type with three kinds (6.2, 8.4) |
| Free-text answer fallback is rejected by kagent's validation | Restricted to the generic `a2a` dialect (6.3) |
| No behavior for a reply while a task is running | D21 reply queue (8.2) |
| klaus-gateway missed as prior art; "no maintained Slack integration" overstated | 2.1 prior-art table, D20 positioning |
| `promptTemplate` coupled to the Alertmanager payload | Templates run over normalized `AlertEvent` (6.2, 7) |
| Identity assumed kagent insecure mode | `Dialect.Authenticate` covers OIDC bearer tokens (6.2, 7) |
| `chat.startStream` needs a recipient user in channels | Alert threads use `chat.update` (8.3) |
| Issue #2261 cited as open; ax approval concept missed | Corrected (2) |
| ChatPlatform had no inbound path for interactions | `Run` delivers interaction callbacks; `RenderInteraction` added (6.2) |

### v0.2 grilling session (2026-09-29)

Four rounds of adversarial questions against v0.2. Findings and resolutions:

| Finding | Resolution |
|---|---|
| Agent Kourier could sit in the paging path: an outage would lose a page | Additional receiver with `continue: true`, dedicated investigation channel (D22) |
| No concrete first agent; approvals were being built with nothing to gate | Read-only investigation agent (D23); tool approvals to Phase 5 (D25) |
| Spec targeted kagent 1.0 only, but production runs 0.10.x, so Agent Kourier had no real users | Separate pilot kagent 1.0 alpha install, fed by production Alertmanager (D24) |
| Per-alert "not investigated" messages would flood the channel in an alert storm | Digest line per window (D26) |
| Nothing measured whether investigations help | Feedback buttons (D27) and a pilot go/no-go (D33) |
| 24h idle timeout silently dropped context for later replies | 90-day thread mapping, resume the same session (D28) |
| Per-Binding webhook paths needed platform-owned Alertmanager changes, defeating self-service | Team `AlertmanagerConfig`, token in the Binding's namespace, `AlertSource` removed (D29) |
| Four CRDs and a controller before the first Slack message | Same types, file loader until hardening (D30) |
| Rate limit alone allowed about 720 runs a day per Binding | `maxRunsPerDay` (D31) |
| Pilot install would hold production credentials with kagent's default no-auth mode | OIDC mode plus NetworkPolicy (D32; corrected after WP-01 to require a verifying front door) |
| At-least-once queue plus non-idempotent Slack posts could duplicate messages | Outbox with Slack message metadata reconciliation (8.6) |
| Team `AlertmanagerConfig` routes only see their own namespace's alerts | Platform Binding with a central route for cluster-level alerts (7) |

### Direct webhook dropped (2026-10-10)

The owner decided that the Binding's `alerts` field, a per-Binding Alertmanager webhook, is too tied to
Alertmanager. The field is removed, and the direct path is dropped for good, not deferred (D39). Alerts reach a
Binding only through `chat.triggers`, where a `botMessage` trigger reads the message Alertmanager already posts
to Slack (D36, 8.2); alert-specific behaviour lives in a preset and a prompt template. Nothing was built of the
receiver itself: the Alertmanager adapter and the webhook server (WP-40, WP-41) were never dispatched. What changed in
this document:

| Earlier text | Now |
|---|---|
| D22 (additional receiver, `continue: true`), D29 (team `AlertmanagerConfig`, webhook token), and the webhook parts of D8, D9, D10 and D31 | Marked superseded by D39; the rows stay as history |
| Section 7: the `alerts` block, `status.webhookPath`, the `AlertmanagerConfig` example, the webhook-path, namespace-matcher and `continue: true` rules, the webhook token Secret | Removed. A rule says that Alertmanager's routing decides what reaches a channel and the trigger's `match` and `exclude` decide what starts an investigation |
| 6.1 diagram: the Alertmanager webhook arrow and the Event queue box; the Router, its policy and the Config loader | Redrawn. The Alertmanager arrow and the Event queue box are gone, Ingress feeds the Router directly, and the Router matches triggers. The Event queue row of the components table says why it is not drawn |
| 6.2 `AlertAdapter`, `AlertEvent`, "Four Go interfaces" | Removed; three interfaces. The trigger's view of a message (8.2) is what a prompt template sees |
| 8.1 (webhook flow: bearer token, `groupKey` dedup, root message update, `messageId` from `startsAt`) | Rewritten as the Slack-sourced flow: a thread under the alert's own message, a note for a repeat and for a resolve, the limits and digest of 8.2, `messageId` from the alert message's ID |
| 8.2: limits defined as "the shapes of `alerts.rateLimit` and `alerts.maxRunsPerDay`" | Defined where they are used |
| Section 9: `alert_groups`, `run_counters`, and the webhook counter in `trigger_runs` | Neither table was built; `trigger_threads` (migration 0013) is listed. `events` is marked as unwritten |
| Section 10: webhook authenticity, and the paging path as `continue: true` on every route | A bot-message authenticity row; the paging path holds because Agent Kourier reads Slack and is on no Alertmanager route |
| R14 (a team forgets `continue: true`), the 5-second root-message criterion, Q8's TLS path for Alertmanager | Void |
| Phase 2 (section 12), simulated alert webhooks, and the sink receiver of 12.1 | The Phase 2 row is what CT-1 to CT-7b built; the simulated alert is a bot message posted to the fake Slack; the sink has nothing left to prove |

The rows of the v0.1 and v0.2 tables above are not edited; where they name the webhook, D22 or D29, this entry
supersedes them.

### Fields that work (2026-10-10)

The owner decided that the API carries only fields that work, and that a planned feature's fields land with the
feature (D40). Five fields were in the types and did nothing, or did the wrong thing, so they are removed until
their phase: `Binding.spec.interactions.approverGroups` (validated, never read), `Binding.spec.interactions.toolApprovals`
(`false` denied a tool-approval pause; `true` left it unanswered, with an error in the log, because nothing renders a tool approval until Phase 5), `ChatConnection.spec.directMessages` with `defaultBindingRef`
(a direct message is dropped by the Slack adapter and the intake routes by channel only), `ChatConnection.spec.mode`
with the `signingSecret` Secret key (only Socket Mode is served), and `Binding.status` (never set). Phases 4 and 5
and their designs are unchanged. What changed in this document:

| Earlier text | Now |
|---|---|
| Section 7: the `mode`, `directMessages`, `toolApprovals`, `approverGroups` and `status` lines of the examples, and the rule for `directMessages.defaultBindingRef` | Removed from the examples and the rules. One table after the examples says which field arrives with which phase and what happens today |
| Section 7: `signingSecret` as a key of `credentialsSecretRef`; "a second Binding for the same channel is rejected with a status condition" | The keys are `botToken` and `appToken`. A second Binding is a load error that names both Bindings, because the file loader has no status (D30) |
| G2, D16, D17, D25, D30 | A note on each that the DM, HTTP mode, tool-approval and status parts arrive in their phase (D40). The decisions are not rewritten |
| 6.1 and the config loader row; 8.2 DM row and the mention rule of D38; 8.4 opening; section 10 Slack authenticity; section 12 Phase 4 and 5 rows; R1 and R8 | Each keeps its design and says what happens today: DMs dropped, only Socket Mode served, every tool-approval pause denied, no status. The Phase 4 and 5 rows name the fields they add back |

The rows of the v0.1 and v0.2 tables above are not edited; where they name these fields, this entry and D40 qualify
them.

### R1 decided (2026-10-11)

The owner took the R1 decision, optional approver groups: `Binding.spec.interactions.approverGroups` is added in Phase 5, with
`toolApprovals` (D40). Empty means any member of the Binding's channel may approve. A Binding with `toolApprovals: true`
and no approver group loads, with a logged warning. The groups gate tool approvals only, not ask-user answers, and an
approver must be in a group, a channel member and not a bot. The backend still sees only the Binding identity (D14);
the audit row is the accountable record. The residual risk stays in R1: a Binding with no group still lets any channel
member approve. Neither field is in the types yet and every tool-approval pause is still denied; this entry records the
decision, not a change in behaviour. What changed in this document:

| Earlier text | Now |
|---|---|
| D13, D25, D40, and the `approverGroups` row of the section 7 table | `approverGroups` lands in Phase 5 unconditionally, no longer conditional on the R1 decision; D13 says approval is narrowed to the groups when a Binding names any |
| 8.4 opening and step 3, and the Phase 5 row of section 12 | The opening names both fields as Phase 5 additions that are not in the types yet; step 3 adds the group check for a tool approval in Phase 5; the row says R1 is decided and drops the condition |
| R1 | The decision, its date and the residual risk |

The rows of the tables above are not edited.

### Tool approval implementation recorded (2026-10-13)

The Phase 5 implementation is present for the `kagent-v1` dialect. `Binding.spec.interactions.toolApprovals` and
`approverGroups` are API fields with validation and loader wiring: approvals default to a dialect denial, while an
enabled approval is shown in Slack and checked against channel membership, bot status and any configured groups.
The prompt uses redacted literal arguments, the decision is audited before it is sent under the Binding identity, and
timeouts deny through kagent. A pinned kagent 1.0.0-alpha5 run emitted one two-tool pause; approving `add_numbers` and
denying `check_status` completed the task and only `add_numbers` executed. The broker full-tier suite with fake Slack
passed on 2026-10-14, covering audited approve/deny, timeout, authorization, mixed decisions and stale presses.
The complete fast suite also passed; R1 option 2 remains recorded.

What changed in this document:

| Earlier text | Now |
|---|---|
| D13, D25, D40, the section 7 approval rows and R1 | They describe the fields and policy as implemented, including the no-group warning, group gate, `denied_not_approver` result and the residual risk when no group is configured |
| Section 6.2 and section 8.4 | The platform contract includes `IsInAnyGroup`; the approval prompt, fixed denial, audit, timeout and first-complete behavior are specified against the current code |
| Phase 5 exit row | The pinned kagent two-tool observation and passing broker full-tier suite with fake Slack are recorded; the original audited Slack approve/deny exit criterion is preserved |

### Trigger presets removed (2026-10-15)

The owner decided that a trigger preset hides too much behind one word and does not carry to a second chat platform
(D41). The `alertmanager` preset is gone: Alertmanager's Slack receiver is a `botMessage` trigger written in full, from
the example the docs carry. Without the preset's defaults a `botMessage` trigger must set `limits.rateLimit` and
`limits.maxRunsPerDay`, so a trigger is no longer unlimited by omission; an explicit `maxRunsPerDay: 0` is still no cap.
A config that sets `preset:` fails strict decoding. Every trigger start now reports source `botMessage`; the feedback
adapter keeps accepting `alertmanager` for sessions stored earlier. What changed in this document:

| Earlier text | Now |
|---|---|
| D31 and D39 | Each gets a pointer to D41; the preset sentence of D39 says the behaviour lives in the trigger and its prompt template |
| 6.2, last sentence of the alert-source paragraph | A second source is a trigger written in full |
| Section 7: the sample Binding's `preset: alertmanager` with per-field overrides, and the paragraph on the preset's title shape | The sample trigger is written in full with explicit limits; the paragraph states the title-shape requirement for the documented example |
| 8.1 step 3, the `.Link` remark, the `maxIdle` and limits paragraphs of 8.2 | They refer to the documented example's key, template, cooldown and limits |
| 8.2 `limits` bullet and the preset bullet | Limits are required on a `botMessage` trigger; the bullet on presets and their field-by-field overrides is replaced by one on a trigger written in full |
| Section 10, Spend | Every `botMessage` trigger has limits; "one with neither a preset nor `limits` is unlimited" is removed |
| Section 12, Phase 2 row; section 13 extensibility; the origin-source sentence of 8.7 | No preset; a new alert source is a trigger written in full; the origin source is `botMessage` |

The earlier entries of this appendix are not edited; where they name a preset (the 2026-10-10 entry does), this entry supersedes them.

### Platform-neutral API before release (2026-10-15)

The owner decided that the API should take a second chat platform without breaking a Slack Binding (D42), and that
what would be breaking later is changed now, while nothing is released. Four changes: `from.botId` becomes `from.id`
plus an optional `from.kind` (default `bot`); the trigger fields `attachmentText` and `titleLink` become `body` and
`link`; the API no longer defaults the acknowledgment reaction (the platform does); and the agent contract names the
platform (`platform` in `agentkourier.dev/actor`, and a `[<Platform>: …]` prefix that is still `[Slack: …]` on Slack).
Two conventions are recorded with nothing built for them: a `ChatConnection` keeps credentials in
`credentialsSecretRef` with keys fixed per platform and non-secret settings in a `spec.<platform>` block, and doc
comments say "the platform's ID (Slack: `C…`)". A config that sets `botId`, `attachmentText` or `titleLink` fails strict
decoding. What changed in this document:

| Earlier text | Now |
|---|---|
| D36 | "Matches the bot by ID" is "matches the sender by ID and kind", with a pointer to D42; the rest of the row stands |
| Section 7: the sample Binding's `from.botId` and `match.titleLink`, the receiver-match sentence, and the Secret keys rule | `from.id` and `match.link`; the keys of `credentialsSecretRef` are fixed per platform and a platform's own settings go in `spec.<platform>` |
| 8.1 step 2, the trigger table row for other bots, and 8.2 `chat.triggers` | The trigger names a sender by `from.id` and `from.kind`, and both must match; the message fields are `text`, `title`, `link`, `fallback`, `footer` and `body`, each defined by what it holds, with the Slack flattening stated; the thread key hashes the sender's ID and not its kind |
| The 8.2 prompt-view paragraph | The `.Link` remark names the field `link` |
| The 8.2 acknowledgment paragraph | The default is `{enabled: true}`; an unset emoji is the platform's own default (Slack: `hourglass_flowing_sand`) |
| 8.2 attribution paragraph and 8.5, Attribution | The actor metadata key `agentkourier.dev/actor` is named, with `platform`; the prefix is `[<Platform>: Name (id) <email>]`; agents read the metadata, not the prefix |
| Section 10, bot message authenticity; R2 | The sender is named by the ID and kind the platform reports (on Slack, the bot ID and kind `bot`); both must match `from.id` and `from.kind` |

The earlier entries of this appendix are not edited; where they name `botId`, `attachmentText` or `titleLink` they are the record of what was then specified, and this entry supersedes them.

### a2a dialect negotiates kagent's HITL extension (2026-10-20)

The owner decided that an `a2a` Binding gets tool approvals and structured questions from an agent whose card lists
kagent's HITL extension (D46). Recorded kagent 1.0.0-alpha5 behaviour is the evidence: the card lists the extension
(fixture card/test-agent), a request with the header gets the structured payload (approval/01), and one without gets
ADK's approval hint as text alone (approval/13). The dialect's unit tests replay those recordings; no kind tier runs an
`a2a` Binding against kagent. What changed in this document:

| Earlier text | Now |
|---|---|
| 6.3 dialect table, `a2a` row | Free-text questions from any agent, plus what `kagent-v1` reads for a card that lists the extension; the notes no longer exclude agents with the extension |
| 6.3, the header paragraph | The `a2a` dialect sends the header for a card that lists the URI |
| 8.4 opening paragraph, the text-replies bullet and the tool-approval bullet | Approvals also on `a2a` with the extension; a question from the extension takes no typed reply; the bullet is named for the extension, not the dialect |
| Section 7, the `toolApprovals` row | The pause it allows is named for both dialects |
| D45, the S11 consequence | Amended by D46: approvals also on `a2a` with the extension |
| 6.3, the paragraph after the ax list | Structured tool approvals need kagent's HITL extension, on either dialect, not kagent alone |

### One approval contract (2026-10-20)

The owner decided that Agent Kourier reads approvals in kagent's HITL extension only, and no framework's own format
(D47), after a survey of how framework A2A servers put a tool approval on the wire; a reader for ADK's native
confirmation, proposed the same day, was withdrawn. No earlier text changed.

### Agents mention declared people (2026-11-01)

The owner agreed the design of issue 120 (D48) after a probe of a sandbox workspace, whose results changed the issue: a
context-block mention registers only in a message with no body, and bare URLs in a reply are already links. A `{{mention:name}}` token was
proposed and dropped, because it would have to be taken out of an append-only stream. The owner also asked that what is not allowed by design
be written down, so D48 and `docs/explanation/security.md` list it. Section 4's paging non-goal gains a sentence. D35's contract now forbids a masked link rather than any link, the Binding example shows
the new fields, and the observability list names the new metric; no other earlier text changed. A turn that failed, was stopped or was rejected mentions nobody, as one cut short does.

### Bots' mentions start turns (2026-11-03)

The owner decided on issue 127 that a bot's mention starts a turn on any Binding with a `mention` trigger, by default, with fixed limits and a
fixed prompt, and that the turn carries the thread (D49). The issue proposed an opt-in trigger with `from` and required limits; the recommendation was to keep it opt-in, and the owner chose otherwise. A sandbox probe showed that a second app receives `app_mention` for `render.MentionMessage` as it stands, so no block reading was needed. What changed in this document:

| Earlier text | Now |
|---|---|
| D36 | A bot's message also counts as a mention; the limits, not this row, stop two bots answering each other |
| 8.2 trigger table and "how a bot message reaches the triggers" | A row for a bot's mention, and a paragraph on it; a bot's message event is never a mention |
| Section 9, `trigger_runs` | The key may be a mention's ts, and `session_thread_ts` names its thread |
| 8.2, what a mention's limits count, and 8.7 | A mention counts as running for its own turn alone, and an alert's run does not count for a mention's; one its session will not take meets no limit; its turn is rated as an answer, not an investigation |
| D49 and 8.2, replies in the thread | A session a mention began takes a person's reply only if it mentions Agent Kourier |
| Section 9, `sessions` | `turn_mention` names the bot's mention whose turn began the task |
| Section 10, bot message authenticity, and R2 | Name the mention path |

### CRDs beside the ConfigMap route (2026-11-04)

The owner decided that Agent Kourier serves its three resource kinds as CRDs beside the ConfigMap route, not instead of it, and that the
ConfigMap route stays the default and fully supported (D50). In CR mode one invalid object does not stop the others; `Default` and `Validate`
stay the only authority, and a CRD's schema is a copy that fails fast; there is no admission webhook, no separate controller and no
controller-runtime; the CRDs ship in the chart's `templates/`. This entry does not decide running without Kubernetes, and D37 is
unchanged. How a GitOps tool applies a CRD and its CRs together, what
`kubectl`, Helm and Argo CD do with an unknown field, whether an informer under a `resourceNames` Role is authorized, and whether CRDs can be
generated from the types at all (`map[MessageField]string`, `metav1.Duration`, the CRD's size against the 256 KiB limit of a client-side
apply) are not measured, and
the text above says so where it depends on them. Nothing is built by this entry. What changed in this document:

| Earlier text | Now |
|---|---|
| D6, D30, D34, D40 | Each gains a dated note and a pointer to D50: CRDs are an optional second route and there is no separate controller; the narrowing to one watch per Secret is decided; `Binding.status` arrives with CR mode; the earlier text stays as history |
| D42 | A note: a removed field fails strict decoding on the file route only, and an apiserver drops it on the CR route |
| D50 | New: the config route, the failure model, one validator, packaging, no webhook, no controller, one connection per broker |
| 6.1, Config loader | Two sources and no separate controller |
| Section 7, the introduction, the `Binding.status.conditions` row and the one-Binding-per-channel rule | Both routes; `Accepted` is added, and a file with `status:` stays refused; the rule is stated for files and for CRs |
| G6; section 9 | G6 names both routes; section 9 gains the choice of config route |
| Section 10, Secrets; section 11, Packaging | One watch per Secret, and what a Secret the broker may not read does on each route; the chart's CRDs, source value, ClusterRole and migration |
| Section 12, Phase 4 | CRDs beside the ConfigMap route, status written by the leader, no controller |

The earlier entries of this appendix are not edited; where they name the controller of D30 they are the record of what was then specified, and this entry supersedes them.

### A person's message starts a turn (2026-11-07)

A `personMessage` trigger starts a turn on a message a person posts at the top level of a bound channel (D51). It was proposed for an incident
channel, where people report problems in plain messages and an agent should read each one without a mention. The turn is the person's, and its
thread takes only mentions and holds no place in the trigger's limits after the first turn, as D49 has it for a bot's mention. It adds no scope or
event the Slack app has not. What changed in this document:

| Earlier text | Now |
|---|---|
| D51 | New: the trigger, its fields, the person's turn, the thread that takes only mentions, the limits, what it never takes, how it meets a mention, and who can start one |
| G2, D17 | Name a person's top-level message among the ways to start a conversation |
| D41, 8.7 | A `personMessage` trigger's start reports `personMessage`; its turn is rated as an answer |
| 8.1 step 4, 8.2 digest line | The line says "messages", whichever trigger took them |
| 8.2 trigger table, the `chat.triggers` paragraph, the paragraph before the bot's mention, the first turn and the limits | A row for a person's message outside a thread, the reply row, three trigger types, limits required on a `personMessage` trigger, a paragraph on the trigger, the person's attribution, and the start's concurrency place |
| D50 | The count of CEL rules |
| Section 9, `sessions` and `trigger_runs` | `turn_mention` and `session_thread_ts` name a person's message too |
| Section 10, People's message authenticity, and Spend; R2 | A row for the new trigger, `personMessage` among the triggers that must set limits, and its text in the untrusted block |

### A personMessage trigger's limits bound starts (2026-11-08)

A review after D51 found that the text said the trigger's limits bound turns, when they bound starts: a mentioned reply in a report's
thread is a turn that no limit counts. The owner chose to say so rather than count the replies, which would have made the thread of a report
the only one whose replies are limited. The review also found that a report a limit stopped was remembered as a duplicate of its own
`app_mention`, which could lose the person's mention, and that a limited report was not audited. What changed in this document:

| Earlier text | Now |
|---|---|
| D51, Limits | The limits count starts; replies in the thread are turns no limit counts; a limited start is audited under the person, once for each window of `rateLimit.per` |
| D51, Never taken | A report is remembered whatever the decision, and a mentioned event of a limited one is still the `mention` trigger's; `match` and `exclude` are noise filters |
| 8.2, the `personMessage` paragraph | The same mentioned event; a limited start is audited; the limits count starts |
| Section 10, People's message authenticity | The limits bound starts, not the turns after; the audit of a limited start; noise filters |

### What Slack sends for a user-token post and Slackbot's posts (2026-11-08)

A probe in the sandbox workspace (`docs/spikes/slack-user-token-and-slackbot-probe.md`) measured senders D51 had assumed. An app that posts
with a person's user token sends its app's bot ID, `app_id` and `bot_profile` on the `message` and the `app_mention`, so the adapter already took
it as a bot. Slackbot's reminders carry the bot ID `B01` in the workspace probed, so they were a bot's posts before and after D51: a reminder that mentions Agent Kourier
is a bot's mention (D49), and a `botMessage` trigger can name `B01`. A Slackbot custom response has no bot ID and is the subtype `slackbot_response`, which the adapter drops. No behaviour changed. What changed in this document:

| Earlier text | Now |
|---|---|
| D51, Slackbot "with no bot ID" | Reminders carry `B01` and are a bot's posts; a custom response is subtype `slackbot_response`; a plain Slackbot post with no bot ID is dropped |
| D51, a user-token post "counts as them when Slack sends no bot ID (not measured)" | Measured: it is a bot's post; a client session token's post would be the person's (not measured) |
| 8.2, the `personMessage` paragraph | The adapter drops a Slackbot post with no bot ID; reminders are a bot's posts |

### Team-owned chat connections (2026-11-07)

The owner asked whether a team can own its `ChatConnection` when it manages its own Slack app. Under D50 (6) it can only by running a broker
release of its own, which turns owning a resource into running infrastructure, couples its CRDs to another release and gives a team's broker
cluster-wide access. The owner chose a broker that serves several connections, team ones admitted by the platform (D52); a per-team broker stays
possible and its confinement is Q11. Nothing is built by this entry. What changed in this document:

| Earlier text | Now |
|---|---|
| D50 (6) | Amended by D52: a broker serves its own connection and the admitted team connections |
| D52 | New: team-owned connections, the admission list, failure isolation, what was rejected |
| D52, amended the same day | The store migration for the outbox and the presses, no hold for a team connection, the bound, `ConnectionNotServed`, the rules across connections |
| Section 7, ownership split | A team with its own chat app owns its connection; the platform's broker serves it |
| Section 10, Tenancy | The cluster-wide RBAC of a broker a team runs (Q11) |
| Section 15 | Q11: confining a per-team broker |
| Its number | D51 while its pull request was open; D52 because `personMessage` merged first as D51. The code's comments of this work move with it |
| D53 | New: an optional own connection; start, failure, rows with no connection, hold, order, chart |
| D50 (6), D52 | Amended by D53: the own connection is optional with an admission list |

### Namespace admission by selector, and all by default (2026-11-14)

The quickest install on custom resources, the team-app layout, still needed a values file whose one line listed the team's namespace, a
platform control that does nothing on a cluster with one broker. The owner chose D54 (issue 260): a label selector beside the list, and every
namespace when nothing is set. What changed in this document:

| Earlier text | Now |
|---|---|
| D54 | New: the selector, its variable and RBAC, live admission, "all" by default, several brokers, consent, chart, what was rejected |
| D53, neither set is a start failure | Amended by D54: neither set serves every namespace |
| D52, the admission list | Amended by D54: a label selector beside it, and all when nothing is set |

### Slack HTTP mode field (2026-11-15)

The owner signed off Slack HTTP mode for Phase 4 and chose where its field goes: `ChatConnection.spec.slack.mode`, in Slack's platform
block (D42), with no apiserver default. The field and the `signingSecret` key are in the types; the broker refuses `http` until the transport
is built. What changed in this document:

| Earlier text | Now |
|---|---|
| D40, `ChatConnection.spec.mode` and the `signingSecret` key wait for Phase 4 | Amended: the field is `spec.slack.mode`, in the types, with `signingSecret`; the broker refuses `http` until the transport is built |
| D42, "Slack has none" (a `spec.<platform>` block) | Amended: Slack's block is `spec.slack`, and the Secret's keys depend on the mode |
| Section 7, the parked-fields row of `spec.mode`, and the Secret keys rule | `spec.slack.mode`, what each mode needs, and what the broker does with `http` today |
| Section 12, the Phase 4 row | Names `spec.slack.mode` |

### Slack HTTP transport (2026-11-15)

The Slack adapter takes Events API and interactivity requests, signed with the app's signing secret, on the broker's chat listener, and
hands them to the same lanes and sink as Socket Mode; the broker no longer refuses `http`. What changed in this document:

| Earlier text | Now |
|---|---|
| D16, only Socket Mode is served today | Amended: both are served |
| D40, the broker refuses `http` until the transport is built | Amended: the refusal is gone; a connection in HTTP mode needs the chat listener, and a team connection that moves between the modes restarts in the new one |
| Section 7, the parked-fields row of `spec.slack.mode`: only Socket Mode is served | Both modes are served |

### The webhook platform (2026-11-18)

The owner chose to rebuild the generic webhook support as a platform of its own, `spec.platform: webhook` with a
`spec.webhook` block, after the `web` platform and its profiles were withdrawn (D42, 2026-11-17). The API is in the types, and
the broker runs a webhook connection on its chat listener at `POST /chat/webhook/<namespace>/<name>`. A broker with no chat
listener refuses one as a wiring error: as its own connection it fails the start, and a team's connection is not started.
What changed in this document:

| Earlier text | Now |
|---|---|
| Section 1, "Agent Kourier has no webhook endpoint of its own (D39)" | Not an Alertmanager receiver; signed JSON webhooks of other services enter through the `webhook` platform (D55) |
| Section 4, chat platforms other than Slack, and the Alertmanager receiver | The `webhook` platform is not a chat platform; Alertmanager is not one of its supported sources |
| D39 | Amended: webhooks of other services enter through the `webhook` platform; alerts still only through `chat.triggers` |
| D42 | Amended: `webhook` is the second platform, with `spec.webhook`, its Secret keys, `webhookEvent`, `output: none` (CRD default still `live`), the channel rule on `spec.chat` and the platform's `ChatPlatformOf` entry; `kourier-v1`, `spec.web` and profiles do not return |
| D55 | New: the webhook platform, its mapping language, step order and answers, self-drop, invalid id fields, a limited event, what was rejected |
| D42 and this section, "the broker refuses a webhook connection as a wiring error until its adapter lands" | The broker runs a webhook connection on its chat listener; a broker with no chat listener refuses one as a wiring error (its own fails the start, a team's is not started) |
| Section 7, the Secret keys rule | Adds the webhook keys, and a rule for a webhook connection |
| Section 8.2, the trigger types, and the thread lifetime paragraph | `webhookEvent`, and a paragraph on webhook events, with the no-replies rule restored for the webhook platform |

### The root of a thread a person's mention opens (2026-11-18)

On Microsoft Teams an alert is a card that Workflows posts, which Teams never sends the bot, so a person's mention in the alert's thread
opened a session whose first turn carried the person's text alone, and the agent never saw the alert. The owner chose D56 ("Root only,
any mode"): such a first turn carries the thread's root, on a platform that declares it. What changed in this document:

| Earlier text | Now |
|---|---|
| D56 | New: the first turn of a session opened inside a thread carries its root where the platform declares it; root only, any mode, once among a person's turns |
| 8.2, the trigger table's "@mention inside a thread Agent Kourier doesn't own" | Its first turn carries the root on such a platform |
| Section 7, Microsoft Teams | Teams carries the root: an alert's card goes with the first mention in its thread |
| 8.2, `chat.threadReplies`, a mentioned turn's context | The first turn of a session opened inside a thread: the root alone, how it is read, what is left out, Slack unchanged |

### One CMA add-on, many agents (2026-11-29)

The CMA add-on served one CMA agent per Deployment, so a second agent needed a second Helm release, which brings a second
broker. Several teams want their own CMA agents on one shared add-on, added from their own namespaces, kept apart, and
changed without a restart. The owner chose a namespaced resource the add-on watches (D57) and one add-on serving many
agents (D58), with an operator allowlist per namespace, caller token digests in the resource, an owner partition of the
store with no schema change, a per-agent turn bound, and the single agent deprecated. On 2026-11-30 the owner made places
at the cap sticky, and put the object's uid in the store owner (`claudemanagedagent:<ns>/<name>/<uid>`) so a re-created
object adopts nothing of its predecessor. Alternatives considered:

| Alternative | Why not |
|---|---|
| A chart release per agent | Brings a broker, an add-on and a store for each agent; a team cannot add one without the platform's release. |
| The broker watches `ClaudeManagedAgent` and pushes it to the add-on | A broker change; couples the broker to one vendor's add-on, against the reason add-ons are components and not backend types; still needs a new channel to the add-on. |
| OIDC callers, with a subject per agent | The broker sends only an Opaque Secret's value as its bearer and mints nothing, so it would need a broker change. Digests reuse the kit's comparison and need no Secret reads, at the cost of R20 and a two-step rotation. |
| A hand-written watch over `net/http` instead of client-go | Re-implements informers' relist and resync; client-go and apimachinery join the CMA module only, at the root module's versions. |
| Sessions kept until the idle TTL on delete or loss of acceptance | A re-created or re-accepted agent would resume its threads, but it costs sandbox storage, and an allowlist slip silently keeps sessions alive; they are archived at once. |
| A per-agent turn bound in the resource | One more field (D40); the bound is the operator's, one value for every agent. |
| Moving a legacy thread to a `ClaudeManagedAgent` with its session | Needs adopting the legacy owner's contexts under a new owner; a moved thread starts a new session instead. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D57 | New: an add-on may own a namespaced resource of its own, with list, watch, status patch and CRD get, never Secrets |
| D58 | New: one CMA add-on serves many agents: `ClaudeManagedAgent`, digest callers, allowlist, sticky cap, uid owner partition, per-agent bound, legacy deprecated |
| 6.3, backends | A Claude Managed Agents paragraph beside AX's |
| Section 10, Tenancy and Secrets | The add-on's resource, its allowlist, its digests and the shared workspace |
| Section 14 | R20, a weak caller token behind a readable digest |

### The CMA agent defined in its resource (2026-11-30)

A `ClaudeManagedAgent` could only name an agent made by hand in the Claude console, so a team's prompt and tools lived
outside review and Git, and every new agent waited on the platform team to allowlist its ID. The owner chose an inline
definition, `spec.agent`, mirroring the Agents API in camelCase, which the add-on's leader creates, tags with the object
and the install (the CRD's UID), keeps in sync (the resource wins, rewritten every 5 minutes) and archives once the object
is gone (two sweeps 60 s apart); the allowlist gains `agentDefinitions` (models and MCP server hosts). Alternatives
considered:

| Alternative | Why not |
|---|---|
| An `installId` setting to tell two clusters' agents apart | A values file copied from one cluster to another makes staging archive production's agents; the CRD's UID needs no setting and is unique per cluster. Cost: re-creating the CRD orphans its agents (counted, not archived). |
| Archive only on the delete event, never by sweep | Safer, but a delete missed while no replica led, or a duplicate from a lost create, would leave agents behind for good. |
| Adopting agents made in the console | The add-on would read an agent it did not make as its own; only agents tagged with its install are ever its. |
| The prompt in a ConfigMap or Secret | A second object to watch and keep consistent; the prompt is a resource field, bounded at 100,000 characters. |
| A Kubernetes-flavoured shape (one toolset object, MCP toolsets folded into servers) | Differs from every Anthropic example; the API's own structure maps one to one. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D58 | A `ClaudeManagedAgent` names an agent or defines one; Consent gains `agentDefinitions`; a defined agent is the add-on's, tagged with the object and the install, written on change and every 5 minutes, archived once its object is gone |
| 6.3, Claude Managed Agents | The add-on also creates, updates and archives the agents it defines |
| Section 14 | R21, an automatic, final archive |

### Try a sample offline (2026-12-02)

A trigger could be checked only by replaying a Slack channel's history with a bot token (the dry run), which covers no
webhook connection, needs a channel that already holds the post, and stops before the first turn. The owner chose a
command of its own that runs one input, a Slack bot's message or a webhook body with its headers, through a Binding on a
laptop, with the code the broker runs at each step and down to the exact first turn, with built-in samples for the
recipes and an opt-in check of the agent card. Alternatives considered:

| Alternative | Why not |
|---|---|
| A `dry-run` flag | The dry run's contract is a channel's history read with a token; `try` reads a file, needs no token and covers webhook connections. |
| Copying the broker's decode, mapping and prompt view into the command | Lower risk now, but the copies would drift from the live path; they were moved or exported instead. |
| A YAML case file for a webhook input | A body's duplicate keys, number literals and depth depend on its bytes; the raw body with `--header` is what the service sends. |
| `--agent-url` to any host | One typo would send the Binding's real credential to a host the config does not name; loopback alone covers a port-forward. |
| Amending D55 for a decode without the signature | The broker still never runs a step after one that ends a request; the offline decode is `try`'s alone, kept off the broker by a lint rule. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D59 | New: `agent-kourier try`, its inputs, the live path it shares step by step, no signature, local files only, no request without `--agent`, the `try/v1` report, its one `outcome`, closes, the expect, and exit codes `5` and `6` |
| 7, the Alertmanager example; 8.2, a known sender | Name `try` for one post and the dry run for a channel's history |

### Per-turn limits and sub-agents on CMA agents (2026-12-05)

A coding agent started by an issue label runs unattended, and nothing bounded a CMA turn in spend or in time: a turn ran
until the session idled, and a stuck or looping agent spent until someone noticed. This entry records the turn limits;
the sub-agents follow in their own change. The owner chose `spec.turnLimits` on the `ClaudeManagedAgent`: `maxListCost`
becomes a CMA session budget raised before each turn to the consumed list cost plus the limit, and `timeout` a wall-clock
timer per turn in the add-on. On 2026-12-06 the owner chose how a session without a budget behaves (it runs uncapped,
logged and counted) and that a removed limit removes the budget. The same day a live run saw CMA refuse a budget
added after a removal with a 400 whose body gave the reason only in the prose of its message, with none of the reason
codes the SDK documents; so on any refusal the add-on reads the session again, and tells a removed budget (the turn runs uncapped)
from a consumed cost that was behind (one more try) by what that read reports. The same run saw CMA take a budget set
at the consumed cost, which the SDK documents as refused; the add-on relies on neither answer. Alternatives considered:

| Alternative | Why not |
|---|---|
| The CMA budget as is, one ceiling for the session's whole life | A long thread would be cut off by what its earlier turns spent; the limit a team sets is for one run. |
| Counting spend in the add-on and interrupting past it | The add-on sees no cost as it happens; CMA stops model requests at the budget itself. |
| `maxListCost` as a number | The CRD's schema tests allow no number type, and a float would round; a decimal string is sent as whole cents. |
| Failing, or re-creating, a session that has no budget | CMA cannot add a budget to a session created without one; failing would break every thread that predates the limit, and re-creating would lose its history. |
| Telling refusals apart by their reason code or message | The refusal seen live carried no code, and its message is prose that may change; the session's state tells the cases apart. |
| A timeout that events reset, as `TOOL_RESULT_TIMEOUT` | An agent that keeps sending events would never stop; the limit bounds the turn's time. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D58 | A `ClaudeManagedAgent` may set `spec.turnLimits` (`maxListCost`, `timeout`): a session budget raised before each turn, a refused raise read again (uncapped if the budget is gone, else one more try), uncapped sessions counted, removal, a per-turn timer, codes `budget` and `timeout`; a change reaches each context's next turn |
| Section 10, Tenancy | A team may bound its own agent's turns; nothing bounds a team's use of the workspace |

### Turn-ending reports for webhook Bindings (2026-12-09)

A webhook Binding posts nothing (D55), so a turn that failed, or whose agent posted nothing on the service, left no trace
where people look: only a log line and `agentkourier_turn_outcomes_total`. An unattended coding agent started by an issue
label made that a gap, since a run that died was found only by someone who went looking. The owner chose a field of the
Binding that the broker serves for any webhook Binding, over a path of the coding agent's own. Alternatives considered:

| Alternative | Why not |
|---|---|
| A Slack tool in each agent | Every agent needs one and its credential; an agent that died, or was never reached, cannot post its own ending. |
| An alert on `agentkourier_turn_outcomes_total` through Alertmanager | Generic text without the agent's final text, and a second path for completed turns. |
| Letting `output: final` post on a Slack thread for a webhook Binding | A webhook event has no Slack thread to post in, and D55's `output: none` is what keeps the service free of the broker's posts. |
| Refusing a Binding whose report's channel another namespace holds | Any namespace the shared Slack connection admits could stop another's webhook Binding by taking the channel it reports to. |
| A post through the session's sink | The sink posts on the Binding's own connection, a webhook one, which sends nothing; the outbox already carries a connection per row. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D60 | New: `chat.report` on a Binding with `output: none`, one outbox post per ended turn in a Slack channel, its content and cut, and its refusals |
| 7, webhook connection | A webhook Binding may set `chat.report` (D60) |
| 7, one channel, one Binding | A report holds no channel, and goes to none that a Binding of another namespace holds (D60) |

### Agents that Crossplane declares (2026-12-08)

A platform that declares its CMA agents and environments with Crossplane's provider-claude-managed-agents had to copy each
ID by hand into the `ClaudeManagedAgent` and the allowlist, and again whenever the provider replaced an agent, while
`spec.agent` has no field for skills or multiagent. The owner chose references: the add-on reads the provider's two kinds
(D57) and follows their external names (D58). Any namespace can write any ID as an external name, so the owner chose a
claim per ID, held by the first namespace seen `Ready` with it, with the operator's literal list above it, and a check of
the agent in the workspace against `agentReferences`. Three rules were added before the release. On 2026-12-08, an
`environmentRefs` entry that names its own namespace is refused, since it would go around the claim. On 2026-12-12, the
check also refuses an agent the add-on made for another namespace, and the legacy agent, unless `agentIds` lists the ID:
neither carries a claim, so another namespace could take it through an object of the provider. On 2026-12-13, the owner
made a reference to an `Environment` of the namespace's own an opt-in, `ownEnvironmentRefs: true`: it had needed no key, so
an upgrade would have let every namespace already in the allowlist run in any environment that nobody holds and the
allowlist does not list. A refusal of one team's double declaration, an `Agent` of the provider on an agent that the same
namespace defines in `spec.agent`, was left out: the docs warn of it. Alternatives considered:

| Alternative | Why not |
|---|---|
| An admission policy on the provider's objects, and no check in the add-on | It sees what the object declares, not what the workspace holds after an edit there, and MCP server URLs come from Secrets it cannot read; every cluster would have to install it. It stays a useful addition (R22). |
| A Composition that writes the `ClaudeManagedAgent` with the ID, with no add-on change | It needs a Composition in every cluster, and the allowlist would still need each new ID by hand, so a replacement still stops the agent until the operator acts. |
| Trust by namespace alone: whatever ID an object in the namespace carries | A team could name another team's agent or environment by its ID in an annotation, and be served on it. |
| The operator grants each `Agent` by namespace and name | The namespace writes the external name behind the granted object, so it grants any ID in the workspace; and every new agent waits on the platform team, which `agentReferences` avoids. |
| No key for an `Environment` of the namespace's own, only the claim | A claim says who came first and not what the operator consents to, and the upgrade would have widened every existing entry without an edit of it. |
| Stopping service while the object is not `Ready` | An object can lose `Ready` while its agent still works, and each time the running turns would fail and the sessions be archived; `Ready` is asked for once, to take an ID. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D57 | An add-on may also read, never write, the kinds of one named external provider that its resource references |
| D58 | `agentRef` and `environmentRef`, exactly one of three and of two; claims, the workspace check, `agentReferences`, `environmentRefs` and `ownEnvironmentRefs`; the reasons `IDClaimed` and `ReferenceNotReady`; `status.environmentId`; what a replacement and an unreadable reference do |
| 6.3, Claude Managed Agents | The add-on reads the provider's kinds and the agents behind references, and stores who holds each ID |
| Section 10, Tenancy | The trust model of claims, and what the ClusterRole adds |
| Section 14 | R22, what claims and the workspace check leave open |

### A local authoring page (2026-12-13, 2026-12-14)

On 2026-12-13 the owner accepted `agent-kourier ui` and host binaries on the release (issue 323). `try` (D59) answers
what one input does with a set of files, but the person still carried each answer back to the file, ran it again after
each edit one input at a time, learned the schema from errors, and on a Mac had no binary to run. In the first-user test
of 2026-12-03, adding one trigger to a copied GitHub recipe took three runs. The owner chose a page served by the binary
on the person's own computer, over the engine `try` already runs, and archives of the binary on the GitHub Release.
Reading a cluster and a dry-run panel were left out; the form edits a Binding only, and a ChatConnection and an
AgentBackend are edited as YAML.

On 2026-12-14 the owner narrowed the agent check to `--agent-url`, which must be a loopback URL. The set in the page is
unsaved text that any holder of the run's token can change through the API, so a check that called the AgentBackend's
own URL would let a token holder send any Secret under `--secrets` to any host, and a confirmation in the page does not
bind the API. The same day the owner accepted a gap in what the check shows: comparing a failure's cause with the values
read from Secrets would tell the page whether a name its files chose is a Secret's value, so the cause is redacted by
the shape of a credential only, and an agent that echoes its bare token in an error can have it shown on the page.
Closing it needs the engine to keep the agent's text apart from the names in a cause (R23). Alternatives considered:

| Alternative | Why not |
|---|---|
| A hosted or in-cluster UI | It would need authentication, tenancy and a place to run; a local page over local files needs none of them, and section 4 keeps a hosted one out. |
| Checks written in the page | They would drift from the broker; the page decides nothing, and its reports equal `try --json`'s. |
| The token in a cookie | A browser attaches a cookie to requests by itself, some of them made by another site's page; a header is set only by the page's own script. |
| The agent check against the AgentBackend's own URL, URLs the directory named at start, or the page's text with a confirmation | Each lets text the page sent choose where a credential goes. |
| No agent check in the page | The check of an agent behind a port-forward is the step after the triggers read right; `try --agent` still covers other addresses. |
| Hiding a failure's cause, or holding the page for the engine change | The cause is what says why a check failed; the gap is stated in the docs and in R23. |

What changed in this document:

| Earlier text | Now |
|---|---|
| Section 4, "A web UI" | A hosted or in-cluster web UI; the local page is D61 |
| D61 | New: `agent-kourier ui`, loopback only, the engine it shares with `try`, what it never does, what protects it, the agent check at a loopback `--agent-url` only, experimental, a private API |
| D62 | New: host binaries for macOS and Linux on amd64 and arm64, the image's binary, a signed checksum file, each binary run on its platform before the Release is published |
| 7, the Alertmanager example; 8.2, a known sender | Name `ui` beside `try` and the dry run |
| Section 14 | R23, a local server with credentials behind it, and the accepted gap in the agent check's cause |

### Warnings for a set that is not finished (2026-12-16)

A review of `agent-kourier ui` as a newcomer reads it found that a set made by an empty start and three adds was called
"No problem" while its Binding's channel was a placeholder and its trigger, with no match rule, took every event. The
broker accepts both. The owner chose warnings that the engine behind `try` reports, so that `try` and the page say the
same, and that never change `try`'s exit code. Alternatives considered:

| Alternative | Why not |
|---|---|
| A check of the page's own | It would drift from the broker; D61 keeps every check in the engine. |
| An exit code for warnings | A change of D59's codes that fails a script or a CI job expecting `0` from a recipe copied as it is. |
| Refusing a placeholder in the broker | The broker accepts the values, and a recipe applied as written would stop loading. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D59 | Warnings: a placeholder value and a `webhookEvent` trigger with no `match`, in `try/v1`'s new `warnings` field and in its text; no change of exit code |

### Kept example events (2026-12-16)

Readings of `agent-kourier ui` found that an event of a person's own, once tried, was lost when the run ended, so nothing
checked it again after the next change. The owner chose to keep such events, with the outcome they should come to, in
the set's directory, in the format of the built-in samples, and to check them with `try` so that CI can. Alternatives
considered:

| Alternative | Why not |
|---|---|
| A directory beside `--config` (as recipes keep `evals/` beside `kourier/`) | `kubectl apply -R` stays clean, but the page would write outside `--config` (D61), and `try` would need a second flag. Inside, the docs say `kubectl apply -f` without `-R`. |
| `--sample <name>` extended to kept events | Cheaper, but CI would loop over them in a shell. |
| A format of their own | Two sets of rules and limits for one kind of input; in the samples' format a kept event can become a built-in one unchanged. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D59 | Kept example events: `examples/` in the set's directory, the samples' format, `try --examples`, the `try-examples/v1` report, the `example` expect source, and its exit codes |
| D61 | The page reads, runs, keeps, keeps again and removes kept example events, with the expectation from the engine's report; a save writes `examples/` with the set, all or none, follows no link there, and deletes a removed kept event's file, its one deletion |
| D61 | Triggers move up and down in the form by a proven edit, and the kept example events of their Binding follow them |
| D59 | A warning's `reason` says which it is, `placeholder` or `catchAll`, so that the page counts the placeholders left to fill without reading the warnings' words; `try`'s text says a trigger "matches" an input where it said "takes" |

### An event of a new kind reaches its trigger (2026-12-17)

Readings of `agent-kourier ui` followed a person adding a trigger for a GitHub release to the GitHub recipe: the release was
dropped `no_thread` before any trigger saw it, since the recipe's thread is a pull request's number. The owner chose to let a
webhook connection keep such an event as a thread of its own, and the four webhook recipes to do so. Alternatives considered:

| Alternative | Why not |
|---|---|
| A first-of list of thread fields, each with its prefix, or a thread per kind of event | Covers kinds with a thread of their own, but the person must still find a pointer for each kind, and D55 keeps the language to one first-of list. |
| A page-only offer to add a pointer to the thread's field | No API change, but a release's tag would land in `number` behind the prefix `pr-`, and the person must still know the pointer. |
| `keep` in the GitHub recipe alone | Meets the case read, but the other recipes would go on dropping the kinds a newcomer adds next. |

What changed in this document:

| Earlier text | Now |
|---|---|
| D55 | `thread.whenMissing`: `drop`, the default, or `keep`, a thread of its own; `bad_id` unchanged; the four webhook recipes keep |
| 8.2 | "Webhook events": an event without the thread's field, dropped or, with `keep`, a thread of its own |
| D59 | `try/v1` gains `decode.droppedFrom` and `verdict.thread.missing`; a placeholder is any string that holds `REPLACE`, one token in the place of `REPLACE-ME` and `REPLACEME` |
| D61 | The thread's field, prefix and `whenMissing` in the webhook connection's form; a dropped event leads with "Dropped by the connection" and leads to the thread or the channel's line; the keep preview and the neutral mark for a kept event that starts no run; using a recipe keeps copies of its expected built-in samples as kept example events, which follow a move, and a built-in sample's miss can be kept (Keep what it comes to now); a trigger added is built by the server for its type, a `mention` its type alone and any other with a prompt to fill and the last trigger's limits or the starting text's, so that it loads, a `botMessage` once its sender ID is filled, and no type is offered whose new trigger would duplicate one already there (2026-12-18); placeholders listed apart under "To fill before you deploy" in a neutral tone, the header's "Works with its example events · N values to fill", and "Not saved yet" for a set not in the directory |

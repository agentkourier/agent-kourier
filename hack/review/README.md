# PR review agent

The Claude Managed Agent that reviews this repository's pull requests, kept as files and synced with
[`ant apply`](https://platform.claude.com/docs/en/cli-sdks-libraries/cli/apply). What it looks for and how it behaves is
[REVIEW.md](../../REVIEW.md); this directory is how it is built.

| File | What it is |
|---|---|
| `agents/pr-reviewer.yaml` | The agent: model, system prompt, tools (the agent toolset and GitHub's remote MCP server, both allowlisted), skills. |
| `skills/code-review/SKILL.md` | How a turn reviews a pull request or answers a mention, including the 2-reply cap per thread. |
| `skills/security-review/SKILL.md` | The security pass the code-review skill hands over to on a review turn: it runs when the commits since its last look change REVIEW.md's security surface, or on a reopen or an empty commit, and posts its findings as a separate review. |
| `vaults/github.yaml` | The vault the sessions attach. The container only: its credential is added by hand (below). |
| `claude-lock.json` | Written by `ant apply`: the IDs of the four resources (the agent, the vault and the two skills), and the Anthropic organization and workspace. Not committed (below). |

## How a review runs

```text
GitHub App webhook ──► Agent Kourier (platform: webhook, one session per pull request, output: none)
                          ──► CMA add-on ──► this agent, in a self-hosted environment (one sandbox per session)
                                                ├─ bash/read/glob/grep in its sandbox: git clone of the public repository
                                                └─ GitHub MCP server (https://api.githubcopilot.com/mcp/), authenticated
                                                   by the vault's credential: reads the pull request, posts the review
                                                   (and the security review, on a change to the security surface)
```

The sandbox holds no GitHub credential: Anthropic adds the vault's token to the MCP calls. Agent Kourier posts nothing on
GitHub; the agent posts with its tools, as the GitHub App.

How a review starts, and its limits:

- A pull request opened, reopened or pushed to starts one, of the head commit. Marking a draft ready for review starts
  nothing: the draft was reviewed when it was opened and on each push since, unless a limit stopped one (below).
- Findings go inline, on lines of the diff, and a finding on a line outside the diff goes in the review's summary. Past
  the cap of inline comments, the agent keeps the findings it ranks highest.
- The agent holds itself to the cap of 2 replies in a thread by counting its own comments there, and its second reply says it
  is its last. Nothing in GitHub or Agent Kourier enforces the cap.
- Agent Kourier's Binding caps how many reviews and replies start in a window, how many at once, and how many per day. An
  event past a cap starts nothing and posts nothing. GitHub still sees `200` and does not send the event again, so the event
  is lost unless someone redelivers it from the webhook's Recent Deliveries. The values are set in the Binding where Agent
  Kourier is deployed.

Not in this directory, and deployed where the broker runs (the maintainer's cluster configuration):

- **The CMA add-on, with the vault attached** to the sessions it creates (`addons.cma.vaultIds`). Without it the MCP calls go
  out unauthenticated. A session keeps the vaults it was created with: a pull request whose session began before the vault
  was attached stays without the token after `vaultIds` is set and the add-on restarts, until its session is archived
  ([Vaults](../../docs/reference/claude-managed-agents.md#vaults) says how).
- **Agent Kourier's ChatConnection, Binding and AgentBackend** for the App's webhook. They follow the
  [GitHub webhook guide](../../docs/how-to/webhooks/github.md), with four changes: the identity is the App's login,
  `kourier-review[bot]`; the review trigger has no `exclude: {draft: '^true$'}`, so drafts are reviewed, and its `action`
  drops `ready_for_review` (`^(opened|reopened|synchronize)$`), since a draft was already reviewed at its head and marking
  it ready would review the same commit again; each prompt template names the App's login, since the agent counts its own
  comments by it; the review prompt does not limit a turn to one review, since a change on the security surface gets a
  second. People mention it as `@kourier-review`.
- **A token rotator.** An App's installation token expires after an hour (GitHub's documentation), and the vault holds it as
  a `static_bearer`, which nothing refreshes. A CronJob mints a new one every 30 minutes, so one missed run still leaves a
  valid token, and updates the credential (below).

## Apply

Needs `ant` 1.34.0 or later (vault files) and credentials for the organization that owns the environment.

The lockfile is not in git: it names the Anthropic organization and workspace, which this public repository does not
publish. The maintainer keeps it in the internal repository and links it in, as `tasks/` is linked; its keys are paths
relative to this directory, so it must be reached as `hack/review/claude-lock.json` (`--lock-file` with another path
plans every resource as new). Without it, `ant apply` creates a second agent, vault and pair of skills instead of updating these.

```sh
ln -s <internal checkout>/review/claude-lock.json hack/review/claude-lock.json
```

After an apply, check that `claude-lock.json` is still the link (`ls -l`); if `ant` wrote a file in its place, move that
file over the internal copy and link it again. From this directory, name the files rather than `.`:

```sh
cd hack/review
ant apply --dry-run -v agents/pr-reviewer.yaml vaults/github.yaml   # the plan; changes nothing
ant apply agents/pr-reviewer.yaml vaults/github.yaml                # asks before it applies; --yes without a terminal
```

The skills are applied with the agent, which references them by path. To change the agent, a skill or the vault's name,
edit the file and apply again: the agent gets a new version, and new sessions use it. A change made in the Console instead
makes the next `ant apply` refuse to run.

## The vault's credential

One `static_bearer` credential, keyed by the MCP server's URL. Make it once, with a token minted for the App's installation
on this repository; the token goes on stdin, never on the command line:

```sh
VAULT_ID=$(jq -r '.resources["./vaults/github.yaml"].id' claude-lock.json)   # from this directory
ant beta:vaults:credentials create --vault-id "$VAULT_ID" --display-name "GitHub App installation token" <<YAML
auth:
  type: static_bearer
  mcp_server_url: https://api.githubcopilot.com/mcp/
  token: "$(cat /path/to/installation-token)"
YAML
```

The rotator replaces only the token, with the credential's ID from the create:

```sh
ant beta:vaults:credentials update --vault-id "$VAULT_ID" --credential-id "$CREDENTIAL_ID" <<YAML
auth:
  type: static_bearer
  token: "$NEW_TOKEN"
YAML
```

Run on 2026-11-28: the update replaces the token (the credential's `updated_at` moves); GitHub's remote MCP server takes
an App installation token as its bearer; and with it, as the App, `pull_request_read`, `pull_request_review_write`
(`create`, then `delete_pending`) and `add_comment_to_pending_review` all succeed.

Not run here: that a session that is running picks up the new token on its next operation (Anthropic's documentation
says so).

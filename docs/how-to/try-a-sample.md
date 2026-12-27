# Try a sample before you go live

For anyone writing or changing a Binding's `botMessage` or `webhookEvent` triggers: at the end, you have run one
input through the Binding on your own machine and seen what the live broker would do with it:

- whether the connection takes it, or the step that drops it;
- which trigger matches it, or the rule that turned each one away;
- the fields and the thread;
- the exact first turn the agent would get.

`agent-kourier try` runs the input through the broker's own decode, trigger and prompt code. It needs no cluster, no
chat platform and no token. It posts nothing, starts no session and sends no request unless you ask it to
[check the agent](#check-the-agent). Where [Tune triggers with a dry run](tune-triggers.md) replays a Slack channel's
history, `try` takes one input: a Slack bot's message, such as an Alertmanager post, or a webhook delivery.
[Author in the browser](author-in-the-browser.md) runs the same checks in a page on your computer after each change
to the files (experimental).

## Before you start

- The `agent-kourier` binary, or Go at the version in `go.mod` and a checkout of the repository (then run
  `go run ./cmd/agent-kourier try ...`). Releases after 0.13.0 attach the binary for macOS and Linux to the GitHub
  Release ([The release](install-with-helm.md#the-release)).
- A directory with the Binding, its ChatConnection and its AgentBackend, as YAML. `try` reads its `.yaml` and `.yml`
  files (not those whose names start with a dot, nor those in a subdirectory) and resolves them as the broker does, so a
  Binding the broker would refuse is refused here too, with the broker's reason. It reads no Secret unless you
  [check the agent](#check-the-agent).

The commands below run from the repository root against the shipped [recipes](recipes.md). For your own Binding,
point `--config` at your directory. Keep the inputs you try out of that directory: the broker and `try` load every
`.yaml` file in it, and an input is not a resource.

## Try a built-in sample

`try` carries samples for the shipped recipes, inputs that a trigger matches and inputs that a rule turns away. List them,
then write one to a file:

```text
--8<-- "01-samples.txt"
```

`--sample <name>` runs a sample as it is, with its recipe's Binding, its headers and its expect. `--print-sample` writes
it out, so you can edit a copy: a webhook sample's body, with a `run it with:` line on standard error that gives the
Binding and the headers that a field of the connection reads, which the body cannot carry; or a message sample's
[case file](#try-a-post-you-do-not-have-yet). In the `run it with:` line, put your config's directory in place of
`<dir>` and the body's file in place of `<file>`.

## Read the report

Here is the GitHub sample's body, run the way its `run it with:` line says:

```json title="pr.json"
--8<-- "inputs/pr.json"
```

```text
--8<-- "02-webhook-match.txt"
```

The report is in the order the broker works:

- **signature**: never checked. `try` reads a file, not a signed request, so a body whose signature would fail still
  runs. The live test after you apply checks it. A signature header you give is taken and ignored, and the report
  says so.
- **decode**: the connection's own steps. `accepted`, or the outcome and reason of the step that dropped the event
  (`malformed`, `unmapped`, `self` or `ignored`), with what was decoded up to that step, and, for a drop for its
  channel, its actor or its thread, the JSON Pointers or the field the connection read. `channel` says whether the
  event is in the Binding's channel: an event of another channel reaches none of this Binding's triggers. `delivery`
  is the delivery ID, which the broker only logs and traces, so a body tried without its delivery header runs the same.
- **fields**: every field of the connection, in its order. For each, its name, its kind (`id` or `text`), where the
  value came from (a JSON Pointer, or `header <Name>`), and the value. A field whose header the input does not have
  says so, and gives the `--header` to add. An `id` field none of whose values passes the id check
  shows as `invalid`, with each value and the check it failed. When a later value passed, the line shows it, with the
  ones before it as `passed over`.
- **triggers**: the first match wins. When a trigger matches the input, its index and type, the values it extracted, and
  the thread the turn would belong to. When each one turned the input away, the first rule of each that did. When none
  was tried on a message, why: the Binding has no `botMessage` trigger, none names the sender, the message is a bot's
  reply in a thread, or the Slack adapter drops it. `not evaluated` lists what `try` cannot know offline, when a turn
  would start.
- **first turn**: the text the agent would get, whole, as the broker renders it. The event's content sits between
  `untrusted-data` tags. If the template's output is cut at its limit, the report says so. When the template reads a
  value that is refused, the report names the value and the reason, with the characters it may hold when that is the
  reason, and no turn starts.
- **no turn**: in place of the first turn, why there is none. `first turn refused: …; no turn starts` is a refused
  value, as above. `no turn: the message is a close: …` is a message whose fields satisfy its trigger's
  `thread.closeWhen`, such as a resolved alert, and the line names those fields. If the key's thread is open and its
  turn started, the broker posts "Resolved at `<time>`." in that thread and closes it. Otherwise, and for an empty key,
  it posts nothing. `try` does not know the state of the thread, so it says both. `--sample alertmanager/resolved` shows
  a close. For any other input the line is `no turn: the agent is not called`, or with `--agent`
  `no turn: the input starts none`.
- **outcome**: what the input came to, in one word, and `by trigger N` when a trigger matched it. Every report has this
  line, and the word is the one that `--expect` takes ([the words](#check-several-inputs-at-once)).
- **expect**: when the input carries one, or you give `--expect`. It says where the expect came from (`from the sample`,
  `from the case` or `from --expect`), then `as expected` or each difference: for a field, the value it should have and
  the value it has.
- **agent**: the [agent check](#check-the-agent), with `--agent`, after a line that says no turn was sent. Without it, a
  report whose input would start a turn ends `not sent: add --agent to check the agent`.
- **warnings**: last, when the config holds what Agent Kourier accepts as written and is not finished: a value that holds
  the placeholder `REPLACE` (in upper case, anywhere in it, as in `CREPLACESRE`, `B0REPLACEME` or `REPLACE-ME`), or a
  `webhookEvent` trigger with no `match`, which matches every event on its Binding's channel. Each names its file,
  document and field. They change neither the outcome nor the exit code; the
  [Alertmanager post](#try-an-alertmanager-post) below shows two, the recipe's channel and sender ID.

The text cuts each value of the input at 80 characters, and prints the first turn whole.
[`--json`](#read-it-as-json) has every value whole.

## Try your own delivery

GitHub's documentation says it shows each delivery's headers and payload in the webhook's **Recent Deliveries**, and
Atlassian's documentation says Bitbucket shows them in **View requests** once history is on, and that Jira Cloud shows
no delivery log. Where there is none, start from a sample: `--print-sample` writes its body, and you edit the copy.

Save the payload to a file and pass it with `--body`. Give each header that a field of the connection reads with
`--header 'Name: value'`: in the report, a field whose source is `header <Name>`. The delivery header is optional.

A body without its headers is the most common surprise. GitHub's documentation says it names the event only in the
`X-GitHub-Event` header, not in the body, so the same body without it matches nothing:

```text
--8<-- "03-missing-header.txt"
```

The report names the missing header, and the flag that gives it, on the field and on the miss. Add
`--header 'X-GitHub-Event: pull_request'` and the turn starts, as in [Read the report](#read-the-report).

`try` refuses the `Authorization`, `Proxy-Authorization` and `Cookie` headers. It takes the connection's signature header
but does not read it.

## Fix a trigger and run it again

An input that a rule turns away says which rule did it. The draft sample is excluded by the trigger's `draft`
exclude, as it should be. The sample's own expect is `excluded` and it holds, so the run exits `0`. The same body given
with `--body` has no expect, so it would exit `5`:

```text
--8<-- "04-draft-excluded.txt"
```

Each miss line names the trigger and the step (`sender`, `match`, `exclude` or `extract`), and for `match`, `exclude`
and `extract` the field, the rule's regex as your Binding writes it, and the value it was tested against. When an input you expect to match comes out `unmatched`
or `excluded`, that line is where to look: change the regex, or the input, and run the same command again until the
outcome reads right. [Try an Alertmanager post](#try-an-alertmanager-post) walks through one.

Some inputs never reach a trigger. The connection drops an event that its own identity caused:

```text
--8<-- "07-own-event.txt"
```

An event of another channel, here another repository, is taken by the connection and reaches none of this Binding's
triggers:

```text
--8<-- "08-other-repository.txt"
```

An event that the connection's thread does not fit, here a release on a connection whose thread is a pull request's number, is
taken as a thread of its own when the thread's `whenMissing` is `keep`, as the recipe's is. It reaches the triggers, and none of
the recipe's matches it:

```text
--8<-- "19-release-no-trigger.txt"
```

A trigger that matches such an event gets the event's own ID as its thread, which the trigger's `thread` line names.

An `id` field that fails the id check has no value: a trigger that reads it misses at that field, and a template that
reads it refuses the first turn:

```text
--8<-- "09-invalid-id.txt"
```

## Try an Alertmanager post

For a Slack Binding, `--body` takes one bot message as Slack's API returns it, and runs it through the Slack
adapter's own conversion. That conversion reads the message's top-level `text` and, from its first attachment, the
`title`, `title_link`, `fallback`, `text` and `footer`: what a trigger's `match`, `exclude` and `extract` read. What
else the post holds (the attachments after the first, `blocks`, and the first attachment's `pretext`, `fields` and
`blocks`) is listed under `unread`, because no trigger sees it.

Fetch a real post from the channel with the bot token, with `curl` and `jq`. Slack's documentation says a message's
link holds both values: in `.../archives/C0123456789/p1700000000000100`, the channel ID is `C0123456789` and the `ts`
is `1700000000.000100`. The header goes to `curl` on its standard input, so the token is on no command line:

```sh
TS=1700000000.000100
printf 'Authorization: Bearer %s\n' "$SLACK_BOT_TOKEN" | curl -fsS -H @- \
  "https://slack.com/api/conversations.history?channel=C0123456789&oldest=$TS&latest=$TS&inclusive=true&limit=1" \
  | jq -e 'if .ok then (.messages[0] // error("no message with that ts")) else error(.error) end' > firing.json
```

Slack's documentation says the token needs `channels:history` (`groups:history` for a private channel), which
[Configure Slack](configure-slack.md) gives Agent Kourier's app, that the bot must be a member of the channel, and
that `conversations.history` returns the channel's top-level messages, not the replies in a thread. A bot's reply
inside a thread is never tried against a `botMessage` trigger, so there is nothing to try there. `try` refuses a
person's message (one with no `bot_id`), a whole API response (pass `.messages[0]`) and an Events API envelope. If the post was edited, the report notes that the broker never saw the
edit: the Slack adapter drops edits.

This is a post of the receiver in [Investigate Alertmanager alerts](investigate-alertmanager-alerts.md), as the API
returns it:

```json title="firing.json"
--8<-- "inputs/firing.json"
```

```text
--8<-- "05-alertmanager-firing.txt"
```

`.Link`, the message's permalink, is empty offline because the workspace's address is unknown. `--workspace-url
https://<name>.slack.com` supplies one.

### Try a post you do not have yet

Start from a case file instead: the fields a trigger reads, as YAML, in the shape of one case of a recipe's
`evals/triggers.yaml`. `--print-sample alertmanager/firing` writes one, and `--input` runs it:

```yaml title="firing.yaml"
--8<-- "inputs/firing.yaml"
```

`bot` is the bot ID the trigger names, and `title`, `link`, `fallback`, `footer` and `body` are the first
attachment's `title`, `title_link`, `fallback`, `footer` and `text`. `text` is the message's own text, and
`inThread: true` makes it a reply inside a thread. A key the case does not have is refused, and so is `user`: a
person's message is not an input `try` takes. So is a YAML anchor (`&`) or alias (`*`): write each value out.

Now an alert that should start a turn and does not. Your EU team's alerts go to a second receiver,
`slack-critical-eu`, which posts to the same channel. Copy the case to `eu.yaml` and paste in what that receiver posts:

```yaml title="eu.yaml"
--8<-- "inputs/eu.yaml"
```

```text
--8<-- "06-other-receiver.txt"
```

The miss line says why: the recipe's link match ends in `$`, so `receiver=slack-critical` does not take
`receiver=slack-critical-eu`. Change it in the Binding to `'receiver=slack-critical(-eu)?$'` and run the same command:
the report says `outcome  matched by trigger 0`, with `alertname KubePersistentVolumeFillingUp` and
`key KubePersistentVolumeFillingUp payments` under the trigger. Keep the case, out of the config directory, and run it
again after the next change.

Only bot messages can be tried. Person messages, mentions and Microsoft Teams messages cannot.

## Check several inputs at once

`--expect <outcome>[:<trigger>]` states what an input should come to: `matched`, `matched:0`, `excluded`, and so on. It
is compared with the report's `outcome` line, so you can take the word from there. A sample carries its own expect, and
a case file may carry one, and either may name the fields too; `--expect` replaces it, and compares no fields. Three of
the outcomes are for an input that a trigger matches, and each may name the trigger's index:

| Outcome | Means |
|---|---|
| `matched` | A turn would start. |
| `closed` | The message is a close: the fields the trigger extracted satisfy its `thread.closeWhen`. Only a message can be one. |
| `refused` | The first turn was refused: the template read a value that is refused, or it failed to run. |

The others are for an input that no trigger matches: `unmatched`, `excluded`, `other_bot` or `ignored` when the triggers
do not, `malformed`, `unmapped`, `self` or `ignored` when the connection drops the event, and `other_channel` for an
event of another channel. A difference is reported, and the run exits `5`:

```text
--8<-- "11-expect-mismatch.txt"
```

| Exit code | Means |
|---|---|
| `0` | The expect holds or, with none, a turn would start; and the agent check, if asked, is `OK`. |
| `2` | A wrong command line, config, input or secrets file. Nothing is tried. |
| `4` | Anything else, such as an error writing the report. |
| `5` | The expect does not hold or, with none, no turn would start: the connection dropped the event, it is of another channel, no trigger matched, an exclude took it, the message is a close, or the first turn was refused. `5` wins over `6`. |
| `6` | The expect holds or, with none, a turn would start; and the agent check is not `OK`. |

So an input that should start no turn is checked by its exit code too: the draft sample exits `0`, and the same body
with no expect exits `5`. A directory of saved GitHub deliveries that should each start a review can be checked in one
go, and one of drafts with `--expect excluded` in place of `--expect matched:0`:

```sh
for f in deliveries/*.json; do
  agent-kourier try --config examples/recipes/webhook-github/kourier/ --body "$f" \
    --header 'X-GitHub-Event: pull_request' --expect matched:0 > /dev/null || echo "$f: not as expected"
done
```

A Binding the broker would refuse stops `try` before the input is tried, with the broker's reason:

```text
--8<-- "10-refused-binding.txt"
```

A wrong command line is refused too, with what is wrong, and each of these exits `2`. One of them is a `--config` that
names a recipe's own directory, whose resources are in its `kourier/` subdirectory:

```text
--8<-- "14-usage-errors.txt"
```

## Check your kept example events

A set can keep example events of its own, each with what it should come to, so that a change that breaks one is caught
before you apply it. They live in the `examples` directory inside the config directory. The broker reads only the files
directly in a config directory, so it never reads them:

```text
kept/
  ci.yaml
  jira.yaml
  examples/
    index.yaml
    cases/
      ci-failures/a-failed-pipeline.yaml
      ci-failures/a-retry-notice.yaml
      jira-triage/a-summary-change.json
      jira-triage/an-issue-created.json
```

`examples/index.yaml` lists the events:

```yaml
--8<-- "inputs/kept/examples/index.yaml"
```

Each entry has a `name`, `<binding>/<event>`, which names its file under `cases/`: the Binding's name in lower-case
letters, digits and `-`, a slash, then letters, digits, `_`, `.` and `-`. The part before the slash may be any name of
that shape: the copies of a recipe's samples that `agent-kourier ui` keeps keep the samples' own names, such as
`github/pull_request.opened`. No two names may differ only in case. It also
has a `kind`, `webhook` or `message`, and an `event`, what the event is, in one line. A webhook event's entry also has the `binding` it is tried
against, as `namespace/name`, the `headers` it is tried with, if any, and its `expect`; its body is
`cases/<name>.json`, the JSON as the service sends it, on one line with no space between tokens. A message event's
`binding` and `expect` are in its case, `cases/<name>.yaml`, a message case as `--input` takes it:

```yaml
--8<-- "inputs/kept/examples/cases/ci-failures/a-failed-pipeline.yaml"
```

An `expect` that names `fields` must name every field the event resolves, with its value, as a sample's does. An entry
has no summary: `try` makes one from the `event` and the `expect`. `Authorization`, `Proxy-Authorization` and `Cookie`
are refused as headers, as they are by `--header`.

`--examples` runs each event against its Binding and compares it with its expect:

```text
--8<-- "16-examples.txt"
```

An event whose expect does not hold says how, and the run exits `5`:

```text
--8<-- "17-examples-miss.txt"
```

| Exit code | Means |
|---|---|
| `0` | Every kept event's expect holds, or the set loads and keeps none. |
| `2` | A wrong command line, a config that does not load, kept events that do not read, or an event that cannot be run on the set, such as one whose Binding is not there. |
| `4` | Anything else, such as an error writing the report. |
| `5` | An event's expect does not hold. |

So a CI job can run `agent-kourier try --config kept/ --examples` on every change to the set, and fail on any code but
`0`. A set saved from a recipe on the [browser page](author-in-the-browser.md#try-the-example-events) holds the
recipe's example events as kept events, so `--examples` checks them too. `--json` prints one report for every event, schema `try-examples/v1`
([The try report](../reference/try-json.md#-examples-json)). The bounds on the events are on
[Limits](../reference/limits.md#try-an-input-before-you-go-live).

Apply the set with `kubectl apply -f kept/`, without `-R`: a recursive apply would also read the files under
`examples/`, which are not resources.

## Check the agent

`--agent` also fetches the Binding's agent card with the Binding's own credentials: the request the Binding's
`BackendReachable` condition makes, with the same `8s` bound, the same reasons and, but for one clause, the same
messages. It sends the agent no message and runs no turn, and every report with `--agent` says so
(`no turn was sent: --agent checks the agent card only`). It runs when no turn would start too.

The Secrets the Binding reads, its token and the AgentBackend's header Secrets, come from `--secrets <dir>`, laid out
as Kubernetes mounts a Secret: `<dir>/<namespace>/<name>/<key>`. Each file must be a regular file, not a link, of at
most 64 KiB, with no permission for the group or others (`chmod 600`). A file that breaks a rule is refused (exit
`2`) before the agent is asked anything. `--agent` without `--secrets`, for a Binding that reads a Secret, is refused
too, and names each Secret and the file to create for it. To copy the recipe's token from the cluster, without printing
it:

```sh
dir=~/.config/agent-kourier/secrets/acme-webhooks/github-review-agent-bearer
mkdir -p "$dir"
( umask 077; kubectl -n acme-webhooks get secret github-review-agent-bearer -o jsonpath='{.data.token}' \
  | base64 -d > "$dir/token" )
```

For an agent inside the cluster, forward a port and point `--agent-url` at it. It takes only an `http` or `https` URL
whose host is `127.0.0.1`, `::1` or `localhost`, with no credentials, query or fragment, so the Binding's credentials
go nowhere but this machine or the URL the AgentBackend names.

```text
--8<-- "12-agent-ok.txt"
```

A failure prints the reason and message that the Binding's `BackendReachable` condition will show after you apply it,
and the cause behind it, when there is one, which the condition leaves out. Where the condition's message ends
"; the operator's log has the cause", the report leaves that clause out, since it prints the cause. A failed check
exits `6` when the expect holds or, with none, when a turn would start.

What the agent itself said, the name on its card and what a cause quotes of its answer, is printed with every value the
check read from a Secret, and any text shaped like a credential, replaced with `[redacted]`. An agent that rewrites a
credential it was sent, such as by encoding it, can have the rewritten text printed.

A failed check looks like this:

```text
--8<-- "13-agent-rejected.txt"
```

Other failures print these lines in place of the `agent` line above, with what caused each in parentheses:

```text
--8<-- "13-agent-failures.txt"
```

The check covers the agent and the credentials, not the broker's own network path to the agent: a NetworkPolicy, DNS
in the cluster, or a front door. After you apply, `BackendReachable` checks that path.

## Read it as JSON

`--json` prints one report, schema `try/v1`, with every value whole. A wrong command line, config or input is a
report too, with its `problems` filled (exit `2`), except an error in a flag given before `--json`, which is text on
standard error. Its fields are listed in [The try report](../reference/try-json.md).

```text
--8<-- "15-json.txt"
```

## What try cannot check

- the signature and its timestamp window;
- rate limits, the daily cap and session state;
- a message trigger's cooldown, and whether the key's thread is open: `try` says that a message is a close
  (`closeWhen`), and not whether it closes a thread and posts in it;
- for a Slack message's JSON, whether it is Agent Kourier's own post;
- how several events group into one thread over time;
- the broker's network path to the agent.

Once an input reads right, apply the Binding and run the live test of your service's page:
[GitHub](webhooks/github.md#7-test-it), [Jira Cloud](webhooks/jira.md#7-test-it),
[Bitbucket Cloud](webhooks/bitbucket.md#7-test-it), [Linear](webhooks/linear.md#7-test-it), or
[Investigate Alertmanager alerts](investigate-alertmanager-alerts.md#check-it). The sizes an input is held to are on
[Limits](../reference/limits.md#try-an-input-before-you-go-live).

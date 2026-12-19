# Command line and environment

This page lists the `agent-kourier` binary's environment variables, flags, subcommands and exit codes, as
`cmd/agent-kourier` reads them.

The broker is configured by environment variables, which the Helm chart sets from its values. It takes one flag,
`--version`, and four subcommands, `dry-run`, `try`, `init` and `ui`.

## Environment

| Variable | Default | Meaning |
|---|---|---|
| `AGENTKOURIER_CONFIG_SOURCE` | `files` | Where the resources are read from: `files` (also the meaning of unset) or `crds`. `files` reads `AGENTKOURIER_CONFIG_DIR`, all or nothing. `crds` reads `Binding`, `AgentBackend` and `ChatConnection` custom resources from the cluster, one object at a time, ignores the directory, and has the leader write `Binding.status`. Any other value exits with code 2. The two are never merged: a broker on `files` ignores custom resources. See [Choose a config route](../explanation/config-routes.md). |
| `AGENTKOURIER_CONFIG_DIR` | `/etc/agent-kourier` | With `files`, the directory of resource files (`*.yaml` and `*.yml`; a name that starts with a dot is skipped). |
| `AGENTKOURIER_CHAT_CONNECTION` | | With `crds`, optional: the broker's own ChatConnection, as `namespace/name`. The namespace is a DNS-1123 label and the name a DNS-1123 subdomain. Anything else is refused (exit code 2) with a message that does not show the value. A broker with one always serves it, and it serves the Bindings whose `connectionRef` names it and those of the ChatConnections of the namespaces it admits. Unset, the broker has no ChatConnection of its own. It serves the ChatConnections of the namespaces that `AGENTKOURIER_CONNECTION_NAMESPACES` and `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR` admit, or of every namespace when neither is set. Set with neither of them, it serves its own connection alone. With `files` it is refused (exit code 2): the directory must hold exactly one ChatConnection. The chart sets it from `config.chatConnection`. When that, `config.connectionNamespaces` and `config.connectionNamespaceSelector` are all empty, the chart sets it from the one entry of `config.chatConnections`. The chart renders no variable when `config.chatConnection` is empty and the list or the selector is set, or when none of the three is set and `config.chatConnections` has no entry. |
| `AGENTKOURIER_CONNECTION_NAMESPACES` | | With `crds`, optional: the namespaces whose ChatConnections this broker serves besides its own, comma-separated, each a DNS-1123 label (no wildcard). Spaces around an item are trimmed, and empty items and repeats are dropped. Unset or empty, there is no list. A value that names no namespace (only commas and spaces) is refused (exit code 2). Read as no list, on a broker with nothing else set, it would serve every namespace. A namespace is admitted if it is on the list or `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR` matches it. At most 16 connections are served in all ([Limits](limits.md#run-the-broker)). It is read at start, so a change is a restart. An item that is not a namespace name is refused (exit code 2) with a message that names the item's position and not its value. With `files` the variable is refused (exit code 2). The chart sets it from `config.connectionNamespaces`. See [Let a team bring its own Slack app](../how-to/team-slack-app.md). |
| `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR` | | With `crds`, optional: a Kubernetes label selector, as JSON (`{"matchLabels":{"agentkourier.dev/serve":"true"}}`, with `matchLabels` and `matchExpressions`, whose operators are `In`, `NotIn`, `Exists` and `DoesNotExist`). The broker also serves the ChatConnections of the namespaces whose labels match it. `{}`, or any selector that requires nothing, admits every namespace and reads none. Unset or empty, there is no selector. The broker reads the selector at start, so a change is a restart. It follows the namespaces' labels live with an informer on namespaces. A namespace that gains a matching label is admitted at the next read, every 10 seconds, and one that loses it stops being admitted then, with no restart. While the broker cannot reach the API server it keeps the labels it last read. A selector other than `{}` needs `list` and `watch` on `namespaces`. Without them the start fails (exit code 3). The value must be one JSON object and nothing after it, with no unknown or repeated field, and keys, values and operators that Kubernetes accepts. Anything else is refused (exit code 2) with a message that says what is wrong and does not show the value. With `files` it is refused (exit code 2). The `config route` log line shows the selector as Kubernetes writes it (`connection_namespace_selector`). The chart sets it from `config.connectionNamespaceSelector`, as compact JSON. |
| `AGENTKOURIER_STORE` | `sqlite` | `sqlite` (one replica) or `postgres`. |
| `AGENTKOURIER_DB_PATH` | `/data/agent-kourier.db` | The SQLite file, on the volume. A database from before the rename is in `courier.db`; point this at it to keep it (see [Upgrade](../how-to/upgrade.md#upgrade-across-the-rename)). |
| `AGENTKOURIER_POSTGRES_DSN_SECRET` | | With `postgres`: where the DSN is, as `namespace/name/key` of a Secret, read through the Secret caches. Its namespace needs the same list and watch Role as the config's. |
| `AGENTKOURIER_POSTGRES_TIMEOUTS` | `agent-kourier` | With `postgres`: `agent-kourier` sets the idle-in-transaction and statement timeouts on each connection; `role` leaves them to the database role, for a pooler that refuses startup parameters. |
| `AGENTKOURIER_LEASE_NAMESPACE` | | With `postgres`, required: the namespace of the leader-election Lease. |
| `AGENTKOURIER_LEASE_NAME` | | With `postgres`, required: the Lease's name, one for the Deployment. |
| `AGENTKOURIER_POD_NAME` | | With `postgres`, required: the pod's name, which names the replica as the holder. With `AGENTKOURIER_POD_NAMESPACE`, required with either store: the pod the leader labels. |
| `AGENTKOURIER_LEASE_DURATION` | `15s` | With `postgres`: a standby takes over about this long after the leader's last renewal. |
| `AGENTKOURIER_LEASE_RENEW_DEADLINE` | `10s` | With `postgres`: the leader gives up renewing, and exits, after this long. |
| `AGENTKOURIER_LEASE_RETRY_PERIOD` | `2s` | With `postgres`: how often the leader renews and a standby tries to take the Lease. |
| `AGENTKOURIER_LISTEN` | `:8080` | The address of `/healthz`, `/readyz` and `/metrics`. |
| `AGENTKOURIER_CHAT_LISTEN` | | The address of the chat listener, the port a chat platform sends its requests to. It has no default: unset, the broker opens no such port. It is apart from `AGENTKOURIER_LISTEN`, so `/metrics` is never on it. |
| `AGENTKOURIER_POD_NAMESPACE` | | With `AGENTKOURIER_CHAT_LISTEN`, optional: the namespace of the broker's pod, which with `AGENTKOURIER_POD_NAME` turns on the leader label. Every replica takes the label `agentkourier.dev/role=leader` off its own pod as it starts. The leader puts it on once it has started to lead, and takes it off at shutdown. That way a Service that selects the label (the chart's chat Service) sends the chat listener's requests to the leader alone. The writes need `patch` on the pod. A write that fails does not stop the broker leading, and is tried again ([Limits](limits.md#run-the-broker)). But a replica is not ready until a write of the label has succeeded: its removal at start, or the label put on if it leads first. A first write that the API server refuses as forbidden, or for a pod it does not have, fails the start (exit code 2). Set without `AGENTKOURIER_CHAT_LISTEN`, or without `AGENTKOURIER_POD_NAME`, it is refused (exit code 2). The chart sets both from the downward API when `chatListener.enabled` is true. |
| `AGENTKOURIER_SYNC_TIMEOUT` | `30s` | How long to wait for the Secret caches before the start fails. |
| `AGENTKOURIER_KLOG_V` | `0` | client-go's verbosity, held below 8: from 8 up, client-go logs response bodies, Secret lists included. |
| `AGENTKOURIER_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error`. |
| `AGENTKOURIER_AUDIT_RETENTION` | `keep` | How long audit entries are kept: `keep` (nothing is purged) or a duration of at least `24h`, such as `8760h`. |
| `AGENTKOURIER_ENVIRONMENT` | | Optional `deployment.environment.name` on traces. |
| `AGENTKOURIER_OTLP_ALLOW_INSECURE_HEADERS` | `false` | `true` accepts OTLP headers on an `http://` endpoint. |

The OpenTelemetry variables Agent Kourier reads are listed in [Logs and traces](logs-and-traces.md#trace-settings).
See also [High availability and failover](../explanation/high-availability.md) for what the `AGENTKOURIER_LEASE_*`
timings mean for a takeover.

## Health endpoints

| Path | Answers |
|---|---|
| `/healthz` | The process is up. The chart's startup and liveness probes use it. |
| `/readyz` | The config loaded, the Secret caches synced and the store answers. It does not say whether the chat platform is connected; `agentkourier_chat_connected` does. |
| `/metrics` | Prometheus metrics: see [Metrics](metrics.md). |

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Stopped after a signal. |
| 1 | The chat platform (Slack, or Microsoft Entra or the Bot Connector for a Teams connection) rejected the credentials of the broker's own connection (with `files`, the one ChatConnection of its directory): `<platform> rejected the tokens: <code>` ([Troubleshoot](../how-to/troubleshoot.md#the-pod-exits-with-code-1)). A restart would be rejected again. A team ChatConnection whose credentials the platform rejects does not end the process. That connection stops, and its Bindings say `ChatCredentialsRejected`. With `crds`, a broker with no `AGENTKOURIER_CHAT_CONNECTION` has no own connection, so a rejected token never exits 1 there. Every connection it serves is a team connection, and the broker stays up and Ready with `agentkourier_chat_connected` at 0 for each connection that stopped. |
| 2 | The config, the wiring, or an environment variable is wrong. With `crds` also: `AGENTKOURIER_CONNECTION_NAMESPACES` is set and names no namespace (only commas and spaces); `AGENTKOURIER_CONNECTION_NAMESPACE_SELECTOR` cannot be read as a label selector (the message does not show the value); the CRDs are not installed; the broker's own ChatConnection is missing or invalid at start (a broker with no own connection has none to find); or the broker has no own connection and, as it starts to lead, the store holds outbox rows or button presses that were written before connections were recorded (the message gives their counts and says to set `config.chatConnection` to the ChatConnection that served them, let the broker start once, then unset it). |
| 3 | The API server denied access to Secrets, or, with `crds`, to the custom resources, or, with a selector other than `{}`, to namespaces. |
| 4 | Any other failure, such as the Secret caches not syncing. |
| 5 | It was the leader and lost the lease, met a stale epoch, or had a chat write or an agent call refused because its lease was past the renew deadline. It ends at once, and Kubernetes restarts it as a standby. |

These are the broker's. `agent-kourier try` gives `5` and `6` meanings of its own: see
[its exit codes](#agent-kourier-try). `agent-kourier ui` has [its own](#agent-kourier-ui).

## `agent-kourier dry-run`

Replays a channel's history through a Binding's chat triggers and prints what each message would become. It only reads
Slack (`conversations.history`), and posts, starts and writes nothing.

| Flag | Default | Meaning |
|---|---|---|
| `--config` | `$AGENTKOURIER_CONFIG_DIR` | The directory of resource files, loaded with the broker's loader. It always reads files, whatever the route of the install. To check custom resources against the CRDs, use `kubectl apply --dry-run=server`. |
| `--binding` | | The Binding, as `namespace/name`. |
| `--channel` | the Binding's | Another channel to read. |
| `--token-file` | | A file with the bot token, alone or as a `SLACK_BOT_TOKEN=` line. Else `SLACK_BOT_TOKEN`. The file must be a regular file that the group and others cannot read. |
| `--since` | all | Read only messages newer than this duration. |
| `--limit` | all | Show only the newest this many of what was read. |
| `--json` | `false` | Print one JSON report. |

Each line's outcome is one of `matched`, `unmatched`, `excluded`, `other_bot`, `own`, `person` or `ignored`. Reading the
output is in [Tune triggers with a dry run](../how-to/tune-triggers.md).

## `agent-kourier try`

Runs one input through a Binding of a config on this machine, with the code the broker runs: the connection's decode
(not its signature check), the chat triggers, and the first turn the agent would get. It reads files only, posts
nothing, starts no session, and sends no request unless `--agent` is given. How to use it is in
[Try a sample before you go live](../how-to/try-a-sample.md).

```text
agent-kourier try --config <dir> [--binding <namespace/name>] <input> [options]
agent-kourier try --config <dir> --examples [--json]
agent-kourier try --samples [--json]
agent-kourier try --print-sample <name>
```

Give exactly one input: `--input`, `--body` or `--sample`, or check the set's kept example events with `--examples`.
`-` as the file of `--input` or `--body` reads standard input.

| Flag | Default | Meaning |
|---|---|---|
| `--config` | `$AGENTKOURIER_CONFIG_DIR` | The directory of resource files (`*.yaml` and `*.yml`; a name that starts with a dot is skipped, files in a subdirectory are not read, and an entry named `*.yaml` or `*.yml` that is not a regular file, such as a subdirectory, is refused with exit code 2), loaded and resolved as the broker does. At most 256 files and 16 MiB in all. A directory whose files hold no resource is refused. A Binding the broker would refuse is refused, with the broker's reason. |
| `--binding` | the input's own, else the only one | The Binding, as `namespace/name`. Left out, it is the Binding a case file or a sample names, else the config's only Binding; a config with several is refused, and the error lists them. |
| `--input` | | A message case file (YAML): one bot's message, and optionally its `binding` and `expect`. At most 2 MiB, with no YAML anchor (`&`) or alias (`*`). Only for a Binding on a Slack connection. |
| `--body` | | An input as the platform sends it, at most 1 MiB. On a webhook connection, the event's JSON body. On a Slack connection, one message as `conversations.history` returns it, run through the Slack adapter's own conversion. |
| `--header` | | `Name: value`, a header of a webhook `--body`. Give it again for each header; a repeated name adds a value. At most 64, each value at most 8 KiB. `Authorization`, `Proxy-Authorization` and `Cookie` are refused. The connection's signature header is taken and ignored, and the report says so. |
| `--sample` | | A built-in sample, run with its own Binding, headers and expect. |
| `--expect` | the input's own | `<outcome>[:<trigger>]`: `matched` (a turn would start), `closed` (the message is a close), `refused` (the first turn was refused), `unmatched`, `excluded`, `other_bot`, `ignored`, `self`, `unmapped`, `malformed` or `other_channel`, and for `matched`, `closed` and `refused` the trigger's index. It is compared with the report's outcome ([what each word means](try-json.md#outcome)). It replaces the input's own expect, and compares no fields. |
| `--workspace-url` | | The Slack workspace, `https://<name>.slack.com`, from which a message's permalink (`.Link`) is made: an `https` URL with a host and no path, query, fragment or credentials. Without it, `.Link` is empty. |
| `--json` | `false` | Print one JSON report, schema `try/v1` ([The try report](try-json.md)), instead of text. |
| `--agent` | `false` | Also fetch the Binding's agent card with the Binding's own credentials, as its `BackendReachable` condition does. It sends the agent no message and no turn, and the report says so. |
| `--secrets` | | With `--agent`: the directory of the Secrets the Binding reads, as `<dir>/<namespace>/<name>/<key>`. Each file must be a regular file, not a link, of at most 64 KiB, with no permission for the group or others. Required when the Binding reads a Secret: without it, the error names each file to create. |
| `--agent-url` | the AgentBackend's | With `--agent`: a URL to fetch the card from instead, such as a `kubectl port-forward`. An `http` or `https` URL whose host is `127.0.0.1`, `::1` or `localhost`, with no credentials, query or fragment. |
| `--samples` | | List the built-in samples and exit; with `--json`, as a JSON array. It goes with no other flag but `--json`. |
| `--examples` | `false` | Run every kept example event of the set, in `<dir>/examples`, against the Binding it was kept on, and compare it with its expect, as `--sample` does for a built-in sample. It prints one line for each event, `held`, `missed` or `not run`, then how many did each; with `--json`, one report, schema `try-examples/v1` ([The try report](try-json.md#-examples-json)). With no `examples` directory, or an index that lists no event, it still loads the set: a set that loads keeps none, which it says, and exits `0`; one that does not load exits `2`. Only `examples/index.yaml` and the files it names are read: each must be a regular file, no symbolic link is followed on the way to it, the `examples` directory itself included, and each is held to the bounds on [Limits](limits.md#try-an-input-before-you-go-live). The text does not list the config's warnings; each report of `--json` has them. It goes with no other flag but `--config` and `--json`. |
| `--print-sample` | | Write a built-in sample to standard output and exit: a message sample's case file, or a webhook sample's body, with a `run it with:` line on standard error: the command that runs the body, with its Binding and the headers a field of its connection reads, and the placeholders `<dir>` for the config's directory and `<file>` for the body. It goes with no other flag. |

| Exit code | Meaning |
|---|---|
| 0 | The expect (`--expect`, or the input's own) holds or, with none, a turn would start; and the agent check, if asked, is `OK`. Every built-in sample has an expect. |
| 2 | A wrong command line, config, input or secrets file, or a Binding the broker refuses. Without `--json` the message is on standard error. With `--json` it is a report with `problems` filled on standard output, except an error in a flag given before `--json`, which is text on standard error. |
| 4 | Anything else, such as an error writing the report. |
| 5 | The expect does not hold or, with none, no turn would start: the connection dropped the event, it is of another channel, no trigger matched, an exclude took it, the message is a close, or the first turn was refused. `5` wins over `6`. |
| 6 | The expect holds or, with none, a turn would start; and the agent check is not `OK`. |

With `--examples` the codes are the run's of all the kept events:

| Exit code | Meaning |
|---|---|
| 0 | Every kept event's expect holds, or the set loads and keeps none. |
| 2 | A wrong command line, a config that does not load, kept events that do not read (a file past its bound, a symbolic link, an index or case that does not parse or check), or an event that cannot be run on the set: its Binding is not there, or the broker refuses it. The others still run and are listed. |
| 4 | Anything else, such as an error writing the report. |
| 5 | An event's expect does not hold, and every event could be run. |

A run also reports warnings: what the config holds that Agent Kourier accepts as written and that is not finished. There
are two: a string value that holds `REPLACE` in upper case, anywhere in it, as the placeholders of the recipes and of the
starting texts of `agent-kourier ui` do (`CREPLACESRE`, `B0REPLACEME`, `REPLACE-ME`), and a trigger of type `webhookEvent` with no `match`, which matches every event on its
Binding's channel. The text lists them last, under `warnings (<n>), which Agent Kourier accepts as written`, one a line as
`<file>#<document>: <path>: <message>`; with `--json` they are the report's `warnings`, each with a `reason` that says
which it is, `placeholder` or `catchAll` ([The try report](try-json.md#problems-and-warnings)). They change no exit code. A run that stops on a problem
(exit code `2`) reports no warning.

`try` does not check the signature or its timestamp window, rate limits, the daily cap, session state, a message
trigger's cooldown, whether a key's thread is open, or how events group into one thread over time.

## `agent-kourier init`

Writes the files of a first install with the Helm chart, checks them, and prints the commands that install the chart,
create the Secrets and, on custom resources, grant them to the broker and apply the team's file. It posts nothing to
Slack and changes nothing in a cluster.

Releases before 0.1.3 do not have it, and releases up to 0.3.1 write only the ConfigMap route. The step-by-step use is in
[Install with Helm](../how-to/install-with-helm.md#write-the-files-with-init).

On custom resources (`--source crds`, the default) the broker has no Slack app of its own and serves the team's, as in
[Let a team bring its own Slack app](../how-to/team-slack-app.md#the-whole-path-recorded). It writes two files:

| File | Holds |
|---|---|
| `--out` (`my-values.yaml`) | The chart's values, as comments only and no key: the broker has no `config.chatConnection` and serves the ChatConnections of every namespace. The comments show `config.connectionNamespaces: [<team namespace>]` and `config.connectionNamespaceSelector`, commented out. |
| `<team namespace>.yaml`, beside `--out` | In the team's namespace: the ChatConnection `<team namespace>-slack`, whose `credentialsSecretRef` names the Secret of the same name; the AgentBackend `agent`; and the Binding `my-binding`, whose `backendRef` and `connectionRef` name the two without a namespace. |

`--out` may not be the team's file, whatever the case of its name.

With `--source files` it writes one values file for the ConfigMap route (`config.source: files`). The file holds the
ChatConnection `slack`, the AgentBackend `agent` and the Binding `my-binding` under `config`, with no namespace of their
own, so the chart puts them in the release's.

Every value that no option gives is asked on standard input, with the default in brackets, in the order of the table
below. The team's namespace comes right after the agent's. The questions go to standard error and the commands to
standard output.

If the input ends before a value without a default is given, the command exits 2 and names the option. The question
whether the agent verifies tokens is asked only when another question was. A value or an answer that looks like a Slack
token is refused as soon as it is read, before a later question could show it as a default.

| Flag | Default | Meaning |
|---|---|---|
| `--source` | `crds` | The chart's config route: `crds` (custom resources) or `files` (a ConfigMap). |
| `--out` | `my-values.yaml` | The values file to write, trimmed of spaces. If it exists the command stops before its questions. If the team's file exists, it stops before them when `--team-namespace` is given and after them otherwise, before any check. Neither stop happens with `--force`. A symbolic link is never followed. Without `--force`, a file that cannot be written removes the files this run wrote. |
| `--force` | `false` | Overwrite the files. Only a regular file is overwritten: anything else at either path stops the command before it writes. |
| `--dialect` | asked, default `a2a` | The agent's dialect: `a2a` or `kagent-v1`. |
| `--agent-url` | asked | The agent's URL. |
| `--agent-namespace` | asked | The agent's namespace. |
| `--team-namespace` | asked, default the agent's namespace | `crds` only: the team's namespace, where its ChatConnection, AgentBackend and Binding go. It must exist, because the commands create none. With `--source files` it is a usage error, and it is not asked. |
| `--agent-name` | asked | The agent's name. |
| `--channel` | asked | The channel, by ID (`C...`, or `G...`), or by name, with or without a leading `#`. A name is looked up with `conversations.list`, which needs a bot token and the scopes `channels:read` and `groups:read`; the Binding's file holds the ID. |
| `--agent-token` | `false` (asked) | The agent verifies tokens: the Binding's `identity.tokenSecretRef` names the Secret `agent-kourier-agent-token`, key `token`, in the Binding's namespace (the team's on custom resources, the release's with `files`), and the commands create it there. On custom resources the team's Role names it too. |
| `--namespace` | `agent-kourier` | The release's namespace, which the commands name. With `files` the resources are in it. |
| `--token-file` | | A file with the bot token, as for `dry-run`. Else `SLACK_BOT_TOKEN`. On custom resources it is the team's app's. |

The checks, in order:

1. A channel name is looked up.
2. The resources are loaded and checked.
3. With a bot token, a `conversations.history` request for the channel shows that the bot can read it (`channels:history`,
   or `groups:history` for a private channel, and the bot in the channel). The request asks for messages newer than the
   moment it is made, so it fetches none.

On custom resources the team's file is loaded with the broker's file loader, which defaults and validates each object.
The Binding's references to the ChatConnection and the AgentBackend are resolved as the broker resolves them, with every
Secret taken as present. With `files`, what the chart renders from the values is loaded.

Without a bot token the Slack checks are skipped and the command says so. Nothing is written unless every check passes.

With `files` the references between the resources are not checked, and on either route the Secrets are not. Those errors
show when the pod starts or, on custom resources, in the Binding's status.

On custom resources the commands it prints are the platform team's, `kubectl create namespace` and `helm install`, then
the team's, in its namespace:

- With `--agent-token`, the token Secret.
- The Secret `<team namespace>-slack`, from the file `$HOME/.config/<team namespace>/slack-secret.env` with `botToken=`
  and `appToken=` lines.
- A Role `agent-kourier-secrets-<team namespace>` that grants `list` and `watch` on those Secrets by name, and a
  RoleBinding of it to the ServiceAccount `agent-kourier` in `--namespace`, the chart's for the release `agent-kourier`.
- A `kubectl apply --dry-run=server` and a `kubectl apply` of the team's file.
- `kubectl get akbinding`.

With `files` they create the namespace, the Secret `slack` and, with `--agent-token`, the token Secret in `--namespace`,
and install the chart.

The `helm install` command names the chart version of the binary's own release. For a build that is not a release
(version `dev`) it names none, and Helm takes the newest chart.

Exit codes:

- 0 when the files are written.
- 1 when Slack rejects the token.
- 2 for a wrong option, answer, token file, values or resources, or an existing file.
- 4 for any other failure, such as Slack refusing the channel read.

## `agent-kourier ui`

Experimental. Serves a page on this computer for writing the Bindings, AgentBackends and ChatConnections of one
directory, and checks them with the code `agent-kourier try` runs. It listens on `127.0.0.1` only, over IPv4, and reads
no cluster and no chat platform. It writes to the directory only when a save is confirmed in the page. How to use it is
in [Author in the browser](../how-to/author-in-the-browser.md).

```text
agent-kourier ui [--config <dir>] [--port <n>] [--no-open] [--secrets <dir> [--agent-url <url>]]
```

| Flag | Default | Meaning |
|---|---|---|
| `--config` | `$AGENTKOURIER_CONFIG_DIR`, else `kourier/` in the working directory | The directory of resource files, read as `try` reads its `--config`: `*.yaml` and `*.yml`, not a name that starts with a dot, and not the files in a subdirectory, within try's bounds on a config. An entry named `*.yaml` or `*.yml` that is not a regular file, such as a subdirectory, stops the start (exit code 2). A directory that does not exist, or holds no such file, is an empty set, and a save creates the directory. An empty value is refused. |
| `--port` | `0` | The port on `127.0.0.1`; `0` takes any free port. From `0` to `65535`. |
| `--no-open` | `false` | Print the address and open no browser. Without it, the command opens the address with `open` on macOS and `xdg-open` on Linux, through a file that only its user can read, which it removes when it stops, so that the token is on no command line. |
| `--secrets` | | The directory of the Secrets that the page's agent check reads, as for `try --secrets`. It must be a directory. |
| `--agent-url` | | With `--secrets`: the agent's URL, an `http` or `https` URL whose host is `127.0.0.1`, `::1` or `localhost`, with no credentials, query or fragment, such as a `kubectl port-forward`. It takes the place of the AgentBackend's whole URL, path included, so it carries the path that URL has. The page offers the agent check only with both flags, and the check calls this URL only, never the URL an AgentBackend names. An agent at another address is checked with `try --agent`. |

The command takes options only: an argument is refused. As `try` does, it takes anything shaped like a Slack token out
of an error before it prints it. `--help` prints the usage on standard error and exits `0`.

At start it prints one line on standard output, the page's address, which holds a token new on every run, in the
fragment:

```text
agent-kourier ui (experimental): http://127.0.0.1:<port>/#t=<token>
```

When the browser cannot be opened, it says so on standard error and keeps serving. It serves until it gets SIGINT
(Ctrl-C), SIGTERM or SIGHUP; it then waits for the requests in flight, cuts those still running past the bound in
[Limits](limits.md#author-in-the-browser), and exits. The page's files are its own, and its API is private to the page,
with no version. What the server refuses, and the bounds it holds requests to, are in
[Limits](limits.md#author-in-the-browser).

| Exit code | Meaning |
|---|---|
| 0 | Stopped by SIGINT, SIGTERM or SIGHUP, also when requests still in flight were cut. `--help`. |
| 2 | A wrong command line, such as an argument, an empty `--config`, `--agent-url` without `--secrets` or not a loopback URL, or a `--secrets` that is not a directory; or a `--config` that cannot be read or is past try's bounds on a config. Nothing is served. |
| 4 | The port cannot be listened on, or anything else, such as the server failing. |

# Author in the browser

For anyone writing a Binding, its ChatConnection and its AgentBackend as files: at the end, you have edited them in a
page on your own computer, seen after each change the broker's problems at their line and what each example event
comes to, and saved the files to their directory.

!!! warning "Experimental"

    `agent-kourier ui` is new. Its page, its flags and what the page shows may change in a later version. The page talks
    to its server through an API that is private to the page and has no version: do not script against it.

`agent-kourier ui` serves one page on `127.0.0.1`, from the binary. The page edits the `.yaml` and `.yml` files of one
directory, and checks them with the code that [`agent-kourier try`](try-a-sample.md) runs: the broker's loader, its
reference check, its decode, its triggers and its prompt. It reads no cluster and no chat platform. It writes to the
directory only when you save, and applies nothing to a cluster.

## Before you start

- The `agent-kourier` binary, or Go at the version in `go.mod` and a checkout of the repository (then run
  `go run ./cmd/agent-kourier ui ...`). Releases after 0.13.0 attach the binary for macOS and Linux to the GitHub
  Release: see [The release](install-with-helm.md#the-release).
- A browser. The page's colours use the CSS function `light-dark()`, which MDN's browser compatibility data lists from
  Chrome 123, Firefox 120 and Safari 17.5. The page's own test opens it in Chromium only.
- The directory of your files, or a directory that does not exist yet. Keep the inputs you try out of it, as for
  `try`: the page reads every `.yaml` and `.yml` file in it as a resource.

## Start the page

```sh
agent-kourier ui --config kourier/
```

| Flag | Default | Meaning |
|---|---|---|
| `--config` | `$AGENTKOURIER_CONFIG_DIR`, else `kourier/` in the working directory | The directory of the files. An empty value is refused. |
| `--port` | `0`, any free port | The port on `127.0.0.1`. |
| `--no-open` | `false` | Print the address and open no browser. |
| `--secrets` | | The Secrets that the page's [agent check](#check-the-agent) reads, laid out as for `try --secrets`. |
| `--agent-url` | | With `--secrets`: the loopback URL of the agent that the page's agent check calls. |

The command prints one line on standard output:

```text
agent-kourier ui (experimental): http://127.0.0.1:<port>/#t=<token>
```

`<token>` is new on every run ([Limits](../reference/limits.md#author-in-the-browser)). It sits in the address's
fragment, which a browser does not send to the server. The page reads it once, takes the fragment out of the address bar
and the history entry, and keeps the token in the tab's session storage, so a reload of the tab finds it. Where the
browser blocks that storage, the token lasts until the page is reloaded. A tab opened without the fragment has no token,
and says to open the printed address. A tab of an earlier run does not work with a new one: open the address the new run
prints.

Unless you give `--no-open`, the command opens the address in your default browser: with `open` on macOS and
`xdg-open` on Linux. It never puts the token on a command line, where another user of the computer could read it. It
writes a file that only you can read, in the system's temporary directory, which sends the browser on to the address,
and hands that file to the opener. It removes the file when it stops. If the opener cannot start or fails, the command
says so on standard error and keeps serving. If no page opens, open the printed address yourself.

Use the address as it is printed, with `127.0.0.1`. The server listens there only, over IPv4, and no flag changes that.
A browser can send `localhost` to the IPv6 address `::1`, where another program of this computer may be listening.

Stop the command with Ctrl-C. It also stops on SIGTERM and on SIGHUP, which a terminal that closes sends. It waits for
the requests in flight for a while ([Limits](../reference/limits.md#author-in-the-browser)), cuts them, and exits `0`.
The files are held in memory, so what you did not save is lost. The page asks before you close a tab with unsaved
changes, and says so when its server does not answer.

A wrong command line exits `2`, and so does a directory that cannot be read or is past the bounds on
[the config of `try`](../reference/limits.md#try-an-input-before-you-go-live): nothing is served then. A port that
cannot be listened on exits `4`. The [command line reference](../reference/cli.md#agent-kourier-ui) has the rest.

### What the server refuses

Any program of this computer can connect to the port, and so can a page of another site in the same browser. The
server takes a request only when:

- its `Host` header is exactly `127.0.0.1:<port>` or `localhost:<port>`. Any other is refused with status 403, a name
  that another site pointed at `127.0.0.1` among them;
- it carries no `Origin` header, or the page's own. Any other is refused with status 403;
- for the page's API, it carries the token in a header of its own. The page's own files, its script, styles and
  fonts, are served without it, and nothing else is;
- for a call that sends a body, the body is JSON, and within
  [the bound on a request](../reference/limits.md#author-in-the-browser). Past it, the request is refused with status
  413 and changes nothing.

Every answer the page's handler gives, its refusals included, carries a content security policy that lets the page load
scripts, styles, fonts and images, and connect, only to its own origin, with no inline script or style, and lets no page
frame it. A request too malformed for Go's HTTP server to pass to the handler is answered by that server, with a
status such as 400 or 431, and without those headers. The page loads nothing from another host. The server sends no
request of its own but the agent check, which goes to `--agent-url` alone.

## Start a set

The command reads the directory as `try` reads `--config`: its `.yaml` and `.yml` files, not those whose names start
with a dot, nor the files in a subdirectory. An entry with such a name that is not a regular file, such as a
subdirectory named `old.yaml`, stops the start (exit code `2`). The command does not read the files again while it
runs, except to compare them when you save.

A directory that does not exist, or that holds no such file, opens as an empty set, on a start screen:

- **From a recipe.** The recipes carried in the binary, which are the `kourier/` files of the
  [shipped recipes](recipes.md), each with the example events it has. Choosing one makes its files the set.
- **From nothing.** **Start empty** opens the set with no file, and you
  [add each object](#add-a-connection-a-backend-or-a-binding).

Nothing is written until you save. A save into a directory that did not exist creates it.

## Read the checks

After each change the page asks its server for a check: at once for a choice or a button, and once typing has paused
for text. The answer is the broker's own:

- **Objects.** A row of every object of the files, each with its state: no problem, the number of its problems, or
  unused, for a ChatConnection or an AgentBackend that no Binding names.
- **Problems.** Every problem the broker's loader finds or, once the files load, every reason its reference check gives
  for refusing a Binding. Each is marked at its line: the line of its path in the file, or of the nearest part of the
  path that the file has, as for a required field that is missing. A YAML error is marked at the line it names. Choose a
  problem to open its object there.
- **The header.** What the check came to: no problem, the number of problems and of example events not as expected, or
  "No verdict" when the files do not load. While the set differs from the directory it says "Changed, not saved".

The YAML view is the file's text with its line numbers, and a mark on each problem's line. Tab moves the focus out of
it: indent with spaces.

A problem that stops the loader stops every example event, as it stops `try`. The events pane says "No verdict", with
a button to show the problem.

## Try the example events

Open a Binding. Its example events are the built-in samples for its connection's platform, the ones `try --samples`
lists:

- The samples that carry an expectation for this Binding, by its namespace and name, are listed first. They run on
  every change, and the header counts them.
- The others run when you choose one, with no expectation.

A report has the parts of `try`'s report: what the connection decoded, what each trigger did, the fields and the
thread, the first turn or why there is none, and the outcome ([Read the report](try-a-sample.md#read-the-report)). Each
place where a trigger turned the event away is a button, **Show in the form**, that opens the Binding's form at that
rule. **Show the event** shows the event: a webhook event's headers and body, or a message case.

Open a webhook ChatConnection, and choose an event, to see each field the connection decodes from it: its kind, where
it was read from and its value. The event is tried on a Binding that uses the connection: the first, by name, that the
broker accepts, else the first by name. With no such Binding, the page says it needs one.

**Try an event of your own** takes one of the inputs that `try` takes: a webhook event's headers and body, a message
case (YAML), as `try --input` takes one, or a Slack message's JSON, as Slack's API returns it. It runs as `try` runs
its input, with the same bounds, so an input past one shows as a problem of the input. While it is chosen it runs again
on every change. The command keeps one such event, in memory, for the run, and never saves it.

The page does not cover what `try` does not:

- A Binding or a ChatConnection on Microsoft Teams: the page says "the preview does not cover Teams: its files are
  still checked".
- A Binding with a `mention` or `personMessage` trigger: the page says "the preview does not cover mention and
  personMessage triggers: they are still checked".
- The signature, rate limits and the daily cap, session state, cooldowns, and the rest that
  [`try` cannot check](try-a-sample.md#what-try-cannot-check).

## Edit a Binding in the form

A Binding has two views, **Form** and **YAML**. The form edits:

- its backend, its connection and its channel;
- its triggers, added and removed, and for each its type, a `botMessage` trigger's `from.id`, its `match` and `exclude`
  rules, its `extract` entries, its `promptTemplate`, and its `limits`.

A trigger's `thread` is shown, and is edited in the YAML view. What the form offers comes from the broker's own lists:
the trigger types of the connection's platform, the fields a rule may read, and the names a template may read.

An edit changes only the lines of what it sets. Every other byte of the file, comments included, stays as it was. The
server checks that the edited file reads as the old one with that one change. When it does not, the edit is refused,
nothing changes, and the form says to make the change in the YAML view. The YAML view shows the file with the edit
made. While a form edit of a file is not answered, the YAML view of that file is read-only. Text typed in the YAML
view is sent before the form makes an edit of that file.

Beside each rule the form shows the chosen event's value for the rule's field, and marks the rule that the event's
report names as the one that turned the event away. It marks no other rule: the report does not say whether the others
held, and the page does not run a regular expression itself.

Some documents have no form that edits:

- A Binding whose YAML does not parse has no form until it does.
- A Binding with a merge key (`<<`), a tagged, complex or null key, two keys the loader reads as one, a carriage return
  inside a line, a byte order mark, or a line break other than a line feed (U+0085, U+2028 or U+2029) has a form that
  shows the values and takes no edit. The form says why.
- A rule or an extract entry whose name holds a `.` or a `[` is shown, and is edited in the YAML view.

## Add a connection, a backend or a Binding

**Add an object**, under the objects, adds one of:

- a ChatConnection for Slack, for Microsoft Teams, the webhook connection of one of the webhook recipes, or an empty
  webhook connection;
- an AgentBackend of dialect `a2a` or `kagent-v1`;
- a Binding, once the set has a ChatConnection on Slack, Microsoft Teams or webhook, and an AgentBackend of dialect
  `a2a` or `kagent-v1`. It names one of each. On a `kagent-v1` backend it also asks for the agent's name and namespace.

**Add a Binding** is also offered beside a connection or a backend that no Binding uses.

A ChatConnection on Slack or Microsoft Teams, or from a webhook recipe, starts from that recipe's file, comments
included. When you give it another name or namespace than the recipe's, its first line says that the comments are
written for the recipe's. The other objects start from a short text whose comments say what to replace. Each added
object goes in a new file of its own, `<kind>-<name>.yaml` in lower case. A ChatConnection or an AgentBackend is offered
the namespace the set already uses, else `default`. A Binding takes its connection's namespace. A Binding added with no
channel gets a placeholder in the platform's shape, such as `CREPLACEME` on Slack, one that no Binding on the connection
holds yet: replace it. An add is refused, and nothing changes, when the set has an object of that kind, namespace and
name, or a file of that name in any case.

## Save

**Save** shows what a save would write before it writes anything. The page reads the directory again and shows, for each
file that differs from it, a diff with up to three lines around each change, and a new file whole. A `␍` marks a
carriage return. Under **Before you save** it warns of each problem, each example event that does not come to what its
Binding expects, each file that changed on disk, and each file to replace that is a symbolic link. You can save with
problems. Nothing is written until you confirm.

A save:

- writes only into `--config`, and only files whose names are plain `.yaml` or `.yml` names. It never deletes a file:
  the page has no change that removes one.
- writes every changed file or none, with two exceptions. If a rename onto a file fails, the save puts back the files
  it had replaced; a file it cannot put back keeps the new text, and the command's log names it, unless the line is
  cut at [the bound on an error's text in a log line](../reference/limits.md#what-the-broker-keeps-and-logs). If the
  command dies or the computer stops in the middle of a save, some files can hold the new text and others the old
  ([Limits](../reference/limits.md#author-in-the-browser) says how a save writes, and what it leaves then).
- keeps the permission bits and the group of each file it replaces. When you are not in the file's group, the file gets
  the group a new file gets, and no group access. A new file is made with 0644, less the umask.
- refuses to replace a file that is a symbolic link: change the file it points to outside the page. The diff shows the
  text it points to.
- writes nothing when a file changed on disk since the command read it or last saved it, was removed, or appeared in the
  directory: the page names each file. It checks before and after it writes the new texts beside the files. A file
  changed after that second check, and before the save renames onto it, is overwritten. The conflict stays until the
  file on disk is as the command read it or last saved it. To keep both, copy what you need from the page, stop the
  command and start it again, which reads the files as they are; or put the files back as they were, and save again.

Line endings: the YAML view is a text area, which ends every line with a line feed. A file whose every line ends with
CRLF is sent back with CRLF. A file with mixed line endings is sent with a line feed on every line from its first edit
in the YAML view, and saved so: the diff shows the carriage returns that go. A form edit writes each new line with the
line ending of the line it follows, and changes no other line.

## Check the agent

The page checks an agent only when the command was started with both `--secrets` and `--agent-url`:

```sh
kubectl -n docs-agent port-forward svc/docs-agent 8080:8080
agent-kourier ui --config kourier/ --secrets ~/.config/agent-kourier/secrets --agent-url http://127.0.0.1:8080/a2a
```

`--agent-url` takes the place of the AgentBackend's whole URL, path included, so give it the path that URL has. The
example is for the `docs-agent` recipe, whose AgentBackend's URL is
`http://docs-agent.docs-agent.svc.cluster.local:8080/a2a`; an agent served at its root takes no path.

`--secrets` is laid out as for [`try --agent`](try-a-sample.md#check-the-agent): `<dir>/<namespace>/<name>/<key>`, each
a regular file, not a link, that gives the group and others no permission. `--agent-url` must be an `http` or `https`
URL whose host is `127.0.0.1`, `::1` or `localhost`, with no credentials, query or fragment. Any other stops the start
(exit code `2`).

Open an AgentBackend. The page shows what its check would do: the URL it calls, which is `--agent-url`, the Binding
whose credentials it sends, and the files under `--secrets` it reads for them. The Binding is the first, by name, that
uses the backend and that the broker accepts, else the first of them all. **Check the agent** fetches the agent's card
with those credentials, as the Binding's `BackendReachable` condition does. It sends the agent no turn.

The check calls `--agent-url` and nothing else: never the URL that the AgentBackend names, whatever the page's files
say. Which Secrets it reads follows the files as the page holds them, unsaved text included. An agent that is reachable
only at another address is checked with `agent-kourier try --agent`.

Of the agent's own words the page shows two:

- the name on its card, with every value the check read from a Secret, and any text shaped like a credential, replaced
  with `[redacted]`;
- the cause of a failure, with text shaped like a credential replaced with `[redacted]`. The cause is not checked
  against the values read, because it also names the Binding, the Secrets and the headers that the page's files chose.

A known limit follows: an agent that puts a credential the check sent it (the Binding's token, or the value of one of
the AgentBackend's headers) into an error can have it shown in the cause, on the page, when the value has no shape the
redaction knows.

Without both flags, the page does not offer the check and says which flags it needs.

## Limits

Every bound of the page and its server, and what happens past each, is in
[Limits](../reference/limits.md#author-in-the-browser): the request body, the token, the pause before a check, where the
agent check sends credentials, the checks at once, what the check shows of the agent's words, the diff of a save, and
the names of added files. The files, an event of your own and the agent check are held to the bounds of
[`try`](../reference/limits.md#try-an-input-before-you-go-live).

Once the files read right, apply them, and check the Binding's status as [Write a Binding](write-a-binding.md#check-it)
says.

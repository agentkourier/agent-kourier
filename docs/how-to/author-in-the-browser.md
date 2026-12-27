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

A directory that does not exist, or that holds no such file, opens as an empty set, on a start screen. A panel says
what a set is, with a picture of one and a sentence under it on each of a ChatConnection, a Binding and an AgentBackend,
and how to start without a recipe. The recipes are beside it, or under it in a window narrower than 1100px:

- **From a recipe.** The recipes carried in the binary, which are the `kourier/` files of the
  [shipped recipes](recipes.md), after a line that says what a trigger and an example event are. Those with example
  events come first, each with its events; the others follow as short cards under **Without example events**. Choosing
  one makes its files the set.
- **From nothing.** **Start empty** opens the set with no file, and you
  [add each object](#add-a-connection-a-backend-or-a-binding): first a ChatConnection and an AgentBackend, since the
  form offers a Binding once the set has both. Until the first add, the panel stays and says so, and the add form takes
  the recipes' place, with the focus on its first control; **Cancel** closes it, and **Add an object** opens it again.
  **Start from a recipe**, on the panel, goes back to the recipes, with the focus on the first.
- **Files you already have.** Start the command with their directory, `agent-kourier ui --config <directory>`.

Nothing is written until you save. A save into a directory that did not exist creates it.

### Go back to the start screen

Over a set, the header's title, the mark with **Agent Kourier ui**, is a button that shows the start screen. Its tooltip
says **Back to the start screen**, and the name is underlined while the pointer is over it or the keyboard's focus is on
it. On the start screen the title is no button. The browser's **Back** does the same from a set, and **Forward** goes
back to the set: the page adds one entry to the history for a set, and nothing to the address. **Back** from the start
screen leaves the page, which asks first when the set has unsaved changes. A reload asks the running command for the
set, which it holds in memory with every edit it has taken; it does not read the directory again. The page then shows
the screen of the entry it is on.

The start screen is only a view: the set, the text you typed, the form's edits, the open object and the event chosen
stay as they were, and text still in [its pause](../reference/limits.md#author-in-the-browser) is sent as usual. The
header still speaks of the set: its verdict, "Changed, not saved" or "Not saved yet", and **Save**, which works there.
**Back to your files** leads the panel, with what the files are, such as "3 files, changed, not saved" or "3 files,
not saved yet". It opens the object that was open, with the focus on the control that had it.

### Start another set

A recipe or **Start empty** takes the place of the set only while no directory holds it: the command read no file from
the directory when it started, and no save has written one. The new set's files are in memory, as a first recipe's are,
and nothing on disk is removed or written.

Before it replaces a set, the page asks, naming the recipe or the empty start and how many files it replaces. **Keep my
files**, which has the focus, and Escape keep them; **Replace with ...** replaces them. It does not ask when the set has
no file, or when its files are a recipe's as it was chosen, no edit was made to them in this page, and nothing is typed
in an add row of the Binding form or in the open add form. If the set changes after the page asked, or after you chose
an unedited recipe, by an edit or a replacement in another tab, nothing is replaced and the page says so; the changes
this tab sends before the replacement, such as text typed just before, do not count. A replacement keeps nothing of the
old set: text the server had not taken, form edits, the open object, the event chosen, folds and the add form's values
go with it. Another tab of the page shows the new set and says that it was replaced there; an edit it sends for the old
set changes nothing.

Once the directory holds the set, because the command read files from it or a save wrote there, the start screen is
headed **Your set of files** and offers no recipe and no empty start, and the server refuses both, with status 422, and
changes nothing. Every recipe has the same three file names, `chatconnection.yaml`, `agentbackend.yaml` and
`binding.yaml`, so a recipe in its place would, once saved, write over the directory's files. For another set, start the
command with another directory: `agent-kourier ui --config <another directory>`.

## Read the checks

After each change the page asks its server for a check: at once for a choice or a button, and once typing has paused
for text. The answer is the broker's own:

- **Objects.** Under the header, headed **Where the event goes**, [the route](#follow-an-event-along-the-route) of the
  open Binding: the event shown, its ChatConnection, the Binding and its AgentBackend, each object a button that opens
  it. Under the pointer an object's name is underlined and a ring is drawn around it; a stop of the route, in a window
  narrower than 1100px, has the ring around its words instead, and an object that is not on the route keeps it around the
  whole button. A screen reader hears each as "Open", the object's kind and name, then what its stop says and its
  state, such as "Open Binding github-reviews, trigger 0 matches it, no problem", with what tells it apart from a twin
  in brackets after the name, such as "Open AgentBackend github-agent (acme-webhooks), no problem". The objects that are not on
  the route follow, one button each, with **Add an object** at the end, which shares
  the route's line in a window at least 720px wide when no other object is listed. A button names the object's kind and
  name. When another object has the same kind and name, it adds the namespace, or, when the namespace does not tell them
  apart, the file too, and the document in a file of several. An object with problems shows their number, and a
  ChatConnection or an AgentBackend that no Binding names says "unused". Any other object with warnings has a mark,
  whose tooltip, and a screen reader, say how many: amber when any of them is not a value to fill, with the values to
  fill after, such as "1 warning, 1 value to fill", and neutral when all are, such as "2 values to fill". The open
  object is marked, and a screen reader hears it as the current one. The editor's heading names the open object and its
  file, and its namespace and platform when it has them.
- **Problems.** Every problem the broker's loader finds or, once the files load, every reason its reference check gives
  for refusing a Binding, listed at the top of the editor; with none, there is no list. Each problem of a file reads as
  a link: it names its object first, when it is of one, its kind and name underlined, then its file, line and path,
  then what is wrong;
  under the pointer its border takes the colour of its words. Each is marked at its line: the line of its path in the file, or of the
  nearest part of the path that the file has, as for a required field that is missing. In the form of a Binding or of a
  webhook connection, a problem whose path has a control there also shows right under that control, in red, with the
  broker's words, such as "required" under an emptied **Prompt template**; one whose control is in a trigger that is
  closed shows under the trigger's heading. Choose a problem to open its object there: in the form, its trigger opens,
  and its control is scrolled to the middle of the view and takes the focus; a problem with no control in the form opens
  the YAML view at its line.
- **A YAML that does not parse.** It says "The YAML does not parse near line N:" and then the parser's own words, such
  as "did not find expected node content", and the gutter marks line N. In a file of several documents it names the
  document: "The YAML of document 2 does not parse near line N". The parser names the line of the mistake or the line
  before it, so look at line N and the line after it. A key repeated more than once in a document says each further
  repeat with its own line ("; line 13: key "url" already set in map"). A mistake the parser gives no line for, such as
  a control character, an alias whose anchor is not there or a separator line with text after `---`, says "The YAML
  does not parse:" and the parser's words, and is marked at its document's first line. `agent-kourier try` prints the loader's own text for
  the same problem, which counts its lines from the document's start.
- **Warnings.** Once the files load, what Agent Kourier accepts as written and that is not finished, the same warnings
  `agent-kourier try` prints. A `webhookEvent` trigger with no match rule, which matches every event on its Binding's
  channel, follows the problems in the list, in amber. It is marked at its line as a problem is, and in the Binding form
  under the trigger's empty **Match**; a trigger's heading counts its own. A warning names its object and reads as a
  link, as a problem does: choose it to open its object there. A warning stops no event and no save.
- **To fill before you deploy.** The other warning, a value that holds `REPLACE` in upper case, is a value of your own
  left to fill: the recipes and the starting texts of the add form write one wherever your value goes, such as
  `CREPLACECI`, `B0REPLACEME` or `REPLACE-ME`. These have a list of their own, after the problems and warnings, in a
  neutral tone: one line for each, with its object, what the value is and what it holds now, such as "Binding
  ci-failures: the channel's ID, now CREPLACECI". Choose a line to open its object at the value. In the Binding form
  the field says "To fill:" and what it is, and a trigger whose value is to fill says "to fill" on its heading. On the
  route an object whose only warnings are values to fill has a neutral mark, which says how many.
- **The header.** What the check came to: no problem, the number of problems and of example events not as expected, or
  "No result" when the files do not load. With no problem and values to fill and no other warning, it says so in a
  neutral tone, such as "Works with its example events · 3 values to fill", or "3 values to fill" when no Binding with
  example events is open. With other warnings it says so in amber, with the values to fill after them, such as "1
  warning, 2 values to fill", or "1 warning, no problem" when none is to fill, with the example events as expected after
  it when the Binding has some. A problem, or an example event not as expected, outranks a warning, and the header then
  names no warning. While no file of the set is in the directory, a recipe or an empty start not saved yet, it says
  "Not saved yet"; once the files were read from the directory or saved, while the set differs from it, it says
  "Changed, not saved". After a save it says how many files the save wrote, such as "Saved 3 files", which opens on
  their names. A screen reader hears the result whenever a check changes it, from a line that is hidden from the
  eye. The header is as tall whatever a check says, so that a check does not move the page under it: in a window at
  least 720px wide it has one height for a set, and from 900px the start screen's too. The start screen shown over a
  set has the set's header.

The YAML view is the file's text with its line numbers, and a mark on each problem's line, in amber on each line whose
marks are warnings that are not all values to fill, and in a neutral tone on each line whose only marks are values to
fill, whose tooltip says "To fill:" and what the value is. Tab moves the focus out of it: indent with spaces.

A problem that stops the loader stops every example event, as it stops `try`. Its message is said once, in the list
at the top of the editor. The events pane says "No result" and that no event runs until it is fixed. For a problem in
a file, it has **Show the problem**, which opens the first problem as choosing it in the list does.

### Follow an event along the route

The route, under the heading **Where the event goes**, is drawn for the open Binding, and is a list of four stops: the
event whose report is shown, the Binding's ChatConnection, the Binding, and its AgentBackend. The line between them is
solid as far as the event went and dashed after it. Each object's stop says what it did with the event, in the words of
the event's report:

| Stop | What it says |
|---|---|
| ChatConnection | how many fields it read from a webhook event; that the Slack adapter handed the message on; or that it dropped the event, and why, such as "dropped: no channel in it". A Slack message of a bot that no `botMessage` trigger names says "dropped: no trigger names this bot": look at the Binding's triggers. |
| Binding | which trigger matches the event ("trigger 0 matches it"), closes its thread, or matches it with its turn refused; that the triggers did not match it ("trigger 0 did not match", "2 triggers did not match"); that it was excluded ("trigger 0 excluded it", or, when several triggers missed it and one at least excluded it, "excluded: 2 triggers did not take it"); or that the event is of another channel, or a bot's reply in a thread, which no trigger is tried on. |
| AgentBackend | "would get the first turn", or "not called". The preview calls no agent. |

Only the stop where the event ended is marked: with a tick when the event came out as its expectation says, with a
warning when it did not, and with no mark for an event that has no expectation, such as one of your own. A kept event
that came out as kept, and was kept as one that starts no run, is marked with a minus, not a tick: "it ended here, as
kept". A code the page has no words for is shown as the code.

The stops keep their places, and the route its height, whatever the event did: a check moves the line and the words,
not the stops. In a window at least 1100px wide each stop's words are beside it, and from 720px under it; in a narrower
window the route goes down the page.

The route is the Binding's as its file is now, even when you edit the Binding in another object's YAML; renamed or
removed there, it is no longer the Binding the route was of, and the page says to open one. A Binding renamed while it
is open keeps its route. When you open a Binding, its route is drawn at once, and its event once the check of it comes
in; until then the event's stop says "No event shown". While a ChatConnection, an AgentBackend or a file is open, the
route of the last Binding opened stays, with no event on it, and the event's stop says "Open the Binding to see an
event on it"; before you open a Binding, the page says to open one. There is no route, and the page says why in its
place, while the files do not load, while the set has no Binding, and while the open Binding's connection or backend is
not in the set. Every object is still a button then. Whenever there is no route, before you open a Binding too, the
objects are listed in the route's order: the ChatConnections, then the Bindings, then the AgentBackends, each kind by
name, and any other document after them in the order of the files.

## Try the example events

Open a Binding. Its example events are the built-in samples for its connection's platform, the ones `try --samples`
lists, each with that platform's icon, a webhook's or a chat's. While the files do not load, a Binding's platform is not
known, and its events have a plain icon. Before them, under **Your example events**, come the events you kept for this
Binding ([Keep an event as an example](#keep-an-event-as-an-example)):

- The samples that carry an expectation for this Binding, by its namespace and name, are listed first. They run on
  every change, and the header counts them.
- Next come the samples of the connection's integration. They are the samples for a Binding that uses the same
  connection, by the namespace and name each sample is for, such as the recipe's own Binding beside a second one you
  added. When you added the connection in this run with **Add an object**, from a recipe's connection, they are that
  recipe's samples. They are also the samples that mark at least one header as read (the header of the event's type,
  such as `X-GitHub-Event`) when the connection reads every header they mark, as a field's `header`,
  `delivery.header` or `verify.header`, the names compared in any case. The page knows which recipe a connection was
  added from by the file the add wrote, and only while the command runs: it is in no file, so a new run of
  `agent-kourier ui` that reads the saved files again has lost it, and it is lost too when a recipe or an empty start
  takes the set's place. The Jira and Linear samples mark no header, since their connections read the event's type
  from the body: once that is lost, they come first only on a Binding of a connection that their recipe's Binding
  uses. On a connection with other header names that the add did not write, and that no sample's Binding uses, no
  sample comes here. These carry no expectation either, and say so as the others do.
- The others run when you choose one, with no expectation. Until then, while the files load, each says "not run, runs
  when chosen", and on a Binding "no expectation for this Binding". They are behind **Other example events**, in a box
  that scrolls when they are more than it holds.

Each sample says what its event is, such as "a draft pull request". On the Binding it carries an expectation for, it
also says what that Binding does with it, such as "which an exclude rule turns away"; elsewhere that part is left out,
since it is true of that Binding only. `try --samples` shows both parts.

A recipe's example events become yours when you start from it: the page keeps a copy of each of the recipe's samples as
a [kept example event](#keep-an-event-as-an-example) of the set, under the sample's own name, such as
`github/pull_request.opened`, with its body, its headers and the expectation the recipe gives it. They are listed under
**Your example events**, are saved under `examples/` with the rest of the set, follow a trigger you move, and can be kept
again or removed like any kept event. A Binding does not list a sample that one of its kept events has the name of: it
lists the kept event. Started over a directory that already holds kept events, and no file of a set, the copies join
them, after them, and a sample whose name is already kept is not copied: the kept one stays as it is. When the
directory's kept events do not read, nothing is copied, and the recipe's samples are listed as samples. A recipe whose
copies would take the set past 64 kept events, or past a bound on their files, is refused, and the set stays as it was.

A set saved before recipes kept their examples has no copies, so its Binding lists the recipe's samples with their
expectations. When one of them does not come to what the Binding expects, its report has **Keep what it comes to now**,
which keeps it as a kept event of the set, under its own name, with its body and headers and what it comes to now. From
then on it is listed once, as kept. While the directory's kept events do not read, the button is not offered there.

When the events are not split in two, because every event, or none, is listed first (your kept events count as listed
first), they are one list, which scrolls in a box of its own when it has more than six. A box keeps its scroll when you
choose an event in it, and the page does not move.

The list stays as it is when you choose an event: the report of the event shown comes under it. Choosing the event
shown again keeps its report open. **Close the report**, beside the report's title, closes it and puts the focus back on
the event, which opens it again. With the keyboard, the next control after the event shown is **Go to its report**,
which is seen only while it has the focus, and moves the focus to the report's title.

A report has the parts and the words of `try`'s report ([Read the report](try-a-sample.md#read-the-report)), in an
order of its own, which puts the result and its cause first:

1. Whether the event came to what is expected of it, and the outcome, unless the expectation already says it.
2. What each trigger did, and the fields and the thread of a match: a match rule that "did not match" the event's
   value, or an exclude rule that "matched" it. Each place where a trigger missed the event is a button, **Show in the
   form**, that opens the Binding's form at that rule.
3. The first turn, drawn as the message the agent would get, in a bubble that scrolls, or why there is none. The part
   starts with what a turn is: the message the agent is sent.
4. **What the connection read** for a webhook event, or **Message, as the Slack adapter hands it on** for a message,
   each with its number of fields, folded: open it to see the decode, or the message. When no trigger saw the event, because
   the connection dropped it or it is of another channel, what the connection read is the answer, and is shown open in
   the triggers' place. A message that the Slack adapter drops is shown open too. A webhook event the connection drops
   says so first, with what dropped it in brackets in `try`'s words, then why ([A dropped event](#a-dropped-event)).
5. **Show the event**, which shows the event: a webhook event's headers and body, or a message case.
6. In small text, what was not checked or not evaluated, such as the signature and rate limits.

The page checks again after every change, and draws the report anew: a fold you opened stays open for that event until
you open another object. The focus stays where it was, on a fold, on the event's text or in the first turn's box, and
the first turn's box keeps its scroll.

Open a webhook ChatConnection, and choose an event, to see each field the connection decodes from it: its kind, where
it was read from and its value. Its example events are the webhook samples, each saying only what its event is. None
carries an expectation there, and none runs until you choose it. Listed first, with your own event, are the samples of
the connection's integration, as on a Binding; the others are behind **Other example events**. While the files do not
load, no Binding is known to use the connection, and only the recipe it was added from and the headers count. When no
sample is listed first, only your own event is, and with none of your own the samples are one list. The event is tried
on a Binding that uses the connection: the first, by name, that the broker accepts, else the first by name, whichever
Binding the sample is for. With no such Binding, the page says it needs one.

Each Binding and each ChatConnection keeps the event chosen on it while you open other objects, with its report closed
if you closed it, **Other example events** open if you opened it, and the list that scrolls where you scrolled it: when
you open it again, it shows them as you left them, and a scroll you make after that stays. What an object keeps while
another is open goes when it is renamed, when it moves in its file because a document above it is added or removed, when
another document has its kind, namespace and name too, when its kind, namespace or name cannot be read, as after a YAML
syntax error at or above them, even once the text is put back, and when another recipe or an empty start replaces the
set. An event that the object no longer lists when you open it again, such as a sample of another platform once its
connection's platform changed, is dropped, and the object shows what it shows the first time you open it.

**Try an event of your own** takes one of the inputs that `try` takes: a webhook event's headers and body, a message
case (YAML), as `try --input` takes one, or a Slack message's JSON, as Slack's API returns it. It runs as `try` runs
its input, with the same bounds, so an input past one shows as a problem of the input. While it is chosen it runs again
on every change. The command holds one such event in memory for the run, and writes it to the directory only when you
keep it and save. While the files do not load, **Try it** is disabled, and the form says "The files do not load: fix
the problem first"; nothing is sent until they load.

While an example event is shown, the form has **Copy this event to edit**, with the event's name beside it and, under
them, what it fills: "Fills Headers and Body below." for a webhook event, or "Fills the case below." for a Slack
message's case, then "Nothing runs until you press Try it." It fills the form with that event's kind,
headers (one `Name: value` a line) and body, which you then edit and try. When the form already holds something else,
the page asks first, and **Keep what I typed** (or Escape) leaves the form as it was. On one of your kept events it also
fills in what the event is, under **Keep this event**. Copying an event saves nothing, and only **Try it** runs the
event.

On a webhook ChatConnection, and on a Binding of one, the form lists under its fields **What the connection reads**,
as the connection's spec writes it: each field, with the header it reads or the JSON Pointers into the body it tries
in order; where the channel comes from; the actor pointers; the thread's field and prefix; and the headers of the
delivery's ID and of the signature, which is not checked here. The list is left out for Slack and Teams, when the set
does not have the Binding's connection, and while the connection's document cannot be decoded.

### A dropped event

An event the connection drops (`unmapped`, `malformed`, `ignored` or `self`) says so first, the outcome's word in
brackets: its report's outcome reads "Outcome: dropped by the connection (unmapped)", and, with no expectation, such as
an event of your own, its row in the list reads "dropped (unmapped)". The row of an event with an expectation reads as
the others do, such as "unmapped, as expected". `ignored` leads with the drop only when the webhook connection or the
Slack adapter drops the event; a bot's reply in a thread, which no `botMessage` trigger is tried on, keeps the word
`ignored`, and kept, it is marked "no trigger, as kept". What the connection read then starts, for a webhook event, with
"Dropped by the connection", the outcome and its reason as `try` gives them, such as "(unmapped: no_thread)", then why,
in the words of the connection's spec:

| Reason | What the report says, and the way to change it |
|---|---|
| `no_thread` | The field the thread comes from and where that field reads its value, and that the event does not have it: "Its thread comes from the field number (/pull_request/number, /issue/number), which this event does not have, and the connection keeps no event without it." **Change the thread** opens the connection's form with the focus on **An event without it**, where **keep it as a thread of its own** lets such an event go on to the triggers ([Set the thread](#set-the-thread)). |
| `bad_id` | The same field, and that its value in this event fails the id check or holds a colon. Keeping an event without the thread does not keep this one, so **Change the thread** opens the form with the focus on the thread's **Field**. |
| `no_channel` | The pointers the channel comes from, and that the event has no channel there. The channel has no form: **Open the channel's line** opens the connection's YAML view with the cursor at the start of its `channel` line. |
| `no_actor` | The pointers the actor comes from, and that the event has none there, which the connection drops. |
| `self` | That the actor is the connection's identity, so the event is the agent's own. |
| `schema`, `depth`, `duplicate_key` | Only the outcome and the reason, which say the body is not one JSON object, is nested too deep, or holds a key it reads twice. |

A button opens the connection of the report: the open connection, or the connection of the open Binding. When the
connection's form takes no edit, **Change the thread** opens its YAML view at the thread's line instead. On the route
the connection's stop keeps its shorter words, such as "dropped: no thread in it".

### Keep an event as an example

Once your own event has run on the open Binding, **Keep this event** comes under the form. Say what the event is, in one
line, such as "a release published", and press it. The page keeps the event with what it comes to now, as the report
shows it: the outcome, the trigger that matched it, if one did, and the fields: every field the connection read from a
webhook event, or the values a trigger extracted from a message it matched. The server reads these from its own run of the
event, and the page sends none of them. The event is then one of
[your kept example events](try-a-sample.md#check-your-kept-example-events), the ones `try --examples` checks: listed
first on its Binding, under **Your example events**, run on every change, and counted in the header.

Above the button, the form says what the event will be kept as, in the words of a kept event's summary, from the
server's run of it: "It will be kept as: your webhook event, which trigger 0 matches." When no trigger takes the event,
because the connection drops it (`unmapped`, `malformed`, `ignored`, `self`) or no trigger matches it (`unmatched`,
`excluded`, `other_channel`, `other_bot`), the form first says "This event does not start a run.", and the button reads
**Keep it as an event that should not start a run**. What is kept is the same either way: what the event comes to now.
To keep an event that should start a run, write or fix the trigger first, try the event again, and keep it once the
form says a trigger matches it. For a Slack message's JSON, an event with a credential header, or a webhook body that is
not one JSON object, which Keep refuses whatever they come to (see below), the form says nothing of what it would keep.

Once kept, your event is listed once, as the kept event, which is chosen in its place, and the form of your own event
is emptied. **Copy this event to edit** on the kept event fills the form with it again.

A kept event that comes out as kept is marked with a green tick when a trigger takes it, and with a neutral mark, with
no tick, when it was kept as one that starts no run: "dropped, as kept" for an event the connection drops, and "no
trigger, as kept" for one that no trigger takes. Its report's expectation is neutral too. A kept event that no longer
comes out as kept is red, whichever it was kept as.

Its name is the Binding's name and what the event is, in lower case, such as
`github-reviews/a-release-published`, with `-2`, `-3` and so on added when the set already has that name in any case. A
kept webhook event keeps its body, written on one line with no space between tokens, and only the headers its
connection reads: those of its fields (a field's `header`) and of the delivery (`delivery.header`), the names compared in
any case, each written with `read: true`. Every other header is left out, the one the connection reads the signature
from (`verify.header`) among them, and the page names the headers it left out above **Your example events**, until the
next change. Keep runs the event again without them, and is refused when it then comes to another outcome, another
trigger or other fields. A message case keeps its message, with the Binding and the expectation.

Keep is refused, with the reason, and nothing changes, for:

- a Slack message's JSON: write it as a message case to keep it;
- an `Authorization`, `Proxy-Authorization` or `Cookie` header, as `--header` refuses them;
- a webhook body that is not one JSON object;
- what the event is when it is empty, longer than 120 bytes, or more than one line;
- a 65th kept event in the set, or a file past the bounds `try --examples` reads
  ([Limits](../reference/limits.md#author-in-the-browser)). Remove and Keep what it comes to now are held to the same
  bounds;
- an event that does not run on the Binding, such as a message case on a webhook Binding.

When a kept event no longer comes to what it was kept with, its report says how, and **Keep what it comes to now** writes
what it comes to now in place of what it was kept with. **Remove**, under the event, takes it out of the set.

Nothing is written until you save, which writes the kept events with the rest of the set: `examples/index.yaml`, and each
event's file, `examples/cases/<name>.json` for a webhook body or `examples/cases/<name>.yaml` for a message case, in
the directory the page saves into. A kept event is saved in the set's directory, which may be committed: take out of the
event anything that should not be, before you keep it. A save after **Remove** removes the event's file
([Save](#save)). A recipe or an empty start that takes the set's place leaves the kept events as the directory has
them, and a recipe adds the copies of its samples: any you kept or removed since the last save is lost with the set.

At start, the page reads `examples/` as `try --examples` does, with the same rules: it follows no symbolic link there.
When the kept events do not read, the page shows why as a problem, keeps no event, and writes nothing under `examples/`
until the command is started again.

Apply the set with `kubectl apply -f <directory>`, without `-R`: a recursive apply would also read the files under
`examples/`, which are not resources.

The page does not cover what `try` does not:

- A Binding or a ChatConnection on Microsoft Teams: the page says "the preview does not cover Teams: its files are
  still checked".
- A Binding with a `mention` or `personMessage` trigger: the page says "the preview does not cover mention and
  personMessage triggers: they are still checked".
- The signature, rate limits and the daily cap, session state, cooldowns, and the rest that
  [`try` cannot check](try-a-sample.md#what-try-cannot-check).

## Edit a Binding in the form

A Binding has two views, **Form** and **YAML**, switched at the end of the editor's heading. The form edits:

- its backend, its connection and its channel;
- its triggers, added, moved and removed, and for each its type, a `botMessage` trigger's `from.id`, its `match` and `exclude`
  rules, its `extract` entries, its `promptTemplate`, and its `limits`.

The form has the connection, the backend and the channel first, then the triggers under **Triggers**, whose heading says
"numbered from 0, first match wins".
Beside that heading, above the first trigger, are the type of a new trigger and **Add a trigger**, which adds one of
that type after the last, open, with the focus on its heading; in a narrow window they go under the heading. A new
`mention` trigger is its type alone: it takes no prompt and no limits. A trigger of any other type starts with the prompt
`REPLACE-ME: say what the agent should do with this event.`, which the checks warn of until you replace it, and with the
limits of the Binding's last trigger that sets `rateLimit` and `maxRunsPerDay` with each count a whole number, not negative, and `per`
not empty, or, when none does, 10 runs in any hour, 1 at a time and 40 a day
([Limits](../reference/limits.md#author-in-the-browser)). It has no rule, so a new `webhookEvent` trigger matches every
event on the Binding's channel, and the checks warn of that too, until you add one. A new `botMessage` trigger needs the
ID of the bot it takes messages from, which only you can give: until you fill in **Sender ID (from.id)**, the files do
not load, and the form says "required" under that field.

The broker refuses a trigger that has the same type, sender, `match`, `exclude` and `extract` as one before it, since it
would never run. So the type list offers no type whose new trigger would be such a duplicate, and says why beside it:
"mention (trigger 0 is a mention trigger already)", or, for a type with a trigger that has no rule (and, for
`botMessage`, no sender), "webhookEvent (trigger 2 of this type has no rule)" or "botMessage (trigger 2 of this type has
no sender and no rule)". The first type that is offered is chosen, unless you chose another. When no type is offered,
**Add a trigger** is disabled and the row says why, naming each type's trigger, such as "No trigger can be added:
trigger 2, a webhookEvent trigger, has no rule, so a new one would never run. Give trigger 2 a rule first.", and
**Open trigger 2** opens that trigger with the focus on its heading: the first such trigger that is not a mention
trigger, which no edit makes another. Once that trigger has a rule, or a `botMessage` trigger a sender, its type is
offered again.

Under **Channel**, the form says where the connection takes the channel from: a webhook connection's `channel.from`
pointers or its fixed `channel.value`, or, on Slack and Teams, what a channel ID looks like there. Each trigger opens
and closes, the first open at the start. Its `match` and `exclude` rules are two tables, "Match, every rule must hold"
and "Exclude, any rule turns the event away", each with the columns Field, Pattern and In this event, and, while a field
is left to add or the Binding's connection is a webhook connection in the files, a row under it that adds a rule: it says
"New rule", has a dashed border, shows no value of the event, and its empty pattern box says "a pattern". On a webhook
connection, the row's last line, after **Add the rule**, is **Add a field to the connection…**, and the Match table is there
even when the trigger has no rule and the connection names no field: see
[Add a field to a webhook connection](#add-a-field-to-a-webhook-connection). A Match with no rule says "No rule, so every event matches." Under the
first table of a trigger, the form says that each pattern is a regular expression, which matches anywhere in the value:
`^` anchors it to the start, and `$` to the end.

**In this event** is the value of the rule's field in the event whose report the events pane shows, `""` for an empty
one, or "not in this event" when its report has none for the field. While no event ran, it says why instead: "no
result" while the files do not load, or while the event chosen has not run, and "no event chosen" when none is, as after
**Close the report**.

A trigger's **Limits** are four fields, each labelled in words with its name in the YAML beside them, smaller:
**Runs in a window** (`maxRuns`), **Window (such as 1h; 10s to 24h)** (`per`, which the broker takes from 10 seconds
to 24 hours: [Limits](../reference/limits.md#write-a-binding-an-agentbackend-or-a-chatconnection)), **At once**
(`maxConcurrent`) and **Runs a day (0: no cap)** (`maxRunsPerDay`, where 0 sets no cap for a day).

A trigger's `thread` is shown, and is edited in the YAML view. What the form offers comes from the broker's own lists:
the trigger types of the connection's platform, the fields a rule may read, and the names a template may read.

### Move a trigger

Triggers are tried in order, and only the first that matches an event acts on it, so their order decides which trigger
acts on an event that more than one would match. An open trigger has **Move trigger N up**, except the first, and **Move trigger N
down**, except the last, beside **Remove trigger N**. A move swaps the trigger with the one above or below it: the lines of
each, from its dash to its last line, comments on and inside them included, change places. Comment and blank lines between
the two, and a comment above the first of them, stay where they are, so a comment written above a trigger does not go with
it. The server checks the result as it checks any edit. Triggers are numbered from 0, as in the YAML and in `try`, and a
moved trigger takes the number of its new place. It stays open or closed, keeps what you typed in it and did not add, and
the focus goes with it.

The kept example events of the Binding follow their trigger, in the same change: a kept event whose expectation names
trigger 1 names trigger 0 once trigger 1 moves up, and the other way round, and its line in the list says so. Nothing else
of a kept event changes, and the move runs none to write it: an event that more than one trigger matches can come to
another trigger after a move, and then misses until you press **Keep what it comes to now**. A recipe's example events
follow too, since the page keeps them as kept events when you start from the recipe
([Try the example events](#try-the-example-events)). In a set saved before that, which has no copies, the recipe's
samples do not follow: one that names either trigger misses after a move, unless the trigger now in that place matches
it too, and **Keep what it comes to now** keeps it as a kept event with what it comes to now.

Triggers written as one list in brackets (`triggers: [{...}, {...}]`) have no move buttons: the form says to write the
list one item per line to move its items. A move is also refused, and nothing changes, while the kept example events do not
read ([Keep an event as an example](#keep-an-event-as-an-example)), since their expectations could not follow it, and
when the kept events it rewrites would be past the bounds that every change of the kept events is held to: trigger 9
written as 10 takes a byte more in each kept event that names it. Only a Binding's triggers move: the server refuses a
move of any other list, and says so.

An edit changes only the lines of what it sets. Every other byte of the file, comments included, stays as it was. The
server checks that the edited file reads as the old one with that one change. When it does not, the edit is refused,
nothing changes, and the form says to make the change in the YAML view. The YAML view shows the file with the edit
made. While a form edit of a file is not answered, the YAML view of that file is read-only. Text typed in the YAML
view is sent before the form makes an edit of that file.

Beside each rule the form shows the chosen event's value for the rule's field, and marks the rule that the event's
report names as where the trigger missed the event: "Did not match" on a match rule or an extract entry, "Turned it
away" on an exclude rule. The trigger's heading says "did not match the event" or "turned the event away" in the same
way. It marks no other rule: the report does not say whether the others held, and the page does not run a regular
expression itself. The mark, and the one on the trigger's heading, are red,
with a red border on the rule, only when the event did not come out as its expectation says; for an event that did, or
that has no expectation, they are the same words and icon in no red.

Some documents have no form that edits:

- A Binding whose YAML does not parse has no form until it does: the page says "The form returns when the YAML
  parses."
- A Binding with a merge key (`<<`), a tagged, complex or null key, two keys the loader reads as one, a carriage return
  inside a line, a byte order mark, or a line break other than a line feed (U+0085, U+2028 or U+2029) has a form that
  shows the values and takes no edit. The form says why.
- A rule or an extract entry whose name holds a `.` or a `[` is shown, and is edited in the YAML view.

## Add a field to a webhook connection

A rule of a `webhookEvent` trigger reads one of its connection's fields. A field the connection does not read yet is
added in the connection's own form, which a webhook ChatConnection has as a Binding does: two views, **Form** and
**YAML**, switched at the end of the editor's heading, the form first. The page keeps the view you choose for every
webhook connection for the rest of the run, apart from a Binding's. A ChatConnection on Slack or Microsoft Teams has no
form.

To add one from the rule that needs it, press **Add a field to the connection…**, the last line of the row that adds a rule
to the trigger's Match or Exclude, after **Add the rule**. The row is there even when no field is left to add: its Field list then says "No field left
to add", and **Add the rule** is disabled. The connection opens in its form, with the focus on the name of a new field.
Once the field is added, **Back to Binding `<name>`**, above the fields, opens the Binding again at that row, with the
new field chosen.

The form shows the connection's platform and the Bindings that use it, then its thread under **Thread**
([Set the thread](#set-the-thread)), then its fields under **Fields**, with how many it has of the 32 the API allows, in
a table:

- **Name**, the name the rules and the template read.
- **Reads from**: **A header**, with the header's name, or **JSON Pointers into the body**, one a line, tried in order.
  A field with more than one pointer has **Remove** beside each, and **Add a pointer** adds an empty one after the last,
  up to 8, with the focus on it. Choosing the other source adds it, empty, and removes the one the field had. Until you
  fill it, the broker reports the field as a problem.
- **Kind**, `id` or `text`. A field that names no kind is `text`, which the list says as "text (the default)". Under
  the column's header, the form says what each is for: "id: an identifier the thread and the prompt may read" and
  "text: free text: rules match it, and the agent gets it as untrusted text (the default)". The list is wide enough to show each choice whole.
- **In this event**, with an event chosen on the connection: the value the connection's decode read from it, "reads
  nothing from this event" when the field read no value from it, or "the decode did not reach it" when the event did not
  run or the decode ended before the fields. With no event chosen it says so.
- **Remove**, which removes the field.

Under the table, the row that says "New field" adds one after the last, from its name, where it reads from, its header
or its first pointer, and its kind: with **Add the field**, in the style of the fields before it, such as a recipe's
one-line `{name: …, from: […]}`. A kind that is the default is left out of the file. A field with no name is not
added: the row says "Give the field a name." With 32 fields the row is not there, and the form says to remove one to add
another.

The connection's identity, verify, channel, actor and delivery are edited in the YAML view, and the form says so. Its
edits are made and checked as the Binding form's are: each changes only the lines it sets, and is refused when the
edited file does not read as the old one with that one change. Of a ChatConnection, the server takes an edit only when
its document says `platform: webhook`, and then only an edit inside one field of `spec.webhook.fields`, a field removed
from the list or appended to it, or the list added to `spec.webhook` as its `fields` key; or an edit inside
`spec.webhook.thread`, an entry added to it, the thread removed, or the thread added to `spec.webhook` as its `thread`
key. It refuses any other edit of a ChatConnection, renaming, removing or replacing the list included, and renaming or
replacing the thread, and says that only a Binding and a webhook connection's fields and thread have a form. It refuses
a field moved up or down in the list too, and says that only a Binding's triggers move. What a field may be, its name,
its pointers, its header and its kind, is the broker's own check of the files: a problem of a field is in the list of
problems and under that field's control, and choosing it opens the form at that control. A problem of the thread shows
under its control and opens the form there too. A problem elsewhere in the connection opens its YAML view at its line. A warning about a field shows under its row.

### Set the thread

Events of one thread go to one session. Under **Thread**, above the fields:

- **Field**, the field the thread comes from: one of the connection's fields whose kind is `id`, in the file's order,
  or **none: every event is a thread of its own**, which removes `thread` from the file. A field written there that is
  not an `id` field is shown with "(not an id field)". With no `id` field, the form says to give a field the kind `id`
  to offer it. Choosing a field on a connection that has no thread adds `thread`, with that `field`, as the last entry
  of `spec.webhook`.
- **Prefix**, which comes before the field's value in the thread, such as `pr-`.
- **An event without it**, what happens to an event whose thread field does not resolve or is empty: **drop it**, or
  **keep it as a thread of its own**, which sends it on to the triggers. A thread that names none drops it, which the
  list says as "drop it (the default)". An event whose thread value fails the id check is dropped either way.

The prefix and **An event without it** are there once the connection has a thread. Removing the thread keeps a comment
that ended its line, as a line of its own.

## Add a connection, a backend or a Binding

**Add an object**, at the end of the objects under the route, or beside or under the panel of a set with no file, adds
one of:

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
the name of the text it starts from, such as `github` or `agent`, and the namespace the set already uses, else `default`.
A Binding is offered its connection's name, so that its file is `binding-<connection>.yaml`; until you type a name, the
name follows the connection you choose. A name already taken, by a file of that name in any case or by an object of
that kind and name (in the namespace offered; for a Binding, in any), is offered with `-2` after it, else `-3`, and on.
When the connection's name cannot name a Binding, as when the file's name would pass
[the bound on a file's name](../reference/limits.md#author-in-the-browser), the Binding is offered `binding` instead. A
Binding takes its connection's namespace. A Binding added with no channel gets a placeholder in the platform's shape,
such as `CREPLACEME` on Slack, one that no Binding on the connection holds yet: replace it. An add is refused, and nothing changes, when the set has an object of that kind, namespace and
name, or a file of that name in any case.

## Save

**Save** shows what a save would write before it writes anything. The first save of a recipe writes the copies of its
example events under `examples/` with its files. It names the directory it writes to, from the root: the directory of
the files, joined to the command's working directory when it is relative. The page reads the directory again and shows,
for each file that differs from it, a diff with up to three lines around each change, and a new file whole. A file of a
kept event that you removed is shown as removed, with all its lines taken out. A `␍` marks a carriage return. Under
**Before you save** it warns of each problem, each example event that does not come to what its Binding expects (but a
sample that a kept event of its Binding has the name of, which is not listed), each kept event that does not come to
what it was kept with or whose Binding is not in the set, each file that changed on disk, and each file to replace that
is a symbolic link, or under `examples/` has one on its path, and says that these warnings do not stop the save, except
one about a file changed on disk or a symbolic link: then a save writes nothing. You can save with problems. Nothing is
written until you confirm.

A save:

- writes only into `--config`, and only files whose names are plain `.yaml` or `.yml` names, and the files of kept
  events under `examples/`. The one file it removes is the file of a kept event you removed, under `examples/cases/`.
  A directory under `examples/` that a kept event needs is made with the permission bits of `--config`, less the umask.
- writes every changed file or none, with two exceptions. If a rename onto a file fails, the save puts back the files
  it had replaced; a file it cannot put back keeps the new text, and the command's log names it, unless the line is
  cut at [the bound on an error's text in a log line](../reference/limits.md#what-the-broker-keeps-and-logs). If the
  command dies or the computer stops in the middle of a save, some files can hold the new text and others the old
  ([Limits](../reference/limits.md#author-in-the-browser) says how a save writes, and what it leaves then).
- keeps the permission bits and the group of each file it replaces. When you are not in the file's group, the file gets
  the group a new file gets, and no group access. A new file is made with 0644, less the umask; a new file under
  `examples/` gets the permission bits of `examples/index.yaml` when it exists, and otherwise those of the directory
  less any execute bit.
- refuses to replace a file that is a symbolic link: change the file it points to outside the page. The diff shows the
  text it points to. Under `examples/` it follows no link at all: a kept event's file, or a directory on its path, that
  is a symbolic link, or a file where a directory should be, stops the save. So does a directory on that path that is
  moved, replaced or made a link while the save runs. The save then puts back what it replaced elsewhere; a file in
  that directory that it had already replaced or removed is not put back, and the error names it: it holds the new
  text, with its old text, if it had one, in the copy beside it whose name starts with a dot and ends in
  `.agent-kourier-old`, or, removed, is in that copy. The new texts and copies the save wrote in that directory stay where the directory went.
- writes nothing when a file changed on disk since the command read it or last saved it, was removed, or appeared in the
  directory: the page names each file. It checks before and after it writes the new texts beside the files, and at the
  second check a file whose permission bits or group changed since the first is changed too. A file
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

Open an AgentBackend. It has no events, and its editor takes the window's width. The page shows what its check would do: the URL it calls, which is `--agent-url`, the Binding
whose credentials it sends, and the files under `--secrets` it reads for them. The Binding is the first, by name, that
uses the backend and that the broker accepts, else the first of them all. **Check the agent** fetches the agent's card
with those credentials, as the Binding's `BackendReachable` condition does. It sends the agent no turn.

The check calls `--agent-url` and nothing else: never the URL that the AgentBackend names, whatever the page's files
say. Which Secrets it reads follows the files as the page holds them, unsaved text included. An agent that is reachable
only at another address is checked with `agent-kourier try --agent`.

Of the agent's own words the page shows two:

- the name on its card, with every value the check read from a Secret, and any text shaped like a credential, replaced
  with `[redacted]`;
- the cause of a failure, which can quote what the agent answered, with the same replaced in the part that can quote it.
  The rest of a cause can name the Binding, the Secrets and the headers that the page's files chose, and there only text
  shaped like a credential is replaced: replacing a value the check read would tell the page that a name it chose is one.

A known limit follows: an agent that rewrites a credential the check sent it, such as by encoding it or sending it in
parts, can have the rewritten text shown, when it has no shape the redaction knows.

Without both flags, the page does not offer the check and says which flags it needs.

## Motion

When a check changes what the page shows, the part that changed moves, once, and nothing else does: the route's line
draws leg by leg, 140ms each, and the words of the stop where the event ended come as soon as its leg is drawn; a state
that changes, in the header or on an event or a trigger, comes in over 180ms; a fold you open unfolds over 160ms; and a
button you press moves down a pixel over 80ms. A check that changes nothing moves nothing, and neither does going back to
a Binding whose event went the same way as when you left it. The header's verdict and the
report are drawn at once: only the words at the route's end wait for its line. When your system asks for reduced motion (`prefers-reduced-motion: reduce`), nothing moves.

## Limits

Every bound of the page and its server, and what happens past each, is in
[Limits](../reference/limits.md#author-in-the-browser): the request body, the token, the pause before a check, where the
agent check sends credentials, the checks at once, what the check shows of the agent's words, the diff of a save, and
the names of added files. The files, an event of your own and the agent check are held to the bounds of
[`try`](../reference/limits.md#try-an-input-before-you-go-live).

Once the files read right, apply them, and check the Binding's status as [Write a Binding](write-a-binding.md#check-it)
says.

// A report of the engine (agent-kourier try's try/v1 report) drawn in the parts try's text gives: the input's problems, what the
// connection decoded or the message the Slack adapter hands on, what each trigger did, the fields and the thread, the first turn or
// why there is none, the outcome, and the expect. Every value is the report's: the page words it and decides nothing. The words follow
// agent-kourier try's text report (cmd/agent-kourier/try_report.go), and a test holds the page to the codes that report words. The
// order is the page's own: the result and its cause first, and what explains them folded, so that after a change the cause and the
// other events are in sight.

// The characters besides ASCII letters and digits that a value may hold, as try names them when one is refused: an id field and .Key;
// .State, .Channel and a .Fields value of a message; and .Link.
const idExtra = '_.-:/';
const nameExtra = '_.-:';
const linkExtra = '-._~:/?#=&';

import { code, el, plural } from './dom.js';
import { icon } from './icons.js';
import { marked } from './motion.js';

// outcomeText is the outcome's word, and the trigger that took the input when one did.
export function outcomeText(o) {
  return o.trigger === null || o.trigger === undefined ? o.word : o.word + ' by trigger ' + o.trigger;
}

// The outcomes of an input a trigger takes (samples.Outcome.TriggerTook): one that starts a run, or would and closes its thread or has its
// first turn refused. Any other is a drop or no trigger.
const takenOutcomes = ['matched', 'closed', 'refused'];
// The outcomes of an input the connection drops before a trigger sees it. ignored is also a bot's reply in a thread, which the
// triggers leave alone (isDrop).
const dropOutcomes = ['unmapped', 'malformed', 'ignored', 'self'];

// isDrop says whether the report r is of an input the connection dropped, by the report's shape, as decodeIsTheAnswer reads it: an
// outcome of dropOutcomes with no verdict (a webhook connection's drop) or with the verdict of a message the Slack adapter drops. A
// bot's reply in a thread is ignored by the triggers, with a verdict of its own, and is no drop. The page leads a drop with the
// drop, and keeps the engine's word.
function isDrop(r) {
  return r.outcome !== null && dropOutcomes.includes(r.outcome.word) && (r.verdict === null || r.verdict.reason === 'dropped');
}

// keptNoRun is what is said of r, a report, when its expect is a kept example event's that holds and expects no run: 'dropped, as
// kept' for a drop (isDrop: the expect holds, so the outcome is the one it names), 'no trigger, as kept' for an event no trigger
// takes; '' for any other expect, none included. Such an event is marked neutral, not green: it records what the event came to when
// it was kept, which says nothing of whether that is what was meant.
export function keptNoRun(r) {
  const e = r.expect;
  if (e === null || !e.held || e.from !== 'example' || takenOutcomes.includes(e.want.outcome)) {
    return '';
  }
  return isDrop(r) ? 'dropped, as kept' : 'no trigger, as kept';
}

// eventStatus is what an event's row says of its report: a tone (ok, bad, neutral, plain, dim), an icon and a text. An event with no
// expectation that the connection drops says "dropped" first, the outcome's word after it in brackets.
export function eventStatus(ev) {
  const r = ev.report;
  if (!ev.ran || r === null) {
    return { tone: 'dim', icon: 'minus-circle-outline', text: 'not run' };
  }
  if (r.outcome === null) {
    return { tone: 'bad', icon: 'alert-circle-outline', text: plural(r.problems.length, 'problem', 'problems') + ' with the input' };
  }
  if (r.expect === null) {
    const text = isDrop(r) ? 'dropped (' + r.outcome.word + ')' : outcomeText(r.outcome);
    return { tone: 'plain', icon: 'play-circle-outline', text };
  }
  const noRun = keptNoRun(r);
  if (noRun !== '') {
    return { tone: 'neutral', icon: 'minus-circle-outline', text: outcomeText(r.outcome) + ', ' + noRun };
  }
  if (r.expect.held) {
    return { tone: 'ok', icon: 'check-circle-outline', text: outcomeText(r.outcome) + ', as expected' };
  }
  return { tone: 'bad', icon: 'alert-circle-outline', text: outcomeText(r.outcome) + ', not as expected' };
}

const mono = code;

function part(title, ...children) {
  return el('section', { className: 'part' }, el('h3', { text: title }), children);
}

// rows is a two-column list of label and value; a value that is a string is shown as code.
function rows(items) {
  return el('dl', { className: 'pairs' }, items.filter((x) => x !== null).map(([label, value]) =>
    [el('dt', { text: label }), el('dd', {}, typeof value === 'string' ? mono(value) : value)]));
}

function orDash(s) {
  return s === '' ? '-' : s;
}

// render draws report r. opts holds:
//   decodeOnly  only the input's problems and the decode, open, as a ChatConnection shows them;
//   showMiss    with it, each place a trigger turned the input away is a button that calls showMiss(miss): the Binding's form opens there;
//   event       the nodes that show the event itself, drawn after what was read from it;
//   fold        the page's state of the report's folds, which every draw makes anew: isOpen(name), toggle(name), and key(name), the
//               data-key of the fold's button;
//   key         key(part) is the data-key of a part that takes the focus, the first turn's box, by which the page finds it again;
//   rekeep      with it, an expectation of a kept example event, or of a built-in example event expected for the open Binding, that does not
//               hold has a button, Keep what it comes to now, that calls rekeep(): the server writes what the event comes to now in its
//               place, as its report says it, keeping a built-in one as a kept event of the set;
//   thread      with it, a drop of the event's thread has a button, Change the thread, that calls thread(at): the connection's form
//               opens at its thread, at 'whenMissing', what happens to an event without it (no_thread), or 'threadField', the field
//               it comes from (bad_id: keeping an event without it does not keep this one);
//   channel     with it, a drop for want of a channel (no_channel) has a button, Open the channel's line, that calls channel(): the
//               connection's YAML view opens at its channel.
// The parts come in this order: the problems with the input, the result, the cause, the turn, what was read from the input (folded
// unless it is the answer), the event, and what was not checked or evaluated.
export function render(r, opts) {
  return el('div', { className: 'report' },
    problemsPart(r),
    result(r, opts),
    cause(r, opts),
    turn(r, opts),
    folded(r, opts),
    opts.event,
    foot(r, opts));
}

// problemsPart is the problems with the request, which stopped it: then they are the result.
function problemsPart(r) {
  if (r.problems.length === 0) {
    return null;
  }
  return part('Problems with the request: it did not run',
    el('ul', { className: 'plain-list' }, r.problems.map((p) => el('li', {},
      el('span', { className: 'muted', text: p.part + (p.path ? ' ' + p.path : '') + ': ' }), p.message))));
}

// ran says whether the report has a result of the Binding's to draw: an outcome, on a Binding's event.
function ran(r, opts) {
  return !opts.decodeOnly && r.outcome !== null;
}

// result is the expectation and how it came out, and the outcome when nothing else in the report says it: no expectation, or one that
// failed on a trigger or a field (its words do not name the outcome). A drop of the connection's says so first, the outcome's word in
// brackets.
function result(r, opts) {
  if (!ran(r, opts)) {
    return null;
  }
  const e = r.expect;
  const saysOutcome = e !== null && (e.held || e.want.outcome !== r.outcome.word);
  return [e === null ? null : expect(r, opts.rekeep || null),
    saysOutcome ? null : el('p', { className: 'outcome' }, 'Outcome: ',
      isDrop(r) ? ['dropped by the connection (', mono(r.outcome.word), ')'] : mono(outcomeText(r.outcome)))];
}

// decodeIsTheAnswer says whether what the connection read is the answer, and so is drawn open where the cause goes: for a
// ChatConnection, and for an event that no trigger saw, which the connection dropped or which is of another channel.
function decodeIsTheAnswer(r, opts) {
  return opts.decodeOnly || r.verdict === null;
}

// cause is what each trigger did; or, for an event that no trigger saw, the decode or the message, open.
function cause(r, opts) {
  if (decodeIsTheAnswer(r, opts)) {
    return [r.message !== null && !opts.decodeOnly ? message(r.message, null) : null,
      r.decode !== null ? decode(r.decode, null, opts) : null];
  }
  if (!ran(r, opts)) {
    return null;
  }
  return verdict(r, opts.showMiss);
}

// folded is the decode or the message, behind a disclosure, when the cause above says the answer.
function folded(r, opts) {
  if (decodeIsTheAnswer(r, opts)) {
    return null;
  }
  // A message the Slack adapter drops is the answer too: no trigger saw it.
  const dropped = r.verdict.reason === 'dropped';
  return [r.message !== null ? message(r.message, dropped ? null : opts.fold) : null,
    r.decode !== null ? decode(r.decode, opts.fold, opts) : null];
}

// foot is what the report says was not checked (its notes) or not evaluated, last and muted.
function foot(r, opts) {
  const notes = opts.decodeOnly ? [] : r.notes;
  const notEvaluated = ran(r, opts) && r.verdict !== null && r.verdict.notEvaluated !== null ? r.verdict.notEvaluated : [];
  if (notes.length === 0 && notEvaluated.length === 0) {
    return null;
  }
  return el('div', { className: 'report-foot' },
    notes.length > 0 ? el('ul', { className: 'notes' }, notes.map((n) => el('li', { text: n }))) : null,
    notEvaluated.length > 0 ? el('p', { text: 'Not evaluated here: ' + notEvaluated.join(', ') + '.' }) : null);
}

// foldPart is a part behind a disclosure: a heading that is a button, which shows or hides the part's body, and which unfolds when it
// opens. fold is the page's state, by name; with no fold the part is drawn open, under title.
function foldPart(name, title, label, fold, children) {
  if (fold === null) {
    return part(title, children);
  }
  const open = fold.isOpen(name);
  const id = 'report-' + name;
  return marked(el('section', { className: 'part' },
    el('h3', { className: 'fold-h' }, el('button', {
      type: 'button', className: 'link-button fold',
      attrs: { 'aria-expanded': open ? 'true' : 'false', 'aria-controls': open ? id : false, 'data-key': fold.key(name) },
      on: { click: () => fold.toggle(name) },
    }, label)),
    open ? el('div', { id, className: 'part fold-body' }, children) : null), 'unfold', fold.key(name), open ? 'open' : 'closed');
}

// message is the message as the Slack adapter hands it on, behind a disclosure unless fold is null.
function message(m, fold) {
  const items = [['sender', orDash(m.sender)]];
  for (const [label, value] of [['title', m.title], ['link', m.link], ['fallback', m.fallback], ['footer', m.footer], ['body', m.body], ['text', m.text]]) {
    if (value !== '') {
      items.push([label, value]);
    }
  }
  const count = items.length; // the message's own fields: not the notes on its thread and on what is not read
  if (m.inThread) {
    items.push(['thread', el('span', { text: 'a reply in a thread' })]);
  }
  if (m.unread !== null && m.unread.length > 0) {
    items.push(['unread', el('span', { text: m.unread.join(', ') + ': the Slack adapter does not read these, so no trigger sees them' })]);
  }
  return foldPart('message', 'Message, as the Slack adapter hands it on',
    'Message, as the Slack adapter hands it on (' + plural(count, 'field', 'fields') + ')', fold, rows(items));
}

// decode is what the connection read from the event, behind a disclosure unless fold is null; a drop says why first, with the way to
// what would change it that opts gives (render).
function decode(d, fold, opts) {
  const items = [];
  if (d.channel !== '') {
    items.push(['channel', d.channelMatched
      ? el('span', {}, mono(d.channel), ' (the Binding\'s channel)')
      : el('span', {}, mono(d.channel), ' is not the Binding\'s channel ', mono(d.bindingChannel), ': no trigger of this Binding sees the event')]);
  }
  if (d.thread !== '') {
    items.push(['thread', d.thread]);
  }
  if (d.actor !== '') {
    items.push(['actor', d.outcome === 'self' ? el('span', {}, mono(d.actor), ' (from ', mono(d.actorFrom), ')') : d.actor]);
  }
  if (d.outcome === 'accepted') {
    items.push(['delivery', delivery(d)]);
  }
  const children = [headOf(d, opts), rows(items)];
  if (d.fields === null) {
    children.push(el('p', { className: 'muted', text: 'Fields not read: the event was dropped at the ' + droppedAt(d) + ' step.' }));
  } else {
    children.push(el('div', { className: 'table-wrap' }, el('table', { className: 'fields' },
      el('thead', {}, el('tr', {}, ['Field', 'Kind', 'Read from', 'Value'].map((h) => el('th', { scope: 'col', text: h })))),
      el('tbody', {}, d.fields.map((f) => el('tr', {},
        el('td', { className: 'field-name', attrs: { 'data-label': 'Field' } }, mono(f.name)),
        el('td', { className: 'field-kind', attrs: { 'data-label': 'Kind' }, text: f.kind }),
        el('td', { className: 'field-from', attrs: { 'data-label': 'Read from' } }, mono(fieldFrom(f))),
        el('td', { className: 'field-value', attrs: { 'data-label': 'Value' } }, fieldValue(f))))))));
  }
  const fields = d.fields === null ? '' : ' (' + plural(d.fields.length, 'field', 'fields') + ')';
  return foldPart('decode', 'Decode: what the connection read from the event', 'What the connection read' + fields, fold, children);
}

// headOf is what the decode d says first: Accepted, or that the connection dropped the event, with the engine's outcome and reason in
// parentheses, then what dropped it in plain words and, for the thread and the channel, the button that leads to what would change
// it, when opts gives one.
function headOf(d, opts) {
  if (d.outcome === 'accepted') {
    return el('p', { text: 'Accepted.' });
  }
  const head = 'Dropped by the connection (' + (d.reason === '' ? d.outcome : d.outcome + ': ' + d.reason) + ')';
  const on = (d.droppedOn || []).join(', ');
  const from = (d.droppedFrom || []).join(', ');
  const thread = on + (from === '' ? '' : ' (' + from + ')');
  let why = '';
  let button = null;
  const go = (text, key, fn) => (fn ? el('button', { type: 'button', className: 'button', text, attrs: { 'data-key': key }, on: { click: fn } })
    : null);
  switch (d.outcome === 'self' ? 'self' : d.reason) {
    case 'self':
      return el('p', { text: head + ': the actor is the connection\'s identity, so the event is the agent\'s own.' });
    case 'no_channel':
      why = 'Its channel comes from ' + on + ': this event has no channel there.';
      button = go('Open the channel\'s line', 'drop-channel', opts.channel);
      break;
    case 'no_actor':
      why = 'Its actor comes from ' + on + ': this event has none there, and the connection keeps no event without an actor.';
      break;
    case 'no_thread':
      why = 'Its thread comes from the field ' + thread + ', which this event does not have, and the connection keeps no event' +
        ' without it.';
      button = go('Change the thread', 'drop-thread', opts.thread && (() => opts.thread('whenMissing')));
      break;
    case 'bad_id':
      why = 'Its thread comes from the field ' + thread + ', whose value in this event fails the id check or holds a colon.';
      button = go('Change the thread', 'drop-thread', opts.thread && (() => opts.thread('threadField')));
      break;
  }
  if (why === '' || on === '') {
    return el('p', { text: head + '.' });
  }
  return el('div', { className: 'drop' }, el('p', { text: head + '.' }), el('p', { text: why }), button);
}

// droppedAt is the step of the webhook platform that dropped an event before its fields were read.
function droppedAt(d) {
  switch (true) {
    case d.outcome === 'malformed':
      return 'parse';
    case d.reason === 'no_channel':
      return 'channel';
  }
  return 'actor';
}

// problemWords says what an id value that failed the check is.
function problemWords(problem) {
  switch (problem) {
    case 'too_long':
      return 'is longer than 128 bytes';
    case 'character':
      return 'holds a character other than ASCII letters, digits and ' + idExtra;
  }
  return 'failed the id check (' + problem + ')';
}

function delivery(d) {
  switch (true) {
    case d.delivery !== '':
      return d.delivery;
    case d.deliveryHeader === '':
      return el('span', { text: 'none: the connection reads no delivery header' });
    case d.deliveryInvalid:
      return el('span', {}, 'none: the ', mono(d.deliveryHeader), ' header failed the id check (the broker only logs and traces it)');
  }
  return el('span', {}, 'none: no ', mono(d.deliveryHeader), ' header (the broker only logs and traces it)');
}

function fieldFrom(f) {
  if (f.from.startsWith('header:')) {
    return 'header ' + f.from.slice('header:'.length);
  }
  return orDash(f.from);
}

function fieldValue(f) {
  const tried = (f.tried || []).map((t) => el('div', { className: 'muted' },
    f.invalid ? '' : t.from + ': ', mono(t.raw), ' ' + problemWords(t.problem)));
  if (f.invalid) {
    return el('span', {}, el('span', { className: 'bad-text', text: 'invalid' }), tried);
  }
  if (f.absentHeader) {
    return el('span', { className: 'muted', text: 'absent: the event has no such header' });
  }
  return el('span', {}, mono(orDash(f.value)), tried.length > 0 ? el('div', { className: 'muted', text: 'passed over:' }) : null, tried);
}

function verdict(r, showMiss) {
  const v = r.verdict;
  const children = [];
  if (v.trigger === null) {
    const why = noTrigger(r);
    if (why !== '') {
      children.push(el('p', { text: why }));
    }
    for (const m of v.why) {
      const text = el('span', {}, 'trigger ' + m.trigger + ': ', missText(m));
      children.push(showMiss ? el('button', {
        type: 'button', className: 'miss miss-button',
        attrs: { 'data-key': 'miss:' + m.trigger + ':' + m.step + ':' + m.detail },
        on: { click: () => showMiss(m) },
      }, icon('alert-circle-outline', 16), text, el('span', { className: 'miss-go', text: 'Show in the form' }))
        : el('div', { className: 'miss' }, icon('alert-circle-outline', 16), text));
    }
  } else {
    children.push(el('div', { className: 'take' }, icon('check-circle-outline', 16),
      el('span', { text: 'trigger ' + v.trigger + ' (' + v.type + ') matches it' })));
    const items = Object.keys(v.fields || {}).sort().map((k) => [k, v.fields[k]]);
    if (v.thread !== null) {
      items.push(['thread', thread(v.thread)]);
    }
    if (r.message !== null) {
      items.push(['permalink (.Link)', r.message.permalink !== '' ? r.message.permalink
        : el('span', { text: 'empty: the workspace URL is not known here' })]);
    }
    children.push(rows(items));
  }
  return part('Triggers (' + v.triggerCount + '), first match wins', children);
}

function noTrigger(r) {
  const v = r.verdict;
  switch (true) {
    case v.reason === 'thread_reply':
      return 'A bot\'s reply in a thread, on which no botMessage trigger is tried.';
    case v.reason === 'dropped':
      return 'The Slack adapter drops the message before any trigger sees it: a subtype it does not read, or nothing to read.';
    case r.outcome.word === 'other_bot' && v.triggerCount === 0:
      return 'The Binding has no botMessage trigger.';
    case r.outcome.word === 'other_bot':
      return 'No botMessage trigger names the sender.';
  }
  return '';
}

function missText(m) {
  switch (true) {
    case m.step === 'sender' && m.detail === 'kind':
      return el('span', { text: 'sender: a sender of the trigger\'s ID, of another kind' });
    case m.step === 'sender':
      return el('span', { text: 'sender: not the trigger\'s sender' });
  }
  const rule = [m.step + ' ' + m.detail + ' ', mono(m.pattern)];
  if (m.absentHeader !== '') {
    return el('span', {}, rule, ': the event has no ', mono(m.absentHeader), ' header');
  }
  if (m.step === 'exclude') {
    return el('span', {}, rule, ' matched ', mono(m.value));
  }
  return el('span', {}, rule, ' did not match ', mono(m.value));
}

function thread(t) {
  switch (t.by) {
    case 'connection':
      if (t.missing) {
        return el('span', {}, mono(t.value), ' (the event\'s own: it has no value in the thread\'s field ' + t.field +
          ', and the connection keeps such an event)');
      }
      if (t.field === '') {
        return el('span', {}, mono(t.value), ' (the event\'s own: the connection names no thread)');
      }
      return el('span', {}, mono(t.value), ' (the connection\'s thread: ' + (t.prefix === '' ? '' : 'prefix ' + t.prefix + ', ') + 'field ' + t.field + ')');
    case 'key': {
      const close = closeWhenText(t);
      return el('span', {}, 'by key ', mono(t.key), close === '' ? '' : ' (closes on ' + close + ')');
    }
  }
  return el('span', {}, 'by message ', mono(t.value), ' (the message opens a thread of its own)');
}

// turnMeans is what a turn is, said where the report first shows one: in the part of the first turn, or of none.
const turnMeans = 'A turn is the message the agent is sent.';

// turn is the first turn, as the agent would get it, or why there is none, each after what a turn is.
function turn(r, opts) {
  if (!ran(r, opts)) {
    return null;
  }
  const v = r.verdict;
  if (r.outcome.word === 'matched' && r.firstTurn !== null) {
    const t = r.firstTurn;
    return part('First turn, as the agent would get it',
      el('p', { className: 'muted', text: turnMeans }),
      t.truncated ? el('p', { className: 'muted', text: 'The template\'s output was cut at 4000 UTF-16 units, as it is live.' }) : null,
      el('pre', { className: 'block turn', tabIndex: 0, attrs: { role: 'region', 'aria-label': 'First turn', 'data-key': opts.key('turn') } }, t.text));
  }
  let why = 'The input starts no turn: the agent is not called.';
  if (v !== null && v.thread !== null && v.thread.closes) {
    why = closeText(v.thread);
  } else if (r.firstTurn !== null && r.firstTurn.refused !== null) {
    why = refusedText(r.firstTurn.refused);
  }
  return part('No turn', el('p', { className: 'muted', text: turnMeans }), el('p', { text: why }));
}

// closeWhenText is the fields and values of a thread's closeWhen, in the order of the fields' names.
function closeWhenText(t) {
  return Object.keys(t.closeWhen || {}).sort().map((k) => k + ' ' + t.closeWhen[k]).join(', ');
}

// closeText says why a close starts no turn, and what the broker does with the thread of its key: one of two things, by the state of
// that thread, which the page cannot know.
function closeText(t) {
  const text = 'The message is a close: its fields satisfy closeWhen (' + closeWhenText(t) + '), so the broker starts no turn.';
  if (t.key === '') {
    return text + ' Its key is empty, so there is no thread to close, and the broker posts nothing.';
  }
  return text + ' If the key\'s thread is open and its turn started, the broker posts "Resolved at <time>." in it and closes it;' +
    ' otherwise it posts nothing. The page does not know which.';
}

// refusedText says why a match starts no turn: the value the template reads that was refused, or a template that failed.
function refusedText(f) {
  if (f.ref === 'template') {
    return 'The first turn is refused: the template failed (' + f.reason + '). No turn starts.';
  }
  const extra = f.ref === 'Key' ? idExtra : f.ref === 'Link' ? linkExtra : nameExtra;
  const what = {
    invalid: 'is invalid',
    too_long: 'is too long',
    not_link: 'is not an http or https URL',
    characters: 'holds a character other than ASCII letters, digits and "' + extra + '"',
  }[f.reason] || 'is refused (' + f.reason + ')';
  return 'The first turn is refused: the template reads .' + f.ref + ', which ' + what + '. No turn starts.';
}

// expect is the expectation of the report r and how it came out; one that does not hold has a Keep what it comes to now button when
// rekeep is given. A kept event's that holds and expects no run is neutral (keptNoRun), not green.
function expect(r, rekeep) {
  const e = r.expect;
  const from = {
    sample: 'the example event',
    example: 'your kept event',
    case: 'the case',
    flag: 'the --expect flag',
  }[e.from] || e.from;
  if (e.held) {
    const want = [e.want.outcome];
    if (e.want.trigger !== null) {
      want.push('trigger ' + e.want.trigger);
    }
    const fields = Object.keys(e.want.fields || {});
    if (fields.length > 0) {
      want.push('fields ' + fields.sort().join(', '));
    }
    const noRun = keptNoRun(r);
    return noRun !== ''
      ? el('p', { className: 'expect neutral' }, icon('minus-circle-outline', 16),
        el('span', { text: 'As ' + from + ' expects: ' + want.join(', ') + '. It starts no run: ' + noRun + '.' }))
      : el('p', { className: 'expect ok-text' }, icon('check-circle-outline', 16),
        el('span', { text: 'As ' + from + ' expects: ' + want.join(', ') + '.' }));
  }
  return el('div', { className: 'expect bad-text' }, icon('alert-circle-outline', 16),
    el('div', {}, el('p', { text: 'Not as ' + from + ' expects:' }),
      el('ul', { className: 'plain-list' }, e.mismatches.map((m) => el('li', { text: m }))),
      rekeep === null ? null : el('button', {
        type: 'button', className: 'button', text: 'Keep what it comes to now',
        attrs: { 'data-key': 'rekeep' }, on: { click: rekeep },
      })));
}

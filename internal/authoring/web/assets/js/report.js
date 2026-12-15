// A report of the engine (agent-kourier try's try/v1 report) drawn in the parts try's text gives: the input's problems, what the
// connection decoded or the message the Slack adapter hands on, what each trigger did, the fields and the thread, the first turn or
// why there is none, the outcome, and the expect. Every value is the report's: the page words it and decides nothing. The words follow
// agent-kourier try's text report (cmd/agent-kourier/try_report.go), and a test holds the page to the codes that report words.

// The characters besides ASCII letters and digits that a value may hold, as try names them when one is refused: an id field and .Key;
// .State, .Channel and a .Fields value of a message; and .Link.
const idExtra = '_.-:/';
const nameExtra = '_.-:';
const linkExtra = '-._~:/?#=&';

import { code, el, plural } from './dom.js';
import { icon } from './icons.js';

// outcomeText is the outcome's word, and the trigger that took the input when one did.
export function outcomeText(o) {
  return o.trigger === null || o.trigger === undefined ? o.word : o.word + ' by trigger ' + o.trigger;
}

// eventStatus is what an event's row says of its report: a tone (ok, bad, plain, dim), an icon and a text.
export function eventStatus(ev) {
  const r = ev.report;
  if (!ev.ran || r === null) {
    return { tone: 'dim', icon: 'minus-circle-outline', text: 'not run' };
  }
  if (r.outcome === null) {
    return { tone: 'bad', icon: 'alert-circle-outline', text: plural(r.problems.length, 'problem', 'problems') + ' with the input' };
  }
  if (r.expect === null) {
    return { tone: 'plain', icon: 'play-circle-outline', text: outcomeText(r.outcome) };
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

// render draws report r. With decodeOnly, only the input's problems and the decode are drawn, as a ChatConnection shows them. With
// showMiss, each place a trigger turned the input away is a button that calls showMiss(miss): the Binding's form opens there.
export function render(r, decodeOnly, showMiss) {
  const out = el('div', { className: 'report' });
  if (r.problems.length > 0) {
    out.appendChild(part('Problems with the request: it did not run',
      el('ul', { className: 'plain-list' }, r.problems.map((p) => el('li', {},
        el('span', { className: 'muted', text: p.part + (p.path ? ' ' + p.path : '') + ': ' }), p.message)))));
  }
  if (!decodeOnly && r.notes.length > 0) {
    out.appendChild(el('ul', { className: 'notes' }, r.notes.map((n) => el('li', { text: n }))));
  }
  if (r.message !== null && !decodeOnly) {
    out.appendChild(message(r.message));
  }
  if (r.decode !== null) {
    out.appendChild(decode(r.decode));
  }
  if (decodeOnly || r.outcome === null) {
    return out;
  }
  if (r.verdict !== null) {
    out.appendChild(verdict(r, showMiss));
  }
  out.appendChild(turn(r));
  out.appendChild(el('p', { className: 'outcome' }, 'Outcome: ', mono(outcomeText(r.outcome))));
  if (r.expect !== null) {
    out.appendChild(expect(r.expect));
  }
  return out;
}

function message(m) {
  const items = [['sender', orDash(m.sender)]];
  for (const [label, value] of [['title', m.title], ['link', m.link], ['fallback', m.fallback], ['footer', m.footer], ['body', m.body], ['text', m.text]]) {
    if (value !== '') {
      items.push([label, value]);
    }
  }
  if (m.inThread) {
    items.push(['thread', el('span', { text: 'a reply in a thread' })]);
  }
  if (m.unread !== null && m.unread.length > 0) {
    items.push(['unread', el('span', { text: m.unread.join(', ') + ': the Slack adapter does not read these, so no trigger sees them' })]);
  }
  return part('Message, as the Slack adapter hands it on', rows(items));
}

function decode(d) {
  let head;
  switch (d.outcome) {
    case 'accepted':
      head = 'Accepted.';
      break;
    case 'self':
      head = 'Self: the actor is the connection\'s identity, so the connection drops the event.';
      break;
    default:
      head = d.outcome + ' (' + d.reason + '): the connection drops the event' + droppedOn(d) + '.';
  }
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
  const children = [el('p', { text: head }), rows(items)];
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
  return part('Decode: what the connection read from the event', children);
}

function droppedOn(d) {
  const on = (d.droppedOn || []).join(', ');
  switch (true) {
    case on === '':
      return '';
    case d.reason === 'no_channel':
      return '; it reads the channel from ' + on;
    case d.reason === 'no_actor':
      return '; it reads the actor from ' + on;
    case d.reason === 'bad_id':
      return '; it reads the thread from the field ' + on + ', whose value must pass the id check and hold no colon';
  }
  return '; it reads the thread from the field ' + on;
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
      el('span', { text: 'trigger ' + v.trigger + ' (' + v.type + ') takes it' })));
    const items = Object.keys(v.fields || {}).sort().map((k) => [k, v.fields[k]]);
    if (v.thread !== null) {
      items.push(['thread', thread(v.thread)]);
    }
    if (r.message !== null) {
      items.push(['permalink (.Link)', r.message.permalink !== '' ? r.message.permalink
        : el('span', { text: 'empty: the workspace URL is not known here' })]);
    }
    children.push(rows(items));
    if (v.notEvaluated !== null) {
      children.push(el('p', { className: 'muted', text: 'Not evaluated here: ' + v.notEvaluated.join(', ') + '.' }));
    }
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

function turn(r) {
  const v = r.verdict;
  if (r.outcome.word === 'matched' && r.firstTurn !== null) {
    const t = r.firstTurn;
    return part('First turn, as the agent would get it',
      t.truncated ? el('p', { className: 'muted', text: 'The template\'s output was cut at 4000 UTF-16 units, as it is live.' }) : null,
      el('pre', { className: 'block turn', tabIndex: 0, attrs: { role: 'region', 'aria-label': 'First turn' } }, t.text));
  }
  let why = 'The input starts no turn: the agent is not called.';
  if (v !== null && v.thread !== null && v.thread.closes) {
    why = closeText(v.thread);
  } else if (r.firstTurn !== null && r.firstTurn.refused !== null) {
    why = refusedText(r.firstTurn.refused);
  }
  return part('No turn', el('p', { text: why }));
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

function expect(e) {
  const from = {
    sample: 'the sample',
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
    return el('p', { className: 'expect ok-text' }, icon('check-circle-outline', 16),
      el('span', { text: 'As ' + from + ' expects: ' + want.join(', ') + '.' }));
  }
  return el('div', { className: 'expect bad-text' }, icon('alert-circle-outline', 16),
    el('div', {}, el('p', { text: 'Not as ' + from + ' expects:' }),
      el('ul', { className: 'plain-list' }, e.mismatches.map((m) => el('li', { text: m })))));
}

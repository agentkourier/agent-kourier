// The events pane: the example events for the open object, those the server runs on every change first, with what each came to, and
// the person's kept example events before them; the report of the one shown, in try's parts, and the event itself on request; an
// event of the person's own, which can be kept; and the notes on what the preview does not cover. While the set does not load there
// is no result, and the pane says where the problem is.

import { code, el, fill, setAttr, setText, soft, textKeepingTabs } from './dom.js';
import { icon, platformIcon } from './icons.js';
import { marked } from './motion.js';
import { pill } from './objects.js';
import { eventStatus, render as renderReport } from './report.js';

// The kinds of an event of the person's own, as the server takes them, with their names on the page.
const ownKinds = [
  { kind: 'webhook', label: 'A webhook event: its headers and body', platform: 'webhook' },
  { kind: 'case', label: 'A Slack bot\'s message (YAML)', platform: 'slack' },
  { kind: 'slackJSON', label: 'A Slack message\'s JSON, as Slack\'s API returns it', platform: 'slack' },
];

// longList is the most events a list that is not behind a disclosure shows at full length: a longer one (a connection's) scrolls.
const longList = 6;

// foldKey is the key of the fold called fold of the report of the event called name: a fold the person opened belongs to its event.
export function foldKey(name, fold) {
  return fold + '\n' + name;
}

// foldButtonKey is the data-key of the button that opens and closes that fold, by which the focus finds it again after a draw.
export function foldButtonKey(name, fold) {
  return fold === 'event' ? 'toggle-body' : 'fold:' + fold + ':' + name;
}

// shownEvent is the event whose report the pane shows: the one chosen, else the first that ran.
export function shownEvent(open, chosen) {
  return open.events.find((e) => e.name === chosen) || open.events.find((e) => e.ran) || null;
}

// listedFirst says whether the event e is listed before the other examples: it carries an expectation for the open Binding (a kept
// example event among them), it is a sample of the open object's connection (forConnection: of its integration, or for a Binding
// that uses the open connection; it carries none there), or it is the person's own.
export function listedFirst(e) {
  return e.expected || e.forConnection || e.source === 'own' || e.source === 'kept';
}

// keptNote is the note beside Keep this event: where a kept event goes.
const keptNote = 'Kept events are saved in the set\'s directory, under examples/, which may be committed.';

// parseHeaders reads "Name: value" lines into headers; a blank line is skipped. A line with no colon is an error, named by number.
export function parseHeaders(text) {
  const headers = [];
  const lines = text.split('\n');
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i].replace(/\r$/, '');
    if (line.trim() === '') {
      continue;
    }
    const at = line.indexOf(':');
    if (at <= 0) {
      return { error: 'Line ' + (i + 1) + ' of the headers is not "Name: value".' };
    }
    headers.push({ name: line.slice(0, at).trim(), value: line.slice(at + 1).trim() });
  }
  return { headers };
}

// create makes the events pane. Its own-event form is made once and kept across draws, as the YAML view is, so that what is typed
// in it keeps its undo history and its scroll, and a standing error in it is announced once; the rest is drawn anew from each State.
// act holds what to call on the person's acts:
//   choose(name), closeReport(name), toReport(), toggleFold(name, fold), toggleOthers(), showProblem(problem), showMiss(name, miss),
//   toggleOwn(), ownKind(kind), ownStart(kind), sendOwn(kind, headers, body), keep(object, description), unkeep(name), rekeep(name),
//   openConnectionThread(id, at), openConnectionChannel(id)
// and draw(st, open, ui) draws the pane for open, the open object of st, or says the page is waiting when open is null. ui holds
// the page's choices: chosen, closed, othersOpen, waiting, folds, own: {open, kind, error}, kept: {sending, error}. folds holds the
// folds of a report the person opened, each by foldKey: the event itself ('event'), and what was read from it ('decode', 'message').
//
// The events are a list that stays as it is when one is chosen, and the report of the one shown comes under it. Each event is a
// button that shows that report, and the one shown is marked current and names the report it controls; choosing it again keeps the
// report open, and the report's own Close the report closes it. The one shown has, next in the keyboard's order, a control that takes
// the focus to the report. The events listed first (listedFirst) come first; the
// samples of the other integrations follow behind a disclosure of their own, open while one of them is shown, in a box that scrolls.
// A list of one kind (a connection's none of whose samples is listed first) scrolls too when it is long. A list that scrolls keeps its
// scroll over a draw.
export function create(act) {
  const head = el('div', { className: 'events-body' });
  const own = ownForm(act);
  const element = el('aside', { className: 'events', attrs: { 'aria-labelledby': 'events-title' } }, head, own.element);
  return {
    element,
    // clearKept empties the form of an event of one's own, what it is included, once the event was kept.
    clearKept: own.clearKept,
    draw(st, open, ui) {
      if (open === null) {
        fill(head, el('h2', { id: 'events-title', className: 'pane-title' }, icon('play-circle-outline', 22), 'Example events'),
          el('p', { className: 'muted', text: ui.fileOnly ? 'Choose an object to see its events.' : 'Checking…' }));
        own.element.hidden = true;
        return;
      }
      fill(head, body(st, open, ui, act));
      own.element.hidden = !(open.summary.kind === 'Binding' || open.events.length > 0);
      own.update(open, ui.own, ui.closed ? null : shownEvent(open, ui.chosen), ui.kept, st.blocked);
    },
  };
}

// body is the drawn part of the pane: its title, how its events are tried, the notes, the No result box and the events.
function body(st, open, ui, act) {
  const kind = open.summary.kind;
  const out = [];
  const isConnection = kind === 'ChatConnection';
  out.push(el('h2', { id: 'events-title', className: 'pane-title' }, icon('play-circle-outline', 22),
    isConnection ? 'What the connection reads' : 'Example events'));

  const hint = lead(kind, open);
  if (hint !== '') {
    out.push(el('p', { className: 'muted pane-lead', text: hint }));
  }
  for (const n of open.notes) {
    out.push(el('p', { className: 'note' }, icon('information-outline', 18), el('span', { text: n })));
  }

  if (st.blocked) {
    // The problem itself is said once, in full, at the editor, where its line is marked: here, only that there is no result, and the
    // way to the problem.
    const first = st.problems[0];
    out.push(el('div', { className: 'no-result', attrs: { role: 'group', 'aria-label': 'No result' } },
      el('p', { className: 'no-result-head' }, icon('alert-circle-outline', 18), 'No result'),
      el('p', { text: 'The files do not load, so no event runs until ' + (st.problems.length === 1 ? 'the problem is' : 'the problems are') + ' fixed.' }),
      first && first.file ? el('button', {
        type: 'button', className: 'button bad', text: 'Show the problem',
        attrs: { 'data-key': 'show-problem' }, on: { click: () => act.showProblem(first) },
      }) : null));
  }

  const shown = ui.closed ? null : shownEvent(open, ui.chosen);
  // Every event of the pane comes in on the open object's platform, as the State gives it; while it is not known, the disc says only
  // that this is an event to try.
  const from = platformIcon(open.summary.platform) || 'play-circle-outline';
  const on = { binding: kind === 'Binding', blocked: st.blocked, busy: ui.kept.sending !== null };
  const entry = (e) => eventEntry(e, open.object, from, shown !== null && e.name === shown.name, act, on);
  // The person's kept example events come first, under a heading of their own, each with a control that removes it.
  const kept = open.events.filter((e) => e.source === 'kept');
  if (kept.length > 0) {
    out.push(el('h3', { className: 'events-group', text: 'Your example events' }));
    // What the last keep left out of the event it kept, in the server's words, until the next change.
    if (st.keptNote) {
      out.push(el('p', { className: 'muted', text: st.keptNote, attrs: { role: 'status', 'data-key': 'kept-note' } }));
    }
    out.push(el('ul', { className: 'event-list', attrs: { 'data-key': 'kept-events' } }, kept.map(entry)));
  }
  const listed = open.events.filter((e) => e.source !== 'kept');
  const first = listed.filter(listedFirst);
  const others = listed.filter((e) => !listedFirst(e));
  // While the kept events of the directory do not read, the server keeps no event again, so the page offers none.
  const keptRead = !st.problems.some((p) => p.part === 'examples');
  const report = shown === null ? null : shownPart(shown, isConnection, connectionOf(st, open), keptRead, ui, act);
  // The kept events are listed first too: with them, the others stay behind their disclosure though no other event comes first, as
  // on a Binding whose recipe examples are all kept.
  if ((first.length === 0 && kept.length === 0) || others.length === 0) {
    if (listed.length > 0) {
      // A long list (a connection's) scrolls in a box of its own, so that the report under it stays near the event chosen.
      const long = listed.length > longList;
      if (kept.length > 0) {
        out.push(el('h3', { className: 'events-group', text: 'Example events' }));
      }
      out.push(el('ul', { className: long ? 'event-list scrolls' : 'event-list', attrs: { 'data-key': 'events' } }, listed.map(entry)));
    }
    out.push(report);
    return out;
  }
  if (first.length > 0) {
    if (kept.length > 0) {
      out.push(el('h3', { className: 'events-group', text: 'Example events' }));
    }
    out.push(el('ul', { className: 'event-list' }, first.map(entry)));
  }
  const othersOpen = ui.othersOpen || others.some((e) => shown !== null && e.name === shown.name);
  out.push(el('button', {
    type: 'button',
    className: 'link-button',
    attrs: { 'aria-expanded': othersOpen ? 'true' : 'false', 'aria-controls': othersOpen ? 'other-events' : false, 'data-key': 'toggle-others' },
    on: { click: act.toggleOthers },
  }, icon(othersOpen ? 'eye-off-outline' : 'eye-outline', 18), 'Other example events (' + others.length + ')'));
  if (othersOpen) {
    out.push(el('ul', { id: 'other-events', className: 'event-list scrolls', attrs: { 'data-key': 'other-events' } }, others.map(entry)));
  }
  out.push(report);
  return out;
}

// connectionOf is the ID of the ChatConnection whose decode the reports of open's events give: open's own, or its Binding's by the
// route the server read; '' when there is none.
function connectionOf(st, open) {
  if (open.summary.kind === 'ChatConnection') {
    return open.object;
  }
  const b = st.objects.find((x) => x.id === open.object && x.kind === 'Binding');
  return b === undefined || b.route === null ? '' : b.route.connection;
}

// lead is the line under the pane's title: how the events are tried, or, for a connection with none, why (an AgentBackend has no
// pane: main.js hides it). The server's notes say the rest (a connection that no Binding uses, what the preview does not cover); a
// document of no kind gets no line, and while the set does not load the No result box says why.
function lead(kind, open) {
  if (kind === 'ChatConnection' && open.summary.usedBy !== null && open.summary.usedBy.length === 0) {
    return ''; // the server's note says what the connection needs
  }
  if (open.events.length > 0) {
    return kind === 'ChatConnection'
      ? 'Choose an event to see what the connection decodes from it, tried on a Binding that uses it.'
      : 'Against the files as they are now. Those that carry an expectation for this Binding run on every change; choose another to run it.';
  }
  switch (kind) {
    case 'ChatConnection':
      if (open.notes.length > 0 || open.summary.usedBy === null) {
        return '';
      }
      return open.summary.usedBy.length > 0
        ? 'Its events are tried on the Bindings that use it: open one to try them.'
        : 'No Binding uses this connection, so it has no events to try.';
  }
  return '';
}

// eventEntry is one event of the list of the object called object: a button that shows its report, with the disc of from,
// the icon of the platform it comes in on; and, for the event shown, the control that takes the focus to its report, seen only when it
// has the focus. Its state comes in when it changes for that object, not when another object is opened. on says what the list is of:
// {binding, blocked, busy}, a Binding's events, a set that does not load, and a change of the kept events on its way. An example event
// with no expectation that did not run, in a set that loads, says why: it runs only when chosen, and on a Binding it carries no
// expectation for it. A kept example event is named by what it is, and has a Remove control after it, named for it.
function eventEntry(e, object, from, isShown, act, on) {
  const status = eventStatus(e);
  const onChoice = !e.ran && !e.expected && e.source !== 'own' && !on.blocked;
  if (onChoice) {
    status.text += ', runs when chosen';
  }
  const key = 'event:' + e.name;
  const button = el('button', {
    type: 'button',
    className: isShown ? 'event open' : 'event',
    attrs: { 'aria-current': isShown ? 'true' : false, 'aria-controls': isShown ? 'event-report' : false, 'data-key': key },
    on: { click: () => act.choose(e.name) },
  },
  el('span', { className: 'disc' }, icon(from, 18)),
  el('span', { className: 'event-head' },
    el('span', { className: 'event-name' }, e.source === 'own' ? 'Your event' : soft(e.name)),
    marked(pill(status), 'arrive', object + '\n' + e.name, status.text)),
  el('span', {
    className: 'event-summary',
    text: e.summary + (e.source === 'kept' ? ' · kept in examples/' : e.expected ? ' · expected for this Binding'
      : onChoice && on.binding ? ' · no expectation for this Binding' : ''),
  }));
  const remove = e.source !== 'kept' ? null : el('button', {
    type: 'button',
    className: 'link-button remove-kept',
    disabled: on.busy,
    attrs: { 'aria-label': 'Remove the kept event ' + e.name, 'data-key': 'unkeep:' + e.name },
    on: { click: () => act.unkeep(e.name) },
  }, icon('minus-circle-outline', 18), 'Remove');
  // Go to its report comes next after the event in the order of the keyboard, before Remove on a kept event.
  return el('li', { className: 'event-item' }, button, isShown ? el('button', {
    type: 'button',
    className: 'link-button to-report',
    text: 'Go to its report',
    attrs: { 'data-key': 'to-report' },
    on: { click: () => act.toReport() },
  }) : null, remove);
}

// place is a problem's place: file, line and path.
export function place(p) {
  const at = [p.file + (p.line > 0 ? ':' + p.line : ''), p.path].filter((x) => x !== '');
  return at.length > 0 ? at.join(' ') : p.part;
}

// shownPart is the report of e, the event shown, under the list: its title, which takes the focus from the control on e's entry, with
// Close the report beside it, and the report's parts, with the event itself after what was read from it; or, before e has a report,
// that it is running. connection is the ID of the connection that decoded it, whose thread or channel a drop leads to ('' for none).
// keptRead says the kept events of the directory read, so that the server takes a built-in example event kept again.
function shownPart(e, decodeOnly, connection, keptRead, ui, act) {
  const isOpen = (fold) => ui.folds.has(foldKey(e.name, fold));
  const bodyOpen = isOpen('event');
  const toggle = el('button', {
    type: 'button',
    className: 'link-button',
    attrs: { 'aria-expanded': bodyOpen ? 'true' : 'false', 'data-key': foldButtonKey(e.name, 'event') },
    on: { click: () => act.toggleFold(e.name, 'event') },
  }, icon(bodyOpen ? 'eye-off-outline' : 'eye-outline', 18), bodyOpen ? 'Hide the event' : 'Show the event');
  let body = null;
  if (bodyOpen && e.input !== null) {
    const headers = e.input.headers.map((h) => h.name + ': ' + h.value).join('\n');
    body = el('pre', { className: 'block', tabIndex: 0, attrs: { role: 'region', 'aria-label': 'The event', 'data-key': 'event-text:' + e.name } },
      textKeepingTabs(headers === '' ? e.input.body : headers + '\n\n' + e.input.body));
  } else if (bodyOpen) {
    body = el('p', { className: 'muted', text: 'Loading the event…' });
  }
  const event = el('div', { className: 'shown-event' }, toggle, body);
  const fold = {
    isOpen,
    toggle: (name) => act.toggleFold(e.name, name),
    key: (name) => foldButtonKey(e.name, name),
  };
  const close = el('button', {
    type: 'button',
    className: 'link-button',
    attrs: { 'data-key': 'close-report' },
    on: { click: () => act.closeReport(e.name) },
  }, icon('eye-off-outline', 18), 'Close the report');
  return el('section', { id: 'event-report', className: 'shown', attrs: { 'aria-labelledby': 'report-title' } },
  el('div', { className: 'report-head' },
    el('h3', { id: 'report-title', className: 'report-title', tabIndex: -1, attrs: { 'data-key': 'report-title' } },
      'Report of ', e.source === 'own' ? 'your event' : el('span', { className: 'event-name' }, soft(e.name))),
    close),
  e.report !== null
    ? renderReport(e.report, {
      decodeOnly, showMiss: decodeOnly ? null : (m) => act.showMiss(e.name, m), event, fold, key: (part) => 'report:' + part + ':' + e.name,
      // For a kept event, and for a built-in example event expected for the Binding, which the server then keeps as a kept event.
      rekeep: (e.source === 'kept' || (e.source === 'sample' && e.expected && keptRead)) && ui.kept.sending === null
        ? () => act.rekeep(e.name) : null,
      thread: connection === '' ? null : (at) => act.openConnectionThread(connection, at),
      channel: connection === '' ? null : () => act.openConnectionChannel(connection),
    })
    : [e.ran ? null : el('p', { className: 'muted', text: ui.waiting ? 'Running it…' : 'Not run in this check.' }), event]);
}

// ownForm makes the form for an event of the person's own, once: update shows it for the open object and the page's choices. While an
// example event is shown, Copy this event to edit fills the form with that event's kind, headers and body, which stay editable, and,
// for a kept one, what it is; when the form holds something else, it asks first. Beside it, the event's name and a line that says
// what it fills, by the event's kind, and that nothing runs until Try it, which describe it. While the files do not load, Try it is disabled, and a line under the form, which describes it,
// says why. Under the fields, the form lists what the open
// webhook connection, or the open Binding's, reads from a request, as the server read it from the connection's spec. Once the
// person's event has run on the open Binding, Keep this event, after what the event is, keeps it as an example event of the set with
// what it came to, which the server reads from its report; above it, what it will be kept as, in the server's words.
function ownForm(act) {
  const toggle = el('button', {
    type: 'button',
    className: 'link-button',
    attrs: { 'aria-expanded': 'false', 'data-key': 'toggle-own' },
    on: { click: act.toggleOwn },
  }, icon('clipboard-text-outline', 18), 'Try an event of your own');
  const select = el('select', { id: 'own-kind', attrs: { 'data-key': 'own-kind' } },
    ownKinds.map((k) => el('option', { value: k.kind, text: k.label })));
  const headersLabel = el('label', { htmlFor: 'own-headers', text: 'Headers, one "Name: value" a line' });
  const headers = el('textarea', { id: 'own-headers', className: 'code-input', rows: 3, spellcheck: false, attrs: { 'data-key': 'own-headers' } });
  const bodyLabel = el('label', { htmlFor: 'own-body', text: 'The body' });
  const bodyText = el('textarea', { id: 'own-body', className: 'code-input', rows: 8, spellcheck: false, attrs: { 'data-key': 'own-body' } });
  const error = el('p', { className: 'bad-text', hidden: true, attrs: { role: 'alert' } });
  const showKind = (kind) => {
    headersLabel.hidden = kind !== 'webhook';
    headers.hidden = kind !== 'webhook';
    setText(bodyLabel, kind === 'case' ? 'The case' : 'The body');
  };
  select.addEventListener('change', () => {
    showKind(select.value);
    act.ownKind(select.value);
  });

  let source = null; // the example event shown, which Copy this event to edit fills the form with
  const description = el('input', {
    id: 'keep-description', type: 'text', className: 'form-input', placeholder: 'e.g. a release published',
    attrs: { autocomplete: 'off', 'data-key': 'keep-description' },
  });
  const fillWith = (e) => {
    const kind = e.input.kind;
    select.value = kind;
    showKind(kind);
    headers.value = headerLines(e.input.headers);
    bodyText.value = e.input.body;
    if (e.source === 'kept') {
      description.value = e.event;
    }
    act.ownStart(kind);
    (kind === 'webhook' ? headers : bodyText).focus();
  };
  const startName = el('span', { id: 'own-start-event', className: 'own-start-event' });
  const start = el('button', {
    type: 'button', className: 'button', text: 'Copy this event to edit',
    attrs: { 'aria-describedby': 'own-start-event own-start-hint', 'data-key': 'own-start' },
    on: {
      click: () => {
        const e = source;
        if (e === null) {
          return;
        }
        const same = select.value === e.input.kind && headers.value === headerLines(e.input.headers) && bodyText.value === e.input.body;
        if ((headers.value === '' && bodyText.value === '') || same) {
          fillWith(e);
          return;
        }
        replaceQuestion().ask(e.name, (yes) => {
          if (yes) {
            fillWith(e);
          } else {
            start.focus();
          }
        });
      },
    },
  });
  const startHint = el('p', { id: 'own-start-hint', className: 'hint' });
  const startRow = el('div', { className: 'own-start', hidden: true }, el('div', { className: 'own-start-row' }, start, startName), startHint);
  const reads = el('section', { className: 'own-reads', hidden: true, attrs: { 'aria-labelledby': 'own-reads-title' } });

  const submit = el('button', { type: 'submit', className: 'button primary', text: 'Try it', attrs: { 'data-key': 'own-submit' } });
  const blockedNote = el('p', { id: 'own-blocked', className: 'bad-text', hidden: true, text: 'The files do not load: fix the problem first' });
  const form = el('form', {
    id: 'own-form',
    className: 'own-form',
    hidden: true,
    on: {
      submit: (ev) => {
        ev.preventDefault();
        act.sendOwn(select.value, select.value === 'webhook' ? headers.value : '', bodyText.value);
      },
    },
  },
  startRow, el('label', { htmlFor: 'own-kind', text: 'Kind' }), select, headersLabel, headers, bodyLabel, bodyText, error, reads,
  el('p', { className: 'muted', text: 'It runs against the files as they are now, as an example event does. It is held in memory while ' +
    'the page runs, and written to the directory only when you keep it and save.' }),
  blockedNote, el('div', {}, submit));

  // Keep this event: a form of its own, after the event's form, so that Enter in what the event is keeps it rather than tries it.
  // Above its button, what it will record, in the server's words (the event's keepAs); and, for an event that does not start a run, a
  // line that says so first, and the button says it too.
  let keepObject = '';
  const keepButton = el('button', { type: 'submit', className: 'button', text: 'Keep this event', attrs: { 'data-key': 'keep' } });
  const keepNoRun = el('p', { id: 'keep-no-run', className: 'keep-no-run', hidden: true, text: 'This event does not start a run.' });
  const keepAs = el('p', { id: 'keep-as', className: 'keep-as', hidden: true });
  const keepError = el('p', { className: 'bad-text', hidden: true, attrs: { role: 'alert' } });
  const keepForm = el('form', {
    className: 'own-form keep-form',
    hidden: true,
    attrs: { 'aria-labelledby': 'keep-title' },
    on: {
      submit: (ev) => {
        ev.preventDefault();
        if (keepObject !== '') {
          act.keep(keepObject, description.value);
        }
      },
    },
  },
  el('h3', { id: 'keep-title', className: 'own-reads-title', text: 'Keep it as an example event' }),
  el('label', { htmlFor: 'keep-description', text: 'What is this event?' }), description, keepError,
  el('p', { className: 'muted', text: keptNote + ' A webhook event keeps only the headers its connection reads for a field or the ' +
    'delivery. It is kept with what it comes to now, and runs on every change.' }),
  keepNoRun, keepAs, el('div', {}, keepButton));
  return {
    element: el('div', { className: 'own' }, toggle, form, keepForm),
    // clearKept empties the form, once the event was kept: the server lists it as the kept event, and holds no event of one's own.
    clearKept() {
      headers.value = '';
      bodyText.value = '';
      description.value = '';
    },
    // update shows the form for open, the open object, own, the page's choices: {open, kind, error}, shown, the event whose report
    // the pane shows, or null, kept, the page's choices of the kept events: {sending, error}, and blocked, that the set does not
    // load. Nothing typed is touched.
    update(open, own, shown, kept, blocked) {
      setAttr(toggle, 'aria-expanded', own.open ? 'true' : 'false');
      setAttr(toggle, 'aria-controls', own.open ? 'own-form' : false);
      form.hidden = !own.open;
      const kind = own.kind || (ownKinds.find((k) => k.platform === open.summary.platform) || ownKinds[0]).kind;
      if (select.value !== kind) {
        select.value = kind;
      }
      showKind(kind);
      setText(error, own.error);
      error.hidden = own.error === '';
      submit.disabled = blocked;
      setAttr(submit, 'aria-describedby', blocked ? 'own-blocked' : false);
      blockedNote.hidden = !blocked;
      source = shown !== null && (shown.source === 'sample' || shown.source === 'kept') && shown.input !== null ? shown : null;
      const keepable = own.open && !blocked && open.summary.kind === 'Binding' && shown !== null && shown.source === 'own' && shown.ran;
      keepObject = keepable ? open.object : '';
      keepForm.hidden = !keepable;
      const as = keepable ? shown.keepAs : null;
      const noRun = as !== null && !as.startsRun;
      keepNoRun.hidden = !noRun;
      keepAs.hidden = as === null;
      setText(keepAs, as === null ? '' : 'It will be kept as: ' + as.summary + '.');
      setText(keepButton, noRun ? 'Keep it as an event that should not start a run' : 'Keep this event');
      setAttr(keepButton, 'aria-describedby', as === null ? false : noRun ? 'keep-no-run keep-as' : 'keep-as');
      keepButton.disabled = kept.sending !== null;
      setText(keepError, kept.error);
      keepError.hidden = kept.error === '';
      startRow.hidden = source === null;
      fill(startName, source === null ? null : soft(source.name));
      setText(startHint, source === null ? '' : fillsWords(source.input.kind) + ' Nothing runs until you press Try it.');
      reads.hidden = !open.reads;
      fill(reads, open.reads ? readsList(open.reads) : null);
    },
  };
}

// fillsWords is what Copy this event to edit fills for an event of kind, by the names of the form's fields.
function fillsWords(kind) {
  switch (kind) {
    case 'webhook':
      return 'Fills Headers and Body below.';
    case 'case':
      return 'Fills the case below.';
  }
  return 'Fills the body below.';
}

// headerLines is headers as the form takes them: one "Name: value" a line.
function headerLines(headers) {
  return headers.map((h) => h.name + ': ' + h.value).join('\n');
}

// readsList is what a webhook connection reads, as the server gives it (State's open.reads): a heading; the fields in a table with the
// columns of the report's table of what the connection read (Field, Kind, Read from); and where the channel, the actor and the thread
// come from, and the headers of the delivery's ID and of the signature. Every name and pointer is text.
function readsList(r) {
  const pointers = (list, joint) => list.map((p, i) => [i > 0 ? joint : '', code(p)]);
  const rows = r.fields.map((f) => el('tr', {},
    el('td', { className: 'field-name', attrs: { 'data-label': 'Field' } }, code(f.name)),
    el('td', { className: 'field-kind', attrs: { 'data-label': 'Kind' }, text: f.kind }),
    el('td', { className: 'field-from', attrs: { 'data-label': 'Read from' } },
      f.header !== '' ? ['header ', code(f.header)] : f.from.length > 0 ? pointers(f.from, ' then ') : 'none')));
  const more = [
    ['Channel', r.channel.value !== '' ? ['always ', code(r.channel.value)] : r.channel.from.length > 0 ? pointers(r.channel.from, ' then ') : 'none'],
    ['Actor', r.actor.length === 0 ? 'none' : pointers(r.actor, ' or ')],
    ['Thread', r.thread === null ? 'none: each event is a thread of its own'
      : ['field ', code(r.thread.field), r.thread.prefix === '' ? '' : [' after ', code(r.thread.prefix)]]],
    r.delivery === '' ? null : ['Delivery ID', ['header ', code(r.delivery)]],
    r.signature === '' ? null : ['Signature', ['header ', code(r.signature)], ', not checked here'],
  ].filter((x) => x !== null);
  return [
    el('h3', { id: 'own-reads-title', className: 'own-reads-title', text: 'What the connection reads' }),
    el('p', { className: 'hint', text: 'As the connection\'s spec writes it. A field reads a header, or tries its JSON Pointers into the body in ' +
      'order; the actor is who caused the event, by which the agent\'s own events are dropped.' }),
    r.fields.length === 0 ? null : el('div', { className: 'table-wrap' }, el('table', { className: 'fields', attrs: { 'aria-label': 'Fields' } },
      el('thead', {}, el('tr', {}, ['Field', 'Kind', 'Read from'].map((h) => el('th', { scope: 'col', text: h })))),
      el('tbody', {}, rows))),
    el('dl', { className: 'own-reads-more' }, more.map(([term, ...value]) => [el('dt', { text: term }), el('dd', {}, value)])),
  ];
}

// replaceQuestion is the question asked before Copy this event to edit replaces what the own-event form holds: a dialog of the page,
// modal, made once at the end of the page's body, as the start screen's question is, and kept in replacing: the events pane is made
// again after an empty set, and its form asks the same question. Keep what I typed has the focus, and Escape answers with it.
let replacing = null;
function replaceQuestion() {
  if (replacing !== null) {
    return replacing;
  }
  const text = el('p', { id: 'own-question-text' });
  const keep = el('button', { type: 'button', className: 'button primary', text: 'Keep what I typed', attrs: { 'data-key': 'own-question-keep' } });
  const replace = el('button', { type: 'button', className: 'button bad', text: 'Replace with this event', attrs: { 'data-key': 'own-question-replace' } });
  const dialog = el('dialog', { className: 'question', attrs: { 'aria-labelledby': 'own-question-title', 'aria-describedby': 'own-question-text' } },
    el('h2', { id: 'own-question-title', className: 'question-title', text: 'Replace what you typed?' }), text,
    el('div', { className: 'question-actions' }, keep, replace));
  document.body.append(dialog);
  let answer = null;
  keep.addEventListener('click', () => dialog.close('keep'));
  replace.addEventListener('click', () => dialog.close('replace'));
  // Escape cancels the dialog, which closes it with no value: what was typed is kept.
  dialog.addEventListener('close', () => {
    const done = answer;
    answer = null;
    if (done !== null) {
      done(dialog.returnValue === 'replace');
    }
  });
  replacing = {
    // ask asks whether the example event called name may take the place of what the form holds, and calls done(true) when the
    // person says so, done(false) when they keep it.
    ask(name, done) {
      answer = done;
      setText(text, name + ' takes the place of the kind, headers and body in the form. What you typed is not kept.');
      dialog.returnValue = '';
      dialog.showModal();
      keep.focus();
    },
    // dismiss closes the question as Keep what I typed does, when it is open.
    dismiss() {
      if (dialog.open) {
        dialog.close('keep');
      }
    },
  };
  return replacing;
}

// dismissReplace closes the question asked before Copy this event to edit replaces what the own-event form holds, as Keep what I typed
// does, when it is open: for a set that another took the place of.
export function dismissReplace() {
  if (replacing !== null) {
    replacing.dismiss();
  }
}

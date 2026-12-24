// The Binding form: what the server's form of a Binding (State.open.form) shows and offers, drawn in the editor where the summary
// is, with a switch between it and the YAML view. The form of a webhook connection's thread and fields (State.open.connectionForm,
// connform.js) is drawn here too, with the same switch, builders and queue: what is said below of the Binding form is said of it. Every value, path, line, choice and mark is the server's: the page decides no rule,
// field, type or template, and offers only what the form's choices hold. An edit is one edit change, {edit: {object, op, path, key,
// value, quoted}}, that main.js sends through the page's one request path (build), so that it carries the newest revision, a 409
// draws the current State, and only the newest answer is drawn.
//
// Form edits and text typed in the YAML view of the same file never cross, and no typed text is ever dropped:
//   - The form makes no edit while text typed in the YAML view of its file waits to be sent, is held because the server did not take
//     it, or is sent and not yet answered (layoutSent): its controls are disabled and it says why. build() sends typed text before
//     any form edit. So every typed text of a file is sent, and answered, before a form edit of that file is made, and the form never
//     touches typed text: edits.js alone keeps it, and the YAML view shows the server's text only when none is kept.
//   - While a form edit of a file waits or is not answered (busy), the YAML view of that file is read-only, however it was reached:
//     the switch, a problem, an object of the same file. Text typed there starts from the server's text with those edits made.
//   - An edit is made on the form as the person saw it. An edit that moves paths (a trigger moved, a trigger, rule or entry removed or
//     renamed) or a typed change of the file, sent after that form was drawn, makes the edit stale: it is not sent, since its path may
//     name another value now, and the page says so. A trigger moved takes with it what the form keeps of it by its path (swapped).
//
// A refused edit keeps what the person typed in its control, with why under it, until they change it or the file's paths move.

import * as connform from './connform.js';
import { clean, code, el, fill, plural, setAttr, setText } from './dom.js';
import * as toFill from './fill.js';
import { icon } from './icons.js';
import { marked } from './motion.js';
import { summary as objectSummary } from './objects.js';

// The reasons of a refused edit, as the server's handler gives them.
const reasonNotLocal = 'notLocal';
const reasonBadEdit = 'badEdit';

// sentenceCap is how many characters of a server's sentence the form shows: a refusal can echo the value the person typed, at any
// length. docs/reference/limits.md states it.
const sentenceCap = 240;

// The form's fixed sentences.
const textNotLocal = 'Make this change in the YAML view: the form cannot make it without changing other lines of the file.';
const textBug = 'The page sent a change the server could not read (400). This is a bug in the page: make the change in the YAML view.';
const textStale = 'A change in the form was not sent: a trigger was moved, a trigger, rule or entry removed or renamed, or the YAML' +
  ' changed, after the form it was made in was drawn. Make it again.';
const textNoPath = 'Its name holds a "." or a "[", which the form cannot name in an edit: edit it in the YAML view.';
const textControl = 'It holds a tab or another control character, which the form does not show as it is: edit it in the YAML view.';
const textNoPlace = 'The form cannot add it to this document: add it in the YAML view.';
const textNumber = 'Enter a whole number.';

// lastStep splits path into the path that holds its last step and that step: {parent, key} for an entry, key null for an item. A key
// in a path never holds a "." or a "[" (the server gives such an entry no path), so the last of either starts the last step.
function lastStep(path) {
  const dot = path.lastIndexOf('.');
  const bracket = path.lastIndexOf('[');
  if (bracket > dot) {
    return { parent: path.slice(0, bracket), key: null };
  }
  return dot < 0 ? { parent: '', key: path } : { parent: path.slice(0, dot), key: path.slice(dot + 1) };
}

// pathSet is a set of the paths of a document, paths, that add(path) adds path to, with every path that holds it, and section(s) adds
// the path of s, a section of a form, to when the document has it.
function pathSet() {
  const paths = new Set();
  const add = (path) => {
    for (let at = path; at !== ''; at = lastStep(at).parent) {
      paths.add(at);
    }
  };
  const section = (s) => {
    if (s.set && s.path !== '') {
      add(s.path);
    }
  };
  return { paths, add, section };
}

// knownPaths is every path the document of form has: each value the form says is set, and every path that holds one.
function knownPaths(form) {
  const { paths: out, add, section } = pathSet();
  [form.backend.name, form.backend.namespace, form.connection.name, form.connection.namespace, form.channel, form.triggers].forEach(section);
  for (const t of form.triggers.items) {
    add(t.path);
    const l = t.limits;
    [t.type, t.from, t.from.id, t.match, t.exclude, t.extract, t.promptTemplate, l, l.rateLimit, l.maxRuns, l.per, l.maxConcurrent,
      l.maxRunsPerDay].forEach(section);
    for (const r of t.match.rules.concat(t.exclude.rules)) {
      section({ set: true, path: r.path });
    }
    for (const e of t.extract.entries) {
      section({ set: true, path: e.path });
      section(e.field);
      section(e.regex);
    }
  }
  return out;
}

// place is the edit that makes path hold value in a document whose paths are known: set it when the document has it, else add it,
// with the keys it lacks, to the nearest mapping the document has. null when no such mapping is known, or a missing step is an item.
function place(known, path, value, quoted) {
  if (path === '') {
    return null;
  }
  if (known.has(path)) {
    return { op: 'set', path, value, quoted };
  }
  const keys = [];
  let at = path;
  while (at !== '' && !known.has(at)) {
    const step = lastStep(at);
    if (step.key === null) {
      return null;
    }
    keys.unshift(step.key);
    at = step.parent;
  }
  if (at === '') {
    return null;
  }
  let v = value;
  for (let i = keys.length - 1; i >= 1; i--) {
    v = { [keys[i]]: v };
  }
  return { op: 'addEntry', path: at, key: keys[0], value: v, quoted };
}

// addTo is the edit that adds key with value to the mapping at path: to it when the document has it, else the mapping with it.
function addTo(known, path, key, value, quoted) {
  if (known.has(path)) {
    return { op: 'addEntry', path, key, value, quoted };
  }
  return /[.[]/.test(key) ? null : place(known, path + '.' + key, value, quoted);
}

// addedPaths adds to known the path at, which an edit adds with value, and the paths of the mappings value holds, so that an edit made
// before the answer is drawn sets them rather than adding them again.
function addedPaths(known, at, value) {
  known.add(at);
  if (value !== null && typeof value === 'object' && !Array.isArray(value)) {
    for (const [k, v] of Object.entries(value)) {
      addedPaths(known, at + '.' + k, v);
    }
  }
}

// editBody is an edit as the server's change takes it: no key, value or quoted it does not need.
function editBody(object, e) {
  const body = { object, op: e.op, path: e.path };
  if (e.key !== undefined) {
    body.key = e.key;
  }
  if (e.value !== undefined) {
    body.value = e.value;
  }
  if (e.quoted) {
    body.quoted = true;
  }
  return body;
}

// movesPaths says whether an edit can change what another path of the document names.
function movesPaths(op) {
  return op === 'removeItem' || op === 'removeEntry' || op === 'renameEntry' || op === 'moveItem';
}

// movedKey is key, a control's or an add row's (key below), with the path a in it made b: null when key is of another object than
// objectKey, or its path is not a or under it.
function movedKey(key, objectKey, a, b) {
  const head = 'form:' + objectKey + '|';
  const bar = key.indexOf('|', head.length);
  const path = key.slice(bar + 1);
  const under = path === a || (path.startsWith(a) && ['.', '[', ':'].includes(path.charAt(a.length)));
  if (!key.startsWith(head) || bar < 0 || !under) {
    return null;
  }
  return key.slice(0, bar + 1) + b + path.slice(a.length);
}

// cut is a server's sentence as the form shows it: cleaned, without the words every refused change starts with, and cut to
// sentenceCap characters.
function cut(text) {
  const chars = Array.from(clean(text).trim().replace(/^apply a change: /, '')); // by character: a cut never splits a pair of units
  const short = chars.length > sentenceCap ? chars.slice(0, sentenceCap).join('') + '…' : chars.join('');
  return /[.!?…]$/.test(short) ? short : short + '.';
}

// create makes the form. act holds what it needs of the page:
//   ask()            ask the server for a fresh answer (main.js build sends the edit)
//   redraw()         draw the page again from the State in hand
//   alert(text)      announce text in the page's alert line
//   showLine(line, focus)  move the YAML view to line when it is next drawn, giving it the focus with focus
//   local(file)      text typed in the YAML view of file that the server does not have: waiting or held; null when none
//   edited()         an edit was made: the page counts it as not saved until it is answered
//   open(id)         open the first object of the set whose ID is id
export function create(act) {
  const modes = new Map(); // kind -> the view the person chose for a Binding, or for a connection's fields, for the run: 'form' (the
  // default) or 'yaml'
  const modeOf = (kind) => modes.get(kind) || 'form';
  const queue = []; // edits not sent, oldest first
  let flight = null; // {edit, revision}: the edit sent last, until its answer is drawn or refused
  let settledFocus = ''; // the control to focus once an edit whose answer was not drawn is: a key, or keys, the first drawn of them
  const held = new Map(); // control key -> {value, text, line, layout, file}: what the person typed, not taken, and why
  let notice = null; // {objectKey, file, text, line, layout}: why an edit with no control of its own was not made
  const drafts = new Map(); // add row key -> what is typed in it
  const layout = new Map(); // file -> the first revision at which a change that moves paths, sent, is in the file
  const typedLayout = new Map(); // file -> the same, for text typed in the YAML view alone
  const resync = new Set(); // files whose edit failed with no answer: the next State drawn is where their paths stand
  const known = new Map(); // object key -> the paths its form has, with those of edits sent and not yet drawn
  const knownFrom = new Map(); // object key -> the form its known paths were read from
  const expanded = new Map(); // object key -> the paths of its triggers that are open
  let goal = null; // {path, line, objectKey}: a problem chosen, to open at its field or line once its object's form is drawn; or
  // {objectKey, addField: true}: a connection opened from a rule, to open at the row that adds a field
  let back = null; // {connKey, id, name, draft}: the Binding whose rule opened the connection connKey, and the key of that rule's add row
  let target = null; // {trigger, step, st, now}: a miss chosen, to open once the form marks it
  let lastSt = null;
  let root = null;
  let timer = 0;

  const layoutOf = (file) => layout.get(file) || 0;

  // swapped makes what the form keeps of the trigger at path a, in the document objectKey of file, the trigger's at b, and the other
  // way round, once a move (moveItem) made the two change places: whether it is open, what is typed in its add rows and in its controls
  // and not taken, and the rule's add row that opened the connection (back). items are the document's triggers before the move. A
  // value held in the file's form is kept as of the move, not dropped as old (prune): its key names the same trigger still.
  function swapped(objectKey, file, items, a, b) {
    if (!expanded.has(objectKey)) {
      expanded.set(objectKey, new Set(items.length > 0 ? [items[0].path] : []));
    }
    const open = expanded.get(objectKey);
    const openA = open.has(a);
    const openB = open.has(b);
    open.delete(a);
    open.delete(b);
    if (openA) {
      open.add(b);
    }
    if (openB) {
      open.add(a);
    }
    for (const kept of [drafts, held]) {
      const moved = [];
      for (const [k, v] of kept) {
        const to = movedKey(k, objectKey, a, b) ?? movedKey(k, objectKey, b, a);
        if (to !== null) {
          moved.push([k, to, v]);
        }
      }
      moved.forEach(([k]) => kept.delete(k));
      moved.forEach(([, to, v]) => kept.set(to, v));
    }
    if (back !== null && back.key === objectKey) {
      back.draft = movedKey(back.draft, objectKey, a, b) ?? movedKey(back.draft, objectKey, b, a) ?? back.draft;
      back.trigger = back.trigger === a ? b : back.trigger === b ? a : back.trigger;
    }
    for (const h of held.values()) {
      if (h.file === file) {
        h.layout = layoutOf(file);
      }
    }
  }

  // forget drops every edit not sent, in flight or held.
  function forget() {
    window.clearTimeout(timer);
    queue.length = 0;
    flight = null;
    held.clear();
    notice = null;
    layout.clear();
    typedLayout.clear();
    resync.clear();
  }

  // busy says whether an edit of file waits or is not answered.
  const busy = (file) => queue.some((e) => e.file === file) || (flight !== null && flight.edit.file === file);

  // find is the control of the form with data-key key, or null.
  function find(key) {
    if (root === null || key === '') {
      return null;
    }
    for (const node of root.querySelectorAll('[data-key]')) {
      if (node.dataset.key === key) {
        return node;
      }
    }
    return null;
  }

  // focusLater gives the focus to the first of keys whose control is drawn and enabled, once the page is drawn: after main.js has
  // put back the focus it had. The control is scrolled into view first: to the middle with centre, else as little as it takes.
  function focusLater(keys, centre) {
    window.queueMicrotask(() => {
      for (const k of keys) {
        const node = find(k);
        if (node !== null && !node.disabled) {
          node.scrollIntoView({ block: centre ? 'center' : 'nearest' });
          node.focus({ preventScroll: true });
          return;
        }
      }
    });
  }

  // succeeded notes that the edit e was made: its add row is emptied, unless the person typed in it since, and the focus goes where e
  // said.
  function succeeded(e) {
    if (e.group !== undefined) {
      e.group.applied = true;
    }
    if (e.draft !== undefined && JSON.stringify(drafts.get(e.draft)) === e.draftSent) {
      drafts.delete(e.draft);
    }
    settledFocus = e.focusAfter;
    if (e.after !== undefined) {
      e.after();
    }
  }

  // pending says whether an edit made with the control k waits or is not answered: its button takes no second press until then.
  const pending = (k) => queue.some((q) => q.control === k) || (flight !== null && flight.edit.control === k);

  // pressable is the attributes of a button that makes an edit: aria-disabled while its edit is pending, so that it keeps the focus.
  const pressable = (k) => ({ 'data-key': k, 'aria-disabled': pending(k) ? 'true' : false });

  // groupNote is what a refusal of e adds when e is the last part of a group whose first part was made: the name of a reference
  // changed, and its namespace did not.
  function groupNote(e) {
    if (e.groupTail === undefined || !e.group.applied) {
      return '';
    }
    return ' The ' + e.group.what + '\'s name was changed already, to ' + e.group.name + ', and its namespace was not: choose it again,' +
      ' or set the namespace in the YAML view.';
  }

  // dropGroup drops the edits not sent of the group of e, which was not made: the rest of a group means nothing without it.
  function dropGroup(e) {
    if (e.group === undefined) {
      return;
    }
    for (let i = queue.length - 1; i >= 0; i--) {
      if (queue[i].group === e.group) {
        queue.splice(i, 1);
      }
    }
  }

  // prune drops the edits that a change that moves paths made stale, and the holds and notice it made old, saying so.
  function prune() {
    let dropped = false;
    for (let i = queue.length - 1; i >= 0; i--) {
      if (queue[i].base < layoutOf(queue[i].file)) {
        queue.splice(i, 1);
        dropped = true;
      }
    }
    for (const [key, h] of held) {
      if (h.layout < layoutOf(h.file)) {
        held.delete(key);
      }
    }
    if (notice !== null && notice.layout < layoutOf(notice.file)) {
      notice = null;
    }
    if (dropped) {
      act.alert(textStale);
    }
  }

  // shownValue is what the control key shows: the newest value typed in it that the server does not have yet, else server.
  function shownValue(key, server) {
    for (let i = queue.length - 1; i >= 0; i--) {
      if (queue[i].control === key && queue[i].shown !== undefined) {
        return queue[i].shown;
      }
    }
    if (flight !== null && flight.edit.control === key && flight.edit.shown !== undefined) {
      return flight.edit.shown;
    }
    return held.has(key) ? held.get(key).value : server;
  }

  // enqueue notes the edit e, made in the form ctx drew, and asks for it to be sent: now, or after the server's pause in typing.
  // e is {make(known), control, shown, focusAfter, draft, group, line, after}; make returns the edit against the paths known when it is
  // sent, and after, when given, is called once the edit was made.
  // Edits of one group (a reference's name and namespace) stand or fall together.
  function enqueue(ctx, e, now) {
    if (e.shown === undefined && pending(e.control)) {
      return; // pressed again before the server had the first: one edit, and the button says so (pressable)
    }
    Object.assign(e, { object: ctx.open.object, objectKey: ctx.objectKey, file: ctx.file, base: ctx.st.revision });
    if (e.draft !== undefined) {
      e.draftSent = JSON.stringify(drafts.get(e.draft));
    }
    const pressed = e.shown === undefined ? find(e.control) : null;
    if (pressed !== null) {
      setAttr(pressed, 'aria-disabled', 'true'); // as pressable draws it until the answer, which draws the form again
    }
    held.delete(e.control);
    if (notice !== null && notice.objectKey === ctx.objectKey) {
      notice = null;
    }
    const last = queue.length > 0 ? queue[queue.length - 1] : null;
    if (e.shown !== undefined && last !== null && last.control === e.control && last.shown !== undefined) {
      queue[queue.length - 1] = e; // the newest value of a control replaces the one not sent
    } else {
      queue.push(e);
    }
    act.edited();
    window.clearTimeout(timer);
    if (now) {
      act.ask();
    } else {
      timer = window.setTimeout(act.ask, ctx.st.pauseMs);
    }
  }

  // refusal keeps what the edit e tried, with text and the line to make it at: in its control, or as the form's notice.
  function refusal(e, text, line) {
    if (e.shown !== undefined && !e.select) {
      held.set(e.control, { value: e.shown, text, line, layout: layoutOf(e.file), file: e.file });
    } else {
      notice = { objectKey: e.objectKey, file: e.file, text, line, layout: layoutOf(e.file) };
    }
  }

  // ended forgets the edit in flight, which did not succeed, and the move of paths it was sent as.
  function ended(f) {
    if (flight === f) {
      flight = null;
    }
    knownFrom.delete(f.edit.objectKey); // the paths it would have added are not there: read them again from the form drawn
    if (f.moved) {
      if (f.prevLayout === undefined) {
        layout.delete(f.edit.file);
      } else {
        layout.set(f.edit.file, f.prevLayout);
      }
    }
  }

  // openYaml shows the YAML view of an object of kind at line: read-only while the form's edits of its file are not answered (busy).
  function openYaml(kind, line, focus) {
    modes.set(kind, 'yaml');
    if (line > 0) {
      act.showLine(line, focus);
    }
    act.redraw();
  }

  // ---- What the form draws.

  // key is the data-key of the control of role at path in the form ctx draws: stable across draws, so that the focus stays on it.
  const key = (ctx, role, path) => 'form:' + ctx.objectKey + '|' + role + '|' + path;

  function nextId(ctx) {
    ctx.ids++;
    return 'bform-' + ctx.ids;
  }

  function yamlButton(ctx, line, role) {
    return el('button', {
      type: 'button', className: 'link-button', attrs: { 'data-key': key(ctx, 'yaml-' + role, String(line)) },
      on: { click: () => openYaml(ctx.kind, line, true) },
    }, icon('code-braces', 18), 'Open the YAML view at line ' + line);
  }

  // note is a line of the form that says why something is so, with the way to its line in the YAML view when it has one.
  function note(ctx, text, line, role, bad) {
    return el('div', { className: bad ? 'form-note bad' : 'form-note' },
      icon(bad ? 'alert-circle-outline' : 'information-outline', 18),
      el('div', { className: 'form-note-body' }, el('p', { text }), line > 0 ? yamlButton(ctx, line, role) : null));
  }

  // warningsAt are the engine's warnings of the object ctx draws whose path is path, or, with within, at path or under it.
  function warningsAt(ctx, path, within) {
    if (path === '') {
      return [];
    }
    return ctx.st.warnings
      .filter((w) => w.file + '#' + w.document === ctx.objectKey && (w.path === path || (within && w.path.startsWith(path + '.'))));
  }

  // warnNote says the warnings of the engine at path, under the field they are about; null for none. A value left to fill (a
  // placeholder, and no other warning) says what it is, "To fill: the channel's ID.", in a neutral tone; any other warning is said
  // in the warning colour. id, when given, is the note's, for the field's aria-describedby.
  function warnNote(ctx, path, id) {
    const said = warningsAt(ctx, path, false);
    if (said.length === 0) {
      return null;
    }
    if (said.every(toFill.isPlaceholder)) {
      const o = ctx.st.objects.find((x) => x.file + '#' + x.document === ctx.objectKey);
      return el('p', { id, className: 'field-note warn-note fill-text' }, icon('pencil-outline', 16),
        el('span', { text: 'To fill: ' + toFill.whatItIs(path, o === undefined ? '' : o.platform) + '.' }));
    }
    return el('p', { id, className: 'field-note warn-note warn-text' }, icon('alert-outline', 16),
      el('span', {}, el('span', { className: 'sr-only', text: 'Warning: ' }), said.map((w) => w.message).join(' ')));
  }

  // problemsAt are the messages of the engine's problems of the object ctx draws, by the control the form has for each problem's path
  // (controlOf, or the connection form's): a Map of the control's key to {trigger, messages}, trigger being the path of the trigger
  // the control is in, or ''. A problem whose path has no control in the form is not in it: the list at the top of the editor says it.
  function problemsAt(ctx) {
    const out = new Map();
    for (const p of ctx.st.problems) {
      if (p.path === '' || p.file + '#' + p.document !== ctx.objectKey) {
        continue;
      }
      const c = ctx.conn ? connform.controlOf(kit, ctx, p.path) : controlOf(ctx, p.path);
      if (c === null) {
        continue;
      }
      const at = out.get(c.key) || { trigger: c.trigger, messages: [] };
      at.messages.push(p.message);
      out.set(c.key, at);
    }
    return out;
  }

  // markProblems draws each problem of problemsAt in the form drawn at form, in the problem colour, right under its control, which
  // names the note in its aria-describedby. A control that is a trigger's heading, or is in a trigger that is closed, has it under the
  // trigger's heading.
  function markProblems(ctx, form) {
    const nodes = new Map();
    for (const n of form.querySelectorAll('[data-key]')) {
      if (!nodes.has(n.dataset.key)) {
        nodes.set(n.dataset.key, n);
      }
    }
    for (const [k, at] of problemsAt(ctx)) {
      const node = nodes.get(k) || (at.trigger === '' ? undefined : nodes.get(key(ctx, 'trigger', at.trigger)));
      if (node === undefined) {
        continue;
      }
      const id = nextId(ctx) + '-problem';
      const note = el('p', { id, className: 'field-note problem-note bad-text' }, icon('alert-circle-outline', 16),
        el('span', {}, el('span', { className: 'sr-only', text: 'Problem: ' }), at.messages.join(' ')));
      // Under a control, or after the notes already under the trigger's heading, so that they keep the order of the problems.
      let after = node.classList.contains('trigger-head') ? node.parentElement : node;
      while (after.nextElementSibling !== null && after.nextElementSibling.classList.contains('problem-note')) {
        after = after.nextElementSibling;
      }
      after.after(note);
      setAttr(node, 'aria-describedby', [node.getAttribute('aria-describedby'), id].filter((x) => x).join(' '));
      if (!node.classList.contains('trigger-head')) {
        setAttr(node, 'aria-invalid', 'true');
      }
    }
  }

  // blocked says why the scalar s cannot be edited in the form ctx draws, as {text, line}; null when it can.
  function blocked(ctx, s, value) {
    if (s.path === '') {
      return { text: textNoPath, line: s.line };
    }
    if (clean(value) !== value) {
      return { text: textControl, line: s.line };
    }
    if (place(ctx.known, s.path, '', false) === null) {
      return { text: textNoPlace, line: s.line };
    }
    return null;
  }

  // scalarField is a labelled control for the scalar s: a text input, a text area (opts.area) or a whole number (opts.number). A new
  // value is sent quoted with opts.quoted: a regular expression or a template. opts.yaml is the field's name in the YAML, which the
  // label shows after its words, smaller.
  function scalarField(ctx, role, label, s, opts) {
    const k = key(ctx, role, s.path === '' ? 'line' + s.line : s.path);
    const value = shownValue(k, s.text);
    const why = blocked(ctx, s, s.text);
    const h = held.get(k);
    const id = nextId(ctx);
    const noteId = id + '-note';
    const said = el('p', { id: noteId, className: 'field-note bad-text', hidden: h === undefined, text: h ? h.text : '' });
    const warned = warnNote(ctx, s.path, id + '-warn');
    const described = [h || why ? noteId : '', warned === null ? '' : warned.id].filter((x) => x !== '').join(' ');
    const control = el(opts.area ? 'textarea' : 'input', {
      id, type: opts.area ? undefined : 'text', className: opts.area ? 'form-input code-input' : 'form-input', value: clean(value),
      rows: opts.area ? opts.rows : undefined, spellcheck: false, disabled: ctx.lock !== null || why !== null,
      attrs: {
        'data-key': k, autocomplete: 'off', 'aria-label': opts.ariaLabel, 'aria-invalid': h ? 'true' : false,
        'aria-describedby': described === '' ? false : described,
      },
      on: { input: () => typedValue(ctx, s, k, control.value, opts, said) },
    });
    const labelled = opts.ariaLabel ? null : el('label', { htmlFor: id, className: 'form-label' }, label,
      opts.yaml ? [' ', el('code', { className: 'yaml-name', text: opts.yaml })] : null);
    const parts = [labelled, control, said, warned];
    if (opts.extra) {
      parts.push(opts.extra(control));
    }
    if (why !== null) {
      said.hidden = false;
      setText(said, why.text);
      parts.push(yamlButton(ctx, why.line, role));
    } else if (h && h.line > 0) {
      parts.push(yamlButton(ctx, h.line, role));
    }
    return el('div', { className: 'form-field' }, parts);
  }

  // typedValue sends text, typed in the control k of the scalar s, after the pause: as a whole number with opts.number, which waits,
  // and says so in said, while the text is not one.
  function typedValue(ctx, s, k, text, opts, said) {
    let value = text;
    if (opts.number) {
      if (!/^[0-9]+$/.test(text) || !Number.isSafeInteger(Number(text))) {
        for (let i = queue.length - 1; i >= 0; i--) {
          if (queue[i].control === k) {
            queue.splice(i, 1);
          }
        }
        held.set(k, { value: text, text: textNumber, line: 0, layout: layoutOf(ctx.file), file: ctx.file });
        said.hidden = false;
        setText(said, textNumber);
        return;
      }
      value = Number(text);
    }
    said.hidden = true;
    setText(said, '');
    enqueue(ctx, { make: (paths) => place(paths, s.path, value, opts.quoted), control: k, shown: text, line: s.line }, false);
  }

  // choiceField is a labelled select of choices, each {value, label}, showing the one at index current, or the text missing when
  // none is; pick(i) makes the edits of choice i.
  function choiceField(ctx, k, label, ariaLabel, choices, current, missing, disabled, pick) {
    const shown = shownValue(k, String(current));
    const id = nextId(ctx);
    const options = choices.map((ch, i) => el('option', { value: String(i), text: ch.label, selected: String(i) === shown }));
    if (current < 0 && shown === String(current)) {
      options.unshift(el('option', { value: '-1', text: missing, selected: true }));
    }
    const select = el('select', {
      id, className: 'form-input', disabled: ctx.lock !== null || disabled,
      attrs: { 'data-key': k, 'aria-label': ariaLabel },
      on: { change: () => pick(Number(select.value)) },
    }, options);
    return [ariaLabel ? null : el('label', { htmlFor: id, className: 'form-label', text: label }), select];
  }

  // refField is the select of a reference to another object of the set: its name, and its namespace when that differs from the
  // Binding's, which a reference that leaves it out takes. The two are one group: a namespace is not set when its name was not.
  function refField(ctx, role, label, ref, choices) {
    // That a reference with no namespace takes the Binding's mirrors the API's resolution; the State should carry the namespace a
    // reference resolves to, so that the page does not decide it.
    const ns = ref.namespace.text !== '' ? ref.namespace.text : ctx.namespace;
    const current = choices.findIndex((ch) => ch.name === ref.name.text && ch.namespace === ns);
    const k = key(ctx, role, ref.name.path);
    const why = blocked(ctx, ref.name, ref.name.text);
    const list = choices.map((ch) => ({ label: ch.name + ' (' + ch.namespace + ')' }));
    const missing = ref.name.text === '' ? '(none)' : ref.name.text + ' (not in the files)';
    const parts = choiceField(ctx, k, label, null, list, current, missing, why !== null, (i) => {
      const ch = choices[i];
      if (ch === undefined) {
        return;
      }
      const group = ch.namespace !== ns ? { what: label.toLowerCase(), name: ch.name, applied: false } : undefined;
      enqueue(ctx, {
        make: (paths) => place(paths, ref.name.path, ch.name, false), control: k, shown: String(i), select: true, group, line: ref.name.line,
      }, true);
      if (group !== undefined) {
        const nsKey = key(ctx, role + '-namespace', ref.namespace.path);
        enqueue(ctx, {
          make: (paths) => place(paths, ref.namespace.path, ch.namespace, false), control: nsKey, shown: ch.namespace, select: true, group,
          groupTail: true, line: ref.name.line,
        }, true);
      }
    });
    return el('div', { className: 'form-field' }, parts, why ? [el('p', { className: 'field-note', text: why.text }), yamlButton(ctx, why.line, role)] : null);
  }

  // unexpected says whether the event the form shows did not come out as its expectation says: its report has an expectation, and the
  // expectation did not hold. Where a trigger missed that event the form says so in red only then; as expected, or with no
  // expectation, in no red.
  function unexpected(ctx) {
    const e = ctx.open === null ? undefined : ctx.open.events.find((x) => x.name === ctx.chosen);
    return e !== undefined && e.report !== null && e.report.expect !== null && !e.report.expect.held;
  }

  // missMark is the mark of where a trigger missed the event the form shows: words with an icon, red when it was not as expected.
  function missMark(ctx, tag, size, text) {
    return el(tag, { className: unexpected(ctx) ? 'miss-mark bad-text' : 'miss-mark' }, icon('alert-circle-outline', size), text);
  }

  // turnedRow is the class of a row of a rule or an entry: turned where the report names it as where the trigger missed the event
  // shown, and unexpected too when that event did not come out as expected.
  function turnedRow(ctx, missed) {
    if (!missed || ctx.chosen === '') {
      return '';
    }
    return unexpected(ctx) ? 'turned unexpected' : 'turned';
  }

  // missWords say what a rule or an entry of step did when the report names it as the miss: an exclude rule turned the event away;
  // a match rule, or an extract entry's regular expression, did not match it.
  function missWords(step) {
    return step === 'exclude' ? 'Turned it away' : 'Did not match';
  }

  // ran says whether the event the form shows ran, so that its report says what it has for each field.
  function ran(ctx) {
    const e = ctx.open === null ? undefined : ctx.open.events.find((x) => x.name === ctx.chosen);
    return e !== undefined && e.ran;
  }

  // valueCell is what the chosen event has for a rule's or an entry's field, and, when the report names it as the miss, what it did
  // at step: match, exclude or extract. While no event ran it says why, and not that the field is not in the event: "no result" when
  // the files do not load, or the event chosen did not run, and "no event chosen" when none is.
  function valueCell(ctx, value, missed, step) {
    if (ctx.st.blocked) {
      return el('span', { className: 'muted', text: 'no result' });
    }
    if (ctx.chosen === '') {
      return el('span', { className: 'muted', text: 'no event chosen' });
    }
    if (!ran(ctx)) {
      return el('span', { className: 'muted', text: 'no result' });
    }
    const shown = value === null ? el('span', { className: 'muted', text: 'not in this event' }) : code(value === '' ? '""' : value);
    return [shown, missed ? missMark(ctx, 'span', 14, missWords(step)) : null];
  }

  // offersOf is what the choices offer a trigger of type: {ruleFields, extractFields, templateNames}, or null for a type the
  // connection's platform does not offer, which offers nothing.
  function offersOf(ctx, type) {
    return ctx.form.choices.types.find((x) => x.type === type) || null;
  }

  // patternHint says what a rule's pattern is, as the trigger reads it: a regular expression of Go's syntax, which finds a match
  // anywhere in the value unless ^ and $ anchor it to the ends.
  const patternHint = 'Each pattern is a regular expression, which matches anywhere in the value: ^ anchors it to the start, and $ to the end.';

  // toConnection says whether a trigger whose offers are offers reads the fields of the Binding's connection that the server gives a
  // form of (form.fieldsForm): its row that adds a rule then leads to that form.
  function toConnection(ctx, offers) {
    return ctx.form.fieldsForm !== '' && offers !== null;
  }

  // rulesTable is a trigger's match or exclude rules: field, pattern, the chosen event's value; each can be removed, and one added.
  // With hint, it says under them what a pattern is. An empty match says that every event passes it.
  function rulesTable(ctx, t, which, rules, offers, caption, hint) {
    const fields = offers === null ? [] : offers.ruleFields;
    const rows = rules.rules.map((r) => {
      const at = r.path === '' ? 'line' + r.line : r.path;
      const fieldKey = key(ctx, which + '-field', at);
      const opts = fields.includes(r.field) ? fields : [r.field].concat(fields);
      const free = opts.filter((f) => f === r.field || !rules.rules.some((x) => x.field === f));
      const fieldControl = r.path === '' || clean(r.field) !== r.field
        ? code(r.field)
        : choiceField(ctx, fieldKey, '', 'Field of the rule on ' + r.field,
          free.map((f) => ({ label: f + (fields.includes(f) ? '' : ' (not offered)') })), free.indexOf(r.field), r.field, false, (i) => {
            const to = free[i];
            if (to === undefined || to === r.field) {
              return;
            }
            enqueue(ctx, {
              make: () => ({ op: 'renameEntry', path: r.path, key: to }), control: fieldKey, shown: String(i), select: true,
              focusAfter: key(ctx, which + '-field', lastStep(r.path).parent + '.' + to), line: r.line,
            }, true);
          });
      const pattern = scalarField(ctx, which, '', { path: r.path, line: r.line, set: true, text: r.pattern },
        { quoted: true, ariaLabel: 'Pattern of the rule on ' + r.field });
      const remove = r.path === '' ? null : el('button', {
        type: 'button', className: 'link-button', text: 'Remove', disabled: ctx.lock !== null,
        attrs: { ...pressable(key(ctx, which + '-remove', r.path)), 'aria-label': 'Remove the rule on ' + r.field },
        on: {
          click: () => enqueue(ctx, {
            make: () => ({ op: 'removeEntry', path: r.path }), control: key(ctx, which + '-remove', r.path),
            focusAfter: key(ctx, which + '-add', t.path) + ':field', line: r.line,
          }, true),
        },
      });
      return el('tr', { className: turnedRow(ctx, r.missed) },
        el('td', { className: 'rule-field', attrs: { 'data-label': 'Field' } }, fieldControl),
        el('td', { className: 'rule-pattern', attrs: { 'data-label': 'Pattern' } }, pattern),
        el('td', { className: 'rule-value', attrs: { 'data-label': 'In this event' } }, valueCell(ctx, r.value, r.missed, which)),
        el('td', { className: 'rule-remove' }, remove));
    });
    const table = rows.length === 0
      ? el('p', { className: 'muted', text: which === 'match' ? 'No rule, so every event matches.' : 'No rule.' })
      : el('div', { className: 'table-wrap' }, el('table', { className: 'rules' },
        el('caption', { className: 'form-caption', text: caption }),
        el('thead', {}, el('tr', {}, ['Field', 'Pattern', 'In this event'].map((h) => el('th', { scope: 'col', text: h })),
          el('th', { scope: 'col' }, el('span', { className: 'sr-only', text: 'Remove' })))),
        el('tbody', {}, rows)));
    const addable = fields.filter((f) => !rules.rules.some((r) => r.field === f));
    const connection = toConnection(ctx, offers);
    const title = rows.length === 0 ? el('h4', { className: 'form-caption', text: caption }) : null;
    return el('div', { className: 'form-group' }, title, table, warnNote(ctx, rules.path),
      hint ? el('p', { className: 'hint', text: patternHint }) : null,
      addable.length > 0 || connection ? addRule(ctx, t, which, rules, addable, connection) : null);
  }

  // addRule is the row that adds a rule to a trigger's match or exclude: one of the fields offered that the rules do not have yet. It
  // says New rule and is drawn unfilled, so that under a table of rules it does not read as one more rule. With connection, a button on
  // the row's last line, after Add the rule, Add a field to the connection…, opens the connection's form at the row that adds a field;
  // the row is drawn then even with no field left to add. The button is not an entry of the Field list, so that moving through the
  // list opens nothing.
  function addRule(ctx, t, which, rules, fields, connection) {
    const dk = key(ctx, which + '-add', t.path);
    const draft = drafts.get(dk) || { field: fields.length > 0 ? fields[0] : '', pattern: '' };
    if (!fields.includes(draft.field)) {
      draft.field = fields.length > 0 ? fields[0] : '';
    }
    drafts.set(dk, draft);
    const fieldId = nextId(ctx);
    const patternId = nextId(ctx);
    const options = fields.map((f) => el('option', { value: f, text: f, selected: f === draft.field }));
    if (fields.length === 0) {
      options.push(el('option', { value: '', text: 'No field left to add', disabled: true, selected: true }));
    }
    const select = el('select', {
      id: fieldId, className: 'form-input', disabled: ctx.lock !== null, attrs: { 'data-key': dk + ':field' },
      on: { change: () => { draft.field = select.value; } },
    }, options);
    const toField = connection ? el('div', { className: 'to-connection' }, el('button', {
      type: 'button', className: 'link-button', text: 'Add a field to the connection…',
      attrs: { 'data-key': dk + ':connection' }, on: { click: () => openConnectionField(ctx, t, dk) },
    })) : null;
    // The empty pattern box reads as a box to fill, not as a rule whose pattern is empty.
    const pattern = el('input', {
      id: patternId, type: 'text', className: 'form-input', value: draft.pattern, spellcheck: false, disabled: ctx.lock !== null,
      placeholder: 'a pattern', attrs: { 'data-key': dk + ':pattern', autocomplete: 'off' },
      on: { input: () => { draft.pattern = pattern.value; } },
    });
    const add = () => {
      if (pending(dk + ':add') || draft.field === '') {
        return;
      }
      const field = draft.field;
      const value = draft.pattern;
      enqueue(ctx, {
        make: (paths) => addTo(paths, rules.path, field, value, true), control: dk + ':add', draft: dk,
        focusAfter: key(ctx, which, rules.path + '.' + field), line: rules.line,
      }, true);
    };
    return el('div', { className: 'add-row new-rule', attrs: { role: 'group', 'aria-label': 'Add a rule to ' + which } },
      el('span', { className: 'new-rule-label', text: 'New rule' }),
      el('div', { className: 'form-field rule-field' }, el('label', { htmlFor: fieldId, className: 'form-label', text: 'Field' }), select),
      el('div', { className: 'form-field wide' }, el('label', { htmlFor: patternId, className: 'form-label', text: 'Pattern' }), pattern),
      el('button', {
        type: 'button', className: 'button', text: 'Add the rule', disabled: ctx.lock !== null || fields.length === 0,
        attrs: pressable(dk + ':add'), on: { click: add },
      }),
      toField);
  }

  // openConnectionField opens the Binding's connection, whose fields the server gives a form (form.fieldsForm), at the row that adds
  // a field, its Name in focus; dk is the add row of the trigger t that asked. Once a field is added there, that row offers it first,
  // and the connection's form leads back to the Binding.
  function openConnectionField(ctx, t, dk) {
    const c = ctx.st.objects.find((x) => x.id === ctx.form.fieldsForm);
    if (c === undefined) {
      return;
    }
    const connKey = c.file + '#' + c.document;
    goal = { objectKey: connKey, addField: true };
    back = { connKey, id: ctx.o.id, key: ctx.objectKey, name: ctx.o.name, draft: dk, trigger: t.path };
    act.open(c.id);
  }

  // added notes that the field name was added on the connection ctx draws: the rule that opened it offers that field first.
  function added(ctx, name) {
    if (back === null || back.connKey !== ctx.objectKey) {
      return;
    }
    const d = drafts.get(back.draft) || { pattern: '' };
    d.field = name;
    drafts.set(back.draft, d);
  }

  // backButton leads from the connection ctx draws back to the Binding whose rule opened it, at that rule's add row; null when no rule
  // opened it.
  function backButton(ctx) {
    if (back === null || back.connKey !== ctx.objectKey) {
      return null;
    }
    const b = back;
    return el('button', {
      type: 'button', className: 'link-button back-link', attrs: { 'data-key': key(ctx, 'back', b.key) },
      on: {
        click: () => {
          back = null;
          goal = { objectKey: b.key, keys: [b.draft + ':field'], trigger: b.trigger };
          act.open(b.id);
        },
      },
    }, icon('transit-connection-variant', 18), 'Back to Binding ' + (b.name || '(no name)'));
  }

  // extractTable is a botMessage trigger's extract entries: name, field, regular expression and the chosen event's value.
  function extractTable(ctx, t, offers) {
    const fields = offers === null ? [] : offers.extractFields;
    const x = t.extract;
    const rows = x.entries.map((e) => {
      const at = e.path === '' ? 'line' + e.line : e.path;
      const nameKey = key(ctx, 'extract-name', at);
      const nameShown = shownValue(nameKey, e.name);
      const nameId = nextId(ctx);
      const name = e.path === '' || clean(e.name) !== e.name ? code(e.name) : el('input', {
        id: nameId, type: 'text', className: 'form-input', value: nameShown, spellcheck: false, disabled: ctx.lock !== null,
        attrs: { 'data-key': nameKey, autocomplete: 'off', 'aria-label': 'Name of the entry ' + e.name },
        on: {
          change: () => {
            const to = name.value;
            if (to === e.name || to === '') {
              return;
            }
            enqueue(ctx, {
              make: () => ({ op: 'renameEntry', path: e.path, key: to }), control: nameKey, shown: to,
              focusAfter: /[.[]/.test(to) ? '' : key(ctx, 'extract-name', x.path + '.' + to), line: e.line,
            }, true);
          },
        },
      });
      const fieldKey = key(ctx, 'extract-field', at);
      const opts = fields.includes(e.field.text) ? fields : [e.field.text].concat(fields);
      const fieldBlocked = blocked(ctx, e.field, e.field.text) !== null || e.path === '';
      const field = choiceField(ctx, fieldKey, '', 'Field of the entry ' + e.name,
        opts.map((f) => ({ label: f === '' ? '(none)' : f + (fields.includes(f) ? '' : ' (not offered)') })), opts.indexOf(e.field.text),
        e.field.text, fieldBlocked, (i) => {
          const to = opts[i];
          if (to !== undefined && to !== e.field.text) {
            enqueue(ctx, { make: (paths) => place(paths, e.field.path, to, false), control: fieldKey, shown: String(i), select: true, line: e.line }, true);
          }
        });
      const regex = scalarField(ctx, 'extract-regex', '', e.regex, { quoted: true, ariaLabel: 'Regular expression of the entry ' + e.name });
      const remove = e.path === '' ? null : el('button', {
        type: 'button', className: 'link-button', text: 'Remove', disabled: ctx.lock !== null,
        attrs: { ...pressable(key(ctx, 'extract-remove', e.path)), 'aria-label': 'Remove the entry ' + e.name },
        on: {
          click: () => enqueue(ctx, {
            make: () => ({ op: 'removeEntry', path: e.path }), control: key(ctx, 'extract-remove', e.path),
            focusAfter: key(ctx, 'extract-add', t.path) + ':name', line: e.line,
          }, true),
        },
      });
      return el('tr', { className: turnedRow(ctx, e.missed) },
        el('td', { className: 'rule-name', attrs: { 'data-label': 'Name' } }, name),
        el('td', { className: 'rule-field', attrs: { 'data-label': 'Field' } }, field),
        el('td', { className: 'rule-pattern', attrs: { 'data-label': 'Regular expression' } }, regex),
        el('td', { className: 'rule-value', attrs: { 'data-label': 'In this event' } }, valueCell(ctx, e.value, e.missed, 'extract')),
        el('td', { className: 'rule-remove' }, remove));
    });
    const caption = 'Extract: values the template reads as .Fields.<name>';
    const table = rows.length === 0
      ? el('p', { className: 'muted', text: 'No entry.' })
      : el('div', { className: 'table-wrap' }, el('table', { className: 'rules' },
        el('caption', { className: 'form-caption', text: caption }),
        el('thead', {}, el('tr', {}, ['Name', 'Field', 'Regular expression', 'In this event'].map((h) => el('th', { scope: 'col', text: h })),
          el('th', { scope: 'col' }, el('span', { className: 'sr-only', text: 'Remove' })))),
        el('tbody', {}, rows)));
    return el('div', { className: 'form-group' }, rows.length === 0 ? el('h4', { className: 'form-caption', text: caption }) : null, table,
      fields.length > 0 ? addExtract(ctx, t, fields) : null);
  }

  // addExtract is the row that adds an extract entry: its name, the field it reads and its regular expression.
  function addExtract(ctx, t, fields) {
    const x = t.extract;
    const dk = key(ctx, 'extract-add', t.path);
    const draft = drafts.get(dk) || { name: '', field: fields[0], regex: '' };
    drafts.set(dk, draft);
    const ids = [nextId(ctx), nextId(ctx), nextId(ctx)];
    const said = el('p', { className: 'field-note bad-text', hidden: true });
    const name = el('input', {
      id: ids[0], type: 'text', className: 'form-input', value: draft.name, spellcheck: false, disabled: ctx.lock !== null,
      attrs: { 'data-key': dk + ':name', autocomplete: 'off' }, on: { input: () => { draft.name = name.value; } },
    });
    const select = el('select', {
      id: ids[1], className: 'form-input', disabled: ctx.lock !== null, attrs: { 'data-key': dk + ':field' },
      on: { change: () => { draft.field = select.value; } },
    }, fields.map((f) => el('option', { value: f, text: f, selected: f === draft.field })));
    const regex = el('input', {
      id: ids[2], type: 'text', className: 'form-input', value: draft.regex, spellcheck: false, disabled: ctx.lock !== null,
      attrs: { 'data-key': dk + ':regex', autocomplete: 'off' }, on: { input: () => { draft.regex = regex.value; } },
    });
    const add = () => {
      if (pending(dk + ':add')) {
        return;
      }
      const entry = { field: draft.field, regex: draft.regex };
      const n = draft.name;
      if (n === '') {
        said.hidden = false;
        setText(said, 'Give the entry a name.');
        return;
      }
      said.hidden = true;
      enqueue(ctx, {
        make: (paths) => addTo(paths, x.path, n, entry, true), control: dk + ':add', draft: dk,
        focusAfter: /[.[]/.test(n) ? '' : key(ctx, 'extract-regex', x.path + '.' + n + '.regex'), line: x.line,
      }, true);
    };
    return el('div', { className: 'add-row', attrs: { role: 'group', 'aria-label': 'Add an extract entry' } },
      el('div', { className: 'form-field' }, el('label', { htmlFor: ids[0], className: 'form-label', text: 'Name' }), name),
      el('div', { className: 'form-field rule-field' }, el('label', { htmlFor: ids[1], className: 'form-label', text: 'Field' }), select),
      el('div', { className: 'form-field wide' }, el('label', { htmlFor: ids[2], className: 'form-label', text: 'Regular expression' }), regex),
      el('button', { type: 'button', className: 'button', text: 'Add the entry', disabled: ctx.lock !== null, attrs: pressable(dk + ':add'), on: { click: add } }),
      said);
  }

  // templateField is a trigger's prompt template, with a button for each name the template may read, which writes it at the caret.
  function templateField(ctx, t, offers) {
    const names = (offers === null ? [] : offers.templateNames).concat(t.templateNames);
    const s = t.promptTemplate;
    const k = key(ctx, 'template', s.path);
    return scalarField(ctx, 'template', 'Prompt template', s, {
      area: true, rows: 5, quoted: true,
      extra: (area) => (names.length === 0 ? null : el('div', { className: 'insert', attrs: { role: 'group', 'aria-label': 'Insert a field into the template' } },
        el('span', { className: 'muted', text: 'Insert a field:' }),
        names.map((n) => el('button', {
          type: 'button', className: 'chip', disabled: area.disabled,
          attrs: { 'data-key': k + ':insert:' + n },
          on: {
            click: () => {
              const node = find(k) || area;
              const at = node.selectionStart;
              const end = node.selectionEnd;
              const text = '{{ ' + n + ' }}';
              node.value = node.value.slice(0, at) + text + node.value.slice(end);
              node.focus();
              node.setSelectionRange(at + text.length, at + text.length);
              node.dispatchEvent(new Event('input'));
            },
          },
        }, code(n))))),
    });
  }

  // limitsGroup is a trigger's limits: its rate limit's three values and its cap for a day, each labelled in words with its YAML name
  // beside them, the window with the API's bounds on it (form.perBounds).
  function limitsGroup(ctx, t) {
    const l = t.limits;
    const per = ctx.form.perBounds;
    return el('div', { className: 'form-group' },
      el('h4', { className: 'form-caption', text: 'Limits' }),
      el('div', { className: 'form-row' },
        scalarField(ctx, 'max-runs', 'Runs in a window', l.maxRuns, { number: true, yaml: 'maxRuns' }),
        scalarField(ctx, 'per', 'Window (such as 1h; ' + per.min + ' to ' + per.max + ')', l.per, { yaml: 'per' }),
        scalarField(ctx, 'max-concurrent', 'At once', l.maxConcurrent, { number: true, yaml: 'maxConcurrent' }),
        scalarField(ctx, 'max-day', 'Runs a day (0: no cap)', l.maxRunsPerDay, { number: true, yaml: 'maxRunsPerDay' })));
  }

  // summaryOf is the line a trigger's button shows of it.
  function summaryOf(t) {
    const parts = [t.type.text || '(no type)'];
    if (t.match.rules.length > 0) {
      parts.push(plural(t.match.rules.length, 'match rule', 'match rules'));
    }
    if (t.exclude.rules.length > 0) {
      parts.push(plural(t.exclude.rules.length, 'exclude rule', 'exclude rules'));
    }
    if (t.extract.entries.length > 0) {
      parts.push(plural(t.extract.entries.length, 'extract entry', 'extract entries'));
    }
    return parts.join(' · ');
  }

  // missedIn says whether the form marks trigger t as where it missed the event the pane shows.
  function missedIn(ctx, t) {
    const marked = t.from.missed || t.match.rules.some((r) => r.missed) || t.exclude.rules.some((r) => r.missed) ||
      t.extract.entries.some((e) => e.missed);
    return ctx.chosen !== '' && marked;
  }

  // warnedPills are the pills of a trigger's head for the engine's warnings about the trigger, warned: how many are not placeholders,
  // in the warning colour, and "to fill" in a neutral tone when a value of the trigger is left to fill. Empty for none.
  function warnedPills(warned) {
    const others = warned.filter((w) => !toFill.isPlaceholder(w)).length;
    return [
      others === 0 ? null : el('span', { className: 'pill warn' }, icon('alert-outline', 14), plural(others, 'warning', 'warnings')),
      others === warned.length ? null : el('span', { className: 'pill fill' }, icon('pencil-outline', 14), 'to fill'),
    ].filter((p) => p !== null);
  }

  // headMarks holds the pills of a trigger's head, which share its end side by side; null for none.
  function headMarks(pills) {
    return pills.length === 0 ? null : el('span', { className: 'trigger-marks' }, pills);
  }

  // isOpen says whether the trigger at path is open: as the person left it, else the first trigger alone.
  function isOpen(ctx, path, index) {
    const open = expanded.get(ctx.objectKey);
    return open === undefined ? index === 0 : open.has(path);
  }

  function setOpen(objectKey, items, path, open) {
    if (!expanded.has(objectKey)) {
      expanded.set(objectKey, new Set(items.length > 0 ? [items[0].path] : []));
    }
    const set = expanded.get(objectKey);
    if (open) {
      set.add(path);
    } else {
      set.delete(path);
    }
  }

  // moveButton is the button that moves trigger t, at index i, to index to, one place up or down (way): null when there is no trigger
  // there, or the triggers do not move (the server's noMove). Once moved, the trigger keeps what the form kept of it, and the focus
  // goes with it, to the same button at its new place, or to its head when it has none there.
  function moveButton(ctx, t, i, to, way) {
    const tr = ctx.form.triggers;
    if (to < 0 || to >= tr.items.length || tr.noMove !== '') {
      return null;
    }
    const k = key(ctx, 'trigger-move-' + way, t.path);
    const other = tr.items[to].path;
    return el('button', {
      type: 'button', className: 'link-button move-trigger', text: 'Move trigger ' + i + ' ' + way, disabled: ctx.lock !== null,
      attrs: pressable(k),
      on: {
        click: () => {
          const items = tr.items.slice();
          const objectKey = ctx.objectKey;
          const file = ctx.file;
          enqueue(ctx, {
            make: () => ({ op: 'moveItem', path: t.path, value: to }), control: k, line: t.line,
            focusAfter: [key(ctx, 'trigger-move-' + way, other), key(ctx, 'trigger', other)],
            after: () => swapped(objectKey, file, items, t.path, other),
          }, true);
        },
      },
    });
  }

  // trigger draws one trigger: a button that opens and closes it, and, open, what the form edits of it.
  function trigger(ctx, t, i) {
    const open = isOpen(ctx, t.path, i);
    const bodyId = 'bform-trigger-' + i;
    const missed = missedIn(ctx, t);
    const head = el('button', {
      type: 'button', className: 'trigger-head',
      attrs: { 'aria-expanded': open ? 'true' : 'false', 'aria-controls': open ? bodyId : false, 'data-key': key(ctx, 'trigger', t.path) },
      on: {
        click: () => {
          setOpen(ctx.objectKey, ctx.form.triggers.items, t.path, !open);
          act.redraw();
        },
      },
    },
    el('span', { className: 'trigger-title', text: 'Trigger ' + i }),
    el('span', { className: 'trigger-summary', text: summaryOf(t) }),
    headMarks(warnedPills(warningsAt(ctx, t.path, true)).concat(missed
      ? [el('span', { className: unexpected(ctx) ? 'pill bad' : 'pill plain' }, icon('alert-circle-outline', 14),
        t.exclude.rules.some((r) => r.missed) ? 'turned the event away' : 'did not match the event')]
      : [])));
    // The head holds the pill when the trigger missed the event shown: the pill comes in when it comes or changes.
    marked(head, 'holds', ctx.objectKey + '\n' + t.path, missed ? (unexpected(ctx) ? 'bad' : 'plain') : '');
    if (!open) {
      return el('li', { className: 'trigger' }, el('h3', { className: 'trigger-h' }, head));
    }
    const offers = offersOf(ctx, t.type.text);
    const parts = [];
    const types = ctx.form.choices.types.map((x) => x.type);
    const typeKey = key(ctx, 'type', t.type.path);
    const typeOpts = types.includes(t.type.text) ? types : [t.type.text].concat(types);
    const typeBlocked = blocked(ctx, t.type, t.type.text);
    parts.push(el('div', { className: 'form-row' },
      el('div', { className: 'form-field' }, choiceField(ctx, typeKey, 'Type', null,
        typeOpts.map((x) => ({ label: x === '' ? '(none)' : x + (types.includes(x) ? '' : ' (not offered here)') })), typeOpts.indexOf(t.type.text),
        t.type.text, typeBlocked !== null, (j) => {
          const to = typeOpts[j];
          if (to !== undefined && to !== t.type.text) {
            enqueue(ctx, { make: (paths) => place(paths, t.type.path, to, false), control: typeKey, shown: String(j), select: true, line: t.line }, true);
          }
        })),
      el('div', { className: 'trigger-actions' },
        moveButton(ctx, t, i, i - 1, 'up'), moveButton(ctx, t, i, i + 1, 'down'),
        el('button', {
          type: 'button', className: 'link-button remove-trigger', text: 'Remove trigger ' + i, disabled: ctx.lock !== null,
          attrs: pressable(key(ctx, 'trigger-remove', t.path)),
          on: {
            click: () => enqueue(ctx, {
              make: () => ({ op: 'removeItem', path: t.path }), control: key(ctx, 'trigger-remove', t.path),
              focusAfter: key(ctx, 'trigger-add', ctx.form.triggers.path) + ':type', line: t.line,
            }, true),
          },
        }))));
    if (offers === null) {
      parts.push(note(ctx, ctx.form.choices.types.length === 0
        ? 'The form offers no field for this trigger: the Binding\'s connection is not in the files, or its platform is not known.'
        : 'The connection\'s platform does not take this type, so the form offers no field for it.', 0, 'offers', false));
    }
    // That a sender (from) belongs to a botMessage trigger alone mirrors the API's validation; the State should say which types take
    // one, so that the page does not decide it.
    if (t.from.set || t.type.text === 'botMessage') {
      parts.push(scalarField(ctx, 'sender', 'Sender ID (from.id)', t.from.id, {}));
      if (t.from.missed && ctx.chosen !== '') {
        parts.push(missMark(ctx, 'p', 16, 'The chosen event\'s sender is not this one, so the trigger did not match it.'));
      }
    }
    // What a pattern is is said once a trigger, under its first table of rules.
    // A trigger whose connection's fields have a form always has the row that adds a rule to match, the way to add a field there.
    const showMatch = t.match.set || (offers !== null && offers.ruleFields.length > 0) || toConnection(ctx, offers);
    if (showMatch) {
      parts.push(rulesTable(ctx, t, 'match', t.match, offers, 'Match, every rule must hold', true));
    }
    if (t.exclude.set || (offers !== null && offers.ruleFields.length > 0)) {
      parts.push(rulesTable(ctx, t, 'exclude', t.exclude, offers, 'Exclude, any rule turns the event away', !showMatch));
    }
    if (t.extract.set || (offers !== null && offers.extractFields.length > 0)) {
      parts.push(extractTable(ctx, t, offers));
    }
    if (t.thread.set) {
      parts.push(note(ctx, 'This trigger has a thread, which the form shows here and does not edit: edit it in the YAML view.', t.thread.line, 'thread', false));
    }
    // That a type with template names takes a template and limits mirrors the API's validation (a type that starts a turn requires
    // both); the State should say which types take each, so that the page does not infer it from the names.
    if (t.promptTemplate.set || (offers !== null && offers.templateNames.length > 0)) {
      parts.push(templateField(ctx, t, offers));
    }
    if (t.limits.set || (offers !== null && offers.templateNames.length > 0)) {
      parts.push(limitsGroup(ctx, t));
    }
    return el('li', { className: 'trigger' }, el('h3', { className: 'trigger-h' }, head),
      el('div', { id: bodyId, className: 'trigger-body' }, parts));
  }

  // duplicateOf says, for the type offer x whose new trigger the Binding's triggers would refuse as a duplicate of the one at
  // x.newTriggerDuplicates (the server's finding), which trigger that is, by its number, and why: in short, for the type's own option
  // (why), and naming the type, for a line of several (named); and what clears it, for a type other than mention: '' for mention, whose
  // trigger no edit makes another, else a sender or a rule for botMessage, and a rule for the others.
  function duplicateOf(ctx, x) {
    const index = ctx.form.triggers.items.findIndex((t) => t.path === x.newTriggerDuplicates);
    const at = { path: x.newTriggerDuplicates, index };
    if (x.type === 'mention') {
      const why = 'trigger ' + index + ' is a mention trigger already';
      return { ...at, why, named: why, clears: '' };
    }
    const lacks = x.type === 'botMessage' ? 'has no sender and no rule' : 'has no rule';
    return {
      ...at, why: 'trigger ' + index + ' of this type ' + lacks, named: 'trigger ' + index + ', a ' + x.type + ' trigger, ' + lacks,
      clears: x.type === 'botMessage' ? 'a sender or a rule' : 'a rule',
    };
  }

  // addTrigger is the row that appends a trigger of a type the connection's platform takes: the new trigger the server built for the
  // type chosen, sent whole. A type whose new trigger would duplicate one of the Binding's, which the server says, is offered
  // disabled, with why; with none left, the row says why, and leads to the trigger a new one would duplicate.
  function addTrigger(ctx) {
    const offered = ctx.form.choices.types;
    const tr = ctx.form.triggers;
    if (offered.length === 0) {
      return null;
    }
    const loads = offered.filter((x) => x.newTriggerDuplicates === '');
    const dk = key(ctx, 'trigger-add', tr.path);
    const draft = drafts.get(dk) || { type: '' };
    if (!loads.some((x) => x.type === draft.type)) {
      draft.type = loads.length > 0 ? loads[0].type : offered[0].type;
    }
    drafts.set(dk, draft);
    const id = nextId(ctx);
    const none = loads.length === 0;
    const blockedId = id + '-blocked';
    const select = el('select', {
      id, className: 'form-input', disabled: ctx.lock !== null || none, attrs: { 'data-key': dk + ':type' },
      on: { change: () => { draft.type = select.value; } },
    }, offered.map((x) => el('option', {
      value: x.type, text: x.newTriggerDuplicates === '' ? x.type : x.type + ' (' + duplicateOf(ctx, x).why + ')',
      disabled: x.newTriggerDuplicates !== '', selected: x.type === draft.type,
    })));
    const index = tr.items.length;
    const add = () => {
      const offer = loads.find((x) => x.type === draft.type);
      if (pending(dk + ':add') || offer === undefined) {
        return;
      }
      const value = offer.newTrigger;
      const newPath = tr.path + '[' + index + ']';
      setOpen(ctx.objectKey, tr.items, newPath, true);
      enqueue(ctx, {
        make: (paths) => (tr.set && paths.has(tr.path) ? { op: 'appendItem', path: tr.path, value } : place(paths, tr.path, [value], false)),
        control: dk + ':add', draft: dk, focusAfter: key(ctx, 'trigger', newPath), line: tr.line,
      }, true);
    };
    let blocked = null;
    if (none) {
      // The way out is the first trigger an edit can make another: a mention trigger stays one.
      const dups = offered.map((x) => duplicateOf(ctx, x));
      const fix = dups.find((d) => d.clears !== '');
      blocked = el('p', { id: blockedId, className: 'hint add-blocked' },
        'No trigger can be added: ' + dups.map((d) => d.named).join('; ') + ', so a new one would never run.' +
        (fix === undefined ? '' : ' Give trigger ' + fix.index + ' ' + fix.clears + ' first. '),
        fix === undefined ? null : el('button', {
          type: 'button', className: 'link-button', text: 'Open trigger ' + fix.index, attrs: { 'data-key': dk + ':open' },
          on: {
            click: () => {
              setOpen(ctx.objectKey, tr.items, fix.path, true);
              act.redraw();
              focusLater([key(ctx, 'trigger', fix.path)], false);
            },
          },
        }));
    }
    return el('div', { className: 'add-row', attrs: { role: 'group', 'aria-label': 'Add a trigger' } },
      el('div', { className: 'form-field' }, el('label', { htmlFor: id, className: 'form-label', text: 'Type of a new trigger' }), select),
      el('button', {
        type: 'button', className: 'button', text: 'Add a trigger', disabled: ctx.lock !== null || none,
        attrs: { ...pressable(dk + ':add'), 'aria-describedby': none ? blockedId : false }, on: { click: add },
      }),
      blocked);
  }

  // lockOf says why the form ctx draws takes no edit now, as {text, line}; null when it takes them.
  function lockOf(ctx, o) {
    if (ctx.form.readOnly !== '') {
      return {
        text: 'The form takes no edit of this ' + (ctx.conn ? 'connection' : 'Binding') + ': ' + cut(ctx.form.readOnly) + ' Edit it in the YAML view.',
        line: o.line,
      };
    }
    if (act.local(ctx.file) !== null || ctx.st.revision < (typedLayout.get(ctx.file) || 0)) {
      return {
        text: 'Text typed in the YAML view of ' + ctx.file + ' is not taken by the server yet. The form takes edits once it is; if the' +
          ' page says it was not applied, fix it in the YAML view.',
        line: 0,
      };
    }
    return null;
  }

  // heads are the lines a form of ctx starts with: why it takes no edit now, and why an edit with no control of its own was not made.
  function heads(ctx) {
    const parts = [];
    if (ctx.lock !== null) {
      parts.push(note(ctx, ctx.lock.text, ctx.lock.line, 'lock', true));
    }
    if (notice !== null && notice.objectKey === ctx.objectKey) {
      parts.push(note(ctx, notice.text, notice.line, 'notice', true));
    }
    return parts;
  }

  // formBody draws the form of ctx.
  function formBody(ctx) {
    const f = ctx.form;
    const parts = heads(ctx);
    parts.push(el('div', { className: 'form-row refs' },
      refField(ctx, 'connection', 'Connection', f.connection, f.choices.connections),
      refField(ctx, 'backend', 'Agent backend', f.backend, f.choices.backends),
      scalarField(ctx, 'channel', 'Channel', f.channel, { extra: (control) => channelSource(control, f.channelSource) })));
    // The row that adds a trigger is beside the heading, in view above the first trigger however long the triggers are.
    parts.push(el('div', { className: 'triggers-head' },
      el('h2', { className: 'form-heading' }, 'Triggers', el('span', { className: 'form-heading-note', text: 'numbered from 0, first match wins' })),
      addTrigger(ctx)));
    if (f.triggers.noMove !== '' && f.triggers.items.length > 1) {
      parts.push(note(ctx, 'The form moves no trigger of this Binding: ' + cut(f.triggers.noMove), f.triggers.line, 'no-move', false));
    }
    if (f.triggers.items.length === 0) {
      parts.push(el('p', { className: 'muted', text: 'This Binding lists no trigger.' }));
    } else {
      parts.push(el('ol', { className: 'trigger-list', attrs: { 'aria-label': 'Triggers' } }, f.triggers.items.map((t, i) => trigger(ctx, t, i))));
    }
    return parts;
  }

  // channelSource is the line under Channel that says where the Binding's connection takes the channel from (source, the server's
  // channelSource), and describes control; null when the server does not know it.
  function channelSource(control, source) {
    let said = null;
    if (source !== null && source.value !== '') {
      said = ['The connection gives every event the channel ', code(source.value), '.'];
    } else if (source !== null && source.from.length > 0) {
      said = ['The connection reads it from the event\'s body: ', source.from.map((p, i) => [i > 0 ? ' then ' : '', code(p)]),
        source.from.length > 1 ? ', the first it has.' : '.'];
    } else if (source !== null && source.shape !== '') {
      said = source.shape.charAt(0).toUpperCase() + source.shape.slice(1) + '.';
    }
    if (said === null) {
      return null;
    }
    const id = control.id + '-source';
    setAttr(control, 'aria-describedby', [control.getAttribute('aria-describedby'), id].filter((x) => x).join(' '));
    return el('p', { id, className: 'hint', attrs: { 'data-key': 'channel-source' } }, said);
  }

  // controlOf is the control of the form for path, and the trigger it is in: {key, trigger}; null when the form has none for it.
  function controlOf(ctx, path) {
    const f = ctx.form;
    const top = [
      [f.connection.name.path, 'connection', f.connection.name.path], [f.connection.namespace.path, 'connection', f.connection.name.path],
      [lastStep(f.connection.name.path).parent, 'connection', f.connection.name.path],
      [f.backend.name.path, 'backend', f.backend.name.path], [f.backend.namespace.path, 'backend', f.backend.name.path],
      [lastStep(f.backend.name.path).parent, 'backend', f.backend.name.path], [f.channel.path, 'channel', f.channel.path],
    ];
    for (const [p, role, at] of top) {
      if (p !== '' && p === path) {
        return { key: key(ctx, role, at), trigger: '' };
      }
    }
    if (path === f.triggers.path) {
      return { key: key(ctx, 'trigger-add', f.triggers.path) + ':type', trigger: '' };
    }
    for (const t of f.triggers.items) {
      if (path !== t.path && !path.startsWith(t.path + '.')) {
        continue;
      }
      const l = t.limits;
      const pairs = [
        [t.path, 'trigger'], [t.type.path, 'type'], [t.from.path, 'sender', t.from.id.path], [t.from.id.path, 'sender'],
        [t.promptTemplate.path, 'template'], [l.path, 'max-runs', l.maxRuns.path], [l.rateLimit.path, 'max-runs', l.maxRuns.path],
        [l.maxRuns.path, 'max-runs'], [l.per.path, 'per'], [l.maxConcurrent.path, 'max-concurrent'], [l.maxRunsPerDay.path, 'max-day'],
      ];
      for (const which of ['match', 'exclude']) {
        pairs.push([t[which].path, which + '-add', t.path, ':field']);
        for (const r of t[which].rules) {
          pairs.push([r.path, which]);
        }
      }
      pairs.push([t.extract.path, 'extract-add', t.path, ':name']);
      for (const e of t.extract.entries) {
        pairs.push([e.path, 'extract-name'], [e.field.path, 'extract-field', e.path], [e.regex.path, 'extract-regex']);
      }
      for (const [p, role, at, suffix] of pairs) {
        if (p !== '' && p === path) {
          return { key: key(ctx, role, at === undefined ? p : at) + (suffix || ''), trigger: t.path };
        }
      }
      return null; // in the trigger, and not a value of the form: its thread, say
    }
    return null;
  }

  // missedControl is the key of the control the form marks as where trigger t turned the chosen event away at step; '' when none.
  function missedControl(ctx, t, step) {
    switch (step) {
      case 'sender':
        return t.from.missed ? key(ctx, 'sender', t.from.id.path) : '';
      case 'match':
      case 'exclude': {
        const r = t[step].rules.find((x) => x.missed);
        return r === undefined ? '' : key(ctx, step, r.path === '' ? 'line' + r.line : r.path);
      }
      case 'extract': {
        const e = t.extract.entries.find((x) => x.missed);
        return e === undefined ? '' : key(ctx, 'extract-regex', e.regex.path === '' ? 'line' + e.regex.line : e.regex.path);
      }
    }
    return '';
  }

  // resolve takes the goal and the target the person chose, now that the form of their object is drawn, and returns the controls to
  // focus, the first that is drawn: none for none. For a problem chosen it sets ctx.centre, so that its control is scrolled to the
  // middle of the view.
  function resolve(ctx) {
    let focus = [];
    if (goal !== null && goal.objectKey !== ctx.objectKey) {
      goal = null; // another object was opened since
    }
    if (goal !== null && (goal.addField || goal.keys !== undefined)) {
      const g = goal;
      goal = null;
      modes.set(ctx.kind, 'form');
      if (ctx.form !== null && g.trigger !== undefined && !ctx.conn) {
        setOpen(ctx.objectKey, ctx.form.triggers.items, g.trigger, true);
      }
      focus = g.addField ? [connform.addNameKey(kit, ctx)] : g.keys;
    } else if (goal !== null && goal.part !== undefined) {
      const g = goal;
      goal = null;
      const at = ctx.conn && ctx.form !== null ? connform.openAt(kit, ctx, g.part) : { key: '', line: ctx.o.line };
      if (at.key !== '' && ctx.lock === null) {
        modes.set(ctx.kind, 'form');
        focus = [at.key];
      } else {
        modes.set(ctx.kind, 'yaml');
        act.showLine(at.line, true);
      }
    } else if (goal !== null) {
      const g = goal;
      goal = null;
      const c = ctx.form === null ? null : ctx.conn ? connform.controlOf(kit, ctx, g.path) : controlOf(ctx, g.path);
      if (c !== null && ctx.lock === null) {
        modes.set(ctx.kind, 'form');
        if (c.trigger !== '') {
          setOpen(ctx.objectKey, ctx.form.triggers.items, c.trigger, true);
        }
        focus = [c.key, c.trigger === '' ? '' : key(ctx, 'trigger', c.trigger)];
        ctx.centre = true;
      } else {
        modes.set(ctx.kind, 'yaml');
        act.showLine(g.line, true);
      }
    }
    if (ctx.conn) {
      target = null; // a miss is a Binding's
    }
    if (target !== null) {
      const t = ctx.form === null ? undefined : ctx.form.triggers.items[target.trigger];
      if (t === undefined) {
        target = null;
      } else {
        setOpen(ctx.objectKey, ctx.form.triggers.items, t.path, true);
        const marked = missedControl(ctx, t, target.step);
        if (marked !== '' && (target.now || ctx.st !== target.st)) {
          focus = [marked, key(ctx, 'trigger', t.path)];
          target = null;
        } else if (ctx.st !== target.st) {
          focus = [key(ctx, 'trigger', t.path)];
          target = null;
        }
      }
    }
    return focus;
  }

  // viewSwitch is the pair of buttons that shows the form or the YAML view of a Binding, or of a webhook connection.
  function viewSwitch(ctx, formOK) {
    const isForm = modeOf(ctx.kind) === 'form' && formOK;
    return el('div', { className: 'view-switch', attrs: { role: 'group', 'aria-label': 'View of this ' + ctx.kind } },
      el('button', {
        type: 'button', className: 'switch-button', disabled: !formOK,
        attrs: { 'aria-pressed': isForm ? 'true' : 'false', 'data-key': 'form-view:form' },
        on: {
          click: () => {
            modes.set(ctx.kind, 'form');
            if (act.local(ctx.file) !== null) {
              act.ask(); // typed text goes now, not after the pause: the form waits for it
            }
            act.redraw();
          },
        },
      }, icon('file-document-outline', 18), 'Form'),
      el('button', {
        type: 'button', className: 'switch-button',
        attrs: { 'aria-pressed': isForm ? 'false' : 'true', 'data-key': 'form-view:yaml' },
        on: { click: () => openYaml(ctx.kind, ctx.o.line, false) },
      }, icon('code-braces', 18), 'YAML'));
  }

  // kit is what connform.js draws the form of a connection's thread and fields with: this form's builders, paths and queue.
  const kit = {
    key, nextId, scalarField, choiceField, enqueue, pressable, pending, note, heads, backButton, added, place, addTo, pathSet, drafts,
  };

  return {
    // draw draws, in place of the summary, the open Binding's form or summary, or the open webhook connection's, and its view switch
    // on the editor's heading line, and returns whether the form is shown, in the YAML view's place: the page hides the YAML view then,
    // and shows it otherwise. st is the State drawn; open is its open object when it is the one the page has open, else null; o is
    // that object as st.objects has it; ui holds {fileOnly, chosen, summary, viewSwitch}: the event whose report the events pane shows
    // and that st was asked for, whose values and marks the form shows ('' for none), the element of the summary and that of the
    // switch. Another kind of object, a connection the server gives no form, or a file shown with none open, leaves the summary as it
    // is, and shows no form and no switch. Until the State of the connection opened comes, a connection whose platform is webhook is
    // taken to have one.
    draw(st, open, o, ui) {
      const fresh = st !== lastSt;
      lastSt = st;
      if (fresh) {
        const waited = resync.size > 0 && queue.length > 0;
        for (const file of resync) {
          layout.set(file, st.revision);
        }
        resync.clear();
        if (waited) {
          act.ask(); // take held these back until the files' paths were known again
        }
        if (flight !== null && st.revision > flight.revision) {
          succeeded(flight.edit);
          flight = null;
        }
      }
      prune();
      const conn = o !== undefined && o.kind === 'ChatConnection' && (open === null ? o.platform === 'webhook' : open.connectionForm !== null);
      if (ui.fileOnly || o === undefined || (o.kind !== 'Binding' && !conn)) {
        fill(ui.viewSwitch);
        root = null;
        goal = null;
        target = null;
        return false;
      }
      const form = open === null ? null : conn ? open.connectionForm : open.form;
      const ctx = {
        st, open, o, form, kind: o.kind, conn, file: o.file, objectKey: o.file + '#' + o.document, namespace: o.namespace,
        chosen: ui.chosen, ids: 0, lock: null, centre: false,
      };
      ctx.known = form === null ? new Set() : conn ? connform.knownPaths(kit, form) : knownPaths(form);
      if (form !== null) {
        if (knownFrom.get(ctx.objectKey) !== form) {
          known.set(ctx.objectKey, ctx.known);
          knownFrom.set(ctx.objectKey, form);
        }
        ctx.known = known.get(ctx.objectKey);
        ctx.lock = lockOf(ctx, o);
      }
      let focus = [];
      if (open !== null) {
        focus = resolve(ctx);
      }
      if (fresh && settledFocus !== '' && flight === null) {
        focus = focus.concat(settledFocus);
        settledFocus = '';
      }
      const showForm = modeOf(ctx.kind) === 'form' && (open === null || form !== null);
      fill(ui.viewSwitch, viewSwitch(ctx, open === null || form !== null));
      const parts = [];
      if (open === null) {
        parts.push(showForm ? el('p', { className: 'muted', text: 'Checking…' }) : null);
      } else if (form === null) {
        parts.push(el('p', { className: 'muted', text: 'The form returns when the YAML parses.' }));
      } else if (showForm) {
        parts.push(conn ? connform.body(kit, ctx) : formBody(ctx));
      } else {
        parts.push(objectSummary(open));
      }
      root = el('section', { className: 'bform', attrs: { 'aria-label': o.kind + ' ' + (o.name || '') } }, parts);
      if (showForm && form !== null) {
        markProblems(ctx, root);
      }
      fill(ui.summary, root);
      if (focus.length > 0) {
        focusLater(focus, ctx.centre);
      }
      return showForm;
    },

    // take is the edit to send now, as {body, edit, ...}: main.js sends body as the change, at revision, the set's newest; null when
    // none waits. An edit whose form is stale is dropped, and the page says so.
    take(revision) {
      prune();
      while (queue.length > 0 && !resync.has(queue[0].file)) {
        const e = queue.shift();
        const made = e.make(known.get(e.objectKey) || new Set());
        if (made === null) {
          dropGroup(e);
          const text = textNoPlace + groupNote(e);
          refusal(e, text, e.line);
          act.alert(text);
          act.redraw();
          continue;
        }
        if (flight !== null) {
          succeeded(flight.edit); // its answer came and was not drawn: a newer request was wanted
        }
        flight = { edit: e, revision, body: editBody(e.object, made), moved: movesPaths(made.op), prevLayout: layout.get(e.file) };
        if (flight.moved) {
          layout.set(e.file, revision + 1);
        }
        if (made.op === 'addEntry' && known.has(e.objectKey)) {
          addedPaths(known.get(e.objectKey), made.path + '.' + made.key, made.value);
        }
        if (queue.length > 0) {
          act.ask();
        }
        return flight;
      }
      return null;
    },

    // layoutSent notes that text typed in the YAML view of file was sent at revision: a form drawn before its answer is stale.
    layoutSent(file, revision) {
      layout.set(file, revision + 1);
      typedLayout.set(file, revision + 1);
    },

    // refused notes the server's refusal of the edit f (422): reason is notLocal or badEdit, and error the server's sentence.
    refused(f, error, reason) {
      ended(f);
      dropGroup(f.edit);
      const text = (reason === reasonNotLocal ? textNotLocal
        : reason === reasonBadEdit ? 'The form could not make this change: ' + cut(error) : 'The server refused the change: ' + cut(error)) +
        groupNote(f.edit);
      refusal(f.edit, text, reason === reasonNotLocal ? f.edit.line : 0);
      act.alert(text);
      act.redraw();
    },

    // failed notes that the edit f failed: status 400 is a bug in the page; with anything else it may have been applied, so the page
    // asks the server where the files stand.
    failed(f, text, status) {
      ended(f);
      dropGroup(f.edit);
      if (status === 400) {
        const bug = textBug + groupNote(f.edit);
        refusal(f.edit, bug, f.edit.line);
        act.alert(bug);
        act.redraw();
        return;
      }
      // With no answer (status 0) the change may have been applied; the text of a 500 says so already.
      const said = text + (status === 0 ? ' The change may have been applied.' : '') + ' The page asks the server for the files again.' +
        groupNote(f.edit);
      refusal(f.edit, said, 0);
      resync.add(f.edit.file);
      act.alert(said);
      act.ask();
    },

    // forget drops every edit not sent, in flight or held: the server's State after a 409 is drawn as it is.
    forget,

    // reset drops everything the form keeps of the set, by file, object or control, as forget does and with what the person typed in
    // an add row, the paths known of each form, the triggers open, and a problem or a miss to open: another set has taken its place,
    // whose files and objects may have the same names. The view chosen, form or YAML, is the person's for the run, and stays.
    reset() {
      forget();
      settledFocus = '';
      drafts.clear();
      known.clear();
      knownFrom.clear();
      expanded.clear();
      goal = null;
      back = null;
      target = null;
      lastSt = null;
      root = null;
    },

    // busy says whether an edit of file waits or is not answered: the YAML view of file takes no typing until it is.
    busy,

    // waiting says whether an edit waits to be sent: in its pause, or held back by take until a State is drawn.
    waiting() {
      return queue.length > 0;
    },

    // drafted says whether text is typed in an add row and not added: a rule's pattern, an extract entry's name or pattern, or a
    // connection field's name or source.
    drafted() {
      return [...drafts.values()].some((d) => (d.pattern || '') !== '' || (d.name || '') !== '' || (d.regex || '') !== '' ||
        (d.value || '') !== '');
    },

    // unsent says whether an edit waits or is not answered: the page counts it as not saved.
    unsent() {
      return queue.length > 0 || flight !== null;
    },

    // goTo notes a problem chosen: once its object's form is drawn, the field of its path opens, else the YAML view at its line. A
    // connection the server gives no form shows its YAML view.
    goTo(problem, o) {
      const formed = o.kind === 'Binding' || o.kind === 'ChatConnection';
      goal = problem.path === '' || !formed ? null : { path: problem.path, line: problem.line, objectKey: o.file + '#' + o.document };
    },

    // openConnection notes the connection o opened from a drop in a report, at part: 'threadField' or 'whenMissing', its form with
    // the focus on the field the thread comes from or on what happens to an event without it, or 'channel', its YAML view at the
    // channel's line. A connection whose form cannot be drawn, or takes no edit, shows its YAML view at the part's line.
    openConnection(o, part) {
      goal = { objectKey: o.file + '#' + o.document, part };
    },

    // follow notes a miss chosen in a report: the form opens at its trigger, and at the rule, sender or entry the form marks there.
    // now says the report is of the event the State drawn was asked for, so its marks are the miss's.
    follow(miss, now) {
      modes.set('Binding', 'form');
      target = { trigger: miss.trigger, step: miss.step, st: lastSt, now };
    },
  };
}

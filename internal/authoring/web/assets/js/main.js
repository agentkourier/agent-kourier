// The page of agent-kourier ui. It draws what the server's State says and decides nothing about a Binding: every problem, verdict
// and report is the server's, which runs the broker's own code. What the page does choose is where to look: the object open (the
// first Binding of the set until the person picks one), the event shown, the line in sight. Text typed in the YAML view waits in
// edits, for each file, until it is sent: one file a request, the file typed in first going first. A save sends every file's waiting
// text before it asks for the preview, so that the diff is of what the person sees.
//
// The start screen can be shown over a set: it only hides the set, which stays on the server with what was typed and not sent, and
// "Back to your files" shows it again where the person left it. The tab's history has two entries of the page, the start screen and a
// set, with nothing in the address, so that Back and Forward go between them. A recipe or an empty start that takes the set's place
// changes the State's start: every recipe has the same file names, so the page then drops all it keeps of the set by file name, place
// or ID (newSet), whichever tab made the change.

import * as add from './add.js';
import * as agent from './agent.js';
import * as api from './api.js';
import * as edits from './edits.js';
import { code, el, fill, plural, setText, soft } from './dom.js';
import * as events from './events.js';
import * as toFill from './fill.js';
import * as formView from './form.js';
import * as home from './home.js';
import { icon } from './icons.js';
import * as motion from './motion.js';
import * as objects from './objects.js';
import * as route from './route.js';
import * as save from './save.js';
import * as start from './start.js';
import * as theme from './theme.js';
import * as yamlview from './yamlview.js';

const content = document.getElementById('content');
const statusLine = document.getElementById('status');
const alertLine = document.getElementById('alert');
const headState = document.getElementById('head-state');

// view is where the page looks, and what it has asked the server for.
const view = {
  st: null, // the State drawn last
  revision: 0, // the revision of the set the last answer carried
  revisionUnknown: false, // a change was answered 204: applied, at a revision no answer has carried yet
  applied: 0, // the revision this page's own change answered 204 made, its request's plus one: the set's, unless another tab changed it
  open: '', // the ID of the object open
  key: '', // its place, "<file>#<document>": IDs are not unique
  fileOnly: false, // a file is shown with no object open: a problem of a file was chosen
  file: '', // the file in the YAML view
  shownFile: null, // the file whose text the YAML view holds
  line: 0, // the line to move to once the file is drawn
  focusLine: false, // whether moving there gives the YAML view the focus
  chosen: '', // the event chosen
  closed: false, // the person closed the report shown, so none is
  othersOpen: false, // whether the samples of the other integrations are listed
  kept: new Map(), // chosen, closed, othersOpen and listScroll of each object not open that had them, by nameOf: an object opened again
  // has them
  listScroll: null, // the scroll of the list that scrolls kept for the object open, {key, top}: set at the first draw of its State, then
  // null, so that no later draw moves a list the person scrolled
  recalled: false, // the object open has what was kept of it, and no State of it is drawn yet: one that does not list the event drops it
  waiting: false, // an event was chosen and its answer has not come
  anchor: '', // the key of the control the person acted on last: the page keeps it where it was on the screen
  folds: new Set(), // the folds of a report the person opened, each by events.foldKey: they belong to their event
  replace: null, // what is to take the set's place, not sent yet: {recipe: name} or {empty: true}, with the revision and start of the set
  // it is to replace (followReplace), and go once the person said so or no question was needed
  replaced: null, // what was sent to take the set's place, until a State says it did or an answer says it did not; unsure once its
  // request failed, which it may have been applied before
  start: null, // the start of the set drawn (State.start): what the page keeps by name is of that set
  home: false, // the person asked for the start screen over a set: the set stays as it is behind it
  back: null, // where the person was when they went to the start screen: {node, y}, the control that had the focus and the scroll
  lastFocus: null, // the control of a set's screen that had the focus last
  edited: false, // the person changed the set drawn in this page: typed, edited in the form, or added
  sticky: '', // an alert that stays over the checks the page asks for itself, until the person changes something: another tab replaced
  // the set, or a replacement was dropped since the set changed
  recheck: null, // a request answered 409 with no State (stale), {req, dropped}: nothing is sent until the State asked for is drawn, and
  // what the 409 drops then is dropped with what was typed meanwhile, over text the server no longer has
  own: { open: false, kind: '', error: '', pending: null }, // the own-event form's text is the form's
  keeping: { pending: null, sending: null, error: '' }, // a change of the kept example events: keepChange says what each holds
  saveStep: '', // 'preview' or 'save': the save's request to send once no typed text waits
  saveRevision: 0, // the revision of the set the preview shown is of: the save is of it, or of nothing
  saveNote: '', // a word for the next preview: why it was asked for again
  saved: null, // the names of the files the last save wrote, or null before one
  savedNote: false, // whether the status line is still to say what the last save wrote
  started: false, // the person chose to start with no file: an empty set has the add form, not the recipes
  add: { open: false, offer: '', values: {}, error: '', input: '', pending: null, sending: false }, // the add form: addActs says what each holds
  binding: null, // the Binding open last, whose route is drawn: {key, id}, its place and its ID
};

// moves is the motion that follows each change of the page: it remembers what each part said at the last draw.
let moves = motion.create();

// typedText is the text typed in the YAML view that the server does not have yet, and pause the timer that sends it.
const typedText = edits.create();
let pause = 0;

// heldWhy is why the server did not take each file's text that is held: {why, status}.
const heldWhy = new Map();

// saveUI is the save's control and panel.
const saveUI = save.create(headState, content, {
  preview() {
    window.clearTimeout(pause);
    saveUI.open();
    view.saveStep = 'preview';
    api.ask();
  },
  save() {
    saveUI.saving();
    view.saveStep = 'save';
    api.ask();
  },
  closed() {
    view.saveStep = '';
    view.saveNote = '';
    api.ask(); // answers drawn while the panel was open may have been dropped: draw the set as it is
  },
});

// leaving is whether the page asks before the tab is closed: while the set differs from the directory, or typed text or a form edit
// is not sent or not answered.
let leaving = false;

function warnLeaving(e) {
  e.preventDefault();
  e.returnValue = '';
}

// unsaved says whether the page holds anything the directory does not have: st, the set as the server has it, differs from it, or text
// typed or a form edit is not sent or not answered.
function unsaved(st) {
  return (st !== null && st.dirty) || typedText.waiting() || typedText.holding() || bindingForm.unsent();
}

// guardLeaving asks before the tab closes only while there is something not saved.
function guardLeaving() {
  const now = unsaved(view.st);
  if (now === leaving) {
    return;
  }
  leaving = now;
  if (now) {
    window.addEventListener('beforeunload', warnLeaving);
  } else {
    window.removeEventListener('beforeunload', warnLeaving);
  }
}

// bindingForm is the open Binding's form; its edits wait in it until build sends them, after any typed text.
const bindingForm = formView.create({
  ask: () => api.ask(),
  redraw: () => drawMain(view.st),
  alert: (text) => showAlert(text),
  showLine(line, focus) {
    view.line = line;
    view.focusLine = focus;
  },
  local: (file) => typedText.local(file),
  edited() {
    changed();
    guardLeaving();
  },
  // open opens the first object of the set whose ID is id: a rule's connection, to add a field there, and the Binding again.
  open(id) {
    const o = view.st.objects.find((x) => x.id === id);
    if (o !== undefined) {
      openObject(o, o.line, false);
    }
  },
});

// brandUI is the header's title, a button that shows the start screen while a set is shown; question is the question asked before a
// set's files are replaced.
const brandUI = home.brand(() => goHome());
const question = home.question();

let skeleton = null; // the screen of a set, made once and kept while the start screen hides it: {nodes, addPlace, ...}
let none = null; // the screen of a set with no file, while it is shown
const agentCheck = agent.create(); // placed after the summary, and drawn with it
let yaml = null;
let eventsPane = null;
let screen = ''; // 'start', 'empty' or 'main'

// keyOf is the place of object o in the set, "<file>#<document>": unlike its ID, it is unique.
function keyOf(o) {
  return o.file + '#' + o.document;
}

// nameOf is the name under which the page keeps the event chosen on an object while another is open: its place, key, and its ID, id,
// together. A rename changes the ID, and a document added or removed above it the place: either loses what was kept, rather than give
// it to another object that has that ID or that place now. forgetGone drops it then, and when another object has the ID too.
function nameOf(key, id) {
  return key + ' ' + id;
}

// leave keeps the event chosen on the object open, its report closed or not, the other examples open or not, and the scroll of the
// list that scrolls (the other examples' box, else the one list), for when it is opened again. The events pane draws a list only for
// the object open: one in the page is its. A scroll kept and not set yet, its State not drawn, is kept again.
function leave() {
  if (view.open === '' || view.fileOnly) {
    return;
  }
  const name = nameOf(view.key, view.open);
  const box = byKey('other-events') || byKey('events');
  const scroll = view.listScroll !== null ? view.listScroll
    : box !== null && box.scrollTop > 0 ? { key: box.dataset.key, top: box.scrollTop } : null;
  if (view.chosen === '' && !view.closed && !view.othersOpen && scroll === null) {
    view.kept.delete(name);
    return;
  }
  view.kept.set(name, { chosen: view.chosen, closed: view.closed, othersOpen: view.othersOpen, listScroll: scroll });
}

// arrive gives o, the object that opens now, what was kept of it, else what a first visit has: no event chosen, the others closed.
function arrive(o) {
  const name = nameOf(keyOf(o), o.id);
  const kept = view.kept.get(name);
  view.kept.delete(name);
  view.chosen = kept === undefined ? '' : kept.chosen;
  view.closed = kept === undefined ? false : kept.closed;
  view.othersOpen = kept === undefined ? false : kept.othersOpen;
  view.listScroll = kept === undefined ? null : kept.listScroll;
  view.recalled = kept !== undefined && kept.chosen !== '';
}

// forgetGone drops what is kept of each object that st does not have under its name, or whose ID another object of st has too: it
// was renamed or moved, and another object may take that name later.
function forgetGone(st) {
  if (view.kept.size === 0) {
    return;
  }
  const ids = new Map();
  for (const o of st.objects) {
    ids.set(o.id, (ids.get(o.id) || 0) + 1);
  }
  const names = new Set(st.objects.filter((o) => ids.get(o.id) === 1).map((o) => nameOf(keyOf(o), o.id)));
  for (const name of view.kept.keys()) {
    if (!names.has(name)) {
      view.kept.delete(name);
    }
  }
}

function showAlert(text) {
  alertLine.hidden = false;
  setText(alertLine, text);
}

function hideAlert() {
  alertLine.hidden = true;
  setText(alertLine, '');
}

// stick shows text in the alert line, where it stays over the checks the page asks for itself until the person changes something.
function stick(text) {
  view.sticky = text;
  showAlert(text);
}

// changed notes that the person changed something: the set is edited in this page, and a sticky alert has been there long enough.
function changed() {
  view.edited = true;
  view.sticky = '';
}

const NOT_REPLACED = 'The set was not replaced: it changed since you were asked.';

// notReplaced drops the replacement waiting, asked for or still in its question, and says so.
function notReplaced() {
  view.replace = null;
  question.dismiss();
  stick(NOT_REPLACED);
}

// ownChange says whether req is a change of this page's that goes before a replacement: text typed, a form edit or an add.
function ownChange(req) {
  return req !== undefined && req.kind === 'state' && req.method === 'POST' && req.replace === undefined;
}

// followReplace keeps the replacement waiting on the set it was asked for, by st, an answer to req: applied says req was applied (200)
// rather than refused as of an old revision (409). This page's own change to that revision moves it on to the revision it made; any
// other revision or start, another tab's change or replacement, drops it, and nothing is replaced. It returns whether it dropped one.
function followReplace(st, req, applied) {
  const r = view.replace;
  if (r === null || (st.start === r.start && st.revision === r.revision)) {
    return false;
  }
  if (applied && ownChange(req) && st.start === r.start && req.body.revision === r.revision && st.revision === r.revision + 1) {
    r.revision = st.revision;
    return false;
  }
  notReplaced();
  return true;
}

// build is the request to send now: the person's own event, an add, the text typed, a form edit, a change of the kept example events,
// what is to take the set's place, the save's preview or the save, or else a fresh check of what is open. Text typed and form edits
// go before a replacement, as they would before anything else: they are of the set the replacement takes the place of, which the
// person chose to leave.
function build() {
  if (view.own.pending !== null) {
    const body = view.own.pending;
    view.own.pending = null;
    return { kind: 'event', method: 'POST', path: '/api/event', body };
  }
  if (view.recheck !== null) {
    return stateRequest(); // a 409 came with no State: no change goes until the State asked for is drawn, and the 409 told there
  }
  if (view.revisionUnknown) {
    // A change was applied at a revision the page has not learnt (a 204): a change sent now would meet a 409, so a check goes
    // first, and what waits goes in the request after it, at the revision its answer gives.
    if (changesWait()) {
      api.ask();
    }
    return stateRequest();
  }
  if (view.add.pending !== null) {
    if (typedText.waiting()) {
      api.ask(); // the text typed goes first, as it does before a save, and the add in the request after it
    } else {
      const change = { add: view.add.pending };
      view.add.pending = null;
      view.add.sending = true;
      if (view.saveStep !== '' || replaceWaits()) {
        api.ask(); // the save's preview, or a replacement, asked for while the add waited, goes in the request after it
      }
      return { kind: 'state', method: 'POST', path: '/api/change', add: true, body: { revision: view.revision, open: view.open, event: '', change } };
    }
  }
  const next = typedText.take();
  if (next !== null) {
    if (typedText.waiting() || view.saveStep !== '' || replaceWaits()) {
      api.ask(); // another file's text, the save or a replacement waits: it goes in the request after this one
    }
    if (!typedText.waiting()) {
      window.clearTimeout(pause);
    }
    bindingForm.layoutSent(next.file, view.revision);
    return {
      kind: 'state', method: 'POST', path: '/api/change', typed: next,
      body: { revision: view.revision, open: view.open, event: view.chosen, change: { replaceFile: { name: next.file, text: next.wire } } },
    };
  }
  // The form's edits go after the text typed and before the save, in its pause or not, so that the preview and the save are of
  // every edit the person made. Edits the form holds back until a State is drawn (still waiting after take) hold the save back
  // too: the GET below brings that State, and the form asks again once it is drawn.
  const formEdit = bindingForm.take(view.revision);
  if (formEdit !== null) {
    if (view.saveStep !== '' || replaceWaits()) {
      api.ask(); // the save or a replacement waits: it goes in the request after this one
    }
    return {
      kind: 'state', method: 'POST', path: '/api/change', form: formEdit,
      body: { revision: view.revision, open: view.open, event: view.chosen, change: { edit: formEdit.body } },
    };
  }
  // A change of the kept example events goes after the edits, so that what it keeps, or keeps again, runs against every edit made.
  if (view.keeping.pending !== null && !bindingForm.waiting()) {
    const k = view.keeping.pending;
    view.keeping.pending = null;
    view.keeping.sending = k;
    if (view.saveStep !== '' || replaceWaits()) {
      api.ask(); // the save or a replacement waits: it goes in the request after this one
    }
    return {
      kind: 'state', method: 'POST', path: '/api/change', kept: k,
      body: { revision: view.revision, open: view.open, event: view.chosen, change: k.change },
    };
  }
  if (replaceWaits() && !bindingForm.waiting()) {
    const r = view.replace;
    view.replace = null;
    if (view.revision !== r.revision || view.start !== r.start) {
      notReplaced(); // followReplace drops it at the answer that moves the set on: this is only the last guard
      return stateRequest();
    }
    view.replaced = { recipe: r.recipe, empty: r.empty, unsure: false };
    if (view.saveStep !== '') {
      api.ask(); // the save waits: it goes in the request after this one, and finds the set replaced
    }
    return {
      kind: 'state', method: 'POST', path: '/api/change', replace: view.replaced,
      body: { revision: r.revision, open: '', event: '', change: r.empty ? { emptySet: true } : { useRecipe: r.recipe } },
    };
  }
  if (view.saveStep !== '' && !bindingForm.waiting()) {
    const step = view.saveStep;
    view.saveStep = '';
    return step === 'preview'
      ? { kind: 'preview', method: 'POST', path: '/api/save/preview', body: { revision: view.revision } }
      : { kind: 'save', method: 'POST', path: '/api/save', body: { revision: view.saveRevision } };
  }
  return stateRequest();
}

// stateRequest is a fresh check of what is open.
function stateRequest() {
  const query = new URLSearchParams({ open: view.open, event: view.chosen });
  return { kind: 'state', method: 'GET', path: '/api/state?' + query.toString() };
}

// changesWait says whether a change or a save waits to be sent.
function changesWait() {
  return view.add.pending !== null || view.keeping.pending !== null || replaceWaits() || typedText.waiting() || bindingForm.waiting() ||
    view.saveStep !== '';
}

// replaceWaits says whether a replacement waits to be sent: the person said so, or none was asked.
function replaceWaits() {
  return view.replace !== null && view.replace.go;
}

// typed is called on each change of the YAML view's text: the change is sent once the person has paused for the State's pause.
function typed(text) {
  changed();
  typedText.typed(view.file, text);
  guardLeaving();
  window.clearTimeout(pause);
  pause = window.setTimeout(api.ask, view.st.pauseMs);
}

// openObject opens o, and draws its file at once from the State in hand; the server's answer follows.
function openObject(o, line, focus) {
  leave();
  view.open = o.id;
  view.key = keyOf(o);
  view.fileOnly = false;
  view.file = o.file;
  arrive(o);
  view.folds = new Set();
  view.line = line;
  view.focusLine = focus;
  drawMain(view.st);
  api.ask();
}

// showProblem opens the object of problem p at its line, or its file when it is of no object.
function showProblem(p) {
  const o = view.st.objects.find((x) => x.id === p.object && x.file === p.file);
  if (o !== undefined) {
    bindingForm.goTo(p, o);
    openObject(o, p.line, true);
    return;
  }
  leave();
  view.open = '';
  view.key = '';
  view.fileOnly = true;
  view.file = p.file;
  view.line = p.line;
  view.focusLine = true;
  drawMain(view.st);
  api.ask();
}

// byKey is the control of the page with data-key key, or null.
function byKey(key) {
  for (const node of document.querySelectorAll('[data-key]')) {
    if (node.dataset.key === key) {
      return node;
    }
  }
  return null;
}

// keepFocus runs draw, and gives the focus back to the control that had it, found again by its key, with its selection. The control
// that had the focus, or with none the one the person acted on last, stays where it was on the screen: a report opened or closed above it
// scrolls the page by as much, so that what the person looks at does not move. A box that scrolls (a pre with a key: the event, the
// first turn; a list of events with a key) keeps its scroll, found again by its key, whether or not it had the focus.
function keepFocus(draw) {
  const scrolled = [...document.querySelectorAll('pre[data-key], .event-list[data-key]')]
    .filter((n) => n.scrollTop > 0 || n.scrollLeft > 0)
    .map((n) => [n.dataset.key, n.scrollTop, n.scrollLeft]);
  const had = document.activeElement;
  const key = had && had.dataset ? had.dataset.key : undefined;
  const selection = had && typeof had.selectionStart === 'number' ? [had.selectionStart, had.selectionEnd] : null;
  // A pointer press leaves the focus on the body in some browsers: then the control acted on last is the anchor.
  const anchorKey = key !== undefined ? key : had === null || had === document.body ? view.anchor : '';
  const anchor = anchorKey === '' ? null : byKey(anchorKey);
  const top = anchor === null ? null : anchor.getBoundingClientRect().top;
  draw();
  for (const [k, top, left] of scrolled) {
    const again = byKey(k);
    if (again !== null) {
      again.scrollTop = top;
      again.scrollLeft = left;
    }
  }
  const node = key === undefined || document.activeElement === had ? null : byKey(key);
  if (node !== null) {
    node.focus({ preventScroll: true });
    if (selection !== null && typeof node.setSelectionRange === 'function') {
      node.setSelectionRange(selection[0], selection[1]);
    }
  }
  const now = top === null ? null : byKey(anchorKey);
  if (now !== null) {
    const moved = now.getBoundingClientRect().top - top;
    if (moved !== 0) {
      window.scrollBy(0, moved);
    }
  }
}

// headline says what a State came to, for the header and the status line.
function headline(st) {
  const c = st.counts;
  if (st.blocked) {
    return { tone: 'bad', icon: 'alert-circle-outline', text: 'No result: ' + plural(c.problems, 'problem stops', 'problems stop') + ' the files loading' };
  }
  const parts = [];
  if (c.problems > 0) {
    parts.push(plural(c.problems, 'problem', 'problems'));
  }
  if (c.eventsMissed > 0) {
    parts.push(c.eventsMissed + ' of ' + plural(c.eventsExpected, 'example event', 'example events') + ' not as expected');
  }
  if (parts.length > 0) {
    return { tone: 'bad', icon: 'alert-circle-outline', text: parts.join(', ') }; // a problem or a miss outranks a warning
  }
  // A placeholder is a value of the person's own left to fill: a set whose only warnings are placeholders works, and is not theirs
  // yet, so the header says both in a neutral tone, neither the warning colour nor green.
  const toFillText = plural(c.placeholders, 'value', 'values') + ' to fill';
  const others = c.warnings - c.placeholders;
  if (others === 0 && c.placeholders > 0) {
    return { tone: 'fill', icon: 'pencil-outline', text: (c.eventsExpected > 0 ? 'Works with its example events · ' : '') + toFillText };
  }
  // Another warning is what the broker accepts and is not finished: the header names them first, in the warning colour, never in
  // green, and the values left to fill, when there are any, in the place of "no problem".
  const said = others > 0
    ? { tone: 'warn', icon: 'alert-outline', text: plural(others, 'warning', 'warnings') + ', ' + (c.placeholders > 0 ? toFillText : 'no problem') }
    : { tone: 'ok', icon: 'check-circle-outline', text: 'No problem' };
  if (c.eventsExpected > 0) {
    said.text += ', ' + plural(c.eventsExpected, 'example event', 'example events') + ' as expected';
  }
  return said;
}

function drawHeader(st) {
  saveUI.show(st);
  if (st.empty) {
    fill(headState);
    return;
  }
  const h = headline(st);
  let mark = null;
  if (st.dirty && !st.onDisk) {
    mark = el('span', { className: 'tag', title: 'No file of the set was read from the directory or saved to it: nothing is written to it until you save.' },
      icon('pencil-outline', 14), 'Not saved yet');
  } else if (st.dirty) {
    mark = el('span', { className: 'tag', title: 'The files differ from the directory as it was read or last saved: nothing is written to it until you save.' },
      icon('pencil-outline', 14), 'Changed, not saved');
  } else if (view.saved !== null) {
    mark = savedMark(view.saved);
  }
  // The mark of the last save is the same element across draws: one that had the focus gets it back once it is in the header again.
  const had = document.activeElement;
  fill(headState, motion.marked(objects.pill(h), 'arrive', 'headline', h.text),
    mark === null ? null : motion.marked(mark, 'arrive', 'mark', mark.textContent));
  if (had !== null && had !== document.activeElement && had.isConnected) {
    had.focus({ preventScroll: true });
  }
  moves.play(headState);
}

// savedShown is the mark of the last save, made once so that it stays open or closed as the person left it across draws: it says
// how many files the save wrote, and opens on their names.
const savedShown = {
  summary: el('summary', { className: 'tag', attrs: { 'data-key': 'saved' } }),
  names: el('p', { className: 'saved-names' }),
};
savedShown.element = el('details', { className: 'saved' }, savedShown.summary, savedShown.names);

// savedMark is the header's mark for a save that wrote written, the names of its files.
function savedMark(written) {
  if (written.length === 0) {
    return el('span', { className: 'tag', title: 'The files are as the last save wrote them.' }, icon('check-circle-outline', 14), 'Saved: no file needed writing');
  }
  fill(savedShown.summary, icon('check-circle-outline', 14), 'Saved ' + plural(written.length, 'file', 'files'));
  setText(savedShown.names, save.names(written) + '.');
  return savedShown.element;
}

// savedText says what the last save wrote, once, before the status line's word on the check.
function savedText() {
  if (!view.savedNote) {
    return '';
  }
  view.savedNote = false;
  return view.saved.length === 0 ? 'Saved: no file needed writing. ' : 'Saved ' + save.names(view.saved) + '. ';
}

// enter notes the screen drawn, and gives the content the focus when it is another, so that the keyboard starts at its top. Leaving
// the start screen, which was scrolled to the recipe chosen, the page goes to its top and the new screen's heading has the focus; going
// back to the files it left, the control that had the focus there has it again, at the scroll it was at. A screen of a set, shown while
// the history is at the start screen's entry, adds the set's entry after it.
function enter(name) {
  const was = screen;
  screen = name;
  if (name !== 'start' && historyAt() === 'start') {
    window.history.pushState({ kourier: 'set' }, '');
  }
  if (was === 'start' && name !== 'start') {
    const back = view.back;
    view.back = null;
    if (back !== null && back.node !== null && back.node.isConnected) {
      back.node.focus({ preventScroll: true });
      window.scrollTo(0, back.y);
      return;
    }
    window.scrollTo(0, 0);
    const heading = content.querySelector('h1');
    (heading === null ? content : heading).focus({ preventScroll: true });
  } else if (was !== '' && was !== name) {
    content.focus({ preventScroll: true });
  }
}

// draw draws st.
function draw(st) {
  const was = view.st === null ? [] : view.st.objects;
  view.st = st;
  forgetGone(st);
  for (const f of st.files) {
    typedText.server(f.name, f.text);
  }
  drawHeader(st);
  guardLeaving();
  setText(statusLine, emptyStatus(st) || savedText() + 'Checked: ' + headline(st).text + '.');
  const onStart = view.home || (st.empty && !view.started);
  brandUI.show(!onStart);
  if (onStart) {
    none = null;
    keepFocus(() => fill(content, start.render(st, startActs, st.empty ? null : { summary: filesSummary(st), go: backToFiles })));
    enter('start');
    return;
  }
  if (!view.fileOnly && st.open === null && st.objects.length > 0) {
    reopen(st, was);
  } else if (st.open !== null && st.open.object === view.open) {
    // The object open may have moved (a document added above it): follow it by its ID, in its file first.
    const here = st.objects.find((x) => keyOf(x) === view.key);
    if (here === undefined || here.id !== view.open) {
      const o = st.objects.find((x) => x.id === view.open && x.file === view.file) || st.objects.find((x) => x.id === view.open);
      view.key = o === undefined ? view.key : keyOf(o);
    }
    // An event kept for the object that it no longer lists, such as a sample of another platform once its connection's platform
    // changed, is dropped: the object is as on a first visit.
    if (view.recalled && !st.open.events.some((e) => e.name === view.chosen)) {
      view.chosen = '';
      view.closed = false;
      view.othersOpen = false;
    }
    view.recalled = false;
    // An event of one's own that was kept is listed once, as the kept event (State.keptEvent): that one is chosen in its place, and
    // asked for, so that its input comes with it. When the State no longer names it (another change came first), none is chosen, as
    // on a first visit.
    if (view.chosen === 'own' && !st.open.events.some((e) => e.name === 'own')) {
      const kept = st.keptEvent !== '' && st.open.events.some((e) => e.name === st.keptEvent);
      view.chosen = kept ? st.keptEvent : '';
      view.closed = false;
      if (kept) {
        view.waiting = true;
        api.ask();
      }
    }
    // With none chosen the events pane shows the first event that ran: for a Binding, that event becomes the one chosen, and is asked
    // for, so that the server marks its form for the event whose report the pane shows. Another kind has no form: it is not asked.
    const isBinding = st.objects.some((x) => keyOf(x) === view.key && x.kind === 'Binding');
    const shown = isBinding && view.chosen === '' && !view.closed && !view.fileOnly ? events.shownEvent(st.open, '') : null;
    if (shown !== null) {
      view.chosen = shown.name;
      view.waiting = true;
      api.ask();
    }
  }
  drawMain(st);
  enter(st.empty ? 'empty' : 'main');
}

// emptyStatus is what the status line says of an empty set, and '' for one that is not empty.
function emptyStatus(st) {
  if (!st.empty) {
    return '';
  }
  return view.started ? 'The set has no file: add an object.' : 'The set has no file: start from a recipe.';
}

// historyAt is the page's entry the tab's history is at: 'start', 'set', or undefined for none of the page's.
function historyAt() {
  const s = window.history.state;
  return s !== null && typeof s === 'object' && (s.kourier === 'start' || s.kourier === 'set') ? s.kourier : undefined;
}

// goHome shows the start screen over the set or the screen of an empty set: through the history's Back when it is at the set's entry,
// so that Forward comes back, else at once. Nothing of the set changes.
function goHome() {
  if (screen === 'start') {
    return;
  }
  if (saveUI.isOpen()) {
    saveUI.close();
  }
  view.back = { node: view.lastFocus, y: window.scrollY };
  if (historyAt() === 'set') {
    window.history.back(); // popstate shows it
    return;
  }
  showHome();
}

// showHome draws the start screen over what is shown, at its top, with the focus on its first control: Back to your files over a set,
// the first recipe over an empty one.
function showHome() {
  view.home = true;
  draw(view.st);
  window.scrollTo(0, 0);
  const first = content.querySelector(view.st.empty ? '[data-key^="recipe:"]' : '[data-key="back-to-files"]');
  if (first !== null) {
    first.focus();
  }
}

// backToFiles leaves the start screen for the set it was shown over, where the person was.
function backToFiles() {
  if (!view.home) {
    return;
  }
  question.dismiss();
  view.home = false;
  draw(view.st);
}

// startEmpty leaves the start screen for the screen of a set with no file, where the add form is open and has the focus: at once for an
// empty set, whose emptiness the server says and this only shows; a set with files is replaced first (replaceWith).
function startEmpty() {
  if (!view.st.empty) {
    replaceWith({ empty: true });
    return;
  }
  question.dismiss();
  view.home = false;
  view.started = true;
  view.fileOnly = true; // no object is open: files that come another way than an add (another tab's, in a 409) show with none open
  view.add.open = true;
  draw(view.st);
  adder.focusForm('');
}

// startActs are what the start screen does: choose a recipe, or start with no file.
const startActs = {
  choose: (name) => replaceWith({ recipe: name }),
  startEmpty,
};

// nothingToLose says whether a replacement of st loses nothing: it has no file, or it is a recipe as it was chosen (State.recipe, which
// another tab's edit changes) that nobody edited in this page, where an edit may be on its way to the server, and nothing is typed in
// an add row of the form or in the add form.
function nothingToLose(st) {
  return st.empty || (st.recipe !== '' && !view.edited && !bindingForm.drafted() && !addTyped());
}

// addTyped says whether the add form is open with a value the person gave one of its fields.
function addTyped() {
  return view.add.open && Object.values(view.add.values).some((given) => Object.values(given).some((v) => v !== ''));
}

// replaceWith sends r, a recipe ({recipe: name}) or an empty start ({empty: true}), to take the set's place: at once when that loses
// nothing, else once the person says so in the question. One replacement goes at a time.
function replaceWith(r) {
  if (view.replace !== null || view.replaced !== null) {
    return;
  }
  view.sticky = '';
  // The replacement is of the set as the page has it now, at its revision and start: an answer of another set or revision drops it,
  // the person asked or not, and only this page's own changes sent before it move it on (followReplace).
  // While a change of this page's answered 204 waits for its check, the set is at the revision that change made.
  const revision = view.revisionUnknown ? view.applied : view.revision;
  const pending = { recipe: r.recipe, empty: r.empty === true, revision, start: view.start, go: false };
  view.replace = pending;
  const send = () => {
    pending.go = true;
    api.ask();
  };
  if (nothingToLose(view.st)) {
    send();
    return;
  }
  const opener = document.activeElement && document.activeElement.dataset ? document.activeElement.dataset.key : undefined;
  question.ask(r.empty ? '' : r.recipe, view.st.files.length, (yes) => {
    if (view.replace !== pending) {
      return; // dropped while the question was open: the set changed under it
    }
    if (yes) {
      send();
      return;
    }
    view.replace = null;
    const node = opener === undefined ? null : byKey(opener); // the screen may have been drawn again meanwhile
    if (node !== null) {
      node.focus();
    }
  });
}

// filesSummary says what the files of st are, in a few words: how many, and whether they are saved: a set no file of which is in the
// directory yet is not saved yet, as the header says.
function filesSummary(st) {
  const unsavedText = st.onDisk ? 'changed, not saved' : 'not saved yet';
  return plural(st.files.length, 'file', 'files') + ', ' + (unsaved(st) ? unsavedText : view.saved !== null ? 'saved' : 'as in the directory');
}

// newSet notes the start of the set st is of (State.start). When it is not the one drawn, a recipe or an empty start took the set's
// place, here or in another tab, and every recipe has the same file names: everything the page keeps of the set before by file name,
// place or ID is dropped, so that none of it is drawn over, or sent to, the new one. It returns false when st is of the set drawn,
// else 'mine' when this page asked for the replacement and 'other' when another tab did.
function newSet(st) {
  if (view.start === st.start) {
    if (view.replaced !== null && view.replaced.unsure) {
      view.replaced = null; // the replacement whose request failed was not applied
    }
    return false;
  }
  const first = view.start === null;
  view.start = st.start;
  if (first) {
    return false;
  }
  const mine = view.replaced;
  const dropped = view.sticky === NOT_REPLACED; // a replacement of this page's, dropped by the answer that brought st
  view.replaced = null;
  window.clearTimeout(pause);
  typedText.forget();
  heldWhy.clear();
  bindingForm.reset();
  agentCheck.reset();
  moves = motion.create();
  question.dismiss();
  events.dismissReplace();
  if (saveUI.isOpen()) {
    saveUI.close();
  }
  savedShown.element.open = false;
  Object.assign(view, {
    open: '', key: '', fileOnly: false, file: '', shownFile: null, line: 0, focusLine: false, chosen: '', closed: false, othersOpen: false,
    kept: new Map(), listScroll: null, recalled: false,
    waiting: false, anchor: '', folds: new Set(), saveStep: '', saveRevision: 0, saveNote: '', saved: null, savedNote: false, binding: null,
    add: { open: false, offer: '', values: {}, error: '', input: '', pending: null, sending: false }, back: null, lastFocus: null,
    edited: false, sticky: '', replace: null, recheck: null, keeping: { pending: null, sending: null, error: '' },
  });
  if (yaml !== null) {
    const fresh = yamlview.create(typed); // a new text area: the old one's undo would bring back the old set's text
    yaml.element.replaceWith(fresh.element);
    yaml = fresh;
  }
  hideAlert();
  if (mine === null) {
    stick((dropped ? NOT_REPLACED + ' ' : '') +
      'The set was replaced in another tab, by a recipe or an empty start. This page shows it now, and keeps nothing of the files before.');
    return 'other';
  }
  view.home = false;
  view.started = mine.empty === true;
  if (view.started) {
    view.fileOnly = true;
    view.add.open = true;
  }
  return 'mine';
}

// drawNewSet draws st, the first State of a set that took the place of the one drawn (newSet says which way, kind). After an empty
// start chosen here, the add form is open and its first control has the focus, as after Start empty on an empty set.
function drawNewSet(st, kind) {
  draw(st);
  if (kind === 'mine' && screen === 'empty') {
    adder.focusForm('');
  }
}

// reopen opens an object when the one the page asked for is not in st: at first, the first Binding of the set; after its name was
// changed, the object now at its place; when its document is gone, the first object of its file. A file left with no object stays
// in view, with none open, so that the text being typed does not leave it. was are the objects of the State drawn before st: the
// object at the place of the one open is that one renamed only when its ID is new, else it is another, which comes with what is kept
// of it (arrive), not with the event chosen on the one gone.
function reopen(st, was) {
  let o;
  if (view.key === '') {
    o = st.objects.find((x) => x.kind === 'Binding') || st.objects[0];
    view.line = o.line;
  } else {
    o = st.objects.find((x) => keyOf(x) === view.key) || st.objects.find((x) => x.file === view.file);
  }
  if (o === undefined) {
    view.open = '';
    view.key = '';
    view.fileOnly = true;
    return;
  }
  if (o.id === view.open && keyOf(o) === view.key) {
    return; // asked for already: its answer is on its way, or the server has no object of this ID to open
  }
  const renamed = keyOf(o) === view.key && !was.some((x) => x.id === o.id);
  view.open = o.id;
  view.key = keyOf(o);
  view.file = o.file;
  if (!renamed) {
    arrive(o);
  }
  api.ask();
}

// drawMain draws the main screen: the objects row, the problems, the editor and the events pane; for a set with no file, the screen
// of an empty set, which has only the add form to draw again.
function drawMain(st) {
  if (st.empty) {
    if (none === null) {
      skeleton = null;
      yaml = null;
      none = start.empty(goHome, adder.toggle, adder.form);
      fill(content, none);
    }
    adder.update(st, view.add);
    return;
  }
  none = null;
  if (skeleton !== null && !skeleton.nodes[0].isConnected) {
    fill(content, skeleton.nodes); // back from the start screen: the screen of the set as it was left, its text area and all
    skeleton.addPlace.append(adder.form); // which the screen of an empty set may have held since
  }
  if (skeleton === null) {
    yaml = yamlview.create(typed);
    eventsPane = events.create(eventActs);
    skeleton = {
      objects: el('div', {}),
      head: el('div', { className: 'editor-head' }),
      viewSwitch: el('div', { className: 'head-switch' }),
      summary: el('div', {}),
      problems: el('div', {}),
      events: el('div', { className: 'events-wrap' }, eventsPane.element),
    };
    skeleton.addPlace = el('div', { className: 'add-place' }, adder.form);
    skeleton.nodes = [el('div', { className: 'objects-wrap' }, skeleton.objects), skeleton.addPlace, el('div', { className: 'work' },
      el('main', { className: 'editor', attrs: { 'aria-labelledby': 'editor-title' } },
        skeleton.head, skeleton.problems, skeleton.summary, yaml.element),
      skeleton.events)];
    fill(content, skeleton.nodes);
    skeleton.summary.after(agentCheck.element);
  }
  if (!st.files.some((f) => f.name === view.file)) {
    view.file = st.files.length > 0 ? st.files[0].name : '';
  }
  const file = st.files.find((f) => f.name === view.file);
  const o = st.objects.find((x) => keyOf(x) === view.key);
  const open = st.open !== null && st.open.object === view.open && !view.fileOnly ? st.open : null;
  let formShown = false; // the form is shown in the YAML view's place
  // A backend has no events to try: the events pane gives the editor its width.
  skeleton.events.hidden = o !== undefined && !view.fileOnly && o.kind === 'AgentBackend';
  const on = routeOf(st, o);
  const known = on !== null && open !== null && keyOf(on.binding) === view.key;
  keepFocus(() => {
    fill(skeleton.objects, route.render(st, {
      route: on,
      event: known && !view.closed ? events.shownEvent(open, view.chosen) : null,
      known,
      why: on === null ? route.whyNone(st, view.fileOnly ? undefined : o, open) : '',
      openKey: view.fileOnly ? '' : view.key,
      choose: (x) => openObject(x, x.line, false),
      beside: (x) => add.besideOf(st, x, addActs),
      add: adder.toggle,
    }));
    adder.update(st, view.add);
    const where = o !== undefined && !view.fileOnly ? [o.namespace, o.platform].filter((x) => x !== '') : [];
    fill(skeleton.head, el('div', { className: 'editor-name' },
      el('h1', { id: 'editor-title', tabIndex: -1, attrs: { 'data-key': 'editor-title' }, text: editorTitle(o) }),
      view.file === '' ? null : el('span', { className: 'file-name' }, icon('code-braces', 18), code(view.file)),
      // The namespace, the platform and the file's changed mark have a line of their own, as tall with the mark as without: the
      // first edit moves nothing under the heading.
      view.file === '' ? null : el('p', { className: 'editor-line' },
        where.length === 0 ? null : el('span', { className: 'editor-where' }, soft(where.join(' · '))),
        file && file.changed ? el('span', { className: 'tag', text: 'changed' }) : null)),
    skeleton.viewSwitch);
    const scrolled = ['problems', 'fills'].map((k) => [k, byKey(k) === null ? 0 : byKey(k).scrollTop]);
    fill(skeleton.problems, problemList(st));
    for (const [k, top] of scrolled) {
      const again = byKey(k);
      if (again !== null) {
        again.scrollTop = top; // set once the box is in the page, where its height is known
      }
    }
    fill(skeleton.summary, open !== null ? objects.summary(open) : null);
    agentCheck.draw(st, open);
    formShown = bindingForm.draw(st, open, o, {
      fileOnly: view.fileOnly, chosen: markedEvent(open), summary: skeleton.summary, viewSwitch: skeleton.viewSwitch,
    });
    eventsPane.draw(st, open, {
      fileOnly: view.fileOnly, chosen: view.chosen, closed: view.closed, othersOpen: view.othersOpen, waiting: view.waiting,
      folds: view.folds, own: view.own, kept: { sending: view.keeping.sending || view.keeping.pending, error: view.keeping.error },
    });
  });
  if (open !== null && view.listScroll !== null) {
    // The first draw of the State of an object opened again: its list where the person left it. A box's scroll moves nothing else.
    const box = byKey(view.listScroll.key);
    if (box !== null) {
      box.scrollTop = view.listScroll.top;
    }
    view.listScroll = null;
  }
  drawYAML(st, file, formShown);
  moves.play(content);
}

// routeOf is the route to draw, its objects in st: that of the Binding open last, as st gives it, so that the route stays on that
// Binding while a connection, a backend or a file is open, and is drawn as soon as a Binding opens; null when st gives it none (as
// while the files do not load), and when that Binding is gone. o is the object open, or undefined. The Binding is found again by its
// place and its ID, else by its ID (its document moved), else not: another Binding in its place is not it. A Binding renamed while it
// is open keeps its route, since the page notes the open Binding at each draw.
function routeOf(st, o) {
  if (o !== undefined && !view.fileOnly && o.kind === 'Binding') {
    view.binding = { key: keyOf(o), id: o.id };
  }
  const was = view.binding;
  if (was === null) {
    return null;
  }
  const bindings = st.objects.filter((x) => x.kind === 'Binding');
  const binding = bindings.find((x) => keyOf(x) === was.key && x.id === was.id) || bindings.find((x) => x.id === was.id);
  if (binding === undefined) {
    return null;
  }
  view.binding = { key: keyOf(binding), id: binding.id };
  if (binding.route === null) {
    return null;
  }
  const connection = st.objects.find((x) => x.id === binding.route.connection);
  const backend = st.objects.find((x) => x.id === binding.route.backend);
  return connection === undefined || backend === undefined ? null : { connection, binding, backend };
}

// markedEvent is the event whose values and marks the form of open shows: the one whose report the events pane shows, when it is
// the one chosen and the State drawn was asked for it, so that the server marked the form for it; '' for none.
function markedEvent(open) {
  const shown = open === null || view.closed || view.waiting ? null : events.shownEvent(open, view.chosen);
  return shown !== null && shown.name === view.chosen ? view.chosen : '';
}

// editorTitle is the editor's heading: the open object, else the file shown, else that there is none.
function editorTitle(o) {
  if (o !== undefined && !view.fileOnly) {
    return objects.title(o);
  }
  return view.file === '' ? 'No file yet' : 'File ' + view.file;
}

// drawYAML draws file in the YAML view, and alone decides whether the view shows: not for a set with no file, which has no text to
// edit, nor while the form is shown in its place (formShown).
function drawYAML(st, file, formShown) {
  yaml.element.hidden = file === undefined || formShown;
  if (file === undefined) {
    return;
  }
  yaml.label('YAML of ' + file.name);
  const local = typedText.local(file.name); // typed and not sent, or not taken by the server
  if (view.shownFile !== file.name) {
    yaml.setText(local !== null ? local : file.text, false);
    view.shownFile = file.name;
  } else if (local === null) {
    yaml.setText(file.text, true);
  }
  yaml.setReadOnly(bindingForm.busy(file.name)
    ? 'The form\'s change to ' + file.name + ' is not answered by the server yet: this view takes typing once it is.'
    : '');
  const here = st.warnings.filter((w) => w.file === file.name);
  yaml.setMarks(st.problems.filter((p) => p.file === file.name), here.filter((w) => !toFill.isPlaceholder(w)),
    here.filter(toFill.isPlaceholder).map((w) => ({ line: w.line, message: 'To fill: ' + toFill.whatItIs(w.path, platformOf(st, w)) })));
  if (view.line > 0) {
    yaml.moveTo(view.line, view.focusLine);
    view.line = 0;
  }
}

// platformOf is the platform of the object of the problem or warning p of st: a Binding's connection's, or a ChatConnection's; '' when
// it is not known.
function platformOf(st, p) {
  const o = p.object === '' ? undefined : st.objects.find((x) => x.id === p.object && x.file === p.file && x.document === p.document);
  return o === undefined ? '' : o.platform;
}

// shownValueLength is the most characters of a value left to fill that the list shows, as agent-kourier try's text cuts a value: its
// first line, and a longer one cut with an ellipsis that counts among them, so that a long prompt left with its placeholder does not
// fill the list. The server's value is whole.
const shownValueLength = 80;

// shownValue is the value v as the list of values to fill shows it: its first line, cut to shownValueLength, with an ellipsis when
// anything of v is left out.
function shownValue(v) {
  const line = [...v.split('\n')[0]];
  if (line.length > shownValueLength || (line.length === shownValueLength && line.length < [...v].length)) {
    return line.slice(0, shownValueLength - 1).join('') + '…';
  }
  return line.join('') + (line.length < [...v].length ? '…' : '');
}

// problemList is the problems of st and then its warnings, in a box of its own that scrolls, and after them the values left to fill
// (the warnings that are placeholders), under "To fill before you deploy", in a box of their own; null for none, which the header says.
// A warning is drawn as a problem is, in the warning colour, and leads to its line or its field as a problem does. Each names its
// object first, its kind and name, underlined as a link's words are, then its place and its message. A problem's reason, the
// broker's for refusing a Binding, follows its message; a warning's is the engine's word for the header to count, and is not shown.
// A value to fill is drawn in a neutral tone, and says its object, what the value is in plain words and the value it holds now.
function problemList(st) {
  const warnings = st.warnings.filter((w) => !toFill.isPlaceholder(w));
  const fills = st.warnings.filter(toFill.isPlaceholder);
  if (st.problems.length === 0 && st.warnings.length === 0) {
    return null;
  }
  const objectOf = (p) => (p.object === '' ? undefined : st.objects.find((x) => x.id === p.object && x.file === p.file && x.document === p.document));
  const entry = (p, key, className, mark, said) => el('li', {}, p.file === ''
    ? el('span', { className }, mark, said)
    : el('button', { type: 'button', className, attrs: { 'data-key': key }, on: { click: () => showProblem(p) } }, mark, said));
  const item = (p, i, kind) => {
    const isProblem = kind === 'problem';
    const o = objectOf(p);
    const text = [o === undefined ? null : [el('span', { className: 'problem-object' }, soft(objects.title(o))), ' '],
      code(events.place(p)), ' ', el('span', { className: 'problem-message', text: p.message }),
      isProblem && p.reason ? el('span', { className: 'muted', text: ' (' + p.reason + ')' }) : null];
    const mark = icon(isProblem ? 'alert-circle-outline' : 'alert-outline', 16);
    const said = el('span', {}, isProblem ? null : el('span', { className: 'sr-only', text: 'Warning: ' }), text);
    return entry(p, kind + ':' + i, isProblem ? 'problem' : 'problem warning', mark, said);
  };
  // A value to fill: "<Kind> <name>: <what it is>, now <value>".
  const fillItem = (p, i) => {
    const o = objectOf(p);
    const what = toFill.whatItIs(p.path, platformOf(st, p));
    const said = el('span', {}, el('span', { className: 'sr-only', text: 'To fill: ' }),
      o === undefined ? null : [el('span', { className: 'problem-object' }, soft(objects.title(o))), ': '],
      what, p.value === '' ? null : [', now ', code(shownValue(p.value))]);
    return entry(p, 'fill:' + i, 'problem fill', icon('pencil-outline', 16), said);
  };
  const out = [];
  if (st.problems.length > 0 || warnings.length > 0) {
    const items = st.problems.map((p, i) => item(p, i, 'problem')).concat(warnings.map((w, i) => item(w, i, 'warning')));
    const counts = [];
    if (st.problems.length > 0) {
      counts.push(plural(st.problems.length, 'problem', 'problems'));
    }
    if (warnings.length > 0) {
      counts.push(plural(warnings.length, 'warning', 'warnings'));
    }
    out.push(el('section', { className: 'problems' },
      el('h2', {
        id: 'problems-title', className: st.problems.length > 0 ? 'eyebrow bad-text' : 'eyebrow warn-text',
        text: counts.join(', ') + (st.blocked ? ': the files do not load' : ''),
      }),
      el('div', {
        className: 'problem-scroll', tabIndex: 0, attrs: { role: 'region', 'aria-labelledby': 'problems-title', 'data-key': 'problems' },
      }, el('ul', { className: 'problem-list' }, items))));
  }
  if (fills.length > 0) {
    out.push(el('section', { className: 'problems' },
      el('h2', { id: 'fill-title', className: 'eyebrow fill-text', text: 'To fill before you deploy' }),
      el('div', {
        className: 'problem-scroll', tabIndex: 0, attrs: { role: 'region', 'aria-labelledby': 'fill-title', 'data-key': 'fills' },
      }, el('ul', { className: 'problem-list' }, fills.map(fillItem)))));
  }
  return out;
}

// openConnectionAt opens the ChatConnection whose ID is id at part, from a drop in a report: 'threadField', 'whenMissing' or 'channel'
// (bindingForm.openConnection).
function openConnectionAt(id, part) {
  const o = view.st.objects.find((x) => x.id === id && x.kind === 'ChatConnection');
  if (o === undefined) {
    return;
  }
  bindingForm.openConnection(o, part);
  openObject(o, o.line, part === 'channel');
}

// eventActs is what the events pane calls on the person's acts.
const eventActs = {
  choose(name) {
    view.anchor = 'event:' + name;
    const open = view.st.open;
    const shown = view.closed || open === null ? null : events.shownEvent(open, view.chosen);
    if (shown !== null && shown.name === name && view.chosen === name) {
      return; // the event chosen stays shown: only its report's Close the report closes it
    }
    view.chosen = name;
    view.closed = false;
    view.waiting = true;
    drawMain(view.st);
    api.ask();
  },
  closeReport(name) {
    view.anchor = 'event:' + name;
    view.closed = true; // nothing to ask the server
    drawMain(view.st);
    // The focus goes back to the event, which opens the report again, or, when the event was in the other example events, which were
    // open only because it was shown and close with its report, to their disclosure.
    const entry = byKey('event:' + name) || byKey('toggle-others');
    if (entry !== null) {
      entry.focus();
    }
  },
  toReport() {
    const title = byKey('report-title');
    if (title !== null) {
      title.focus();
    }
  },
  toggleOthers() {
    // The list is open while one of its events is shown: closing it closes that report too.
    view.anchor = 'toggle-others';
    const open = view.st.open;
    const shown = view.closed || open === null ? null : events.shownEvent(open, view.chosen);
    const showsOne = shown !== null && !events.listedFirst(shown);
    if (view.othersOpen || showsOne) {
      view.othersOpen = false;
      view.closed = view.closed || showsOne;
    } else {
      view.othersOpen = true;
    }
    drawMain(view.st);
  },
  toggleFold(name, fold) {
    const k = events.foldKey(name, fold);
    view.anchor = events.foldButtonKey(name, fold);
    if (view.folds.has(k)) {
      view.folds.delete(k);
    } else {
      view.folds.add(k);
    }
    if (fold === 'event' && view.folds.has(k) && view.chosen !== name) {
      view.chosen = name; // the server sends the event itself for the event chosen
      api.ask();
    }
    drawMain(view.st);
  },
  showProblem,
  openConnectionThread(id, at) {
    openConnectionAt(id, at === 'threadField' ? 'threadField' : 'whenMissing');
  },
  openConnectionChannel(id) {
    openConnectionAt(id, 'channel');
  },
  showMiss(name, miss) {
    bindingForm.follow(miss, view.chosen === name);
    view.waiting = view.waiting || view.chosen !== name;
    view.chosen = name;
    view.closed = false;
    drawMain(view.st);
    api.ask();
  },
  toggleOwn() {
    view.own.open = !view.own.open;
    drawMain(view.st);
  },
  ownKind(kind) {
    view.own.kind = kind;
  },
  ownStart(kind) {
    // The form holds an example event now: its kind is the person's choice, and an error of the headers it held is gone.
    view.own.kind = kind;
    view.own.error = '';
    drawMain(view.st);
  },
  sendOwn(kind, headerText, body) {
    if (view.st !== null && view.st.blocked) {
      return; // no event runs on files that do not load: Try it is disabled and says so
    }
    const parsed = events.parseHeaders(headerText);
    if (parsed.error) {
      view.own.error = parsed.error;
      drawMain(view.st);
      return;
    }
    view.own.error = '';
    view.own.pending = { kind, body, headers: parsed.headers };
    api.ask();
  },
  keep(object, description) {
    keepChange('keep', { keep: { object, description } }, 'keep');
  },
  unkeep(name) {
    keepChange('unkeep', { unkeep: { name } }, 'kept-events');
  },
  rekeep(name) {
    keepChange('rekeep', { rekeep: { name } }, 'event:' + name);
  },
};

// keepChange sends change, a change of the kept example events of the kind what ('keep', 'unkeep' or 'rekeep'), and keeps the place
// of anchor, the control the person acted on, or the list it leaves. view.keeping holds: pending, the change to send; sending, the one
// sent whose answer has not come, {what, change}; and error, why the last Keep this event was not made, in the server's words. While
// one is pending or on its way the controls that change the kept events are disabled: two of them never cross.
function keepChange(what, change, anchor) {
  if (view.keeping.pending !== null || view.keeping.sending !== null) {
    return;
  }
  changed();
  view.keeping.error = '';
  view.keeping.pending = { what, change };
  view.anchor = anchor;
  drawMain(view.st);
  api.ask();
}

// keepWords is the start of what the page says of a change of the kept example events that was not made, by its kind.
const keepWords = { keep: 'Not kept: ', unkeep: 'Not removed: ', rekeep: 'Not kept again: ' };

// keepingDone ends k, a change of the kept example events that was sent, once its answer came: applied says it was made. A Keep this
// event that was made empties the form of an event of one's own: the server holds none now, and lists it as the kept event.
function keepingDone(k, applied) {
  view.keeping.sending = null;
  if (applied && k.what === 'keep' && eventsPane !== null) {
    eventsPane.clearKept();
  }
}

// keepingFailed says why k, a change of the kept example events, was not made: a keep's under its form, any other's in the alert.
function keepingFailed(k, why) {
  keepingDone(k, false);
  if (k.what === 'keep') {
    view.keeping.error = why;
    drawMain(view.st);
  } else {
    showAlert(why);
  }
}

// addActs is what the add form calls on the person's acts. view.add holds: open, whether the form is open; offer, the key of the
// offer chosen ('' for the first); values, what the person gave each input, by offer key and input name; error, why the last add
// was not made, in the server's words, and input, the name of the input it is about ('' for none); pending, the add to send;
// sending, whether one was sent and its answer has not come.
const addActs = {
  toggle(open) {
    view.add.open = open;
    view.add.error = '';
    view.add.input = '';
    drawMain(view.st);
    if (open) {
      adder.focusForm('');
    }
  },
  choose(key) {
    view.add.offer = key;
    view.add.error = '';
    view.add.input = '';
    drawMain(view.st);
  },
  input(key, name, value) {
    view.add.values[key] = { ...(view.add.values[key] || {}), [name]: value };
  },
  send(change) {
    changed();
    view.add.error = '';
    view.add.input = '';
    view.add.pending = change;
    drawMain(view.st);
    api.ask();
  },
  bindingFor(key, name, id) {
    view.add.open = true;
    view.add.offer = key;
    view.add.error = '';
    view.add.input = '';
    view.add.values[key] = { ...(view.add.values[key] || {}), [name]: id };
    drawMain(view.st);
    adder.focusForm('name');
  },
};

const adder = add.create(addActs);

// finishAdd ends an add that was sent, once a State answers it: the form closes and is emptied, and the object the State opens, the
// added one, is opened. It returns that object's key, or '' when the State answers no add or opens nothing new.
function finishAdd(st) {
  if (!view.add.sending) {
    return '';
  }
  view.add = { open: false, offer: '', values: {}, error: '', input: '', pending: null, sending: false };
  const o = st.open === null ? undefined : st.objects.find((x) => x.id === st.open.object);
  if (o === undefined || o.id === view.open) {
    return '';
  }
  leave();
  view.open = o.id;
  view.key = keyOf(o);
  view.file = o.file;
  view.fileOnly = false;
  arrive(o);
  view.folds = new Set();
  view.line = o.line;
  view.focusLine = false;
  return view.key;
}

// addFailed says why the add was not made, in the form. A refusal gives the focus to the input it is about, else to the name: input
// is that input's name, '' for none, and undefined when the add had no answer, where the focus stays where it is.
function addFailed(why, input) {
  view.add.sending = false;
  view.add.error = why;
  view.add.input = input === undefined ? '' : input;
  drawMain(view.st);
  if (input !== undefined) {
    adder.focusForm(input === '' ? 'name' : input);
  }
}

// typedChangeFailed holds the text of req, a change of typed text the server did not take, says so with why, and asks for the files
// again: a change that failed with 500 may have been applied before the check that answers it failed, and the page must learn the
// revision it is at, or its next change is refused as stale and the newest keystrokes are dropped.
function typedChangeFailed(req, why, status) {
  typedText.hold(req.typed.file, req.typed.text);
  heldWhy.set(req.typed.file, { why, status });
  showHeldAlert();
  guardLeaving();
  api.ask();
}

// heldOf is why the server did not take the text held for file.
function heldOf(file) {
  return heldWhy.get(file) || { why: '', status: 0 };
}

// showHeldAlert names each file whose text the server did not take, and why.
function showHeldAlert() {
  const text = heldAlertText();
  if (text === '') {
    hideAlert();
  } else {
    showAlert(text);
  }
}

// heldAlertText says which files hold text the server did not take, and why: '' for none.
function heldAlertText() {
  const files = typedText.heldFiles();
  if (files.length === 0) {
    return '';
  }
  return files.map((f) => save.heldText(f, heldOf(f))).join(' ') + ' What you typed stays in the view: change it to send it again.';
}

// staleSave notes that the preview or the save of req was of an old revision, and asks for a new preview while the panel is open,
// which says so. With the panel closed, it returns what the alert is to say of a save, '' for a preview: nothing was written.
function staleSave(req) {
  if (!saveUI.isOpen()) {
    return req.kind === 'save' ? 'Not saved: the files changed since the preview, in another tab perhaps. Nothing was written.' : '';
  }
  view.saveNote = req.kind === 'save'
    ? 'Not saved: the files changed since the preview, in another tab perhaps, and nothing was written. This preview is of them as they are now.'
    : 'The files changed while the preview was asked for, in another tab perhaps. This preview is of them as they are now.';
  view.saveStep = 'preview';
  api.ask();
  return '';
}

// notSaved says why a preview or a save did not happen: in the panel while it is open, else in the alert.
function notSaved(text) {
  if (saveUI.isOpen()) {
    saveUI.notSaved(text);
  } else {
    showAlert(text);
  }
}

// sentence is text as the end of a sentence: with a full stop.
function sentence(text) {
  return /[.!?]$/.test(text) ? text : text + '.';
}

// notApplied draws st, the set as it is, after req, a change, a preview or a save, was refused as of an old revision (409), and says
// so. Text typed and not taken, waiting or held, and the form's edits not answered are dropped, as they were made over the old
// revision, and the alert names their files: sent now, a file's text would replace the set's as it is. A save's preview is asked for
// again, and its own word is said first; when nothing of the person's was lost, that is all it says. A change's add is no longer
// sending, while an add typed in its form and not sent stays. dropped says a replacement waiting was dropped too.
function notApplied(st, req, dropped) {
  const saving = req.kind === 'preview' || req.kind === 'save';
  const lost = req.typed !== undefined ? [req.typed.file] : [];
  for (const f of typedText.files()) {
    if (!lost.includes(f)) {
      lost.push(f);
    }
  }
  if (saving && lost.length === 0 && !bindingForm.unsent()) {
    draw(st);
    const word = staleSave(req);
    if (word !== '') {
      showAlert(word);
    }
    return;
  }
  window.clearTimeout(pause);
  typedText.forget();
  heldWhy.clear();
  bindingForm.forget();
  if (!saving) {
    view.add.sending = false;
  }
  if (req.kept !== undefined) {
    keepingDone(req.kept, false);
  }
  draw(st);
  const saveWord = saving ? staleSave(req) : '';
  if (req.replace !== undefined && lost.length === 0) {
    stick(NOT_REPLACED);
    return;
  }
  const what = lost.length === 0 ? 'Your change was not applied' :
    'Your ' + (lost.length === 1 ? 'change to ' : 'changes to ') + save.names(lost) + (lost.length === 1 ? ' was' : ' were') + ' not applied';
  const said = [saveWord, what + ': the files changed since the page last had them, in another tab perhaps. The page now shows them as they are.']
    .filter((t) => t !== '').join(' ');
  if (dropped) {
    stick(NOT_REPLACED + ' ' + said);
  } else if (saving) {
    stick(said); // the page asks for a check of the object open, or a preview, at once: what was lost stays said over it
  } else {
    showAlert(said);
  }
}

api.connect({
  build,
  revision(n) {
    view.revision = n;
    view.revisionUnknown = false;
  },
  passed(st, req) {
    followReplace(st, req, true);
    const replaced = newSet(st);
    if (replaced) {
      drawNewSet(st, replaced); // the newer answer is of this set too, and the old set's screen must not stay till it comes
      return;
    }
    drawHeader(st); // the panel, open over the content, lists the files as this State has them: the header says so too
  },
  state(st, req) {
    followReplace(st, req, true);
    const replaced = newSet(st);
    if (replaced) {
      view.waiting = false;
      drawNewSet(st, replaced);
      return;
    }
    if (view.recheck !== null) {
      const { req: refused, dropped } = view.recheck;
      view.recheck = null;
      view.waiting = false;
      notApplied(st, refused, dropped);
      if (changesWait()) {
        api.ask(); // what build held back, an add or a save, goes now
      }
      return;
    }
    // An alert about text the server did not take stays while that text is held, naming only the files still held, after a sticky
    // alert, which stays over the checks the page asks for itself until the person changes something.
    const held = typedText.holding() ? heldAlertText() : '';
    const text = [view.sticky, held].filter((t) => t !== '').join(' ');
    if (text === '') {
      hideAlert();
    } else {
      showAlert(text);
    }
    view.waiting = false;
    const added = finishAdd(st);
    const kept = req.kept !== undefined && req.kept.what === 'keep' ? st.keptEvent : '';
    if (req.kept !== undefined) {
      keepingDone(req.kept, true);
    }
    draw(st);
    // The added object, open now; or the event just kept, chosen now in place of one's own, whose Keep is gone with it.
    const node = added !== '' ? byKey('object:' + added) : kept !== '' ? byKey('event:' + kept) : null;
    if (node !== null) {
      node.focus();
    }
    view.anchor = '';
  },
  conflict(st, req) {
    const dropped = followReplace(st, req, false) || req.replace !== undefined;
    if (req.replace !== undefined) {
      view.replaced = null; // not applied: the set changed since the page last had it
    }
    const replaced = newSet(st);
    if (replaced) {
      drawNewSet(st, replaced); // newSet says what happened: the set was replaced in another tab, and nothing of the old one is kept
      return;
    }
    if (req.kind === 'preview' || req.kind === 'save') {
      api.ask(); // st has no object open: ask for the one the page has
    }
    notApplied(st, req, dropped);
  },
  stale(at, req) {
    // As conflict, with no State to draw: req was not applied, and at says where the set is. The State asked for draws it, and says
    // what was lost (notApplied); until then nothing is sent, so that no text typed over the old files reaches the set as it now is,
    // or a set that took its place.
    const dropped = followReplace(at, req, false) || req.replace !== undefined;
    if (req.replace !== undefined) {
      view.replaced = null;
    }
    window.clearTimeout(pause);
    view.recheck = { req, dropped };
    api.ask();
  },
  superseded(req) {
    if (req.kind === 'state' && req.method === 'POST') {
      // A change (typed text, a form edit, an add, a replacement) was applied, and the revision it made is not known until a check
      // answers: build sends one before the next change. A 204 is never a change refused, which is a 409 whatever became of its check.
      // A change of this page's made its request's revision plus one, as every change advances it by one: a replacement waiting
      // behind it moves on to that, or starts from it while the check is to come, so that the check's answer is the replacement's
      // revision unless another tab changed the set too.
      if (req.kept !== undefined) {
        keepingDone(req.kept, true);
      }
      if (ownChange(req)) {
        view.applied = req.body.revision + 1;
        if (view.replace !== null && req.body.revision === view.replace.revision) {
          view.replace.revision = view.applied;
        }
      }
      view.revisionUnknown = true;
      api.ask();
    }
  },
  previewed(p, req) {
    if (!saveUI.isOpen()) {
      return; // the panel was closed while the preview was on its way
    }
    view.saveRevision = req.body.revision;
    const note = view.saveNote;
    view.saveNote = '';
    saveUI.preview({ directory: p.directory, files: p.files, warnings: note === '' ? p.warnings : [note].concat(p.warnings) }, new Map(typedText.heldFiles().map((f) => [f, heldOf(f)])));
  },
  saved(written) {
    view.saved = written;
    view.savedNote = true;
    savedShown.element.open = false; // the names of a new save wait, closed, until asked for
    if (saveUI.isOpen()) {
      saveUI.close(); // it asks for the files again, which are now the directory's
    } else {
      api.ask();
    }
  },
  saveConflicts(list) {
    if (saveUI.isOpen()) {
      saveUI.conflicts(list);
    } else {
      showAlert('Not saved: ' + save.names(list.map((c) => String(c.name))) + ' changed on disk since the page read them. Nothing was written.');
    }
  },
  refused(reason, req, about) {
    if (req.form !== undefined) {
      bindingForm.refused(req.form, reason, about.reason);
    } else if (req.kind === 'event') {
      view.own.error = 'The event was not taken: ' + sentence(reason);
      drawMain(view.st);
    } else if (req.add !== undefined) {
      addFailed('Not added: ' + sentence(reason), about.input);
    } else if (req.kept !== undefined) {
      keepingFailed(req.kept, keepWords[req.kept.what] + sentence(reason));
    } else if (req.replace !== undefined) {
      view.replaced = null;
      // It stays over the State asked for next, which draws what the server now allows.
      stick((req.replace.empty ? 'The set was not emptied: ' : 'The recipe ' + req.replace.recipe + ' was not used: ') + sentence(reason));
      api.ask(); // the start screen says what the server now allows
    } else if (req.typed !== undefined) {
      typedChangeFailed(req, sentence(reason), 422);
    } else if (req.kind === 'preview' || req.kind === 'save') {
      notSaved('Not saved: ' + sentence(reason));
    } else {
      showAlert('The server refused the request: ' + sentence(reason));
    }
  },
  eventTaken(name) {
    view.chosen = name;
    view.closed = false;
    view.waiting = true;
    view.anchor = 'event:' + name;
    view.own.error = '';
    api.ask();
  },
  failed(text, req, status) {
    if (req.form !== undefined) {
      bindingForm.failed(req.form, text, status);
    } else if (req.typed !== undefined) {
      typedChangeFailed(req, text, status);
    } else if (req.kind === 'preview' || req.kind === 'save') {
      notSaved(text);
    } else if (req.kind === 'event') {
      view.own.error = 'The event was not taken. ' + text;
      drawMain(view.st);
    } else if (req.add !== undefined) {
      addFailed('Not added. ' + text);
    } else if (req.kept !== undefined) {
      // It may have been applied before the check that answers it failed: the check asked for next says.
      keepingFailed(req.kept, keepWords[req.kept.what].replace(/: $/, '. ') + text);
      api.ask();
    } else if (req.replace !== undefined) {
      // It may have been applied before the check that answers it failed: a check goes first, and its start says.
      view.replaced.unsure = true;
      view.revisionUnknown = status !== 400;
      showAlert(text);
      api.ask();
    } else {
      showAlert(text);
    }
  },
});

// On a wide, tall window the header stays in view (app.css), and the editor and the scroll padding start under it. Its height changes
// with the window's width and the state's text, so it is measured each time it changes.
new ResizeObserver(([entry]) => {
  document.documentElement.style.setProperty('--header-height', entry.borderBoxSize[0].blockSize + 'px');
}).observe(document.querySelector('.top'), { box: 'border-box' });

// The control of a set's screen that had the focus last is where Back to your files leads.
content.addEventListener('focusin', (e) => {
  if (screen === 'main' || screen === 'empty') {
    view.lastFocus = e.target;
  }
});

// Back and Forward between the start screen's entry of the history and the set's: the page shows the one the history is at, and
// keeps the scroll itself.
window.addEventListener('popstate', () => {
  const at = historyAt();
  if (view.st === null || at === undefined) {
    view.home = at === 'start';
    return;
  }
  if (at === 'start') {
    if (screen !== 'start') {
      if (view.back === null) {
        view.back = { node: view.lastFocus, y: window.scrollY };
      }
      showHome();
    }
    return;
  }
  if (screen !== 'start') {
    return;
  }
  if (view.st.empty) {
    startEmpty(); // forward to the screen of an empty set
    return;
  }
  backToFiles();
});

theme.setUp(document.getElementById('theme'));
if (api.readToken()) {
  // The page's entries of the history: the one it was opened at is the start screen's, and a set's is added after it once one is
  // shown. A reload keeps the entry, and shows what it is of.
  window.history.scrollRestoration = 'manual';
  const at = historyAt();
  if (at === undefined) {
    window.history.replaceState({ kourier: 'start' }, '');
  }
  view.home = at === 'start';
  view.started = at === 'set';
  api.ask();
} else {
  fill(content, el('p', { className: 'alert-box', text: 'This page has no token. Open the address that agent-kourier ui printed when it started.' }));
}

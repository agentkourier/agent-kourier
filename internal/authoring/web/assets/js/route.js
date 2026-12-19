// The route under the header, headed "Where the event goes": the stops a message of the open Binding passes, the event shown, its
// ChatConnection, the Binding and its AgentBackend, with the way the event went drawn through them; and after it the objects that are
// not on it, with "Add an object".
// With no route, every object is listed in the route's order (inRouteOrder).
// Each object's stop is the button that opens it, named "Open <kind> <name>" and what the stop says. The route and the way are the server's (a Binding's route in State.objects,
// EventState.way): the page words their codes and draws them, and decides nothing. The line is solid as far as the event went and
// dashed after; only the stop where it ended is marked, with a tick or a warning by the report's expectation, and with none it is
// neutral. Nothing is called by the preview, the agent included, so the agent's stop says whether it would get the first turn.

import { el, plural, soft } from './dom.js';
import { icon } from './icons.js';
import { apartOf, kindIcon, pill, stateOf, title } from './objects.js';
import { keptNoRun } from './report.js';

// The stops of a way's end, in the order a message meets them: way.end names one.
const stops = ['connection', 'binding', 'agent'];

// connectionSays is what the connection did with an event, as way.connection gives it.
export function connectionSays(c) {
  switch (c.did) {
    case 'read':
      return c.fields === 0 ? 'read no field' : 'read ' + plural(c.fields, 'field', 'fields');
    case 'handed_on':
      return 'handed the message on';
    case 'dropped':
      return 'dropped: ' + dropSays(c.drop, c.reason);
  }
  return c.did;
}

// dropSays is why a connection dropped an event: the drop's word and its reason code, as the webhook platform and the Slack adapter
// give them. A Slack message of a bot that no botMessage trigger names is dropped before any trigger sees it, so the words send the
// person to the Binding's triggers.
function dropSays(drop, reason) {
  const words = {
    malformed: { schema: 'not one JSON object', depth: 'nested too deep', duplicate_key: 'a key it reads is there twice' },
    unmapped: { no_channel: 'no channel in it', no_thread: 'no thread in it', bad_id: 'its thread fails the id check' },
    ignored: { no_actor: 'no actor in it', '': 'not a message it reads' },
    self: { '': 'the agent\'s own event' },
    other_bot: { '': 'no trigger names this bot' },
  }[drop];
  if (words !== undefined && Object.hasOwn(words, reason)) {
    return words[reason];
  }
  return reason === '' ? drop : drop + ' (' + reason + ')';
}

// bindingSays is what the Binding did with an event, as way.binding gives it: the report's outcome, and the triggers of it. A trigger
// whose match rule failed did not match the event; only an exclude excluded it. Of several triggers that missed an excluded event, at
// least one excluded it, and the route does not say which: the report does.
export function bindingSays(b) {
  const t = b.triggers;
  const which = t.length === 1 ? 'trigger ' + t[0] : plural(t.length, 'trigger', 'triggers');
  switch (b.did) {
    case 'other_channel':
      return 'an event of another channel';
    case 'thread_reply':
      return 'a bot\'s reply in a thread';
    case 'unmatched':
      return t.length === 0 ? 'no trigger matches it' : which + ' did not match';
    case 'excluded':
      return t.length === 1 ? which + ' excluded it' : 'excluded: ' + which + ' did not take it';
    case 'matched':
      return which + ' matches it';
    case 'closed':
      return which + ' closes its thread';
    case 'refused':
      return which + ' matches it, its turn refused';
  }
  return b.did;
}

// agentSays is what is said of the agent: the preview calls it in no case.
export function agentSays(end) {
  return end === 'agent' ? 'would get the first turn' : 'not called';
}

// toneOf is how the stop where an event ended is marked, by its report's expectation: ok, bad, plain with none, and neutral for a kept
// event's that holds and expects no run (keptNoRun).
function toneOf(report) {
  if (report.expect === null) {
    return 'plain';
  }
  if (keptNoRun(report) !== '') {
    return 'neutral';
  }
  return report.expect.held ? 'ok' : 'bad';
}

const endIcon = { ok: 'check-circle-outline', bad: 'alert-circle-outline', neutral: 'minus-circle-outline' };
const endWords = { ok: 'it ended here, as expected', bad: 'it ended here, not as expected', neutral: 'it ended here, as kept', plain: 'it ended here' };

const keyOf = (o) => o.file + '#' + o.document;

// stateMark is what an object's button shows of its state. No problem is said only to a screen reader. A warning is an amber
// mark with no words, since a stop of the route has no room for a pill beside its name: the mark's title and a screen reader say
// how many; values left to fill and no other warning, a neutral mark in the same way. A problem, or being unused, is a pill.
function stateMark(state) {
  switch (state.tone) {
    case 'ok':
      return el('span', { className: 'sr-only', text: ', ' + state.text });
    case 'warn':
    case 'fill':
      return el('span', { className: 'pill ' + state.tone + ' mark-only', title: state.text },
        icon(state.icon, 14), el('span', { className: 'sr-only', text: ', ' + state.text }));
  }
  return [' ', pill(state)];
}

// render draws the route and the objects that are not on it. opts holds:
//   route     the route's objects, {connection, binding, backend}, or null for none;
//   event     the event whose way is drawn along it, or null: none is shown, or the route is of a Binding that is not open;
//   known     whether the route's Binding is open with its State drawn, so that event says which event is shown: while it is not, the
//             way is not marked for motion, and the one drawn last for that Binding is remembered;
//   why       what the page says in the route's place when there is none, or '' while the open Binding is asked for;
//   openKey   the place of the object open, "<file>#<document>", or '';
//   choose(o) opens o; beside(o) is what is drawn beside the button of o, or null; add is the control that adds an object.
export function render(st, opts) {
  const on = opts.route === null ? [] : [opts.route.connection, opts.route.binding, opts.route.backend];
  const rest = opts.route === null ? inRouteOrder(st.objects) : st.objects.filter((o) => !on.includes(o));
  const way = opts.event === null ? null : opts.event.way;
  const tone = way === null ? '' : toneOf(opts.event.report);
  // An object's button is named "Open <kind> <name>", with what tells it apart, then what its stop says and its state: saidText is
  // the stop's words as a screen reader hears them, or '' for none.
  const button = (o, says, saidText, stop) => {
    const open = keyOf(o) === opts.openKey;
    const apart = apartOf(st.objects, o);
    const state = stateOf(o);
    const label = ['Open ' + title(o) + (apart === '' ? '' : ' (' + apart + ')'), saidText, state.text].filter((x) => x !== '').join(', ');
    return el('button', {
      type: 'button',
      className: open ? 'object open' : 'object',
      attrs: { 'aria-current': open ? 'true' : false, 'aria-label': label, 'data-key': 'object:' + keyOf(o) },
      on: { click: () => opts.choose(o) },
    },
    mark(kindIcon(o.kind, o.platform), stop && o.kind === 'Binding'),
    // The spaces between the parts, which a flex box does not draw, keep them apart in the button's name.
    el('span', { className: 'object-text' },
      el('span', { className: 'object-kind' }, o.kind || 'Document', apart === '' ? null : [' · ', soft(apart)]), ' ',
      el('span', { className: 'object-name' }, soft(o.name || '(no name)')),
      says === null ? null : [' ', says]),
    stateMark(state));
  };
  const items = [];
  if (opts.route !== null) {
    const end = way === null ? -1 : stops.indexOf(way.end);
    const words = way === null ? [null, null, null]
      : [connectionSays(way.connection), way.binding === null ? null : bindingSays(way.binding), agentSays(way.end)];
    // A leg is drawn in the stop it leaves, after its words: a stop's disc keeps its place, and the leg takes what the words leave.
    const leg = (i) => el('span', { className: i <= end ? 'leg went' : 'leg', attrs: { 'aria-hidden': 'true' } });
    const stopsDrawn = on.map((o, i) => {
      const at = i === end ? ' end ' + tone : i > end ? ' beyond' : '';
      const says = words[i] === null ? null : el('span', { className: 'stop-says' + at },
        i === end && tone !== 'plain' ? icon(endIcon[tone], 14) : null, words[i],
        i === end ? el('span', { className: 'sr-only', text: ' (' + endWords[tone] + ')' }) : null);
      const saidText = words[i] === null ? '' : words[i] + (i === end ? ' (' + endWords[tone] + ')' : '');
      return el('li', { className: 'route-stop' + (way === null ? '' : i <= end ? ' reached' : ' beyond') + (i === end ? ' end' : '') },
        button(o, says, saidText, true), opts.beside(o), i + 1 < on.length ? leg(i + 1) : null);
    });
    const e = opts.event;
    const name = e === null ? 'Binding ' + (opts.route.binding.name || '(no name)') : e.source === 'own' ? 'your event' : e.name;
    items.push(el('ol', {
      className: 'route-stops',
      attrs: {
        'aria-label': (e === null ? 'The route of ' : 'The way of ') + name,
        // The way is drawn when it changes for this Binding: another Binding's route, seen for the first time, does not move, and
        // neither does a way that comes back when the Binding is opened again.
        'data-motion': opts.known ? 'way' : false,
        'data-motion-key': opts.known ? 'route\n' + keyOf(opts.route.binding) : false,
        'data-motion-value': opts.known ? (way === null ? 'none' : [e.name, JSON.stringify(way), tone].join('\n')) : false,
      },
    },
    el('li', { className: 'route-stop event-stop' }, mark('play-circle-outline', false),
      el('span', { className: 'object-text' },
        el('span', { className: 'object-kind', text: eventKind(e, keyOf(opts.route.binding) === opts.openKey) }),
        e === null ? null : [' ', el('span', { className: 'object-name' }, e.source === 'own' ? 'tried on this page' : soft(e.name))]), leg(0)),
    stopsDrawn));
  } else {
    items.push(el('p', { className: 'route-none', text: opts.why }));
  }
  return el('nav', { className: 'objects', attrs: { 'aria-label': 'Objects' } },
    el('h2', { className: 'route-title', text: 'Where the event goes' }),
    items,
    el('ul', { className: 'object-list' },
      rest.map((o) => el('li', { className: 'object-item' }, button(o, null, '', false), opts.beside(o))),
      el('li', { className: 'object-add' }, opts.add)));
}

// The kinds of the objects in the order a route meets them; an object of none of them comes after.
const routeKinds = ['ChatConnection', 'Binding', 'AgentBackend'];

// inRouteOrder is objects in the route's order, for a band with no route: the ChatConnections, the Bindings and the AgentBackends,
// each kind by name, then the other documents in the set's order.
function inRouteOrder(objects) {
  const rank = (o) => {
    const i = routeKinds.indexOf(o.kind);
    return i < 0 ? routeKinds.length : i;
  };
  return [...objects].sort((a, b) => rank(a) - rank(b) || (rank(a) === routeKinds.length ? 0 : byName(a.name, b.name)));
}

// byName orders two names as text, character code by character code.
function byName(a, b) {
  return a < b ? -1 : a > b ? 1 : 0;
}

// eventKind is the first words of the event's stop: what the event is, else that none is shown on the open Binding, else, with another
// object open, that the Binding shows one.
function eventKind(e, bindingOpen) {
  if (e !== null) {
    return e.source === 'own' ? 'Your event' : 'Example event';
  }
  return bindingOpen ? 'No event shown' : 'Open the Binding to see an event on it';
}

// whyNone is what the page says in the route's place when it has none to draw: that the set has no object, that the files do not
// load, that it has no Binding, that the open Binding's connection or backend is not in the set, as the engine reads it, or else that a Binding draws one.
// o is the object open, or undefined, and open its State, or null while it is asked for.
export function whyNone(st, o, open) {
  if (st.objects.length === 0) {
    return 'No object yet.';
  }
  if (st.blocked) {
    return 'No route: the files do not load.';
  }
  if (!st.objects.some((x) => x.kind === 'Binding')) {
    return 'No route: the set has no Binding yet.';
  }
  if (o === undefined || o.kind !== 'Binding') {
    return 'Open a Binding to see the way of an event along it.';
  }
  const b = open === null || open.summary.kind !== 'Binding' ? null : open.summary.binding;
  if (b === null) {
    return '';
  }
  const missing = [b.connection === '' ? 'ChatConnection' : '', b.backend === '' ? 'AgentBackend' : ''].filter((x) => x !== '');
  if (missing.length > 0) {
    return 'No route: this Binding\'s ' + missing.join(' and ') + (missing.length === 1 ? ' is' : ' are') + ' not in the set.';
  }
  return 'No route: this Binding\'s connection or backend is not an object the page can open.';
}

// mark is a stop's disc, with the mark's wings on the Binding's when it is on the route.
function mark(name, winged) {
  const wing = (side) => el('span', { className: 'wing ' + side }, el('span'), el('span'), el('span'));
  return el('span', { className: winged ? 'stop-mark winged' : 'stop-mark', attrs: { 'aria-hidden': 'true' } },
    winged ? wing('left') : null, el('span', { className: 'disc object-icon' }, icon(name, 20)), winged ? wing('right') : null);
}

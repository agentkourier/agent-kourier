// The start screen, shown while the set has no file, and whenever the person asks for it from a set. On a navy panel, what a set is,
// drawn as well as said, with a sentence on each kind of object under the drawing, and the ways to start with no recipe: with no
// file, or from files you already have. Beside it, what a trigger and an example event are, and the recipes carried in the binary:
// those with example events first, each with them, and the rest as short cards under a heading of their own.
// Choosing a recipe makes its files the set. Started with no file, the screen keeps its panel, which says what to add first and leads
// back to the recipes, and has the add form beside it.
//
// Reached from a set, the panel leads with the way back to its files, which the screen only hides: they stay on the server, with what
// was typed and not sent. A recipe, Start empty and the command for files you already have are offered while the server says the set
// may be replaced (State.replaceable); otherwise the files are the directory's, the heading names them, and the screen says once that
// another set needs another directory, with the command, and no recipe to choose.

import { code, el, plural, soft } from './dom.js';
import { icon, platformIcon } from './icons.js';

// render draws the start screen of st. acts holds choose(name), which starts from a recipe, and startEmpty(), which starts with no
// file. back is null on an empty set, else the way back to its files: {summary, go()}, summary saying what they are in a few words.
export function render(st, acts, back) {
  const recipes = st.recipes || [];
  const withEvents = recipes.filter((r) => r.events.length > 0);
  const without = recipes.filter((r) => r.events.length === 0);
  return el('main', { className: 'start', attrs: { 'aria-labelledby': 'start-title' } },
    el('div', { className: 'start-hero' },
      back === null ? null : el('div', { className: 'start-back' },
        el('button', {
          type: 'button', className: 'button primary', text: 'Back to your files',
          attrs: { 'data-key': 'back-to-files', 'aria-describedby': 'start-back-summary' }, on: { click: back.go },
        }),
        el('p', { id: 'start-back-summary', className: 'muted', text: back.summary })),
      el('div', { className: 'start-idea' },
        el('h1', { id: 'start-title', tabIndex: -1, text: st.replaceable ? 'Start a set of files' : 'Your set of files' }),
        el('p', { className: 'lead', text: 'A set is a ChatConnection, an AgentBackend and the Bindings that join them. The page edits files on this computer, and applies nothing to a cluster.' }),
        picture(), kinds()),
      st.replaceable ? el('div', { className: 'start-ways' },
        el('div', { className: 'start-way' },
          el('h2', { className: 'eyebrow', text: 'From nothing' }),
          el('p', { className: 'muted', text: 'Add a ChatConnection, an AgentBackend and a Binding one at a time, each from a short starting text.' }),
          el('div', {}, el('button', { type: 'button', className: 'button', text: 'Start empty', attrs: { 'data-key': 'start-empty' }, on: { click: acts.startEmpty } }))),
        el('div', { className: 'start-way' },
          el('h2', { className: 'eyebrow', text: 'Files you already have' }),
          el('p', { className: 'muted' }, 'Start the command with their directory: ', el('code', { text: 'agent-kourier ui --config <directory>' }), '.'))) : null),
    st.replaceable ? el('div', { className: 'start-body' },
      el('h2', { className: 'eyebrow', text: 'From a recipe' }),
      el('p', { className: 'muted', text: 'A recipe is a working set. A trigger is a rule of a Binding that picks the events the agent is sent, and what it is sent.' +
        ' An example event is an event built into the binary, which the page runs against the files to show what the triggers do with it.' }),
      withEvents.length === 0 ? null : el('ul', { className: 'recipes' }, withEvents.map((r) => el('li', {}, recipeButton(r, acts.choose,
        el('span', { className: 'recipe-events' }, r.events.map((e) => el('span', { className: 'recipe-event' }, code(e.name), el('span', { text: e.summary })))))))),
      without.length === 0 ? null : [
        el('h3', { className: 'eyebrow recipes-short-title', text: 'Without example events' }),
        el('p', { className: 'muted', text: 'The page still checks their files.' }),
        el('ul', { className: 'recipes recipes-short' }, without.map((r) => el('li', {}, recipeButton(r, acts.choose)))),
      ]) : el('div', { className: 'start-body' },
      el('h2', { className: 'eyebrow', text: 'Another set' }),
      el('p', { text: 'This directory holds your files, and every recipe uses the same file names, so another set needs a directory of its own.' +
        ' Start the command with that directory, empty or with files you already have:' }),
      el('pre', { className: 'block start-command' }, el('code', { text: 'agent-kourier ui --config <another directory>' }))));
}

// empty draws the screen of a set with no file, once the person chose to start with none: the panel, with what to add first and the
// way back to the recipes, and beside it the add form. toggle and form are the add form's own, made once; the toggle stands in the
// form's place while it is closed.
export function empty(startFromRecipe, toggle, form) {
  return el('main', { className: 'start start-none', attrs: { 'aria-labelledby': 'start-title' } },
    el('div', { className: 'start-hero' },
      el('div', { className: 'start-idea' },
        el('h1', { id: 'start-title', tabIndex: -1, text: 'No file yet' }),
        el('p', { className: 'lead', text: 'Add a ChatConnection and an AgentBackend first: the form offers a Binding once the set has both.' }),
        picture(), kinds()),
      el('div', { className: 'start-ways' },
        el('div', {}, el('button', {
          type: 'button', className: 'button', text: 'Start from a recipe', attrs: { 'data-key': 'start-from-recipe' }, on: { click: startFromRecipe },
        })))),
    el('div', { className: 'start-body' },
      el('h2', { className: 'eyebrow', text: 'The first object' }), toggle, form));
}

// recipeButton is the card of recipe r: its platform's icon, its name, its platform and how many example events it carries, and
// what follows them.
function recipeButton(r, choose, ...more) {
  return el('button', {
    type: 'button',
    className: 'recipe',
    attrs: { 'data-key': 'recipe:' + r.name },
    on: { click: () => choose(r.name) },
  },
  el('span', { className: 'recipe-head' },
    el('span', { className: 'disc' }, icon(platformIcon(r.platform) || 'file-document-outline', 20)),
    el('span', { className: 'recipe-name' }, soft(r.name)),
    el('span', { className: 'recipe-sub', text: (r.platform || 'no platform') + (r.events.length === 0 ? '' : ' · ' + plural(r.events.length, 'example event', 'example events')) })),
  more);
}

// picture is a set, drawn: the three kinds in the order a message meets them, the Binding with the mark's wings, each the mark's three
// bars. The words beside it and under it (kinds) say the same, so it is for the eye only.
function picture() {
  const wing = (side) => el('span', { className: 'wing ' + side }, el('span'), el('span'), el('span'));
  const stop = (name, kind, winged) => el('span', { className: winged ? 'stop winged' : 'stop' },
    el('span', { className: 'stop-mark' }, winged ? wing('left') : null, el('span', { className: 'disc' }, icon(name, 26)), winged ? wing('right') : null),
    el('span', { className: 'stop-kind', text: kind }));
  const way = () => el('span', { className: 'way' });
  return el('div', { className: 'picture', attrs: { 'aria-hidden': 'true' } },
    stop('chat-outline', 'ChatConnection', false), way(), stop('transit-connection-variant', 'Binding', true), way(), stop('robot-outline', 'AgentBackend', false));
}

// kinds says, under the picture, in a sentence each, what each kind of object of a set is, in the picture's order.
function kinds() {
  const kind = (name, text) => [el('dt', { text: name }), el('dd', { text })];
  return el('dl', { className: 'kinds' },
    kind('ChatConnection', 'Brings events in from Slack, Teams or one service\'s webhooks, such as GitHub\'s, and on Slack and Teams posts the agent\'s replies.'),
    kind('Binding', 'Joins one channel of a connection to one agent: its triggers pick the events the agent is sent.'),
    kind('AgentBackend', 'Names the server your agents run on, by its URL, and how Agent Kourier talks to it: plain A2A (the agent-to-agent protocol) or kagent\'s flavour of it (kagent, an agent platform for Kubernetes).'));
}

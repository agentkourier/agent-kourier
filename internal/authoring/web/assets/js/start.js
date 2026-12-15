// The start screen, shown while the set has no file: the recipes carried in the binary, those with example events first, each with
// them, and the rest as short cards under a heading of their own; and a way to start with no file. Choosing a recipe makes its files
// the set.

import { code, el, plural, soft } from './dom.js';
import { icon } from './icons.js';

// render draws the recipes of st; choose(name) starts from one, and startEmpty() starts with no file.
export function render(st, choose, startEmpty) {
  const recipes = st.recipes || [];
  const withEvents = recipes.filter((r) => r.events.length > 0);
  const without = recipes.filter((r) => r.events.length === 0);
  return el('main', { className: 'start', attrs: { 'aria-labelledby': 'start-title' } },
    el('h1', { id: 'start-title', text: 'Start a set of files' }),
    el('p', { className: 'lead', text: 'A set is a ChatConnection, an AgentBackend and the Bindings that join them. The page edits files on this computer, and applies nothing to a cluster.' }),
    el('h2', { className: 'eyebrow', text: 'From a recipe' }),
    el('p', { className: 'muted', text: 'A recipe is a working set. Most carry example events, built into the binary: what an event looks like and what the recipe does with it.' }),
    withEvents.length === 0 ? null : el('ul', { className: 'recipes' }, withEvents.map((r) => el('li', {}, recipeButton(r, choose,
      el('span', { className: 'eyebrow accent', text: plural(r.events.length, 'example event', 'example events') }),
      el('span', { className: 'recipe-events' }, r.events.map((e) => el('span', { className: 'recipe-event' }, code(e.name), ' ', e.summary))))))),
    without.length === 0 ? null : [
      el('h3', { className: 'eyebrow recipes-short-title', text: 'Without example events' }),
      el('p', { className: 'muted', text: 'The page still checks their files.' }),
      el('ul', { className: 'recipes recipes-short' }, without.map((r) => el('li', {}, recipeButton(r, choose)))),
    ],
    el('h2', { className: 'eyebrow', text: 'From nothing' }),
    el('p', { className: 'muted', text: 'Add a ChatConnection, an AgentBackend and a Binding one at a time, each from a short starting text.' }),
    el('div', {}, el('button', { type: 'button', className: 'button', text: 'Start empty', attrs: { 'data-key': 'start-empty' }, on: { click: startEmpty } })),
    el('h2', { className: 'eyebrow', text: 'Files you already have' }),
    el('p', {}, 'Start the command with their directory: ', el('code', { text: 'agent-kourier ui --config <directory>' }), '.'));
}

// recipeButton is the card of recipe r: its name and platform, and what follows them.
function recipeButton(r, choose, ...more) {
  return el('button', {
    type: 'button',
    className: 'recipe',
    attrs: { 'data-key': 'recipe:' + r.name },
    on: { click: () => choose(r.name) },
  },
  el('span', { className: 'recipe-head' },
    el('span', { className: 'object-icon' }, icon(r.platform === 'webhook' ? 'webhook' : 'chat-outline', 22)),
    el('span', { className: 'recipe-name' }, soft(r.name)),
    el('span', { className: 'tag', text: r.platform || 'no platform' })),
  more);
}

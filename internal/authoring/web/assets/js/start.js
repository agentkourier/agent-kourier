// The start screen, shown while the set has no file: the recipes carried in the binary, each with its example events, and a way to
// start with no file. Choosing a recipe makes its files the set.

import { code, el, plural, soft } from './dom.js';
import { icon } from './icons.js';

// render draws the recipes of st; choose(name) starts from one, and startEmpty() starts with no file.
export function render(st, choose, startEmpty) {
  return el('main', { className: 'start', attrs: { 'aria-labelledby': 'start-title' } },
    el('h1', { id: 'start-title', text: 'Start a set of files' }),
    el('p', { className: 'lead', text: 'A set is a ChatConnection, an AgentBackend and the Bindings that join them. The page edits files on this computer, and applies nothing to a cluster.' }),
    el('h2', { className: 'eyebrow', text: 'From a recipe' }),
    el('p', { className: 'muted', text: 'A recipe is a working set. Most carry example events, built into the binary: what an event looks like and what the recipe does with it.' }),
    el('ul', { className: 'recipes' }, (st.recipes || []).map((r) => el('li', {}, el('button', {
      type: 'button',
      className: 'recipe',
      attrs: { 'data-key': 'recipe:' + r.name },
      on: { click: () => choose(r.name) },
    },
    el('span', { className: 'recipe-head' },
      el('span', { className: 'object-icon' }, icon(r.platform === 'webhook' ? 'webhook' : 'chat-outline', 22)),
      el('span', { className: 'recipe-name' }, soft(r.name)),
      el('span', { className: 'tag', text: r.platform || 'no platform' })),
    el('span', { className: r.events.length > 0 ? 'eyebrow accent' : 'eyebrow', text: r.events.length > 0 ? plural(r.events.length, 'example event', 'example events') : 'No example events' }),
    r.events.length > 0
      ? el('span', { className: 'recipe-events' }, r.events.map((e) => el('span', { className: 'recipe-event' }, code(e.name), ' ', e.summary)))
      : el('span', { className: 'muted', text: 'The page still checks its files.' }))))),
    el('h2', { className: 'eyebrow', text: 'From nothing' }),
    el('p', { className: 'muted', text: 'Add a ChatConnection, an AgentBackend and a Binding one at a time, each from a short starting text.' }),
    el('div', {}, el('button', { type: 'button', className: 'button', text: 'Start empty', attrs: { 'data-key': 'start-empty' }, on: { click: startEmpty } })),
    el('h2', { className: 'eyebrow', text: 'Files you already have' }),
    el('p', {}, 'Start the command with their directory: ', el('code', { text: 'agent-kourier ui --config <directory>' }), '.'));
}

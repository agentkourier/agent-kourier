// The objects row: one button for each document of the set's files, with its kind, name, file and state, and the summary of the
// open object that is shown beside its YAML.

import { code, el, plural, soft } from './dom.js';
import { icon } from './icons.js';

// kindIcon is the icon of an object of kind on platform.
function kindIcon(kind, platform) {
  switch (kind) {
    case 'Binding':
      return 'transit-connection-variant';
    case 'AgentBackend':
      return 'robot-outline';
    case 'ChatConnection':
      return platform === 'webhook' ? 'webhook' : 'chat-outline';
  }
  return 'file-document-outline';
}

// stateOf is what an object's pill says: a tone, an icon and a text.
export function stateOf(o) {
  switch (o.state) {
    case 'problem':
      return { tone: 'bad', icon: 'alert-circle-outline', text: plural(o.problems, 'problem', 'problems') };
    case 'unused':
      return { tone: 'dim', icon: 'minus-circle-outline', text: 'unused' };
  }
  return { tone: 'ok', icon: 'check-circle-outline', text: 'no problem' };
}

// pill draws a state.
export function pill(s) {
  return el('span', { className: 'pill ' + s.tone }, icon(s.icon, 14), s.text);
}

// title is how an object is named on the page.
export function title(o) {
  return (o.kind || 'Document') + ' ' + (o.name || '(no name)');
}

// render draws the objects of st as buttons; choose(o) opens one. openKey says which is open: "<file>#<document>". beside(o) is
// what is drawn under the button of o, or null.
export function render(st, openKey, choose, beside) {
  return el('nav', { className: 'objects', attrs: { 'aria-label': 'Objects' } },
    el('h2', { className: 'eyebrow', text: 'Objects' }),
    st.objects.length === 0 ? el('p', { className: 'muted', text: 'No object yet: add one below.' }) : null,
    el('ul', { className: 'object-list' }, st.objects.map((o) => {
      const open = o.file + '#' + o.document === openKey;
      const sub = [o.namespace, o.file + (o.document > 1 ? ', document ' + o.document : ''), o.platform].filter((x) => x !== '');
      return el('li', { className: 'object-item' }, el('button', {
        type: 'button',
        className: open ? 'object open' : 'object',
        attrs: { 'aria-current': open ? 'true' : false, 'data-key': 'object:' + o.file + '#' + o.document },
        on: { click: () => choose(o) },
      },
      el('span', { className: 'object-icon' }, icon(kindIcon(o.kind, o.platform), 22)),
      el('span', { className: 'object-text' },
        el('span', { className: 'object-top' }, el('span', { className: 'object-kind', text: o.kind || 'Document' }), pill(stateOf(o))),
        el('span', { className: 'object-name' }, soft(o.name || '(no name)')),
        el('span', { className: 'object-sub' }, soft(sub.join(' · '))))), beside(o));
    })));
}

// summary draws what is shown of the open object beside its YAML: a Binding as the engine reads it, a connection's platform and the
// Bindings that use it, a backend's dialect and URL. Each kind is edited in the YAML view.
export function summary(open) {
  const s = open.summary;
  const items = [];
  const list = (names) => (names.length === 0 ? el('span', { className: 'muted', text: 'none' }) : el('span', {}, names.map((n, i) => [i > 0 ? ', ' : '', code(n)])));
  switch (s.kind) {
    case 'Binding': {
      const b = s.binding;
      if (b === null) {
        return el('p', { className: 'muted summary', text: 'The engine has not read this Binding: the set does not load.' });
      }
      items.push(['Connection', b.connection === '' ? el('span', { className: 'bad-text', text: 'not in the set' }) : code(b.connection + (b.platform ? ' (' + b.platform + ')' : ''))]);
      items.push(['Agent backend', b.backend === '' ? el('span', { className: 'bad-text', text: 'not in the set' }) : code(b.backend)]);
      items.push(['Channel', code(b.channel)]);
      if (b.fields !== null) {
        items.push(['Fields of the connection', list(b.fields)]);
      }
      break;
    }
    case 'ChatConnection':
      items.push(['Platform', code(s.platform || '-')]);
      if (s.usedBy !== null) {
        items.push(['Used by', list(s.usedBy)]);
      }
      break;
    case 'AgentBackend':
      items.push(['Dialect', code(s.dialect || '-')], ['URL', code(s.url || '-')]);
      if (s.usedBy !== null) {
        items.push(['Used by', list(s.usedBy)]);
      }
      break;
    default:
      return null;
  }
  return el('dl', { className: 'pairs summary' }, items.map(([k, v]) => [el('dt', { text: k }), el('dd', {}, v)]));
}

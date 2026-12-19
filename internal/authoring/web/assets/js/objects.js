// The objects of the set as the page names them and their states, and the summary of the open object that is shown beside its YAML.
// The route (route.js) draws them.

import { code, el, plural } from './dom.js';
import { icon, platformIcon } from './icons.js';

// kindIcon is the icon of an object of kind on platform: a ChatConnection's is its platform's (a chat's while that is not known).
export function kindIcon(kind, platform) {
  switch (kind) {
    case 'Binding':
      return 'transit-connection-variant';
    case 'AgentBackend':
      return 'robot-outline';
    case 'ChatConnection':
      return platformIcon(platform) || 'chat-outline';
  }
  return 'file-document-outline';
}

// stateOf is what an object's pill says: a tone, an icon and a text. A problem outranks a warning, and an object with a warning
// and no problem is not said to have no problem: it has the warning's tone, and its text counts them and the values left to fill
// (its placeholders). An object whose only warnings are values left to fill has a neutral tone, and its text counts them.
export function stateOf(o) {
  switch (o.state) {
    case 'problem':
      return { tone: 'bad', icon: 'alert-circle-outline', text: plural(o.problems, 'problem', 'problems') };
    case 'unused':
      return { tone: 'dim', icon: 'minus-circle-outline', text: 'unused' };
  }
  const toFill = o.placeholders > 0 ? plural(o.placeholders, 'value', 'values') + ' to fill' : '';
  if (o.warnings > o.placeholders) {
    const warned = plural(o.warnings - o.placeholders, 'warning', 'warnings');
    return { tone: 'warn', icon: 'alert-outline', text: toFill === '' ? warned : warned + ', ' + toFill };
  }
  if (toFill !== '') {
    return { tone: 'fill', icon: 'pencil-outline', text: toFill };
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

// apartOf is what tells o apart from the other objects of the list of its kind and name: '' when it has no such twin, else its
// namespace, when that differs from each twin's, else its file and, in a file of several documents, its document.
export function apartOf(list, o) {
  const twins = list.filter((x) => x !== o && x.kind === o.kind && x.name === o.name);
  if (twins.length === 0) {
    return '';
  }
  if (o.namespace !== '' && twins.every((x) => x.namespace !== o.namespace)) {
    return o.namespace;
  }
  const where = o.file + (o.document > 1 || list.some((x) => x !== o && x.file === o.file) ? ', document ' + o.document : '');
  return o.namespace === '' ? where : o.namespace + ', ' + where;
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

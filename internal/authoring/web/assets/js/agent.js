// The agent check of an open AgentBackend. The server decides everything it shows: whether the check is offered (State.agentCheck,
// only when the command was started with --secrets and --agent-url), the address it calls (always the --agent-url, never the
// backend's own URL), the Binding whose credentials it sends and the files of the Secrets it reads (State.open.agent), and the report
// (the engine's, in the words agent-kourier try --agent prints). The page sends the backend's name and nothing else. A check of each
// backend runs at a time; its answer stays shown, by backend, until the next check of that backend. An answer carries the revision of
// the files it checked: once the files change past it, it is kept and labelled as of an earlier version of them, since what it says of the
// agent and the credentials often still holds, and a result that vanished at each pause in typing could not be read.

import * as api from './api.js';
import { code, el, fill, setAttr, setText } from './dom.js';
import { icon } from './icons.js';

// secretsShown is how the Secrets directory is named, as try names it: the page never learns the path.
const secretsShown = '<secrets>/';

// create makes the agent check's part of the page. Its element is placed once; draw(st, open) shows it for the open object.
export function create() {
  const off = el('p', { className: 'muted' },
    'To check this agent from the page, start agent-kourier ui with ', code('--secrets <dir>'), ' and ', code('--agent-url <loopback URL>'),
    ', the address of a kubectl port-forward to the agent. An agent at another address is checked with ', code('agent-kourier try --agent'), '.');
  const blocked = el('p', { className: 'muted' });
  const plan = el('dl', { className: 'pairs' });
  const button = el('button', {
    type: 'button', className: 'button', attrs: { 'data-key': 'agent-check' },
    on: { click: () => run() },
  }, icon('robot-outline', 18), el('span', { text: 'Check the agent' }));
  const status = el('p', { className: 'agent-status', attrs: { role: 'status', 'aria-live': 'polite' } });
  const stale = el('p', { className: 'expect agent-stale', hidden: true },
    icon('information-outline', 16), el('span', { text: 'This result is of an earlier version of the files. Check again to check them as they are.' }));
  const result = el('div', { className: 'report' });
  const element = el('section', { className: 'agent-check', hidden: true, attrs: { 'aria-labelledby': 'agent-check-title' } },
    el('h2', { id: 'agent-check-title', className: 'eyebrow', text: 'Agent check' }), off, blocked, plan, button, status, stale, result);

  // checks are, by backend, the check running or the last one's answer: {running, answer, error}. set counts the sets the checks were
  // of (reset): an answer that comes for a set that another took the place of is dropped.
  const checks = new Map();
  let backend = '';
  let set = 0;

  function run() {
    const shown = backend;
    const c = checks.get(shown);
    if (shown === '' || (c !== undefined && c.running)) {
      return;
    }
    checks.set(shown, { running: true, answer: null, error: '' });
    draw();
    const of = set;
    void api.post('/api/agent-check', { backend: shown }).then((a) => {
      if (of !== set) {
        return;
      }
      checks.set(shown, { running: false, answer: a.status === 200 ? a.body : null, error: a.status === 200 ? '' : failure(a) });
      if (backend === shown) {
        draw();
      }
    });
  }

  let last = { st: null, open: null };

  // draw shows the part for the open object of st, or hides it when that is no AgentBackend. Called with no arguments it draws the
  // last ones again.
  function draw(st, open) {
    if (st !== undefined) {
      last = { st, open };
    }
    ({ st, open } = last);
    if (st === null || open === null || open.summary.kind !== 'AgentBackend') {
      element.hidden = true;
      backend = '';
      return;
    }
    element.hidden = false;
    backend = open.object.replace(/^AgentBackend\//, '');
    const p = open.agent;
    off.hidden = st.agentCheck;
    const why = !st.agentCheck ? '' : p === null ? 'The check needs the files to load: fix their problems first.'
      : p.binding === '' ? 'No Binding uses this backend, and the check sends the credentials of one that does.' : '';
    blocked.hidden = why === '';
    setText(blocked, why);
    const ready = st.agentCheck && why === '';
    plan.hidden = !ready;
    button.hidden = !ready;
    if (ready) {
      fill(plan,
        el('dt', { text: 'Calls' }), el('dd', {}, code(p.url), el('span', { className: 'muted', text: ' (--agent-url), not the URL above' })),
        el('dt', { text: 'Credentials of' }), el('dd', {}, code('Binding ' + p.binding)),
        el('dt', { text: 'Reads' }), el('dd', {}, p.secretFiles.length === 0
          ? el('span', { className: 'muted', text: 'no Secret: the Binding names none' })
          : p.secretFiles.map((f, i) => [i > 0 ? ', ' : '', code(secretsShown + f)])));
    }
    const c = checks.get(backend);
    const running = c !== undefined && c.running;
    setAttr(button, 'aria-disabled', running ? 'true' : 'false');
    setText(button.lastChild, running ? 'Checking the agent…' : 'Check the agent');
    const earlier = ready && c !== undefined && c.answer !== null && c.answer.revision < st.revision;
    stale.hidden = !earlier;
    if (c === undefined || !ready) {
      setText(status, '');
      fill(result);
    } else if (running) {
      setText(status, 'Checking the agent at ' + p.url + '…');
      fill(result);
    } else if (c.error !== '') {
      setText(status, c.error);
      fill(result);
    } else {
      setText(status, (earlier ? 'Of an earlier version of the files: ' : '') + headline(c.answer.report));
      fill(result, report(c.answer));
    }
  }

  // reset forgets every check and drops the answers on their way: another set has taken the place of the one they were of, whose
  // backends may have the same names.
  function reset() {
    set++;
    checks.clear();
  }

  return { element, draw, reset };
}

// headline is what the status line says of report r: the check's reason and message, as try --agent's first line says them.
function headline(r) {
  if (r.reason === 'OK' && r.card !== null) {
    return 'Agent check OK: fetched the card of ' + r.card.name + ' at ' + r.card.url + ' with the Binding\'s credentials.';
  }
  return 'Agent check ' + r.reason + ': ' + r.message + '.';
}

// report draws an AgentCheck in its parts: whether the agent answered, its card, and the credentials sent, in try --agent's words.
function report(a) {
  const r = a.report;
  const ok = r.reason === 'OK' && r.card !== null;
  const rows = (items) => el('dl', { className: 'pairs' }, items.filter((x) => x !== null).map(([k, v]) => [el('dt', { text: k }), el('dd', {}, v)]));
  const part = (title, ...children) => el('section', { className: 'part' }, el('h3', { text: title }), children);
  let token;
  if (r.tokenFile === null) {
    token = el('span', { text: 'none: the Binding names no token Secret' });
  } else if (r.unreadableFile === null || r.unreadableFile !== r.tokenFile) {
    token = el('span', {}, 'from ', code(secretsShown + r.tokenFile));
  } else {
    token = el('span', { className: 'muted', text: 'not read' });
  }
  return [
    part('Reachable',
      el('p', { className: ok ? 'expect ok-text' : 'expect bad-text' }, icon(ok ? 'check-circle-outline' : 'alert-circle-outline', 16),
        el('span', { text: ok ? 'OK: the agent answered with its card' : r.reason + ': ' + r.message })),
      rows([
        r.cause === '' ? null : ['Cause', el('span', { text: r.cause })],
        ['URL', el('span', {}, code(r.url), el('span', { className: 'muted', text: ' (--agent-url; the AgentBackend names ' + r.backendURL + ')' }))],
      ])),
    part('Card', r.card === null ? el('p', { className: 'muted', text: 'none: the check did not get one' })
      : rows([['Name', code(r.card.name)], ['Endpoint', code(r.card.url)]])),
    part('Credentials', rows([
      ['Binding', code(a.binding)],
      ['Token', token],
      r.unreadableFile === null ? null : ['Looked for', code(secretsShown + r.unreadableFile)],
    ])),
    el('p', { className: 'muted', text: 'This checks the agent and the credentials, not the broker\'s own route to the agent; after apply, the Binding\'s BackendReachable condition is that check. No turn was sent.' }),
  ];
}

// failure says why a check has no report, in plain words, with the server's own reason when it gave one.
function failure(a) {
  const said = a.body !== null && typeof a.body.error === 'string' ? api.refusal(a.body.error) : '';
  switch (a.status) {
    case 0:
      return 'The server does not answer. Is agent-kourier ui still running? Start it again and open the address it prints.';
    case 403:
      return 'The server refused this page. Open the address that agent-kourier ui printed when it started.';
    case 404:
      return 'The server does not offer the check: start agent-kourier ui with --secrets and --agent-url.';
    case 409:
      return 'A check of this backend is running already, from another tab perhaps: try again when it ends.';
    case 422:
      return 'The check was not run: ' + said;
    case 429:
      return 'The check was not run: ' + said;
    case 500:
      return 'The check failed on the server (500). The command\'s log says why.';
  }
  return 'The server answered the check with status ' + a.status + '.';
}

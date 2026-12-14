// The theme switch, as the documentation site has it: three states in the site's order, system, light and dark. The button shows
// the state the page is in and names the one a press moves to. On system the page follows prefers-color-scheme, which the style
// sheet reads itself (light-dark()), so that a change of the system's theme needs no script. The choice is kept in the browser's
// storage, which may be blocked: then it lasts for this page load.

import { fill, setAttr } from './dom.js';
import { icon } from './icons.js';

const storageKey = 'agent-kourier-ui-theme';

// The states in the site's order, each with its icon and the name of the action a press takes, as the site words them.
const states = [
  { mode: 'system', icon: 'brightness-auto', now: 'Theme: the system\'s', next: 'Use the light theme' },
  { mode: 'light', icon: 'brightness-7', now: 'Theme: light', next: 'Use the dark theme' },
  { mode: 'dark', icon: 'brightness-4', now: 'Theme: dark', next: 'Follow the system theme' },
];

function load() {
  try {
    const mode = window.localStorage.getItem(storageKey);
    return states.some((s) => s.mode === mode) ? mode : 'system';
  } catch (e) {
    return 'system';
  }
}

function save(mode) {
  try {
    window.localStorage.setItem(storageKey, mode);
  } catch (e) {
    // storage is blocked: the choice lasts for this page load
  }
}

// apply puts mode on the document: data-theme for light and dark, none for system.
function apply(mode) {
  if (mode === 'system') {
    delete document.documentElement.dataset.theme;
  } else {
    document.documentElement.dataset.theme = mode;
  }
}

// setUp makes button the switch, and applies the theme kept from before.
export function setUp(button) {
  let mode = load();
  const draw = () => {
    const s = states.find((x) => x.mode === mode);
    apply(mode);
    fill(button, icon(s.icon, 22));
    setAttr(button, 'aria-label', s.now + '. ' + s.next);
    button.title = s.next;
  };
  button.addEventListener('click', () => {
    const i = states.findIndex((x) => x.mode === mode);
    mode = states[(i + 1) % states.length].mode;
    save(mode);
    draw();
  });
  draw();
}

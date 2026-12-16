// The way back to the start screen from a set, and the question asked before a set's files are replaced.
//
// On a set, the header's title (the mark, the name and "ui") is one button that shows the start screen, with the words "Start screen"
// beside the name where the header has room for them. On the start screen it is the title again, and no control: a control there
// would lead where the person already is.
//
// The question is a dialog of the page, modal, that the page draws: what replaces the files, how many they are, and that they are not
// saved, with two buttons that say what each does. The one that keeps the files has the focus, and Escape answers with it.

import { el, plural, setText } from './dom.js';
import { icon } from './icons.js';

// brand makes the header's title a control while show(true) says the page is on a set: go() is what it does.
export function brand(go) {
  const plain = document.getElementById('brand');
  const words = el('span', { className: 'brand-home' }, icon('home-outline', 16), el('span', { text: 'Start screen' }));
  const button = el('button', {
    type: 'button', className: 'brand brand-button', hidden: true, title: 'Show the start screen',
    attrs: { 'aria-label': 'Agent Kourier ui: show the start screen', 'data-key': 'brand' }, on: { click: go },
  });
  plain.after(button);
  return {
    // show makes the title the button (control true) or the plain title, moving the mark and the words between them.
    show(control) {
      if (control === !button.hidden) {
        return;
      }
      if (control) {
        button.replaceChildren(...plain.childNodes, words);
      } else {
        words.remove();
        plain.replaceChildren(...button.childNodes);
      }
      button.hidden = !control;
      plain.hidden = control;
    },
  };
}

// question makes the question, once, at the end of the page's body.
export function question() {
  const title = el('h2', { id: 'question-title', className: 'question-title' });
  const text = el('p', { id: 'question-text' });
  const keep = el('button', { type: 'button', className: 'button primary', text: 'Keep my files', attrs: { 'data-key': 'question-keep' } });
  const replace = el('button', { type: 'button', className: 'button bad', attrs: { 'data-key': 'question-replace' } });
  const dialog = el('dialog', { className: 'question', attrs: { 'aria-labelledby': 'question-title', 'aria-describedby': 'question-text' } },
    title, text, el('div', { className: 'question-actions' }, keep, replace));
  document.body.append(dialog);
  let answer = null;
  keep.addEventListener('click', () => dialog.close('keep'));
  replace.addEventListener('click', () => dialog.close('replace'));
  // Escape cancels the dialog, which closes it with no value: the files are kept.
  dialog.addEventListener('close', () => {
    const done = answer;
    answer = null;
    if (done !== null) {
      done(dialog.returnValue === 'replace');
    }
  });
  return {
    // ask asks whether what (a recipe's name, or '' for an empty start) may take the place of files files, not saved, and calls
    // done(true) when the person says so, done(false) when they keep them.
    ask(what, files, done) {
      answer = done;
      const these = files === 1 ? 'your file' : 'your ' + plural(files, 'file', 'files');
      setText(title, 'Replace ' + these + '?');
      setText(text, (what === '' ? 'Starting empty removes ' + these : 'The recipe ' + what + ' takes the place of ' + these) + '. ' +
        (files === 1 ? 'It is not saved, and the page cannot bring it back.' : 'They are not saved, and the page cannot bring them back.'));
      setText(replace, what === '' ? 'Replace with an empty set' : 'Replace with ' + what);
      dialog.returnValue = '';
      dialog.showModal();
      keep.focus();
    },
    // dismiss closes the question as Keep my files does, when it is open.
    dismiss() {
      if (dialog.open) {
        dialog.close('keep');
      }
    },
  };
}

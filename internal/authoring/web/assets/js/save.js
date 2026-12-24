// The save: its control beside the header's state, and the panel that shows what a save would write before anything is written.
// The panel takes the place of the page's content while it is open, as a labelled region: the focus moves into it when it opens and
// back to the control when it closes, and Escape closes it, wherever the focus is. It decides nothing about files: the server's
// preview says which files differ from the directory, how, and what to warn of, and the server's save writes them.

import { code, el, fill, plural, setAttr, setText } from './dom.js';
import { icon } from './icons.js';

// lineClass is the class of a line of a unified diff, by its first character. Each line keeps that character, + or -, so that an added
// line is told from a removed one by more than its colour.
function lineClass(line) {
  switch (line[0]) {
    case '+':
      return 'diff-line diff-add';
    case '-':
      return 'diff-line diff-del';
    case '@':
      return 'diff-line diff-hunk';
    case '\\':
      return 'diff-line diff-note';
  }
  return 'diff-line';
}

// names is a list of names in a sentence: "a", "a and b", "a, b and c".
export function names(list) {
  if (list.length < 2) {
    return list.join('');
  }
  return list.slice(0, -1).join(', ') + ' and ' + list[list.length - 1];
}

// heldText says why the server did not take the text typed in file, as held says: {why, status}. The page says it in its alert and in
// the preview, in the same words.
export function heldText(file, held) {
  return held.status === 500
    ? 'Your change to ' + file + ' may have been applied: the server failed (500) while it took it, and the command\'s log says why.'
    : 'Your change to ' + file + ' was not applied: ' + held.why;
}

// lineText is the text of a line of a diff, with each carriage return shown as a mark of its own: a line that ends with one differs
// from the same line without, and would else look the same.
function lineText(line) {
  const parts = line.split('\r');
  const out = [parts[0]];
  for (const part of parts.slice(1)) {
    out.push(el('span', { className: 'diff-cr', text: '\u240d', attrs: { role: 'img', 'aria-label': 'carriage return' } }), part);
  }
  return out;
}

// tagText is the tag of a file of a preview: how it differs from the directory, or how the directory's copy changed since the page
// read it.
function tagText(f) {
  switch (f.conflict) {
    case 'changed':
      return 'changed on disk';
    case 'removed':
      return 'removed on disk';
    case 'appeared':
      return 'appeared on disk';
  }
  return f.removed ? 'removed' : f.new ? 'new file' : 'changed';
}

// reasonText says how a file changed on disk, by its conflict's reason.
function reasonText(reason) {
  switch (reason) {
    case 'removed':
      return 'removed from the directory';
    case 'appeared':
      return 'now in the directory, which had no such file when the page read it';
  }
  return 'changed on disk';
}

// fileDiff draws one file of a preview.
function fileDiff(f) {
  const lines = f.diff.split('\n');
  if (lines[lines.length - 1] === '') {
    lines.pop();
  }
  return el('section', { className: 'save-file' },
    el('h2', { className: 'save-file-name' }, icon('file-document-outline', 18), code(f.name),
      el('span', { className: f.conflict ? 'tag bad-text' : 'tag', text: tagText(f) })),
    f.conflict
      ? el('p', { className: 'bad-text', text: 'The directory\'s copy is not the one the page read, so a save writes nothing while it differs. This diff is from what the directory has now.' })
      : null,
    f.removed && !f.conflict
      ? el('p', { text: 'The event this file holds is no longer kept: the save removes the file.' })
      : null,
    f.tooLarge
      ? el('p', { text: 'This file differs from the directory, and is too large to compare line by line: ' + plural(f.oldLines, 'line', 'lines') +
        ' on disk, ' + plural(f.newLines, 'line', 'lines') + ' in the page. The save writes the whole file.' })
      : el('pre', { className: 'block diff', tabIndex: 0, attrs: { role: 'region', 'aria-label': 'Changes to ' + f.name } },
        lines.map((line) => el('span', { className: lineClass(line) }, lineText(line)))),
    f.more > 0 ? el('p', { className: 'muted', text: plural(f.more, 'more line', 'more lines') + ' of this diff are not shown. The save writes the whole file.' }) : null);
}

// create makes the control and the panel, and puts them in the page: the control after head, the panel before content. acts holds
// what the page does on the person's acts: preview() when the control is pressed, save() when the save is confirmed, and closed()
// when the panel is closed.
export function create(head, content, acts) {
  const button = el('button', {
    type: 'button', className: 'button save-open', hidden: true,
    attrs: { 'data-key': 'save-open', 'aria-controls': 'save-panel', 'aria-expanded': 'false' },
    on: { click: () => acts.preview() },
  }, icon('file-document-outline', 18), 'Save');
  const status = el('p', { className: 'save-status', attrs: { role: 'status', 'aria-live': 'polite' } });
  const warnings = el('div', {});
  const files = el('div', { className: 'save-files' });
  const confirm = el('button', {
    type: 'button', className: 'button primary', hidden: true, attrs: { 'data-key': 'save-confirm' }, on: { click: () => acts.save() },
  }, 'Save');
  const cancel = el('button', {
    type: 'button', className: 'button', attrs: { 'data-key': 'save-cancel' }, on: { click: () => close() },
  }, 'Cancel');
  const title = el('h1', { id: 'save-title', tabIndex: -1, text: 'Save to the directory' });
  // where names the directory, from the server's preview: empty until it comes.
  const where = el('p', { className: 'save-where', hidden: true });
  const panel = el('section', {
    id: 'save-panel', className: 'save-panel', hidden: true, attrs: { role: 'region', 'aria-labelledby': 'save-title' },
  }, title, where,
  el('p', { className: 'muted' }, 'Each file that differs from the directory, as the server reads it now, with up to three lines around each change. Lines that start with + are added, and lines that start with - are removed. A ',
    el('span', { className: 'diff-cr', text: '\u240d' }), ' marks a carriage return. Nothing is written until you save.'),
  status, warnings, files, el('div', { className: 'save-actions' }, confirm, cancel));
  head.after(button);
  content.before(panel);
  // busy says a save is under way: the focus was moved off the confirm button, which is disabled, and goes back when it is answered.
  let busy = false;

  // onKey closes the panel on Escape. It listens on the document while the panel is open, so that it works with the focus anywhere.
  function onKey(e) {
    if (e.key === 'Escape') {
      e.preventDefault();
      close();
    }
  }

  // answered gives the focus back to a control once a save is answered: the confirm button when it is there and enabled, else Cancel.
  function answered() {
    if (!busy) {
      return;
    }
    busy = false;
    (confirm.hidden || confirm.disabled ? cancel : confirm).focus();
  }

  function close() {
    if (panel.hidden) {
      return;
    }
    document.removeEventListener('keydown', onKey);
    busy = false;
    panel.hidden = true;
    content.hidden = false;
    fill(files);
    fill(warnings);
    button.disabled = false;
    setAttr(button, 'aria-expanded', 'false');
    button.focus();
    acts.closed();
  }

  // warningList is what to know before a save, and whether it stops the save: only a file that changed on disk or is a symbolic link
  // does (Session.plan), and its warning says that a save writes nothing.
  function warningList(list) {
    if (list.length === 0) {
      return null;
    }
    return el('section', { className: 'save-warnings', attrs: { 'aria-labelledby': 'save-warnings-title' } },
      el('h2', { id: 'save-warnings-title', className: 'eyebrow bad-text', text: 'Before you save' }),
      el('p', { className: 'muted', text: 'These warnings do not stop the save, except one about a file changed on disk or a symbolic link: then a save writes nothing.' }),
      el('ul', {}, list.map((w) => el('li', {}, icon('alert-circle-outline', 16), el('span', { text: w })))));
  }

  return {
    // show shows the control while the set has files.
    show(st) {
      button.hidden = st.empty;
    },
    // isOpen says whether the panel is open.
    isOpen() {
      return !panel.hidden;
    },
    // open opens the panel, waiting for the preview, and moves the focus into it.
    open() {
      fill(files);
      fill(warnings);
      fill(where);
      where.hidden = true;
      confirm.hidden = true;
      setText(status, 'Reading the directory…');
      content.hidden = true;
      panel.hidden = false;
      button.disabled = true;
      setAttr(button, 'aria-expanded', 'true');
      document.addEventListener('keydown', onKey);
      title.focus();
    },
    // preview draws p, the server's preview, with the page's own warnings first: held maps each file whose typed text the server did
    // not take to why ({why, status}), so that the diff is not of what the view shows.
    preview(p, held) {
      const own = [...held].map(([f, h]) => heldText(f, h) + (h.status === 500
        ? ' This diff is of the files as the server has them, which may not be what the view shows.'
        : ' It is not in this diff, and a save does not write it.'));
      fill(where, 'The files go to ', code(p.directory), '.');
      where.hidden = false;
      fill(warnings, warningList(own.concat(p.warnings)));
      fill(files, p.files.map(fileDiff));
      confirm.hidden = p.files.length === 0;
      confirm.disabled = false;
      fill(confirm, 'Save ' + plural(p.files.length, 'file', 'files'));
      setText(status, p.files.length === 0
        ? 'No file differs from the directory: there is nothing to save.'
        : plural(p.files.length, 'file differs', 'files differ') + ' from the directory: ' + names(p.files.map((f) => f.name)) + '.');
      answered();
    },
    // saving says the save is under way, and stops a second one. The focus moves to the panel's heading first: a disabled button
    // that has it drops it to the page's body.
    saving() {
      busy = true;
      title.focus();
      confirm.disabled = true;
      setText(status, 'Saving…');
    },
    // conflicts says that the save wrote nothing, because the files of list changed on disk.
    conflicts(list) {
      confirm.disabled = false;
      fill(warnings, el('section', { className: 'save-warnings', attrs: { 'aria-labelledby': 'save-warnings-title' } },
        el('h2', { id: 'save-warnings-title', className: 'eyebrow bad-text', text: 'Not saved: nothing was written' }),
        el('ul', {}, list.map((c) => el('li', {}, icon('alert-circle-outline', 16),
          el('span', {}, code(c.name), ' is ' + reasonText(c.reason) + ' since the page read it.')))),
        el('p', { text: 'The page does not read the directory again while it runs. To keep both, copy what you need from the page, stop agent-kourier ui, and start it again to read the files as they are now; or put the files back as they were, and save again.' })));
      setText(status, 'Not saved: ' + plural(list.length, 'file', 'files') + ' changed on disk.');
      answered();
    },
    // notSaved says that the save or the preview did not happen, and why.
    notSaved(text) {
      confirm.disabled = false;
      setText(status, text);
      answered();
    },
    close,
  };
}

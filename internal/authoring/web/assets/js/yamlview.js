// The YAML view: a plain text area with a line gutter, and a mark on each problem's or warning's line, in the gutter and as a band
// behind the line. Lines do not wrap, so that line n is the n-th row.
//
// Its cost does not grow with the file while typing: the gutter draws only the rows in sight (as many as the view is tall, about
// forty), on a scroll or a resize, once a frame. A key typed costs one count of the text's line breaks (lineCount), which is linear
// in the text and needs no allocation, and the rows in sight are drawn again only when the count changes.
//
// Tab is left to the browser: it moves the focus out of the text area, as it does from any control, so a keyboard user is never
// held in it. YAML indents with spaces, which the space bar types.

import { el, fill, setAttr, setText } from './dom.js';
import { lf } from './edits.js';
import { icon } from './icons.js';

// lineCount is how many lines text has: one more than its line breaks.
export function lineCount(text) {
  let n = 1;
  for (let i = text.indexOf('\n'); i !== -1; i = text.indexOf('\n', i + 1)) {
    n++;
  }
  return n;
}

// lineStart is the offset in text where line (from 1) begins; the end of text past its last line.
export function lineStart(text, line) {
  let at = 0;
  for (let n = 1; n < line; n++) {
    const i = text.indexOf('\n', at);
    if (i === -1) {
      return text.length;
    }
    at = i + 1;
  }
  return at;
}

// visibleRows is the first and last line (from 1) of a view scrolled scrollTop pixels down, height pixels tall, of lines rowHeight
// pixels each after a top padding of pad pixels, in a text of total lines.
export function visibleRows(scrollTop, height, rowHeight, pad, total) {
  const first = Math.max(1, Math.floor((scrollTop - pad) / rowHeight) + 1);
  const last = Math.min(total, Math.ceil((scrollTop - pad + height) / rowHeight) + 1);
  return { first, last: Math.max(first - 1, last) };
}

// create makes a YAML view. onInput(text) is called after each change of the text by the person.
export function create(onInput) {
  const gutterRows = el('div', { className: 'gutter-rows' });
  const gutter = el('div', { className: 'gutter', attrs: { 'aria-hidden': 'true' } }, gutterRows);
  const bands = el('div', { className: 'bands', attrs: { 'aria-hidden': 'true' } });
  const area = el('textarea', {
    className: 'yaml-text',
    spellcheck: false,
    attrs: { wrap: 'off', autocomplete: 'off', autocapitalize: 'off', autocorrect: 'off', 'aria-describedby': 'yaml-help' },
  });
  const help = el('p', { id: 'yaml-help', className: 'hint' },
    'Tab moves to the next control: YAML indents with spaces. Lines with a problem or a warning are marked in the gutter; the list above says what each is.');
  const busyText = el('span', {});
  const busy = el('p', { id: 'yaml-busy', className: 'yaml-busy', hidden: true }, icon('information-outline', 16), busyText);
  const root = el('div', { className: 'yaml' }, gutter, el('div', { className: 'yaml-body' }, bands, area));

  let marks = new Map(); // line -> {messages, problem}: problem says one of them is a problem, not only warnings
  let total = 1;
  let frame = 0;
  let metrics = null;

  const measure = () => {
    const cs = window.getComputedStyle(area);
    metrics = { row: parseFloat(cs.lineHeight) || 20, pad: parseFloat(cs.paddingTop) || 0 };
  };

  const draw = () => {
    frame = 0;
    if (metrics === null) {
      measure();
    }
    const { row, pad } = metrics;
    const top = area.scrollTop;
    const { first, last } = visibleRows(top, area.clientHeight, row, pad, total);
    const rows = [];
    const bandRows = [];
    for (let n = first; n <= last; n++) {
      const m = marks.get(n);
      const tone = m === undefined ? '' : m.problem ? ' marked' : ' marked warn';
      const r = el('div', { className: 'gutter-row' + tone, title: m ? m.messages.join('\n') : undefined });
      if (m) {
        r.appendChild(icon(m.problem ? 'alert-circle-outline' : 'alert-outline', 14));
        bandRows.push([n, m.problem]);
      }
      r.appendChild(document.createTextNode(String(n)));
      rows.push(r);
    }
    fill(gutterRows, rows);
    gutterRows.style.transform = 'translateY(' + (pad + (first - 1) * row - top) + 'px)';
    fill(bands, bandRows.map(([n, problem]) => {
      const b = el('div', { className: problem ? 'band' : 'band warn' });
      b.style.transform = 'translateY(' + (pad + (n - 1) * row - top) + 'px)';
      return b;
    }));
  };

  const redraw = () => {
    if (frame === 0) {
      frame = window.requestAnimationFrame(draw);
    }
  };

  area.addEventListener('scroll', redraw);
  area.addEventListener('input', () => {
    const n = lineCount(area.value);
    if (n !== total) {
      total = n;
      redraw();
    }
    onInput(area.value);
  });
  new ResizeObserver(() => {
    metrics = null;
    redraw();
  }).observe(area);

  return {
    element: el('div', { className: 'yaml-wrap' }, busy, root, help),
    // label names the text area for assistive technology.
    label(text) {
      setAttr(area, 'aria-label', text);
    },
    // setReadOnly makes the view take no typing while why is not '', and says why above it; '' makes it take typing again.
    setReadOnly(why) {
      area.readOnly = why !== '';
      busy.hidden = why === '';
      setText(busyText, why);
      setAttr(area, 'aria-describedby', why === '' ? 'yaml-help' : 'yaml-busy yaml-help');
    },
    // value is the text in the view.
    value() {
      return area.value;
    },
    // setText puts text in the view, keeping the caret and the scroll where they were when keep is true. A text area ends every
    // line with a line feed, so text is compared as it would hold it: a CRLF file the view already shows is left alone, with its
    // undo history.
    setText(text, keep) {
      if (area.value === lf(text)) {
        return;
      }
      const { selectionStart, selectionEnd, scrollTop, scrollLeft } = area;
      area.value = text;
      total = lineCount(text);
      if (keep) {
        area.setSelectionRange(Math.min(selectionStart, text.length), Math.min(selectionEnd, text.length));
        area.scrollTop = scrollTop;
        area.scrollLeft = scrollLeft;
      } else {
        area.setSelectionRange(0, 0);
        area.scrollTop = 0;
        area.scrollLeft = 0;
      }
      redraw();
    },
    // setMarks marks lines: problems and warnings are lists of {line, message}. A line with a problem is marked as one, whatever
    // warnings it has too; a line with only warnings, in the warning colour.
    setMarks(problems, warnings) {
      marks = new Map();
      const add = (p, problem) => {
        if (p.line > 0) {
          const m = marks.get(p.line) || { messages: [], problem: false };
          marks.set(p.line, { messages: m.messages.concat(problem ? p.message : 'Warning: ' + p.message), problem: m.problem || problem });
        }
      };
      problems.forEach((p) => add(p, true));
      warnings.forEach((w) => add(w, false));
      redraw();
    },
    // moveTo scrolls line into sight and puts the caret at its start; with focus, it gives the view the focus too.
    moveTo(line, focus) {
      if (metrics === null) {
        measure();
      }
      const at = lineStart(area.value, line);
      if (focus) {
        area.focus({ preventScroll: true });
      }
      area.setSelectionRange(at, at);
      area.scrollTop = Math.max(0, metrics.pad + (line - 1) * metrics.row - area.clientHeight / 3);
      area.scrollLeft = 0;
      redraw();
    },
  };
}

// Building the page: every element is made with createElement and every value is put in it as text, never as markup. File names,
// object names, problem messages, event bodies and report values come from files and events a stranger may have written, so every
// text the page shows goes through clean, as agent-kourier try's text report cleans its values: a control or format character
// (a bidi override among them) is shown as a space, and cannot reorder or hide what is read. The one exception is the tab of an
// event's body shown as it is (textKeepingTabs). The style sheet also isolates the
// direction of each name and value.

// The plain properties el sets: none of them takes markup, a style or code.
const plainProps = new Set(['className', 'id', 'type', 'value', 'disabled', 'hidden', 'htmlFor', 'title', 'placeholder', 'rows',
  'spellcheck', 'selected', 'tabIndex', 'scope', 'colSpan']);

// The attributes el sets besides aria-* and data-*: none of them takes a URL, a style or code.
const plainAttrs = new Set(['role', 'wrap', 'autocomplete', 'autocapitalize', 'autocorrect']);

// controlOrFormat is a control character other than the line feed, or a format character: what clean replaces, as try's cleanText
// replaces Go's unicode.IsControl and unicode.Cf. The line feed is kept so that a block of text keeps its lines.
const controlOrFormat = /(?!\n)[\p{Cc}\p{Cf}]/gu;

// clean is text as the page shows it: each control or format character but the line feed replaced with a space.
export function clean(text) {
  return String(text).replace(controlOrFormat, ' ');
}

// controlOrFormatButTab is controlOrFormat without the tab.
const controlOrFormatButTab = /(?![\n\t])[\p{Cc}\p{Cf}]/gu;

// textKeepingTabs is a text node of text cleaned as clean cleans it, but for the tab, which it keeps: for an event's body shown as it
// is, where a tab lays out a column. A tab is white space in a text node, and cannot reorder or hide what is read.
export function textKeepingTabs(text) {
  return document.createTextNode(String(text).replace(controlOrFormatButTab, ' '));
}

// el makes an element of tag. props may hold: text (set as textContent), attrs (attributes, each a constant name), on (event
// listeners by event name), and the plain properties above. children are nodes, strings (made text nodes) or null (skipped), in
// arrays at any depth.
export function el(tag, props, ...children) {
  const node = document.createElement(tag);
  if (props) {
    for (const [k, v] of Object.entries(props)) {
      if (v === undefined || v === null) {
        continue;
      }
      switch (k) {
        case 'text':
          node.textContent = clean(v);
          break;
        case 'attrs':
          for (const [name, value] of Object.entries(v)) {
            setAttr(node, name, value);
          }
          break;
        case 'on':
          for (const [type, fn] of Object.entries(v)) {
            node.addEventListener(type, fn);
          }
          break;
        default:
          if (!plainProps.has(k)) {
            throw new Error('el sets no property ' + k);
          }
          node[k] = k === 'title' || k === 'placeholder' ? clean(v) : v;
      }
    }
  }
  append(node, children);
  return node;
}

// setAttr sets the attribute name of node to value, as text: an aria-* or data-* attribute, or one of plainAttrs. Any other name is
// refused, a style, an event handler or a URL among them: the content policy allows the first two, and the page sets none of them.
// An aria-* value is read out, so it is cleaned; a data-* value is the page's own key and is kept as it is.
export function setAttr(node, name, value) {
  if (!/^(aria|data)-[a-z]+(-[a-z]+)*$/.test(name) && !plainAttrs.has(name)) {
    throw new Error('the page sets no ' + name + ' attribute');
  }
  if (value === false || value === null || value === undefined) {
    node.removeAttribute(name);
  } else {
    const text = value === true ? '' : String(value);
    node.setAttribute(name, name.startsWith('aria-') ? clean(text) : text);
  }
}

// append adds children to node: nodes as they are, strings as text.
function append(node, children) {
  for (const c of children) {
    if (c === null || c === undefined || c === false) {
      continue;
    } else if (Array.isArray(c)) {
      append(node, c);
    } else if (c instanceof Node) {
      node.appendChild(c);
    } else {
      node.appendChild(document.createTextNode(clean(c)));
    }
  }
}

// fill replaces the children of node with children.
export function fill(node, ...children) {
  node.replaceChildren();
  append(node, children);
  return node;
}

// setText sets the text of node when it differs, so that a live region announces only a change.
export function setText(node, text) {
  const shown = clean(text);
  if (node.textContent !== shown) {
    node.textContent = shown;
  }
}

// soft is text with a break opportunity (a wbr element) after each run of "/" and ".", so that a name or a path wraps between its parts
// and not inside one; the style sheet breaks a part only when it is longer than the line. It returns children for el.
export function soft(text) {
  const out = [];
  let from = 0;
  const s = String(text);
  for (let i = 0; i < s.length; i++) {
    if ((s[i] === '/' || s[i] === '.') && i + 1 < s.length && s[i + 1] !== '/' && s[i + 1] !== '.') {
      out.push(s.slice(from, i + 1), document.createElement('wbr'));
      from = i + 1;
    }
  }
  out.push(s.slice(from));
  return out;
}

// code is text shown as code, with soft's break opportunities.
export function code(text) {
  return el('code', {}, soft(text));
}

// plural is "1 problem" or "2 problems".
export function plural(n, one, many) {
  return n + ' ' + (n === 1 ? one : many);
}

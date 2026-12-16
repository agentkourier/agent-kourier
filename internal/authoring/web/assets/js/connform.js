// The form of a webhook connection's fields: what the server's form of them (State.open.connectionForm) shows and offers, drawn as the
// Binding form is, in the editor where the summary is, with the same switch to the YAML view. Its controls are form.js's builders and
// its edits go through form.js's one queue (the kit form.js hands it), so that they wait, are stale, are refused and are answered as
// a Binding form's are. Every value, path, kind, limit and field value is the server's: the page decides none. The connection's other
// settings are edited in the YAML view.

import { code, el, plural, setText } from './dom.js';
import { icon } from './icons.js';
import { summary as objectSummary } from './objects.js';

// The sources a field is read from, as the source select lists them.
const sources = [{ entry: 'header', label: 'A header' }, { entry: 'from', label: 'JSON Pointers into the body' }];

// knownPaths is every path the document of cf, the form of a connection's fields, has.
export function knownPaths(kit, cf) {
  const known = kit.pathSet();
  known.section(cf.fields);
  for (const r of cf.items) {
    known.add(r.path);
    [r.name, r.header, r.from, r.kind].concat(r.from.items).forEach(known.section);
  }
  return known.paths;
}

// addKey is the data-key of the add row's part of the form ctx draws: name, source, value, kind or add.
function addKey(kit, ctx, part) {
  return kit.key(ctx, 'field-add', ctx.form.fields.path) + ':' + part;
}

// addNameKey is the data-key of the add row's Name, which a rule's "Add a field to the connection…" focuses.
export function addNameKey(kit, ctx) {
  return addKey(kit, ctx, 'name');
}

// controlOf is the control of the form for path, as {key, trigger: ''}; null when the form has none for it.
export function controlOf(kit, ctx, path) {
  const cf = ctx.form;
  if (path === cf.fields.path) {
    return { key: addNameKey(kit, ctx), trigger: '' };
  }
  for (const r of cf.items) {
    const pairs = [[r.path, 'field-name', r.name.path], [r.name.path, 'field-name'], [r.header.path, 'field-header'],
      [r.kind.path, 'field-kind']];
    pairs.push(r.from.items.length > 0 ? [r.from.path, 'field-pointer', r.from.items[0].path] : [r.from.path, 'field-source', r.path]);
    for (const p of r.from.items) {
      pairs.push([p.path, 'field-pointer']);
    }
    for (const [p, role, at] of pairs) {
      if (p !== '' && p === path) {
        return { key: kit.key(ctx, role, at === undefined ? p : at), trigger: '' };
      }
    }
  }
  return null;
}

// warningsOf are the messages of the engine's warnings about the field r: at its path or under it. Its problems are said once, in
// the list of problems, which leads to the field's control (controlOf).
function warningsOf(ctx, r) {
  const about = (w) => w.file + '#' + w.document === ctx.objectKey &&
    (w.path === r.path || w.path.startsWith(r.path + '.') || w.path.startsWith(r.path + '['));
  return ctx.st.warnings.filter(about).map((w) => w.message);
}

// valueCell is what the decode of the event shown read for the field r.
function valueCell(ctx, r) {
  if (ctx.chosen === '') {
    return el('span', { className: 'muted', text: 'no event chosen' });
  }
  if (r.value === null) {
    return el('span', { className: 'muted', text: 'the decode did not reach it' });
  }
  return r.reads ? code(r.value === '' ? '""' : r.value) : el('span', { className: 'muted', text: 'reads nothing from this event' });
}

// sourceOf is the index in sources of where r is read from, or -1 for none or both.
function sourceOf(r) {
  if (r.header.set !== r.from.set) {
    return r.header.set ? 0 : 1;
  }
  return -1;
}

// sourceField is the select of where the field r is read from. Choosing the other adds it, empty, and then removes the one it had: two
// edits that stand or fall together, the removal last, since it moves the paths after it.
function sourceField(kit, ctx, r, name) {
  const k = kit.key(ctx, 'field-source', r.path);
  const current = sourceOf(r);
  const missing = r.header.set ? 'both: choose one' : '(none)';
  return kit.choiceField(ctx, k, '', 'Where the field ' + name + ' is read from', sources, current, missing, r.path === '', (i) => {
    const to = sources[i];
    if (to === undefined || i === current) {
      return;
    }
    const other = sources[1 - i];
    const group = { what: 'field', name, applied: false };
    const target = to.entry === 'header' ? r.header : r.from;
    const focus = to.entry === 'header' ? kit.key(ctx, 'field-header', r.path + '.header') : kit.key(ctx, 'field-pointer', r.path + '.from[0]');
    if (!target.set) {
      kit.enqueue(ctx, {
        make: (paths) => kit.addTo(paths, r.path, to.entry, to.entry === 'header' ? '' : [''], false), control: k, shown: String(i),
        select: true, group, focusAfter: focus, line: r.line,
      }, true);
    }
    const drop = other.entry === 'header' ? r.header : r.from;
    if (drop.set) {
      kit.enqueue(ctx, {
        make: () => ({ op: 'removeEntry', path: drop.path }), control: k + ':drop', group, focusAfter: focus, line: r.line,
      }, true);
    }
  });
}

// pointerList is the field r's pointers, one a line in order, each with Remove while it has more than one, and Add a pointer while
// it has fewer than the API's limit.
function pointerList(kit, ctx, r, name) {
  const from = r.from;
  const n = from.items.length;
  const rows = from.items.map((p, j) => el('li', { className: 'pointer' },
    kit.scalarField(ctx, 'field-pointer', '', p, { ariaLabel: 'Pointer ' + (j + 1) + ' of the field ' + name }),
    n > 1 && p.path !== '' ? el('button', {
      type: 'button', className: 'link-button', text: 'Remove', disabled: ctx.lock !== null,
      attrs: { ...kit.pressable(kit.key(ctx, 'field-pointer-remove', p.path)), 'aria-label': 'Remove pointer ' + (j + 1) + ' of the field ' + name },
      on: {
        click: () => kit.enqueue(ctx, {
          make: () => ({ op: 'removeItem', path: p.path }), control: kit.key(ctx, 'field-pointer-remove', p.path),
          focusAfter: kit.key(ctx, 'field-pointer', from.path + '[' + Math.max(j - 1, 0) + ']'), line: r.line,
        }, true),
      },
    }) : null));
  const addK = kit.key(ctx, 'field-pointer-add', from.path);
  const add = n >= ctx.form.limits.from || from.path === '' ? null : el('button', {
    type: 'button', className: 'link-button', text: 'Add a pointer', disabled: ctx.lock !== null,
    attrs: { ...kit.pressable(addK), 'aria-label': 'Add a pointer to the field ' + name },
    on: {
      click: () => kit.enqueue(ctx, {
        make: () => ({ op: 'appendItem', path: from.path, value: '' }), control: addK,
        focusAfter: kit.key(ctx, 'field-pointer', from.path + '[' + n + ']'), line: r.line,
      }, true),
    },
  });
  return [n === 0 ? null : el('ol', { className: 'pointer-list', attrs: { 'aria-label': 'Pointers of the field ' + name } }, rows), add];
}

// kindField is the select of the field r's kind: the server's kinds, the one a field that names none has said as the default.
function kindField(kit, ctx, r, name) {
  const cf = ctx.form;
  const k = kit.key(ctx, 'field-kind', r.kind.path === '' ? 'line' + r.line : r.kind.path);
  const opts = !r.kind.set || cf.kinds.includes(r.kind.text) ? cf.kinds : [r.kind.text].concat(cf.kinds);
  const now = r.kind.set ? r.kind.text : cf.defaultKind;
  const label = (x) => (x === cf.defaultKind && !r.kind.set ? x + ' (the default)' : x + (cf.kinds.includes(x) ? '' : ' (not offered)'));
  return kit.choiceField(ctx, k, '', 'Kind of the field ' + name, opts.map((x) => ({ label: label(x) })), opts.indexOf(now), now,
    r.kind.path === '', (i) => {
      const to = opts[i];
      if (to !== undefined && to !== now) {
        kit.enqueue(ctx, { make: (paths) => kit.place(paths, r.kind.path, to, false), control: k, shown: String(i), select: true, line: r.line }, true);
      }
    });
}

// row draws the field r: its name, where it is read from, its kind, what the event shown has for it, and Remove; with the engine's
// warnings about it on a line of their own under it.
function row(kit, ctx, r) {
  const name = r.name.text === '' ? '(no name)' : r.name.text;
  const source = [sourceField(kit, ctx, r, name)];
  if (r.header.set) {
    source.push(kit.scalarField(ctx, 'field-header', '', r.header, { ariaLabel: 'Header of the field ' + name }));
  }
  if (r.from.set) {
    source.push(pointerList(kit, ctx, r, name));
  }
  const remove = r.path === '' ? null : el('button', {
    type: 'button', className: 'link-button', text: 'Remove', disabled: ctx.lock !== null,
    attrs: { ...kit.pressable(kit.key(ctx, 'field-remove', r.path)), 'aria-label': 'Remove the field ' + name },
    on: {
      click: () => kit.enqueue(ctx, {
        make: () => ({ op: 'removeItem', path: r.path }), control: kit.key(ctx, 'field-remove', r.path), focusAfter: addNameKey(kit, ctx),
        line: r.line,
      }, true),
    },
  });
  const said = warningsOf(ctx, r);
  const rows = [el('tr', {},
    el('td', { className: 'field-name', attrs: { 'data-label': 'Name' } },
      kit.scalarField(ctx, 'field-name', '', r.name, { ariaLabel: 'Name of the field ' + name })),
    el('td', { className: 'field-source', attrs: { 'data-label': 'Reads from' } }, el('div', { className: 'form-field' }, source)),
    el('td', { className: 'field-kind', attrs: { 'data-label': 'Kind' } }, el('div', { className: 'form-field' }, kindField(kit, ctx, r, name))),
    el('td', { className: 'rule-value', attrs: { 'data-label': 'In this event' } }, valueCell(ctx, r)),
    el('td', { className: 'rule-remove' }, remove))];
  if (said.length > 0) {
    rows.push(el('tr', { className: 'field-said' }, el('td', { colSpan: 5 },
      el('p', { className: 'field-note warn-note warn-text' }, icon('alert-outline', 16),
        el('span', {}, el('span', { className: 'sr-only', text: 'Warning: ' }), said.join(' '))))));
  }
  return rows;
}

// addField is the row that adds a field: its name, where it is read from and the first header or pointer, and its kind. A kind that
// is the default is left out of the file, as a field that names none has it.
function addField(kit, ctx) {
  const cf = ctx.form;
  const dk = kit.key(ctx, 'field-add', cf.fields.path);
  const draft = kit.drafts.get(dk) || { name: '', source: 'from', value: '', kind: cf.defaultKind };
  kit.drafts.set(dk, draft);
  const ids = [kit.nextId(ctx), kit.nextId(ctx), kit.nextId(ctx), kit.nextId(ctx)];
  const said = el('p', { className: 'field-note bad-text', hidden: true });
  const valueLabel = () => (draft.source === 'header' ? 'Header' : 'JSON Pointer');
  const input = (i, part, key) => el('input', {
    id: ids[i], type: 'text', className: 'form-input', value: draft[key], spellcheck: false, disabled: ctx.lock !== null,
    attrs: { 'data-key': addKey(kit, ctx, part), autocomplete: 'off' }, on: { input: (ev) => { draft[key] = ev.target.value; } },
  });
  const valueText = el('label', { htmlFor: ids[2], className: 'form-label', text: valueLabel() });
  const source = el('select', {
    id: ids[1], className: 'form-input', disabled: ctx.lock !== null, attrs: { 'data-key': addKey(kit, ctx, 'source') },
    on: {
      change: () => {
        draft.source = source.value;
        setText(valueText, valueLabel());
      },
    },
  }, sources.map((s) => el('option', { value: s.entry, text: s.label, selected: s.entry === draft.source })));
  const kind = el('select', {
    id: ids[3], className: 'form-input', disabled: ctx.lock !== null, attrs: { 'data-key': addKey(kit, ctx, 'kind') },
    on: { change: () => { draft.kind = kind.value; } },
  }, cf.kinds.map((x) => el('option', { value: x, text: x === cf.defaultKind ? x + ' (the default)' : x, selected: x === draft.kind })));
  const n = cf.items.length;
  const add = () => {
    if (kit.pending(addKey(kit, ctx, 'add'))) {
      return;
    }
    if (draft.name === '') {
      said.hidden = false;
      setText(said, 'Give the field a name.');
      return;
    }
    said.hidden = true;
    const value = { name: draft.name };
    value[draft.source] = draft.source === 'header' ? draft.value : [draft.value];
    if (draft.kind !== cf.defaultKind) {
      value.kind = draft.kind;
    }
    const added = draft.name;
    kit.enqueue(ctx, {
      make: (paths) => (cf.fields.set && paths.has(cf.fields.path) ? { op: 'appendItem', path: cf.fields.path, value }
        : kit.place(paths, cf.fields.path, [value], false)),
      control: addKey(kit, ctx, 'add'), draft: dk, focusAfter: kit.key(ctx, 'field-name', cf.fields.path + '[' + n + '].name'),
      line: cf.fields.line, after: () => kit.added(ctx, added),
    }, true);
  };
  return el('div', { className: 'add-row new-rule', attrs: { role: 'group', 'aria-label': 'Add a field' } },
    el('span', { className: 'new-rule-label', text: 'New field' }),
    el('div', { className: 'form-field' }, el('label', { htmlFor: ids[0], className: 'form-label', text: 'Name' }), input(0, 'name', 'name')),
    el('div', { className: 'form-field' }, el('label', { htmlFor: ids[1], className: 'form-label', text: 'Reads from' }), source),
    el('div', { className: 'form-field wide' }, valueText, input(2, 'value', 'value')),
    el('div', { className: 'form-field' }, el('label', { htmlFor: ids[3], className: 'form-label', text: 'Kind' }), kind),
    el('button', { type: 'button', className: 'button', text: 'Add the field', disabled: ctx.lock !== null, attrs: kit.pressable(addKey(kit, ctx, 'add')), on: { click: add } }),
    said);
}

// body draws the form of ctx: what the summary says of the connection, its fields, and the row that adds one, under the lines that
// say why the form takes no edit now, or why an edit was not made (kit.heads).
export function body(kit, ctx) {
  const cf = ctx.form;
  const parts = kit.heads(ctx);
  parts.push(objectSummary(ctx.open), kit.backButton(ctx));
  parts.push(kit.note(ctx, 'The form edits the connection\'s fields. Its identity, verify, channel, actor, thread and delivery are' +
    ' edited in the YAML view.', ctx.o.line, 'other', false));
  parts.push(el('h2', { className: 'form-heading' }, 'Fields',
    el('span', { className: 'form-heading-note', text: plural(cf.items.length, 'field', 'fields') + ' of at most ' + cf.limits.fields })));
  if (cf.items.length === 0) {
    parts.push(el('p', { className: 'muted', text: 'This connection names no field.' }));
  } else {
    parts.push(el('div', { className: 'table-wrap' }, el('table', { className: 'rules fields' },
      el('caption', { className: 'sr-only', text: 'Fields of the connection' }),
      el('thead', {}, el('tr', {}, ['Name', 'Reads from', 'Kind', 'In this event'].map((h) => el('th', { scope: 'col', text: h })),
        el('th', { scope: 'col' }, el('span', { className: 'sr-only', text: 'Remove' })))),
      el('tbody', {}, cf.items.map((r) => row(kit, ctx, r))))));
  }
  parts.push(cf.items.length < cf.limits.fields ? addField(kit, ctx)
    : el('p', { className: 'muted', text: 'A connection names at most ' + cf.limits.fields + ' fields: remove one to add another.' }));
  return parts;
}

// Adding an object: the Add control of the objects row with its form, and "Add a Binding" beside a connection or backend that no
// Binding uses. What can be added, the inputs each add takes and the choices of each are the server's (State's add): the page
// offers those and nothing else, sends what the person chose, and shows a refusal in the server's words.

import { el, fill, setAttr, setText } from './dom.js';

// offerKey is an offer's key: its kind and variant.
function offerKey(o) {
  return o.kind + '/' + o.variant;
}

// nameOf is the name that the choice of input whose value is value gives the added object, or '' when it gives none.
function nameOf(input, value) {
  const c = input.choices === null ? undefined : input.choices.find((x) => x.value === value);
  return c === undefined ? '' : c.name;
}

// offerFor is the first offer of a Binding that can name the object of ID id as its connection or its backend, with the input that
// names it, or null.
function offerFor(offers, id) {
  for (const o of offers) {
    if (o.kind !== 'Binding') {
      continue;
    }
    const input = o.inputs.find((i) => i.choices !== null && i.choices.some((c) => c.value === id));
    if (input !== undefined) {
      return { offer: o, input };
    }
  }
  return null;
}

// besideOf is what is drawn beside the object o of st in the objects row: "Add a Binding" for a connection or backend that no Binding
// uses, when an offer of a Binding can name it; null for any other. act.bindingFor(offer, input, id) opens the form with it chosen.
export function besideOf(st, o, act) {
  if (o.state !== 'unused') {
    return null;
  }
  const found = offerFor(st.add, o.id);
  if (found === null) {
    return null;
  }
  return el('button', {
    type: 'button',
    className: 'link-button',
    attrs: { 'data-key': 'add-binding:' + o.file + '#' + o.document, 'aria-controls': 'add-form' },
    on: { click: () => act.bindingFor(offerKey(found.offer), found.input.name, o.id) },
  }, 'Add a Binding');
}

// create makes the Add control and its form, once, so that what is typed in the form stays across draws: toggle ends the objects
// row, and form goes under it. act holds what to call on the person's acts:
//   toggle(open)              open or close the form
//   choose(key)               the offer chosen, by its key
//   input(key, name, value)   a value of the offer key's input name, typed or chosen
//   send(add)                 send the add: {kind, variant, and a value for each input by its name}
// update(st, ui) draws them for the offers of st and ui, the page's choices: {open, offer, values, error, sending}, where values
// holds what the person gave each input, by offer key and input name. focusForm(name) gives the focus to the form: to the input
// called name, else to the first control.
export function create(act) {
  const toggle = el('button', {
    type: 'button',
    className: 'button',
    attrs: { 'aria-expanded': 'false', 'data-key': 'add-toggle' },
    on: { click: () => act.toggle(toggle.getAttribute('aria-expanded') !== 'true') },
  }, 'Add an object');
  const select = el('select', { id: 'add-offer', attrs: { 'data-key': 'add-offer' } });
  const fields = el('div', { className: 'add-fields' });
  const error = el('p', { id: 'add-error', className: 'bad-text add-error', hidden: true, attrs: { role: 'alert' } });
  const submit = el('button', { type: 'submit', className: 'button primary', text: 'Add', attrs: { 'data-key': 'add-submit' } });
  const cancel = el('button', {
    type: 'button', className: 'button', text: 'Cancel', attrs: { 'data-key': 'add-cancel' }, on: { click: () => close() },
  });
  const actions = el('div', { className: 'add-actions' }, submit, cancel);
  let offers = [];
  let shown = ''; // the offer, its inputs and the values given them, as drawn
  let current = null; // that offer
  let busy = false; // an add is sent and its answer has not come: the Add button takes no press, and keeps the focus

  const close = () => {
    act.toggle(false);
    toggle.focus();
  };
  select.addEventListener('change', () => act.choose(select.value));
  const form = el('form', {
    id: 'add-form',
    className: 'add-form',
    hidden: true,
    attrs: { 'aria-label': 'Add an object' },
    on: {
      submit: (ev) => {
        ev.preventDefault();
        if (current === null || busy) {
          return;
        }
        const add = { kind: current.kind, variant: current.variant };
        for (const node of fields.querySelectorAll('input, select')) {
          add[node.dataset.input] = node.value;
        }
        act.send(add);
      },
      keydown: (ev) => {
        if (ev.key === 'Escape') {
          ev.preventDefault();
          close();
        }
      },
    },
  },
  el('label', { htmlFor: 'add-offer', text: 'What to add' }), select, fields, error, actions);

  // drawFields draws the inputs of the offer o, each with the value the person gave it, else the one it starts with. A choice may
  // give the name the object is offered with it chosen (a Binding's connection gives the Binding its name): until the person types a
  // name, the name input holds the one the chosen choice gives.
  const drawFields = (o, given) => {
    const valueOf = (input) => (given[input.name] !== undefined ? given[input.name] : input.value);
    let typed = given.name !== undefined;
    let nameControl = null;
    const chosenName = o.inputs.map((input) => nameOf(input, valueOf(input))).find((n) => n !== '');
    fill(fields, o.inputs.map((input) => {
      const id = 'add-input-' + input.name;
      const hintID = id + '-hint';
      const value = input.name === 'name' && !typed && chosenName !== undefined ? chosenName : valueOf(input);
      const attrs = { 'data-key': 'add-input:' + input.name, 'data-input': input.name, 'aria-describedby': input.hint === '' ? false : hintID };
      let control;
      if (input.choices !== null) {
        control = el('select', { id, attrs }, input.choices.map((c) => el('option', { value: c.value, text: c.label, selected: c.value === value })));
      } else {
        control = el('input', {
          id, type: 'text', value, spellcheck: false, attrs: { ...attrs, autocomplete: 'off', autocapitalize: 'none', autocorrect: 'off' },
        });
      }
      if (input.name === 'name') {
        nameControl = control;
      }
      const report = () => {
        act.input(offerKey(o), input.name, control.value);
        const name = nameOf(input, control.value);
        if (input.name === 'name') {
          typed = true;
        } else if (!typed && nameControl !== null && name !== '') {
          nameControl.value = name;
        }
      };
      control.addEventListener(input.choices !== null ? 'change' : 'input', report);
      return el('div', { className: 'add-field' },
        el('label', { htmlFor: id, text: input.label }), control,
        input.hint === '' ? null : el('p', { id: hintID, className: 'hint', text: input.hint }));
    }));
  };

  return {
    toggle,
    form,
    update(st, ui) {
      offers = st.add || [];
      setAttr(toggle, 'aria-expanded', ui.open ? 'true' : 'false');
      setAttr(toggle, 'aria-controls', ui.open ? 'add-form' : false);
      form.hidden = !ui.open;
      const o = offers.find((x) => offerKey(x) === ui.offer) || offers[0] || null;
      const keys = offers.map(offerKey).join('\n');
      if (select.dataset.keys !== keys) {
        fill(select, offers.map((x) => el('option', { value: offerKey(x), text: x.kind + ': ' + x.label })));
        select.dataset.keys = keys;
      }
      current = o;
      if (o === null) {
        fill(fields);
        shown = '';
      } else {
        if (select.value !== offerKey(o)) {
          select.value = offerKey(o);
        }
        // The fields are drawn again when the offer, its inputs or what was given them changes; the page keeps the focus on the
        // control that had it (its data-key), and what the person typed is in values.
        const given = ui.values[offerKey(o)] || {};
        const now = JSON.stringify([offerKey(o), o.inputs, given]);
        if (shown !== now) {
          drawFields(o, given);
          shown = now;
        }
      }
      busy = ui.sending || ui.pending !== null;
      setAttr(submit, 'aria-disabled', busy || o === null ? 'true' : false);
      setText(error, ui.error);
      error.hidden = ui.error === '';
      // A refusal about an input is said under it, whose border is the signal's; any other, over the buttons.
      const about = ui.error === '' || ui.input === '' ? null : fields.querySelector('[data-input="' + ui.input + '"]');
      for (const node of fields.querySelectorAll('[data-input]')) {
        setAttr(node, 'aria-invalid', node === about ? 'true' : false);
        setAttr(node, 'aria-errormessage', node === about ? 'add-error' : false);
      }
      const place = about === null ? actions : about.nextSibling;
      if (error.nextSibling !== place || error.parentNode !== (about === null ? form : about.parentNode)) {
        (about === null ? form : about.parentNode).insertBefore(error, place);
      }
    },
    focusForm(name) {
      const target = name === '' ? select : fields.querySelector('[data-input="' + name + '"]');
      (target || select).focus();
    },
  };
}

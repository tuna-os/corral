// Questions, asked in the page.
//
// The browser's own prompt() and confirm() cannot show a list, a choice, a
// password field or a reason next to the field that is wrong. confirm() also
// opens with OK focused, so a stray Enter answers yes. ask() replaces both.
//
// For something that cannot be undone, use confirmDestroy() in ui/confirm.js:
// it makes the operator type a name.

import { esc } from './dom.js';

let seq = 0;

function fieldMarkup(f, id) {
  const attrs = `id="${id}" name="${esc(f.name)}"${f.hint ? ` aria-describedby="${id}-hint"` : ''}`;
  let control;
  if (f.type === 'select') {
    control = `<select ${attrs}>${f.options.map((o) => {
      const { value, label } = typeof o === 'string' ? { value: o, label: o } : o;
      return `<option value="${esc(value)}"${value === f.value ? ' selected' : ''}>${esc(label)}</option>`;
    }).join('')}</select>`;
  } else if (f.type === 'checks') {
    // More than one answer: a group, so the label of each box is its own.
    return `<fieldset class="ask-checks"${f.hint ? ` aria-describedby="${id}-hint"` : ''}><legend>${esc(f.label)}</legend>
      ${f.options.map((o) => `<label><input type="checkbox" name="${esc(f.name)}" value="${esc(o.value)}"${f.value?.includes(o.value) ? ' checked' : ''}> ${esc(o.label)}</label>`).join('')}
      </fieldset>${f.hint ? `<p class="hint" id="${id}-hint">${esc(f.hint)}</p>` : ''}`;
  } else if (f.type === 'textarea') {
    control = `<textarea ${attrs} rows="5" spellcheck="false">${esc(f.value || '')}</textarea>`;
  } else {
    const list = f.suggestions?.length
      ? `<datalist id="${id}-list">${f.suggestions.map((s) => `<option value="${esc(s)}"></option>`).join('')}</datalist>` : '';
    control = `<input ${attrs} type="${f.type || 'text'}" value="${esc(f.value || '')}"
      placeholder="${esc(f.placeholder || '')}"${f.inputmode ? ` inputmode="${esc(f.inputmode)}"` : ''} autocomplete="${esc(f.autocomplete || 'off')}" spellcheck="false"
      ${list ? `list="${id}-list"` : ''}>${list}`;
  }
  return `<label for="${id}">${esc(f.label)}${control}</label>
    ${f.hint ? `<p class="hint" id="${id}-hint">${esc(f.hint)}</p>` : ''}`;
}

/** The first problem with the answers, as { name, message }, or null. */
export function firstProblem(fields, values) {
  for (const f of fields) {
    if (f.only && !f.only(values)) continue;
    const value = values[f.name];
    if (!value && !f.optional) return { name: f.name, message: `${f.label} is needed.` };
    const message = value && f.check?.(value, values);
    if (message) return { name: f.name, message };
  }
  return null;
}

/**
 * Ask a question. Resolves to an object of answers by field name, or null when
 * the operator cancels. Answers are trimmed, except passwords and long text.
 *
 *   title    the question, naming what it is about
 *   note     optional line about what happens
 *   items    optional names, shown as a list
 *   fields   [{ name, label, type, value, options, suggestions, placeholder,
 *              hint, optional, inputmode, check(value, values) => problem,
 *              only(values) => whether the page shows and checks it }]
 *            The type "checks" has options too, and its answer is a list.
 *   action   the button's text: a verb, never "OK"
 *   danger   the action stops or removes something. Cancel then has the focus.
 */
export function ask({ title, note = '', items = [], fields = [], action, danger = false }) {
  return new Promise((resolve) => {
    const id = `ask-${++seq}`;
    const dlg = document.createElement('dialog');
    dlg.className = 'ask-dialog';
    if (!fields.length && items.length < 8) dlg.dataset.fixedSize = '';
    // A question that asks for long text deserves a size of its own.
    if (fields.some((f) => f.type === 'textarea')) dlg.dataset.sizeKey = 'ask-text';
    dlg.setAttribute('aria-labelledby', `${id}-title`);
    dlg.innerHTML = `<form novalidate>
      <h2 id="${id}-title">${esc(title)}</h2>
      ${items.length ? `<ul class="confirm-items">${items.map((n) => `<li>${esc(n)}</li>`).join('')}</ul>` : ''}
      ${note ? `<p class="confirm-note">${esc(note)}</p>` : ''}
      ${fields.map((f, i) => (f.only ? `<div data-only="${esc(f.name)}">${fieldMarkup(f, `${id}-f${i}`)}</div>` : fieldMarkup(f, `${id}-f${i}`))).join('')}
      <p class="ask-problem" role="alert"></p>
      <div class="dialog-actions">
        <button type="button" class="btn ask-cancel">Cancel</button>
        <button type="submit" class="btn ${danger ? 'danger solid' : 'primary'} ask-go">${esc(action)}</button>
      </div></form>`;
    document.body.appendChild(dlg);

    // Settle once, whichever way the dialog closes, and take it off the page.
    let settled = false;
    const finish = (answer) => {
      if (settled) return;
      settled = true;
      if (dlg.open) dlg.close();
      dlg.remove();
      resolve(answer);
    };
    const control = (name) => dlg.querySelector(`[name="${name}"]`);

    const read = () => Object.fromEntries(fields.map((f) => {
      if (f.type === 'checks') return [f.name, [...dlg.querySelectorAll(`[name="${f.name}"]:checked`)].map((c) => c.value)];
      const raw = control(f.name).value;
      return [f.name, f.type === 'password' || f.type === 'textarea' ? raw : raw.trim()];
    }));
    const some = fields.filter((f) => f.only);
    const show = () => {
      const values = read();
      for (const f of some) dlg.querySelector(`[data-only="${f.name}"]`).hidden = !f.only(values);
    };
    if (some.length) {
      dlg.querySelector('form').addEventListener('change', show);
      show();
    }

    dlg.querySelector('form').onsubmit = (e) => {
      e.preventDefault();
      const values = read();
      const problem = firstProblem(fields, values);
      if (!problem) return finish(values);
      dlg.querySelector('.ask-problem').textContent = problem.message;
      control(problem.name).focus();
    };
    dlg.querySelector('.ask-cancel').onclick = () => finish(null);
    dlg.addEventListener('cancel', () => finish(null));
    // Only a press that also starts on the backdrop: a text selection that
    // ends outside the card must not throw the form away.
    let pressed = null;
    dlg.addEventListener('pointerdown', (e) => { pressed = e.target; });
    dlg.addEventListener('click', (e) => { if (e.target === dlg && pressed === dlg) finish(null); });

    dlg.showModal();
    const first = fields.length ? control(fields[0].name) : dlg.querySelector(danger ? '.ask-cancel' : '.ask-go');
    first.focus();
    if (fields.length) first.select?.();
  });
}

/** A yes or no question. Resolves to a boolean. */
export async function confirmAction(options) {
  return !!(await ask(options));
}

const POWER = {
  stop: { verb: 'Stop', note: 'Anyone who uses it is disconnected.' },
  restart: { verb: 'Restart', note: 'Anyone who uses it is disconnected until it is back.' },
};

/** Ask before a stop or a restart. Any other action goes ahead at once. */
export async function confirmPower(act, name) {
  const p = POWER[act];
  if (!p) return true;
  return confirmAction({ title: `${p.verb} ${name}?`, note: p.note, action: p.verb, danger: true });
}

/** A check for a disk or memory size such as 10Gi, for a field. */
export function sizeProblem(value) {
  return /^\d+(\.\d+)?\s?([KMGT]i?B?)?$/i.test(value) ? '' : 'Enter a size such as 10Gi.';
}

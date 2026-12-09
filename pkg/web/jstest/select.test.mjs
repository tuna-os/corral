// Unit tests for setOptions (pkg/web/static/ui/select.js): a context menu's
// "Create VM from …" must open the dialog on the source it named, which only
// works when the choice is applied after the server's options arrive.
//
//   just test-js        (node --test pkg/web/jstest/*.test.mjs)

import assert from 'node:assert/strict';
import { describe, test } from 'node:test';

import { setOptions } from '../static/ui/select.js';

// A <select> that does what a browser's does with the parts setOptions uses:
// assigning innerHTML replaces the options and selects the first, and a value
// that matches no option selects nothing.
function fakeSelect() {
  let options = [];
  let value = '';
  return {
    get options() { return options; },
    get value() { return value; },
    set value(v) { value = options.some((o) => o.value === v) ? v : ''; },
    set innerHTML(html) {
      options = [...html.matchAll(/<option value="([^"]*)"/g)].map((m) => ({ value: m[1] }));
      value = options[0]?.value ?? '';
    },
  };
}

const opts = (...names) => names.map((n) => `<option value="${n}">${n}</option>`).join('');

describe('setOptions', () => {
  test('selects the wanted option once the options exist', () => {
    const sel = fakeSelect();
    setOptions(sel, opts('disk-a', 'disk-b', 'disk-c'), 'disk-b');
    assert.equal(sel.value, 'disk-b');
  });

  test('a value set before the options arrive is lost, which is the bug it avoids', () => {
    const sel = fakeSelect();
    sel.value = 'disk-b';
    sel.innerHTML = opts('disk-a', 'disk-b');
    assert.equal(sel.value, 'disk-a');
  });

  test('leaves the first option chosen when nothing, or an unknown name, is wanted', () => {
    const sel = fakeSelect();
    setOptions(sel, opts('ubuntu', 'fedora'));
    assert.equal(sel.value, 'ubuntu');
    setOptions(sel, opts('ubuntu', 'fedora'), 'gone');
    assert.equal(sel.value, 'ubuntu');
  });
});

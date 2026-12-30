// The form with the settings of a pool (static/vdi.js).

import assert from 'node:assert/strict';
import { test } from 'node:test';

import './dom-stub.mjs';
import { firstProblem } from '../static/ui/ask.js';
import {
  canEditPool, opensPool, poolEdit, poolFields, vdiSettingsURL,
} from '../static/vdi.js';

const open = {
  version: 'v1', description: '', everybody: true, allow: [], rulesOff: [], idle: '', disconnectGrace: '',
};
const closed = { ...open, everybody: false, allow: ['ana', 'group:design'] };
const answers = (form, change = {}) => ({
  ...Object.fromEntries(poolFields(form).map((f) => [f.name, f.value])), ...change,
});
const problem = (form, change) => firstProblem(poolFields(form), answers(form, change))?.name;

test('only an admin gets the form, and only for VM pools', () => {
  assert.equal(canEditPool({ kind: 'vm' }, { admin: true }), true);
  assert.equal(canEditPool({ kind: 'ct' }, { admin: true }), false);
  assert.equal(canEditPool({ kind: 'vm' }, { admin: false }), false);
  assert.equal(canEditPool({ kind: 'vm' }, undefined), false);
  assert.equal(vdiSettingsURL('vm/desks/design'), '/api/vdi/pools/vm/desks/design/settings');
});

test('a form that nobody changed goes back as it came', () => {
  assert.deepEqual(poolEdit(open, answers(open)), open);
  assert.deepEqual(poolEdit(closed, answers(closed)), closed);
});

test('who may use the pool is never a guess', () => {
  assert.equal(problem(open), undefined);
  assert.equal(problem(open, { who: 'list', allow: ' \n' }), 'who');
  assert.equal(problem(open, { allow: 'ana' }), 'who', 'names in a pool that stays open');
  assert.equal(problem(closed, { who: 'everybody' }), undefined, 'the page asks once more');
  assert.equal(opensPool(closed, poolEdit(closed, answers(closed, { who: 'everybody' }))), true);
  assert.equal(opensPool(closed, poolEdit(closed, answers(closed, { allow: 'ben' }))), false);
  assert.equal(opensPool(open, open), false);
  assert.deepEqual(poolEdit(closed, answers(closed, { allow: ' ana \n\nben\n' })).allow, ['ana', 'ben']);
});

test('times', () => {
  for (const ok of ['', '0', '30m', '1h30m', '1.5h']) assert.equal(problem(open, { idle: ok }), undefined, ok);
  for (const bad of ['30', 'soon', '-1h', '1 day']) assert.equal(problem(open, { disconnectGrace: bad }), 'disconnectGrace', bad);
});

// The form with the settings of a pool (static/vdi.js).

import assert from 'node:assert/strict';
import { test } from 'node:test';

import './dom-stub.mjs';
import { firstProblem } from '../static/ui/ask.js';
import {
  canEditPool, canGiveImage, imageFields, imageProblem, imageText, newImage, opensPool, poolEdit, poolFields, poolSize, sizeFields, startImage, vdiSettingsURL, vdiSizeURL,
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

test('the size: a fixed pool begins with its own number, and only numbers that go together are sent', () => {
  const fixed = {
    version: 'v1', fixed: true, min: 0, max: 0, ready: 0, busy: '', busyMin: 0,
  };
  const fill = (form, change = {}) => ({ ...Object.fromEntries(sizeFields(form, 4).map((f) => [f.name, f.value])), ...change });
  const bad = (form, change) => firstProblem(sizeFields(form, 4), fill(form, change))?.name;
  assert.equal(vdiSizeURL('vm/desks/design'), '/api/vdi/pools/vm/desks/design/size');
  assert.deepEqual(poolSize(fixed, fill(fixed)), fixed);
  const rule = poolSize(fixed, fill(fixed, { how: 'demand', max: '9' }));
  assert.deepEqual(rule, {
    version: 'v1', fixed: false, min: 1, max: 9, ready: 1, busy: '', busyMin: 0,
  });
  assert.deepEqual(poolSize(rule, fill(rule)), rule, 'a form that nobody changed goes back as it came');
  assert.equal(sizeFields(fixed, 4).find((f) => f.name === 'max').value, '4');

  assert.equal(bad(rule), undefined);
  assert.equal(bad(rule, { min: '0' }), 'min');
  assert.equal(bad(rule, { max: '0' }), 'max');
  assert.equal(bad(rule, { max: 'many' }), 'max');
  assert.equal(bad(rule, { ready: '10' }), 'ready');
  assert.equal(bad(rule, { busyMin: '3' }), 'busyMin');
  assert.equal(bad(rule, { busyMin: '3', busy: 'daily 07:00-10:00 UTC' }), undefined);
  assert.equal(bad(rule, { busy: 'daily 07:00-10:00 UTC' }), 'busy');
  assert.equal(bad(rule, { how: 'fixed', max: 'many' }), undefined, 'the numbers of a fixed pool mean nothing');
});

test('a new image is for ephemeral pools, and comes from an image or a template', () => {
  const pool = { kind: 'vm', mode: 'ephemeral' };
  assert.equal(canGiveImage(pool, { admin: true }), true);
  assert.equal(canGiveImage(pool, {}), false);
  assert.equal(canGiveImage({ ...pool, mode: 'persistent' }, { admin: true }), false);

  const now = { template: 'desk-golden', image: 'ghcr.io/a/b', canBuild: true };
  const fill = (shown, n, change) => ({ ...Object.fromEntries(imageFields(shown, n).map((f) => [f.name, f.value])), ...change });
  const first = startImage(now);
  assert.deepEqual(newImage(fill(first, now)), { image: 'ghcr.io/a/b', from: '', try: true });
  assert.equal(firstProblem(imageFields(first, now), fill(first, now)), null, 'the template is not asked for');
  assert.deepEqual(newImage(fill(first, now, { how: 'template', from: 'new', try: 'no' })), { image: '', from: 'new', try: false });

  // A server that cannot build does not offer it.
  const lean = { ...now, canBuild: false };
  assert.deepEqual(imageFields(first, lean).map((f) => f.name), ['from', 'try']);
  assert.equal(firstProblem(imageFields(first, lean), fill(first, lean))?.name, 'from');
  assert.deepEqual(newImage(fill(first, lean, { from: 'new' })), { image: '', from: 'new', try: true });
});

test('the row of a pool says how far its new image is', () => {
  assert.equal(imageText({}), '');
  assert.equal(imageText({ newImage: { step: 'building', template: 'desk-golden-2' } }), 'Building a new image: desk-golden-2');
  const stopped = { step: 'giving', template: 'desk-golden-2', error: 'no room' };
  assert.equal(imageText({ newImage: stopped }), '');
  assert.match(imageProblem({ newImage: stopped }), /no room/);
  // It goes on with the template that is ready, but not with one that did not come up.
  assert.equal(startImage({ image: 'a' }, stopped).from, 'desk-golden-2');
  assert.deepEqual(startImage({ image: 'a' }, { ...stopped, step: 'trying' }), { image: 'a', from: '', try: true });
});

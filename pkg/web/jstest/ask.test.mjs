// The rules behind the shared dialogs and tabs (static/ui/ask.js, ui/tabs.js).

import assert from 'node:assert/strict';
import { test } from 'node:test';

import './dom-stub.mjs';
import { confirmPower, firstProblem, sizeProblem } from '../static/ui/ask.js';
import { tabForKey } from '../static/ui/tabs.js';

test('the first empty field that is needed is the problem', () => {
  const fields = [{ name: 'a', label: 'Name', optional: true }, { name: 'b', label: 'Size' }];
  assert.deepEqual(firstProblem(fields, { a: '', b: '' }), { name: 'b', message: 'Size is needed.' });
  assert.equal(firstProblem(fields, { a: '', b: '1Gi' }), null);
});

test('a check runs on an answer, and not on an empty optional field', () => {
  const fields = [{ name: 'size', label: 'Size', optional: true, check: sizeProblem }];
  assert.equal(firstProblem(fields, { size: '' }), null);
  assert.match(firstProblem(fields, { size: 'big' }).message, /10Gi/);
});

test('sizes', () => {
  for (const ok of ['10Gi', '512Mi', '1.5Ti', '20G', '1024']) assert.equal(sizeProblem(ok), '', ok);
  for (const bad of ['big', 'Gi', '10 apples', '-1Gi']) assert.notEqual(sizeProblem(bad), '', bad);
});

test('a start is never held up by a question', async () => {
  assert.equal(await confirmPower('start', 'web'), true);
});

test('arrow keys go round the tabs', () => {
  assert.equal(tabForKey('ArrowRight', 2, 3), 0);
  assert.equal(tabForKey('ArrowLeft', 0, 3), 2);
  assert.equal(tabForKey('Home', 2, 3), 0);
  assert.equal(tabForKey('End', 0, 3), 2);
  assert.equal(tabForKey('a', 0, 3), -1);
});

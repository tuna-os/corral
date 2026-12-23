// The settings of this browser, their file, and the size of a dialog.

import assert from 'node:assert/strict';
import { beforeEach, test } from 'node:test';

import './storage-stub.mjs';
import './dom-stub.mjs';
import { fitPlace, fitSize, MIN } from '../static/ui/dialogs.js';
import { exportSettings, forgetSettings, importSettings, parseSettings, pref } from '../static/ui/prefs.js';

beforeEach(() => localStorage.clear());

test('a value that this build does not know falls back to the default', () => {
  assert.equal(pref('release'), 'ctrl-alt');
  localStorage.setItem('corral.console.release', 'right-ctrl');
  assert.equal(pref('release'), 'right-ctrl');
  localStorage.setItem('corral.console.release', 'both-feet');
  assert.equal(pref('release'), 'ctrl-alt');
});

test('settings go out to a file and come back, and leave the rest alone', () => {
  localStorage.setItem('corral.theme', 'dark');
  localStorage.setItem('corral-tree-view', 'pool');
  localStorage.setItem('someone-else', 'x');
  const file = exportSettings();
  assert.ok(!file.includes('someone-else'));
  forgetSettings();
  assert.equal(localStorage.getItem('corral.theme'), null);
  assert.equal(localStorage.getItem('someone-else'), 'x');
  assert.equal(importSettings(file), 2);
  assert.equal(localStorage.getItem('corral-tree-view'), 'pool');
});

test('a file that is something else is refused, and foreign keys are dropped', () => {
  assert.throws(() => parseSettings('{'), /not valid JSON/);
  assert.throws(() => parseSettings('{"settings":{}}'), /not a Corral settings file/);
  assert.throws(() => parseSettings('{"corralSettings":1,"settings":{"token":"x"}}'), /no settings/);
  assert.deepEqual(parseSettings('{"corralSettings":1,"settings":{"corral.theme":"dark","token":"x","corral.a":1}}'), [['corral.theme', 'dark']]);
});

test('a dialog stays within the window and never gets too small', () => {
  const view = { w: 1000, h: 700 };
  assert.deepEqual(fitSize({ w: 5000, h: 5000 }, view), { w: 984, h: 684 });
  assert.deepEqual(fitSize({ w: 10, h: 10 }, view), { w: MIN.w, h: MIN.h });
  assert.deepEqual(fitPlace({ x: -50, y: 9000 }, { w: 400, h: 300 }, view), { x: 8, y: 392 });
});

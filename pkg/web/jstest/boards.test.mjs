// Named dashboards, their file, and how they flow on a tablet.

import assert from 'node:assert/strict';
import { beforeEach, test } from 'node:test';

import './storage-stub.mjs';
import {
  addBoard, boardFile, boards, currentBoard, deleteBoard, loadDensity, loadLayout, parseBoard,
  renameBoard, saveLayout, setCurrentBoard, twoUp,
} from '../static/ui/boards.js';

beforeEach(() => localStorage.clear());
const at = (id, x, y, w, h = 2) => ({ id, x, y, w, h });

test('the default dashboard keeps the storage key from before there were several', () => {
  localStorage.setItem('corral.dashboard.datacenter', JSON.stringify([at('cpu', 0, 0, 4)]));
  assert.deepEqual(boards('datacenter'), [{ id: 'default', name: 'Default' }]);
  assert.equal(loadLayout('datacenter', currentBoard('datacenter'))[0].id, 'cpu');
});

test('a new dashboard shows at once, and an empty one stays empty', () => {
  const id = addBoard('dc', 'Mine', { layout: [], density: 'compact' });
  assert.equal(currentBoard('dc'), id);
  assert.deepEqual(loadLayout('dc', id), []);
  assert.equal(loadDensity('dc', id), 'compact');
  renameBoard('dc', id, 'Ours');
  assert.deepEqual(boards('dc').map((b) => b.name), ['Default', 'Ours']);
});

test('deleting one takes its layout along, and the last one stays', () => {
  const id = addBoard('dc', 'Mine', { layout: [at('a', 0, 0, 4)] });
  deleteBoard('dc', id);
  assert.equal(loadLayout('dc', id), null);
  assert.equal(currentBoard('dc'), 'default');
  deleteBoard('dc', 'default');
  assert.equal(boards('dc').length, 1);
});

test('a stored choice of a dashboard that is gone falls back to the first', () => {
  setCurrentBoard('dc', 'nope');
  assert.equal(currentBoard('dc'), 'default');
});

test('a dashboard survives the trip through its file', () => {
  const layout = [at('cpu', 0, 0, 4), { ...at('guests-1', 4, 0, 4), type: 'guests', opts: { state: 'failed' } }];
  const id = addBoard('dc', 'Trouble', { layout, density: 'roomy' });
  const got = parseBoard(boardFile('dc', id, []), () => true);
  assert.deepEqual(got, { name: 'Trouble', density: 'roomy', layout, missing: 0 });
});

test('a file from elsewhere brings in nothing but places and text', () => {
  const file = (layout) => JSON.stringify({ corralDashboard: 1, layout });
  const known = (t) => t === 'note' || t === 'cpu';
  const got = parseBoard(file([
    { ...at('n', 0, 0, 4), type: 'note', opts: { text: 'hi', on: { click: 1 } }, extra: '<img>' },
    at('cpu', 0, 0, 40), // wider than the grid
    { ...at('n', 1, 1, 2), type: 'note' }, // the same id again
    at('other', 0, 0, 4),
    null,
  ]), known);
  assert.deepEqual(got.layout, [{ ...at('n', 0, 0, 4), type: 'note', opts: { text: 'hi' } }]);
  assert.equal(got.missing, 1);
  assert.throws(() => parseBoard('nonsense', known), /not valid JSON/);
  assert.throws(() => parseBoard('{"a":1}', known), /not a Corral dashboard/);
  assert.throws(() => parseBoard(file([at('other', 0, 0, 4)]), known), /none of the widgets/);
});

test('on a tablet two widgets share a row and none leaves a hole', () => {
  const spans = (l) => twoUp(l).map((p) => `${p.id}${p.span}`).join(' ');
  assert.equal(spans([at('b', 6, 0, 6), at('a', 0, 0, 6)]), 'a1 b1');
  assert.equal(spans([at('a', 0, 0, 4), at('b', 4, 0, 4), at('c', 8, 0, 4)]), 'a1 b1 c2');
  assert.equal(spans([at('a', 0, 0, 4), at('wide', 0, 2, 12), at('b', 0, 4, 4)]), 'a2 wide2 b2');
});

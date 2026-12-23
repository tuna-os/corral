// The reserved chords of a console: R1 to R6 of docs/client-gestures.md.

import assert from 'node:assert/strict';
import { test } from 'node:test';

import { chordWatcher } from '../static/console/chords.js';

// Play keys as [code, 'down' | 'up'] and return what each one led to.
function play(keys, options) {
  const w = chordWatcher(options);
  const held = new Set();
  return keys.map(([code, way]) => {
    if (way === 'down') held.add(code); else held.delete(code);
    const has = (name) => [...held].some((c) => c.startsWith(name));
    return w[way]({ code, ctrlKey: has('Control'), altKey: has('Alt'), shiftKey: has('Shift'), metaKey: has('Meta') });
  }).filter(Boolean);
}
const down = (code) => [code, 'down'];
const up = (code) => [code, 'up'];
const CA = [down('ControlLeft'), down('AltLeft')];

test('left Ctrl and left Alt let go once both are up', () => {
  assert.deepEqual(play([...CA, up('AltLeft')]), []);
  assert.deepEqual(play([...CA, up('AltLeft'), up('ControlLeft')]), ['release']);
});

test('Ctrl+Alt+F2 goes to the guest and does not let go', () => {
  assert.deepEqual(play([...CA, down('F2'), up('F2'), up('AltLeft'), up('ControlLeft')]), []);
});

test('AltGr, which Windows sends as left Ctrl and right Alt, does nothing', () => {
  assert.deepEqual(play([down('ControlLeft'), down('AltRight'), up('AltRight'), up('ControlLeft')]), []);
  assert.deepEqual(play([down('ControlLeft'), down('AltRight'), down('Enter')]), []);
});

test('Ctrl+Alt+Enter and Ctrl+Alt+End are taken, and do not let go after', () => {
  assert.deepEqual(play([...CA, down('Enter'), up('Enter'), up('AltLeft'), up('ControlLeft')]), ['fullscreen']);
  assert.deepEqual(play([...CA, down('End'), up('End'), up('AltLeft'), up('ControlLeft')]), ['cad']);
});

test('a click while the keys are down is a guest chord', () => {
  const w = chordWatcher();
  w.down({ code: 'ControlLeft', ctrlKey: true });
  w.down({ code: 'AltLeft', ctrlKey: true, altKey: true });
  w.spoil();
  w.up({ code: 'AltLeft' });
  assert.equal(w.up({ code: 'ControlLeft' }), null);
});

test('Control+Command+F is full screen on a Mac only', () => {
  const keys = [down('ControlLeft'), down('MetaLeft'), down('KeyF')];
  assert.deepEqual(play(keys, { mac: true }), ['fullscreen']);
  assert.deepEqual(play(keys), []);
});

test('R8: another way to let go can be chosen, and the first then goes to the guest', () => {
  const right = { release: 'right-ctrl' };
  assert.deepEqual(play([down('ControlRight'), up('ControlRight')], right), ['release']);
  assert.deepEqual(play([down('ControlRight'), down('KeyC'), up('KeyC'), up('ControlRight')], right), []);
  assert.deepEqual(play([...CA, up('AltLeft'), up('ControlLeft')], right), []);
  const three = { release: 'ctrl-alt-shift' };
  assert.deepEqual(play([...CA, up('AltLeft'), up('ControlLeft')], three), []);
  assert.deepEqual(play([...CA, down('ShiftLeft'), up('ShiftLeft'), up('AltLeft'), up('ControlLeft')], three), ['release']);
});

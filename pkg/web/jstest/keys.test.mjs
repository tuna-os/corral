// The key bar and the touch keyboard: T10 and T11 of docs/client-gestures.md.

import assert from 'node:assert/strict';
import { test } from 'node:test';

import { terminalKey, terminalText, typed } from '../static/console/keys.js';

test('named keys send what a terminal sends', () => {
  assert.equal(terminalKey('esc'), '\x1b');
  assert.equal(terminalKey('backspace'), '\x7f');
  assert.equal(terminalKey('up'), '\x1b[A');
  assert.equal(terminalKey('up', {}, { application: true }), '\x1bOA');
  assert.equal(terminalKey('del'), '\x1b[3~');
  assert.equal(terminalKey('f1'), '\x1bOP');
  assert.equal(terminalKey('f12'), '\x1b[24~');
});

test('and with a modifier, the longer form', () => {
  assert.equal(terminalKey('right', { ctrl: true }), '\x1b[1;5C');
  assert.equal(terminalKey('f1', { shift: true }), '\x1b[1;2P');
  assert.equal(terminalKey('f5', { ctrl: true }), '\x1b[15;5~');
  assert.equal(terminalKey('tab', { shift: true }), '\x1b[Z');
});

test('Ctrl and Alt held on the bar change the next character', () => {
  assert.equal(terminalText('c', { ctrl: true }), '\x03');
  assert.equal(terminalText('[', { ctrl: true }), '\x1b');
  assert.equal(terminalText('x', { alt: true }), '\x1bx');
  assert.equal(terminalText('ls\n', { ctrl: true }), 'ls\n');
  assert.equal(terminalText('é'), 'é');
});

test('a correction is Backspaces and then the new text', () => {
  assert.deepEqual(typed('', 'l'), { back: 0, text: 'l' });
  assert.deepEqual(typed('teh', 'the'), { back: 2, text: 'he' });
  assert.deepEqual(typed('abc', 'ab'), { back: 1, text: '' });
  assert.deepEqual(typed('a😀', 'a'), { back: 1, text: '' });
});

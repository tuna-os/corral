// Unit tests for the page of a person, /desk (static/ui/desk.js, static/content/desk.js).

import './dom-stub.mjs';

import assert from 'node:assert/strict';
import { afterEach, describe, test } from 'node:test';

import { deskMarkup, opensItself, otherPools } from '../static/content/desk.js';
import { allowed, home, onDesk } from '../static/ui/desk.js';

const at = (pathname) => { globalThis.location = { pathname }; };
afterEach(() => { delete globalThis.location; });

describe('what the page may show', () => {
  test('on /desk, the desktops and their screens only', () => {
    at('/desk');
    assert.equal(onDesk(), true);
    assert.deepEqual(home(), { type: 'desktops' });
    for (const type of ['dc', 'node', 'storage', 'settings']) assert.deepEqual(allowed({ type }), { type: 'desktops' });
    const vm = { type: 'vm', key: '//desks/office-1' };
    assert.equal(allowed(vm), vm);
  });
  test('elsewhere, everything', () => {
    for (const path of ['/', '/desks', '/console/ns/desk']) {
      at(path);
      assert.equal(onDesk(), false);
      assert.deepEqual(home(), { type: 'dc' });
      assert.deepEqual(allowed({ type: 'node', name: 'n1' }), { type: 'node', name: 'n1' });
    }
  });
});

const desk = (over = {}) => ({ id: 'vm/desks/office-1', kind: 'vm', namespace: 'desks', member: 'office-1', pool: 'office', running: true, phase: 'Running', ...over });
const pool = (over = {}) => ({ id: 'vm/desks/office', kind: 'vm', namespace: 'desks', name: 'office', mode: 'persistent', free: 1, members: 2, ...over });
const show = (over) => deskMarkup({ mine: [], pools: [], ...over });

describe('the cards', () => {
  test('a pool where the person has a desktop is not offered again', () => {
    const lab = pool({ id: 'vm/desks/lab', name: 'lab' });
    const elsewhere = pool({ id: 'vm/other/office', namespace: 'other' });
    assert.deepEqual(otherPools([pool(), lab, elsewhere], [desk()]), [lab, elsewhere]);
  });
  test('a desktop that is on or off can be opened', () => {
    for (const running of [true, false]) assert.match(show({ mine: [desk({ running })] }), /data-vdi-open="vm\/desks\/office-1" >Open/);
  });
  test('one that starts says so, and cannot be opened twice', () => {
    const html = show({ mine: [desk({ running: false })], opening: 'vm/desks/office-1' });
    assert.match(html, /opens here by itself/);
    assert.match(html, /data-vdi-open="[^"]+" disabled/);
  });
  test('one that updates or that the person may not open has no Open', () => {
    for (const over of [{ updating: true }, { accessError: 'you are not on the list' }]) {
      const html = show({ mine: [desk(over)] });
      assert.doesNotMatch(html, /data-vdi-open/);
      assert.match(html, /data-vdi-release/);
    }
    assert.match(show({ mine: [desk({ accessError: 'you are not on the list' })] }), /you are not on the list/);
  });
  test('one that keeps the files of its person cannot be given back', () => {
    assert.match(show({ mine: [desk({ release: 'yes' })] }), /Give it back/);
    assert.doesNotMatch(show({ mine: [desk({ release: 'no' })] }), /Give it back/);
  });
  test('the only desktop opens by itself, unless there is something to read', () => {
    for (const running of [true, false]) assert.equal(opensItself([desk({ running })])?.member, 'office-1');
    assert.equal(opensItself([]), null);
    assert.equal(opensItself([desk(), desk({ id: 'vm/desks/lab-1' })]), null);
    for (const over of [{ updating: true }, { updateReady: 'v2' }, { accessError: 'x' }, { waiting: true }, { startError: 'x' }]) {
      assert.equal(opensItself([desk(over)]), null, JSON.stringify(over));
    }
  });
  test('an update that waits is offered', () => {
    assert.match(show({ mine: [desk({ updateReady: true })] }), /data-vdi-update/);
    assert.doesNotMatch(show({ mine: [desk()] }), /data-vdi-update/);
  });
  test('a pool with nothing free, one that makes a desktop, and none at all', () => {
    assert.match(show({ pools: [pool({ free: 0 })] }), /disabled>None is free now/);
    assert.match(show({ pools: [pool()], waitFor: () => 'nearly there' }), /being made/);
    assert.match(show({}), /no desktop for you yet/);
  });
  test('names are text', () => {
    assert.doesNotMatch(show({ mine: [desk({ member: '<img src=x>' })], pools: [pool({ name: '<b>x</b>' })] }), /<img|<b>x/);
  });
});

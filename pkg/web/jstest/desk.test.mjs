// Unit tests for the page of a person, /desk (static/ui/desk.js, static/content/desk.js).

import './dom-stub.mjs';

import assert from 'node:assert/strict';
import { afterEach, describe, test } from 'node:test';

import { autoOpener, deskMarkup, otherPools } from '../static/content/desk.js';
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

describe('the only desktop opens by itself', () => {
  const first = (mine, hash = '') => autoOpener(hash)(mine);
  test('when it runs, and when it must start first', () => {
    for (const over of [{}, { running: false }, { running: false, waiting: true }, { updateReady: true }, { updateReady: true, updateBy: '2999-01-01T00:00:00Z' }]) {
      const d = desk(over);
      assert.equal(first([d]), d);
    }
  });
  test('once after the page loads', () => {
    const open = autoOpener('');
    assert.ok(open([desk()]));
    assert.equal(open([desk()]), null);
  });
  test('not when the person comes back: the address then names a screen', () => {
    for (const hash of ['#sel=desktops', '#sel=vm://desks/office-1&tab=rdp']) assert.equal(first([desk()], hash), null);
  });
  test('not while it updates, or when the person may not open it', () => {
    for (const over of [{ updating: true }, { updateReady: true, updateAccepted: true }, { updateReady: true, updateBy: '2020-01-01T00:00:00Z' }, { accessError: 'you are not on the list' }]) {
      assert.equal(first([desk(over)]), null);
    }
  });
  test('not with two, and none is claimed or opened later with none', () => {
    assert.equal(first([desk(), desk({ id: 'vm/desks/lab-1' })]), null);
    const open = autoOpener('');
    assert.equal(open([]), null);
    assert.equal(open([desk()]), null);
  });
});

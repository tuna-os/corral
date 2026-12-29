// The Desktops screen says who may use a pool, and a person who left the group
// can only give the desktop back.

import { request, requests } from './page-stub.mjs';

import assert from 'node:assert/strict';
import { beforeEach, describe, test } from 'node:test';

import '../static/content/desktops.js';
import { desktopMenuItems } from '../static/menus.js';
import { state } from '../static/state.js';
import { capabilities } from '../static/ui/capabilities.js';
import { $ } from '../static/ui/dom.js';

const main = $('#content');
const render = capabilities().find((c) => c.name === 'vdi').screens.desktops;
const pool = { id: 'vm/a/desk', kind: 'vm', namespace: 'a', name: 'desk', mode: 'persistent', members: 2, free: 1 };
const desktop = { id: 'vm/a/desk-1', kind: 'vm', namespace: 'a', pool: 'desk', member: 'desk-1', phase: 'Running', running: true, updateReady: 'v2' };

async function draw(pools, mine) {
  const drawn = render(main);
  await Promise.all([request('/api/vdi/pools').answer(pools), request('/api/vdi/desktops').answer(mine)]);
  await drawn;
}
beforeEach(() => {
  requests.length = 0;
  state.me = { login: 'bob', admin: false }; // an admin also asks for the desktops of others
});

describe('the Desktops screen', () => {
  test('says that a pool is open, or for whom it is', async () => {
    await draw([{ ...pool, open: true }, { ...pool, id: 'vm/a/lab', name: 'lab', open: false, allow: ['group:design'] }], []);
    const text = $('#vdi-pools').textContent;
    assert.match(text, /everybody who signs in/);
    assert.match(text, /group:design and admins/);
  });

  test('says nothing about pools that the server left out', async () => {
    await draw([], []);
    assert.match($('#vdi-pools').textContent, /no pool that you may use/);
  });

  test('offers only the release to a person who left the group', async () => {
    await draw([], [{ ...desktop, accessError: 'ask an admin' }]);
    assert.equal(main.querySelectorAll('[data-vdi-connect]').length, 0);
    assert.equal(main.querySelectorAll('[data-vdi-update]').length, 0);
    assert.equal(main.querySelectorAll('[data-vdi-release]').length, 1);
    const enabled = desktopMenuItems({ ...desktop, accessError: 'ask an admin' }).filter((i) => !i.disabled);
    assert.deepEqual(enabled.map((i) => i.label), ['Release desktop']);

    await draw([], [{ ...desktop, updating: true }]);
    assert.equal(main.querySelectorAll('[data-vdi-connect], [data-vdi-start], [data-vdi-update]').length, 0);
    assert.match(main.textContent, /updating while nobody uses it/);
    assert.deepEqual(desktopMenuItems({ ...desktop, updating: true }).filter((i) => !i.disabled).map((i) => i.label), ['Release desktop']);

    await draw([], [desktop]);
    assert.equal(main.querySelectorAll('[data-vdi-connect]').length, 1);
    assert.equal(desktopMenuItems(desktop).length, 3);
  });

  test('offers no release of a desktop that keeps the files of its person', async () => {
    const kept = { ...desktop, release: 'no' };
    await draw([], [kept]);
    assert.equal(main.querySelectorAll('[data-vdi-connect]').length, 1);
    assert.equal(main.querySelectorAll('[data-vdi-release]').length, 0);
    assert.ok(!desktopMenuItems(kept).some((i) => /elease|back/.test(i.label)));
    assert.ok(desktopMenuItems({ ...desktop, release: 'wipe' }).some((i) => /Take the desktop back/.test(i.label)));
  });
});

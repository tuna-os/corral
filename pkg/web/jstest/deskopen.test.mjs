// /desk opens the only desktop by itself: what renderDesk asks the server for
// (static/content/desktops.js). The pick itself is in desk.test.mjs.

import { request, requests } from './page-stub.mjs';

import assert from 'node:assert/strict';
import { beforeEach, describe, test } from 'node:test';

import { state } from '../static/state.js';
import { capabilities } from '../static/ui/capabilities.js';
import { $ } from '../static/ui/dom.js';

const main = $('#content');
const url = '/api/vdi/desktops/vm/a/desk-1';
const desktop = (over = {}) => ({ id: 'vm/a/desk-1', kind: 'vm', namespace: 'a', pool: 'desk', member: 'desk-1', phase: 'Running', running: true, ...over });
const stopped = desktop({ phase: 'Stopped', running: false });

// The page decides once per load, so each case loads the screen anew.
let loads = 0;
async function load(hash = '') {
  location.pathname = '/desk';
  location.hash = hash;
  await import(`../static/content/desktops.js?load=${++loads}`);
  const vdi = capabilities().filter((c) => c.name === 'vdi').at(-1);
  // One draw, as the app makes it: the poll loads the desktops, then draws.
  return async (mine) => {
    state.selected = { type: 'desktops' };
    const polled = vdi.load();
    await request('/api/vdi/desktops').answer(mine);
    await polled;
    const drawn = vdi.screens.desktops(main);
    await Promise.all([request('/api/vdi/pools').answer([]), request('/api/vdi/desktops').answer(mine)]);
    await drawn;
  };
}

// The start, connect and claim requests since the last call. A start is
// answered; the others stay open.
async function asked() {
  const found = requests.filter((r) => /\/(start|connect|claim)$/.test(r.path));
  requests.length = 0;
  for (const r of found) if (r.path.endsWith('/start')) await r.answer(stopped);
  requests.length = 0; // the refresh after a start
  return found.map((r) => `${r.method} ${r.path}`);
}

beforeEach(() => {
  requests.length = 0;
  state.me = { login: 'bob', admin: false };
});

describe('/desk opens the only desktop', () => {
  test('a stopped one is started, and opened when it runs', async () => {
    const draw = await load();
    await draw([stopped]);
    assert.deepEqual(await asked(), [`POST ${url}/start`]);
    await draw([stopped]);
    assert.deepEqual(await asked(), []);
    await draw([desktop()]);
    assert.deepEqual(await asked(), [`GET ${url}/connect`]);
    await draw([desktop()]); // the person comes back to the page
    await draw([stopped]);
    assert.deepEqual(await asked(), []);
  });

  test('a waiting one is opened when it runs, without a second start', async () => {
    const draw = await load();
    await draw([desktop({ phase: 'Scheduling', running: false, waiting: true })]);
    assert.deepEqual(await asked(), []);
    assert.match(main.textContent, /Waiting for a machine/);
    await draw([desktop()]);
    assert.deepEqual(await asked(), [`GET ${url}/connect`]);
  });

  test('a running one is opened once', async () => {
    const draw = await load();
    await draw([desktop()]);
    assert.deepEqual(await asked(), [`GET ${url}/connect`]);
    await draw([desktop()]);
    await draw([stopped]);
    assert.deepEqual(await asked(), []);
  });

  test('nothing for two, none, an update that is due, or a load that is a return', async () => {
    const cases = [
      [[desktop(), desktop({ id: 'vm/a/desk-2', member: 'desk-2' })]],
      [[]],
      [[desktop({ updateReady: 'v2', updateBy: '2020-01-01T00:00:00Z' })]],
      [[stopped], '#sel=desktops'],
    ];
    for (const [mine, hash] of cases) {
      const draw = await load(hash);
      await draw(mine);
      await draw(mine);
      assert.deepEqual(await asked(), []);
    }
  });
});

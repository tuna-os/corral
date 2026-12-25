// Unit tests for what the dashboard's RDP console (pkg/web/static/console.js)
// does when a session of the integrated display ends: it connects again only
// after a live migration, and only while the operator still waits for it.

import { request, requests, settle } from './page-stub.mjs';

import assert from 'node:assert/strict';
import { beforeEach, describe, test } from 'node:test';

import { connectRDP, disconnectConsoles } from '../static/console.js';
import { state } from '../static/state.js';
import { $ } from '../static/ui/dom.js';

const vm = {
  name: 'desk', namespace: 'vms', context: 'prod', backend: 'kubevirt',
  status: 'Running', running: true, integratedDisplay: true,
};
const URL_RDP = '/api/vms/vms/desk/rdp?context=prod';

let sessions; // the onEnd of every session that was opened
let waiting; // the waits that did not end yet
const open = async (_screen, _vm, { onEnd }) => {
  sessions.push(onEnd);
  return { focus() {}, close() {}, ctrlAltDel() {} };
};
const wait = () => new Promise((resolve) => { waiting.push(resolve); });

/** Opens a console whose display is in `pod`, and ends its session. */
async function endedSession(pod = 'pod-a') {
  await connectRDP(vm, $('#content'), { open, wait });
  await request(URL_RDP).answer({ open: true, pod });
  sessions[0]('');
  await settle();
}

/** Lets the console ask once more, and answers it. */
async function answer(pod) {
  waiting.shift()();
  await settle();
  await request(URL_RDP).answer({ open: true, pod });
}

beforeEach(() => {
  disconnectConsoles();
  requests.length = 0;
  sessions = [];
  waiting = [];
  state.vms = [vm];
});

describe('the end of a session of the integrated display', () => {
  test('connects again once the display is in another pod', async () => {
    await endedSession();
    await answer('pod-b');
    assert.equal(sessions.length, 2);
    // The new session knows its own pod, and follows the next migration too.
    await request(URL_RDP).answer({ open: true, pod: 'pod-b' });
    sessions[1]('');
    await settle();
    await answer('pod-c');
    assert.equal(sessions.length, 3);
  });

  test('connects again when it ends before the pod of the session is known', async () => {
    await connectRDP(vm, $('#content'), { open, wait });
    const first = request(URL_RDP);
    sessions[0]('');
    await settle();
    await first.answer({ open: true, pod: 'pod-a' });
    await answer('pod-b');
    assert.equal(sessions.length, 2);
  });

  // Another viewer took the console: connecting again would take it back.
  test('stays ended while the pod is the same', async () => {
    await endedSession();
    while (waiting.length) await answer('pod-a');
    assert.equal(sessions.length, 1);
    assert.match($('#rdp-screen').textContent, /session has ended/);
  });

  test('stays ended after the operator left the console', async () => {
    await endedSession();
    disconnectConsoles();
    await answer('pod-b');
    assert.equal(sessions.length, 1);
  });

  test('connects only once after the operator pressed Reconnect', async () => {
    await endedSession();
    $('#rdp-retry').onclick();
    await settle();
    await request(URL_RDP).answer({ open: true, pod: 'pod-b' }); // the new session's
    await answer('pod-b');
    assert.equal(sessions.length, 2);
  });
});

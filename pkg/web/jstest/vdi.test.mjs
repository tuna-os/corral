// Unit tests for the VDI broker adapter (pkg/web/static/vdi.js): its routes,
// where a connect target opens, and the session line.
//
//   just test-js        (node --test pkg/web/jstest/*.test.mjs)

import assert from 'node:assert/strict';
import { describe, test } from 'node:test';

import {
  canClaim, claimDesktop, consoleSelection, freeText, noAccess, oldRules, othersDesktops, poolFor, poolGives, poolRules, releaseText, scaleProblem, scaleText, sessionText, updateState, usedText, vdiClaimURL, vdiDesktopsURL, vdiDesktopURL, vdiPoolsURL, vdiReleaseURL, visitText, vmRules,
} from '../static/vdi.js';

const vm = (over = {}) => ({ namespace: 'vdi', name: 'desk-1', ...over });
const target = (protocol, desktop = {}) => ({
  protocol,
  desktop: { kind: 'vm', namespace: 'vdi', member: 'desk-1', ...desktop },
});

describe('routes', () => {
  test('name the broker routes by ID', () => {
    assert.equal(vdiPoolsURL, '/api/vdi/pools');
    assert.equal(vdiDesktopsURL, '/api/vdi/desktops');
    assert.equal(vdiClaimURL('vm/vdi/desk'), '/api/vdi/pools/vm/vdi/desk/claim');
    assert.equal(vdiDesktopURL('vm/vdi/desk-1'), '/api/vdi/desktops/vm/vdi/desk-1');
    assert.equal(vdiDesktopURL('ct/vdi/lab-1', 'connect'), '/api/vdi/desktops/ct/vdi/lab-1/connect');
  });

  test('escape each part, so an ID cannot reach another route', () => {
    assert.equal(vdiDesktopURL('vm/vdi/..%2f..', 'release'), '/api/vdi/desktops/vm/vdi/..%252f../release');
    assert.equal(vdiDesktopURL('vm/a b/x?y'), '/api/vdi/desktops/vm/a%20b/x%3Fy');
  });
});

describe('consoleSelection', () => {
  test('opens the tab of the protocol the broker chose', () => {
    for (const [protocol, tab] of [['rdp', 'rdp'], ['vnc', 'console'], ['terminal', 'terminal']]) {
      assert.deepEqual(consoleSelection(target(protocol), [vm()], []), {
        selected: { type: 'vm', key: '//vdi/desk-1' }, tab,
      });
    }
  });

  test('opens the terminal of a CT', () => {
    const ct = { namespace: 'vdi', name: 'lab-1' };
    assert.deepEqual(consoleSelection(target('terminal', { kind: 'ct', member: 'lab-1' }), [], [ct]), {
      selected: { type: 'ct', key: 'vdi/lab-1' }, ctTab: 'terminal',
    });
  });

  test('never picks a peer guest, and prefers the default context', () => {
    const vms = [vm({ peer: 'other' }), vm({ context: 'lab' }), vm()];
    assert.equal(consoleSelection(target('vnc'), vms, []).selected.key, '//vdi/desk-1');
    assert.equal(consoleSelection(target('vnc'), [vm({ context: 'lab' })], []).selected.key, '/lab/vdi/desk-1');
    assert.equal(consoleSelection(target('vnc'), [vm({ peer: 'other' })], []), null);
  });

  test('is null while the inventory does not list the guest', () => {
    assert.equal(consoleSelection(target('rdp'), [vm({ name: 'desk-2' })], []), null);
    assert.equal(consoleSelection(target('terminal', { kind: 'ct', member: 'lab-1' }), [], []), null);
  });
});

describe('sessionText', () => {
  const now = Date.parse('2026-10-15T09:00:00Z');
  test('says connected, and the end of a maximum duration', () => {
    assert.equal(sessionText({ connected: true }, now), 'connected');
    assert.equal(sessionText({ connected: true, reclaimReason: 'max-duration', reclaimAt: '2026-10-15T09:30:00Z' }, now),
      'connected · released in 30 min');
    assert.equal(sessionText({ connected: true, reclaimReason: 'max-duration', reclaimAction: 'stop', reclaimAt: '2026-10-15T09:30:00Z' }, now),
      'connected · stops in 30 min');
  });

  test('says when a disconnected desktop is released', () => {
    assert.equal(sessionText({ connected: false, reclaimReason: 'disconnect-grace', reclaimAt: '2026-10-15T09:15:00Z' }, now),
      'disconnected · released in 15 min unless you reconnect');
    assert.equal(sessionText({ connected: false, reclaimReason: 'disconnect-grace', reclaimAt: '2026-10-15T08:59:00Z' }, now),
      'disconnected · released now unless you reconnect');
  });

  test('says a long time in hours and days', () => {
    const left = (seconds) => sessionText({ connected: false, reclaimReason: 'disconnect-grace', reclaimAction: 'stop', reclaimAt: new Date(now + seconds * 1000).toISOString() }, now)
      .replace(/^disconnected · stops in (.*) unless you reconnect$/, '$1');
    assert.deepEqual([119 * 60, 120 * 60, 4 * 3600, 4 * 3600 - 60, 4 * 3600 - 20, 47 * 3600 + 59 * 60, 48 * 3600, 49 * 3600, 168 * 3600].map(left),
      ['119 min', '2 h', '4 h', '3 h 59 min', '4 h', '47 h 59 min', '2 d', '2 d 1 h', '7 d']);
    assert.equal(sessionText({ connected: true, reclaimReason: 'max-duration', reclaimAt: '2026-10-15T17:00:00Z' }, now),
      'connected · released in 8 h');
  });

  test('says that a desktop with files stops, and that nobody else gets it', () => {
    assert.equal(sessionText({ connected: false, reclaimReason: 'disconnect-grace', reclaimAction: 'stop', reclaimAt: '2026-10-15T09:15:00Z' }, now),
      'disconnected · stops in 15 min unless you reconnect');
    assert.equal(sessionText({ connected: false, stoppedAt: '2026-10-15T08:00:00Z' }, now), 'stopped, and kept for its person');
  });

  test('says not connected when no console ever opened', () => {
    assert.equal(sessionText({ connected: false }, now), 'not connected');
  });
});

test('an admin sees the desktops of other people apart from their own', () => {
  const [mine, theirs] = [{ id: 'vm/v/a', owner: 'root@x' }, { id: 'vm/v/b', owner: 'ana@x' }];
  assert.deepEqual(othersDesktops([mine, theirs], 'root@x'), [theirs]);
});

describe('updates that wait', () => {
  test('ask the owner once, and not without an update', () => {
    assert.equal(updateState({}), null);
    assert.equal(updateState({ updateReady: 'v2' }), 'ready');
    assert.equal(updateState({ updateReady: 'v2', updateAccepted: true }), 'accepted');
    assert.equal(updateState({ updating: true }), 'running');
  });

  test('say why a pool has fewer free desktops', () => {
    assert.equal(freeText({ free: 2, members: 3 }), '2 of 3');
    assert.equal(freeText({ free: 1, members: 3, reserved: 2 }), '1 of 3, 2 updating');
  });
});

describe('poolGives', () => {
  test('names the home disk and the account that the pool has', () => {
    assert.equal(poolGives({}), '');
    assert.equal(poolGives({ home: '20Gi' }), '20Gi home disk');
    assert.equal(poolGives({ accounts: true }), 'own account, signed in without a password');
    assert.equal(poolGives({ home: '20Gi', accounts: true }), '20Gi home disk · own account, signed in without a password');
  });
});

describe('a pool that changes its size by itself', () => {
  const scale = { min: 1, max: 40, ready: 2, inUse: 3, free: 2, making: 1, canGrow: true };

  test('says how many desktops are in use, ready and being made', () => {
    assert.equal(scaleText({ scale }), '3 in use · 2 ready · 1 being made · at most 40');
    assert.equal(scaleText({ scale, reserved: 1 }), '3 in use · 2 ready · 1 being made · at most 40');
    assert.equal(scaleText({ scale, reserved: 3 }), '3 in use · 2 ready · 1 being made · 2 updating · at most 40');
    assert.equal(scaleText({ scale: { ...scale, busy: true, min: 9 } }), '3 in use · 2 ready · 1 being made · at least 9 now, at most 40');
    assert.equal(scaleText({ free: 1, members: 2 }), '');
  });

  test('says why it does not grow', () => {
    const now = Date.parse('2026-12-25T10:00:00Z');
    assert.equal(scaleProblem({ scale }, now), '');
    assert.equal(scaleProblem({}, now), '');
    const failing = { ...scale, failing: true, nextTry: '2026-12-25T10:08:00Z' };
    assert.equal(scaleProblem({ scale: failing }, now), 'Making a desktop failed · next try in 8 min');
    assert.equal(scaleProblem({ scale: { ...failing, reason: 'disk full' } }, now), 'Making a desktop failed: disk full · next try in 8 min');
    assert.equal(scaleProblem({ scale: { ...scale, reason: 'no graphics card' } }, now), 'The size cannot change now: no graphics card');
  });

  test('gives a desktop when none is free, if it may grow', () => {
    assert.equal(canClaim({ free: 0 }), false);
    assert.equal(canClaim({ free: 1 }), true);
    assert.equal(canClaim({ free: 0, scale }), true);
    assert.equal(canClaim({ free: 0, scale: { ...scale, canGrow: false } }), false);
  });
});

describe('claimDesktop', () => {
  const making = () => Object.assign(new Error('x'), { status: 409, body: { making: true, retryAfter: 5, error: 'being made' } });
  // run answers each request with the next of answers.
  const run = async (answers, goOn = () => true) => {
    const said = [], pauses = [];
    const result = await claimDesktop({
      ask: async () => { const a = answers.shift(); if (a instanceof Error) throw a; return a; },
      onWait: (text) => said.push(text),
      goOn,
      pause: async (ms) => { pauses.push(ms); },
    });
    return { result, said, pauses };
  };

  test('asks again until the desktop is there', async () => {
    const lost = new Error('Cannot reach the server');
    assert.deepEqual(await run([making(), lost, making(), { member: 'desk-4' }]), {
      result: { member: 'desk-4' }, said: ['being made', 'being made'], pauses: [5000, 5000, 5000],
    });
    assert.deepEqual((await run([{ member: 'desk-1' }])).pauses, []);
  });

  test('stops when the person does, and at a real error', async () => {
    assert.equal((await run([making(), { member: 'desk-4' }], () => false)).result, null);
    const full = Object.assign(new Error('full'), { status: 409, body: { error: 'full' } });
    await assert.rejects(run([making(), full]), full);
    await assert.rejects(run([new Error('Cannot reach the server')]), /Cannot reach/);
  });
});

describe('rules', () => {
  test('say what a pool turns off, and nothing for a pool without rules', () => {
    assert.equal(poolRules({}), '');
    assert.equal(poolRules({ rules: ['clipboard', 'usb'] }), 'Off in this pool: clipboard, USB devices');
    assert.match(poolRules({ rules: ['files'], rulesUnread: true }), /cannot read the settings.*files/);
    assert.equal(poolRules({ rules: ['new'] }), 'Off in this pool: new');
  });

  test('say when a running desktop still has the old ones', () => {
    assert.equal(oldRules({}), '');
    assert.match(oldRules({ oldRules: true }), /after the next start/);
  });

  test('are in the summary of a VM', () => {
    assert.equal(vmRules({}), '');
    assert.equal(vmRules({ rulesOff: ['printers', 'folders'] }), 'printers, shared folders');
  });
});

describe('who may use a pool', () => {
  test('an open pool says so', () => {
    assert.equal(poolFor({ open: true }), 'everybody who signs in');
  });
  test('an admin sees the list', () => {
    assert.equal(poolFor({ open: false, allow: ['group:design', 'bob'] }), 'group:design, bob and admins');
  });
  test('a person on the list does not see who else is', () => {
    assert.equal(poolFor({ open: false }), 'only people on its list');
  });
  test('trouble with the settings wins over everything', () => {
    assert.match(poolFor({ open: false, allow: ['bob'], accessError: 'cannot be read' }), /^closed: cannot be read$/);
  });
  test('a desktop says why its person cannot open it any more', () => {
    assert.equal(noAccess({ accessError: 'ask an admin' }), 'ask an admin');
    assert.equal(noAccess({}), '');
  });
});

describe('giving a desktop back', () => {
  const d = { id: 'vm/vdi/desk-1', member: 'desk-1', owner: 'alice' };
  test('a wipe says so in the request and in the question', () => {
    assert.equal(vdiReleaseURL(d), '/api/vdi/desktops/vm/vdi/desk-1/release');
    assert.equal(vdiReleaseURL({ ...d, release: 'wipe' }), '/api/vdi/desktops/vm/vdi/desk-1/release?files=delete');
    assert.match(releaseText({ ...d, release: 'wipe' }), /desk-1 is deleted with all files on it.*stays with alice/);
    assert.match(releaseText({ ...d, release: 'yes' }), /made again for the next person/);
  });
});

describe('who used a desktop', () => {
  const now = Date.parse('2026-12-29T12:00:00Z');
  test('an admin sees which desktops nobody uses', () => {
    assert.equal(usedText({}, now), 'never opened');
    assert.equal(usedText({ connected: true }, now), '');
    assert.equal(usedText({ lastUsedAt: '2026-12-29T08:00:00Z' }, now), 'used in the last day');
    assert.equal(usedText({ lastUsedAt: '2026-12-28T08:00:00Z' }, now), 'last used yesterday');
    assert.equal(usedText({ lastUsedAt: '2026-09-30T12:00:00Z' }, now), 'last used 90 days ago');
  });
  test('a person sees that an admin was there', () => {
    assert.equal(visitText({}), '');
    assert.match(visitText({ visitor: 'root', visitedAt: '2026-12-28T08:00:00Z' }), /^root \(admin\) opened this desktop on /);
  });
});

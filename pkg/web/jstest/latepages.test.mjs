// A finished request must not draw its page over the one that is open now, and
// the dock must show the events of the VM that is selected.

import { request, requests } from './page-stub.mjs';

import assert from 'node:assert/strict';
import { beforeEach, describe, test } from 'node:test';

import { renderDoctor } from '../static/content/doctor.js';
import { renderExtensions } from '../static/content/extensions.js';
import { renderSettings } from '../static/content/settings.js';
import { renderOffline } from '../static/content/unavailable.js';
import '../static/dock.js';
import { state } from '../static/state.js';
import { $ } from '../static/ui/dom.js';

const main = $('#content');
const openVM = () => {
  state.selected = { type: 'vm', key: '//vms/a' };
  main.innerHTML = '<p>the VM</p>';
};
const undisturbed = () => assert.equal(main.textContent, 'the VM');
beforeEach(() => { requests.length = 0; });

describe('a finished request leaves the open page alone', () => {
  const broken = [{ name: 'cdi', ok: false, fixable: true }];

  test('doctor: loading', async () => {
    state.selected = { type: 'doctor' };
    const drawn = renderDoctor(main);
    openVM();
    await request('/api/doctor').answer(broken);
    await drawn;
    undisturbed();
  });

  for (const button of ['#doc-fix', '[data-fix]']) {
    test(`doctor: ${button}`, async () => {
      state.selected = { type: 'doctor' };
      renderDoctor(main);
      await request('/api/doctor').answer(broken);
      const fixed = main.querySelector(button).onclick();
      openVM();
      await request('/api/doctor/fix', 'POST').answer({});
      await fixed;
      undisturbed();
    });
  }

  test('doctor: a fix draws the page again while it is open', async () => {
    state.selected = { type: 'doctor' };
    renderDoctor(main);
    await request('/api/doctor').answer(broken);
    main.querySelector('#doc-fix').onclick();
    await request('/api/doctor/fix', 'POST').answer({});
    await request('/api/doctor').answer([{ name: 'cdi', ok: true }]);
    assert.match(main.textContent, /All 1 checks passed/);
  });

  test('extensions: install', async () => {
    state.selected = { type: 'extensions' };
    renderExtensions(main);
    await request('/api/plugins').answer([{ name: 'gpu', inStore: true }]);
    const added = main.querySelector('[data-ext-add]').onclick();
    openVM();
    await request('/api/plugins/gpu/install', 'POST').answer({});
    await added;
    undisturbed();
  });

  for (const status of [200, 500]) {
    test(`settings: loading, ${status}`, async () => {
      state.selected = { type: 'settings' };
      const drawn = renderSettings(main);
      openVM();
      await request('/api/theme').answer({ accent: '#f0883e' }, status);
      await drawn;
      undisturbed();
    });
  }

  test('the offline page', async () => {
    state.selected = { type: 'dc' };
    const drawn = renderOffline('boom', () => {});
    openVM();
    await request('/api/contexts').answer({ contexts: [] });
    await drawn;
    undisturbed();
  });
});

test('settings watches only the sections on screen', async () => {
  let watching = 0;
  globalThis.IntersectionObserver = class {
    constructor() { watching++; }
    observe() {}
    disconnect() { watching--; }
  };
  state.selected = { type: 'settings' };
  for (let i = 0; i < 3; i++) {
    const drawn = renderSettings(main);
    await request('/api/theme').answer({ accent: '#f0883e' });
    await drawn;
  }
  assert.equal(watching, 1);
});

describe('dock events', () => {
  let dock;
  globalThis.Alpine = { data: (_, make) => { dock = make(); } };
  document.dispatchEvent(new Event('alpine:init'));
  const pick = (name) => { state.selected = { type: 'vm', key: `/lab/vms/${name}` }; };
  const url = (name) => `/api/vms/vms/${name}/events?context=lab`;
  state.vms = ['a', 'b'].map((name) => ({ name, namespace: 'vms', context: 'lab' }));

  test('they come from the cluster of the VM', async () => {
    pick('a');
    dock.loadEvents();
    await request(url('a')).answer([{ reason: 'of-a' }]);
    assert.deepEqual(dock.events, [{ reason: 'of-a' }]);
  });

  for (const status of [200, 500]) {
    test(`a late reply for another VM is dropped, ${status}`, async () => {
      pick('a');
      dock.loadEvents();
      const late = request(url('a'));
      pick('b');
      dock.loadEvents();
      assert.deepEqual(dock.events, [], 'no events of a under the name of b');
      await request(url('b')).answer([{ reason: 'of-b' }]);
      await late.answer(status === 200 ? [{ reason: 'of-a' }] : { error: 'gone' }, status);
      assert.deepEqual([dock.eventsFor, dock.events, dock.eventsError], ['b', [{ reason: 'of-b' }], '']);
    });
  }
});

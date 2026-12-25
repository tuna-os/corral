// Unit tests for the VM screen (pkg/web/static/content/vm.js): a reply that
// arrives late never touches the VM on screen now, and Apply on the Options
// tab sends only what the operator changed.

import { request, requests, settle } from './page-stub.mjs';

import assert from 'node:assert/strict';
import { beforeEach, describe, test } from 'node:test';

import { renderVM } from '../static/content/vm.js';
import { state } from '../static/state.js';
import { $ } from '../static/ui/dom.js';

const guest = (name) => ({
  name, namespace: 'vms', backend: 'kubevirt', status: 'Running', running: true, agentConnected: true,
  capabilities: { rdp: true, metrics: true, snapshots: true },
});
const [a, b] = [guest('a'), guest('b')];
const url = (vm, path = '') => `/api/vms/vms/${vm.name}${path}`;
const spec = (domain = {}, rest = {}) => ({ spec: { runStrategy: 'Manual', ...rest, template: { spec: { domain } } } });

async function show(vm, tab) {
  state.tab = tab;
  renderVM($('#content'), vm);
  await settle();
}

beforeEach(() => {
  requests.length = 0;
  state.vms = [a, b];
  state.selected = { type: 'vm', key: '//vms/b' };
  state.caps.canSnapshot = true;
});

describe('a late reply for another VM', () => {
  test('hardware: Apply still scales the VM on screen', async () => {
    await show(a, 'hardware');
    const late = request(url(a));
    await show(b, 'hardware');
    await request(url(b)).answer(spec({ cpu: { cores: 2 } }));
    await late.answer(spec({ cpu: { cores: 1 } }));
    $('#hw-cpu').value = '4';
    $('#hw-apply').onclick();
    assert.deepEqual(request(url(b, '/scale'), 'POST').body, { cpu: 4 });
  });

  test('options: Apply still changes the VM on screen', async () => {
    await show(a, 'options');
    const late = request(url(a));
    await show(b, 'options');
    await request(url(b)).answer(spec());
    await late.answer(spec());
    $('#opt-runstrategy').value = 'Always';
    $('#opt-apply-runstrategy').onclick();
    assert.deepEqual(request(url(b, '/options'), 'POST').body, { runStrategy: 'Always' });
  });

  test('GPUs: Attach still goes to the VM on screen', async () => {
    const offers = [{ resourceName: 'nvidia.com/x', type: 'pci' }];
    await show(a, 'hardware');
    await request(url(a)).answer(spec());
    await request('/api/gpus').answer(offers);
    const late = request(url(a, '/gpus'));
    await show(b, 'hardware');
    await request(url(b)).answer(spec());
    await request('/api/gpus').answer(offers);
    await request(url(b, '/gpus')).answer([]);
    await late.answer([]);
    $('#gpu-attach').onclick();
    assert.deepEqual(request(url(b, '/gpus'), 'POST').body, { device: 'nvidia.com/x' });
  });

  test('snapshots: rows and schedule stay those of the VM on screen', async () => {
    await show(a, 'snapshots');
    const rows = request(url(a, '/snapshots'));
    const schedule = request(url(a, '/snapschedule'));
    await show(b, 'snapshots');
    await request(url(b, '/snapshots')).answer([{ name: 'of-b' }]);
    await request(url(b, '/snapschedule')).answer({ schedule: '@daily' });
    await rows.answer([{ name: 'of-a' }]);
    await schedule.answer({ schedule: '@hourly' });
    assert.match($('#snap-rows').textContent, /of-b/);
    $('#snapsched-rm').onclick();
    request(url(b, '/snapschedule'), 'DELETE');
  });

  test('a schedule saved for one VM is not drawn on the next', async () => {
    await show(a, 'summary');
    await request(url(a, '/powerschedule')).answer({});
    $('#pwr-save').onclick();
    const save = request(url(a, '/powerschedule'), 'POST');
    await show(b, 'summary');
    await request(url(b, '/powerschedule')).answer({ start: 'of-b' });
    await save.answer({});
    await requests.find((r) => r.path === url(a, '/powerschedule'))?.answer({ start: 'of-a' });
    assert.equal($('#pwr-start').value, 'of-b');
  });

  test('summary: usage, RDP and guest details', async () => {
    await show(a, 'summary');
    const late = ['/metrics', '/rdp', '/guestinfo'].map((p) => request(url(a, p)));
    await show(b, 'summary');
    const before = ['#vm-usage', '#vm-rdp', '#guest-info'].map((id) => $(id).textContent);
    await late[0].answer({ cpu: '9' });
    await late[1].answer({ open: true });
    await late[2].answer({ hostname: 'of-a' });
    assert.deepEqual(['#vm-usage', '#vm-rdp', '#guest-info'].map((id) => $(id).textContent), before);
    await request(url(b, '/metrics')).answer({ cpu: '2' });
    assert.match($('#vm-usage').textContent, /2 CPU/);
  });
});

// A refresh stores the new list first and then waits for the rest of the fleet.
test('a tab opened during a refresh shows the VM as it is now', async () => {
  state.vms = [a, { ...b, status: 'Starting', running: false }];
  await show(state.vms[1], 'events');
  state.vms = [a, b];
  $('#content').querySelector('[data-tab="summary"]').onclick();
  assert.match($('#content').querySelector('.pill').textContent, /Running/);
});

describe('options', () => {
  const open = async (reply) => {
    await show(b, 'options');
    await request(url(b)).answer(reply);
  };

  for (const runStrategy of ['Halted', 'RerunOnFailure', 'Once']) {
    test(`Apply keeps a run strategy of ${runStrategy}`, async () => {
      await open(spec({}, { runStrategy }));
      assert.equal($('#opt-runstrategy').value, runStrategy);
      await $('#opt-apply-runstrategy').onclick();
      assert.deepEqual(requests, []);
    });
  }

  test('a new machine type leaves the firmware alone', async () => {
    await open(spec());
    $('#opt-machine').value = 'q35';
    $('#opt-apply-firmware').onclick();
    assert.deepEqual(request(url(b, '/options'), 'POST').body, { machineType: 'q35' });
  });
});

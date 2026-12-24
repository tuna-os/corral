// Unit tests for the Create VM dialog and the build dialog
// (pkg/web/static/create.js).

import { request, requests, settle } from './page-stub.mjs';

import assert from 'node:assert/strict';
import { afterEach, beforeEach, describe, mock, test } from 'node:test';

import { openCreateDialog, watchBuild } from '../static/create.js';
import { $ } from '../static/ui/dom.js';

beforeEach(() => { requests.length = 0; });

describe('Create VM from a disk', () => {
  // Node has no forms, so this reads the fields as a browser would.
  globalThis.FormData = class {
    constructor(form) { this.form = form; }
    get(name) { return this.form.querySelector(`[name=${name}]`)?.value ?? null; }
  };
  const disk = (namespace) => ({ name: 'debian', namespace, phase: 'Succeeded', size: '5Gi' });
  const submit = () => {
    $('#create-form').onsubmit({ preventDefault() {}, target: Object.assign($('#create-form'), { reset() {} }) });
    return request('/api/vms', 'POST');
  };

  test('the VM goes in the namespace of the disk', async () => {
    openCreateDialog({ pvcSource: 'debian', pvcNamespace: 'images' });
    $('#create-form [name=namespace]').value = 'vms';
    await request('/api/datavolumes').answer([disk('vms'), disk('images')]);
    const { body } = submit();
    assert.deepEqual([body.pvc, body.namespace], ['debian', 'images']);
    assert.equal($('#create-form [name=namespace]').closest('label').hidden, true);
    $('#create-dialog').close();
  });

  test('another source uses the namespace of the form', async () => {
    openCreateDialog();
    $('#create-form [name=namespace]').value = 'vms';
    assert.equal($('#create-form [name=namespace]').closest('label').hidden, false);
    assert.equal(submit().body.namespace, 'vms');
    $('#create-dialog').close();
  });
});

describe('watchBuild', () => {
  beforeEach(() => mock.timers.enable({ apis: ['setInterval'] }));
  afterEach(() => { mock.timers.reset(); $('#build-dialog').close(); });
  const poll = async (id) => {
    mock.timers.tick(2000);
    await settle();
    return request(`/api/tasks/${id}`);
  };

  test('a task that the server lost ends the wait', async () => {
    watchBuild('1', 'web');
    await (await poll('1')).answer({ status: 'running', log: 'step 1' });
    await (await poll('1')).fail(); // a short fault does not
    await (await poll('1')).answer({ error: 'no such task' }, 404);
    assert.match($('#build-title').textContent, /Lost track of web/);
    assert.match($('#build-log').textContent, /step 1/);
    await assert.rejects(poll('1'), /no GET/);
  });

  test('two tasks: the dialog belongs to the newest', async () => {
    let done = 0;
    watchBuild('1', 'old', { onDone: () => { done++; } });
    watchBuild('2', 'new');
    await (await poll('1')).answer({ status: 'done', log: 'old log' });
    await request('/api/tasks/2').answer({ status: 'running', log: 'new log' });
    assert.match($('#build-title').textContent, /Building.*new/);
    assert.equal($('#build-log').textContent, 'new log');
    assert.equal(done, 1);
    assert.match($('#toast-region').textContent, /old ready/);
    await (await poll('2')).answer({ status: 'error', log: 'new log', error: 'boom' });
    assert.match($('#build-title').textContent, /failed/);
    assert.equal($('#build-log').textContent, 'new log\nboom');
  });
});

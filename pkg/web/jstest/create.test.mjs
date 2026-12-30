// Unit tests for the Create VM dialog and the build dialog
// (pkg/web/static/create.js).

import { request, requests, settle } from './page-stub.mjs';

import assert from 'node:assert/strict';
import { afterEach, beforeEach, describe, mock, test } from 'node:test';

import { openCreateDialog, watchBuild } from '../static/create.js';
import { state } from '../static/state.js';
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

describe('Create VM from a Windows installer', () => {
  globalThis.FormData = class {
    constructor(form) { this.form = form; }
    get(name) { return this.form.querySelector(`[name=${name}]`)?.value ?? null; }
  };
  const iso = (namespace) => ({ name: 'win11-iso', namespace, phase: 'Succeeded', size: '6Gi' });
  const submit = () => {
    $('#create-form').onsubmit({ preventDefault() {}, target: Object.assign($('#create-form'), { reset() {} }) });
    return request('/api/vms', 'POST');
  };
  const open = async () => {
    openCreateDialog();
    $('#create-form [name=sourceType]').value = 'windows';
    $('#create-form [name=sourceType]').onchange();
    await request('/api/datavolumes').answer([iso('isos'), { name: 'half', namespace: 'isos', phase: 'ImportInProgress' }]);
    await settle();
  };

  test('the form offers the ready ISOs and the unattended choice', async () => {
    await open();
    assert.equal($('#windows-iso-pvc-field').hidden, false);
    assert.equal($('#windows-unattended-field').hidden, false);
    const values = $('#create-form [name=windowsIsoPvc]').options.map((o) => o.value);
    assert.deepEqual(values, ['', 'win11-iso']);
    $('#create-dialog').close();
  });

  test('a chosen ISO is sent as isoPvc, in its namespace, and unattended can be off', async () => {
    await open();
    $('#create-form [name=windowsIsoPvc]').value = 'win11-iso';
    $('#create-form [name=unattended]').checked = false;
    const { body } = submit();
    assert.equal(body.windows, true);
    assert.equal(body.isoPvc, 'win11-iso');
    assert.equal(body.namespace, 'isos');
    assert.equal(body.unattended, false);
    assert.equal(body.iso, undefined);
    $('#create-dialog').close();
  });

  test('without a chosen ISO the URL is imported', async () => {
    await open();
    $('#create-form [name=windowsIsoPvc]').value = '';
    $('#create-form [name=source]').value = 'https://example.com/Win11.iso';
    $('#create-form [name=unattended]').checked = true;
    const { body } = submit();
    assert.equal(body.iso, 'https://example.com/Win11.iso');
    assert.equal(body.isoPvc, undefined);
    assert.equal(body.unattended, true);
    $('#create-dialog').close();
  });

  test('virtioImage field shows for windows with presets and sends only when non-empty', async () => {
    await open();
    assert.equal($('#windows-virtio-field').hidden, false);
    const presets = $('#windows-virtio-catalog').options.map((o) => o.value);
    assert.deepEqual(presets, [
      'quay.io/kubevirt/virtio-container-disk:v1.10.0',
      'quay.io/kubevirt/virtio-container-disk:v1.9.1',
    ]);
    $('#create-form [name=source]').value = 'https://example.com/Win11.iso';
    $('#create-form [name=virtioImage]').value = '   ';
    assert.equal(submit().body.virtioImage, undefined);

    $('#create-form [name=virtioImage]').value = 'quay.io/kubevirt/virtio-container-disk:v1.10.0';
    assert.equal(submit().body.virtioImage, 'quay.io/kubevirt/virtio-container-disk:v1.10.0');

    $('#create-form [name=sourceType]').value = 'catalog';
    $('#create-form [name=sourceType]').onchange();
    assert.equal($('#windows-virtio-field').hidden, true);
    $('#create-dialog').close();
  });
});

describe('Create VM from a golden image template', () => {
  globalThis.FormData = class {
    constructor(form) { this.form = form; }
    get(name) { return this.form.querySelector(`[name=${name}]`)?.value ?? null; }
  };
  const submit = () => {
    $('#create-form').onsubmit({ preventDefault() {}, target: Object.assign($('#create-form'), { reset() {} }) });
    return request('/api/vms', 'POST');
  };
  afterEach(() => { state.vms = []; $('#create-dialog').close(); });

  test('populates templates from state.vms and sends template + its namespace', async () => {
    state.vms = [
      { name: 'regular', namespace: 'corral-vms', backend: 'kubevirt', isTemplate: false },
      { name: 'win11-golden', namespace: 'isos', backend: 'kubevirt', isTemplate: true },
    ];
    openCreateDialog();
    $('#create-form [name=sourceType]').value = 'template';
    $('#create-form [name=sourceType]').onchange();
    assert.equal($('#template-source-field').hidden, false);
    assert.equal($('#source-field').hidden, true);
    assert.equal($('#create-form [name=namespace]').closest('label').hidden, true);
    assert.deepEqual($('#create-form [name=templateSource]').options.map((o) => o.value), ['win11-golden']);
    $('#create-form [name=name]').value = 'win-clone';
    const { body } = submit();
    assert.equal(body.template, 'win11-golden');
    assert.equal(body.namespace, 'isos');
  });

  test('only the templates of the selected target are offered', () => {
    const target = $('#create-form [name=target]');
    const saved = target.innerHTML;
    target.innerHTML = '<option value="prod" data-backend="kubevirt" data-context="prod-ctx" selected>prod</option>';
    state.vms = [
      { name: 'prod-golden', namespace: 'isos', backend: 'kubevirt', context: 'prod-ctx', isTemplate: true },
      { name: 'lab-golden', namespace: 'isos', backend: 'kubevirt', context: 'lab-ctx', isTemplate: true },
      { name: 'box-golden', namespace: 'isos', backend: 'incus', context: 'prod-ctx', isTemplate: true },
    ];
    openCreateDialog();
    $('#create-form [name=sourceType]').value = 'template';
    $('#create-form [name=sourceType]').onchange();
    assert.deepEqual($('#create-form [name=templateSource]').options.map((o) => o.value), ['prod-golden']);
    target.innerHTML = saved;
  });

  test('a clone request carries no sizing or placement fields', () => {
    state.vms = [{ name: 'win11-golden', namespace: 'isos', backend: 'kubevirt', isTemplate: true }];
    openCreateDialog();
    $('#create-form [name=sourceType]').value = 'template';
    $('#create-form [name=sourceType]').onchange();
    assert.equal($('#sizing-row').hidden, true);
    assert.equal($('#advanced-fields').hidden, true);
    $('#create-form [name=name]').value = 'win-clone';
    const { body } = submit();
    assert.deepEqual(Object.keys(body).sort(), ['name', 'namespace', 'target', 'template']);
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

describe('the wizard and the bootc catalog', () => {
  const names = () => $('#wiz-cards').querySelectorAll('[data-wiz]').map((c) => c.querySelector('strong').textContent);
  const search = (value) => $('#wiz-search').oninput({ target: { value } });
  const desktop = (value) => $('#wiz-desktop').onchange({ target: { value } });
  const chip = (filter) => $(`#wiz-filters [data-filter=${filter}]`).onclick();
  const bootc = [
    { name: 'bluefin', description: 'Bluefin', image: 'ghcr.io/ublue-os/bluefin:stable', publisher: 'Universal Blue', desktop: 'GNOME', base: 'Fedora', architectures: ['amd64'], page: 'https://bootables.org/image.html?id=bluefin' },
    { name: 'fedora-bootc', description: 'Base', image: 'quay.io/fedora/fedora-bootc:42' },
    { name: 'tuna-ohio', description: 'Ohio', image: 'ghcr.io/tuna-os/ohio:stable', desktop: 'Tuna Desktop', base: 'GNOME OS', architectures: ['amd64'], experimental: true, page: 'javascript:alert(1)' },
    { name: 'bazzite-deck', description: 'Deck <img src=x>', image: 'ghcr.io/ublue-os/bazzite-deck:stable', desktop: 'Steam Game Mode', base: 'Fedora', architectures: ['arm64'], madeFor: 'handhelds', stale: true },
  ];
  const open = async () => {
    state.caps.bootc = true;
    openCreateDialog();
    for (const _ of [1, 2]) { // the form and the wizard each load the catalog
      await request('/api/images').answer([{ name: 'debian', description: 'Debian cloud', variant: 'server' }]);
      await request('/api/images?type=bootc').answer(bootc);
    }
    await settle();
  };
  afterEach(() => {
    search(''); desktop(''); chip('all');
    state.caps.bootc = false;
    $('#create-dialog').close();
  });

  test('shows every image in catalog order, with what helps to choose', async () => {
    await open();
    assert.deepEqual(names(), ['debian', 'bluefin', 'fedora-bootc', 'tuna-ohio', 'bazzite-deck']);
    assert.equal($('#wiz-count').textContent, '5 images');
    const card = (n) => $('#wiz-cards').querySelectorAll('[data-wiz]')[n];
    assert.match(card(1).textContent, /GNOME[\s\S]*Fedora/);
    assert.match(card(3).textContent, /experimental/);
    assert.match(card(4).textContent, /for handhelds[\s\S]*arm64 only[\s\S]*no recent build/);
    assert.match(card(4).textContent, /Deck <img src=x>/, 'text from the catalog is never markup');
  });

  test('search and desktop narrow the list, and the count says so', async () => {
    await open();
    search('fedora');
    assert.deepEqual(names(), ['bluefin', 'fedora-bootc', 'bazzite-deck']);
    search('universal gnome');
    assert.deepEqual(names(), ['bluefin']);
    assert.equal($('#wiz-count').textContent, '1 of 5 images');
    search('');
    desktop('Tuna Desktop');
    assert.deepEqual(names(), ['tuna-ohio']);
    desktop('-');
    assert.deepEqual(names(), ['fedora-bootc']);
    // It says nothing about servers, so there it is neither shown nor used.
    chip('server');
    assert.equal($('#wiz-desktop').hidden, true);
    assert.deepEqual(names(), ['debian']);
  });

  test('a chosen image links to its page on bootables.org and nowhere else', async () => {
    await open();
    const pick = (n) => $('#wiz-cards').querySelectorAll('[data-wiz]')[n].onclick({ target: { closest: () => null } });
    pick(1);
    const link = $('#wiz-selected').querySelector('a');
    assert.equal(link.getAttribute('href'), 'https://bootables.org/image.html?id=bluefin');
    assert.equal(link.getAttribute('rel'), 'noopener noreferrer');
    assert.match($('#wiz-selected').textContent, /ghcr\.io\/ublue-os\/bluefin:stable/);
    pick(3);
    assert.equal($('#wiz-selected').querySelector('a'), null);
  });

  test('Windows 11 / Server card switches to the Windows create form without altering wizImages or count', async () => {
    await open();
    assert.equal($('#wiz-count').textContent, '5 images');
    const winCard = $('#wiz-windows');
    assert.ok(winCard, 'expected #wiz-windows card in #wiz-cards');
    assert.match(winCard.textContent, /Windows 11 \/ Server/);
    assert.ok($('#wiz-add-src'), 'expected #wiz-add-src alongside #wiz-windows');

    winCard.onclick();
    assert.equal($('#wizard-simple').hidden, true);
    assert.equal($('#create-form').hidden, false);
    assert.equal($('#create-form [name=sourceType]').value, 'windows');
    assert.equal($('#windows-iso-pvc-field').hidden, false);
    assert.equal($('#windows-virtio-field').hidden, false);
    await request('/api/datavolumes').answer([]);
  });

  test('the Windows card is for KubeVirt targets only', async () => {
    const target = $('#create-form [name=target]');
    const saved = target.innerHTML;
    target.innerHTML = '<option value="box" data-backend="incus" selected>box</option>';
    target.onchange();
    await open();
    assert.equal($('#wiz-windows'), null);
    assert.ok($('#wiz-add-src'), 'the other cards stay');
    target.innerHTML = '<option value="lab" data-backend="kubevirt" selected>lab</option>';
    target.onchange();
    assert.ok($('#wiz-windows'));
    target.innerHTML = saved;
    target.onchange();
  });
});

describe('Default sizes follow the target', () => {
  globalThis.FormData = class {
    constructor(form) { this.form = form; }
    get(name) { return this.form.querySelector(`[name=${name}]`)?.value ?? null; }
  };
  const select = () => $('#create-form [name=target]');
  const pick = (backend) => {
    select().innerHTML = `<option value="t" data-backend="${backend}">t</option>`;
    select().onchange();
  };
  const field = (name) => $(`#create-form [name=${name}]`);
  const labels = () => $('#wiz-sizes').querySelectorAll('.wiz-size').map((c) => c.querySelector('span').textContent);
  const wizardBody = async (size) => {
    openCreateDialog();
    await request('/api/images').answer([{ name: 'fedora', variant: 'server' }]);
    $('#wiz-cards').querySelector('[data-wiz]').onclick({ target: $('#wiz-cards') });
    for (const card of $('#wiz-sizes').querySelectorAll('.wiz-size')) card.classList.toggle('selected', card.dataset.size === size);
    $('#wiz-name').value = 'vm';
    $('#wiz-create').onclick();
    return request('/api/vms', 'POST').body;
  };
  afterEach(() => { select().innerHTML = '<option value="" selected>Default context</option>'; $('#create-dialog').close(); });

  test('the form is filled in Gi for KubeVirt and G for the others', () => {
    pick('kubevirt');
    assert.deepEqual([field('mem').value, field('disk').value], ['4Gi', '20Gi']);
    pick('libvirt');
    assert.deepEqual([field('mem').value, field('disk').value], ['4G', '20G']);
  });

  // The wizard's request names no target, and the server creates a catalog or
  // bootc image on KubeVirt when the default is local QEMU, the built-in one.
  for (const backend of ['kubevirt', 'qemu']) {
    test(`the wizard sends and names Gi sizes with ${backend} selected`, async () => {
      pick(backend);
      assert.deepEqual(labels(), ['1 vCPU · 2Gi · 15Gi disk', '2 vCPU · 4Gi · 20Gi disk', '4 vCPU · 8Gi · 40Gi disk']);
      for (const [size, mem, disk] of [['s', '2Gi', '15Gi'], ['m', '4Gi', '20Gi'], ['l', '8Gi', '40Gi']]) {
        const body = await wizardBody(size);
        assert.deepEqual([body.mem, body.disk, body.target], [mem, disk, undefined]);
        $('#create-dialog').close();
      }
    });
  }

  test('a typed size is kept when the target changes', () => {
    pick('libvirt');
    field('disk').value = '50G';
    pick('kubevirt');
    assert.deepEqual([field('mem').value, field('disk').value], ['4Gi', '50G']);
    delete field('disk').typed;
  });
});

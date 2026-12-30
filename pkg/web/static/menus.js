// Context menu items for each inventory object (VM, container, node, host,
// namespace, pool). Item lists only; ui/menu.js draws them.

import { api, ctKey, sendJSON, vmKey } from './api.js';
import { bulkAction, countVMs } from './bulk.js';
import { markRendered, renderContent, select } from './router.js';
import { refresh } from './refresh.js';
import { ctAction } from './content/ct.js';
import { cloneVM, exportVM, migrateVM, post, vmAction } from './content/vm.js';
import { openCreateDialog } from './create.js';
import { loadPools, newPool, poolPower, poolState, showMoveDialog } from './pools.js';
import { state } from './state.js';
import { addTag } from './tags.js';
import { ask, confirmAction } from './ui/ask.js';
import { renderTree } from './tree.js';
import { capabilityMenuItems } from './ui/capabilities.js';
import { toast } from './ui/dom.js';
import { canClaim, canEditPool, canGiveImage, imageText, mayRelease, wipes } from './vdi.js';

export function vmMenuItems(vm) {
  const capability = vm.capabilities || {};
  const isKubeVirt = vm.backend === 'kubevirt';
  const items = [];

  // Console / Terminal / RDP options
  if (capability.vnc) {
    items.push({
      icon: 'desktop',
      label: 'Console (VNC)',
      action: () => {
        select({ type: 'vm', key: vmKey(vm) });
        state.tab = 'console';
        renderContent();
        markRendered();
      },
    });
  }
  if (capability.tty) {
    items.push({
      icon: 'terminal',
      label: 'Terminal (Serial)',
      action: () => {
        select({ type: 'vm', key: vmKey(vm) });
        state.tab = 'terminal';
        renderContent();
        markRendered();
      },
    });
  }
  if (capability.rdp) {
    items.push({
      icon: 'desktop',
      label: 'RDP Console',
      action: () => {
        select({ type: 'vm', key: vmKey(vm) });
        state.tab = 'rdp';
        renderContent();
        markRendered();
      },
    });
  }
  if (!capability.vnc && !capability.tty && !capability.rdp) {
    items.push({
      icon: 'info',
      label: 'Open summary',
      action: () => select({ type: 'vm', key: vmKey(vm) }),
    });
  }

  items.push({ separator: true });

  // Power actions
  if (capability.start !== false) {
    items.push({
      icon: 'play',
      label: 'Start',
      mutate: true,
      disabled: !!vm.running,
      action: () => vmAction(vm, 'start'),
    });
  }
  if (capability.stop !== false) {
    items.push({
      icon: 'stop',
      label: 'Stop',
      mutate: true,
      disabled: !vm.running,
      action: () => vmAction(vm, 'stop'),
    });
  }
  if (capability.start !== false && capability.stop !== false) {
    items.push({
      icon: 'restart',
      label: 'Restart',
      mutate: true,
      disabled: !vm.running,
      action: () => vmAction(vm, 'restart'),
    });
  }

  // Cluster actions
  if (isKubeVirt) {
    items.push({ separator: true });
    items.push({
      icon: 'migrate',
      label: 'Migrate…',
      mutate: true,
      disabled: !(vm.ready && vm.liveMigratable),
      title: vm.liveMigratable ? 'Live-migrate to another node' : 'Not live-migratable (persistent RWO disk)',
      action: () => migrateVM(vm),
    });

    if (capability.snapshots) {
      items.push({
        icon: 'camera',
        label: 'Take snapshot',
        mutate: true,
        action: async () => {
          try {
            await post(vm, '/snapshots', {});
            toast('Snapshot started');
            refresh(true);
          } catch (e) {
            toast(e.message);
          }
        },
      });
    }

    items.push({
      icon: 'clone',
      label: 'Clone…',
      mutate: true,
      action: () => cloneVM(vm),
    });

    items.push({
      icon: 'template',
      label: vm.isTemplate ? 'Unmark template' : 'Convert to template',
      mutate: true,
      action: () => vmAction(vm, 'template'),
    });

    items.push({
      icon: 'plus',
      label: 'Add tag…',
      mutate: true,
      action: () => addTag(vm),
    });
  }

  // Drag-equivalent actions: Assign to Pool and Move to Backend
  items.push({ separator: true });

  items.push({
    icon: 'folder',
    label: 'Assign to pool…',
    mutate: true,
    action: () => assignToPool(vm),
  });

  items.push({
    icon: 'server',
    label: 'Move to backend…',
    mutate: true,
    action: () => moveToBackend(vm),
  });

  if (isKubeVirt) {
    items.push({
      icon: 'download',
      label: 'Export…',
      mutate: true,
      disabled: !!vm.running,
      title: vm.running ? 'Stop the VM to export its disk' : 'Download a disk backup',
      action: () => exportVM(vm),
    });
  }

  // Delete action
  if (capability.delete !== false) {
    items.push({ separator: true });
    items.push({
      icon: 'trash',
      label: 'Delete',
      danger: true,
      mutate: true,
      action: () => vmAction(vm, 'delete'),
    });
  }

  return items;
}

// The menu equivalents of a drag onto a pool and onto a backend.
async function assignToPool(vm) {
  await loadPools();
  const NONE = '';
  const paths = (poolState().folders || []).map((f) => f.path);
  const answer = await ask({
    title: `Assign ${vm.name} to a pool`,
    note: 'A pool only groups guests. The guest itself is not touched.',
    fields: [
      ...(paths.length ? [{ name: 'path', label: 'Pool', type: 'select', optional: true, options: [...paths, { value: NONE, label: 'No pool' }], value: paths[0] }] : []),
      { name: 'fresh', label: paths.length ? 'Or a new pool' : 'New pool', placeholder: 'prod/web', optional: paths.length > 0 },
    ],
    action: 'Assign',
  });
  if (!answer) return;
  const path = answer.fresh || answer.path;
  const ref = vm.id || vmKey(vm);
  try {
    if (path === NONE) {
      await api(`/api/folders/members?ref=${encodeURIComponent(ref)}`, { method: 'DELETE' });
      toast(`${vm.name} is in no pool`);
    } else {
      await sendJSON('/api/folders/members', { path, ref });
      toast(`Added ${vm.name} to ${path}`);
    }
    await loadPools();
    refresh(true);
  } catch (err) { toast(err.message); }
}

async function moveToBackend(vm) {
  let dests = [];
  try { dests = (await api('/api/move/destinations')).destinations || []; } catch { /* none */ }
  const available = [...new Set(dests.filter((d) => d.can && d.backend !== vm.backend).map((d) => d.backend))];
  if (!available.length) {
    toast(`No other backend can receive ${vm.name}.`);
    return;
  }
  const answer = await ask({
    title: `Move ${vm.name} to another backend`,
    note: 'The next step shows the plan. Nothing happens before you accept it.',
    fields: [{ name: 'backend', label: 'Backend', type: 'select', options: available, value: available[0] }],
    action: 'Show the plan',
  });
  if (!answer) return;
  const ref = vm.id || vmKey(vm);
  try {
    showMoveDialog(ref, answer.backend, await sendJSON('/api/move/preflight', { ref, toBackend: answer.backend }));
  } catch (e) { toast(`Could not plan the move: ${e.message}`); }
}

// The menu for several selected VMs. Start and Stop act on those they can act
// on, and say how many that is.
export function bulkMenuItems(vms) {
  const stopped = vms.filter((v) => !v.running);
  const running = vms.filter((v) => v.running);
  const item = (act, label, ic, list) => ({
    icon: ic, label: `${label} ${countVMs(list.length)}${act === 'tag' ? '…' : ''}`, mutate: true, disabled: !list.length, action: () => bulkAction(list, act),
  });
  return [
    { heading: `${countVMs(vms.length)} selected` },
    item('start', 'Start', 'play', stopped),
    item('stop', 'Stop', 'stop', running),
    item('restart', 'Restart', 'restart', running),
    { separator: true },
    item('snapshot', 'Snapshot', 'camera', vms),
    item('tag', 'Tag', 'plus', vms),
    {
      icon: 'check',
      label: 'Clear the selection',
      action: () => { state.selectedVMKeys.clear(); renderTree(); renderContent(); markRendered(); },
    },
    { separator: true },
    { ...item('delete', 'Delete', 'trash', vms), danger: true },
  ];
}

export function ctMenuItems(c) {
  const running = c.phase === 'Running';
  return [
    {
      icon: 'terminal',
      label: 'Terminal',
      action: () => {
        select({ type: 'ct', key: ctKey(c) });
        state.ctTab = 'terminal';
        renderContent();
        markRendered();
      },
    },
    { separator: true },
    {
      icon: 'play',
      label: 'Start',
      mutate: true,
      disabled: running,
      action: () => ctAction(c, 'start'),
    },
    {
      icon: 'stop',
      label: 'Stop',
      mutate: true,
      disabled: !running,
      action: () => ctAction(c, 'stop'),
    },
    { separator: true },
    {
      icon: 'trash',
      label: 'Delete',
      danger: true,
      mutate: true,
      action: () => ctAction(c, 'delete'),
    },
  ];
}

export function nodeMenuItems(nodeName) {
  const items = [
    {
      icon: 'server',
      label: 'View node',
      action: () => select({ type: 'node', name: nodeName }),
    },
  ];

  // Entries a capability adds for this node, for example the power actions of
  // the machine that carries it.
  const extra = capabilityMenuItems('node', nodeName);
  if (extra.length) {
    items.push({ separator: true }, ...extra);
  }

  items.push({ separator: true });
  items.push({
    icon: 'pause',
    label: 'Cordon',
    mutate: true,
    disabled: true,
    title: 'Cordon not supported on this backend',
    action: () => {},
  });
  items.push({
    icon: 'migrate',
    label: 'Drain',
    mutate: true,
    disabled: true,
    title: 'Drain not supported on this backend',
    action: () => {},
  });

  return items;
}


export function namespaceMenuItems(ns) {
  const nsVMs = state.vms.filter((v) => (v.namespace || '(none)') === ns);
  const running = nsVMs.filter((v) => v.running);
  const stopped = nsVMs.filter((v) => !v.running);

  return [
    {
      icon: 'folder',
      label: 'View namespace',
      action: () => select({ type: 'namespace', name: ns }),
    },
    { separator: true },
    {
      icon: 'play',
      label: 'Start all VMs',
      mutate: true,
      disabled: stopped.length === 0,
      action: () => bulkAction(stopped, 'start'),
    },
    {
      icon: 'stop',
      label: 'Stop all VMs',
      mutate: true,
      disabled: running.length === 0,
      action: () => bulkAction(running, 'stop'),
    },
  ];
}

export function poolMenuItems(folder) {
  const n = (folder.members || []).length;
  return [
    {
      icon: 'play',
      label: 'Start all',
      mutate: true,
      disabled: n === 0,
      action: () => poolPower(folder, 'start'),
    },
    {
      icon: 'stop',
      label: 'Stop all',
      mutate: true,
      disabled: n === 0,
      action: () => poolPower(folder, 'stop'),
    },
    {
      icon: 'restart',
      label: 'Restart all',
      mutate: true,
      disabled: n === 0,
      action: () => poolPower(folder, 'restart'),
    },
    { separator: true },
    {
      icon: 'plus',
      label: 'New subpool…',
      mutate: true,
      action: () => newPool(folder.path),
    },
    {
      icon: 'trash',
      label: 'Delete pool',
      danger: true,
      mutate: true,
      action: async () => {
        if (!await confirmAction({
          title: `Delete the pool ${folder.path}?`,
          note: 'Its guests are kept. They become unassigned.',
          action: 'Delete pool',
          danger: true,
        })) return;
        try {
          await api(`/api/folders?path=${encodeURIComponent(folder.path)}`, { method: 'DELETE' });
          toast('Pool deleted');
          await loadPools();
          refresh(true);
        } catch (err) { toast(err.message); }
      },
    },
  ];
}

export function unassignedMenuItems() {
  return [
    {
      icon: 'plus',
      label: 'New pool…',
      mutate: true,
      action: () => newPool(),
    },
  ];
}

export function dataVolumeMenuItems(dv, opts = {}) {
  const isKubeVirt = state.caps?.kubevirt !== false;
  const items = [];

  if (isKubeVirt && dv.phase === 'Succeeded') {
    items.push({
      icon: 'plus',
      label: 'Create VM from this disk…',
      mutate: true,
      action: () => { openCreateDialog({ pvcSource: dv.name, pvcNamespace: dv.namespace }); },
    });
  }

  items.push({
    icon: 'trash',
    label: `Delete disk ${dv.name}`,
    danger: true,
    mutate: true,
    action: () => {
      if (typeof opts.onDelete === 'function') {
        opts.onDelete(dv);
      }
    },
  });

  return items;
}

export function imageSourceMenuItems(img, opts = {}) {
  const items = [];
  items.push({
    icon: 'plus',
    label: `Create VM from ${img.name}…`,
    mutate: true,
    action: () => { openCreateDialog({ catalogImage: img.name }); },
  });

  if (img.custom && typeof opts.onRemove === 'function') {
    items.push({
      icon: 'trash',
      label: `Remove source ${img.name}`,
      danger: true,
      mutate: true,
      action: () => opts.onRemove(img),
    });
  }

  return items;
}

export function desktopMenuItems(d, opts = {}) {
  const items = [];
  if (d.accessError) {
    items.push({ icon: 'desktop', label: 'Connect', disabled: true, title: d.accessError });
  } else if (d.updating) {
    items.push({ icon: 'desktop', label: 'Connect', disabled: true, title: 'The desktop is being updated. Try again in some minutes.' });
  } else if (d.running) {
    items.push({
      icon: 'desktop',
      label: 'Connect',
      action: () => {
        if (typeof opts.onConnect === 'function') opts.onConnect(d.id);
      },
    });
  } else if (!d.waiting) {
    items.push({
      icon: 'play',
      label: 'Start',
      mutate: true,
      action: () => {
        if (typeof opts.onStart === 'function') opts.onStart(d.id);
      },
    });
  }

  if (d.updateReady && !d.updateAccepted && !d.accessError && !d.updating) {
    items.push({
      icon: 'restart',
      label: 'Restart and update…',
      mutate: true,
      action: () => {
        if (typeof opts.onUpdate === 'function') opts.onUpdate(d.id);
      },
    });
  }

  if (!mayRelease(d)) return items;
  items.push({
    icon: 'stop',
    label: wipes(d) ? 'Take the desktop back…' : 'Release desktop',
    danger: true,
    mutate: true,
    action: () => {
      if (typeof opts.onRelease === 'function') opts.onRelease(d.id);
    },
  });

  return items;
}

export function desktopPoolMenuItems(pool, opts = {}) {
  const items = [];
  items.push({
    icon: 'plus',
    label: 'Get a desktop',
    mutate: true,
    disabled: !canClaim(pool),
    title: canClaim(pool) ? 'Claim a desktop from this pool' : 'No free desktop',
    action: () => {
      if (typeof opts.onClaim === 'function') opts.onClaim(pool.id);
    },
  });
  if (typeof opts.onSettings === 'function' && canEditPool(pool, state.me)) {
    items.push({ icon: 'cog', label: 'Settings…', mutate: true, action: () => opts.onSettings(pool.id) });
    items.push({ icon: 'expand', label: 'Size…', mutate: true, action: () => opts.onSize() });
    if (canGiveImage(pool, state.me)) items.push({ icon: 'restart', label: 'New image…', mutate: true, disabled: !!imageText(pool), action: () => opts.onImage() });
  }
  return items;
}
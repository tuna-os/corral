// One action on several VMs: asked once with the count, then every failure
// named. The bulk bar, the menu of a multiple selection and the namespace menu
// all come through here, so they ask and report in the same way.

import { api, vmKey, vmURL } from './api.js';
import { post } from './content/vm.js';
import { refresh } from './refresh.js';
import { state } from './state.js';
import { ask, confirmAction } from './ui/ask.js';
import { confirmDestroy } from './ui/confirm.js';
import { reportFailures, toast } from './ui/dom.js';

const VERBS = { start: 'Start', stop: 'Stop', restart: 'Restart', snapshot: 'Snapshot', tag: 'Tag', delete: 'Delete' };

export const countVMs = (n) => `${n} VM${n === 1 ? '' : 's'}`;

/** Live-migrate several VMs to one node (D4). `skipped` says why others stay. */
export async function migrateVMs(vms, node, skipped = []) {
  const stay = skipped.map((s) => s.reason);
  if (!await confirmAction({
    title: `Migrate ${countVMs(vms.length)} to ${node}?`,
    items: vms.map((v) => v.name),
    note: ['They keep running while they move.', ...stay.map((r) => `${r}.`)].join(' '),
    action: 'Migrate',
  })) return;
  const failures = [];
  await Promise.all(vms.map(async (vm) => {
    try { await post(vm, '/migrate', { targetNode: node }); }
    catch (e) { failures.push({ name: vm.name, error: e.message }); }
  }));
  const ok = vms.length - failures.length;
  if (ok) toast(`Migrating ${countVMs(ok)} to ${node}. Tasks shows the progress.`);
  reportFailures(`Migrate: ${failures.length} of ${vms.length} failed`, failures);
  setTimeout(() => refresh(), 800);
}

export async function bulkAction(vms, act) {
  if (!vms.length) return;
  const verb = VERBS[act];
  const names = vms.map((v) => v.name);
  const what = countVMs(vms.length);
  let tag = '';
  if (act === 'tag') {
    const answer = await ask({
      title: `Tag ${what}`,
      items: names,
      fields: [{ name: 'tag', label: 'Tag', placeholder: 'production', hint: 'Letters, digits, - _ and .' }],
      action: 'Add tag',
    });
    if (!answer) return;
    tag = answer.tag;
  } else if (act === 'delete') {
    // One name would be the wrong thing to type for a selection of many, so
    // this asks for the word instead, and lists every guest above it. The gate
    // is there to make the operator read the list. Talos keeps the disks of a
    // guest that is deleted, so the warning must not say that they go.
    const kept = vms.some((v) => v.backend === 'talos');
    if (!await confirmDestroy({
      title: `Delete ${what}${kept ? '' : ' and their disks'}?`,
      identifier: 'delete',
      label: 'Type delete to confirm',
      items: names,
      note: kept
        ? 'Talos guests keep their disks in the storage pool. Every other guest listed above loses its disks. There is no undo.'
        : 'Every guest listed above loses its disks. There is no undo.',
    })) return;
  } else if (!await confirmAction({
    title: `${verb} ${what}?`,
    items: names,
    note: act === 'stop' || act === 'restart' ? 'Anyone who uses them is disconnected.' : '',
    action: verb,
    danger: act === 'stop' || act === 'restart',
  })) return;

  // Keep what the API said about each guest, not just a tally. "2 failed"
  // tells the operator nothing they can act on: a lock, a missing disk and a
  // vanished node all need something different done next.
  let ok = 0;
  const failures = [];
  await Promise.all(vms.map(async (vm) => {
    try {
      if (act === 'snapshot') await post(vm, '/snapshots', {});
      else if (act === 'tag') await post(vm, '/tags', { tag, on: true });
      else if (act === 'delete') {
        let target = vmURL(vm);
        if (vm.backend === 'libvirt') target += `${target.includes('?') ? '&' : '?'}destroyStorage=true`;
        const res = await api(target, { method: 'DELETE' });
        if (res?.notice) toast(res.notice);
        state.selectedVMKeys.delete(vmKey(vm));
      } else await api(vmURL(vm, `/${act}`), { method: 'POST' });
      ok += 1;
    } catch (e) { failures.push({ name: vm.name, error: e.message }); }
  }));
  toast(`${verb}: ${ok} ok${failures.length ? `, ${failures.length} failed` : ''}`);
  // Only when something went wrong. A dialog after a clean run would be a box
  // to dismiss for no reason.
  reportFailures(`${verb}: ${failures.length} of ${vms.length} failed`, failures);
  setTimeout(() => refresh(), 800);
}

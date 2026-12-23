// Pool View: user-defined folders (ADR-0008) as a drag-and-drop tree, with
// backends as drop targets for a cross-backend move (ADR-0010).
//
// Two kinds of node live in this tree and they mean different things, so they
// look different and behave differently:
//
//   - A **pool** is a grouping. Dropping onto it reassigns membership and
//     touches no instance. It is instant and undoable by dragging back.
//   - A **backend** is a location. Dropping onto it proposes a *move*, which
//     stops the guest and copies its disk. It never acts on the drop — it
//     opens the preflight, which the server produced without touching
//     anything, and the operator reads it before anything happens.
//
// That asymmetry is the point. A drag is a cheap, exploratory gesture; a move
// is the most destructive thing Corral does to a running guest. The preflight
// is what lets the two coexist: you find out about the UEFI mismatch or the
// missing 20GiB by dragging, not by losing a VM.

import { vmKey } from './api.js';
import { state } from './state.js';
import { ask, confirmAction } from './ui/ask.js';
import { reportFailures } from './ui/dom.js';

// Injected by app.js so this module does not import the entry point back.
let ctx = {};
export function bindPools(helpers) { ctx = helpers; }

let pools = { folders: [], unfoldered: [] };
let destinations = [];
export const poolState = () => pools;
export const destinationsState = () => destinations;

// loadPools refreshes both halves of the tree. Failures are soft: a pool tree
// that cannot load should degrade to "no pools yet", not blank the sidebar.
export async function loadPools() {
  try {
    pools = await ctx.api('/api/folders');
  } catch {
    pools = { folders: [], unfoldered: [] };
  }
  try {
    destinations = (await ctx.api('/api/move/destinations')).destinations || [];
  } catch {
    destinations = [];
  }
}

const depthOf = (path) => path.split('/').length - 1;
const leafOf = (path) => path.split('/').pop();

// ── the tree ──────────────────────────────────────────────────────

export function renderTreePools(tree) {
  const { treeRow, vmRow, icon, esc } = ctx;

  const header = treeRow({
    lvl: 0, icon: icon('folder'), label: 'Pools',
    sub: pools.folders.length ? `${pools.folders.length}` : 'none yet',
    onclick: () => {},
  });
  header.appendChild(newPoolButton());
  if (ctx.attachContextMenu && ctx.unassignedMenuItems) ctx.attachContextMenu(header, () => ctx.unassignedMenuItems());
  tree.appendChild(header);

  for (const folder of pools.folders) {
    const row = treeRow({
      lvl: Math.min(depthOf(folder.path) + 1, 3),
      icon: icon('folder'),
      label: leafOf(folder.path),
      sub: memberSummary(folder),
      onclick: () => {},
    });
    row.title = folder.path;
    dropTargetPool(row, folder.path);
    row.appendChild(poolActions(folder));
    if (ctx.attachContextMenu && ctx.poolMenuItems) ctx.attachContextMenu(row, () => ctx.poolMenuItems(folder));
    tree.appendChild(row);

    for (const vm of folder.members || []) {
      const child = vmRow(vm, Math.min(depthOf(folder.path) + 2, 4));
      makeDraggable(child, vm);
      tree.appendChild(child);
    }
    for (const missing of folder.missing || []) {
      const gone = treeRow({
        lvl: Math.min(depthOf(folder.path) + 2, 4),
        icon: icon('cube'), label: leafOf(missing), sub: 'not found', dot: 'off',
        onclick: () => {},
      });
      // Shown rather than hidden: a pool pointing at something gone is
      // information, and a partial fleet is normal in a multi-backend setup.
      gone.classList.add('muted');
      gone.title = `${missing} — in this pool but not in the current fleet`;
      tree.appendChild(gone);
    }
  }

  // Unassigned instances are the drag source that makes the tree usable at all
  // on a fresh install, where every pool is empty.
  const unassigned = pools.unfoldered || [];
  const loose = treeRow({
    lvl: 0, icon: icon('cube'), label: 'Unassigned',
    sub: unassigned.length ? `${unassigned.length}` : 'none',
    onclick: () => {},
  });
  dropTargetPool(loose, '');
  if (ctx.attachContextMenu && ctx.unassignedMenuItems) ctx.attachContextMenu(loose, () => ctx.unassignedMenuItems());
  tree.appendChild(loose);
  for (const vm of unassigned) {
    const row = vmRow(vm, 1);
    makeDraggable(row, vm);
    tree.appendChild(row);
  }

  renderBackendTargets(tree);
  void esc;
}

function memberSummary(folder) {
  const n = (folder.members || []).length;
  const missing = (folder.missing || []).length;
  const parts = [`${n} instance${n === 1 ? '' : 's'}`];
  if (missing) parts.push(`${missing} missing`);
  return parts.join(', ');
}

function renderBackendTargets(tree) {
  const { treeRow, icon } = ctx;
  if (!destinations.length) return;

  tree.appendChild(treeRow({
    lvl: 0, icon: icon('server'), label: 'Move to backend',
    sub: 'drop a VM here', onclick: () => {},
  }));

  for (const d of destinations) {
    const row = treeRow({
      lvl: 1, icon: icon('server'), label: d.backend,
      sub: d.can ? 'accepts moves' : 'unavailable',
      onclick: () => {},
    });
    if (!d.can) {
      // Greyed with the reason on hover: refusing after the drop would be
      // worse manners than not accepting it, and a target the operator cannot
      // use should say why rather than being a mystery.
      row.classList.add('disabled');
      row.title = d.reason || `${d.backend} cannot receive a moved instance`;
      tree.appendChild(row);
      continue;
    }
    row.title = `Drop a VM here to move it to ${d.backend} (the guest stops)`;
    dropTargetBackend(row, d);
    tree.appendChild(row);
  }
}

// ── Unified drag and drop ──────────────────────────────────────────

export const DRAG_TYPE = 'application/x-corral-instance';
let activeDrag = null;

export const getActiveDrag = () => activeDrag;
export const setActiveDrag = (val) => { activeDrag = val; };

/** The guests that a drag of this one moves: all of a selection it is part of. */
export function draggedVMs(vm) {
  const keys = state.selectedVMKeys;
  if (keys.size < 2 || !keys.has(vmKey(vm))) return [vm];
  return state.vms.filter((v) => keys.has(vmKey(v)));
}

function dragImage(e, text) {
  const tag = document.createElement('div');
  tag.className = 'drag-count';
  tag.textContent = text;
  document.body.appendChild(tag);
  e.dataTransfer.setDragImage(tag, -8, -8);
  setTimeout(() => tag.remove(), 0); // the browser has taken its picture by then
}

export function makeDraggable(row, vm) {
  if (document.body.classList.contains('read-only')) {
    row.draggable = false;
    return;
  }
  // vmRow already makes tree rows draggable; pool view calls this again.
  if (row.dataset.dragBound) return;
  row.dataset.dragBound = '1';
  row.draggable = true;
  row.addEventListener('dragstart', (e) => {
    if (document.body.classList.contains('read-only')) {
      e.preventDefault();
      return;
    }
    // D4: a guest in a multiple selection takes the rest along.
    const vms = draggedVMs(vm);
    activeDrag = { type: 'vm', vm, vms };
    if (vms.length > 1) dragImage(e, `${vms.length} VMs`);
    e.dataTransfer.setData(DRAG_TYPE, vm.id || (ctx.vmKey ? ctx.vmKey(vm) : vm.name));
    e.dataTransfer.setData('text/plain', vm.name);
    e.dataTransfer.effectAllowed = 'move';
    row.classList.add('dragging');
  });
  row.addEventListener('dragend', () => {
    activeDrag = null;
    row.classList.remove('dragging');
    document.querySelectorAll('.drop-target, .drop-invalid').forEach((el) => {
      el.classList.remove('drop-target', 'drop-invalid');
    });
  });
}

// dropZone wires drag events with validation and feedback. Several guests may
// be dropped where at least one of them can go. onDropMany then gets those that
// can, and the reasons for the rest. A target without it takes one at a time.
export function dropZone(row, { checkValid: checkOne, onDrop, onDropMany, defaultTitle }) {
  const origTitle = defaultTitle ?? row.title ?? '';
  const checkValid = (vm) => {
    const vms = activeDrag?.vms || [];
    if (vms.length < 2) return checkOne ? checkOne(vm) : { ok: true };
    if (!onDropMany) return { ok: false, reason: 'Move one guest at a time here: each move has its own plan to read.' };
    const all = vms.map((v) => ({ vm: v, ...(checkOne ? checkOne(v) : { ok: true }) }));
    const good = all.filter((r) => r.ok).map((r) => r.vm);
    const bad = all.filter((r) => !r.ok);
    return good.length ? { ok: true, good, bad } : { ok: false, reason: bad[0].reason };
  };

  row.addEventListener('dragenter', (e) => {
    if (!e.dataTransfer.types.includes(DRAG_TYPE)) return;
    if (document.body.classList.contains('read-only')) return;
    const vm = activeDrag?.vm;
    const validity = checkValid(vm);
    if (validity.ok) {
      e.preventDefault();
      row.classList.add('drop-target');
      row.classList.remove('drop-invalid');
    } else {
      row.classList.remove('drop-target');
      row.classList.add('drop-invalid');
      if (validity.reason) row.title = validity.reason;
    }
  });

  row.addEventListener('dragover', (e) => {
    if (!e.dataTransfer.types.includes(DRAG_TYPE)) return;
    if (document.body.classList.contains('read-only')) return;
    const vm = activeDrag?.vm;
    const validity = checkValid(vm);
    if (validity.ok) {
      e.preventDefault();
      e.dataTransfer.dropEffect = 'move';
      row.classList.add('drop-target');
      row.classList.remove('drop-invalid');
    } else {
      e.dataTransfer.dropEffect = 'none';
      row.classList.remove('drop-target');
      row.classList.add('drop-invalid');
      if (validity.reason) row.title = validity.reason;
    }
  });

  row.addEventListener('dragleave', (e) => {
    if (!row.contains(e.relatedTarget)) {
      row.classList.remove('drop-target', 'drop-invalid');
      row.title = origTitle;
    }
  });

  row.addEventListener('drop', (e) => {
    row.classList.remove('drop-target', 'drop-invalid');
    row.title = origTitle;
    if (document.body.classList.contains('read-only')) return;
    const ref = e.dataTransfer.getData(DRAG_TYPE);
    if (!ref) return;
    const vm = activeDrag?.vm || (ctx.findVM ? ctx.findVM(ref) : null);
    const validity = checkValid(vm);
    if (!validity.ok) {
      if (validity.reason) ctx.toast(validity.reason);
      return;
    }
    e.preventDefault();
    e.stopPropagation();
    if (validity.good) onDropMany(validity.good, validity.bad);
    else onDrop(vm, ref);
  });
}

// Dropping onto a pool is grouping only — no instance is touched, so it commits
// immediately rather than asking. Dragging it back undoes it.
export function dropTargetPool(row, path) {
  dropZone(row, {
    defaultTitle: path ? `Pool ${path}` : 'Unassigned pool',
    checkValid: (vm) => {
      if (vm && path !== '') {
        const folder = pools.folders.find((f) => f.path === path);
        if (folder && (folder.members || []).some((m) => (m.id && m.id === vm.id) || m.name === vm.name)) {
          return { ok: false, reason: `${vm.name} is already in pool ${path}` };
        }
      }
      return { ok: true };
    },
    onDropMany: async (vms) => {
      const failures = [];
      for (const vm of vms) {
        const ref = vm.id || vmKey(vm);
        try {
          if (path === '') await ctx.api(`/api/folders/members?ref=${encodeURIComponent(ref)}`, { method: 'DELETE' });
          else await ctx.sendJSON('/api/folders/members', { path, ref });
        } catch (e) { failures.push({ name: vm.name, error: e.message }); }
      }
      const done = vms.length - failures.length;
      if (done) ctx.toast(path === '' ? `Took ${done} VMs out of their pools` : `Added ${done} VMs to ${path}`);
      reportFailures(`${failures.length} of ${vms.length} VMs did not move`, failures);
      await loadPools();
      ctx.refresh(true);
    },
    onDrop: async (vm, ref) => {
      try {
        if (path === '') {
          await ctx.api(`/api/folders/members?ref=${encodeURIComponent(ref)}`, { method: 'DELETE' });
          ctx.toast('Removed from its pool');
        } else {
          await ctx.sendJSON('/api/folders/members', { path, ref });
          ctx.toast(`Added to ${path}`);
        }
      } catch (e) {
        ctx.toast(e.message);
        return;
      }
      await loadPools();
      ctx.refresh(true);
    },
  });
}

// Dropping onto a backend proposes a move. The drop itself only asks the server
// for a plan — safe to do on every stray drag.
export function dropTargetBackend(row, d) {
  const backend = typeof d === 'string' ? d : d.backend;
  const can = typeof d === 'string' ? true : d.can;
  const reason = typeof d === 'string' ? '' : d.reason;

  dropZone(row, {
    defaultTitle: can ? `Drop a VM here to move it to ${backend} (the guest stops)` : (reason || `${backend} unavailable`),
    checkValid: (vm) => {
      if (!can) {
        return { ok: false, reason: reason || `${backend} cannot receive a moved instance` };
      }
      if (vm && vm.backend === backend && (!vm.context || vm.context === (d.context || ''))) {
        return { ok: false, reason: `${vm.name} is already on backend ${backend}` };
      }
      return { ok: true };
    },
    onDrop: async (vm, ref) => {
      let plan;
      try {
        plan = await ctx.sendJSON('/api/move/preflight', { ref, toBackend: backend });
      } catch (e) {
        ctx.toast(`Could not plan the move: ${e.message}`);
        return;
      }
      showMoveDialog(ref, backend, plan);
    },
  });
}

// ── the confirmation ──────────────────────────────────────────────

// showMoveDialog renders the preflight in full. Everything the server said is
// shown, including the warnings on a refused plan — fixing the refusal does not
// make the IP change go away, and an operator who reads this once should have
// read all of it.
export function showMoveDialog(ref, backend, plan) {
  const { esc } = ctx;
  document.querySelectorAll('.move-dialog').forEach((d) => d.remove());

  const list = (items, cls) => (items || []).length
    ? `<ul class="${cls}">${items.map((i) => `<li>${esc(typeof i === 'string' ? i : i.reason)}${
        i && i.remedy ? `<div class="muted">${esc(i.remedy)}</div>` : ''}</li>`).join('')}</ul>`
    : '';

  const steps = (plan.steps || []).map(
    (s, i) => `<li><b>${i + 1}. ${esc(s.name)}</b> <span class="muted">${esc(s.detail || '')}</span></li>`,
  ).join('');

  const el = document.createElement('div');
  el.className = 'modal move-dialog';
  el.innerHTML = `
    <div class="modal-card">
      <h2>Move ${esc(plan.source?.name || '')} to ${esc(backend)}</h2>
      <p class="lede">This is not a live migration. The guest stops for the whole
        move and comes back with a new MAC address and almost certainly a new IP.</p>
      ${plan.ok ? '' : '<h3 class="bad">This move cannot run</h3>' + list(plan.refusals, 'refusals')}
      <h3>Plan</h3><ol class="steps">${steps}</ol>
      ${(plan.warnings || []).length ? `<h3>Warnings</h3>${list(plan.warnings, 'warnings')}` : ''}
      ${(plan.dropped || []).length ? `<h3>Not carried over</h3>${list(plan.dropped, 'dropped')}` : ''}
      <label class="check"><input type="checkbox" id="move-delete-source">
        Delete the source afterwards
        <span class="muted">(off by default — a stopped source is recoverable)</span></label>
      <div class="modal-actions">
        <button class="btn" id="move-cancel">Cancel</button>
        <button class="btn primary" id="move-go" ${plan.ok ? '' : 'disabled'}>Move</button>
      </div>
    </div>`;
  document.body.appendChild(el);

  const close = () => el.remove();
  el.querySelector('#move-cancel').onclick = close;
  el.onclick = (e) => { if (e.target === el) close(); };

  el.querySelector('#move-go').onclick = async () => {
    const go = el.querySelector('#move-go');
    go.disabled = true;
    go.textContent = 'Moving…';
    try {
      const result = await ctx.sendJSON('/api/move', {
        ref, toBackend: backend,
        deleteSource: el.querySelector('#move-delete-source').checked,
      });
      close();
      ctx.toast(`Moved to ${backend}/${result.destination?.name || ''} — created stopped`);
    } catch (e) {
      go.disabled = false;
      go.textContent = 'Move';
      ctx.toast(`Move failed: ${e.message}`);
      return;
    }
    await loadPools();
    ctx.refresh(true);
  };
}

// ── pool management ───────────────────────────────────────────────

function newPoolButton() {
  const b = document.createElement('button');
  b.className = 'btn xs tree-inline';
  b.textContent = '+';
  b.title = 'New pool (use a/b for a nested one)';
  b.setAttribute('aria-label', 'New pool');
  b.onclick = (e) => { e.stopPropagation(); newPool(); };
  return b;
}

// Ask for a pool path and create it, under `parent` when there is one.
export async function newPool(parent = '') {
  const answer = await ask({
    title: parent ? `New pool in ${parent}` : 'New pool',
    fields: [{
      name: 'path', label: 'Name', placeholder: parent ? 'web' : 'prod/web',
      hint: 'Use / for a pool inside a pool.',
      check: (v) => (/^\/|\/$|\/\//.test(v) ? 'A name is missing next to a /.' : ''),
    }],
    action: 'Create pool',
  });
  if (!answer) return;
  try {
    await ctx.sendJSON('/api/folders', { path: parent ? `${parent}/${answer.path}` : answer.path });
  } catch (err) {
    ctx.toast(err.message);
    return;
  }
  await loadPools();
  ctx.refresh(true);
}

const POOL_VERBS = { start: 'Start', stop: 'Stop', restart: 'Restart' };

// Start, stop or restart every instance in a pool: asked once with the count,
// then every failure named. The buttons on the row and its menu both use it.
export async function poolPower(folder, action) {
  const verb = POOL_VERBS[action];
  const n = (folder.members || []).length;
  if (!await confirmAction({
    title: `${verb} all ${n} instance${n === 1 ? '' : 's'} in ${folder.path}?`,
    items: (folder.members || []).map((m) => m.name || m.id),
    note: action === 'start' ? '' : 'Anyone who uses them is disconnected.',
    action: verb,
    danger: action !== 'start',
  })) return;
  let result;
  try {
    result = await ctx.sendJSON('/api/folders/action', { path: folder.path, action });
  } catch (err) {
    ctx.toast(err.message);
    return;
  }
  const outcomes = result.members || [];
  ctx.toast(summariseOutcomes(action, outcomes));
  reportFailures(`${verb}: some instances in ${folder.path} failed`, outcomes.filter((r) => !r.ok && !r.skipped));
  ctx.refresh(true);
}

// poolActions is the bulk-action menu: the reason pools exist. Each action fans
// out server-side and reports per member, so a heterogeneous pool where one
// backend refuses does not look like a total failure.
function poolActions(folder) {
  const wrap = document.createElement('span');
  wrap.className = 'tree-inline pool-actions';
  for (const [action, label, title] of [
    ['start', '▶', 'Start every instance in this pool'],
    ['stop', '■', 'Stop every instance in this pool'],
    ['restart', '⟳', 'Restart every instance in this pool'],
  ]) {
    const b = document.createElement('button');
    b.className = 'btn xs';
    b.textContent = label;
    b.title = title;
    b.setAttribute('aria-label', title);
    b.disabled = !(folder.members || []).length;
    b.onclick = (e) => { e.stopPropagation(); poolPower(folder, action); };
    wrap.appendChild(b);
  }
  return wrap;
}

// summariseOutcomes reports skipped separately from failed. In a pool spanning
// backends, "3 skipped" (already stopped, or unsupported here) is a normal
// outcome and reading it as 3 errors would train an operator to ignore the
// toast.
export function summariseOutcomes(action, results) {
  let ok = 0; let skipped = 0; const failed = [];
  for (const r of results) {
    if (r.skipped) skipped++;
    else if (r.ok) ok++;
    else failed.push(r.name);
  }
  const parts = [`${action}: ${ok} ok`];
  if (skipped) parts.push(`${skipped} skipped`);
  if (failed.length) parts.push(`${failed.length} failed (${failed.slice(0, 3).join(', ')})`);
  return parts.join(', ');
}

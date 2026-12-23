// VM and template tables: the inventory grid the Datacenter, Node and
// Namespace screens share.

import { findVM, vmKey } from '../api.js';
import { bulkAction } from '../bulk.js';
import { deleteVM, vmClicked, vmRowMenu } from '../gestures.js';
import { refresh } from '../refresh.js';
import { select, syncRoute } from '../router.js';
import { mountGrid } from '../grid.js';
import { icon } from '../icons.js';
import { vmMenuItems } from '../menus.js';
import { makeDraggable } from '../pools.js';
import { state } from '../state.js';
import { renderTree } from '../tree.js';
import { esc, toast } from '../ui/dom.js';
import { attachContextMenu, openMenuFrom } from '../ui/menu.js';
import { post, vmAction } from './vm.js';

export function vmTable(list) {
  if (!list.length) return `<p class="console-msg">No virtual machines.</p>`;
  return `<div class="bulkbar" hidden>
      <span class="bulkbar-count">0 selected</span>
      <button class="btn sm" data-bulk="start">${icon('play')} Start</button>
      <button class="btn sm" data-bulk="stop">${icon('stop')} Stop</button>
      <button class="btn sm" data-bulk="restart">${icon('restart')} Restart</button>
      <button class="btn sm" data-bulk="snapshot">${icon('camera')} Snapshot</button>
      <button class="btn sm" data-bulk="tag">Tag…</button>
      <button class="btn sm danger" data-bulk="delete">${icon('trash')} Delete</button>
      <button class="btn sm ghost" data-clear-selection>Clear</button>
    </div>
    <div class="vm-grid"></div>`;
}

const VM_GRID_COLUMNS = [
  { id: 'name', label: 'Name', width: 220 },
  { id: 'status', label: 'Status', width: 130, render: (vm) => {
    const value = document.createElement('span');
    const active = vm.running || (vm.status && (vm.status.includes('Starting') || vm.status.includes('Creating')));
    value.innerHTML = `<span class="dot ${vm.ready ? 'on' : active ? 'mid' : 'off'}"></span> `;
    value.append(document.createTextNode(vm.status || '—'));
    return value;
  } },
  { id: 'node', label: 'Node', width: 150, value: (vm) => vm.node || '—' },
  { id: 'namespace', label: 'Namespace', width: 150 },
  { id: 'cpu', label: 'CPU', width: 80 },
  { id: 'mem', label: 'Mem', width: 100 },
  { id: 'ip', label: 'IP', width: 150, value: (vm) => vm.ip || '—' },
  { id: 'tags', label: 'Tags', width: 160, value: (vm) => (vm.tags || []).join(', '), render: (vm) => {
    const chips = document.createElement('span');
    for (const t of vm.tags || []) {
      const chip = document.createElement('span');
      chip.className = 'chip mini';
      chip.textContent = t;
      chips.appendChild(chip);
    }
    return chips;
  } },
  // One action on every row, and the action is the one the row's state allows.
  //
  // Until now every action here needed a checkbox and then the bulk bar above,
  // or opening the guest. Cockpit's machine list puts a single button on each
  // row and swaps it between Run and Shut down with the guest's state, so the
  // common case costs one click and the button never offers something the
  // guest cannot do. The rest of the actions stay one menu away, which is the
  // same set the row's right-click already offers.
  { id: 'actions', label: 'Actions', width: 128, plain: true, render: (vm) => {
    const wrap = document.createElement('span');
    wrap.className = 'row-acts';
    const up = vm.running || (vm.status && (vm.status.includes('Starting') || vm.status.includes('Creating')));
    const act = up ? 'stop' : 'start';
    const primary = document.createElement('button');
    primary.type = 'button';
    primary.className = 'btn sm';
    primary.dataset.rowAction = act;
    primary.title = up ? `Stop ${vm.name}` : `Start ${vm.name}`;
    primary.setAttribute('aria-label', primary.title);
    primary.innerHTML = icon(up ? 'stop' : 'play');
    primary.onclick = async (event) => {
      // The row itself opens the guest, so an action inside it must not also.
      event.stopPropagation();
      primary.disabled = true;
      await vmAction(vm, act);
      primary.disabled = false;
    };
    const more = document.createElement('button');
    more.type = 'button';
    more.className = 'btn sm ghost';
    more.dataset.rowAction = 'more';
    more.title = `More actions for ${vm.name}`;
    more.setAttribute('aria-label', more.title);
    more.textContent = '\u22ef';
    more.onclick = (event) => {
      event.stopPropagation();
      openMenuFrom(more, () => vmMenuItems(vm));
    };
    wrap.append(primary, more);
    return wrap;
  } },
];

// The mounted grid, kept across renders.
//
// Each poll rebuilds the markup around the grid, which hands us a fresh empty
// .vm-grid placeholder and would mean mounting a second grid and throwing the
// first away — along with the focused row, a checkbox mid-click and a column
// being dragged. Instead the previously mounted grid is moved into the new
// placeholder's position and fed the new rows, so its DOM is never rebuilt.
// This is the same thing renderDatacenter does with its widget dashboard,
// arranged so the three views that share this table all get it without any of
// them restructuring their markup.
//
// One grid is enough because only one .vm-grid is ever on screen: the
// Datacenter, Node and Namespace views each render one, and the template table
// beside it is a plain table, not a grid.
let gridHost = null;
let gridHandle = null;

// A sort and filters that arrived in the address before the grid existed: a
// pasted link opens on a cold page, and the grid mounts only after the first
// fleet load. Held here and applied the moment the grid is mounted.
let pendingAddress = null;

// What the address should say about the grid: its sort and filters, or null
// when no grid is on screen. The grid outlives the screens that show it, so
// "mounted" is not enough; it has to be in the page right now.
export function inventoryGridAddress() {
  if (!gridHandle || !gridHost?.isConnected) return null;
  const a = gridHandle.addressable();
  return a.sort.length || Object.keys(a.filters).length ? a : null;
}

// Apply a sort and filters from the address, now or on the next mount.
export function applyInventoryGridAddress(address) {
  if (!address) return;
  if (gridHandle) gridHandle.applyAddressable(address);
  else pendingAddress = address;
}

export function bindVMTable(root, list) {
  const bar = root.querySelector('.bulkbar');
  if (!bar) return;
  const selectedKeys = () => [...state.selectedVMKeys];
  const update = () => {
    // The grid outlives content renders (gridHost is moved, not remounted),
    // so the mount-time `bar` goes stale: a ticked checkbox would update a
    // detached node and the bar would stay hidden until the next render.
    // Resolve the live bar every time instead.
    const live = document.querySelector('#content .bulkbar') || bar;
    const n = state.selectedVMKeys.size;
    live.hidden = n === 0;
    live.querySelector('.bulkbar-count').textContent = `${n} selected`;
  };
  const placeholder = root.querySelector('.vm-grid');
  if (gridHost && gridHandle && placeholder && placeholder !== gridHost) {
    // Reuse the live grid: take the placeholder's place, then re-render with
    // the new rows (which diffs them — see grid.js).
    //
    // Focus and the grid's own scroll position are restored by refresh() in
    // refresh.js, not here: the view has already replaced the markup around this
    // grid by the time we run, and that is what blurs the focused row, so the
    // only place that can still see where focus was is before the render.
    placeholder.replaceWith(gridHost);
    gridHandle.update(list);
  } else if (placeholder) {
    gridHandle = mountGrid(placeholder, {
      id: 'vms', columns: VM_GRID_COLUMNS, rows: list, rowKey: vmKey,
      selected: state.selectedVMKeys, checkClass: 'vm-check', checkAllClass: 'vm-check-all',
      onRowClick: (vm) => { select({ type: 'vm', key: vmKey(vm) }); vmClicked(vmKey(vm)); },
      onRowDelete: deleteVM,
      onSelectionChange: () => { update(); renderTree(); },
      decorateRow: (tr, vm) => {
        attachContextMenu(tr, () => vmRowMenu(vm));
        makeDraggable(tr, vm);
        tr.dataset.open = `vm:${vmKey(vm)}`;
      },
      // A sort or a filter changed: put it in the address, so the list on
      // screen is the list a copied link opens.
      onStateChange: () => syncRoute(),
    });
    gridHost = gridHandle ? placeholder : null;
    if (gridHandle && pendingAddress) {
      gridHandle.applyAddressable(pendingAddress);
      pendingAddress = null;
    }
  }

  bar.querySelectorAll('[data-bulk]').forEach((b) => {
    b.onclick = (e) => {
      e.stopPropagation();
      bulkAction(selectedKeys().map(findVM).filter(Boolean), b.dataset.bulk);
    };
  });

  bar.querySelector('[data-clear-selection]').onclick = () => {
    state.selectedVMKeys.clear();
    gridHandle?.refresh();
    update();
    renderTree();
  };

  update();
}

// Templates section of the Datacenter/library view (#49) — VMs already
// marked via the "Make template" action (POST .../template) surfaced as a
// managed list, per the issue's "surface those templates here" ask. Reuses
// the same mark-template endpoint to unmark/remove from here.
export function templateTable(list) {
  if (!list.length) return `<p class="muted">No templates. Mark a VM as a template from its detail page.</p>`;
  return `<table class="template-table"><thead><tr><th>Name</th><th>Namespace</th><th>CPU</th><th>Mem</th><th></th></tr></thead><tbody>
    ${list.map((v) => `<tr data-key="${esc(vmKey(v))}">
      <td>${esc(v.name)}</td><td>${esc(v.namespace)}</td><td>${v.cpu}</td><td>${esc(v.mem)}</td>
      <td><button class="btn sm danger" data-untemplate="${esc(vmKey(v))}">Unmark</button></td>
    </tr>`).join('')}
    </tbody></table>`;
}

export function bindTemplateTable(root) {
  root.querySelectorAll('[data-untemplate]').forEach((b) => {
    b.onclick = async (e) => {
      e.stopPropagation();
      const vm = findVM(b.dataset.untemplate);
      if (!vm) return;
      try { await post(vm, '/template', { on: false }); toast('Template mark removed'); }
      catch (err) { toast(err.message); }
      setTimeout(refresh, 600);
    };
  });
  // Scoped to the template table: the inventory grid binds its own rows.
  root.querySelectorAll('.template-table tr[data-key]').forEach((tr) => {
    const vm = findVM(tr.dataset.key);
    if (vm) attachContextMenu(tr, () => vmMenuItems(vm));
    tr.onclick = (e) => {
      if (e.target.closest('button')) return;
      select({ type: 'vm', key: tr.dataset.key });
    };
    tr.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') {
        if (!e.target.closest('button')) {
          e.preventDefault();
          select({ type: 'vm', key: tr.dataset.key });
        }
      }
    });
  });
}
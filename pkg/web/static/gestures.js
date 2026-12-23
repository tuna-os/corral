// What a gesture on a guest does, wherever the guest is drawn: the tree, the
// inventory list, the topology. The rules are in docs/client-gestures.md, and
// the IDs below (F2, F5, …) are from that page.

import { findVM, vmKey } from './api.js';
import { bulkAction } from './bulk.js';
import { ctAction } from './content/ct.js';
import { vmAction } from './content/vm.js';
import { bulkMenuItems, vmMenuItems } from './menus.js';
import { markRendered, renderContent, select } from './router.js';
import { state } from './state.js';
import { renderTree, treeView } from './tree.js';
import { hrefFor } from './ui/route.js';

const readOnly = () => document.body.classList.contains('read-only') || !state.me.admin;

/** The best console a VM has: graphical, then serial, then RDP. */
export function bestConsole(vm) {
  const cap = vm.capabilities || {};
  if (cap.vnc) return 'console';
  if (cap.tty) return 'terminal';
  return cap.rdp ? 'rdp' : null;
}

// F2 and F3: open the console. A stopped guest shows a Start button there and
// is not started. A template has nothing to show, so its details stay open.
function openVMConsole(key) {
  const vm = findVM(key);
  const tab = vm && !vm.isTemplate && bestConsole(vm);
  if (tab) select({ type: 'vm', key }, tab);
}

export function openCTConsole(key) {
  state.ctTab = 'terminal';
  select({ type: 'ct', key });
}

// The first click of a double-click already opens the guest's page, so the row
// is gone, or redrawn, by the time the second one lands. The browser then
// sends no dblclick to it, and the second click would press whatever is under
// the pointer now. So the second click is caught here, before anything else
// sees it. event.detail is the browser's own click count, which follows the
// system's double-click speed.
let opened = null;
export function guestClicked(open) {
  opened = { open, at: performance.now() };
}
export function vmClicked(key) { guestClicked(() => openVMConsole(key)); }
export function ctClicked(key) { guestClicked(() => openCTConsole(key)); }

document.addEventListener('click', (e) => {
  const first = opened;
  opened = null;
  if (!first || e.detail !== 2 || performance.now() - first.at > 1000) return;
  e.preventDefault();
  e.stopPropagation();
  first.open();
}, true);

// F8: the middle button opens a guest in a new tab, as it does with a link. A
// row says which guest it is in data-open, as the address has it.
export function openInNewTab(sel, tab = 'summary') {
  window.open(hrefFor({ view: treeView, sel, tab }), '_blank', 'noopener');
}
const middle = (e) => (e.button === 1 ? e.target.closest?.('[data-open]') : null);
// The press would otherwise start the browser's own scrolling.
document.addEventListener('mousedown', (e) => { if (middle(e)) e.preventDefault(); });
document.addEventListener('auxclick', (e) => {
  const row = middle(e);
  if (!row) return;
  e.preventDefault();
  openInNewTab(row.dataset.open);
});

const selectedVMs = () => [...state.selectedVMKeys].map(findVM).filter(Boolean);
const inSelection = (vm) => state.selectedVMKeys.size > 1 && state.selectedVMKeys.has(vmKey(vm));

/** Add a VM to the multiple selection, or take it out (F6, F9). */
export function toggleSelected(key) {
  if (!state.selectedVMKeys.delete(key)) state.selectedVMKeys.add(key);
  renderTree();
  renderContent();
  markRendered();
}

/**
 * The menu for a VM's row. Inside a multiple selection it acts on all of it
 * (F5); anywhere else on that one VM. Select is how a finger, which has no Ctrl
 * key, starts a multiple selection (F7).
 */
export function vmRowMenu(vm) {
  if (inSelection(vm)) return bulkMenuItems(selectedVMs());
  const items = vmMenuItems(vm);
  const at = items.findIndex((it) => it.separator);
  const on = state.selectedVMKeys.has(vmKey(vm));
  items.splice(at < 0 ? items.length : at, 0, {
    icon: 'expand',
    label: 'Open in a new tab',
    action: () => openInNewTab(`vm:${vmKey(vm)}`),
  }, {
    icon: 'check',
    label: on ? 'Deselect' : 'Select',
    action: () => toggleSelected(vmKey(vm)),
  });
  return items;
}

/** The Delete key (F11). Every path from here asks for a typed name. */
export function deleteVM(vm) {
  if (readOnly()) return;
  if (inSelection(vm)) bulkAction(selectedVMs(), 'delete');
  else if (vm.capabilities?.delete !== false) vmAction(vm, 'delete');
}
export function deleteCT(c) {
  if (!readOnly()) ctAction(c, 'delete');
}

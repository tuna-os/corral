// Container (CT) screen and actions.

import { registerScreen } from '../ui/screens.js';
import { api, ctKey, ctURL, findCT, sendJSON } from '../api.js';
import { markRendered, select } from '../router.js';
import { refresh } from '../refresh.js';
import { connectTTY, consoleConnected, consoleGeneration, disconnectConsoles } from '../console.js';
import { icon } from '../icons.js';
import { ctClicked, deleteCT } from '../gestures.js';
import { ctMenuItems } from '../menus.js';
import { state } from '../state.js';
import { bindBreadcrumb, breadcrumb } from '../ui/breadcrumb.js';
import { confirmPower } from '../ui/ask.js';
import { $, esc, toast } from '../ui/dom.js';
import { bindTabs, tabStrip } from '../ui/tabs.js';
import { attachContextMenu } from '../ui/menu.js';
import { confirmDestroy } from '../ui/confirm.js';

export function ctTable(list) {
  if (!list.length) return '';
  return `<table><thead><tr>
      <th>Name</th><th>Status</th><th>Node</th><th>Namespace</th><th>CPU</th><th>Mem</th><th>Privileged</th>
    </tr></thead><tbody>
    ${list.map((c) => `<tr data-ctkey="${esc(ctKey(c))}">
      <td>${esc(c.name)}</td>
      <td><span class="dot ${c.ready ? 'on' : c.phase === 'Stopped' ? 'off' : 'mid'}"></span> ${esc(c.phase)}</td>
      <td>${esc(c.node || '—')}</td><td>${esc(c.namespace)}</td>
      <td>${c.cpu || '—'}</td><td>${esc(c.mem || '—')}</td><td>${c.privileged ? 'yes' : 'no'}</td>
    </tr>`).join('')}
    </tbody></table>`;
}

export function bindCTTable(root) {
  root.querySelectorAll('tr[data-ctkey]').forEach((tr) => {
    const c = findCT(tr.dataset.ctkey);
    if (c) attachContextMenu(tr, () => ctMenuItems(c));
    tr.dataset.open = `ct:${tr.dataset.ctkey}`;
    tr.onclick = () => { select({ type: 'ct', key: tr.dataset.ctkey }); ctClicked(tr.dataset.ctkey); };
    tr.addEventListener('keydown', (e) => {
      if (e.key === 'Delete' && c) { e.preventDefault(); deleteCT(c); return; }
      if (e.key === 'Enter' || e.key === ' ') {
        if (!e.target.closest('button')) {
          e.preventDefault();
          select({ type: 'ct', key: tr.dataset.ctkey });
        }
      }
    });
  });
}

// Container (CT) detail view (#50) — simpler than a VM's: no VNC/hardware/
// snapshots, just Summary + Terminal (exec, not a serial console — see
// ttyBridge's VM-vs-CT dispatch) and start/stop/delete.
const CT_TABS = [['summary', 'Summary'], ['hardware', 'Hardware'], ['terminal', 'Terminal']];

// The terminal on screen, so that a poll does not reconnect it.
let live = null;

export function renderCT(main, c) {
  const running = c.phase === 'Running';
  const trail = [
    { label: 'Datacenter', go: () => select({ type: 'dc' }) },
    c.namespace ? { label: c.namespace, go: () => select({ type: 'namespace', name: c.namespace }) } : null,
    { label: c.name },
  ];
  const head = `
    ${breadcrumb(trail)}
    <div class="page-head">
      <h1>${icon('cube')} ${esc(c.name)}</h1>
      <span class="pill ${c.ready ? 'on' : 'off'}">${esc(c.phase)}</span>
      <div class="toolbar">
        <button class="btn" data-ctact="start" ${running ? 'disabled' : ''}>${icon('play')} Start</button>
        <button class="btn" data-ctact="stop" ${running ? '' : 'disabled'}>${icon('stop')} Stop</button>
        <button class="btn danger" data-ctact="delete">${icon('trash')} Delete</button>
      </div>
    </div>
    ${tabStrip(CT_TABS, state.ctTab, 'cttab', `${c.name} views`)}`;
  // An open terminal stays where it is and only the part above it is redrawn.
  const want = ctKey(c);
  const keep = live?.want === want && (consoleConnected() || live.running === running) && live.gen === consoleGeneration() && state.ctTab === 'terminal' && main.contains(live.body);
  if (keep) main.querySelector('.guest-head').innerHTML = head;
  else main.innerHTML = `<div class="guest-head">${head}</div><div id="ct-tab-body" role="tabpanel" aria-label="${esc(state.ctTab)}"></div>`;

  bindBreadcrumb(main, trail);
  main.querySelectorAll('[data-ctact]').forEach((b) => {
    b.onclick = () => ctAction(c, b.dataset.ctact);
  });
  bindTabs(main, 'cttab', (id) => { disconnectConsoles(); state.ctTab = id; renderCT(main, c); markRendered(); });
  if (keep) return;

  const body = $('#ct-tab-body');
  if (state.ctTab === 'summary') {
    body.innerHTML = `<dl class="props">
      <dt>Status</dt><dd>${esc(c.phase)}</dd>
      <dt>Namespace</dt><dd>${esc(c.namespace)}</dd>
      <dt>Image</dt><dd><code>${esc(c.image || '—')}</code></dd>
      <dt>vCPUs</dt><dd>${c.cpu || '—'}</dd>
      <dt>Memory</dt><dd>${esc(c.mem || '—')}</dd>
      <dt>Privileged</dt><dd>${c.privileged ? 'yes' : 'no'}</dd>
      <dt>Storage</dt><dd>${c.privileged
        ? `<code>/</code> — persistent full rootfs (${esc(c.name)}-data PVC, distrobox-style: package installs and dotfiles survive Stop/Start)`
        : `<code>/data</code> only (${esc(c.name)}-data PVC) — everything else resets on Stop/Start`}</dd>
    </dl>`;
  } else if (state.ctTab === 'terminal') {
    disconnectConsoles(); // one that belongs to a run that has ended
    connectTTY({ namespace: c.namespace, name: c.name, running }, body, { what: 'container', start: () => ctAction(c, 'start') });
    live = { want, running, body, gen: consoleGeneration() };
  } else if (state.ctTab === 'hardware') {
    body.innerHTML = `<div class="hw-edit">
      <label>vCPUs <input id="ct-hw-cpu" type="number" value="${c.cpu || 1}" min="1"></label>
      <label>Memory <input id="ct-hw-mem" value="${esc(c.mem || '512Mi')}"></label>
      <button class="btn primary" id="ct-hw-apply">Apply</button>
    </div>`;
    $('#ct-hw-apply').onclick = async () => {
      const cpu = parseInt($('#ct-hw-cpu').value, 10) || 0;
      const mem = $('#ct-hw-mem').value.trim();
      try {
        await sendJSON(ctURL(c, '/scale'), { cpu, mem }, 'PUT');
        toast('Scaled — stop/start to apply if the pod rejects in-place resize');
        refresh(true);
      } catch (e) { toast(e.message); }
    };
  }
}

export async function ctAction(c, act) {
  if (act === 'delete') {
    if (!await confirmDestroy({
      title: `Delete container ${c.name}?`,
      identifier: c.name,
      label: `Type ${c.name} to confirm`,
      note: 'This removes its data volume too. There is no undo.',
    })) return;
    try {
      await api(ctURL(c), { method: 'DELETE' });
      toast('Deleted');
      select({ type: 'dc' });
    } catch (e) { toast(e.message); }
    return refresh(true);
  }
  if (!await confirmPower(act, c.name)) return;
  try {
    await api(ctURL(c, `/${act}`), { method: 'POST' });
    toast(act === 'start' ? `Starting ${c.name}…` : `Stopped ${c.name}`);
  } catch (e) { toast(e.message); }
  setTimeout(() => refresh(true), 600);
}
registerScreen('ct', renderCT);

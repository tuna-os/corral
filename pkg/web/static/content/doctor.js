// Doctor screen: cluster and local readiness checks.

import { registerScreen } from '../ui/screens.js';
import { api, sendJSON } from '../api.js';
import { icon } from '../icons.js';
import { state } from '../state.js';
import { $, esc, toast } from '../ui/dom.js';

// The pane is shared, so a finished request draws only if this page is still open.
const open = () => state.selected.type === 'doctor';

export async function renderDoctor(main) {
  main.innerHTML = `<div class="page-head"><h1>${icon('health')} Cluster health</h1>
    <button class="btn primary" id="doc-fix" hidden>Reconcile fixable</button></div>
    <p class="muted" style="margin-bottom:14px">What Corral's features need from the cluster.
      Fixable items are safe, config-only changes Corral can apply.</p>
    <div id="doc-list"><p class="muted">checking…</p></div>`;
  const list = $('#doc-list');
  let checks;
  try { checks = await api('/api/doctor'); }
  catch (e) { list.innerHTML = `<p class="console-msg">${esc(e.message)}</p>`; return; }
  if (!list.isConnected) return;
  const fixBtn = $('#doc-fix');
  fixBtn.hidden = !checks.some((c) => !c.ok && c.fixable);
  fixBtn.onclick = async () => {
    fixBtn.disabled = true; fixBtn.textContent = 'Reconciling…';
    try { await api('/api/doctor/fix', { method: 'POST' }); toast('Reconciled'); }
    catch (e) { toast(e.message); }
    if (open()) renderDoctor(main);
  };
  // What needs attention comes first; the rest keeps the order it came in.
  const sorted = [...checks].sort((a, b) => Number(a.ok) - Number(b.ok));
  const bad = checks.filter((c) => !c.ok).length;
  list.innerHTML = `<p class="doc-sum">${bad ? `${bad} of ${checks.length} checks need attention.` : `All ${checks.length} checks passed.`}</p>
    <table class="doc-table"><tbody>
    ${sorted.map((c) => `<tr>
      <td><span class="pill ${c.ok ? 'on' : 'bad'}">${c.ok ? 'OK' : 'Missing'}</span></td>
      <td><strong ${c.ok ? '' : 'class="doc-broken"'}>${esc(c.name)}</strong></td>
      <td class="${c.ok ? 'muted' : 'doc-broken'}">${esc(c.detail)}</td>
      <td>${!c.ok && c.fixable ? `<button class="btn sm" data-fix="${esc(c.name)}">Fix</button>` : ''}</td>
    </tr>`).join('')}
  </tbody></table>`;
  // Per-check fix buttons — scoped reconcile of just that item.
  list.querySelectorAll('[data-fix]').forEach((b) => {
    b.onclick = async () => {
      b.disabled = true; b.textContent = 'Fixing…';
      try {
        await sendJSON('/api/doctor/fix', { check: b.dataset.fix });
        toast(`Fixed: ${b.dataset.fix}`);
      } catch (e) { toast(e.message); }
      if (open()) renderDoctor(main);
    };
  });
}
registerScreen('doctor', renderDoctor);

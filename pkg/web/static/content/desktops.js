// Desktops: VDI self-service (#227–#229). A user claims a desktop from a
// pool, connects to it, and releases it. Connect asks the broker which
// console to open (RDP, VNC, or the terminal) and opens that tab of the
// guest; the broker checks that the caller holds the desktop.
//
// The screen exists only when corral web runs the broker
// (CORRAL_VDI_BROKER). It is a capability: it holds its own data and
// registers its screen, tree row and palette entry with ui/capabilities.js.

import { api, sendJSON } from '../api.js';
import { refresh } from '../refresh.js';
import { select } from '../router.js';
import { icon } from '../icons.js';
import { desktopMenuItems, desktopPoolMenuItems } from '../menus.js';
import { state } from '../state.js';
import { treeRow } from '../tree.js';
import { ask, confirmAction } from '../ui/ask.js';
import { registerCapability } from '../ui/capabilities.js';
import { onDesk } from '../ui/desk.js';
import { $, esc, toast } from '../ui/dom.js';
import { attachContextMenu } from '../ui/menu.js';
import {
  canClaim, canEditPool, canGiveImage, claimDesktop, consoleSelection, desktopState, freeText, imageFields, imageProblem, imageText, mayRelease, newImage, noAccess, oldRules, opensPool, othersDesktops, poolEdit, poolFields, poolFor, poolGives, poolRules, poolSize, releaseText, scaleProblem, scaleText, sessionText, sizeFields, startImage, updateLimit, updateState, usedText, vdiClaimURL, vdiDesktopsURL, vdiDesktopURL, vdiImageURL, vdiPoolsURL, vdiReleaseURL, vdiSettingsURL, vdiSizeURL, visitText, wipes,
} from '../vdi.js';
import { autoOpener, deskMarkup } from './desk.js';

// The caller's desktops, from the last poll. Null while the broker is off.
let desktops = null;
// The desktop a link asked to connect to, once it has been tried, so a
// redraw does not open its console again.
let linkTried = '';
// On /desk, the desktop that opens as soon as it runs.
let opening = '';
const autoOpen = autoOpener(globalThis.location?.hash);
// The pools that make a desktop for this person: pool ID to { text }, which is
// what the server says. The page asks again by itself until the desktop is there.
const waits = new Map();

async function claimPool(id) {
  if (waits.has(id)) return;
  const wait = { text: '' };
  waits.set(id, wait);
  const mine = () => waits.get(id) === wait; // no longer after Stop waiting
  try {
    const d = await claimDesktop({
      ask: () => api(vdiClaimURL(id), { method: 'POST' }),
      onWait: (text) => {
        if (!mine() || wait.text === text) return;
        wait.text = text;
        refresh(true);
      },
      goOn: mine,
      pause: (ms) => new Promise((done) => { setTimeout(done, ms); }),
    });
    if (d && onDesk() && !d.startError && mine()) opening = d.id;
    else if (d) toast(d.startError || `${d.member} is yours. Select Connect when it runs.`);
  } catch (e) {
    toast(e.message);
  }
  if (mine()) waits.delete(id);
  refresh(true);
}

async function connect(id) {
  let target;
  try { target = await api(vdiDesktopURL(id, 'connect')); }
  catch (e) { toast(e.message); return; }
  const where = consoleSelection(target, state.vms, state.cts);
  if (!where) { toast(`${id} is not in the inventory yet. Try again in a few seconds.`); return; }
  if (where.ctTab) state.ctTab = where.ctTab;
  select(where.selected, where.tab);
  if (target.skipped?.length) toast(`Opened ${target.protocol}. Skipped ${target.skipped.join('; ')}`);
}

async function post(url, done, failed = () => {}) {
  try {
    const result = await api(url, { method: 'POST' });
    done(result);
  } catch (e) {
    failed();
    toast(e.message);
  }
  refresh(true);
}

// openDesktop starts a desktop that is off, and connects when it runs.
async function openDesktop(id) {
  if (desktops?.find((d) => d.id === id)?.running) { connect(id); return; }
  opening = id;
  await post(vdiDesktopURL(id, 'start'), (d) => { if (d.startError) { toast(d.startError); opening = ''; } }, () => { opening = ''; });
}

// editPool lets an admin change a form of a pool. After an error it comes back with
// the answers. Only a change by somebody else begins again: then the old form
// would undo it.
async function editPool({ url, title, fields, edit, again, sure = async () => true, said }) {
  let form;
  try { form = await api(url); }
  catch (e) { toast(e.message); return; }
  let shown = form;
  let note = '';
  for (;;) {
    const answers = await ask({ title, note, fields: fields(shown, form), action: 'Save' });
    if (!answers) return;
    const next = edit(form, answers);
    if (await sure(form, next)) {
      try {
        toast(said(await sendJSON(url, next, 'PUT')));
        refresh(true);
        return;
      } catch (e) {
        note = e.message;
        if (e.status === 412) {
          try { form = await api(url); }
          catch (err) { toast(err.message); return; }
          shown = form;
          continue;
        }
      }
    }
    shown = again(next, answers);
  }
}

const poolName = (id) => id.split('/').pop();

function poolSettings(id) {
  const name = poolName(id);
  return editPool({
    url: vdiSettingsURL(id),
    title: `Settings of ${name}`,
    fields: (shown, form) => poolFields(shown, form.everybody),
    edit: poolEdit,
    again: (next, answers) => ({ ...next, allow: answers.allow.split('\n') }),
    sure: async (form, next) => !opensPool(form, next) || confirmAction({
      title: `Open ${name} to everybody?`,
      note: 'Everybody who signs in to Corral can then get a desktop from it.',
      action: 'Open it',
      danger: true,
    }),
    said: (done) => done.warning || (done.later?.length ? `Saved. The clipboard changes when these start next: ${done.later.join(', ')}` : `${name} is changed`),
  });
}

function changeSize({ id, members }) {
  const name = poolName(id);
  return editPool({
    url: vdiSizeURL(id),
    title: `Size of ${name}`,
    fields: (shown) => sizeFields(shown, members),
    edit: poolSize,
    again: (next) => next,
    said: (done) => (done.fixed ? `${name} keeps the desktops that it has` : `${name} now follows the demand`),
  });
}

// giveImage lets an admin give an ephemeral pool a new image. The work goes on when
// the page is gone, and the row of the pool says how far it is.
async function giveImage({ id, newImage: last }) {
  const name = poolName(id);
  let now;
  let catalog = [];
  try {
    now = await api(vdiImageURL(id));
    if (now.canBuild) catalog = (await api('/api/images?type=bootc').catch(() => [])).map((i) => i.name);
  } catch (e) { toast(e.message); return; }
  let shown = startImage(now, last);
  let note = 'Free desktops are made again, one after the other. One that somebody uses gets the new image when that person gives it back.';
  for (;;) {
    const answers = await ask({ title: `New image for ${name}`, note, fields: imageFields(shown, now, catalog), action: 'Give it' });
    if (!answers) return;
    shown = newImage(answers);
    try {
      await sendJSON(vdiImageURL(id), shown, 'POST');
      toast(`${name} gets a new image. The list of pools says how far it is.`);
      refresh(true);
      return;
    } catch (e) { note = e.message; }
  }
}

// lookAgain draws the page anew while a pool gets an image: the server does not say
// by itself that a step has ended.
let looking = 0;
function lookAgain(pools) {
  clearTimeout(looking);
  if (!pools.some(imageText)) return;
  looking = setTimeout(() => { if (state.selected.type === 'desktops') refresh(true); }, 10_000);
}

const noDesktop = '<p class="muted">You have no desktop. Get one from a pool below.</p>';

function desktopRows(list) {
  return `<table><thead><tr><th>Desktop</th><th>Pool</th><th>State</th><th>Session</th><th></th></tr></thead><tbody>
    ${list.map((d) => `<tr>
      <td>${icon('desktop')} <strong>${esc(d.member)}</strong>${state.me.login && d.owner !== state.me.login ? ` <span class="muted">${esc(d.owner)}</span>` : ''}</td>
      <td>${esc(d.pool)} <span class="muted">${esc(d.kind)}</span></td>
      <td>${esc(desktopState(d))}${d.waitReason ? `<div class="muted">${esc(d.waitReason)}</div>` : ''}${d.startError ? ` <span class="doc-broken" title="${esc(d.startError)}">start failed</span>` : ''}${updateState(d) === 'accepted' ? ' <span class="muted">updating, it restarts by itself</span>' : ''}${updateState(d) === 'running' ? '<div class="muted">updating while nobody uses it, for some minutes</div>' : ''}${updateLimit(d) ? `<div class="muted">${esc(updateLimit(d))}</div>` : ''}${oldRules(d) ? `<div class="muted">${esc(oldRules(d))}</div>` : ''}</td>
      <td class="muted">${esc(sessionText(d))}${d.owner !== state.me.login && usedText(d) ? `<div>${esc(usedText(d))}</div>` : ''}${visitText(d) ? `<div>${esc(visitText(d))}</div>` : ''}</td>
      <td style="white-space:nowrap">
        ${noAccess(d) ? `<span class="doc-broken" title="${esc(noAccess(d))}">no access</span>` : updateState(d) === 'running' ? '' : d.running ? `<button class="btn sm primary" data-vdi-connect="${esc(d.id)}">${icon('desktop')} Connect</button>`
    : d.waiting ? '' : `<button class="btn sm" data-vdi-start="${esc(d.id)}">${icon('play')} Start</button>`}
        ${updateState(d) === 'ready' && !noAccess(d) ? `<button class="btn sm" data-vdi-update="${esc(d.id)}" title="An update is ready. It needs a restart.">${icon('restart')} Update</button>` : ''}
        ${mayRelease(d) ? `<button class="btn sm" data-vdi-release="${esc(d.id)}">${wipes(d) ? 'Take back' : 'Release'}</button>` : ''}
      </td>
    </tr>`).join('')}
  </tbody></table>`;
}

function poolRows(pools) {
  if (!pools.length) return '<p class="muted">There is no pool that you may use.</p>';
  return `<table><thead><tr><th>Pool</th><th>Kind</th><th>Mode</th><th>For</th><th>Free</th><th></th></tr></thead><tbody>
    ${pools.map((p) => `<tr>
      <td>${icon('container')} <strong>${esc(p.name)}</strong> <span class="muted">${esc(p.namespace)}</span></td>
      <td>${esc(p.kind)}</td>
      <td>${esc(p.mode)}${poolGives(p) ? `<div class="muted">${esc(poolGives(p))}</div>` : ''}${poolRules(p) ? `<div class="muted">${esc(poolRules(p))}</div>` : ''}</td>
      <td class="muted">${esc(poolFor(p))}</td>
      <td>${esc(scaleText(p) || freeText(p))}${scaleProblem(p) ? `<div class="doc-broken">${esc(scaleProblem(p))}</div>` : ''}${imageText(p) ? `<div class="muted">${esc(imageText(p))}</div>` : ''}${imageProblem(p) ? `<div class="doc-broken">${esc(imageProblem(p))}</div>` : ''}</td>
      <td style="white-space:nowrap">${waits.get(p.id)?.text
    ? `<span class="muted" title="${esc(waits.get(p.id).text)}">Your desktop is being made…</span> <button class="btn sm" data-vdi-wait-stop="${esc(p.id)}">Stop waiting</button>`
    : `<button class="btn sm" data-vdi-claim="${esc(p.id)}" ${canClaim(p) ? '' : 'disabled title="No free desktop"'}>${icon('plus')} Get a desktop</button>`}
        ${canEditPool(p, state.me) ? `<button class="btn sm" data-vdi-settings="${esc(p.id)}">Settings</button> <button class="btn sm" data-vdi-size="${esc(p.id)}">Size</button>` : ''}
        ${canGiveImage(p, state.me) ? `<button class="btn sm" data-vdi-image="${esc(p.id)}" ${imageText(p) ? 'disabled title="The pool is getting one"' : ''}>New image</button>` : ''}</td>
    </tr>`).join('')}
  </tbody></table>`;
}

function bind(main, list = [], others = [], pools = []) {
  main.querySelectorAll('[data-vdi-open]').forEach((b) => { b.onclick = () => openDesktop(b.dataset.vdiOpen); });
  main.querySelectorAll('[data-vdi-connect]').forEach((b) => { b.onclick = () => connect(b.dataset.vdiConnect); });
  const startDesktop = (id) => post(vdiDesktopURL(id, 'start'), (d) => toast(d.startError || `Starting ${d.member}`));
  const releaseDesktop = async (id) => {
    const d = [...list, ...others].find((x) => x.id === id) || { id };
    const give = onDesk() ? 'Give it back' : 'Release';
    if (!await confirmAction({
      title: wipes(d) ? `Delete the files on ${d.member}?` : onDesk() ? 'Give this desktop back?' : `Release ${id}?`,
      note: releaseText(d),
      action: wipes(d) ? 'Delete and take back' : give,
      danger: true,
    })) return;
    post(vdiReleaseURL(d), () => toast(`Releasing ${id}`));
  };
  const updateDesktop = async (id) => {
    const limit = updateLimit(desktops?.find((d) => d.id === id) || {});
    if (!await confirmAction({
      title: 'Restart and update?',
      note: `${id} restarts with its update. Save your work first. If you do nothing, it ${limit || 'updates when nobody uses it'}.`,
      action: 'Restart and update',
    })) return;
    post(vdiDesktopURL(id, 'update'), (d) => toast(`${d.member} updates and restarts in a few minutes`));
  };

  main.querySelectorAll('[data-vdi-start]').forEach((b) => {
    b.onclick = () => startDesktop(b.dataset.vdiStart);
  });
  main.querySelectorAll('[data-vdi-update]').forEach((b) => {
    b.onclick = () => updateDesktop(b.dataset.vdiUpdate);
  });
  main.querySelectorAll('[data-vdi-release]').forEach((b) => {
    b.onclick = () => releaseDesktop(b.dataset.vdiRelease);
  });
  main.querySelectorAll('[data-vdi-claim]').forEach((b) => {
    b.onclick = () => claimPool(b.dataset.vdiClaim);
  });
  main.querySelectorAll('[data-vdi-settings]').forEach((b) => {
    b.onclick = () => poolSettings(b.dataset.vdiSettings);
  });
  main.querySelectorAll('[data-vdi-size]').forEach((b) => {
    b.onclick = () => changeSize(pools.find((p) => p.id === b.dataset.vdiSize));
  });
  main.querySelectorAll('[data-vdi-image]').forEach((b) => {
    b.onclick = () => giveImage(pools.find((p) => p.id === b.dataset.vdiImage));
  });
  main.querySelectorAll('[data-vdi-wait-stop]').forEach((b) => {
    b.onclick = () => { waits.delete(b.dataset.vdiWaitStop); refresh(true); };
  });

  for (const [table, rows] of [['#vdi-mine table', list], ['#vdi-others table', others]]) {
    main.querySelector(table)?.querySelectorAll('tbody tr').forEach((tr, idx) => {
      const d = rows[idx];
      if (d) {
        attachContextMenu(tr, () => desktopMenuItems(d, {
          onConnect: connect,
          onStart: startDesktop,
          onUpdate: updateDesktop,
          onRelease: releaseDesktop,
        }));
      }
    });
  }

  const poolsTable = main.querySelector('#vdi-pools table');
  if (poolsTable) {
    poolsTable.querySelectorAll('tbody tr').forEach((tr, idx) => {
      const p = pools[idx];
      if (p) {
        attachContextMenu(tr, () => desktopPoolMenuItems(p, { onClaim: claimPool, onSettings: poolSettings, onSize: () => changeSize(p), onImage: () => giveImage(p) }));
      }
    });
  }
}

// The page of a person: see content/desk.js.
async function renderDesk(main) {
  let pools;
  let mine;
  try { [pools, mine] = await Promise.all([api(vdiPoolsURL), api(vdiDesktopsURL)]); }
  catch (e) {
    main.innerHTML = `<div class="desk-page"><div class="desk-none"><h1>Your desktops cannot be shown</h1><p class="muted">${esc(e.message)}</p></div></div>`;
    return;
  }
  if (state.selected.type !== 'desktops') return; // one was opened meanwhile
  main.innerHTML = `<div class="desk-page">${deskMarkup({ mine, pools, opening, waitFor: (id) => waits.get(id)?.text })}</div>`;
  bind(main, mine, [], pools);
  const only = autoOpen(mine);
  // One that waits for room is already starting.
  if (only?.waiting) opening = only.id;
  else if (only) openDesktop(only.id);
  const next = mine.find((d) => d.id === opening);
  if (opening && (!next || next.running)) {
    opening = '';
    if (next) connect(next.id);
  }
}

async function renderDesktops(main, linked) {
  if (onDesk()) return renderDesk(main);
  main.innerHTML = `<div class="page-head"><h1>${icon('desktop')} Desktops</h1></div>
    <p class="muted" style="margin-bottom:14px">Get a desktop from a pool and connect to it.
      A persistent desktop stays yours, with your files. An ephemeral one is made again when you release it,
      or some time after you close it, and loses all that is not on a home disk.</p>
    <h2 class="section">Your desktops</h2><div id="vdi-mine"><p class="muted">loading…</p></div>
    <div id="vdi-others"></div>
    <h2 class="section">Pools</h2><div id="vdi-pools"><p class="muted">loading…</p></div>`;
  let pools;
  let mine;
  let others = [];
  try {
    [pools, mine, others] = await Promise.all([
      api(vdiPoolsURL), api(vdiDesktopsURL),
      state.me.admin ? api(`${vdiDesktopsURL}?all=1`).then((all) => othersDesktops(all, state.me.login)) : [],
    ]);
  }
  catch (e) {
    $('#vdi-mine').innerHTML = `<p class="console-msg">${esc(e.message)}</p>`;
    $('#vdi-pools').innerHTML = '';
    return;
  }
  $('#vdi-mine').innerHTML = mine.length ? desktopRows(mine) : noDesktop;
  if (others.length) $('#vdi-others').innerHTML = `<h2 class="section">Desktops of other people</h2>${desktopRows(others)}`;
  $('#vdi-pools').innerHTML = poolRows(pools);
  bind(main, mine, others, pools);
  lookAgain(pools);
  // A link from `corral vdi connect --broker` names the desktop to open.
  if (linked && linkTried !== linked) {
    linkTried = linked;
    connect(linked);
  }
}

registerCapability({
  name: 'vdi',

  async load() {
    try { desktops = await api(vdiDesktopsURL); }
    catch (e) {
      // 404: the broker is off. 401: there is no identity to hold a desktop.
      if (e.status === 404 || e.status === 401) { desktops = null; return; }
      throw e;
    }
  },
  clear() { desktops = null; },
  // updateIn counts down, and the page has updateBy for the same.
  fingerprint() { return desktops?.map(({ updateIn, ...d }) => d); },

  screens: { desktops: renderDesktops },

  treeRows(sink) {
    if (!desktops) return;
    const selected = state.selected.type === 'desktops';
    sink.appendChild(treeRow({
      lvl: 0, icon: icon('desktop'), label: 'Desktops',
      sub: desktops.length ? `${desktops.length} yours` : 'self-service',
      key: 'vdi', sig: [desktops.length, selected], sel: selected,
      onclick: () => select({ type: 'desktops' }),
    }));
  },

  paletteEntries() {
    if (!desktops) return [];
    return [{ id: 'view:desktops', icon: 'desktop', label: 'Desktops', sub: 'go to', keywords: 'vdi desktop claim pool connect', run: () => select({ type: 'desktops' }) }];
  },
});

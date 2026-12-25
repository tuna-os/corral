// Consoles: the console tabs, their toolbars and the pop-out route. The
// connections themselves are transports in console/ (VNC, serial TTY, RDP),
// each opened into a screen element and closed by disconnectConsoles().

import { api, findVM, vmKey, vmURL } from './api.js';
import { markRendered, renderContent } from './router.js';
import { droppedFiles, sendFiles, takesFiles } from './console/files.js';
import { idleURL, watchIdle } from './console/idle.js';
import { displayMoved } from './console/moved.js';
import { openRDP } from './console/rdp.js';
import { openTTY } from './console/tty.js';
import { bindChords, RELEASE } from './console/chords.js';
import { bindKeyBar, keyBarMarkup, showZoom, wantKeyBar } from './console/keybar.js';
import { chordFor, openVNC } from './console/vnc.js';
import { vmAction } from './content/vm.js';
import { icon } from './icons.js';
import { state } from './state.js';
import { renderTree } from './tree.js';
import { ask } from './ui/ask.js';
import { $, esc, toast } from './ui/dom.js';
import { pref } from './ui/prefs.js';

// The open sessions. One console tab shows at a time, but each kind is held
// on its own so disconnectConsoles() can close whatever is open.
let vnc = null;
let tty = null;
let rdp = null;

// ── Consoles ──────────────────────────────────────────────────────

const mac = /Mac|iPhone|iPad/.test(navigator.platform);
const KEYS = {
  get release() { return RELEASE[pref('release')][mac ? 'mac' : 'label']; },
  fullscreen: mac ? 'Control+Command+F' : 'Ctrl+Alt+Enter',
};

// toggleFullscreen puts el into (or out of) browser fullscreen. Safari on an
// iPhone has none for an element, so there the console fills the page instead.
function toggleFullscreen(el) {
  if (document.fullscreenElement) document.exitFullscreen();
  else if (el.requestFullscreen) el.requestFullscreen();
  else {
    el.classList.toggle('filled');
    el.dispatchEvent(new Event('fullscreenchange'));
    window.dispatchEvent(new Event('resize'));
  }
}
const isFull = (el) => document.fullscreenElement === el || el.classList.contains('filled');
// Element fullscreen fires no window resize, but noVNC's scaling keys off it.
document.addEventListener('fullscreenchange', () => window.dispatchEvent(new Event('resize')));

// With Keyboard Lock the page also gets the keys a browser normally keeps, Esc
// first of all: a guest needs it in vim and in a firmware menu. Browsers that
// lack it leave full screen on Esc, and the hint says so.
const canLock = () => typeof navigator.keyboard?.lock === 'function';
const lockKeys = () => { if (canLock() && document.fullscreenElement) navigator.keyboard.lock().catch(() => {}); };
const unlockKeys = () => navigator.keyboard?.unlock?.();

// The bar above a console and the screen under it are one element, the stage,
// and the stage is what goes full screen: the bar then comes back when the
// pointer reaches the top edge.
function stage(kind, vm, controls, { keys = true } = {}) {
  return `<div class="console-stage" id="${kind}-stage">
    <div class="console-bar">
      <strong class="console-name">${esc(vm.name)}</strong>
      ${controls}
      <button class="btn sm" id="${kind}-fullscreen" title="Full screen (${KEYS.fullscreen})">${icon('expand')} <span>Full screen</span></button>
      <span class="console-focus" role="status" tabindex="-1"></span>
    </div>
    <div id="${kind}-screen"></div>
    <div class="console-hint" hidden></div>
    ${keys && wantKeyBar() ? keyBarMarkup({ pointer: kind === 'vnc' }) : ''}
  </div>`;
}

let fitWatch = null;
let idle = null; // says when a VDI desktop closes because nobody uses it

// A console of another Corral has another broker.
function watchDesktop(kind, guest, el) {
  idle?.stop();
  idle = guest.peer ? null : watchIdle({ stage: el, ask: (method) => api(idleURL(kind, guest), { method }) });
}

function bindStage(kind, session, { cad, vm } = {}) {
  const el = $(`#${kind}-stage`);
  const screen = $(`#${kind}-screen`);
  const note = el.querySelector('.console-focus');
  const hint = el.querySelector('.console-hint');
  const full = $(`#${kind}-fullscreen`);

  const say = (typing) => {
    note.textContent = el.querySelector('.key-bar') ? ''
      : typing ? `Keys go to the guest. Press ${KEYS.release} to let go.` : 'Click the screen to type in the guest.';
    el.classList.toggle('typing', typing);
  };
  say(false);
  screen.addEventListener('focusin', () => { say(true); lockKeys(); });
  screen.addEventListener('focusout', (e) => { if (!screen.contains(e.relatedTarget)) say(false); });

  full.onclick = () => { toggleFullscreen(el); session()?.focus?.(); };
  bindChords(el, {
    release() {
      session()?.blur?.();
      note.focus();
      unlockKeys(); // so that Esc leaves full screen from here
    },
    fullscreen: () => toggleFullscreen(el),
    cad: () => (cad ? cad() : undefined),
  }, { mac, release: pref('release') });
  const keyBar = bindKeyBar(el, session);

  let hintTimer = null;
  el.addEventListener('fullscreenchange', () => {
    const on = isFull(el);
    full.querySelector('span').textContent = on ? 'Leave full screen' : 'Full screen';
    clearTimeout(hintTimer);
    hint.hidden = !on;
    if (!on) { unlockKeys(); el.classList.remove('show-bar'); return; }
    lockKeys();
    hint.textContent = el.querySelector('.key-bar') ? 'To leave full screen, tap Controls in the bar below.' : canLock()
      ? `Press ${KEYS.fullscreen} to leave full screen, or hold Esc. The bar is at the top edge.`
      : `Press Esc or ${KEYS.fullscreen} to leave full screen. This browser keeps Esc for itself: use Send keys to send it to the guest.`;
    hintTimer = setTimeout(() => { hint.hidden = true; }, 6000);
  });
  el.addEventListener('pointermove', (e) => {
    if (!isFull(el) || e.pointerType === 'touch') return;
    if (e.clientY <= 3) el.classList.add('show-bar');
    else if (e.clientY > el.querySelector('.console-bar').offsetHeight + 24) el.classList.remove('show-bar');
  }, true);

  // A browser that nobody stops leaves Corral to open the file.
  const takes = takesFiles(vm);
  el.addEventListener('dragover', (e) => { if (e.dataTransfer?.types.includes('Files')) { e.preventDefault(); e.dataTransfer.dropEffect = takes ? 'copy' : 'none'; } });
  el.addEventListener('drop', (e) => {
    e.preventDefault();
    if (!takes) { toast('This guest takes no files here. Use scp, or a shared folder.'); return; }
    const { files, folder } = droppedFiles(e.dataTransfer);
    if (folder) toast('A folder cannot go into the guest. Send an archive of it.');
    else sendFiles(vm, files, toast);
  });

  // Fill what is left of the page, so that the console never runs below the
  // fold and the page never scrolls under a wheel meant for the guest.
  const main = $('#content');
  const size = () => {
    if (!screen.isConnected || isFull(el)) return;
    const top = screen.getBoundingClientRect().top - main.getBoundingClientRect().top + main.scrollTop;
    const below = parseFloat(getComputedStyle(main).paddingBottom) || 0;
    const bar = el.querySelector('.key-bar')?.offsetHeight || 0;
    screen.style.setProperty('--console-h', `${Math.max(240, Math.floor(main.clientHeight - top - below - bar - 2))}px`);
  };
  fitWatch?.disconnect();
  fitWatch = new ResizeObserver(size);
  fitWatch.observe(main);
  size();
  const keys = el.querySelector('.key-bar');
  if (keys) fitWatch.observe(keys);
  return { el, screen, keyBar };
}

// What a console tab shows while its guest is off. Starting it is offered here
// rather than done, because opening a console must not start anything.
function stoppedNotice(body, { status = '', what = 'VM', start }) {
  const coming = /start|creat|provision/i.test(status);
  body.innerHTML = `<div class="console-msg console-off">
    <p>${coming ? `This ${what} is starting. Its console opens here when it runs.` : `This ${what} is stopped.`}</p>
    ${coming || !start ? '' : `<button class="btn primary mutate" id="console-start">${icon('play')} Start</button>`}</div>`;
  const b = body.querySelector('#console-start');
  if (b) {
    b.onclick = async () => {
      b.disabled = true;
      // After a start that worked, the notice is drawn again. After one that did
      // not, it stays, and the operator can try again.
      try { await start(); } finally { b.disabled = false; }
    };
  }
}

const CONSOLE_TABS_KEY = 'corral.consoleTabs.v1';
function loadConsoleTabs() {
  try { return JSON.parse(sessionStorage.getItem(CONSOLE_TABS_KEY) || '[]'); }
  catch { return []; }
}
function saveConsoleTabs(keys) {
  try { sessionStorage.setItem(CONSOLE_TABS_KEY, JSON.stringify(keys)); } catch { /* private mode */ }
}
function rememberConsole(vm) {
  const key = vmKey(vm);
  const keys = loadConsoleTabs().filter((k) => findVM(k));
  if (!keys.includes(key)) keys.push(key);
  saveConsoleTabs(keys);
  return keys;
}
function openConsole(vm) {
  disconnectConsoles();
  state.selected = { type: 'vm', key: vmKey(vm) };
  state.tab = 'console';
  renderTree();
  renderContent();
  markRendered();
}
function consoleTabStrip(vm) {
  const keys = rememberConsole(vm);
  if (keys.length < 2) return ''; // one console needs no way to switch
  return `<div class="console-tabs" role="tablist" aria-label="Open consoles">
    ${keys.map((key) => {
      const item = findVM(key);
      if (!item) return '';
      const active = key === vmKey(vm);
      return `<span class="console-tab ${active ? 'active' : ''}">
        <button role="tab" aria-selected="${active}" data-console-tab="${esc(key)}">${esc(item.name)}</button>
        <button class="console-tab-close" data-console-close="${esc(key)}" aria-label="Close ${esc(item.name)} console tab">×</button>
      </span>`;
    }).join('')}
  </div>`;
}
function bindConsoleTabs(body, vm) {
  body.querySelectorAll('[data-console-tab]').forEach((button) => {
    button.onclick = () => {
      const target = findVM(button.dataset.consoleTab);
      if (target) openConsole(target);
    };
  });
  body.querySelectorAll('[data-console-close]').forEach((button) => {
    button.onclick = () => {
      const keys = loadConsoleTabs().filter((key) => key !== button.dataset.consoleClose);
      saveConsoleTabs(keys);
      if (button.dataset.consoleClose === vmKey(vm) && keys.length) {
        const target = findVM(keys[keys.length - 1]);
        if (target) return openConsole(target);
      }
      if (button.dataset.consoleClose === vmKey(vm)) {
        disconnectConsoles();
        state.tab = 'summary';
        return renderContent();
      }
      button.closest('.console-tab')?.remove();
    };
  });
}

function popOutConsole(vm) {
  const key = vmKey(vm);
  const url = `${location.pathname}?console=${encodeURIComponent(key)}`;
  window.open(url, `corral-console-${key.replace(/[^a-z0-9]/gi, '-')}`, 'popup,width=1100,height=760');
}

async function pasteConsoleText() {
  let text = '';
  try { text = await navigator.clipboard.readText(); }
  catch {
    // The browser did not let the page read the clipboard.
    const answer = await ask({
      title: 'Paste as text',
      note: 'Corral types this into the guest, one key at a time.',
      fields: [{ name: 'text', label: 'Text', type: 'textarea' }],
      action: 'Type it',
    });
    if (!answer) return;
    text = answer.text;
  }
  if (text) vnc?.sendText(text);
  else toast('The clipboard has no text.');
}

function bindConsoleControls(vm, body) {
  bindConsoleTabs(body, vm);
  $('#vnc-popout').onclick = () => popOutConsole(vm);
  const applyScale = (mode) => vnc?.setScale(mode);
  body.querySelectorAll('[name=vnc-scale-mode]').forEach((input) => {
    input.onchange = () => { if (input.checked) applyScale(input.value); };
  });
  const paste = $('#vnc-paste'); // not there when the pool turns the clipboard off
  if (paste) paste.onclick = pasteConsoleText;
  $('#vnc-zoom').onclick = () => { vnc?.view.resetZoom(); vnc?.focus(); };
  const keysMenu = body.querySelector('.send-keys');
  keysMenu.addEventListener('focusout', (e) => { if (!keysMenu.contains(e.relatedTarget)) keysMenu.open = false; });
  keysMenu.addEventListener('keydown', (e) => {
    if (e.key === 'Escape' && keysMenu.open) { e.stopPropagation(); keysMenu.open = false; keysMenu.querySelector('summary').focus(); }
  });
  body.querySelectorAll('[data-send-keys]').forEach((button) => {
    button.onclick = () => {
      keysMenu.open = false;
      const key = button.dataset.sendKeys;
      if (key === 'cad') return vnc?.ctrlAltDel();
      return vnc?.sendChord(chordFor(key));
    };
  });
}

export async function connectVNC(vm, body) {
  // Corral's own display has taken the place of VNC.
  if (vm.integratedDisplay) return connectRDP(vm, body);
  if (!vm.running) {
    stoppedNotice(body, { status: vm.status, start: () => vmAction(vm, 'start') });
    return;
  }
  const on = (mode) => (pref('scale') === mode ? 'checked' : '');
  const key = (id, label) => `<button role="menuitem" data-send-keys="${id}">${label}</button>`;
  body.innerHTML = `${consoleTabStrip(vm)}${stage('vnc', vm, `
      <fieldset class="console-scale" aria-label="Console scale">
        <label class="console-opt"><input type="radio" name="vnc-scale-mode" id="vnc-scale" value="fit" ${on('fit')}> Fit</label>
        <label class="console-opt"><input type="radio" name="vnc-scale-mode" id="vnc-one" value="one" ${on('one')}> 1:1</label>
        <label class="console-opt" title="Ask the guest to match the window (needs guest support)">
          <input type="radio" name="vnc-scale-mode" id="vnc-resize" value="remote" ${on('remote')}> Resize the guest</label>
      </fieldset>
      <button class="btn sm" id="vnc-zoom" title="Show the whole screen again" hidden></button>
      ${vm.rulesOff?.includes('clipboard') ? '' : '<button class="btn sm" id="vnc-paste" title="Type the clipboard into the guest">Paste as text</button>'}
      <details class="send-keys"><summary class="btn sm">Send keys</summary>
        <div class="send-keys-menu" role="menu">
          ${key('cad', 'Ctrl+Alt+Del')}
          ${key('esc', 'Esc')}${key('super', 'Windows / Super')}${key('print', 'PrtSc')}
          ${[1, 2, 3, 4, 5, 6, 7].map((f) => key(`f${f}`, `Ctrl+Alt+F${f}`)).join('')}
          ${key('release', 'Ctrl+Alt')}${key('fullscreen', 'Ctrl+Alt+Enter')}${key('end', 'Ctrl+Alt+End')}
        </div>
      </details>
      <button class="btn sm" id="vnc-popout" title="Open this console in its own browser window">Pop out</button>`)}`;
  const { el, screen, keyBar } = bindStage('vnc', () => vnc, { cad: () => vnc?.ctrlAltDel() });
  watchDesktop('vm', vm, el);
  screen.innerHTML = '<p class="console-msg">Connecting…</p>';
  const mine = generation;
  try {
    const session = await openVNC(screen, vm, { onZoom: (z) => { showZoom(z); keyBar.onZoom(z); } });
    // The operator went elsewhere while the client loaded.
    if (mine !== generation || !screen.isConnected) { session.close(); return; }
    vnc = session;
    bindConsoleControls(vm, body);
    session.setScale(pref('scale'));
    keyBar.opened();
    session.on('connect', () => {
      connected = true;
      screen.dataset.connected = 'true';
      screen.setAttribute('aria-label', `${vm.name} console connected`);
      // Opening a console is asking to use it, so typing works at once, unless
      // the operator is in a field, a dialog or on the tabs by keyboard.
      if (!document.activeElement?.closest('input, textarea, select, dialog, .tabs')) session.focus();
    });
    session.on('disconnect', () => {
      if (session !== vnc) return; // closed by us
      connected = false;
      idle?.ended();
      vnc = null;
      session.close(); // it still holds listeners on the window
      const now = findVM(vmKey(vm)) || vm;
      if (!now.running) { connectVNC(now, body); return; } // it has stopped
      screen.dataset.connected = 'false';
      screen.innerHTML = `<div class="console-msg"><p>The console is disconnected.</p>
        <button class="btn sm" id="vnc-reconnect">${icon('restart')} Reconnect</button></div>`;
      $('#vnc-reconnect').onclick = () => connectVNC(vm, body);
    });
  } catch (e) {
    body.innerHTML = `<p class="console-msg">The console failed to open: ${esc(e.message)}</p>`;
  }
}

export function connectTTY(vm, body, { what = 'VM', start = () => vmAction(vm, 'start') } = {}) {
  if (!vm.running) {
    stoppedNotice(body, { status: vm.status, what, start });
    return;
  }
  body.innerHTML = stage('tty', vm, `
      <button class="btn sm" id="tty-reconnect" hidden>${icon('restart')} Reconnect</button>
      <span class="muted">Press Enter if the screen is blank.</span>`);
  const { el, screen, keyBar } = bindStage('tty', () => tty);
  watchDesktop(what === 'container' ? 'ct' : 'vm', vm, el);
  tty = openTTY(screen, vm, {
    onClose: () => { connected = false; idle?.ended(); $('#tty-reconnect').hidden = false; },
  });
  connected = true;
  keyBar.opened();
  $('#tty-reconnect').onclick = () => {
    tty?.close();
    connectTTY(vm, body, { what, start });
  };
}

// Bumped every time the consoles are torn down. A caller holding on to the
// element a console was mounted in can compare this to know whether what it is
// holding is still connected or just a dead canvas.
let generation = 0;
export const consoleGeneration = () => generation;

// Is a guest on screen right now? A guest that is told to stop keeps its
// console until the connection ends, so that its shutdown can be watched.
let connected = false;
export const consoleConnected = () => connected;

export function disconnectConsoles() {
  generation++;
  connected = false;
  fitWatch?.disconnect();
  fitWatch = null;
  idle?.stop();
  idle = null;
  const old = vnc;
  vnc = null; // first, so that its disconnect is not reported as a failure
  old?.close();
  tty?.close();
  tty = null;
  rdp?.close();
  rdp = null;
}

// ── RDP console (IronRDP via RDCleanPath) ────────────────────────

// Corral's integrated display uses it too. That is not a server in the guest, so
// nobody signs in: Corral has checked who asks.
// `open` is openRDP, or a fake in the tests, and `wait` is displayMoved's.
export async function connectRDP(vm, body, { username = '', open = openRDP, wait } = {}) {
  if (!vm.running) {
    stoppedNotice(body, { status: vm.status, start: () => vmAction(vm, 'start') });
    return;
  }
  body.innerHTML = stage('rdp', vm, `<button class="btn sm" id="rdp-ctrlaltdel">Send Ctrl+Alt+Del</button>
      ${takesFiles(vm) ? `<button class="btn sm" id="rdp-files" title="Put files into the guest. You can also drop them on the screen.">Send files…</button>
      <input type="file" id="rdp-files-input" multiple hidden>` : ''}`, { keys: false });
  const { el, screen } = bindStage('rdp', () => rdp, { cad: () => rdp?.ctrlAltDel(), vm });
  watchDesktop('vm', vm, el);
  $('#rdp-ctrlaltdel').onclick = () => { rdp?.ctrlAltDel(); rdp?.focus(); };
  const picker = $('#rdp-files-input');
  if (picker) {
    $('#rdp-files').onclick = () => picker.click();
    picker.onchange = () => { sendFiles(vm, [...picker.files], toast); picker.value = ''; };
  }
  const mine = generation;
  const gone = () => mine !== generation || !screen.isConnected;
  const again = (text) => {
    screen.innerHTML = `<div class="console-msg"><p>${esc(text)}</p>
      <button class="btn sm" id="rdp-retry">${vm.integratedDisplay ? 'Reconnect' : 'Sign in…'}</button></div>`;
    $('#rdp-retry').onclick = () => { rdp?.close(); rdp = null; connectRDP(vm, body, { username, open, wait }); };
  };

  if (!vm.integratedDisplay) screen.innerHTML = '<p class="console-msg">Waiting for you to sign in…</p>';
  const answer = vm.integratedDisplay ? { username: '', password: '' } : await ask({
    title: `Sign in to ${vm.name}`,
    note: 'Leave both empty to sign in on the guest\'s own screen, if it allows that. Corral does not store the password.',
    fields: [
      { name: 'username', label: 'User name', value: username, autocomplete: 'username', optional: true,
        hint: 'For a domain account, type DOMAIN\\user.',
        check: (v, all) => (!all.password ? 'Type the password too, or leave both empty.' : '') },
      { name: 'password', label: 'Password', type: 'password', autocomplete: 'current-password', optional: true,
        check: (v, all) => (!all.username ? 'Type the user name too, or leave both empty.' : '') },
    ],
    action: 'Connect',
  });
  if (gone()) return;
  if (!answer) { again('Not connected.'); return; }
  username = answer.username;
  screen.innerHTML = '<p class="console-msg">Connecting…</p>';
  // The display's pod, to tell a migration from another end of the session.
  const where = () => api(vmURL(vm, '/rdp'));
  let pod = Promise.resolve('');
  try {
    const slash = username.indexOf('\\');
    const session = await open(screen, vm, {
      username: username.slice(slash + 1),
      domain: slash > 0 ? username.slice(0, slash) : '',
      password: answer.password,
      onEnd: async (reason) => {
        if (gone()) return;
        connected = false;
        idle?.ended();
        rdp = null;
        const now = findVM(vmKey(vm)) || vm;
        if (!now.running) { connectRDP(now, body, { open, wait }); return; } // it has stopped
        again(`The session has ended${reason ? `: ${reason}` : '.'}`);
        const button = $('#rdp-retry');
        // Not after the operator went elsewhere or pressed the button: both
        // draw the page anew, and this screen is gone.
        if (await displayMoved(await pod, { ask: where, wait }) && !gone()) button.onclick();
      },
    });
    if (gone()) { session.close(); return; } // the operator went elsewhere
    rdp = session;
    connected = true;
    screen.setAttribute('aria-label', `${vm.name} RDP session`);
    session.focus();
    // Asked now: at the end of the session it may have moved already. A session
    // can end before the answer is here, so its end waits for it.
    if (vm.integratedDisplay) pod = where().then((r) => r.pod, () => '');
  } catch (e) {
    if (!gone()) again(`The connection failed: ${e.message || String(e)}`);
  }
}

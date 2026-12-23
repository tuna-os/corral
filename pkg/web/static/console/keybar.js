// The bar under a console on a touch screen: the keys that a touch keyboard
// lacks, a button for that keyboard, and one-finger controls for the gestures
// that take more (A3). Rules T9 to T11 of docs/client-gestures.md.

import { icon } from '../icons.js';
import { pref, setPref } from '../ui/prefs.js';
import { $ } from '../ui/dom.js';
import { typed } from './keys.js';

const coarse = () => window.matchMedia('(pointer: coarse)').matches;

/** Show the bar? A touch laptop has a fine pointer first, so it can ask for it. */
export function wantKeyBar() {
  const v = pref('keyBar');
  return v === 'always' || (v === 'auto' && coarse());
}

/** T9: trackpad mode on a phone, direct mode on anything larger. */
export function touchMode() {
  return pref('touchMode') || (Math.min(screen.width, screen.height) < 600 ? 'trackpad' : 'direct');
}

const key = (name, label, title = label) =>
  `<button type="button" data-key="${name}" aria-label="${title}" title="${title}">${label}</button>`;
const mod = (name, label) => `<button type="button" data-mod="${name}" aria-pressed="false">${label}</button>`;

export function keyBarMarkup({ pointer }) {
  return `<div class="key-bar" role="toolbar" aria-label="Keys for the guest">
    <div class="key-row">
      ${pointer ? `<button type="button" data-kb="type" aria-pressed="false" aria-label="On-screen keyboard" title="On-screen keyboard">${icon('keyboard')}</button>` : ''}
      ${mod('ctrl', 'Ctrl')}${mod('alt', 'Alt')}${pointer ? mod('super', 'Super') : ''}${mod('shift', 'Shift')}
      ${key('esc', 'Esc')}${key('tab', 'Tab')}
      ${key('left', '←', 'Left')}${key('down', '↓', 'Down')}${key('up', '↑', 'Up')}${key('right', '→', 'Right')}
      <button type="button" data-kb="more" aria-expanded="false">More</button>
    </div>
    <div class="key-row key-more" hidden>
      ${key('home', 'Home')}${key('end', 'End')}${key('pgup', 'PgUp', 'Page Up')}${key('pgdn', 'PgDn', 'Page Down')}${key('del', 'Del', 'Delete')}
      ${Array.from({ length: 12 }, (_, i) => key(`f${i + 1}`, `F${i + 1}`)).join('')}
    </div>
    ${pointer ? `<div class="key-row key-pointer">
      <button type="button" data-kb="mode"></button>
      <button type="button" data-kb="right" aria-pressed="false" title="The next tap is a right click">Right click</button>
      <button type="button" data-kb="middle" aria-pressed="false" title="The next tap is a middle click">Middle click</button>
      <button type="button" data-kb="out" aria-label="Zoom out" title="Zoom out">−</button>
      <button type="button" data-kb="fit" title="Show the whole screen">100%</button>
      <button type="button" data-kb="in" aria-label="Zoom in" title="Zoom in">+</button>
      <button type="button" data-kb="pan" aria-pressed="false" title="One finger moves the zoomed view">Move view</button>
      <button type="button" data-kb="bar" aria-pressed="false" title="Show the console controls">Controls</button>
    </div>
    <textarea class="kb-input" aria-label="Type in the guest" tabindex="-1" rows="1"
      autocapitalize="off" autocomplete="off" autocorrect="off" spellcheck="false"></textarea>` : `
      <button type="button" class="key-solo" data-kb="bar" aria-pressed="false" title="Show the console controls">Controls</button>`}
  </div>`;
}

// The field starts with some text, so that Backspace has something to remove:
// a touch keyboard says nothing about a Backspace in an empty field.
const PAD = '\u00a0'.repeat(24);

/** Wire the bar. `session()` is the open console, or null. Returns a handle. */
export function bindKeyBar(stageEl, session) {
  const bar = stageEl.querySelector('.key-bar');
  if (!bar) return { onZoom() {}, opened() {} };
  const $$ = (sel) => bar.querySelector(sel);
  const held = new Set();
  const showHeld = () => bar.querySelectorAll('[data-mod]').forEach((b) => b.setAttribute('aria-pressed', String(held.has(b.dataset.mod))));
  // A modifier stays down for one key.
  const takeMods = () => {
    const mods = Object.fromEntries([...held].map((m) => [m, true]));
    held.clear();
    showHeld();
    return mods;
  };

  const input = $$('.kb-input');
  const typing = () => !!input && document.activeElement === input;
  let before = PAD;
  const rest = () => { input.value = PAD; before = PAD; input.setSelectionRange(PAD.length, PAD.length); };

  // A press must not take the focus from the field, or the keyboard would close.
  bar.addEventListener('pointerdown', (e) => { if (e.target.closest('button')) e.preventDefault(); });
  bar.addEventListener('mousedown', (e) => { if (e.target.closest('button')) e.preventDefault(); });

  const press = (sel, on) => $$(sel)?.setAttribute('aria-pressed', String(on));
  let panning = false;
  const showMode = () => {
    const b = $$('[data-kb="mode"]');
    if (!b) return;
    const pad = touchMode() === 'trackpad';
    b.textContent = pad ? 'Trackpad' : 'Direct';
    b.title = pad ? 'A finger moves the cursor. Tap to make it click where it lands.' : 'A finger clicks where it lands. Tap to make it move the cursor.';
    b.setAttribute('aria-label', `Touch mode: ${b.textContent}. ${b.title}`);
    session()?.view?.setTouchMode(touchMode());
  };
  const nextButton = (which) => {
    const sel = `[data-kb="${which}"]`;
    const on = $$(sel).getAttribute('aria-pressed') !== 'true';
    press('[data-kb="right"]', false);
    press('[data-kb="middle"]', false);
    press(sel, on);
    session()?.view?.setNextButton(on ? { right: 2, middle: 1 }[which] : 0, () => {
      press('[data-kb="right"]', false);
      press('[data-kb="middle"]', false);
    });
  };
  const does = {
    type() { if (typing()) input.blur(); else { rest(); input.focus({ preventScroll: true }); } },
    more(b) {
      const row = $$('.key-more');
      row.hidden = !row.hidden;
      b.setAttribute('aria-expanded', String(!row.hidden));
      window.dispatchEvent(new Event('resize')); // the bar grew; the screen fits what is left
    },
    mode() { setPref('touchMode', touchMode() === 'trackpad' ? 'direct' : 'trackpad'); showMode(); },
    right: () => nextButton('right'),
    middle: () => nextButton('middle'),
    out: () => session()?.view?.zoomBy(1 / 1.4),
    in: () => session()?.view?.zoomBy(1.4),
    fit: () => session()?.view?.resetZoom(),
    pan() { panning = !panning; press('[data-kb="pan"]', panning); session()?.view?.setPanning(panning); },
    bar() { press('[data-kb="bar"]', stageEl.classList.toggle('show-bar')); },
  };
  bar.addEventListener('click', (e) => {
    const b = e.target.closest('button');
    if (!b) return;
    if (b.dataset.mod) {
      if (!held.delete(b.dataset.mod)) held.add(b.dataset.mod);
      showHeld();
    } else if (b.dataset.key) session()?.pressKey?.(b.dataset.key, takeMods());
    else does[b.dataset.kb]?.(b);
  });

  if (input) {
    const NAMED = {
      Escape: 'esc', Tab: 'tab', ArrowUp: 'up', ArrowDown: 'down', ArrowLeft: 'left', ArrowRight: 'right',
      Home: 'home', End: 'end', PageUp: 'pgup', PageDown: 'pgdn', Delete: 'del',
    };
    input.addEventListener('keydown', (e) => {
      const name = NAMED[e.key];
      if (!name || e.isComposing) return;
      e.preventDefault();
      session()?.pressKey?.(name, takeMods());
    });
    const flush = () => {
      const { back, text } = typed(before, input.value);
      before = input.value;
      const mods = back || text ? takeMods() : {};
      for (let i = 0; i < back; i++) session()?.pressKey?.('backspace', mods);
      if (text) session()?.typeText?.(text, mods);
    };
    input.addEventListener('input', (e) => {
      flush();
      if (!e.isComposing && (input.value.length < 8 || input.value.length > 200)) rest();
    });
    input.addEventListener('focus', () => { press('[data-kb="type"]', true); session()?.keepFocus?.(true); });
    input.addEventListener('blur', () => { press('[data-kb="type"]', false); session()?.keepFocus?.(false); });
  }

  // T10: the on-screen keyboard covers the lower part of the page without
  // changing its size. While it is up, the console is only as tall as what is
  // left, so that nothing in the guest is behind it.
  const vv = window.visualViewport;
  const fit = () => {
    if (!stageEl.isConnected) { vv.removeEventListener('resize', fit); vv.removeEventListener('scroll', fit); return; }
    const up = window.innerHeight - vv.height > 120 && stageEl.contains(document.activeElement);
    stageEl.classList.toggle('kb-open', up);
    stageEl.style.setProperty('--vv-top', `${vv.offsetTop}px`);
    stageEl.style.setProperty('--vv-h', `${vv.height}px`);
    window.dispatchEvent(new Event('resize'));
  };
  vv?.addEventListener('resize', fit);
  vv?.addEventListener('scroll', fit);

  return {
    onZoom(z) { const b = $$('[data-kb="fit"]'); if (b) b.textContent = `${Math.round(z * 100)}%`; },
    opened() { showMode(); session()?.onType?.(takeMods); },
  };
}

/** The zoom level, on the bar above the console, for a mouse or a trackpad. */
export function showZoom(z) {
  const b = $('#vnc-zoom');
  if (!b) return;
  b.hidden = z === 1;
  b.textContent = `${Math.round(z * 100)}% ×`;
}

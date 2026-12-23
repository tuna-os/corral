// Dialogs that move and resize.
//
// Every <dialog> on the page gets this, whoever opens it: its title is a handle
// to drag it away from what it covers, and a corner makes it larger or smaller.
// The size is remembered for each kind of dialog, in this browser. The place is
// not: a dialog that opens in a corner looks like a fault.
//
// On a phone a dialog is a sheet at the bottom of the screen, as tall as it
// needs, and neither applies. The stylesheet decides that.
//
// Unit tests: pkg/web/jstest/dialogs.test.mjs.

import { toast } from './dom.js';
import { storedKeys } from './prefs.js';

const PREFIX = 'corral.dialog.';
const MARGIN = 8; // px that stay free at the edges of the window
export const MIN = { w: 300, h: 180 };
const STEP = 24;

const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));

/** A size that fits the window. */
export function fitSize({ w, h }, view) {
  return {
    w: Math.round(clamp(w, MIN.w, Math.max(MIN.w, view.w - 2 * MARGIN))),
    h: Math.round(clamp(h, MIN.h, Math.max(MIN.h, view.h - 2 * MARGIN))),
  };
}

/** A place for a box of this size where all of it can be reached. */
export function fitPlace({ x, y }, size, view) {
  return {
    x: Math.round(clamp(x, MARGIN, Math.max(MARGIN, view.w - size.w - MARGIN))),
    y: Math.round(clamp(y, MARGIN, Math.max(MARGIN, view.h - size.h - MARGIN))),
  };
}

const view = () => ({ w: window.innerWidth, h: window.innerHeight });
const sheet = () => window.matchMedia('(max-width: 760px)').matches;

// What the size is remembered under. A dialog with neither an id nor a class
// has none, and opens at its own size each time.
const keyFor = (dlg) => dlg.dataset.sizeKey || dlg.id || dlg.classList[0] || '';

function load(key) {
  try {
    const v = JSON.parse(localStorage.getItem(PREFIX + key));
    return v && v.w > 0 && v.h > 0 ? v : null;
  } catch { return null; }
}
function save(key, size) {
  try {
    if (size) localStorage.setItem(PREFIX + key, JSON.stringify(size));
    else localStorage.removeItem(PREFIX + key);
  } catch { /* private mode: the size lasts until it closes */ }
}

function setSize(dlg, size) {
  dlg.classList.toggle('sized', !!size);
  dlg.style.width = size ? `${size.w}px` : '';
  dlg.style.height = size ? `${size.h}px` : '';
}
function setPlace(dlg, at) {
  dlg.classList.toggle('placed', !!at);
  dlg.style.left = at ? `${at.x}px` : '';
  dlg.style.top = at ? `${at.y}px` : '';
}
const boxOf = (dlg) => { const r = dlg.getBoundingClientRect(); return { x: r.left, y: r.top, w: r.width, h: r.height }; };

// Follow one pointer from a press until it lets go.
function follow(el, e, move, done = () => {}) {
  e.preventDefault();
  el.setPointerCapture(e.pointerId);
  const from = { x: e.clientX, y: e.clientY };
  const stop = new AbortController();
  const opts = { signal: stop.signal };
  el.addEventListener('pointermove', (m) => move(m.clientX - from.x, m.clientY - from.y), opts);
  for (const end of ['pointerup', 'pointercancel']) el.addEventListener(end, () => { stop.abort(); done(); }, opts);
}

function gripFor(dlg, key) {
  const grip = document.createElement('button');
  grip.type = 'button';
  grip.className = 'dialog-grip';
  grip.title = 'Drag to resize. Double-click for the usual size.';
  grip.setAttribute('aria-label', 'Resize this dialog: arrow keys, or Home for the usual size');
  const keep = () => { const b = boxOf(dlg); save(key, { w: Math.round(b.w), h: Math.round(b.h) }); };
  const reset = () => { save(key, null); setSize(dlg, null); setPlace(dlg, null); };
  // The corner that is dragged is the one that moves, so the opposite corner
  // is pinned first: a centred box would grow on both sides.
  const pin = () => { const b = boxOf(dlg); setPlace(dlg, b); return b; };
  const grow = (b, dw, dh) => {
    const v = view();
    setSize(dlg, fitSize({ w: Math.min(b.w + dw, v.w - b.x - MARGIN), h: Math.min(b.h + dh, v.h - b.y - MARGIN) }, v));
  };
  grip.addEventListener('pointerdown', (e) => {
    if (e.button) return;
    const b = pin();
    let moved = false;
    follow(grip, e, (dx, dy) => { moved = true; grow(b, dx, dy); }, () => { if (moved) keep(); });
  });
  grip.addEventListener('dblclick', reset);
  grip.addEventListener('keydown', (e) => {
    const by = { ArrowRight: [STEP, 0], ArrowLeft: [-STEP, 0], ArrowDown: [0, STEP], ArrowUp: [0, -STEP] }[e.key];
    if (e.key === 'Home') { e.preventDefault(); reset(); return; }
    if (!by) return;
    e.preventDefault();
    const b = boxOf(dlg);
    // From the keyboard it grows around its middle, so it cannot run out of
    // room on one side.
    setSize(dlg, fitSize({ w: b.w + by[0], h: b.h + by[1] }, view()));
    if (dlg.classList.contains('placed')) setPlace(dlg, fitPlace(b, boxOf(dlg), view()));
    keep();
  });
  // Neither Enter nor a click on it should reach the form.
  grip.addEventListener('click', (e) => { e.preventDefault(); e.stopPropagation(); });
  return grip;
}

function bindMove(dlg) {
  dlg.addEventListener('pointerdown', (e) => {
    const title = e.target.closest('h2, h3');
    if (!title || title !== dlg.querySelector('h2, h3') || e.button || sheet() || e.target.closest('button, a, input, select')) return;
    const b = boxOf(dlg);
    dlg.classList.add('moving');
    follow(title, e, (dx, dy) => setPlace(dlg, fitPlace({ x: b.x + dx, y: b.y + dy }, b, view())),
      () => dlg.classList.remove('moving'));
  });
}

const known = new WeakSet();

function opened(dlg) {
  const key = keyFor(dlg);
  if (!known.has(dlg)) { known.add(dlg); bindMove(dlg); }
  setPlace(dlg, null);
  // A question with two buttons has nothing to make room for.
  const wants = key && !dlg.matches('[data-fixed-size], #palette');
  if (wants && !dlg.querySelector('.dialog-grip')) dlg.append(gripFor(dlg, key));
  const saved = wants && !sheet() ? load(key) : null;
  setSize(dlg, saved && fitSize(saved, view()));
}

/** Watch for dialogs. Called once at boot. */
export function initDialogs() {
  new MutationObserver((changes) => {
    for (const c of changes) {
      if (c.target.nodeName === 'DIALOG' && c.target.open) opened(c.target);
    }
  }).observe(document.documentElement, { subtree: true, attributes: true, attributeFilter: ['open'] });
  // One that was moved or resized must stay in reach when the window shrinks.
  window.addEventListener('resize', () => {
    for (const dlg of document.querySelectorAll('dialog[open]')) {
      if (sheet()) { setSize(dlg, null); setPlace(dlg, null); continue; }
      if (dlg.classList.contains('sized')) setSize(dlg, fitSize(boxOf(dlg), view()));
      if (dlg.classList.contains('placed')) setPlace(dlg, fitPlace(boxOf(dlg), boxOf(dlg), view()));
    }
  });
}

/** Forget every remembered size. */
export function resetDialogSizes() {
  try {
    storedKeys(/^corral\.dialog\./).forEach((k) => localStorage.removeItem(k));
  } catch { return; }
  toast('Dialogs open at their usual size again');
}

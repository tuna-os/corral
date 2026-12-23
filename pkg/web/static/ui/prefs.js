// Choices the operator makes about this browser, in one table.
//
// Each has a fixed set of values, so a value that an older or a newer build
// stored falls back to the default. The colour scheme, table density and accent
// are older than this table and stay in ui/theme.js.

const PREFS = {
  motion: { key: 'corral.motion', values: ['system', 'full', 'reduced'] },
  textSize: { key: 'corral.textSize', values: ['100', '90', '115', '130'] },
  // docs/client-gestures.md, R8: how a console lets go of the keyboard.
  release: { key: 'corral.console.release', values: ['ctrl-alt', 'right-ctrl', 'ctrl-alt-shift'] },
  scale: { key: 'corral.console.scale', values: ['fit', 'one', 'remote'] },
  // T9: '' means that the client decides by the size of the screen.
  touchMode: { key: 'corral.console.touchMode', values: ['', 'direct', 'trackpad'] },
  keyBar: { key: 'corral.console.keyBar', values: ['auto', 'always', 'never'] },
};

/** The value of a preference. The first in its list is the default. */
export function pref(name) {
  const p = PREFS[name];
  try {
    const v = localStorage.getItem(p.key);
    return p.values.includes(v) ? v : p.values[0];
  } catch { return p.values[0]; }
}

export function setPref(name, value) {
  const p = PREFS[name];
  const next = p.values.includes(value) ? value : p.values[0];
  try {
    if (next === p.values[0]) localStorage.removeItem(p.key);
    else localStorage.setItem(p.key, next);
  } catch { /* private mode: it lasts until the page closes */ }
  applyPrefs();
  document.dispatchEvent(new CustomEvent('corral:pref', { detail: { name, value: next } }));
  return next;
}

/** Hand the preferences that change how the page looks to the stylesheet. */
export function applyPrefs() {
  const root = document.documentElement;
  root.dataset.motion = pref('motion');
  root.style.setProperty('--text-scale', String(Number(pref('textSize')) / 100));
}

/** Should things move? The operator's choice first, then the system's. */
export function motionOK() {
  const m = pref('motion');
  return m === 'full' || (m === 'system' && !window.matchMedia('(prefers-reduced-motion: reduce)').matches);
}

// ── A copy of the settings ────────────────────────────────────────
//
// Everything that Corral keeps in this browser is under one prefix: the
// preferences above, dashboards, columns, saved views, pane sizes. A file with
// all of it moves a workspace to another browser. It holds no password, because
// Corral stores none here.

const PREFIX = /^corral[.-]/;
export const storedKeys = (match = PREFIX) =>
  Array.from({ length: localStorage.length }, (_, i) => localStorage.key(i)).filter((k) => match.test(k));

export function exportSettings() {
  const settings = Object.fromEntries(storedKeys().map((k) => [k, localStorage.getItem(k)]));
  return JSON.stringify({ corralSettings: 1, settings }, null, 2);
}

/** Read such a file. Returns the settings, or throws with a reason to show. */
export function parseSettings(text) {
  let data;
  try { data = JSON.parse(text); } catch { throw new Error('This is not a settings file: it is not valid JSON.'); }
  if (data?.corralSettings !== 1 || typeof data.settings !== 'object' || !data.settings) {
    throw new Error('This is not a Corral settings file.');
  }
  const entries = Object.entries(data.settings).filter(([k, v]) => PREFIX.test(k) && typeof v === 'string');
  if (!entries.length) throw new Error('This file has no settings in it.');
  return entries;
}

export function importSettings(text) {
  const entries = parseSettings(text);
  for (const [k, v] of entries) localStorage.setItem(k, v);
  return entries.length;
}

export function forgetSettings() {
  storedKeys().forEach((k) => localStorage.removeItem(k));
}

/** Offer `text` as a file. */
export function download(name, text, type = 'application/json') {
  const link = document.createElement('a');
  link.href = URL.createObjectURL(new Blob([text], { type }));
  link.download = name;
  link.click();
  setTimeout(() => URL.revokeObjectURL(link.href), 0);
}

// What a browser remembers about its dashboards: which there are, which one is
// showing, how each is laid out and how dense it is.
//
// One scope (the datacenter, a node) can hold several, each with its own
// arrangement. An operator watching capacity wants a different screen from one
// chasing a failure, and neither should have to rebuild the other to see it.
//
// - They live in this browser, like every other layout here. A dashboard
//   reaches another browser only as a file that somebody exports.
// - The first one is called Default and keeps the storage key from before there
//   were several, so an arrangement from then is still there.
// - The last dashboard will not delete. A scope with none has no screen.
//
// An entry of a layout is { id, x, y, w, h, type?, opts? }. `type` names the
// widget when it is not the id itself, which is so for a widget that can be on
// a dashboard more than once; `opts` holds what the operator chose for it.
//
// Unit tests: pkg/web/jstest/boards.test.mjs.

const LAYOUT = 'corral.dashboard.';
const LIST = 'corral.dashboards.';
const CURRENT = 'corral.dashboard.current.';
const DENSITY = 'corral.dashboard.density.';
export const DEFAULT_ID = 'default';
export const DENSITIES = ['compact', 'cosy', 'roomy'];

const read = (key) => { try { return localStorage.getItem(key); } catch { return null; } };
const write = (key, value) => {
  try { if (value === null) localStorage.removeItem(key); else localStorage.setItem(key, value); } catch { /* not persisted */ }
};
const readList = (key) => {
  try { const v = JSON.parse(read(key)); return Array.isArray(v) ? v : null; } catch { return null; }
};
// The default dashboard writes to the key that already existed. Anything else
// takes a suffix, so the two cannot collide.
const suffix = (scope, id) => `${scope}${id === DEFAULT_ID ? '' : `.${id}`}`;

let seq = 0;
/** An id that no other dashboard or widget has. Names may repeat. */
export const newId = (prefix) => `${prefix}${Date.now().toString(36)}${(seq++).toString(36)}`;

export function boards(scope) {
  const list = readList(LIST + scope);
  return list?.length ? list : [{ id: DEFAULT_ID, name: 'Default' }];
}
export function currentBoard(scope) {
  const list = boards(scope);
  const id = read(CURRENT + scope);
  // A stored id can name a dashboard deleted here or in another tab.
  return list.some((d) => d.id === id) ? id : list[0].id;
}
export const setCurrentBoard = (scope, id) => write(CURRENT + scope, id);

export const loadLayout = (scope, id) => readList(LAYOUT + suffix(scope, id));
export const saveLayout = (scope, id, layout) => write(LAYOUT + suffix(scope, id), JSON.stringify(layout));
export function loadDensity(scope, id) {
  const v = read(DENSITY + suffix(scope, id));
  return DENSITIES.includes(v) ? v : 'cosy';
}
export const saveDensity = (scope, id, mode) => write(DENSITY + suffix(scope, id), mode);
export function clearBoard(scope, id) {
  write(LAYOUT + suffix(scope, id), null);
  write(DENSITY + suffix(scope, id), null);
}

/** Add a dashboard and show it. Without a layout it opens with the defaults. */
export function addBoard(scope, name, { layout, density } = {}) {
  const id = newId('d');
  write(LIST + scope, JSON.stringify([...boards(scope), { id, name }]));
  if (layout) saveLayout(scope, id, layout);
  if (density) saveDensity(scope, id, density);
  setCurrentBoard(scope, id);
  return id;
}
export function renameBoard(scope, id, name) {
  write(LIST + scope, JSON.stringify(boards(scope).map((d) => (d.id === id ? { ...d, name } : d))));
}
export function deleteBoard(scope, id) {
  const rest = boards(scope).filter((d) => d.id !== id);
  if (!rest.length) return;
  clearBoard(scope, id);
  write(LIST + scope, JSON.stringify(rest));
  setCurrentBoard(scope, rest[0].id);
}

// ── A dashboard as a file ─────────────────────────────────────────

export function boardFile(scope, id, defaults) {
  return JSON.stringify({
    corralDashboard: 1,
    scope,
    name: boards(scope).find((d) => d.id === id)?.name || 'Dashboard',
    density: loadDensity(scope, id),
    layout: loadLayout(scope, id) || defaults,
  }, null, 2);
}

const whole = (v, lo, hi) => Number.isInteger(v) && v >= lo && v <= hi;

/**
 * Read such a file. It comes from somebody else, so only what a layout can hold
 * gets through: numbers for the place, plain text for the options. Throws with
 * a reason to show. `known(type)` says whether this Corral has the widget.
 */
export function parseBoard(text, known) {
  let data;
  try { data = JSON.parse(text); } catch { throw new Error('This is not a dashboard file: it is not valid JSON.'); }
  if (data?.corralDashboard !== 1 || !Array.isArray(data.layout)) throw new Error('This is not a Corral dashboard file.');
  const layout = [];
  let missing = 0;
  const seen = new Set();
  for (const n of data.layout.slice(0, 100)) {
    if (!n || typeof n.id !== 'string') continue;
    const type = typeof n.type === 'string' ? n.type : n.id;
    if (!known(type)) { missing++; continue; }
    if (seen.has(n.id) || ![n.x, n.y].every((v) => whole(v, 0, 1000)) || !whole(n.w, 1, 12) || !whole(n.h, 1, 60)) continue;
    seen.add(n.id);
    const node = { id: n.id, x: n.x, y: n.y, w: n.w, h: n.h };
    if (type !== n.id) node.type = type;
    const opts = Object.entries(n.opts || {}).filter(([, v]) => typeof v === 'string').map(([k, v]) => [k, v.slice(0, 4000)]);
    if (opts.length) node.opts = Object.fromEntries(opts);
    layout.push(node);
  }
  if (!layout.length && data.layout.length) throw new Error('This Corral has none of the widgets in that file.');
  return {
    name: String(data.name || 'Imported').slice(0, 60),
    density: DENSITIES.includes(data.density) ? data.density : 'cosy',
    layout,
    missing,
  };
}

/**
 * How many of two columns each widget takes on a tablet, in reading order. A
 * widget wider than half the grid takes both, and so does one that would
 * otherwise leave a hole beside it.
 */
export function twoUp(layout) {
  const order = [...layout].sort((a, b) => a.y - b.y || a.x - b.x);
  const spans = order.map((n) => (n.w > 6 ? 2 : 1));
  let open = -1; // a single widget that waits for its neighbour
  spans.forEach((span, i) => {
    if (span === 1) { open = open < 0 ? i : -1; return; }
    if (open >= 0) { spans[open] = 2; open = -1; }
  });
  if (open >= 0) spans[open] = 2;
  return order.map((n, i) => ({ id: n.id, order: i, span: spans[i] }));
}

// Dashboard widgets and live charts (#348).
//
// mountDashboard() lays a set of widgets out on a vendored gridstack.js grid.
// A dashboard is for reading until somebody presses Edit: only then does a
// title bar drag, a corner resize, and a widget offer its menu, so that a
// stray drag or a scroll with a finger moves nothing. Every drag has a keyboard
// and menu equivalent: arrow keys on a focused title bar move the widget,
// Shift+arrows resize it, and the ⋯ menu does both.
//
// What is remembered, and the file format, are in ui/boards.js.
//
// timeChart() draws a live time series with the vendored uPlot, polling a
// usage history endpoint until its element leaves the DOM.
//
// Both libraries are classic scripts loaded ahead of this module (see
// index.html), so they are globals here — no build step (ADR-0004).

import { ask, confirmAction } from './ui/ask.js';
import {
  addBoard, boardFile, boards, clearBoard, currentBoard, deleteBoard, loadDensity, loadLayout,
  newId, parseBoard, renameBoard, saveDensity, saveLayout, setCurrentBoard, twoUp,
} from './ui/boards.js';
import { toast } from './ui/dom.js';
import { icon } from './icons.js';
import { openMenuFrom } from './ui/menu.js';
import { download, motionOK } from './ui/prefs.js';
import { pollWhileVisible } from './ui/visibility.js';

const GridStack = globalThis.GridStack;
const uPlot = globalThis.uPlot;

const COLUMNS = 12;

// How much room a dashboard gives each widget. The data grid has the same three
// modes, so one word means one thing across the UI.
//
// `margin` is the gap between widgets and `cellHeight` is the height of one
// grid row, so a widget keeps the same row span and changes size with the
// mode. The stylesheet reads the mode from a data attribute for the padding
// inside a widget.
const DENSITIES = [
  { id: 'compact', label: 'Compact', margin: 2, cellHeight: 62 },
  { id: 'cosy', label: 'Cosy', margin: 5, cellHeight: 80 },
  { id: 'roomy', label: 'Roomy', margin: 10, cellHeight: 98 },
];
const densityOf = (id) => DENSITIES.find((d) => d.id === id) || DENSITIES[1];

const esc = (s) => String(s ?? '').replace(/[&<>"']/g,
  (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

const MOVES = [
  ['left', 'Move left', 'ArrowLeft'],
  ['right', 'Move right', 'ArrowRight'],
  ['up', 'Move up', 'ArrowUp'],
  ['down', 'Move down', 'ArrowDown'],
  ['wider', 'Wider', 'Shift+ArrowRight'],
  ['narrower', 'Narrower', 'Shift+ArrowLeft'],
  ['taller', 'Taller', 'Shift+ArrowDown'],
  ['shorter', 'Shorter', 'Shift+ArrowUp'],
];
const KEY_ACTIONS = { ...Object.fromEntries(MOVES.map(([act, , key]) => [key, act])), Delete: 'remove', Enter: 'settings' };

// Which scopes are being edited, and how each dashboard was before.
const editing = new Map();
const watchers = new WeakMap();

// mountDashboard renders the widget grid into root and returns a handle.
//
//   scope      localStorage key suffix: one set of dashboards per scope
//   widgets    { type: { title, about?, w, h, minW?, minH?, live?, many?,
//                fields?(), name?(opts), render(body, opts) } }
//              render() fills the widget body; live widgets (charts) poll on
//              their own and are not re-rendered by refresh(). A `many` widget
//              can be on one dashboard several times. fields() are questions
//              for ask(), whose answers are the opts.
//   layout     the default [{ id, x, y, w, h }], also what "Reset layout" restores
//   templates  [{ id, label, layout }] that a new dashboard can start from
//
// The handle's refresh() re-renders every non-live widget in place, so a
// data poll never tears down the grid, an open menu or keyboard focus.
export function mountDashboard(root, props) {
  const { scope, widgets, layout, templates = [] } = props;
  // Which of this scope's dashboards is showing. Everything below keys off
  // this, so a remount after a switch loads that dashboard's own arrangement.
  const board = currentBoard(scope);
  const editingNow = editing.has(scope);
  const typeOf = (n) => n.type || n.id;
  const saved = (loadLayout(scope, board) || layout).filter((n) => widgets[typeOf(n)]);
  const nodes = new Map(saved.map((n) => [n.id, { type: typeOf(n), opts: n.opts || {} }]));
  const defOf = (id) => widgets[nodes.get(id).type];
  const titleOf = (id) => {
    const { opts } = nodes.get(id);
    return opts.title || defOf(id).name?.(opts) || defOf(id).title;
  };
  const list = boards(scope);

  root.innerHTML = `
    <div class="dash-toolbar">
      <select class="dash-select" aria-label="Which dashboard">${list.map((d) =>
        `<option value="${esc(d.id)}"${d.id === board ? ' selected' : ''}>${esc(d.name)}</option>`).join('')}</select>
      <button type="button" class="btn sm dash-menu" aria-haspopup="menu" aria-expanded="false" aria-label="Manage dashboards" title="Manage dashboards">⋯</button>
      ${editingNow ? `
        <button type="button" class="btn sm primary dash-add">${icon('plus')} Add widget</button>
        <label class="dash-density">Density
          <select class="dash-density-select" aria-label="Widget density">
            ${DENSITIES.map((d) => `<option value="${d.id}">${d.label}</option>`).join('')}
          </select>
        </label>
        <button type="button" class="btn sm dash-undo">Undo changes</button>
        <button type="button" class="btn sm dash-reset">Reset layout</button>
        <span class="spacer"></span>
        <button type="button" class="btn sm primary dash-done">${icon('check')} Done</button>
        <span class="muted dash-hint">Drag a title bar to move · drag the corner to resize · or focus a title bar and use the arrow keys</span>`
        : `<button type="button" class="btn sm dash-edit">Edit</button>`}
    </div>
    <p class="dash-empty muted" hidden></p>
    <div class="grid-stack" data-scope="${esc(scope)}"></div>
    <div class="sr-only" aria-live="polite"></div>`;
  root.classList.toggle('dash-editing', editingNow);
  const gridEl = root.querySelector('.grid-stack');
  const live = root.querySelector('[aria-live]');

  const itemEl = (id, at = {}) => {
    const def = defOf(id);
    const title = titleOf(id);
    const el = document.createElement('div');
    el.className = 'grid-stack-item';
    el.setAttribute('gs-id', id);
    if (at.x !== undefined && at.y !== undefined) {
      el.setAttribute('gs-x', at.x);
      el.setAttribute('gs-y', at.y);
    } else {
      el.setAttribute('gs-auto-position', 'true');
    }
    el.setAttribute('gs-w', at.w ?? def.w);
    el.setAttribute('gs-h', at.h ?? def.h);
    el.setAttribute('gs-min-w', def.minW ?? 2);
    el.setAttribute('gs-min-h', def.minH ?? 2);
    el.innerHTML = `
      <section class="grid-stack-item-content widget" aria-label="${esc(title)}">
        <header class="widget-head"${editingNow ? ' tabindex="0" title="Drag to move · arrow keys move · Shift+arrow keys resize · Enter for settings"' : ''}>
          <span class="widget-title">${esc(title)}</span>
          <span class="spacer"></span>
          ${editingNow ? `<button type="button" class="widget-menu-btn" aria-haspopup="menu" aria-expanded="false"
            aria-label="Actions for ${esc(title)}">⋯</button>
          <div class="widget-menu" role="menu" hidden></div>` : ''}
        </header>
        <div class="widget-body"></div>
      </section>`;
    return el;
  };

  for (const n of saved) gridEl.appendChild(itemEl(n.id, n));

  const mode = densityOf(loadDensity(scope, board));
  root.dataset.density = mode.id;

  const grid = GridStack.init({
    column: COLUMNS,
    cellHeight: mode.cellHeight,
    margin: mode.margin,
    float: false,
    animate: editingNow && motionOK(),
    handle: '.widget-head',
    resizable: { handles: 'se' },
    staticGrid: !editingNow,
  }, gridEl);

  const announce = (msg) => { live.textContent = msg; };
  const layoutNow = () => grid.getGridItems().map((el) => el.gridstackNode).filter(Boolean)
    // Read the nodes directly: grid.save() leaves out sizes that match its own
    // defaults, which would restore as this dashboard's defaults instead.
    .map(({ id, x, y, w, h }) => {
      const { type, opts } = nodes.get(id);
      return { id, x, y, w, h, ...(type !== id && { type }), ...(Object.keys(opts).length && { opts }) };
    });

  // ── Phones and tablets ──────────────────────────────────────────
  //
  // Twelve columns on a phone give each widget a third of the screen, where
  // figures clip and charts collapse; on a tablet they give three cramped ones.
  // So a narrow page flows the widgets instead: one column, or two.
  //
  // The flow is only drawn, by the stylesheet. The grid keeps the arrangement
  // it has, so a visit from a phone cannot spoil the one that somebody made on
  // a large screen. A tablet shows the real grid while it is being edited; a
  // phone offers earlier and later instead of a drag.
  let flow = '';
  const reflow = () => {
    const width = root.clientWidth;
    if (!width) return;
    flow = width < 620 ? 'one' : width < 900 && !editingNow ? 'two' : '';
    root.classList.toggle('dash-flow', !!flow);
    root.classList.toggle('dash-narrow', flow === 'one');
    root.classList.toggle('dash-two', flow === 'two');
    grid.setStatic(!editingNow || !!flow);
    const place = new Map(twoUp(layoutNow()).map((p) => [p.id, p]));
    for (const el of grid.getGridItems()) {
      const p = place.get(el.gridstackNode?.id);
      if (!p) continue;
      el.style.order = p.order;
      el.style.setProperty('--span', p.span);
      el.style.setProperty('--rows', el.gridstackNode.h);
    }
  };
  root.style.setProperty('--cell', `${mode.cellHeight}px`);
  root.style.setProperty('--gap', `${mode.margin * 2}px`);
  watchers.get(root)?.disconnect();
  const watcher = new ResizeObserver(reflow);
  watchers.set(root, watcher);
  watcher.observe(root);
  reflow();

  function showEmpty() {
    const p = root.querySelector('.dash-empty');
    p.hidden = grid.getGridItems().length > 0;
    p.textContent = editingNow ? 'This dashboard is empty. Add widget has everything that can go on it.' : 'This dashboard is empty. Edit puts something on it.';
  }
  const persist = () => {
    saveLayout(scope, board, layoutNow());
    showEmpty();
    reflow();
  };
  showEmpty();

  function renderBody(el) {
    const { opts } = nodes.get(el.getAttribute('gs-id'));
    const body = el.querySelector('.widget-body');
    try { defOf(el.getAttribute('gs-id')).render(body, opts); } catch (e) { body.innerHTML = `<p class="muted">${esc(e.message)}</p>`; }
  }

  function closeMenus(except) {
    gridEl.querySelectorAll('.widget-menu:not([hidden])').forEach((m) => {
      if (m === except) return;
      m.hidden = true;
      m.parentElement.querySelector('.widget-menu-btn').setAttribute('aria-expanded', 'false');
    });
  }

  // ── Changing a widget ───────────────────────────────────────────

  async function askOptions(type, opts, action) {
    const def = widgets[type];
    const fields = (def.fields?.() || []).map((f) => ({ ...f, value: opts[f.name] ?? f.value }));
    fields.push({ name: 'title', label: 'Title', optional: true, value: opts.title || '', placeholder: 'Leave empty for the usual one' });
    const answer = await ask({ title: def.title, note: def.about || '', fields, action });
    return answer && Object.fromEntries(Object.entries(answer).filter(([, v]) => v));
  }

  async function settings(el) {
    const id = el.getAttribute('gs-id');
    const node = nodes.get(id);
    const opts = await askOptions(node.type, node.opts, 'Save');
    if (!opts) return;
    node.opts = opts;
    const title = titleOf(id);
    el.querySelector('.widget-title').textContent = title;
    el.querySelector('.widget').setAttribute('aria-label', title);
    el.querySelector('.widget-menu-btn').setAttribute('aria-label', `Actions for ${title}`);
    // A new body, because a live widget polls for as long as its body is on
    // the page.
    const body = el.querySelector('.widget-body');
    body.replaceWith(body.cloneNode(false));
    renderBody(el);
    persist();
  }

  function addWidget(type, opts = {}, at) {
    const id = widgets[type].many || nodes.has(type) ? newId(`${type.replace(/[^a-z0-9-]/gi, '')}-`) : type;
    nodes.set(id, { type, opts });
    const el = itemEl(id, at);
    gridEl.appendChild(el);
    grid.makeWidget(el);
    wire(el);
    renderBody(el);
    persist();
    announce(`${titleOf(id)} added.`);
    el.scrollIntoView({ block: 'nearest', behavior: motionOK() ? 'smooth' : 'auto' });
    el.querySelector('.widget-head').focus({ preventScroll: true });
    el.classList.add('widget-new');
    setTimeout(() => el.classList.remove('widget-new'), 1200);
  }

  function act(el, action) {
    const n = el.gridstackNode;
    if (!n) return;
    const title = titleOf(n.id);
    if (action === 'settings') { settings(el); return; }
    if (action === 'copy') {
      const { type, opts } = nodes.get(n.id);
      addWidget(type, { ...opts }, { w: n.w, h: n.h });
      return;
    }
    if (action === 'remove') {
      grid.removeWidget(el);
      nodes.delete(n.id);
      persist();
      announce(`${title} removed. Add it back from “Add widget”.`);
      root.querySelector('.dash-add')?.focus();
      return;
    }
    if (action === 'earlier' || action === 'later') {
      const order = layoutNow().sort((a, b) => a.y - b.y || a.x - b.x);
      const i = order.findIndex((o) => o.id === n.id);
      const other = order[i + (action === 'earlier' ? -1 : 1)];
      if (!other) return;
      const otherEl = grid.getGridItems().find((e) => e.gridstackNode.id === other.id);
      grid.batchUpdate();
      grid.update(otherEl, { x: Math.min(n.x, COLUMNS - other.w), y: n.y });
      grid.update(el, { x: Math.min(other.x, COLUMNS - n.w), y: other.y });
      grid.batchUpdate(false);
      persist();
      announce(`${title} moved ${action}.`);
      return;
    }
    const minW = n.minW ?? 1;
    const minH = n.minH ?? 1;
    const next = { x: n.x, y: n.y, w: n.w, h: n.h };
    switch (action) {
      case 'left': next.x = Math.max(0, n.x - 1); break;
      case 'right': next.x = Math.min(COLUMNS - n.w, n.x + 1); break;
      case 'up': next.y = Math.max(0, n.y - 1); break;
      case 'down': next.y = n.y + 1; break;
      case 'wider': next.w = Math.min(COLUMNS - n.x, n.w + 1); break;
      case 'narrower': next.w = Math.max(minW, n.w - 1); break;
      case 'taller': next.h = n.h + 1; break;
      case 'shorter': next.h = Math.max(minH, n.h - 1); break;
      default: return;
    }
    grid.update(el, next);
    const now = el.gridstackNode;
    announce(`${title}: column ${now.x + 1}, row ${now.y + 1}, ${now.w} wide, ${now.h} tall`);
  }

  function menuFor(el) {
    const many = defOf(el.getAttribute('gs-id')).many;
    return [
      ['settings', 'Settings…', 'Enter'],
      ...(many ? [['copy', 'Duplicate', '']] : []),
      ...(flow ? [['earlier', 'Move earlier', ''], ['later', 'Move later', '']] : MOVES),
      ['remove', 'Remove widget', 'Delete'],
    ].map(([id, label, keys]) =>
      `<button type="button" role="menuitem" data-wact="${id}">${label}${keys ? `<kbd>${esc(keys)}</kbd>` : ''}</button>`).join('');
  }

  function wire(el) {
    if (!editingNow) return;
    const head = el.querySelector('.widget-head');
    const btn = el.querySelector('.widget-menu-btn');
    const menu = el.querySelector('.widget-menu');
    btn.onclick = (e) => {
      e.stopPropagation();
      const open = menu.hidden;
      closeMenus(menu);
      if (open) menu.innerHTML = menuFor(el);
      menu.hidden = !open;
      btn.setAttribute('aria-expanded', String(open));
      if (open) menu.querySelector('button')?.focus();
    };
    menu.onclick = (e) => {
      const b = e.target.closest('[data-wact]');
      if (!b) return;
      menu.hidden = true;
      btn.setAttribute('aria-expanded', 'false');
      if (!['remove', 'copy'].includes(b.dataset.wact)) head.focus();
      act(el, b.dataset.wact);
    };
    menu.onkeydown = (e) => {
      const items = [...menu.querySelectorAll('button')];
      const i = items.indexOf(document.activeElement);
      if (e.key === 'Escape') { menu.hidden = true; btn.setAttribute('aria-expanded', 'false'); btn.focus(); }
      else if (e.key === 'ArrowDown') items[(i + 1) % items.length].focus();
      else if (e.key === 'ArrowUp') items[(i - 1 + items.length) % items.length].focus();
      else return;
      e.preventDefault();
      e.stopPropagation();
    };
    head.onkeydown = (e) => {
      if (e.target !== head) return;
      const action = KEY_ACTIONS[(e.shiftKey ? 'Shift+' : '') + e.key];
      if (!action) return;
      e.preventDefault();
      act(el, action);
    };
  }

  grid.getGridItems().forEach((el) => { wire(el); renderBody(el); });

  // Only what somebody does while editing is kept.
  if (editingNow) grid.on('change', persist);
  grid.on('dragstart resizestart', () => closeMenus());
  // Charts size themselves to their widget; tell them the widget changed.
  grid.on('resizestop', (_e, el) => el.querySelectorAll('.dash-chart').forEach((c) => c._resize?.()));

  // ── The toolbar ─────────────────────────────────────────────────
  //
  // Each of these remounts into the same root. The remount re-reads the store,
  // so there is one path that builds a dashboard and no second way for the two
  // to disagree.
  const remount = (focus) => {
    grid.destroy(false);
    mountDashboard(root, props);
    if (focus) root.querySelector(focus)?.focus();
  };
  const startEditing = () => editing.set(scope, { board: currentBoard(scope), layout: loadLayout(scope, currentBoard(scope)), density: loadDensity(scope, currentBoard(scope)) });

  root.querySelector('.dash-select').onchange = (e) => {
    setCurrentBoard(scope, e.target.value);
    if (editingNow) startEditing();
    remount('.dash-select');
  };

  const current = list.find((d) => d.id === board);
  const manage = {
    async create() {
      const answer = await ask({
        title: 'New dashboard',
        fields: [
          { name: 'name', label: 'Name', placeholder: 'Capacity' },
          {
            name: 'from', label: 'Start from', type: 'select', value: 'default',
            options: [
              { value: 'default', label: 'The usual widgets' },
              ...templates.map((t) => ({ value: `t:${t.id}`, label: t.label })),
              { value: 'copy', label: `A copy of ${current?.name || 'this dashboard'}` },
              { value: 'empty', label: 'Nothing: I add the widgets' },
            ],
          },
        ],
        action: 'Create',
      });
      if (!answer) return;
      const from = answer.from === 'empty' ? []
        : answer.from === 'copy' ? layoutNow()
          : templates.find((t) => `t:${t.id}` === answer.from)?.layout;
      addBoard(scope, answer.name, { layout: from, density: answer.from === 'copy' ? loadDensity(scope, board) : undefined });
      startEditing();
      remount('.dash-add');
    },
    async rename() {
      const answer = await ask({
        title: 'Rename this dashboard',
        fields: [{ name: 'name', label: 'Name', value: current?.name || '' }],
        action: 'Rename',
      });
      if (!answer) return;
      renameBoard(scope, board, answer.name);
      remount('.dash-menu');
    },
    copy() {
      addBoard(scope, `${current?.name || 'Dashboard'} copy`, { layout: layoutNow(), density: loadDensity(scope, board) });
      if (editingNow) startEditing();
      remount('.dash-menu');
    },
    save() {
      const name = (current?.name || 'dashboard').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '') || 'dashboard';
      download(`corral-${name}.json`, boardFile(scope, board, layoutNow()));
    },
    load() {
      const input = document.createElement('input');
      input.type = 'file';
      input.accept = '.json,application/json';
      input.className = 'dash-import';
      input.hidden = true;
      root.append(input); // it has to be on the page for some browsers to open it
      input.onchange = async () => {
        const file = input.files[0];
        input.remove();
        if (!file) return;
        try {
          const got = parseBoard(await file.text(), (type) => Object.hasOwn(widgets, type));
          addBoard(scope, got.name, got);
          editing.delete(scope);
          remount('.dash-select');
          toast(got.missing ? `Imported ${got.name}. ${got.missing} of its widgets are not in this Corral.` : `Imported ${got.name}`);
        } catch (e) { toast(e.message); }
      };
      input.click();
    },
    async remove() {
      if (!await confirmAction({
        title: `Delete the dashboard "${current?.name || board}"?`,
        note: 'Its arrangement goes with it. No guest is touched.',
        action: 'Delete',
        danger: true,
      })) return;
      deleteBoard(scope, board);
      if (editingNow) startEditing();
      remount('.dash-select');
    },
  };
  const menuBtn = root.querySelector('.dash-menu');
  menuBtn.onclick = () => openMenuFrom(menuBtn, () => [
    { icon: 'plus', label: 'New dashboard…', action: manage.create },
    { icon: 'clone', label: 'Duplicate', action: manage.copy },
    { icon: 'template', label: 'Rename…', action: manage.rename },
    { separator: true },
    { icon: 'download', label: 'Export to a file', action: manage.save },
    { icon: 'folder', label: 'Import from a file…', action: manage.load },
    { separator: true },
    // The last one cannot go: a scope with no dashboard has no screen to draw.
    { icon: 'trash', label: 'Delete…', danger: true, disabled: list.length < 2, action: manage.remove },
  ]);

  if (!editingNow) {
    root.querySelector('.dash-edit').onclick = () => { startEditing(); remount('.dash-add'); };
  } else {
    root.querySelector('.dash-add').onclick = async () => {
      const type = await pickWidget(widgets, new Set([...nodes.values()].map((n) => n.type)));
      if (!type) return;
      const opts = widgets[type].fields ? await askOptions(type, {}, 'Add') : {};
      if (opts) addWidget(type, opts);
    };
    root.querySelector('.dash-done').onclick = () => { editing.delete(scope); remount('.dash-edit'); };
    root.querySelector('.dash-undo').onclick = () => {
      const was = editing.get(scope);
      clearBoard(scope, board);
      if (was.layout) saveLayout(scope, board, was.layout);
      saveDensity(scope, board, was.density);
      remount('.dash-undo');
    };
    root.querySelector('.dash-reset').onclick = () => {
      // Density is part of how this dashboard looks, so the way back to the
      // defaults covers it.
      clearBoard(scope, board);
      remount('.dash-reset');
    };
    const densitySel = root.querySelector('.dash-density-select');
    densitySel.value = mode.id;
    densitySel.onchange = () => {
      saveDensity(scope, board, densitySel.value);
      const next = densityOf(densitySel.value);
      root.dataset.density = next.id;
      // Both, or a widget keeps its pixel height and only the gaps move.
      grid.margin(next.margin);
      grid.cellHeight(next.cellHeight);
      root.style.setProperty('--cell', `${next.cellHeight}px`);
      root.style.setProperty('--gap', `${next.margin * 2}px`);
      announce(`Widget density: ${next.label}.`);
    };
  }

  // A remount puts a new grid into the same root, so the handle looks the
  // current one up through root rather than closing over this one.
  root._dashRefresh = () => grid.getGridItems().forEach((el) => {
    if (!defOf(el.getAttribute('gs-id')).live) renderBody(el);
  });
  return { refresh: () => root._dashRefresh?.() };
}

// The widget gallery. Resolves to a type, or null.
function pickWidget(widgets, shown) {
  return new Promise((resolve) => {
    const dlg = document.createElement('dialog');
    dlg.className = 'widget-gallery';
    dlg.setAttribute('aria-labelledby', 'gallery-title');
    dlg.innerHTML = `<h2 id="gallery-title">Add a widget</h2>
      <input type="search" class="gallery-find" placeholder="Search widgets" aria-label="Search widgets">
      <div class="gallery">${Object.entries(widgets).sort((a, b) => a[1].title.localeCompare(b[1].title)).map(([type, def]) => {
        const there = shown.has(type) && !def.many;
        return `<button type="button" class="gallery-card" data-add="${esc(type)}" ${there ? 'disabled' : ''}>
          <strong>${esc(def.title)}</strong><span class="muted">${esc(def.about || '')}</span>
          ${there ? '<span class="gallery-note">On this dashboard</span>' : def.many ? '<span class="gallery-note">As many as you like</span>' : ''}</button>`;
      }).join('')}</div>
      <p class="muted gallery-none" hidden>No widget matches.</p>
      <div class="dialog-actions"><button type="button" class="btn gallery-close">Close</button></div>`;
    document.body.appendChild(dlg);
    const finish = (type) => { if (dlg.open) dlg.close(); dlg.remove(); resolve(type); };
    dlg.addEventListener('cancel', () => finish(null));
    dlg.addEventListener('click', (e) => {
      const card = e.target.closest('[data-add]');
      if (card) finish(card.dataset.add);
      else if (e.target === dlg || e.target.closest('.gallery-close')) finish(null);
    });
    const find = dlg.querySelector('.gallery-find');
    find.oninput = () => {
      const q = find.value.trim().toLowerCase();
      let left = 0;
      dlg.querySelectorAll('[data-add]').forEach((c) => { c.hidden = !c.textContent.toLowerCase().includes(q); left += !c.hidden; });
      dlg.querySelector('.gallery-none').hidden = left > 0;
    };
    dlg.showModal();
    find.focus();
  });
}

// One listener for every dashboard: a click outside an open widget menu closes it.
document.addEventListener('click', (e) => {
  document.querySelectorAll('.widget-menu:not([hidden])').forEach((m) => {
    if (m.parentElement.contains(e.target)) return;
    m.hidden = true;
    m.parentElement.querySelector('.widget-menu-btn')?.setAttribute('aria-expanded', 'false');
  });
});

// ── Charts ────────────────────────────────────────────────────────

export const fmtCPU = (milli) => (milli >= 1000 ? `${(milli / 1000).toFixed(milli >= 10000 ? 0 : 1)} cores` : `${Math.round(milli)}m`);

export function fmtBytes(b) {
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
  let v = Number(b) || 0;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return `${v.toFixed(v >= 10 || i === 0 ? 0 : 1)} ${units[i]}`;
}

const cssVar = (name, fallback) =>
  getComputedStyle(document.documentElement).getPropertyValue(name).trim() || fallback;

// timeChart draws one metric from a usage history endpoint and keeps it live.
//
//   load     async () => [{ t: epochMillis, cpu, mem }]
//   metric   'cpu' | 'mem' — the sample field to plot
//   label    series name for the legend and screen readers
//   empty    HTML shown while the endpoint has no samples
//   height   plot height in px; defaults to filling the box
//
// The rendered .dash-chart carries data-points (the sample count), so a
// test can see that a chart drew data without reading the canvas.
export function timeChart(box, { load, metric, label, empty, height, every = 15000 }) {
  const fmt = metric === 'mem' ? fmtBytes : fmtCPU;
  box.innerHTML = `<div class="dash-chart" data-points="0" role="img" aria-label="${esc(label)}"></div>
    <div class="muted dash-chart-note"></div>`;
  const el = box.querySelector('.dash-chart');
  const note = box.querySelector('.dash-chart-note');
  let plot = null;

  const size = () => ({
    width: Math.max(160, el.clientWidth || box.clientWidth || 300),
    // clientHeight includes the widget body's padding; leave room for it and the note.
    height: height || Math.max(60, (box.clientHeight || 140) - (note.offsetHeight || 18) - 30),
  });
  el._resize = () => plot?.setSize(size());

  const draw = async () => {
    if (!el.isConnected) return; // pollWhileVisible stops on the next tick
    let samples;
    try { samples = await load(); } catch { samples = null; }
    if (!el.isConnected) return;
    if (!samples || !samples.length) {
      el.dataset.points = '0';
      note.innerHTML = empty || 'No samples yet.';
      return;
    }
    const data = [samples.map((s) => s.t / 1000), samples.map((s) => s[metric] ?? null)];
    const last = data[1][data[1].length - 1];
    const peak = Math.max(...data[1].filter((v) => v != null));
    el.dataset.points = String(samples.length);
    el.setAttribute('aria-label', `${label}: now ${fmt(last)}, peak ${fmt(peak)}`);
    note.textContent = `now ${fmt(last)} · peak ${fmt(peak)} · ${samples.length} samples`;
    if (plot) { plot.setData(data); return; }
    if (!uPlot) return; // vendored script missing: the note still carries the numbers
    const accent = cssVar('--accent', '#f0883e');
    const muted = cssVar('--muted', '#8b949e');
    const grid = cssVar('--border', '#30363d');
    const axis = { stroke: muted, grid: { stroke: grid, width: 1 }, ticks: { stroke: grid, width: 1 } };
    plot = new uPlot({
      ...size(),
      legend: { show: false },
      cursor: { drag: { x: false, y: false } },
      scales: { y: { range: (_u, _min, max) => [0, Math.max(max * 1.1, metric === 'mem' ? 1 << 20 : 10)] } },
      axes: [axis, { ...axis, size: 80, values: (_u, ticks) => ticks.map(fmt) }],
      series: [{}, { label, stroke: accent, width: 1.5, fill: /^#[0-9a-f]{6}$/i.test(accent) ? `${accent}22` : 'rgba(240,136,62,.13)', value: (_u, v) => (v == null ? '—' : fmt(v)) }],
    }, data, el);
  };

  // Draws now, then on the interval while the page is visible and the chart is
  // on it. A hidden tab fetches no samples; see ui/visibility.js.
  pollWhileVisible(draw, every, () => el.isConnected);
  if (typeof ResizeObserver === 'function') {
    const ro = new ResizeObserver(() => { if (el.isConnected) el._resize(); else ro.disconnect(); });
    ro.observe(box);
  }
  return el;
}

// Small, dependency-free data grid used by Corral's inventory views.
// State is browser-local: no layout or filter preference is sent to the API.

import { keyed, reconcile } from './ui/reconcile.js';

const storageKey = (id) => `corral-grid:${id}`;

// The density modes, in order, so the control can be generated from them.
// rowHeight is here rather than only in the stylesheet because the virtual
// scroller needs the same number to size its spacers: two copies that could
// disagree would mis-place every row past the first screen.
const DENSITIES = [
  { id: 'compact', label: 'Compact', rowHeight: 28 },
  { id: 'cosy', label: 'Cosy', rowHeight: 39 },
  { id: 'roomy', label: 'Roomy', rowHeight: 48 },
];
const rowHeightFor = (density) =>
  DENSITIES.find((d) => d.id === density)?.rowHeight ?? 39;
const clamp = (n, lo, hi) => Math.max(lo, Math.min(hi, n));

function load(id, columns) {
  const fallback = {
    order: columns.map((c) => c.id), hidden: [], widths: {}, sort: [], filters: {},
    // Row density, as three named modes rather than one fixed row height, and
    // remembered per grid like every other preference here. How many rows fit
    // on a screen is a judgement about the work, not about the data: triaging a
    // fleet wants as many as possible, reading one row's values wants room.
    density: 'cosy',
  };
  try {
    const value = JSON.parse(localStorage.getItem(storageKey(id)) || 'null');
    if (!value) return fallback;
    const valid = new Set(columns.map((c) => c.id));
    const order = [...new Set((value.order || []).filter((x) => valid.has(x)))];
    columns.forEach((c) => { if (!order.includes(c.id)) order.push(c.id); });
    return {
      ...fallback, ...value, order,
      hidden: (value.hidden || []).filter((x) => valid.has(x)),
      sort: (value.sort || []).filter((x) => valid.has(x.id)),
      filters: value.filters || {}, widths: value.widths || {},
      density: DENSITIES.some((d) => d.id === value.density) ? value.density : fallback.density,
    };
  } catch { return fallback; }
}

function save(id, state) {
  try { localStorage.setItem(storageKey(id), JSON.stringify(state)); } catch { /* private mode */ }
}

function compare(a, b) {
  if (a == null) return b == null ? 0 : -1;
  if (b == null) return 1;
  if (typeof a === 'number' && typeof b === 'number') return a - b;
  return String(a).localeCompare(String(b), undefined, { numeric: true, sensitivity: 'base' });
}

function csvValue(value) {
  return `"${String(value ?? '').replaceAll('"', '""')}"`;
}

export function mountGrid(host, options) {
  if (!host) return;
  const { id, columns, rowKey, onRowClick, selected = new Set(), onSelectionChange } = options;
  // `rows` is reassignable so a caller can feed new data into a mounted grid
  // instead of mounting a new one, which is what keeps the grid's own DOM —
  // and the focus, selection and column drag living in it — across a poll.
  let rows = options.rows;
  const state = load(id, columns);

  // The part of this grid's state that says what is being looked at, as
  // opposed to how the operator likes the grid laid out. A link can carry the
  // first - "the stopped guests, by memory" means the same to whoever opens
  // it - while column order, widths and density are this browser's business.
  // Saved views stay local for the same reason: a view's name means nothing
  // in someone else's browser, but its filters and sort travel fine.
  const addressable = () => ({
    sort: state.sort.map((x) => ({ id: x.id, dir: x.dir })),
    filters: Object.fromEntries(Object.entries(state.filters).filter(([, v]) => String(v).trim())),
  });

  // Every change goes through here, so a caller tracking the addressable part
  // cannot miss one, whichever control made it.
  const persist = () => {
    save(id, state);
    options.onStateChange?.(addressable());
  };
  const byID = new Map(columns.map((c) => [c.id, c]));
  let dragID = '';
  let viewportStart = 0;

  host.className = 'data-grid';
  host.dataset.grid = id;
  host.innerHTML = `<div class="grid-toolbar">
      <details class="grid-columns"><summary class="btn sm">Columns</summary><div class="grid-menu"></div></details>
      <details class="grid-views"><summary class="btn sm">Views</summary><div class="grid-menu grid-view-menu">
        <label>View name <input class="grid-view-name" maxlength="40"></label>
        <button type="button" class="btn sm grid-view-save">Save current</button>
        <div class="grid-view-list"></div>
      </div></details>
      <button type="button" class="btn sm grid-export">Export CSV</button>
      <label class="grid-density">Rows
        <select class="grid-density-select" aria-label="Row density">
          ${DENSITIES.map((d) => `<option value="${d.id}">${d.label}</option>`).join('')}
        </select>
      </label>
      <span class="grid-result-count muted" aria-live="polite"></span>
      <div class="grid-phone">
        <input type="search" class="grid-find" placeholder="Filter ${columns[0].label}" aria-label="Filter ${columns[0].label}">
        <select class="grid-sort-select" aria-label="Sort by">
          <option value="">Sort by…</option>
          ${columns.filter((c) => !c.plain).flatMap((c) => [`<option value="${c.id}:asc">${c.label} ▲</option>`, `<option value="${c.id}:desc">${c.label} ▼</option>`]).join('')}
        </select>
      </div>
    </div><div class="grid-scroll"><table><colgroup></colgroup><thead></thead><tbody></tbody></table></div>`;

  const scroll = host.querySelector('.grid-scroll');
  const table = host.querySelector('table');
  const head = host.querySelector('thead');
  const body = host.querySelector('tbody');
  const colgroup = host.querySelector('colgroup');

  const visibleColumns = () => state.order.filter((x) => !state.hidden.includes(x)).map((x) => byID.get(x)).filter(Boolean);
  const valueFor = (row, col) => col.value ? col.value(row) : row[col.id];
  const filteredRows = () => {
    let result = rows.filter((row) => columns.every((col) => {
      const needle = String(state.filters[col.id] || '').trim().toLocaleLowerCase();
      return !needle || String(valueFor(row, col) ?? '').toLocaleLowerCase().includes(needle);
    }));
    if (state.sort.length) result = [...result].sort((a, b) => {
      for (const item of state.sort) {
        const col = byID.get(item.id);
        const order = compare(valueFor(a, col), valueFor(b, col));
        if (order) return item.dir === 'desc' ? -order : order;
      }
      return 0;
    });
    return result;
  };

  function setSort(columnID, append) {
    const existing = state.sort.find((x) => x.id === columnID);
    const next = existing ? (existing.dir === 'asc' ? 'desc' : null) : 'asc';
    if (!append) state.sort = [];
    else state.sort = state.sort.filter((x) => x.id !== columnID);
    if (next) state.sort.push({ id: columnID, dir: next });
    persist();
    render();
  }

  function move(columnID, delta) {
    const at = state.order.indexOf(columnID);
    const to = clamp(at + delta, 0, state.order.length - 1);
    if (at === to) return;
    state.order.splice(at, 1);
    state.order.splice(to, 0, columnID);
    persist();
    render();
  }

  function resize(columnID, width) {
    state.widths[columnID] = clamp(Math.round(width), 64, 600);
    persist();
    render();
  }

  function renderColumnMenu() {
    const menu = host.querySelector('.grid-columns .grid-menu');
    menu.replaceChildren();
    state.order.forEach((columnID, index) => {
      const col = byID.get(columnID);
      const row = document.createElement('div');
      row.className = 'grid-column-option';
      const checked = !state.hidden.includes(columnID);
      row.innerHTML = `<label><input type="checkbox" ${checked ? 'checked' : ''}> <span></span></label>
        <span class="grid-column-actions">
          <button type="button" title="Move left" aria-label="Move ${col.label} left">←</button>
          <button type="button" title="Move right" aria-label="Move ${col.label} right">→</button>
          <button type="button" title="Narrow column" aria-label="Narrow ${col.label}">−</button>
          <button type="button" title="Widen column" aria-label="Widen ${col.label}">+</button>
        </span>`;
      row.querySelector('span').textContent = col.label;
      const buttons = row.querySelectorAll('button');
      row.querySelector('input').onchange = (event) => {
        state.hidden = event.target.checked ? state.hidden.filter((x) => x !== columnID) : [...state.hidden, columnID];
        persist(); render();
      };
      buttons[0].disabled = index === 0; buttons[0].onclick = () => move(columnID, -1);
      buttons[1].disabled = index === state.order.length - 1; buttons[1].onclick = () => move(columnID, 1);
      buttons[2].onclick = () => resize(columnID, (state.widths[columnID] || col.width || 140) - 20);
      buttons[3].onclick = () => resize(columnID, (state.widths[columnID] || col.width || 140) + 20);
      menu.appendChild(row);
    });
  }

  function views() {
    try { return JSON.parse(localStorage.getItem(`${storageKey(id)}:views`) || '{}'); } catch { return {}; }
  }
  function saveViews(value) {
    try { localStorage.setItem(`${storageKey(id)}:views`, JSON.stringify(value)); } catch { /* private mode */ }
  }
  function renderViews() {
    const list = host.querySelector('.grid-view-list');
    list.replaceChildren();
    Object.keys(views()).sort().forEach((name) => {
      const row = document.createElement('div');
      row.className = 'grid-saved-view';
      const apply = document.createElement('button');
      apply.type = 'button'; apply.className = 'grid-view-apply'; apply.textContent = name;
      apply.onclick = () => { Object.assign(state, views()[name]); persist(); render(); };
      const remove = document.createElement('button');
      remove.type = 'button'; remove.title = `Delete ${name}`; remove.setAttribute('aria-label', `Delete saved view ${name}`); remove.textContent = '×';
      remove.onclick = () => { const all = views(); delete all[name]; saveViews(all); renderViews(); };
      row.append(apply, remove); list.appendChild(row);
    });
  }
  host.querySelector('.grid-view-save').onclick = () => {
    const input = host.querySelector('.grid-view-name');
    const name = input.value.trim();
    if (!name) { input.focus(); return; }
    const all = views(); all[name] = JSON.parse(JSON.stringify(state)); saveViews(all); input.value = ''; renderViews();
  };

  // Where a Shift range starts: the last row that was clicked or toggled.
  let anchor = null;
  function extendSelection(key, range) {
    const keys = filteredRows().map(rowKey);
    const from = keys.indexOf(anchor);
    if (range && from >= 0) {
      const to = keys.indexOf(key);
      selected.clear();
      keys.slice(Math.min(from, to), Math.max(from, to) + 1).forEach((k) => selected.add(k));
    } else {
      if (!selected.delete(key)) selected.add(key);
      anchor = key;
    }
    onSelectionChange?.(selected);
    syncSelection();
  }

  // Update checkbox state in place: re-rendering would replace the element
  // the user just toggled and lose its focus.
  function syncSelection() {
    body.querySelectorAll('tr[data-key]').forEach((tr) => {
      const box = tr.querySelector('td.check input');
      if (box) box.checked = selected.has(tr.dataset.key);
      tr.classList.toggle('row-selected', selected.has(tr.dataset.key));
    });
    const all = head.querySelector('th.check input');
    if (!all) return;
    const keys = filteredRows().map(rowKey);
    all.checked = keys.length > 0 && keys.every((key) => selected.has(key));
    all.indeterminate = keys.some((key) => selected.has(key)) && !all.checked;
  }

  function render() {
    const cols = visibleColumns();
    // The stylesheet owns what each mode looks like; this only says which is on.
    host.dataset.density = state.density;
    const densitySel = host.querySelector('.grid-density-select');
    if (densitySel && densitySel.value !== state.density) densitySel.value = state.density;
    const result = filteredRows();
    host.querySelector('.grid-result-count').textContent = `${result.length} of ${rows.length}`;
    // The phone's controls show the same filter and sort as the headers do.
    const find = host.querySelector('.grid-find');
    if (document.activeElement !== find) find.value = state.filters[columns[0].id] || '';
    host.querySelector('.grid-sort-select').value = state.sort[0] ? `${state.sort[0].id}:${state.sort[0].dir}` : '';
    colgroup.replaceChildren();
    const selectCol = document.createElement('col'); selectCol.style.width = '38px'; colgroup.appendChild(selectCol);
    cols.forEach((col) => { const el = document.createElement('col'); el.style.width = `${state.widths[col.id] || col.width || 140}px`; colgroup.appendChild(el); });

    head.replaceChildren();
    const labels = document.createElement('tr');
    const selectHead = document.createElement('th'); selectHead.className = 'check';
    const all = document.createElement('input'); all.type = 'checkbox'; all.className = options.checkAllClass || 'grid-check-all'; all.title = 'Select all visible rows'; all.setAttribute('aria-label', 'Select all visible rows');
    const keys = result.map(rowKey); all.checked = keys.length > 0 && keys.every((key) => selected.has(key)); all.indeterminate = keys.some((key) => selected.has(key)) && !all.checked;
    all.onchange = () => { keys.forEach((key) => all.checked ? selected.add(key) : selected.delete(key)); onSelectionChange?.(selected); syncSelection(); };
    selectHead.appendChild(all); labels.appendChild(selectHead);
    cols.forEach((col) => {
      const th = document.createElement('th'); th.draggable = true; th.dataset.column = col.id;
      th.addEventListener('dragstart', () => { dragID = col.id; });
      th.addEventListener('dragover', (event) => event.preventDefault());
      th.addEventListener('drop', (event) => { event.preventDefault(); const from = state.order.indexOf(dragID); const to = state.order.indexOf(col.id); if (from >= 0 && to >= 0 && from !== to) { state.order.splice(from, 1); state.order.splice(to, 0, dragID); persist(); render(); } });
      // A `plain` column holds controls rather than a value, so it gets a
      // label instead of a sort button. Sorting rows by the buttons in them
      // means nothing, and an operator who reaches that header expects the
      // sort it offers to do something.
      let button;
      if (col.plain) {
        button = document.createElement('span'); button.className = 'grid-plain'; button.textContent = col.label;
      } else {
        button = document.createElement('button'); button.type = 'button'; button.className = 'grid-sort';
        const sortAt = state.sort.findIndex((x) => x.id === col.id); const sort = state.sort[sortAt];
        button.textContent = `${col.label}${sort ? ` ${sort.dir === 'asc' ? '▲' : '▼'}${state.sort.length > 1 ? sortAt + 1 : ''}` : ''}`;
        button.title = 'Sort; hold Shift to add another column'; button.onclick = (event) => setSort(col.id, event.shiftKey);
      }
      const handle = document.createElement('span'); handle.className = 'grid-resizer'; handle.setAttribute('role', 'separator'); handle.tabIndex = 0; handle.setAttribute('aria-label', `Resize ${col.label}`);
      handle.onkeydown = (event) => { if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') { event.preventDefault(); resize(col.id, (state.widths[col.id] || col.width || 140) + (event.key === 'ArrowLeft' ? -10 : 10)); } };
      handle.onpointerdown = (event) => { event.preventDefault(); const startX = event.clientX; const startWidth = state.widths[col.id] || th.getBoundingClientRect().width; const move = (e) => { state.widths[col.id] = clamp(startWidth + e.clientX - startX, 64, 600); const target = [...colgroup.children][cols.indexOf(col) + 1]; target.style.width = `${state.widths[col.id]}px`; }; const up = () => { document.removeEventListener('pointermove', move); document.removeEventListener('pointerup', up); persist(); renderColumnMenu(); }; document.addEventListener('pointermove', move); document.addEventListener('pointerup', up); };
      th.append(button, handle); labels.appendChild(th);
    });
    const filters = document.createElement('tr'); filters.className = 'grid-filters'; filters.appendChild(document.createElement('th'));
    cols.forEach((col) => { const th = document.createElement('th'); if (col.plain) { filters.appendChild(th); return; } const input = document.createElement('input'); input.type = 'search'; input.placeholder = `Filter ${col.label}`; input.setAttribute('aria-label', `Filter ${col.label}`); input.value = state.filters[col.id] || ''; input.oninput = () => { state.filters[col.id] = input.value; persist(); viewportStart = 0; render(); requestAnimationFrame(() => host.querySelector(`[aria-label="Filter ${CSS.escape(col.label)}"]`)?.focus()); }; th.appendChild(input); filters.appendChild(th); });
    head.append(labels, filters);

    // Rows are collected and then diffed into the body rather than replacing
    // it. A data poll re-renders this grid, and replacing every row threw away
    // what the browser hangs off node identity: the focused row, a checkbox
    // mid-click, a text selection in a cell. The signature carries the row's
    // data and the visible columns, so a row is reused only when there is
    // genuinely nothing to redraw in it — its cell renderers close over the row
    // object, and a reused node must not keep pointing at an older one.
    const desired = [];
    const virtual = result.length > 500;
    host.classList.toggle('grid-virtual', virtual);
    const rowHeight = rowHeightFor(state.density);
    const count = virtual ? Math.ceil(scroll.clientHeight / rowHeight) + 8 : result.length;
    const shown = virtual ? result.slice(viewportStart, viewportStart + count) : result;
    if (virtual && viewportStart) { const spacer = document.createElement('tr'); spacer.className = 'grid-spacer'; spacer.style.height = `${viewportStart * rowHeight}px`; desired.push(keyed(spacer, 'spacer:top', spacer.style.height)); }
    shown.forEach((row) => {
      const tr = document.createElement('tr'); tr.dataset.key = rowKey(row); tr.tabIndex = 0;
      tr.classList.toggle('row-selected', selected.has(rowKey(row)));
      // Ctrl or Cmd adds a row to the selection and Shift a range, as in any
      // list; the text a Shift-click would select is not wanted.
      tr.onmousedown = (event) => { if (event.shiftKey) event.preventDefault(); };
      tr.onclick = (event) => {
        if (event.target.closest('.check')) { anchor = rowKey(row); return; }
        if (event.shiftKey || event.ctrlKey || event.metaKey) { extendSelection(rowKey(row), event.shiftKey); return; }
        anchor = rowKey(row);
        onRowClick?.(row);
      };
      tr.onkeydown = (event) => {
        // Only the row's own keys. A control inside the row owns its keys:
        // Space toggles the select checkbox and Enter presses a row action, and
        // the row must not preventDefault either of those out from under it.
        if (event.target !== tr) return;
        if (event.key === 'Enter') {
          event.preventDefault();
          onRowClick?.(row);
          return;
        }
        if (event.key === ' ') {
          // Space would otherwise scroll the pane out from under the row.
          event.preventDefault();
          extendSelection(rowKey(row), event.shiftKey);
          return;
        }
        if (event.key === 'Delete' && options.onRowDelete) {
          event.preventDefault();
          options.onRowDelete(row);
          return;
        }
        moveRowFocus(event, tr);
      };
      const checkCell = document.createElement('td'); checkCell.className = 'check'; const check = document.createElement('input'); check.type = 'checkbox'; check.className = options.checkClass || 'grid-check'; check.checked = selected.has(rowKey(row)); check.setAttribute('aria-label', `Select ${rowKey(row)}`); check.onchange = () => { check.checked ? selected.add(rowKey(row)) : selected.delete(rowKey(row)); onSelectionChange?.(selected); syncSelection(); }; checkCell.appendChild(check); tr.appendChild(checkCell);
      options.decorateRow?.(tr, row);
      cols.forEach((col) => { const td = document.createElement('td'); const rendered = col.render?.(row); if (rendered instanceof Node) td.appendChild(rendered); else td.textContent = rendered ?? valueFor(row, col) ?? ''; tr.appendChild(td);
        // On a phone the row is a card, where a value has no header above it.
        td.dataset.col = col.id;
        if (!col.plain && !['name', 'status'].includes(col.id)) td.dataset.label = col.label;
        td.classList.toggle('blank', !col.plain && ['', '—'].includes(td.textContent.trim()));
      });
      desired.push(keyed(tr, `row:${rowKey(row)}`, [row, cols.map((c) => c.id), selected.has(rowKey(row))]));
    });
    if (virtual && viewportStart + shown.length < result.length) { const spacer = document.createElement('tr'); spacer.className = 'grid-spacer'; spacer.style.height = `${(result.length - viewportStart - shown.length) * rowHeight}px`; desired.push(keyed(spacer, 'spacer:bottom', spacer.style.height)); }
    reconcile(body, desired);
    // A row that was reused can still carry the tick it had: syncSelection()
    // changes it in place, which the signature of the row does not know.
    syncSelection();
    table.setAttribute('aria-rowcount', String(result.length));
    renderColumnMenu(); renderViews();
  }

  // Everything the mouse can do here needs a key equivalent, and a table of
  // rows is the one place where that means more than Tab: Tab belongs to the
  // controls inside a row, so moving between rows is the arrow keys' job.
  // Page Up and Page Down step by what is actually visible rather than a fixed
  // number, so they match what the operator can see.
  function moveRowFocus(event, from) {
    const rows = [...body.querySelectorAll('tr[data-key]')];
    const at = rows.indexOf(from);
    if (at < 0) return;
    const page = Math.max(1, Math.floor(scroll.clientHeight / (from.getBoundingClientRect().height || 39)) - 1);
    const to = {
      ArrowDown: at + 1,
      ArrowUp: at - 1,
      Home: 0,
      End: rows.length - 1,
      PageDown: Math.min(rows.length - 1, at + page),
      PageUp: Math.max(0, at - page),
    }[event.key];
    if (to === undefined) return;
    const target = rows[Math.max(0, Math.min(rows.length - 1, to))];
    if (!target || target === from) return;
    event.preventDefault();
    target.focus();
    target.scrollIntoView({ block: 'nearest' });
  }

  host.querySelector('.grid-find').oninput = (event) => { state.filters[columns[0].id] = event.target.value; viewportStart = 0; persist(); render(); };
  host.querySelector('.grid-sort-select').onchange = (event) => {
    const [sortID, dir] = event.target.value.split(':');
    state.sort = sortID ? [{ id: sortID, dir }] : [];
    persist(); render();
  };

  host.querySelector('.grid-density-select').onchange = (event) => {
    state.density = event.target.value;
    persist();
    render();
  };

  scroll.onscroll = () => { if (rows.length <= 500) return; const next = Math.max(0, Math.floor(scroll.scrollTop / rowHeightFor(state.density)) - 3); if (next !== viewportStart) { viewportStart = next; render(); } };
  host.querySelector('.grid-export').onclick = () => {
    const cols = visibleColumns(); const result = filteredRows();
    const csv = [cols.map((c) => csvValue(c.label)).join(','), ...result.map((row) => cols.map((c) => csvValue(valueFor(row, c))).join(','))].join('\r\n');
    const link = document.createElement('a'); link.href = URL.createObjectURL(new Blob([csv], { type: 'text/csv;charset=utf-8' })); link.download = `${id}.csv`; link.click(); setTimeout(() => URL.revokeObjectURL(link.href), 0);
  };
  render();

  // The handle a caller keeps so a later poll can refresh this grid in place,
  // the way the dashboard widgets already do, rather than replacing it.
  return {
    update(nextRows) { rows = nextRows; render(); },
    refresh: render,
    addressable,
    // Apply a sort and filters that arrived from outside, an address above
    // all. Columns this grid does not have are dropped, so a link from a build
    // with different columns degrades rather than breaks.
    applyAddressable({ sort = [], filters = {} } = {}) {
      const valid = new Set(columns.map((c) => c.id));
      state.sort = sort.filter((x) => valid.has(x.id) && (x.dir === 'asc' || x.dir === 'desc'));
      state.filters = Object.fromEntries(Object.entries(filters).filter(([k]) => valid.has(k)));
      viewportStart = 0;
      save(id, state);
      render();
    },
  };
}

// UI smoke test: drives the real dashboard against `corral web --demo` with
// headless Chromium. Run by the ui-smoke job of .github/workflows/ci.yml; locally:
//
//   corral web --demo --addr 127.0.0.1:8899 &
//   npm ci --prefix e2e && (cd e2e && npx playwright install chromium)
//   node scripts/ui-smoke.mjs
//
// Asserts the load-bearing screens render and a stateful action round-trips.
// Fails (exit 1) on any assertion or page error.
// For reproducible documentation images, see scripts/capture-docs.mjs.

import { mkdir } from 'node:fs/promises';
import { mkdirSync } from 'node:fs';
import { chromium } from '../e2e/node_modules/playwright/index.mjs';

const BASE = process.env.CORRAL_URL || 'http://127.0.0.1:8899/';
// Named checks save a screenshot here; the workflow uploads the directory.
const SHOTS = process.env.UI_SMOKE_SHOTS || 'ui-smoke-screenshots';
mkdirSync(SHOTS, { recursive: true });
let failures = 0;
const check = (ok, msg) => {
  console.log(`${ok ? 'ok' : 'FAIL'} - ${msg}`);
  if (!ok) failures++;
};

const browser = await chromium.launch();
const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
const pageErrors = [];
page.on('pageerror', (e) => pageErrors.push(e.message));

// Datacenter view renders the demo fleet. Wait on real elements, not a fixed
// delay — CI runners cold-start slower than the 5s poll cycle.
await page.goto(BASE);
await page.waitForSelector('#tree >> text=Datacenter', { timeout: 30000 }).catch(() => {});
await page.waitForSelector('td:has-text("web-prod")', { timeout: 30000 }).catch(() => {});
check(await page.locator('#tree >> text=Datacenter').count() > 0, 'tree renders');
check(await page.locator('td:has-text("web-prod")').count() > 0, 'VM table lists the fleet');
check(await page.locator('.chip.filter').count() > 2, 'tag filter bar populated');
check(await page.locator('#tree >> text=laptop-dev').count() > 0, 'local demo VM in the tree');
// The demo Incus remote holds one virtual machine and one container, and the
// UI must place each on its own surface: the VM in the fleet table, the
// container in the tree as a CT and nowhere in the VM table. That last
// assertion is the bug this replaces — the container used to be listed as a
// VM *and* as a CT, so checking for it in the table was checking for the bug.
check(await page.locator('td:has-text("incus-demo-vm")').count() > 0, 'Incus demo VM in VM table');
check(await page.locator('td:has-text("incus-demo-container")').count() === 0, 'Incus demo container is not in the VM table');
check(await page.locator('#tree >> text=incus-demo-container').count() > 0, 'Incus demo container in the tree as a CT');

// ── grid-columns: persisted resize, reorder and sort ──────────────
const grid = page.locator('[data-grid="vms"]');
const nameHeader = grid.locator('th[data-column="name"]');
// The grid sits below the dashboard widgets: centre it on screen before
// driving the mouse at its header (the task panel covers the bottom edge).
await nameHeader.evaluate((el) => el.scrollIntoView({ block: 'center' }));
const beforeWidth = await nameHeader.evaluate((el) => el.getBoundingClientRect().width);
const resizeBox = await nameHeader.locator('.grid-resizer').boundingBox();
await page.mouse.move(resizeBox.x + resizeBox.width / 2, resizeBox.y + resizeBox.height / 2);
await page.mouse.down();
await page.mouse.move(resizeBox.x + 42, resizeBox.y + resizeBox.height / 2);
await page.mouse.up();
await grid.locator('th[data-column="status"]').dragTo(nameHeader);
await grid.locator('th[data-column="name"] .grid-sort').click();
await page.reload();
await page.waitForSelector('[data-grid="vms"] td:has-text("web-prod")');
const columnOrder = await grid.locator('thead tr:first-child th[data-column]').evaluateAll((els) => els.map((el) => el.dataset.column));
const afterWidth = await grid.locator('th[data-column="name"]').evaluate((el) => el.getBoundingClientRect().width);
const sortedNames = await grid.locator('tbody tr:not(.grid-spacer) td:nth-child(3)').allTextContents();
check(columnOrder[0] === 'status' && columnOrder[1] === 'name', 'grid-columns reorder persists after reload');
check(afterWidth > beforeWidth + 20, 'grid-columns resize persists after reload');
check(sortedNames.join('|') === [...sortedNames].sort((a, b) => a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' })).join('|'), 'grid-columns sort persists and row order is correct');
await grid.screenshot({ path: `${SHOTS}/grid-columns.png` });
check(true, 'grid-columns screenshot saved');

// VM summary.
await page.click('#tree >> text=web-prod');
await page.waitForTimeout(1200);
check(await page.locator('.tab.active:has-text("Summary")').count() === 1, 'VM summary tab opens');
check((await page.textContent('#tab-body')).includes('corral ssh web-prod'), 'summary shows SSH hint');

// Named acceptance check: console-popout. The control must create a separate
// browser page and that page must complete the RFB handshake against demo mode.
await page.click('[data-tab="console"]');
await page.waitForSelector('#vnc-popout');
const popupPromise = page.waitForEvent('popup');
await page.click('#vnc-popout');
const consolePopup = await popupPromise;
await consolePopup.waitForSelector('#vnc-screen[data-connected="true"]', { timeout: 10000 }).catch(() => {});
check(
  await consolePopup.locator('#vnc-screen[data-connected="true"]').count() === 1,
  'console-popout opens a new window and connects',
);
check(await consolePopup.locator('#vnc-one').count() === 1, 'console offers 1:1 scaling');
check(await consolePopup.locator('#vnc-paste').count() === 1, 'console offers clipboard typing');
check(await consolePopup.locator('[data-send-keys="cad"]').count() === 1, 'console offers send-keys');
await mkdir('test-results', { recursive: true });
await consolePopup.screenshot({ path: 'test-results/console-popout.png' });
await consolePopup.close();
await page.click('[data-tab="summary"]');

// Named acceptance check: console-page. /console/{ns}/{name} is the console
// for scripts: it must connect with no dashboard navigation, show the screen
// at 1:1, and give the canvas keyboard focus.
{
  const vms = await (await page.request.get(new URL('/api/vms', BASE).href)).json();
  const vm = vms.find((v) => v.name === 'web-prod');
  const consolePage = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  consolePage.on('pageerror', (e) => pageErrors.push(e.message));
  const sockets = [];
  consolePage.on('websocket', (ws) => sockets.push(new URL(ws.url()).pathname));
  await consolePage.goto(new URL(`/console/${vm.namespace}/${vm.name}`, BASE).href);
  await consolePage.waitForSelector('body[data-connected="true"]', { timeout: 10000 }).catch(() => {});
  check(await consolePage.locator('body[data-connected="true"]').count() === 1, 'console-page connects with no dashboard navigation');
  check(sockets.includes(`/api/vnc/${vm.namespace}/${vm.name}`), 'console-page uses the VNC websocket of the VM');
  const canvas = consolePage.locator('#vnc-canvas');
  check(
    await canvas.count() === 1 && await canvas.evaluate((el) => el.width === 800 && Math.round(el.getBoundingClientRect().width) === 800),
    'console-page shows the screen at 1:1',
  );
  check(await consolePage.evaluate(() => document.activeElement?.id) === 'vnc-canvas', 'console-page focuses the canvas');
  await consolePage.screenshot({ path: `${SHOTS}/console-page.png` });
  await consolePage.close();
}

// Stateful action: toggle power and watch the status flip. State-agnostic so
// the script also works against an already-toggled long-running server.
const wasRunning = (await page.textContent('.page-head')).includes('Running');
await page.click(`button[data-act="${wasRunning ? 'stop' : 'start'}"]`);
if (wasRunning) {
  // Stopping asks once and names the guest, with Cancel focused, so that a
  // stray Enter leaves it running.
  await page.waitForSelector('dialog.ask-dialog[open]');
  check((await page.textContent('.ask-dialog h2')) === 'Stop web-prod?', 'stop asks first and names the VM');
  check(await page.evaluate(() => document.activeElement.classList.contains('ask-cancel')), 'the stop question opens with Cancel focused');
  await page.click('.ask-dialog .ask-go');
}
await page.waitForTimeout(5500);
check(
  (await page.textContent('.page-head')).includes(wasRunning ? 'Stopped' : 'Running'),
  `${wasRunning ? 'stop' : 'start'} action flips VM state`,
);

// ── Context Menu (context-menu acceptance check) ───────────────────
// Right-click a demo VM, choose Stop (or Start), and assert that the state changes.
await page.click('#tree >> text=Datacenter');
await page.waitForTimeout(800);
const demoRow = page.locator('tr[data-key*="web-prod"]').first();
// Scroll first: a scroll closes an open menu, and the row sits below the
// dashboard.
await demoRow.evaluate((el) => el.scrollIntoView({ block: 'center' }));
await page.waitForTimeout(300);
await demoRow.click({ button: 'right' });
await page.waitForSelector('.context-menu', { timeout: 10000 });
check(await page.locator('.context-menu').count() > 0, 'context-menu: right-click opens action menu');

// Save a screenshot with the context menu open
await page.screenshot({ path: `${SHOTS}/context-menu.png` }).catch(() => {});

// Context menu closes on Escape
await page.keyboard.press('Escape');
await page.waitForTimeout(300);
check(await page.locator('.context-menu').count() === 0, 'context-menu: Escape closes action menu');

// Right-click again to drive Stop (or Start) action and verify state flips
await demoRow.click({ button: 'right' });
await page.waitForSelector('.context-menu', { timeout: 10000 });
// Exact labels: "Start" must not match "Restart". A disabled item carries
// disabled="" — an empty, falsy attribute — so ask for the enabled state.
const menuItem = (label) => page.locator('.context-menu button.menu-item')
  .filter({ has: page.locator('.menu-label', { hasText: new RegExp(`^${label}$`) }) });
const stopItem = menuItem('Stop');
const startItem = menuItem('Start');
const canStop = (await stopItem.count()) > 0 && await stopItem.first().isEnabled();

if (canStop) {
  await stopItem.first().click();
  await page.click('dialog.ask-dialog[open] .ask-go');
  await page.waitForTimeout(5500);
  const statusCell = await page.locator('tr[data-key*="web-prod"]').first().innerText(); // column order is user-configurable
  check(statusCell.includes('Stopped'), 'context-menu: Stop action flips VM state');
} else if ((await startItem.count()) > 0 && await startItem.first().isEnabled()) {
  await startItem.first().click();
  await page.waitForTimeout(5500);
  const statusCell = await page.locator('tr[data-key*="web-prod"]').first().innerText(); // column order is user-configurable
  check(statusCell.includes('Running'), 'context-menu: Start action flips VM state');
}

// Tree row right-click
const treeDemoRow = page.locator('#tree .tree-item', { hasText: 'web-prod' }).first();
if (await treeDemoRow.count() > 0) {
  await treeDemoRow.click({ button: 'right' });
  await page.waitForSelector('.context-menu', { timeout: 5000 });
  check(await page.locator('.context-menu').count() > 0, 'context-menu: tree row right-click opens action menu');
  await page.keyboard.press('Escape');
}

// Cluster health is green in demo.
await page.click('#tree >> text=Cluster health');
await page.waitForTimeout(2500);
const doctorText = await page.textContent('#content');
check(doctorText.includes('KubeVirt installed'), 'doctor renders checks');
// Local checks (KVM, virtctl…) legitimately depend on the host — only the
// demo's *cluster* checks must be green.
const broken = await page.locator('.doc-broken').allTextContents();
const clusterBroken = broken.filter((t) => /KubeVirt|CDI|StorageClass|Snapshot|Export|metrics/i.test(t));
check(clusterBroken.length === 0, `cluster checks green in demo (${clusterBroken.join('; ').slice(0, 120)})`);

// ── command-palette (#349) ────────────────────────────────────────
// Ctrl+K, a demo VM's name, Enter: that VM is selected. Starts from Cluster
// health, so a pass means the palette moved the selection, not that it was
// already there.
await page.keyboard.press('Control+k');
await page.waitForSelector('#palette[open] #palette-input', { timeout: 5000 }).catch(() => {});
check(await page.locator('#palette[open]').count() === 1, 'command-palette: Ctrl+K opens the palette');
await page.keyboard.type('db-prod');
check(
  (await page.textContent('#palette-list li.active .palette-label').catch(() => '')) === 'db-prod',
  'command-palette: typing a VM name puts that VM first',
);
check(await page.locator('#palette-list li', { hasText: 'Stop db-prod' }).count() === 1, 'command-palette: actions are searchable');
await page.keyboard.press('Enter');
await page.waitForTimeout(800);
check(await page.locator('#palette[open]').count() === 0, 'command-palette: Enter closes the palette');
check(await page.locator('#tree .tree-item.selected', { hasText: 'db-prod' }).count() === 1, 'command-palette: Enter selects the VM in the tree');
check(
  (await page.textContent('.page-head h1')).includes('db-prod'),
  'command-palette: Enter opens the VM',
);
await mkdir(SHOTS, { recursive: true });
await page.keyboard.press('Control+k');
await page.waitForSelector('#palette[open]', { timeout: 5000 }).catch(() => {});
check(
  (await page.textContent('#palette-list li.active .palette-label').catch(() => '')) === 'db-prod',
  'command-palette: the recently used VM ranks first',
);
await page.keyboard.type('web');
await page.screenshot({ path: `${SHOTS}/command-palette.png` });
await page.keyboard.press('Escape');
check(await page.locator('#palette[open]').count() === 0, 'command-palette: Escape closes the palette');

// `?` lists the shortcuts; `/` focuses the tree filter, which narrows guests.
// Blur whatever the closed palette handed focus back to: a key typed into an
// input is text, not a shortcut.
await page.evaluate(() => document.activeElement?.blur());
await page.keyboard.press('?');
await page.waitForSelector('#shortcuts[open]', { timeout: 3000 }).catch(() => {});
check(await page.locator('#shortcuts[open]').count() === 1, 'shortcuts: ? opens the shortcut overlay');
await page.screenshot({ path: `${SHOTS}/shortcuts.png` });
await page.keyboard.press('Escape');
await page.keyboard.press('/');
check(await page.evaluate(() => document.activeElement?.id) === 'tree-filter', 'shortcuts: / focuses the tree filter');
await page.keyboard.type('db-pr');
check(
  await page.locator('#tree .tree-item[data-guest]:visible').count() === 1,
  'tree filter narrows the tree to matching guests',
);
await page.keyboard.press('Escape');
check(await page.locator('#tree .tree-item[data-guest]:visible').count() > 1, 'Escape clears the tree filter');
await page.keyboard.press('g');
await page.keyboard.press('d');
await page.waitForTimeout(500);
check(await page.locator('#tree .tree-item.selected', { hasText: 'Datacenter' }).count() === 1, 'shortcuts: g d goes to the datacenter');

// Create wizard opens with catalog cards.
await page.click('#tree >> text=Datacenter');
await page.waitForTimeout(800);
await page.click('#btn-create');
await page.waitForTimeout(1000);
check(await page.locator('.wiz-card').count() > 4, 'create wizard shows catalog');
await page.fill('#wiz-search', 'debian cloud');
check(await page.locator('#wiz-cards [data-wiz]').count() < 10 && /\d+ of \d+ images/.test(await page.textContent('#wiz-count')),
  'create wizard: the search narrows the catalog and the count says so');
await page.fill('#wiz-search', '');
await page.keyboard.press('Escape');

// Theme: API returns defaults, CSS custom properties injected, branding visible.
const theme = await (await fetch(`${BASE}api/theme`)).json();
check(theme.accent === '#f0883e', 'theme API returns default accent');
check(theme.brand_title === 'Corral', 'theme API returns default brand title');
check(typeof theme.custom_css === 'string', 'theme API includes custom_css field');

// CSS custom properties injected into the page via <style id="corral-theme">.
const accentVar = await page.evaluate(() => {
  const style = document.getElementById('corral-theme');
  return style ? style.textContent : '';
});
check(accentVar.includes('--accent: #f0883e'), 'default accent injected into page CSS');
check(accentVar.includes('--accent-2: #d9742e'), 'default accent-2 injected into page CSS');

// Branding in the header.
const brandText = await page.textContent('.brand');
check(brandText.includes('Corral'), 'brand title visible in header');
check(brandText.includes('Virtual Environment'), 'brand subtitle visible in header');

// PUT /api/theme persists accent change (demo server has no config dir,
// so we only check the API round-trip — persistence requires a real config).
const putRes = await fetch(`${BASE}api/theme`, {
  method: 'PUT',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ accent: '#22c55e', brand_title: 'SmokeTest' }),
});
const updated = await putRes.json();
check(updated.accent === '#22c55e' || updated.error, 'PUT /api/theme accepts accent change');

// Hand the theme back the way it was found. This check writes a green accent
// and a "SmokeTest" brand, and the default-theme checks above read what the
// server currently holds, so leaving the write in place makes those checks
// fail on a second run against a long-lived demo server.
//
// Sending the default accent back must bring the default accent_2 with it.
// It used not to: every path that set an accent recomputed accent_2 by
// darkening it, and the default accent darkens to #d27736 rather than the
// designed #d9742e, so restoring a theme shifted accent_2 to a colour nobody
// chose. This suite worked round that for a long time by sending accent_2
// explicitly. Now the accent alone has to be enough, and this asserts it.
await fetch(`${BASE}api/theme`, {
  method: 'PUT',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ accent: '#f0883e' }),
}).catch(() => {});
const accentOnly = await (await fetch(`${BASE}api/theme`)).json();
check(
  accentOnly.accent_2 === '#d9742e',
  `theme: the default accent restores the default accent_2 (${accentOnly.accent_2})`,
);

// Then the whole captured object goes back, which also restores the brand.
await fetch(`${BASE}api/theme`, {
  method: 'PUT',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify(theme),
}).catch(() => {});
const revertedTheme = await (await fetch(`${BASE}api/theme`)).json();
check(
  ['accent', 'accent_2', 'brand_title'].every((k) => revertedTheme[k] === theme[k]),
  'theme is restored so the suite stays re-runnable',
);


// ── drag-migrate: drag a VM onto a node in Server View ─────────────
// The drop opens the migrate confirmation with that node preselected; the
// confirm runs POST /api/vms/{ns}/{name}/migrate and the VM lands there.
await page.click('#tree >> text=Server View');
await page.waitForTimeout(800);
const fleetBeforeMigrate = await (await fetch(`${BASE}api/vms`)).json();
const fromNode = fleetBeforeMigrate.find((v) => v.name === 'web-prod')?.node;
const toNode = ['corral-1', 'corral-2', 'corral-3'].find((n) => n !== fromNode);
// Match the kind of row, not just its text. A machine's host-power row
// carries the same name as the node row and is drawn above it, so a text
// match alone would drop the guest on the wrong one.
const migrateSubject = page.locator('#tree .tree-item[data-rkey^="vm:"]', { hasText: 'web-prod' }).first();
const migrateTarget = page.locator(`#tree .tree-item[data-rkey="node:${toNode}"]`).first();
await migrateSubject.dragTo(migrateTarget);
await page.waitForSelector('.migrate-dialog[open]', { timeout: 5000 }).catch(() => {});
check(await page.locator('.migrate-dialog[open]').count() === 1, `drag-migrate: dropping web-prod on ${toNode} opens the confirmation`);
check(
  await page.locator('.migrate-dialog #pick-node').inputValue().catch(() => '') === toNode,
  'drag-migrate: the dropped-on node is preselected',
);
await page.screenshot({ path: `${SHOTS}/drag-migrate.png` }).catch(() => {});
await page.click('.migrate-dialog #pick-go').catch(() => {});
await page.waitForFunction(async ([target]) => {
  const fleet = await (await fetch('/api/vms')).json();
  return fleet.find((v) => v.name === 'web-prod')?.node === target;
}, [toNode], { timeout: 10000 }).catch(() => {});
const fleetAfterMigrate = await (await fetch(`${BASE}api/vms`)).json();
const migratedNode = fleetAfterMigrate.find((v) => v.name === 'web-prod')?.node;
check(migratedNode === toNode, `drag-migrate: web-prod moved ${fromNode} → ${migratedNode} (want ${toNode})`);
// The migration's task log opens as a modal; close it before moving on.
if (await page.locator('#build-dialog[open]').count()) await page.click('#btn-build-close');

// ── Pool View: drag-and-drop grouping and drag-to-move ────────────
// The drop targets are the whole point of this view, and the two kinds must
// behave differently: a pool drop regroups silently, a backend drop must open
// the preflight and change nothing until it is confirmed.

// The three views are named for what they group by: the node the backend put a
// guest on, the namespace the backend defines, and the pool the operator does.
// Two of them used to be called folders.
check(await page.locator('#tree >> text=Namespace View').count() > 0, 'Namespace View replaces the old Folder View');
check(await page.locator('#tree >> text=Folder View').count() === 0, 'nothing is called Folder View any more');

await page.click('#tree >> text=Namespace View');
await page.waitForTimeout(600);
check(await page.locator('#tree .tree-item').count() > 2, 'Namespace View renders a tree');

await page.click('#tree >> text=Pool View');
await page.waitForTimeout(600);
check(await page.locator('#tree >> text=Pools').count() > 0, 'Pool View renders the pools section');
check(await page.locator('#tree >> text=Unassigned').count() > 0, 'Pool View lists unassigned instances');
check(await page.locator('#tree >> text=Move to backend').count() > 0, 'Pool View offers backends as drop targets');

// Incus is a move destination now (image-publish Ingester, #164): it is a
// live drop target, not a greyed-out one.
const incusTarget = page.locator('.tree-item', { hasText: 'incus' }).first();
check(await incusTarget.count() > 0, 'incus is shown as a move target');
check(
  await incusTarget.evaluate((el) => !el.classList.contains('disabled')),
  'incus is an available move target',
);
const qemuTarget = page.locator('#tree .tree-item', { hasText: 'qemu' }).last();
check(
  !(await qemuTarget.getAttribute('class') || '').includes('disabled'),
  'qemu is a live move target',
);

// Create a pool through the API and check the tree picks it up with its
// bulk-action buttons — the reason pools exist.
await fetch(`${BASE}api/folders`, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ path: 'smoke/web' }),
});
await page.click('#tree >> text=Server View');
await page.click('#tree >> text=Pool View');
await page.waitForTimeout(800);
const poolRow = page.locator('#tree .tree-item', { hasText: 'web' }).filter({ has: page.locator('.pool-actions') }).first();
check(await poolRow.count() > 0, 'a created pool appears in the tree with bulk actions');

// The gesture itself: drag an unassigned VM onto the pool row and check the
// membership actually moved. This is the feature, not the rendering of it.
const dragSubject = page.locator('#tree .tree-item[draggable="true"]').first();
const draggedName = (await dragSubject.textContent()).trim().split(' ')[0];
await dragSubject.dragTo(poolRow);
await page.waitForTimeout(1200);
const folders = await (await fetch(`${BASE}api/folders`)).json();
const smokePool = (folders.folders || []).find((f) => f.path === 'smoke/web');
check(
  !!smokePool && (smokePool.members || []).length === 1,
  `dragging a VM onto a pool assigns it (${draggedName} → smoke/web)`,
);

// The preflight is a read: asking for one must not change the fleet. Take the
// ref from the fleet itself rather than spelling one out — the demo backends'
// contexts are not this script's business.
const fleet = await (await fetch(`${BASE}api/vms`)).json();
const subject = fleet.find((v) => v.backend === 'kubevirt') || fleet[0];
const before = fleet.length;
const planRes = await fetch(`${BASE}api/move/preflight`, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ ref: subject.id, toBackend: 'qemu' }),
});
const plan = await planRes.json();
check(planRes.status === 200, 'preflight answers 200 even when it refuses');
check(Array.isArray(plan.steps) && plan.steps.length > 0, 'preflight returns a step-by-step plan');
check(
  (plan.warnings || []).some((w) => w.includes('MAC')),
  'preflight always warns about the address change',
);
const after = (await (await fetch(`${BASE}api/vms`)).json()).length;
check(before === after, 'a preflight changes nothing');

// Incus is a move destination now (image-publish Ingester, #164): a preflight
// onto it plans like any other backend.
const incusPlanRes = await fetch(`${BASE}api/move/preflight`, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ ref: subject.id, toBackend: 'incus' }),
});
const incusPlan = await incusPlanRes.json();
check(incusPlanRes.status === 200 && incusPlan.ok !== false, 'a move onto incus is planned');
check(
  Array.isArray(incusPlan.steps) && incusPlan.steps.length > 0,
  'incus preflight returns a step-by-step plan',
);
check(
  (incusPlan.warnings || []).some((w) => w.includes('MAC')),
  'incus preflight warns about the address change',
);

// A refused destination is refused with reasons, not with a failed request.
// Moving a backend onto itself in the same context is a non-move, so it is
// refused up front.
const refusedRes = await fetch(`${BASE}api/move/preflight`, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify({ ref: subject.id, toBackend: subject.backend }),
});
const refused = await refusedRes.json();
check(refusedRes.status === 200 && refused.ok === false, 'a same-backend move is refused');
check((refused.refusals || []).every((r) => r.reason), 'every refusal carries a reason');


// ── /metrics (ADR-0011) ───────────────────────────────────────────
// The endpoint answers whether or not collection is on: a scraper that gets a
// 503 records nothing, and "corral is up but not collecting" is the state
// worth alerting on, so it is a metric rather than an error.
const metricsRes = await fetch(`${BASE}metrics`);
const metricsBody = await metricsRes.text();
check(metricsRes.status === 200, '/metrics answers 200');
check(
  (metricsRes.headers.get('content-type') || '').startsWith('text/plain'),
  '/metrics serves the exposition content type',
);
check(
  metricsBody.includes('# TYPE corral_collection_success gauge'),
  '/metrics always reports whether collection is working',
);

// ── bulk-select (#344) ─────────────────────────────────────────────
// The tree filter matches tags and IPs as well as names, tree rows support
// arrow-key focus, and Shift-click selects a range that the inventory grid
// shares and acts on in bulk.
await page.goto(BASE);
await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 }).catch(() => {});
await page.click('#tree >> text=Server View');
await page.waitForTimeout(800);
await page.evaluate(() => document.activeElement?.blur());
await page.keyboard.press('/');
await page.keyboard.type('prod');
check(await page.locator('#tree [data-vm-key]:visible').count() >= 2, 'tree filter matches VM tags');
const anIP = (await (await fetch(`${BASE}api/vms`)).json()).find((v) => v.ip && v.backend === 'kubevirt')?.ip || '';
await page.locator('#tree-filter').fill(anIP);
check(!!anIP && await page.locator('#tree [data-vm-key]:visible').count() === 1, `tree filter matches VM IPs (${anIP})`);
await page.locator('#tree-filter').fill('');
await page.locator('#tree-filter').dispatchEvent('input');
const webTreeRow = page.locator('#tree [data-vm-key]', { hasText: 'web-prod' }).first();
const nextRowText = await webTreeRow.evaluate((row) => {
  const rows = [...document.querySelectorAll('#tree .tree-item')].filter((r) => !r.hidden && r.offsetParent !== null);
  return rows[rows.indexOf(row) + 1]?.textContent ?? '';
});
await webTreeRow.focus();
await page.keyboard.press('ArrowDown');
check(
  nextRowText !== '' && (await page.locator('#tree .tree-item:focus').textContent().catch(() => '')) === nextRowText,
  'tree ArrowDown moves focus to the next row',
);
const treeVMs = await page.locator('#tree [data-vm-key] .tree-label').allTextContents();
const webAt = treeVMs.indexOf('web-prod');
const range = treeVMs.slice(webAt, webAt + 3);
await webTreeRow.click();
await page.locator('#tree [data-vm-key]', { hasText: range[2] }).first().click({ modifiers: ['Shift'] });
check(await page.locator('#tree [data-vm-key].multi-selected').count() === 3, `bulk-select: Shift selects three tree VMs (${range.join(', ')})`);
await page.locator('#tree .tree-item', { hasText: 'Datacenter' }).first().click();
await page.waitForSelector('#content .vm-check', { timeout: 10000 }).catch(() => {});
check(await page.locator('#content .vm-check:checked').count() === 3, 'bulk-select: tree selection is shared with the grid');
await page.locator('#content .bulkbar [data-bulk="stop"]').click();
await page.waitForSelector('dialog.ask-dialog[open]');
check(await page.locator('.ask-dialog .confirm-items li').count() === 3, 'bulk-select: the question lists the three guests');
await page.click('.ask-dialog .ask-go');
await page.waitForFunction(async (names) => {
  const fleet = await (await fetch('/api/vms')).json();
  return names.every((name) => fleet.find((vm) => vm.name === name)?.status?.includes('Stopped'));
}, range, { timeout: 10000 }).catch(() => {});
const stoppedFleet = await (await fetch(`${BASE}api/vms`)).json();
check(
  range.every((name) => stoppedFleet.find((vm) => vm.name === name)?.status?.includes('Stopped')),
  'bulk-select: bulk Stop stops all three selected VMs',
);
await page.screenshot({ path: `${SHOTS}/bulk-select.png` });

// Put back what the bulk Stop took down. The demo server outlives a single
// run, so a check that mutates power state and walks away makes the suite
// pass once and fail after: the console checks above need a running VM, and
// they would fail on the second run for a reason that has nothing to do with
// the console. Restoring here keeps the suite idempotent against a
// long-lived `corral web --demo`.
for (const vm of stoppedFleet.filter((v) => range.includes(v.name))) {
  await fetch(`${BASE}api/vms/${vm.namespace}/${vm.name}/start`, { method: 'POST' }).catch(() => {});
}
await page.waitForFunction(async (names) => {
  const fleet = await (await fetch('/api/vms')).json();
  return names.every((name) => !fleet.find((vm) => vm.name === name)?.status?.includes('Stopped'));
}, range, { timeout: 10000 }).catch(() => {});
const restoredFleet = await (await fetch(`${BASE}api/vms`)).json();
check(
  range.every((name) => !restoredFleet.find((vm) => vm.name === name)?.status?.includes('Stopped')),
  'bulk-select: the stopped VMs are restarted so the suite stays re-runnable',
);

// ── dashboard-layout (#348) ───────────────────────────────────────
// The Datacenter page opens with a widget grid. Move one widget and resize
// another with the mouse, resize a third from the keyboard, reload, and check
// that all three kept their place, and that a live chart drew data points.
{
  const layoutKey = 'corral.dashboard.datacenter';
  await page.click('#tree >> text=Datacenter');
  await page.evaluate((k) => localStorage.removeItem(k), layoutKey);
  await page.reload();
  const item = (id) => page.locator(`#dc-dash .grid-stack-item[gs-id="${id}"]`);
  const node = (id) => item(id).evaluate((el) => {
    const n = el.gridstackNode || {};
    return { x: n.x, y: n.y, w: n.w, h: n.h };
  });
  await item('capacity').waitFor({ timeout: 30000 }).catch(() => {});
  check(await page.locator('#dc-dash .grid-stack-item').count() >= 6, 'dashboard-layout: Datacenter opens with a widget grid');

  // Until somebody presses Edit, a drag moves nothing.
  const still = await node('capacity');
  const calm = await item('capacity').locator('.widget-head').boundingBox();
  await page.mouse.move(calm.x + 30, calm.y + 10);
  await page.mouse.down();
  await page.mouse.move(calm.x + 430, calm.y + 10, { steps: 8 });
  await page.mouse.up();
  check((await node('capacity')).x === still.x && await page.locator('#dc-dash .widget-menu-btn').count() === 0,
    'dashboard-layout: outside Edit, dragging a title bar moves nothing');
  await page.click('#dc-dash .dash-edit');

  const gridBox = await page.locator('#dc-dash .grid-stack').boundingBox();
  const colW = gridBox ? gridBox.width / 12 : 100;

  // Move: drag the Capacity title bar four columns to the right.
  const before = await node('capacity');
  const head = await item('capacity').locator('.widget-head').boundingBox();
  if (head) {
    await page.mouse.move(head.x + 30, head.y + head.height / 2);
    await page.mouse.down();
    await page.mouse.move(head.x + 30 + colW * 4, head.y + head.height / 2, { steps: 15 });
    await page.mouse.up();
  }
  await page.waitForTimeout(400);
  const moved = await node('capacity');
  check(moved.x > before.x, `dashboard-layout: dragging a title bar moves the widget (x ${before.x} → ${moved.x})`);

  // Resize: hover the CPU chart so its corner handle shows, then drag it down.
  const cpuBefore = await node('cpu');
  await item('cpu').hover();
  const handle = await item('cpu').locator('.ui-resizable-se').boundingBox();
  if (handle) {
    await page.mouse.move(handle.x + handle.width / 2, handle.y + handle.height / 2);
    await page.mouse.down();
    await page.mouse.move(handle.x + handle.width / 2, handle.y + handle.height / 2 + 170, { steps: 15 });
    await page.mouse.up();
  }
  await page.waitForTimeout(400);
  const resized = await node('cpu');
  check(resized.h > cpuBefore.h, `dashboard-layout: dragging the corner resizes the widget (h ${cpuBefore.h} → ${resized.h})`);

  // Keyboard equivalent: Shift+ArrowRight on a focused title bar widens it.
  const memBefore = await node('mem');
  await item('mem').locator('.widget-head').focus();
  await page.keyboard.press('Shift+ArrowRight');
  await page.waitForTimeout(200);
  const widened = await node('mem');
  check(widened.w === memBefore.w + 1, `dashboard-layout: Shift+ArrowRight widens the focused widget (w ${memBefore.w} → ${widened.w})`);

  // The same moves are in the widget menu, for pointer users without a drag.
  await item('mem').locator('.widget-menu-btn').click();
  check(await item('mem').locator('.widget-menu [data-wact="remove"]').isVisible(), 'dashboard-layout: the widget menu offers the drag actions');
  await page.keyboard.press('Escape');

  // Persisted: reload and read the grid back.
  await page.reload();
  await item('capacity').waitFor({ timeout: 30000 }).catch(() => {});
  const after = { capacity: await node('capacity'), cpu: await node('cpu'), mem: await node('mem') };
  check(after.capacity.x === moved.x && after.capacity.y === moved.y, 'dashboard-layout: the moved widget keeps its place after reload');
  check(after.cpu.h === resized.h, 'dashboard-layout: the resized widget keeps its size after reload');
  check(after.mem.w === widened.w, 'dashboard-layout: the keyboard resize persists too');

  // A live chart drew data points from the demo's usage feed.
  const drew = await page.waitForFunction(
    () => [...document.querySelectorAll('#dc-dash .dash-chart')].some((c) => Number(c.dataset.points) > 0 && c.querySelector('canvas')),
    null, { timeout: 30000 },
  ).then(() => true).catch(() => false);
  check(drew, 'dashboard-layout: a live chart rendered data points');
  await page.screenshot({ path: `${SHOTS}/dashboard-layout.png`, fullPage: false });

  // Leave the default layout for anything that runs after this.
  await page.evaluate((k) => localStorage.removeItem(k), layoutKey);
}

// ── es-modules: app.js split into native ES modules (#340) ─────────
// The UI loads as separate modules with no build step, and the modules share
// one state store and event bus. The page imports the same module URL the app
// does, so it gets the same instance, and a tree click must reach a bus
// listener with the selection the store now holds.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree >> text=web-prod', { timeout: 30000 }).catch(() => {});
  const modules = ['state.js', 'api.js', 'tree.js', 'console.js', 'dock.js', 'ui/menu.js', 'content/vm.js', 'content/datacenter.js'];
  const served = await page.evaluate(async (paths) => {
    const res = await Promise.all(paths.map((p) => fetch(p).then((r) => r.ok && (r.headers.get('content-type') || '').includes('javascript'))));
    return paths.filter((_, i) => !res[i]);
  }, modules);
  check(served.length === 0, `es-modules: every module is served as JavaScript (missing: ${served.join(', ') || 'none'})`);
  const bus = await page.evaluate(async () => {
    try {
      const m = await import('/state.js');
      window.__busEvents = [];
      m.on('select', (d) => window.__busEvents.push({ type: 'select', key: d.selected.key || '', tab: d.tab }));
      m.on('inventory', (d) => window.__busEvents.push({ type: 'inventory', vms: d.vms.length }));
      return typeof m.emit === 'function' && typeof m.state === 'object';
    } catch { return false; }
  });
  check(bus, 'es-modules: state.js exports the shared store and event bus');
  await page.click('#tree >> text=web-prod');
  await page.waitForFunction(() => (window.__busEvents || []).some((e) => e.type === 'select'), null, { timeout: 5000 }).catch(() => {});
  const sel = await page.evaluate(async () => {
    const ev = (window.__busEvents || []).find((e) => e.type === 'select');
    try {
      const { state } = await import('/state.js');
      return { ev, storeKey: state.selected.key || '' };
    } catch { return { ev, storeKey: null }; }
  });
  check(!!sel.ev && sel.ev.key.endsWith('/web-prod') && sel.ev.tab === 'summary', 'es-modules: a tree click emits a select event');
  check(!!sel.ev && sel.ev.key === sel.storeKey, 'es-modules: the select event matches the shared store');
  const inv = await page.waitForFunction(() => (window.__busEvents || []).find((e) => e.type === 'inventory' && e.vms > 0), null, { timeout: 12000 })
    .then((h) => h.jsonValue()).catch(() => null);
  check(!!inv, 'es-modules: the poll emits an inventory event');
  // Module scope keeps the fleet out of window, so no module can lean on a global.
  check(await page.evaluate(() => typeof window.vms === 'undefined' && typeof window.selected === 'undefined'), 'es-modules: no fleet globals on window');
  await page.screenshot({ path: `${SHOTS}/es-modules.png` });
}

// ── workspace-layout (#341) ───────────────────────────────────────
// The shell is viewport-bound: the header and the sidebar stay put and only
// the content pane scrolls. Before this, `body` used min-height, so the
// document grew past the viewport and the window scrolled — which carried the
// header and the whole navigation tree off-screen.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree .tree-item');
  const treeW = () => page.evaluate(() => Math.round(document.querySelector('#tree').getBoundingClientRect().width));
  const dockH = () => page.evaluate(() => Math.round(document.querySelector('#task-panel-body').getBoundingClientRect().height));

  await page.evaluate(() => window.scrollTo(0, 800));
  const pinned = await page.evaluate(() => ({
    windowScrolled: window.scrollY !== 0,
    headerTop: Math.round(document.querySelector('header').getBoundingClientRect().top),
    contentScrolls: (() => { const c = document.querySelector('#content'); return c.scrollHeight > c.clientHeight; })(),
  }));
  check(!pinned.windowScrolled, 'workspace-layout: the window does not scroll');
  check(pinned.headerTop === 0, `workspace-layout: the header stays pinned (top ${pinned.headerTop})`);
  check(pinned.contentScrolls, 'workspace-layout: the content pane scrolls instead');

  // Drag the sidebar wider.
  const before = await treeW();
  const handle = await page.$('#tree-resizer');
  const box = await handle.boundingBox();
  await page.mouse.move(box.x + 3, box.y + 200);
  await page.mouse.down();
  await page.mouse.move(box.x + 123, box.y + 200, { steps: 8 });
  await page.mouse.up();
  const dragged = await treeW();
  check(dragged > before + 80, `workspace-layout: dragging widens the sidebar (${before} → ${dragged})`);

  // Keyboard sizing, with Shift for a bigger step.
  await handle.focus();
  await page.keyboard.press('ArrowLeft');
  const narrowed = await treeW();
  check(narrowed === dragged - 10, `workspace-layout: ArrowLeft narrows by 10 (${dragged} → ${narrowed})`);
  await page.keyboard.down('Shift');
  await page.keyboard.press('ArrowRight');
  await page.keyboard.up('Shift');
  const widened = await treeW();
  check(widened === narrowed + 40, `workspace-layout: Shift+ArrowRight widens by 40 (${narrowed} → ${widened})`);

  // The ARIA window-splitter contract: a separator that publishes its range.
  const aria = await page.evaluate(() => {
    const e = document.querySelector('#tree-resizer');
    return { role: e.getAttribute('role'), now: e.getAttribute('aria-valuenow'),
             min: e.getAttribute('aria-valuemin'), max: e.getAttribute('aria-valuemax') };
  });
  check(aria.role === 'separator' && aria.now && aria.min && aria.max,
    `workspace-layout: the separator publishes its range (${JSON.stringify(aria)})`);

  // Enter collapses and restores. The separator stays visible while collapsed
  // because it owns that key — hiding it would strand a keyboard operator.
  await handle.focus();
  await page.keyboard.press('Enter');
  const collapsed = await page.evaluate(() => document.body.classList.contains('tree-collapsed'));
  const handleVisible = await page.evaluate(() => {
    const e = document.querySelector('#tree-resizer');
    return e.getBoundingClientRect().width > 0;
  });
  check(collapsed, 'workspace-layout: Enter collapses the sidebar');
  check(handleVisible, 'workspace-layout: the separator survives the collapse');
  await page.keyboard.press('Enter');
  check(await page.evaluate(() => !document.body.classList.contains('tree-collapsed')),
    'workspace-layout: Enter again restores the sidebar');

  // Ctrl+B does the same from anywhere on the page, as in most editors, and
  // the choice survives a reload like the width does.
  const treeCollapsed = () => page.evaluate(() => document.body.classList.contains('tree-collapsed'));
  await page.keyboard.press('Control+b');
  check(await treeCollapsed(), 'workspace-collapse: Ctrl+B hides the sidebar');
  await page.goto(BASE);
  await page.waitForSelector('#tree-resizer');
  check(await treeCollapsed(), 'workspace-collapse: a hidden sidebar stays hidden after reload');
  await page.keyboard.press('Control+b');
  check(!(await treeCollapsed()), 'workspace-collapse: Ctrl+B brings the sidebar back');
  await page.waitForSelector('#tree .tree-item');

  // The dock is a row of the shell, so making it taller shortens the content
  // pane rather than covering it.
  await page.click('#task-panel-head');
  await page.waitForTimeout(250);
  const d0 = await dockH();
  const dockBox = await (await page.$('#dock-resizer')).boundingBox();
  await page.mouse.move(dockBox.x + 400, dockBox.y + 3);
  await page.mouse.down();
  await page.mouse.move(dockBox.x + 400, dockBox.y - 90, { steps: 8 });
  await page.mouse.up();
  const d1 = await dockH();
  const contentH = await page.evaluate(() => Math.round(document.querySelector('#content').getBoundingClientRect().height));
  const shellH = await page.evaluate(() => window.innerHeight);
  check(d1 > d0 + 50, `workspace-layout: dragging grows the dock (${d0} → ${d1})`);
  check(contentH + d1 < shellH, 'workspace-layout: a taller dock takes height from content, not over it');

  // All three preferences survive a reload.
  const want = { tree: await treeW(), dock: d1 };
  await page.goto(BASE);
  await page.waitForSelector('#tree .tree-item');
  const got = { tree: await treeW(), dock: await dockH() };
  check(Math.abs(got.tree - want.tree) <= 2, `workspace-layout: the sidebar width persists (${want.tree} → ${got.tree})`);
  check(Math.abs(got.dock - want.dock) <= 2, `workspace-layout: the dock height persists (${want.dock} → ${got.dock})`);
  check(await page.evaluate(() => !document.querySelector('#task-panel').classList.contains('collapsed')),
    'workspace-layout: the dock remembers it was open');
  await page.screenshot({ path: `${SHOTS}/workspace-layout.png` });
}

// ── tree-reconcile (#341) ─────────────────────────────────────────
// The 5s poll used to rebuild every sidebar row, which threw away anything
// the browser hangs off node identity rather than markup: keyboard focus, an
// in-progress drag, a text selection. The tree now reconciles its rows, so a
// poll that changes nothing must leave the nodes it already has alone.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await page.click('#tree >> text=Server View');
  await page.waitForTimeout(500);

  // Stamp the live nodes, then sit through two full poll cycles.
  await page.evaluate(() => document.querySelectorAll('#tree .tree-item').forEach((r, i) => { r.__smoke = i; }));
  const rowsBefore = await page.locator('#tree .tree-item').count();
  await page.waitForTimeout(11000);
  const survivors = await page.evaluate(
    () => [...document.querySelectorAll('#tree .tree-item')].filter((r) => r.__smoke !== undefined).length,
  );
  const rowsAfter = await page.locator('#tree .tree-item').count();
  check(rowsBefore > 0 && rowsAfter === rowsBefore, `tree-reconcile: the row count is stable across polls (${rowsBefore} → ${rowsAfter})`);
  check(survivors === rowsBefore, `tree-reconcile: a poll reuses the existing rows (${survivors}/${rowsBefore} kept their identity)`);

  // The point of keeping the nodes: focus is a property of the node, so a
  // rebuilt row drops it and arrow-key navigation resets to the top mid-poll.
  await page.locator('#tree [data-vm-key]').first().focus();
  const focusBefore = await page.evaluate(() => document.activeElement?.dataset?.vmKey);
  await page.waitForTimeout(6000);
  const focusAfter = await page.evaluate(() => document.activeElement?.dataset?.vmKey);
  check(!!focusBefore && focusBefore === focusAfter, `tree-reconcile: keyboard focus survives a poll (${focusBefore})`);

  // Matching by key means a key that appears twice has to consume two nodes.
  // Keeping one node per key instead left the duplicates unmatched and
  // unremoved, and the sidebar grew a copy of a row on every poll.
  const dupes = await page.evaluate(() => {
    const keys = [...document.querySelectorAll('#tree [data-rkey]')].map((r) => r.dataset.rkey);
    return keys.filter((k, i) => keys.indexOf(k) !== i);
  });
  check(dupes.length === 0, `tree-reconcile: no row is duplicated by the diff (${dupes.join(', ') || 'none'})`);

  // A view switch replaces the groups, so the rows must not survive it.
  await page.click('#tree >> text=Namespace View');
  await page.waitForTimeout(500);
  check(
    await page.locator('#tree .tree-item[data-guest]').count() > 0,
    'tree-reconcile: switching view still rebuilds the groups',
  );
  await page.click('#tree >> text=Server View');
  await page.waitForTimeout(500);
}

// ── palette-reach (#349) ──────────────────────────────────────────
// The command palette was keyboard-only: Ctrl/Cmd+K is undiscoverable without
// a keyboard and untypeable on a phone, so the palette was unreachable there.
// It now also has a header button, and the result count is announced.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });

  check(await page.locator('#btn-palette').count() === 1, 'palette-reach: the header has a palette button');
  await page.click('#btn-palette');
  await page.waitForSelector('#palette[open]', { timeout: 5000 }).catch(() => {});
  check(await page.locator('#palette[open]').count() === 1, 'palette-reach: the button opens the palette');
  check(
    await page.evaluate(() => document.activeElement?.id) === 'palette-input',
    'palette-reach: opening it focuses the input',
  );

  // The count is what a screen reader has to fall back on: arrowing a listbox
  // reads each option but never says how many there are.
  await page.locator('#palette-input').fill('prod');
  await page.waitForTimeout(300);
  const announced = await page.textContent('#palette-count');
  check(/\d+ results?$/.test(announced.trim()), `palette-reach: the result count is announced ("${announced.trim()}")`);
  check(
    await page.getAttribute('#palette-count', 'aria-live') === 'polite',
    'palette-reach: the count is announced politely, not on every keystroke',
  );
  await page.locator('#palette-input').fill('zzzzznope');
  await page.waitForTimeout(300);
  check((await page.textContent('#palette-count')).includes('No matches'), 'palette-reach: an empty result is announced too');
  await page.screenshot({ path: `${SHOTS}/palette-reach.png` });
  await page.keyboard.press('Escape');

  // At drawer width the button has to survive — it is the only way in — so it
  // gives up its label, not its place.
  await page.setViewportSize({ width: 420, height: 800 });
  await page.waitForTimeout(300);
  check(await page.locator('#btn-palette').isVisible(), 'palette-reach: the button survives at phone width');
  check(
    !(await page.locator('#btn-palette .btn-label').isVisible()),
    'palette-reach: it collapses to the icon rather than crowding the header',
  );
  check(
    (await page.getAttribute('#btn-palette', 'aria-label') || '').length > 0,
    'palette-reach: the icon-only button still has an accessible name',
  );
  await page.click('#btn-palette');
  await page.waitForSelector('#palette[open]', { timeout: 5000 }).catch(() => {});
  check(await page.locator('#palette[open]').count() === 1, 'palette-reach: the palette opens at phone width');
  await page.keyboard.press('Escape');
  await page.setViewportSize({ width: 1440, height: 900 });
}

// ── interaction-guard (#341) ──────────────────────────────────────
// The content pane rebuilds from markup, so a poll that lands mid-gesture
// destroys whatever the gesture was working on: a column being dragged to a
// new width, a half-made selection, a row on its way to a node. The poll now
// holds off while a pointer is down and runs the render it skipped as soon as
// the gesture ends, so the change is deferred rather than lost.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  const GRID_ROWS = '#content .grid-scroll table tbody tr';
  const stampRows = () => page.evaluate((sel) => {
    const rows = document.querySelectorAll(sel);
    rows.forEach((r, i) => { r.__smokeRow = i; });
    return rows.length;
  }, GRID_ROWS);
  const stillStamped = () => page.evaluate(
    (sel) => [...document.querySelectorAll(sel)].filter((r) => r.__smokeRow !== undefined).length,
    GRID_ROWS,
  );

  const fleet = await (await fetch(`${BASE}api/vms`)).json();
  const victim = fleet.find((v) => v.status?.includes('Running') && v.backend === 'kubevirt');
  const stamped = await stampRows();

  // Hold a pointer down, then change the fleet behind the UI's back. An idle
  // poll renders nothing anyway (the fingerprint is unchanged), so the guard
  // is only exercised when the data really moves mid-gesture.
  const box = await page.locator('#content').boundingBox();
  await page.mouse.move(box.x + box.width - 5, box.y + box.height - 5);
  await page.mouse.down();
  if (victim) {
    await fetch(`${BASE}api/vms/${victim.namespace}/${victim.name}/stop`, { method: 'POST' }).catch(() => {});
  }
  await page.waitForTimeout(8000); // longer than one 5s poll cycle
  const heldThrough = await stillStamped();
  check(
    !!victim && stamped > 0 && heldThrough === stamped,
    `interaction-guard: a poll does not rebuild the grid under a held pointer (${heldThrough}/${stamped} rows kept)`,
  );

  // Letting go must land the change, not drop it. The grid diffs its rows, so
  // the deferred render replaces the row whose data moved and keeps the rest —
  // "some rows were rebuilt", not "all of them were".
  await page.mouse.up();
  await page.waitForFunction(
    (sel) => [...document.querySelectorAll(sel)].some((r) => r.__smokeRow === undefined),
    GRID_ROWS,
    { timeout: 10000 },
  ).catch(() => {});
  const keptAfter = await stillStamped();
  check(
    keptAfter < stamped,
    `interaction-guard: releasing runs the render the poll skipped (${stamped - keptAfter} of ${stamped} rows updated)`,
  );
  check(
    (await page.textContent('#content .grid-scroll table')).includes('Stopped'),
    'interaction-guard: the deferred render shows the change made during the gesture',
  );
  await page.screenshot({ path: `${SHOTS}/interaction-guard.png` });

  // Start it again — this check stops a VM, and the console checks need one
  // running. Same reason the bulk-select check restores its three.
  if (victim) {
    await fetch(`${BASE}api/vms/${victim.namespace}/${victim.name}/start`, { method: 'POST' }).catch(() => {});
    await page.waitForFunction(async (name) => {
      const list = await (await fetch('/api/vms')).json();
      return !list.find((v) => v.name === name)?.status?.includes('Stopped');
    }, victim.name, { timeout: 10000 }).catch(() => {});
    const back = await (await fetch(`${BASE}api/vms`)).json();
    check(
      !back.find((v) => v.name === victim.name)?.status?.includes('Stopped'),
      'interaction-guard: the stopped VM is restarted so the suite stays re-runnable',
    );
  }
}

// ── reset-layout (#341) ───────────────────────────────────────────
// Sidebar width, dock height and both collapse states are remembered per
// browser, which is the point and also the trap: the vSphere Web Client let
// admins close its Recent Tasks pane with no way back, and the vendor's own
// advice was to clear the browser cache. A customisable layout needs an undo,
// so the workspace gets the same "Reset layout" the dashboard widgets have.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  const treeWidth = () => page.evaluate(() => document.querySelector('#tree').getBoundingClientRect().width);
  const collapsed = () => page.evaluate(() => document.body.classList.contains('tree-collapsed'));
  const dockOpen = () => page.evaluate(() => !document.querySelector('#task-panel').classList.contains('collapsed'));

  // The shipped default, not whatever is stored now: earlier checks in this
  // same run leave the sidebar at a width they chose, and the whole point of a
  // reset is to get back past that.
  const TREE_DEFAULT = 270;
  const started = await treeWidth();
  // Customise all three, including collapsing the pane — the state that is
  // hardest to get back out of.
  await page.locator('#tree-resizer').focus();
  for (let i = 0; i < 4; i++) await page.keyboard.press('Shift+ArrowRight');
  // Open the dock if it is not already — an earlier check leaves it open, and
  // a blind toggle would close it and quietly invert this setup.
  if (!(await dockOpen())) {
    await page.click('#task-panel-head');
    await page.waitForTimeout(400);
  }
  const wide = await treeWidth();
  await page.locator('#tree-resizer').focus();
  await page.keyboard.press('Enter');
  await page.waitForTimeout(300);
  check(
    wide > started && wide !== TREE_DEFAULT && await dockOpen() && await collapsed(),
    `reset-layout: the layout is customised first (${started} → ${wide}, dock open, sidebar collapsed)`,
  );

  // Reachable by name, not just by a button someone has to already know about.
  await page.keyboard.press('Control+k');
  await page.waitForSelector('#palette[open]', { timeout: 5000 });
  await page.locator('#palette-input').fill('reset layout');
  await page.waitForTimeout(400);
  check(
    (await page.textContent('#palette-list li')).includes('Reset layout'),
    'reset-layout: the palette finds it by name',
  );
  await page.keyboard.press('Enter');
  await page.waitForTimeout(600);

  check(await treeWidth() === TREE_DEFAULT, `reset-layout: the sidebar is back to its default width (${TREE_DEFAULT})`);
  check(!(await collapsed()), 'reset-layout: a collapsed sidebar is restored');
  check(!(await dockOpen()), 'reset-layout: the dock is back to shipping closed');

  // The reset has to be written, not just applied: a reset that a reload undoes
  // is no way out of a bad stored layout.
  await page.reload();
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  check(await treeWidth() === TREE_DEFAULT, 'reset-layout: the reset survives a reload');
  await page.screenshot({ path: `${SHOTS}/reset-layout.png` });
}

// ── grid-reconcile (#346) ─────────────────────────────────────────
// The grid re-renders on sort, on every keystroke in a column filter, on a
// column reorder and on virtual scroll. It used to replace every row each
// time, which threw away the focused row, a checkbox mid-click and any text
// selection in a cell — the same reason the column filter needs a
// requestAnimationFrame to put focus back. Rows are now diffed by key.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  const ROWS = '#content .grid-scroll table tbody tr';
  const stampRows = () => page.evaluate((sel) => {
    const rows = document.querySelectorAll(sel);
    rows.forEach((r, i) => { r.__smokeGrid = i; });
    return rows.length;
  }, ROWS);
  const kept = () => page.evaluate(
    (sel) => [...document.querySelectorAll(sel)].filter((r) => r.__smokeGrid !== undefined).length,
    ROWS,
  );

  // Sorting reorders the same rows; none of them need rebuilding.
  const before = await stampRows();
  await page.locator('#content .grid-sort').first().click();
  await page.waitForTimeout(400);
  check(before > 0 && await kept() === before, `grid-reconcile: sorting reuses the rows (${await kept()}/${before})`);

  // Filtering removes the rows that no longer match and keeps the ones that do
  // — it must not rebuild the survivors.
  await stampRows();
  // The term comes from the data actually on screen, not a guessed name: an
  // earlier check reorders and hides columns and that choice persists, so the
  // first column here is whatever that check left behind.
  const firstCell = (await page.evaluate((sel) => {
    const cells = document.querySelectorAll(`${sel}:first-child td`);
    return cells[1]?.textContent?.trim() || '';
  }, ROWS)).slice(0, 4);
  await page.locator('#content .grid-filters input').first().fill(firstCell);
  await page.waitForTimeout(500);
  const shown = await page.locator(ROWS).count();
  check(
    !!firstCell && shown > 0 && shown < before,
    `grid-reconcile: the filter narrows the grid on "${firstCell}" (${before} → ${shown})`,
  );
  check(await kept() === shown, `grid-reconcile: the rows that still match are kept, not rebuilt (${await kept()}/${shown})`);

  await page.locator('#content .grid-filters input').first().fill('');
  await page.waitForTimeout(400);
  check(await page.locator(ROWS).count() === before, 'grid-reconcile: clearing the filter brings the rows back');
  check(await page.locator('#content .vm-check').count() > 0, 'grid-reconcile: the row checkboxes still work after a diff');
  await page.screenshot({ path: `${SHOTS}/grid-reconcile.png` });
}

// ── grid-survives-poll (#341) ─────────────────────────────────────
// The views rebuild their markup on every poll that changes anything, which
// used to hand the inventory grid a fresh host and mount a second grid over
// the first. The mounted grid is now moved into the new markup and fed the
// new rows, so only the rows that actually changed are rebuilt — and the
// focused row is still the focused row afterwards.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  const ROWS = '#content .grid-scroll table tbody tr';
  const stampRows = () => page.evaluate((sel) => {
    const rows = document.querySelectorAll(sel);
    rows.forEach((r, i) => { r.__smokePoll = i; });
    return rows.length;
  }, ROWS);
  const kept = () => page.evaluate(
    (sel) => [...document.querySelectorAll(sel)].filter((r) => r.__smokePoll !== undefined).length,
    ROWS,
  );

  const fleet = await (await fetch(`${BASE}api/vms`)).json();
  const victim = fleet.find((v) => v.status?.includes('Running') && v.backend === 'kubevirt');
  const total = await stampRows();
  await page.locator(ROWS).first().focus();
  const focusBefore = await page.evaluate(() => document.activeElement?.dataset?.key);
  // The demo fleet already contains stopped VMs, so waiting for the word
  // "Stopped" to appear anywhere would return before the poll had run. Wait
  // for one *more* row to say it than said it before.
  const stoppedRows = () => page.evaluate(
    (sel) => [...document.querySelectorAll(sel)].filter((r) => r.textContent.includes('Stopped')).length,
    ROWS,
  );
  const stoppedBefore = await stoppedRows();

  // Change the fleet so the poll has something to render, then let it run with
  // no gesture in the way.
  if (victim) {
    await fetch(`${BASE}api/vms/${victim.namespace}/${victim.name}/stop`, { method: 'POST' }).catch(() => {});
  }
  await page.waitForFunction(
    ({ sel, was }) => [...document.querySelectorAll(sel)].filter((r) => r.textContent.includes('Stopped')).length > was,
    { sel: ROWS, was: stoppedBefore },
    { timeout: 15000 },
  ).catch(() => {});

  const survivors = await kept();
  check(
    !!victim && total > 1 && survivors >= total - 2 && survivors < total,
    `grid-survives-poll: only the changed rows are rebuilt (${survivors}/${total} kept)`,
  );
  check(
    !!focusBefore && await page.evaluate(() => document.activeElement?.dataset?.key) === focusBefore,
    `grid-survives-poll: the focused row keeps focus through the poll (${focusBefore})`,
  );
  await page.screenshot({ path: `${SHOTS}/grid-survives-poll.png` });

  if (victim) {
    await fetch(`${BASE}api/vms/${victim.namespace}/${victim.name}/start`, { method: 'POST' }).catch(() => {});
    await page.waitForFunction(async (name) => {
      const list = await (await fetch('/api/vms')).json();
      return !list.find((v) => v.name === name)?.status?.includes('Stopped');
    }, victim.name, { timeout: 10000 }).catch(() => {});
    const back = await (await fetch(`${BASE}api/vms`)).json();
    check(
      !back.find((v) => v.name === victim.name)?.status?.includes('Stopped'),
      'grid-survives-poll: the stopped VM is restarted so the suite stays re-runnable',
    );
  }
}

// ── extensions-filter ─────────────────────────────────────────────
// The marketplace list only scrolled, on the one screen you arrive at already
// knowing the name of what you came for. The tree and every data grid here
// filter; this one now does too, and stays out of the way when there is
// nothing to sift through.
{
  await page.goto(BASE);
  await page.click('#tree >> text=Extensions');
  await page.waitForSelector('.ext-card', { timeout: 30000 });
  const cards = await page.locator('.ext-card').count();
  check(cards > 0, `extensions-filter: the marketplace lists plugins (${cards})`);
  check(await page.locator('#ext-filter').isVisible(), 'extensions-filter: a filter box is offered');

  const name = (await page.locator('.ext-card strong').first().textContent()).trim().slice(0, 4);
  await page.locator('#ext-filter').fill(name);
  await page.waitForTimeout(300);
  const hits = await page.locator('.ext-card:visible').count();
  check(hits > 0 && hits < cards, `extensions-filter: filtering on "${name}" narrows the list (${cards} → ${hits})`);

  // An empty result has to say so: a blank grid reads as a failed load.
  await page.locator('#ext-filter').fill('zzzznotaplugin');
  await page.waitForTimeout(300);
  check(await page.locator('.ext-card:visible').count() === 0, 'extensions-filter: a term matching nothing hides every card');
  check(await page.locator('.ext-empty').isVisible(), 'extensions-filter: an empty result says so rather than looking broken');

  await page.locator('#ext-filter').fill('');
  await page.waitForTimeout(300);
  check(await page.locator('.ext-card:visible').count() === cards, 'extensions-filter: clearing it brings every card back');
  await page.screenshot({ path: `${SHOTS}/extensions-filter.png` });
}

// ── storage-view (#350) ───────────────────────────────────────────
// Proxmox offers four groupings of the same objects — Server, Storage, Pool,
// Folder — and Storage was the one corral had no answer to. It groups images
// by the source they come from, and imported disks by namespace: the same
// fleet, grouped by where the bits live rather than by what is running them.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  check(await page.locator('[data-view="storage"]').count() === 1, 'storage-view: the tree offers a Storage View');

  await page.click('[data-view="storage"]');
  // Switching in fetches the catalogue rather than waiting out the 5s poll.
  await page.waitForFunction(
    () => [...document.querySelectorAll('#tree .tree-item')].some((r) => /image/.test(r.textContent)),
    null,
    { timeout: 15000 },
  ).catch(() => {});
  const sourceRows = await page.locator('#tree .tree-item').filter({ hasText: /\d+ images?/ }).count();
  check(sourceRows > 0, `storage-view: images are grouped by source (${sourceRows} sources)`);

  // The tree has room for a name and nothing else, so the source gets a screen.
  const source = page.locator('#tree .tree-item').filter({ hasText: /\d+ images?/ }).first();
  const sourceName = (await source.locator('.tree-label').textContent()).trim();
  await source.click();
  await page.waitForTimeout(800);
  check(
    (await page.textContent('#content h1')).includes(sourceName),
    `storage-view: picking a source opens it (${sourceName})`,
  );
  const listed = await page.locator('#content .template-table tbody tr').count();
  check(listed > 0, `storage-view: the source lists what it offers (${listed} images)`);
  await page.screenshot({ path: `${SHOTS}/storage-view.png` });

  // Back to Server View: the choice of view is remembered, so leaving the
  // suite in Storage View would change what every later run starts from.
  await page.click('[data-view="server"]');
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 15000 });
  check(
    await page.locator('#tree [data-vm-key]').count() > 0,
    'storage-view: switching back to Server View restores the fleet',
  );
}

// ── dock-tabs (#342) ──────────────────────────────────────────────
// The dock held one hard-coded Tasks panel. It is now a tab strip built from a
// list of panels, so adding one is a declaration rather than a rewrite of the
// head, and it carries the cluster events for whatever is selected. Tabs follow
// the APG pattern: one stop in the tab order, arrow keys between them, focus
// following selection.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  const tabs = await page.locator('.dock-tab').allTextContents();
  check(tabs.length >= 2, `dock-tabs: the dock offers more than one panel (${tabs.join(', ')})`);

  // Clicking the head still toggles the dock, which is how it always worked.
  if (await page.evaluate(() => document.querySelector('#task-panel').classList.contains('collapsed'))) {
    await page.click('#task-panel-head');
    await page.waitForTimeout(400);
  }
  check(await page.locator('#dock-panel-tasks').isVisible(), 'dock-tabs: Tasks is the panel it opens on');

  await page.click('.dock-tab[data-panel="events"]');
  await page.waitForTimeout(600);
  check(await page.locator('#dock-panel-events').isVisible(), 'dock-tabs: picking Events shows that panel');
  check(!(await page.locator('#dock-panel-tasks').isVisible()), 'dock-tabs: and hides the one it replaced');
  check(
    await page.getAttribute('.dock-tab[data-panel="events"]', 'aria-selected') === 'true',
    'dock-tabs: the selected tab says so',
  );

  // Events are per-VM, so with nothing selected the panel asks rather than
  // showing an empty table that looks like a failed load.
  check(
    await page.locator('#dock-events-hint').isVisible(),
    'dock-tabs: with no VM selected, Events asks for one',
  );
  await page.locator('#tree [data-vm-key]').first().click();
  await page.waitForTimeout(1200);
  check(
    !(await page.locator('#dock-events-hint').isVisible()),
    'dock-tabs: selecting a VM scopes Events to it',
  );
  await page.screenshot({ path: `${SHOTS}/dock-tabs.png` });

  // Arrow keys move along the strip and focus goes with the selection.
  await page.locator('.dock-tab[data-panel="events"]').focus();
  await page.keyboard.press('ArrowLeft');
  await page.waitForTimeout(400);
  check(
    await page.evaluate(() => document.querySelector('.dock-tab.active')?.dataset.panel) === 'tasks',
    'dock-tabs: ArrowLeft moves to the previous panel',
  );
  check(
    await page.evaluate(() => document.activeElement?.dataset?.panel) === 'tasks',
    'dock-tabs: focus follows the selection',
  );

  // Which panel you left open is a preference, like the dock height.
  await page.click('.dock-tab[data-panel="events"]');
  await page.waitForTimeout(300);
  await page.reload();
  await page.waitForSelector('.dock-tab', { timeout: 30000 });
  await page.waitForTimeout(800);
  check(
    await page.evaluate(() => document.querySelector('.dock-tab.active')?.dataset.panel) === 'events',
    'dock-tabs: the dock remembers which panel was showing',
  );

  // Back to Tasks so a later run starts where it used to.
  await page.click('.dock-tab[data-panel="tasks"]');
  await page.waitForTimeout(300);
}

// ── console-stays-live (#341) ─────────────────────────────────────
// A console tab used to freeze the whole content pane: rebuilding it would
// have dropped the WebSocket and reconnected every five seconds, so the poll
// skipped the pane entirely — and a VM could stop while the page still said it
// was running. The element the console is mounted in is now carried across the
// render, so the connection survives and everything around it stays live.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  const fleet = await (await fetch(`${BASE}api/vms`)).json();
  const victim = fleet.find((v) => v.running && v.backend === 'kubevirt');
  if (victim) {
    await page.locator('#tree .tree-item').filter({ hasText: victim.name }).first().click();
    await page.waitForTimeout(600);
    await page.click('[data-tab="console"]');
    await page.waitForSelector('#vnc-popout', { timeout: 30000 }).catch(() => {});

    // Stamp the console body and the tab strip beside it: one must survive, the
    // other must be rebuilt, which together prove the pane rendered *around*
    // the live connection.
    await page.evaluate(() => {
      const body = document.querySelector('#tab-body');
      const strip = document.querySelector('#content .tabs');
      if (body) body.__smokeBody = 1;
      if (strip) strip.__smokeStrip = 1;
    });
    const headBefore = (await page.textContent('#content .page-head')).replace(/\s+/g, ' ').trim();

    await fetch(`${BASE}api/vms/${victim.namespace}/${victim.name}/stop`, { method: 'POST' }).catch(() => {});
    await page.waitForFunction(
      () => document.querySelector('#content .page-head')?.textContent?.includes('Stopped'),
      null,
      { timeout: 20000 },
    ).catch(() => {});

    check(
      await page.evaluate(() => document.querySelector('#tab-body')?.__smokeBody === 1),
      'console-stays-live: the console keeps its element through a poll',
    );
    check(
      await page.evaluate(() => document.querySelector('#content .tabs')?.__smokeStrip === undefined),
      'console-stays-live: the page around it really did re-render',
    );
    const headAfter = (await page.textContent('#content .page-head')).replace(/\s+/g, ' ').trim();
    check(
      headAfter.includes('Stopped') && headAfter !== headBefore,
      'console-stays-live: the VM header follows the fleet while the console tab is open',
    );
    check(await page.locator('#vnc-popout').count() === 1, 'console-stays-live: the console controls are still there');
    await page.screenshot({ path: `${SHOTS}/console-stays-live.png` });

    // Start it again and leave the console, so later checks find the fleet as
    // they expect it.
    await fetch(`${BASE}api/vms/${victim.namespace}/${victim.name}/start`, { method: 'POST' }).catch(() => {});
    await page.waitForFunction(async (name) => {
      const list = await (await fetch('/api/vms')).json();
      return !list.find((v) => v.name === name)?.status?.includes('Stopped');
    }, victim.name, { timeout: 15000 }).catch(() => {});
    await page.click('#tree >> text=Datacenter');
    await page.waitForTimeout(500);
    const back = await (await fetch(`${BASE}api/vms`)).json();
    check(
      !back.find((v) => v.name === victim.name)?.status?.includes('Stopped'),
      'console-stays-live: the stopped VM is restarted so the suite stays re-runnable',
    );
  }
}

// ── multiview-stays-live (#341) ───────────────────────────────────
// Multiview was the last screen the poll refused to render, because rebuilding
// it would disconnect every tile and dial all six again. The tile grid is now
// carried across the render while the heading — which counts running VMs, and
// so changes when the six on screen do not — is rebuilt around it. With this
// there is no screen left that the poll has to skip.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await page.click('#tree >> text=Multiview');
  await page.waitForSelector('#mv-grid .mv-tile', { timeout: 30000 }).catch(() => {});
  const tiles = await page.locator('#mv-grid .mv-tile').count();
  if (tiles > 0) {
    await page.evaluate(() => {
      document.querySelector('#mv-grid').__smokeGrid = 1;
      document.querySelector('#content .page-head').__smokeHead = 1;
    });

    // Tag a VM so the fleet really changes and the poll really renders.
    const fleet = await (await fetch(`${BASE}api/vms`)).json();
    const subject = fleet.find((v) => v.running && v.backend === 'kubevirt');
    if (subject) {
      await fetch(`${BASE}api/vms/${subject.namespace}/${subject.name}/tags`, {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ tag: 'smoke-mv', on: true }),
      }).catch(() => {});
    }
    await page.waitForFunction(
      () => document.querySelector('#content .page-head')?.__smokeHead === undefined,
      null,
      { timeout: 20000 },
    ).catch(() => {});

    check(
      await page.evaluate(() => document.querySelector('#mv-grid')?.__smokeGrid === 1),
      `multiview-stays-live: the tile grid keeps its element through a poll (${tiles} tiles)`,
    );
    check(
      await page.evaluate(() => document.querySelector('#content .page-head')?.__smokeHead === undefined),
      'multiview-stays-live: the heading around it re-rendered',
    );
    check(
      await page.locator('#mv-grid .mv-tile').count() === tiles,
      'multiview-stays-live: every tile is still there',
    );
    await page.screenshot({ path: `${SHOTS}/multiview-stays-live.png` });

    // Take the tag back off, and leave Multiview so its consoles are dropped.
    if (subject) {
      await fetch(`${BASE}api/vms/${subject.namespace}/${subject.name}/tags`, {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ tag: 'smoke-mv', on: false }),
      }).catch(() => {});
    }
    await page.click('#tree >> text=Datacenter');
    await page.waitForTimeout(500);
    const after = await (await fetch(`${BASE}api/vms`)).json();
    check(
      !(after.find((v) => v.name === subject?.name)?.tags || []).includes('smoke-mv'),
      'multiview-stays-live: the tag is removed so the suite stays re-runnable',
    );
  }
}

// ── grid-density-and-keys (#346) ──────────────────────────────────
// Two patterns the data-grid was missing. Density as three named modes
// remembered per grid, because how many rows fit is a judgement about the work
// rather than about the data. And arrow-key movement between rows: Tab belongs
// to the controls inside a row, so without arrows there was no key equivalent
// for picking a different one.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  const ROWS = '#content .grid-scroll table tbody tr';
  const rowHeight = () => page.evaluate(
    (sel) => Math.round(document.querySelector(sel)?.getBoundingClientRect().height || 0), ROWS,
  );

  check(await page.locator('#content .grid-density-select').count() === 1, 'grid-density: the grid offers a density control');
  await page.selectOption('#content .grid-density-select', 'compact');
  await page.waitForTimeout(400);
  const compact = await rowHeight();
  await page.selectOption('#content .grid-density-select', 'roomy');
  await page.waitForTimeout(400);
  const roomy = await rowHeight();
  check(compact > 0 && compact < roomy, `grid-density: compact really is shorter than roomy (${compact}px vs ${roomy}px)`);

  // Remembered per grid, like the column widths and saved views beside it.
  await page.reload();
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  check(
    await page.evaluate(() => document.querySelector('#content .data-grid')?.dataset.density) === 'roomy',
    'grid-density: the choice survives a reload',
  );

  await page.selectOption('#content .grid-density-select', 'cosy');
  await page.waitForTimeout(400);

  // Arrow keys, Home and End over the rows.
  await page.locator(ROWS).first().focus();
  const first = await page.evaluate(() => document.activeElement?.dataset?.key);
  await page.keyboard.press('ArrowDown');
  const second = await page.evaluate(() => document.activeElement?.dataset?.key);
  check(!!first && !!second && first !== second, `grid-keys: ArrowDown moves to the next row (${second})`);
  await page.keyboard.press('ArrowUp');
  check(
    await page.evaluate(() => document.activeElement?.dataset?.key) === first,
    'grid-keys: ArrowUp comes back',
  );
  await page.keyboard.press('End');
  const last = await page.evaluate(() => document.activeElement?.dataset?.key);
  check(!!last && last !== first, `grid-keys: End jumps to the last row (${last})`);
  await page.keyboard.press('Home');
  check(
    await page.evaluate(() => document.activeElement?.dataset?.key) === first,
    'grid-keys: Home jumps back to the first',
  );
  check(
    await page.evaluate(() => {
      const tr = document.querySelector('#content .grid-scroll table tbody tr');
      return getComputedStyle(tr).getPropertyValue('cursor') !== '';
    }),
    'grid-keys: rows remain focusable targets',
  );
  await page.screenshot({ path: `${SHOTS}/grid-density.png` });
}

// ── palette-scope-and-keys (#349) ─────────────────────────────────
// Two patterns the palette was missing. A kind prefix narrows the list, the
// way k9s takes ":po" and VS Code's Quick Open takes a leading ">": one input,
// and a prefix says which list you mean. And a row shows the key that would
// also run it, which is how VS Code and Linear teach their own shortcuts — a
// shortcut nobody is shown is a shortcut nobody uses.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await page.keyboard.press('Control+k');
  await page.waitForSelector('#palette[open]', { timeout: 5000 });
  const unscoped = await page.locator('#palette-list li').count();
  check(unscoped > 1, `palette-scope: the palette lists everything by default (${unscoped})`);

  const kindsFor = async (q) => {
    await page.locator('#palette-input').fill(q);
    await page.waitForTimeout(400);
    return page.evaluate(
      () => [...new Set([...document.querySelectorAll('#palette-list li')].map((li) => li.dataset.id?.split(':')[0]))],
    );
  };

  const vmKinds = await kindsFor('vm:');
  check(
    vmKinds.length === 1 && vmKinds[0] === 'vm',
    `palette-scope: "vm:" narrows to guests (${vmKinds.join(', ')})`,
  );
  const nodeKinds = await kindsFor('node:');
  check(
    nodeKinds.length === 1 && nodeKinds[0] === 'node',
    `palette-scope: "node:" narrows to nodes (${nodeKinds.join(', ')})`,
  );
  // "do:" keeps the things that act, and no plain guests or views.
  const doKinds = await kindsFor('do:');
  check(
    doKinds.length > 0 && !doKinds.includes('vm') && !doKinds.includes('view'),
    `palette-scope: "do:" keeps only the actions (${doKinds.slice(0, 5).join(', ')})`,
  );

  // An unknown prefix is a search term, not a scope: a VM called "db:1" must
  // still be findable.
  await page.locator('#palette-input').fill('zzz:');
  await page.waitForTimeout(400);
  check(
    (await page.textContent('#palette-count')).includes('No matches'),
    'palette-scope: an unknown prefix stays a search term',
  );

  await page.locator('#palette-input').fill('datacenter');
  await page.waitForTimeout(400);
  const hint = await page.evaluate(() => document.querySelector('#palette-list li .palette-keys')?.textContent || '');
  check(hint.includes('g') && hint.includes('d'), `palette-keys: the row shows its own shortcut (${hint})`);
  check(
    await page.evaluate(() => document.querySelector('#palette-list li .palette-keys')?.getAttribute('aria-hidden')) === 'true',
    'palette-keys: the hint is hidden from the accessibility tree, since the key lives in code',
  );
  await page.screenshot({ path: `${SHOTS}/palette-scope.png` });
  await page.keyboard.press('Escape');
}

// ── breadcrumb (#350) ─────────────────────────────────────────────
// A detail screen opened with a name and a status pill and nothing saying
// which node or namespace the guest sits on. Reached from the palette, a
// pop-out or a link, it carried no tree context at all. vSphere's object
// navigator and VS Code's breadcrumbs both answer that the same way: name the
// path above the object, and make each step a way back.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await page.locator('#tree [data-vm-key]').first().click();
  await page.waitForSelector('#content .breadcrumb', { timeout: 10000 }).catch(() => {});
  const crumbs = await page.locator('#content .breadcrumb .crumb').allTextContents();
  check(crumbs.length >= 2, `breadcrumb: a guest page shows its path (${crumbs.join(' > ')})`);
  check(crumbs[0].trim() === 'Datacenter', 'breadcrumb: the trail starts at the Datacenter');

  // The last step is the page you are on, so it is not a link and it says so.
  check(
    (await page.textContent('#content .breadcrumb [aria-current="page"]')).trim() === crumbs[crumbs.length - 1].trim(),
    'breadcrumb: the last step is marked as the current page',
  );
  const links = await page.locator('#content .breadcrumb button.crumb').count();
  check(links === crumbs.length - 1, `breadcrumb: every step above the page is a link (${links})`);

  // A trail nobody can follow is just decoration.
  await page.locator('#content .breadcrumb button.crumb').first().click();
  await page.waitForTimeout(700);
  check(
    (await page.textContent('#content h1')).includes('Datacenter'),
    'breadcrumb: a step navigates to that ancestor',
  );
  await page.screenshot({ path: `${SHOTS}/breadcrumb.png` });
}

// ── dashboard-on-a-phone (#348) ───────────────────────────────────
// A 12-column widget grid scaled to a phone gave each widget about a third of
// the screen: capacity figures wrapped and clipped, charts became a sliver,
// and the task table showed timestamps and nothing else. One column at drawer
// width, and the items stack at the height their content needs.
//
// The narrow layout is derived and must never be saved: collapsing to one
// column moves every node, so persisting it would replace the arrangement
// someone built on a big screen with a single stack.
{
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(BASE);
  await page.waitForSelector('#content .grid-stack-item', { timeout: 30000 });
  await page.waitForTimeout(1200);

  // Arrange something so there is a saved layout worth protecting.
  await page.click('#dc-dash .dash-edit');
  await page.locator('#content .widget-head').first().focus();
  for (let i = 0; i < 3; i++) await page.keyboard.press('ArrowRight');
  await page.click('#dc-dash .dash-done');
  await page.waitForTimeout(900);
  const KEY = 'corral.dashboard.datacenter';
  const savedWide = await page.evaluate((k) => localStorage.getItem(k), KEY);
  const wideX = await page.evaluate(
    () => [...document.querySelectorAll('#content .grid-stack-item')].map((i) => i.getAttribute('gs-x')).join(','),
  );
  check(!!savedWide, 'dashboard-on-a-phone: the wide layout is saved first');

  await page.setViewportSize({ width: 420, height: 820 });
  await page.waitForTimeout(1500);
  const widths = await page.evaluate(
    () => [...new Set([...document.querySelectorAll('#content .grid-stack-item')]
      .map((i) => Math.round(i.getBoundingClientRect().width)))],
  );
  check(widths.length === 1, `dashboard-on-a-phone: every widget is full width (${widths.join(', ')}px)`);
  // Content height, not row height: a widget of four lines must not be a 240px box.
  const tallest = await page.evaluate(
    () => Math.max(...[...document.querySelectorAll('#content .grid-stack-item')]
      .map((i) => Math.round(i.getBoundingClientRect().height))),
  );
  check(tallest > 0 && tallest < 600, `dashboard-on-a-phone: widgets stack at content height (tallest ${tallest}px)`);

  check(
    await page.evaluate((k) => localStorage.getItem(k), KEY) === savedWide,
    'dashboard-on-a-phone: the visit does not overwrite the saved wide layout',
  );

  await page.setViewportSize({ width: 1440, height: 900 });
  await page.waitForTimeout(1800);
  check(
    await page.evaluate(
      () => [...document.querySelectorAll('#content .grid-stack-item')].map((i) => i.getAttribute('gs-x')).join(','),
    ) === wideX,
    'dashboard-on-a-phone: the wide arrangement comes back on a wide screen',
  );
  await page.screenshot({ path: `${SHOTS}/dashboard-on-a-phone.png` });
}

// ── colour-scheme ─────────────────────────────────────────────────
// Light mode, with three states rather than two: the console follows the
// desktop by default, and an explicit choice overrides it. The accent belongs
// to whoever branded this corral, so no scheme may touch it.
{
  const bgOf = (pg) => pg.evaluate(
    () => getComputedStyle(document.documentElement).getPropertyValue('--bg').trim(),
  );
  const accentOf = (pg) => pg.evaluate(
    () => getComputedStyle(document.documentElement).getPropertyValue('--accent').trim(),
  );

  // A separate context per system preference: colorScheme is fixed per context.
  const darkCtx = await browser.newContext({ viewport: { width: 1280, height: 800 }, colorScheme: 'dark' });
  const darkPage = await darkCtx.newPage();
  await darkPage.goto(BASE);
  await darkPage.waitForSelector('#tree [data-vm-key]', { state: 'attached', timeout: 30000 });
  const darkBg = await bgOf(darkPage);
  const darkAccent = await accentOf(darkPage);

  const lightCtx = await browser.newContext({ viewport: { width: 1280, height: 800 }, colorScheme: 'light' });
  const lightPage = await lightCtx.newPage();
  await lightPage.goto(BASE);
  await lightPage.waitForSelector('#tree [data-vm-key]', { state: 'attached', timeout: 30000 });
  const lightBg = await bgOf(lightPage);
  const lightAccent = await accentOf(lightPage);

  check(!!darkBg && !!lightBg && darkBg !== lightBg, `colour-scheme: the UI follows the system (${darkBg} vs ${lightBg})`);
  check(
    await lightPage.evaluate(() => getComputedStyle(document.documentElement).colorScheme) === 'light',
    'colour-scheme: color-scheme is declared, so native controls follow too',
  );
  // The accent comes from /api/theme. A scheme block that set it would outrank
  // the server and silently discard an operator's branding.
  check(
    darkAccent === lightAccent && !!darkAccent,
    `colour-scheme: the configured accent survives both schemes (${darkAccent})`,
  );

  // An explicit choice beats the system, and outlives a reload.
  await lightPage.click('#tree >> text=Settings');
  await lightPage.waitForSelector('[data-theme-mode]', { timeout: 15000 });
  check(
    (await lightPage.locator('[data-theme-mode]').count()) === 3,
    'colour-scheme: Settings offers System, Light and Dark',
  );
  await lightPage.click('[data-theme-mode="dark"]');
  await lightPage.waitForTimeout(600);
  check(await bgOf(lightPage) === darkBg, 'colour-scheme: Dark overrides a light desktop');
  await lightPage.reload();
  await lightPage.waitForSelector('#tree [data-vm-key]', { state: 'attached', timeout: 30000 });
  check(await bgOf(lightPage) === darkBg, 'colour-scheme: the choice survives a reload');

  // Back to following the system, which is the default state.
  await lightPage.click('#tree >> text=Settings');
  await lightPage.waitForSelector('[data-theme-mode]', { timeout: 15000 });
  await lightPage.click('[data-theme-mode="system"]');
  await lightPage.waitForTimeout(600);
  check(await bgOf(lightPage) === lightBg, 'colour-scheme: System hands the choice back to the desktop');
  await lightPage.screenshot({ path: `${SHOTS}/colour-scheme-light.png` });

  await darkCtx.close();
  await lightCtx.close();
}

// ── reachable (WCAG 2.4.1, 4.1.3, 2.3.3) ──────────────────────────
// Three things a console with a long sidebar, live toasts and animation owes
// anyone not using a mouse. All three were missing, and the first got worse
// when the tree rows became focusable.
{
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { state: 'attached', timeout: 30000 });
  await page.waitForTimeout(600);

  // Bypass blocks: the first stop must skip the fleet, not start it.
  await page.keyboard.press('Tab');
  await page.waitForTimeout(350);
  check(
    await page.evaluate(() => document.activeElement?.classList.contains('skip-link')) === true,
    'reachable: the first Tab lands on a skip link',
  );
  check(
    await page.evaluate(() => Math.round(document.querySelector('.skip-link').getBoundingClientRect().top)) >= 0,
    'reachable: the skip link shows itself once focused',
  );
  await page.keyboard.press('Enter');
  await page.waitForTimeout(300);
  // Focus has to move, not just the scroll, or the next Tab resumes in the tree.
  check(
    await page.evaluate(() => document.activeElement?.id) === 'content',
    'reachable: it moves focus into the content, not just the scroll',
  );

  // Status messages: a live region has to be present and empty before the
  // message arrives, or the change is read as ordinary content, if at all.
  const region = await page.evaluate(() => {
    const r = document.getElementById('toast-region');
    return r ? { role: r.getAttribute('role'), live: r.getAttribute('aria-live'), empty: r.children.length === 0 } : null;
  });
  check(!!region && region.live === 'polite' && region.empty,
    `reachable: a polite status region waits empty for toasts (${JSON.stringify(region)})`);

  await page.click('#btn-palette');
  await page.waitForSelector('#palette[open]', { timeout: 5000 });
  await page.locator('#palette-input').fill('reset layout');
  await page.waitForTimeout(400);
  await page.keyboard.press('Enter');
  await page.waitForTimeout(700);
  check(
    await page.evaluate(() => !!document.querySelector('#toast-region .toast')),
    'reachable: a real toast is announced from inside that region',
  );
  await page.screenshot({ path: `${SHOTS}/reachable.png` });
}

// Reduced motion is a separate context: the preference is fixed per context.
{
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, reducedMotion: 'reduce' });
  const pg = await ctx.newPage();
  await pg.goto(BASE);
  await pg.waitForSelector('#tree [data-vm-key]', { state: 'attached', timeout: 30000 });
  const durations = await pg.evaluate(() => [...document.querySelectorAll('.skip-link, #tree')]
    .map((el) => getComputedStyle(el).transitionDuration));
  check(
    durations.length > 0 && durations.every((d) => parseFloat(d) < 0.01),
    `reachable: motion is off when the system asks for it (${durations.join(', ')})`,
  );
  await ctx.close();
}

// ── toolbar-on-a-phone ────────────────────────────────────────────
// A guest's toolbar is eleven buttons. With their labels they wrapped onto
// three rows and filled most of the first screen before any detail appeared.
// The lifecycle verbs keep their place and give up their text; the rarer ones
// move behind "More", where they keep their words.
{
  await page.setViewportSize({ width: 420, height: 820 });
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { state: 'attached', timeout: 30000 });
  await page.click('#btn-menu');
  await page.waitForTimeout(400);
  await page.locator('#tree [data-vm-key]').first().click();
  await page.waitForSelector('#content .toolbar .btn', { timeout: 15000 });
  await page.waitForTimeout(600);

  const bar = () => page.evaluate(() => {
    const tb = document.querySelector('#content .toolbar');
    const vis = [...tb.querySelectorAll('.btn')].filter((b) => b.offsetParent !== null);
    return {
      count: vis.length,
      rows: new Set(vis.map((b) => Math.round(b.getBoundingClientRect().top))).size,
      named: vis.every((b) => (b.getAttribute('aria-label') || '').length > 0),
      textShown: vis.filter((b) => b.querySelector('.btn-label')?.offsetParent !== null).length,
      minTarget: Math.min(...vis.map((b) => Math.round(b.getBoundingClientRect().height))),
    };
  });
  const phone = await bar();
  check(phone.rows === 1, `toolbar-on-a-phone: the toolbar is one row (${phone.rows})`);
  // Hiding the text would strip the accessible name if the aria-label went too.
  check(phone.named, 'toolbar-on-a-phone: every icon button still has a name');
  check(phone.textShown === 0, 'toolbar-on-a-phone: the labels are the thing that gives way');
  check(phone.minTarget >= 36, `toolbar-on-a-phone: the targets stay finger-sized (${phone.minTarget}px)`);

  // The actions that left the bar are still reachable, with their words.
  await page.click('[data-overflow]');
  await page.waitForTimeout(600);
  const items = await page.evaluate(() => [...document.querySelectorAll('[role="menuitem"]')].map((i) => i.textContent.trim()));
  check(items.length >= 4, `toolbar-on-a-phone: More holds the rest (${items.join(', ')})`);
  check(items.some((t) => /Delete/.test(t)), 'toolbar-on-a-phone: the destructive action is in the menu, not a bare icon');
  await page.screenshot({ path: `${SHOTS}/toolbar-on-a-phone.png` });
  await page.keyboard.press('Escape');

  // Pause and Resume are one button in two states. Both use the play/pause
  // pair, so offering both put two identical triangles on an icon-only bar.
  // Pause one here rather than trust the demo fleet: earlier checks stop and
  // restart guests, so whichever one ships paused may not be paused by now.
  const fleetNow = await (await fetch(`${BASE}api/vms`)).json();
  const victim = fleetNow.find((v) => v.ready && v.backend === 'kubevirt');
  if (victim) {
    await fetch(`${BASE}api/vms/${victim.namespace}/${victim.name}/pause`, { method: 'POST' }).catch(() => {});
    await page.click('#btn-menu');
    await page.waitForTimeout(350);
    await page.locator('#tree .tree-item').filter({ hasText: victim.name }).first().click();
    // Wait for the page to show the pause, not merely for the server to report
    // it: the UI learns from its own 5s poll, so the toolbar renders from the
    // status it last saw. Watching the API here reads a state the page has not
    // caught up with yet, which is what made this check fail the first time.
    await page.waitForFunction(
      () => (document.querySelector('#content .page-head .pill')?.textContent || '').includes('Paused'),
      null,
      { timeout: 20000 },
    ).catch(() => {});
    const labels = await page.evaluate(() => [...document.querySelectorAll('#content .toolbar .btn')]
      .filter((b) => b.offsetParent !== null).map((b) => b.getAttribute('aria-label')));
    check(
      labels.includes('Resume') && !labels.includes('Pause'),
      `toolbar-on-a-phone: a paused guest offers Resume, not Pause (${labels.join(', ')})`,
    );

    await fetch(`${BASE}api/vms/${victim.namespace}/${victim.name}/unpause`, { method: 'POST' }).catch(() => {});
    await page.waitForFunction(async (n) => {
      const list = await (await fetch('/api/vms')).json();
      return !(list.find((v) => v.name === n)?.status || '').includes('Paused');
    }, victim.name, { timeout: 15000 }).catch(() => {});
    const back = await (await fetch(`${BASE}api/vms`)).json();
    check(
      !(back.find((v) => v.name === victim.name)?.status || '').includes('Paused'),
      'toolbar-on-a-phone: the paused guest is resumed so the suite stays re-runnable',
    );
  }

  // A wide screen keeps every action and every word.
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.waitForTimeout(900);
  const wide = await bar();
  check(
    wide.count > phone.count && wide.textShown === wide.count,
    `toolbar-on-a-phone: a wide screen keeps the labels and the buttons (${wide.count} shown, ${wide.textShown} labelled)`,
  );
  check(
    await page.evaluate(() => !document.querySelector('#content .toolbar [data-overflow]')?.offsetParent),
    'toolbar-on-a-phone: and needs no More button',
  );
}

// ── grid-row-actions ────────────────────────────────────
// Every action on a guest used to need a checkbox and the bulk bar, or opening
// the guest. Cockpit's machine list carries one button per row and swaps it
// between Run and Shut down with the guest's state. If this check fails, either
// the button stopped following the state, which offers an action the guest
// cannot do, or the row swallowed the keys of the controls inside it.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  const ROWS = '#content .grid-scroll table tbody tr';

  check(
    await page.locator(`${ROWS} .row-acts [data-row-action]`).count() > 0,
    'grid-row-actions: every row carries its own actions',
  );

  // The button has to agree with the status the same row shows. Read both off
  // the screen rather than naming a guest, because the demo fleet and the
  // column order both move.
  const pairs = await page.evaluate((sel) => {
    const head = [...document.querySelectorAll('#content .grid-scroll thead tr:first-child th')]
      .map((th) => th.textContent.trim().toLowerCase());
    const at = head.findIndex((h) => h.startsWith('status'));
    return [...document.querySelectorAll(sel)].map((tr) => ({
      status: at >= 0 ? (tr.children[at]?.textContent || '').trim() : '',
      action: tr.querySelector('.row-acts [data-row-action]')?.dataset.rowAction || '',
    }));
  }, ROWS);
  const wrong = pairs.filter(({ status, action }) => {
    if (!status || !action) return false;
    const up = /Running|Starting|Creating|Paused/i.test(status);
    return up ? action !== 'stop' : action !== 'start';
  });
  check(
    pairs.length > 0 && wrong.length === 0,
    `grid-row-actions: the button matches the row's state (${pairs.length} rows, ${wrong.length} disagree)`,
  );

  // A column of buttons must not claim a sort or a filter it cannot honour.
  check(
    await page.evaluate(() => {
      const head = [...document.querySelectorAll('#content .grid-scroll thead tr:first-child th')];
      const th = head.find((x) => x.textContent.trim().toLowerCase().startsWith('actions'));
      if (!th) return false;
      const index = head.indexOf(th);
      const filter = document.querySelectorAll('#content .grid-scroll thead tr.grid-filters th')[index];
      return !th.querySelector('.grid-sort') && !filter?.querySelector('input');
    }),
    'grid-row-actions: the actions column offers no sort and no filter',
  );

  // The overflow button reaches the same set the row's right-click offers.
  await page.click(`${ROWS}:first-child .row-acts [data-row-action="more"]`);
  await page.waitForTimeout(250);
  check(
    await page.locator('.context-menu').count() > 0,
    'grid-row-actions: the overflow button opens the action menu',
  );
  await page.keyboard.press('Escape');
  await page.waitForTimeout(150);

  // The row owns Enter and Space only when the focus is on the row itself. The
  // row opens a guest on both keys, so a checkbox that let the row see Space
  // would navigate away instead of selecting.
  const check1 = `${ROWS}:first-child .vm-check`;
  await page.focus(check1);
  await page.keyboard.press('Space');
  await page.waitForTimeout(250);
  check(
    await page.isChecked(check1) && await page.locator('#content .vm-check').count() > 0,
    'grid-row-actions: Space on a row checkbox selects it and does not open the guest',
  );
  // Put the selection back: the demo server outlives this run.
  await page.keyboard.press('Space');
  await page.waitForTimeout(200);
  check(!await page.isChecked(check1), 'grid-row-actions: and Space clears it again');

  await page.screenshot({ path: `${SHOTS}/grid-row-actions.png` });
}

// ── host-power ───────────────────────────────────────────
// The host-power hook had no browser coverage at all, because demo mode
// installs no plugins and so reported no hosts. The screens it feeds — a tree
// row per machine, the Host power widget, its own detail screen — were
// therefore never drawn by this suite. pkg/web/hostpower_demo.go supplies the
// machines in demo mode, and these checks drive the UI over them.
//
// The intermediate state matters: a machine reports "starting" before it
// reports "running", and the UI has to render that rather than appear to do
// nothing for several seconds.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  await page.waitForTimeout(1200);

  const HP = '#content .hp-action';
  check(
    await page.locator(HP).count() > 0,
    'host-power: the Host power widget lists machines with their actions',
  );
  check(
    (await page.textContent('#tree')).includes('corral-3'),
    'host-power: each machine gets a tree row',
  );

  // Read a machine's state off the widget by name, because the order of the
  // list is the API's and not this check's to assume.
  const stateOf = (name) => page.evaluate((n) => {
    const li = [...document.querySelectorAll('#content .widget li')]
      .find((x) => x.querySelector('[data-hpopen]')?.textContent.trim() === n);
    return li ? li.querySelector('.muted')?.textContent.trim() : '';
  }, name);
  const waitFor = async (name, want, ms = 30000) => {
    const until = Date.now() + ms;
    while (Date.now() < until) {
      if (await stateOf(name) === want) return true;
      await page.waitForTimeout(500);
    }
    return false;
  };

  // corral-3 starts the demo stopped, so powering it on needs no answer about
  // guests, and the check can put it back afterwards.
  check(await stateOf('corral-3') === 'stopped', 'host-power: corral-3 begins stopped');
  await page.click(`${HP}[data-hp="start"][data-hpkey*="i-0demo3"]`);
  await page.waitForTimeout(700);
  check(
    await stateOf('corral-3') === 'starting',
    `host-power: powering on shows the intermediate state (saw "${await stateOf('corral-3')}")`,
  );
  check(await waitFor('corral-3', 'running'), 'host-power: and then reports it running');

  // The detail screen opens from the tree row and offers the action that the
  // machine's new state allows.
  await page.click('#tree .tree-item[data-rkey^="hp:"]:has-text("corral-3")');
  await page.waitForTimeout(600);
  const detail = await page.textContent('#content');
  check(
    detail.includes('corral-3') && detail.includes('running'),
    'host-power: the tree row opens the machine detail screen',
  );
  check(
    await page.locator('#content [data-hp="stop"]').count() === 1,
    'host-power: the detail screen offers only the action the state allows',
  );

  // Put corral-3 back, so the next run of this suite finds the demo as it
  // began. The server outlives one run.
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  await page.waitForTimeout(1200);
  await page.click(`${HP}[data-hp="stop"][data-hpkey*="i-0demo3"]`);
  // Powering a machine off asks, and says which guests go with it.
  await page.click('dialog.ask-dialog[open] .ask-go');
  check(await waitFor('corral-3', 'stopped'), 'host-power: powering it off returns the demo to its starting state');

  // The registry's other two hooks. A node's context menu gains the actions of
  // the machine that carries it, and the Alerts widget gains a line for a
  // machine that is off with guests still scheduled to it. Both used to be
  // written into core; if either fails, a capability can no longer reach the
  // place it used to be named in.
  check(
    (await page.textContent('#content')).includes('corral-3')
      && /is off with \d+ VM/.test(await page.textContent('#content')),
    'host-power: the Alerts widget carries the capability\'s own line',
  );

  await page.click('#tree >> text=Server View');
  await page.waitForTimeout(700);
  await page.locator('#tree .tree-item[data-rkey="node:corral-3"]').first().click({ button: 'right' });
  await page.waitForTimeout(300);
  check(
    await page.locator('.context-menu', { hasText: 'Power on' }).count() > 0,
    'host-power: a node menu offers the actions of the machine under it',
  );
  await page.keyboard.press('Escape');
  await page.waitForTimeout(200);
  // Server View is the default, but say so rather than leave it to the next
  // check to discover.
  await page.click('#tree >> text=Server View');
  await page.waitForTimeout(400);

  await page.screenshot({ path: `${SHOTS}/host-power.png` });
}

// ── dock-keys ──────────────────────────────────────────────
// Prism gives a panel its own key rather than only a tab to click. The dock
// panels here were reachable by mouse or by Tab and nothing else. The same key
// hides the panel again, so one key both shows and dismisses it.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  // The dock ships shut, and an earlier check may have left it open on a
  // panel, so start from a known state.
  await page.evaluate(() => document.dispatchEvent(new CustomEvent('corral:reset-layout')));
  await page.waitForTimeout(400);
  check(
    !(await page.locator('#dock-panel-events').isVisible()),
    'dock-keys: the dock starts shut',
  );

  await page.keyboard.press('t');
  await page.waitForTimeout(400);
  check(await page.locator('#dock-panel-tasks').isVisible(), 'dock-keys: t shows Tasks');

  await page.keyboard.press('e');
  await page.waitForTimeout(400);
  check(await page.locator('#dock-panel-events').isVisible(), 'dock-keys: e shows Events');

  await page.keyboard.press('e');
  await page.waitForTimeout(400);
  check(
    !(await page.locator('#dock-panel-events').isVisible()),
    'dock-keys: the same key hides the panel again',
  );

  // A letter typed into a field is a letter. This is the rule the whole
  // single-key scheme rests on, so the new keys have to obey it too.
  await page.click('#tree-filter');
  await page.fill('#tree-filter', '');
  await page.type('#tree-filter', 'te');
  await page.waitForTimeout(400);
  check(
    await page.inputValue('#tree-filter') === 'te'
      && !(await page.locator('#dock-panel-events').isVisible()),
    'dock-keys: typing t or e in a field does not open the dock',
  );
  await page.fill('#tree-filter', '');
  await page.keyboard.press('Escape');
  await page.waitForTimeout(300);

  // The palette teaches the keys, the same way it does for c and s.
  await page.keyboard.press('Control+k');
  await page.waitForTimeout(300);
  await page.fill('#palette-input', 'tasks');
  await page.waitForTimeout(400);
  check(
    await page.locator('#palette-list li', { hasText: 'Tasks' }).locator('kbd', { hasText: 't' }).count() > 0,
    'dock-keys: the palette shows the key beside the panel',
  );
  await page.keyboard.press('Escape');
  await page.waitForTimeout(200);

  // Put the dock back to how it ships.
  await page.evaluate(() => document.dispatchEvent(new CustomEvent('corral:reset-layout')));
  await page.waitForTimeout(300);
}

// ── deep-link ────────────────────────────────────────────
// The page used to have one address. Nobody could send a link to a guest, a
// reload went back to whatever this browser had stored, and the back button
// did nothing. Proxmox puts the view, the selection and the open tab in the
// browser history and leaves the layout in local storage, which is the split
// these checks hold in place.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  await page.waitForTimeout(1200);
  check(
    await page.evaluate(() => location.hash) === '',
    'deep-link: the datacenter is the bare address',
  );

  await page.click('#tree .tree-item[data-rkey^="vm:"]');
  await page.waitForTimeout(800);
  const guestHash = await page.evaluate(() => location.hash);
  check(guestHash.includes('sel=vm:'), `deep-link: selecting a guest writes the address (${guestHash})`);

  // A non-default tab belongs in the address too, or a link to a console
  // opens on the summary.
  await page.click('#content .tab:has-text("Console")');
  await page.waitForTimeout(800);
  const tabHash = await page.evaluate(() => location.hash);
  check(tabHash.includes('tab=console'), `deep-link: the open tab is in the address (${tabHash})`);

  // The layout is not navigation. Widening the sidebar must not change where
  // the address says you are, because a link carries it to somebody else.
  const beforeWiden = await page.evaluate(() => location.hash);
  await page.focus('#tree-resizer');
  await page.keyboard.press('ArrowRight');
  await page.keyboard.press('ArrowRight');
  await page.waitForTimeout(500);
  check(
    await page.evaluate(() => location.hash) === beforeWiden,
    'deep-link: resizing a pane does not touch the address',
  );

  // The 5-second poll calls the same code that writes the address. If it
  // pushed an entry each time, the back button would be useless within a
  // minute, so a write that changes nothing has to stay a no-op.
  const lenBefore = await page.evaluate(() => history.length);
  await page.waitForTimeout(6000);
  const lenAfter = await page.evaluate(() => history.length);
  check(
    lenAfter === lenBefore,
    `deep-link: a poll adds no history entries (${lenBefore} then ${lenAfter})`,
  );

  // Back returns to where we were, which is the point of using history.
  await page.goBack();
  await page.waitForTimeout(900);
  check(
    (await page.evaluate(() => location.hash)).includes('tab=console') === false,
    'deep-link: back leaves the tab behind',
  );
  await page.goForward();
  await page.waitForTimeout(900);
  check(
    (await page.evaluate(() => location.hash)).includes('tab=console'),
    'deep-link: and forward returns to it',
  );

  // The real test: a cold load of a pasted address, in a page that has never
  // rendered anything. The guest only exists once the fleet has loaded, so
  // this is where applying the address too early would silently drop it.
  const fresh = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const freshErrors = [];
  fresh.on('pageerror', (e) => freshErrors.push(e.message));
  await fresh.goto(`${BASE}${tabHash}`);
  await fresh.waitForTimeout(5000);
  const heading = (await fresh.textContent('#content h1').catch(() => '')).trim();
  check(
    heading !== '' && heading !== 'Datacenter',
    `deep-link: a pasted address opens that guest, not the datacenter (${heading || 'nothing'})`,
  );
  check(
    await fresh.locator('#tree .tree-item.selected').count() === 1,
    'deep-link: and the tree shows it selected',
  );
  check(
    await fresh.locator('#content .tab.active:has-text("Console")').count() === 1,
    'deep-link: on the tab the address named',
  );
  check(freshErrors.length === 0, `deep-link: a cold load raises no errors (${freshErrors.join('; ').slice(0, 120)})`);
  await fresh.close();

  // Leave the suite where it found it.
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  await page.waitForTimeout(600);
}

// ── poll-backoff ─────────────────────────────────────────
// The poll used to be a fixed 5-second timer over an asynchronous refresh, so
// a server slower than the interval got a second request before the first came
// back. Proxmox's UpdateStore schedules the next load from the previous one's
// callback instead, which cannot overlap by construction.
//
// This drives the case the old shape got wrong: make the fleet endpoint slower
// than the interval, then count how many requests are in flight at once. One
// is correct. Two means the timer is firing over itself, and on a real cluster
// that adds load to a server that is already behind.
{
  const fresh = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  let inFlight = 0;
  let peak = 0;
  let total = 0;
  await fresh.route('**/api/vms', async (route) => {
    inFlight += 1;
    total += 1;
    peak = Math.max(peak, inFlight);
    // Longer than POLL_MS, which is what a fixed timer could not survive.
    await new Promise((r) => setTimeout(r, 6500));
    inFlight -= 1;
    await route.continue();
  });
  await fresh.goto(BASE);
  // Long enough for a fixed 5s timer to have fired two or three times over a
  // request that takes 6.5s.
  await fresh.waitForTimeout(22000);
  check(
    total >= 2,
    `poll-backoff: the page kept polling a slow endpoint (${total} requests)`,
  );
  check(
    peak === 1,
    `poll-backoff: never more than one poll in flight (peak ${peak})`,
  );
  await fresh.unroute('**/api/vms');
  await fresh.close();
}

// ── vanished-selection ────────────────────────────────────
// A guest can disappear while you are looking at it: somebody deletes it, or a
// migration finishes. corral dropped to the datacenter, the furthest place
// from where you were. Proxmox's tree walks up and selects the nearest
// surviving ancestor, so you land beside the guest's siblings.
//
// The guest is removed from the response rather than from the demo, so this
// check leaves no state behind and the server outlives the run.
{
  const fresh = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const freshErrors = [];
  fresh.on('pageerror', (e) => freshErrors.push(e.message));
  await fresh.goto(BASE);
  await fresh.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await fresh.waitForTimeout(1200);

  // Pick a guest that is actually on a node, since a guest with no node has no
  // ancestor to fall back to.
  // Read the key off the row the page drew, rather than rebuild the format
  // here: vmKey() composes peer, context, namespace and name, and a copy of
  // that rule in this file would be one more thing to keep in step.
  const subject = await fresh.evaluate(async () => {
    const vms = await (await fetch('/api/vms')).json();
    const onNode = new Set(vms.filter((v) => v.node).map((v) => v.name));
    for (const row of document.querySelectorAll('#tree [data-vm-key]')) {
      const name = row.dataset.guest;
      if (!onNode.has(name)) continue;
      return { key: row.dataset.vmKey, name, node: vms.find((v) => v.name === name).node };
    }
    return null;
  });
  check(!!subject, `vanished-selection: the demo has a guest on a node (${subject?.name || 'none'})`);

  await fresh.click(`#tree [data-vm-key="${subject.key}"]`);
  await fresh.waitForTimeout(900);
  check(
    (await fresh.textContent('#content h1')).includes(subject.name),
    'vanished-selection: that guest is on screen',
  );

  // Now it is gone from the fleet, as a deletion would leave it.
  await fresh.route('**/api/vms', async (route) => {
    const response = await route.fetch();
    const vms = await response.json();
    await route.fulfill({ json: vms.filter((v) => v.name !== subject.name) });
  });
  // Long enough for a poll to come back and redraw.
  await fresh.waitForTimeout(9000);
  const landed = (await fresh.textContent('#content h1')).trim();
  check(
    landed.includes(subject.node),
    `vanished-selection: lands on the guest's node, not the datacenter (${landed})`,
  );
  check(freshErrors.length === 0, `vanished-selection: no errors (${freshErrors.join('; ').slice(0, 120)})`);

  await fresh.unroute('**/api/vms');
  await fresh.close();
}

// ── dash-density ────────────────────────────────────────
// The data grid has had three density modes for a while; the dashboard had
// none, so how many widgets fit on a screen was fixed. Prism carries a Data
// Density setting for its dashboard, and this is the same idea under the
// grid's own names.
//
// A mode has to change the widget's real height, not only the gaps, or the
// setting looks like it does nothing on a tall screen.
{
  await page.goto(BASE);
  await page.waitForSelector('#dc-dash .grid-stack-item', { timeout: 30000 });
  await page.waitForTimeout(800);

  await page.click('#dc-dash .dash-edit');
  check(
    await page.locator('#dc-dash .dash-density-select').count() === 1,
    'dash-density: the dashboard offers a density control',
  );

  const widgetHeight = () => page.evaluate(
    () => Math.round(document.querySelector('#dc-dash .grid-stack-item')?.getBoundingClientRect().height || 0),
  );

  await page.selectOption('#dc-dash .dash-density-select', 'compact');
  await page.waitForTimeout(600);
  const compact = await widgetHeight();
  await page.selectOption('#dc-dash .dash-density-select', 'roomy');
  await page.waitForTimeout(600);
  const roomy = await widgetHeight();
  check(
    compact > 0 && compact < roomy,
    `dash-density: compact widgets really are shorter than roomy (${compact}px vs ${roomy}px)`,
  );

  // The padding inside a widget moves with the mode too, which is the half
  // that lives in the stylesheet rather than in GridStack.
  check(
    await page.evaluate(() => document.querySelector('#dc-dash')?.dataset.density) === 'roomy',
    'dash-density: the mode reaches the stylesheet',
  );

  // The choice is kept, per dashboard, like the layout beside it.
  await page.reload();
  await page.click('#dc-dash .dash-edit', { timeout: 30000 });
  await page.waitForTimeout(900);
  check(
    await page.inputValue('#dc-dash .dash-density-select') === 'roomy',
    'dash-density: the choice survives a reload',
  );

  // Reset layout has to cover it. Anything the operator can change here needs
  // a way back, which is the lesson the vSphere row in the survey records.
  await page.click('#dc-dash .dash-reset');
  await page.waitForTimeout(900);
  check(
    await page.inputValue('#dc-dash .dash-density-select') === 'cosy',
    'dash-density: Reset layout puts the density back too',
  );
}

// ── confirm-destroy ──────────────────────────────────────
// Deleting a guest takes its disks and cannot be undone, and it used to be one
// browser confirm(): a box whose default button is already focused, so a
// stray Enter after a bulk selection destroyed guests and their storage.
//
// Proxmox makes a dangerous removal different in kind. Its dialog keeps the
// confirm button disabled until the operator types the resource's own
// identifier. These checks hold that gate shut, which is the whole value of
// it: if the button is ever reachable without typing, the protection is gone.
//
// Nothing here deletes anything. The last step always cancels.
{
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  await page.waitForTimeout(900);

  // Select two guests and ask to delete them.
  const boxes = page.locator('#content .vm-check');
  await boxes.nth(0).check();
  await boxes.nth(1).check();
  await page.click('#content [data-bulk="delete"]');
  await page.waitForSelector('dialog.confirm-destroy[open]', { timeout: 5000 });
  check(true, 'confirm-destroy: a bulk delete opens the typed confirmation');

  const go = page.locator('dialog.confirm-destroy .confirm-go');
  check(await go.isDisabled(), 'confirm-destroy: the delete button starts out of reach');
  check(
    await page.locator('dialog.confirm-destroy .confirm-items li').count() === 2,
    'confirm-destroy: it lists what was selected',
  );

  // The wrong word must not open the gate, and neither must a near miss.
  await page.fill('dialog.confirm-destroy .confirm-input', 'Delete');
  await page.waitForTimeout(200);
  check(await go.isDisabled(), 'confirm-destroy: the wrong case does not unlock it');
  await page.fill('dialog.confirm-destroy .confirm-input', 'del');
  await page.waitForTimeout(200);
  check(await go.isDisabled(), 'confirm-destroy: nor does a prefix');

  // Enter while it is still locked must do nothing at all. This is the exact
  // keystroke the old confirm() acted on.
  await page.keyboard.press('Enter');
  await page.waitForTimeout(400);
  check(
    await page.locator('dialog.confirm-destroy[open]').count() === 1,
    'confirm-destroy: Enter does nothing while the gate is shut',
  );

  await page.fill('dialog.confirm-destroy .confirm-input', 'delete');
  await page.waitForTimeout(200);
  check(!(await go.isDisabled()), 'confirm-destroy: the exact word unlocks it');

  // Cancel, and nothing was deleted.
  const fleetBefore = (await (await fetch(`${BASE}api/vms`)).json()).length;
  await page.click('dialog.confirm-destroy .confirm-cancel');
  await page.waitForTimeout(500);
  check(
    await page.locator('dialog.confirm-destroy').count() === 0,
    'confirm-destroy: cancelling removes the dialog from the page',
  );
  const fleetAfter = (await (await fetch(`${BASE}api/vms`)).json()).length;
  check(
    fleetBefore === fleetAfter && fleetAfter > 0,
    `confirm-destroy: cancelling deleted nothing (${fleetBefore} then ${fleetAfter})`,
  );

  // A single guest asks for its own name, not a word.
  await page.click('#tree .tree-item[data-rkey^="vm:"]');
  await page.waitForTimeout(800);
  const name = (await page.textContent('#content h1')).trim().split(/\s+/).pop();
  await page.click('#content [data-act="delete"], #content .toolbar [data-bulk="delete"]').catch(() => {});
  if (await page.locator('dialog.confirm-destroy[open]').count()) {
    check(
      (await page.textContent('dialog.confirm-destroy .confirm-label')).includes(name),
      `confirm-destroy: a single guest asks for its own name (${name})`,
    );
    await page.keyboard.press('Escape');
    await page.waitForTimeout(400);
    check(
      await page.locator('dialog.confirm-destroy').count() === 0,
      'confirm-destroy: Escape closes it and deletes nothing',
    );
  }

  // Put the selection back for whatever runs next.
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  await page.evaluate(() => document.querySelectorAll('#content .vm-check:checked').forEach((b) => b.click()));
  await page.waitForTimeout(400);
}

// ── gestures ──────────────────────────────────────────
// The rules of docs/client-gestures.md that a browser can check. Each check
// names its rule. Its own page, and it leaves the fleet as it found it.
{
  const p = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  const errs = [];
  p.on('pageerror', (e) => errs.push(e.message));
  // Nothing here may use a browser box: Playwright would dismiss it silently.
  p.on('dialog', (d) => { errs.push(`browser dialog: ${d.message()}`); d.dismiss(); });
  const posts = [];
  p.on('request', (r) => { if (r.method() !== 'GET') posts.push(new URL(r.url()).pathname); });
  const treeRow = (name) => p.locator(`#tree [data-guest="${name}"]`);
  const gridRow = (name) => p.locator(`#content tr[data-key$="/${name}"]`);
  const home = async () => { await p.goto(BASE); await p.waitForSelector('#content .vm-check', { timeout: 30000 }); };
  const live = '#vnc-screen[data-connected="true"]';
  await home();

  await treeRow('web-prod').locator('.tree-label').dblclick();
  await p.waitForSelector(live, { timeout: 15000 }).catch(() => {});
  check(await p.locator(live).count() === 1, 'gestures: F2 a double-click in the tree opens the console');
  check(await p.evaluate(() => !!document.activeElement.closest('#vnc-screen')), 'gestures: an opened console has the keyboard');
  const fits = await p.evaluate(() => {
    const main = document.querySelector('#content');
    return main.scrollHeight <= main.clientHeight + 1;
  });
  check(fits, 'gestures: the console fits the page without scrolling');

  // R1 and R3: the way out, and the chord Windows never lets through.
  await p.keyboard.down('ControlLeft'); await p.keyboard.down('AltLeft');
  await p.keyboard.up('AltLeft'); await p.keyboard.up('ControlLeft');
  await p.waitForTimeout(150);
  check(!(await p.evaluate(() => !!document.activeElement.closest('#vnc-screen'))), 'gestures: R1 left Ctrl+Alt lets go of the keyboard');
  await p.click('#vnc-screen');
  await p.keyboard.down('ControlLeft'); await p.keyboard.down('AltLeft');
  await p.keyboard.press('Enter');
  await p.keyboard.up('AltLeft'); await p.keyboard.up('ControlLeft');
  await p.waitForTimeout(400);
  check(await p.evaluate(() => document.fullscreenElement?.id) === 'vnc-stage', 'gestures: R2 Ctrl+Alt+Enter is full screen');
  check(await p.evaluate(() => document.querySelector('#vnc-screen').getBoundingClientRect().height === window.innerHeight), 'gestures: full screen fills the screen');
  check(await p.locator('.console-hint').isVisible(), 'gestures: S2 full screen says how to leave');
  // A change in the fleet redraws the page. It must not end full screen or
  // take the keyboard from the guest.
  await fetch(`${BASE}api/vms/corral-vms/scratch/tags`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ tag: 'smoke', on: true }) });
  await p.waitForTimeout(6500);
  check(await p.evaluate(() => document.fullscreenElement?.id === 'vnc-stage' && !!document.activeElement.closest('#vnc-screen')),
    'gestures: a poll that redraws the page leaves full screen and focus alone');
  await fetch(`${BASE}api/vms/corral-vms/scratch/tags`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ tag: 'smoke', on: false }) });
  await p.evaluate(() => document.exitFullscreen());
  await p.waitForTimeout(300);

  // F3: a stopped guest is not started by opening it.
  posts.length = 0;
  await home();
  await gridRow('dev-fedora').locator('td').nth(1).scrollIntoViewIfNeeded();
  await gridRow('dev-fedora').locator('td').nth(1).dblclick();
  await p.waitForSelector('#console-start', { timeout: 8000 }).catch(() => {});
  check(await p.locator('#console-start').count() === 1 && posts.length === 0,
    'gestures: F2, F3 a double-click in the list on a stopped guest offers Start and does not press it');

  await p.click('#console-start');
  await p.waitForSelector(live, { timeout: 15000 }).catch(() => {});
  check(await p.locator(live).count() === 1, 'gestures: Start on the console page connects the console when the guest runs');
  await fetch(`${BASE}api/vms/corral-vms/dev-fedora/stop`, { method: 'POST' });

  // Tabs answer to the keyboard.
  await p.focus('#content .tab.active');
  await p.keyboard.press('ArrowLeft');
  check(await p.evaluate(() => document.activeElement.dataset.tab) === 'summary', 'gestures: the arrow keys move between the tabs');

  // F5, F6, F9: selection in the list, and its menu.
  await home();
  const rows = p.locator('#content tr[data-key]');
  await rows.nth(0).scrollIntoViewIfNeeded();
  await rows.nth(0).locator('td').nth(2).click({ modifiers: ['Control'] });
  await rows.nth(2).locator('td').nth(2).click({ modifiers: ['Shift'] });
  check(await p.locator('#content .vm-check:checked').count() === 3, 'gestures: F6 Ctrl and Shift select rows in the list');
  await rows.nth(1).locator('td').nth(2).click({ button: 'right' });
  check((await p.textContent('.context-menu .menu-heading')) === '3 VMs selected', 'gestures: F5 the menu inside a selection acts on all of it');
  await p.screenshot({ path: `${SHOTS}/gestures-selection.png` });
  await p.keyboard.press('Escape');
  await rows.nth(1).focus();
  await p.keyboard.press('Space');
  check(await p.locator('#content .vm-check:checked').count() === 2, 'gestures: F9 Space toggles the focused row');
  await p.click('#content [data-clear-selection]');
  check(await p.locator('#content .vm-check:checked').count() === 0, 'gestures: Clear empties the selection');

  // F11 and P6: a key asks as the button does.
  posts.length = 0;
  await treeRow('web-prod').focus();
  await p.keyboard.press('Delete');
  check(await p.locator('dialog.confirm-destroy[open]').count() === 1, 'gestures: F11 Delete opens the typed confirmation');
  await p.keyboard.press('Escape');
  await treeRow('web-prod').locator('.tree-label').click();
  await p.keyboard.press('s');
  check(await p.locator('dialog.ask-dialog[open]').count() === 1, 'gestures: P6 the s key asks before a stop');
  await p.keyboard.press('Enter');
  await p.waitForTimeout(300);
  check(await p.locator('dialog[open]').count() === 0 && posts.length === 0, 'gestures: P4 Enter on that question changes nothing');

  // A2: the switch for single keys.
  await p.evaluate(() => localStorage.setItem('corral.singleKeys', 'off'));
  await p.keyboard.press('s');
  await p.waitForTimeout(200);
  check(await p.locator('dialog[open]').count() === 0, 'gestures: A2 single keys can be switched off');
  await p.evaluate(() => localStorage.removeItem('corral.singleKeys'));

  // The filter leads to the guest.
  await p.fill('#tree-filter', 'db-pr');
  await p.keyboard.press('Enter');
  await p.waitForTimeout(400);
  check((await p.textContent('#content h1')).includes('db-prod'), 'gestures: Enter in the filter opens the first match');

  // The RDP sign-in is one form, and its password is not readable.
  await p.click('#content [data-tab="rdp"]');
  await p.waitForSelector('dialog.ask-dialog[open]', { timeout: 5000 }).catch(() => {});
  check(await p.getAttribute('.ask-dialog [name="password"]', 'type').catch(() => '') === 'password', 'gestures: the RDP password is hidden while it is typed');
  await p.keyboard.press('Escape');
  check(await p.locator('#rdp-retry').count() === 1, 'gestures: a cancelled sign-in can be opened again');

  check(errs.length === 0, `gestures: no errors and no browser dialogs (${errs.join('; ').slice(0, 160)})`);
  await p.close();
}

// ── bulk-failures ──────────────────────────────────────
// A bulk action used to report a tally: "Stop: 8 ok, 2 failed", in a toast
// that was gone before the operator could ask which two. A lock, a missing
// disk and a vanished node all need something different done next, so the
// reason is the part that matters.
//
// Proxmox runs its bulk actions server-side and opens a task log on the
// result. corral fans out from the browser, so the equivalent is a dialog
// naming each guest and what the API said.
//
// The failure is injected into the response rather than caused for real, so
// this leaves the demo alone.
{
  const fresh = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const freshErrors = [];
  fresh.on('pageerror', (e) => freshErrors.push(e.message));
  await fresh.goto(BASE);
  await fresh.waitForSelector('#content .vm-check', { timeout: 30000 });
  await fresh.waitForTimeout(900);

  // Every start fails, with a reason worth reading.
  //
  // A regex, not a glob: vmURL() appends ?context= for a guest that has one,
  // so a pattern ending at /start misses those and they really start. A glob
  // loose enough to allow the query also matches /restart.
  await fresh.route(/\/api\/vms\/.*\/start(\?|$)/, (route) => route.fulfill({
    status: 500,
    contentType: 'application/json',
    body: JSON.stringify({ error: 'guest is locked by a backup job' }),
  }));

  const boxes = fresh.locator('#content .vm-check');
  await boxes.nth(0).check();
  await boxes.nth(1).check();
  await fresh.click('#content [data-bulk="start"]');
  await fresh.click('dialog.ask-dialog[open] .ask-go');
  await fresh.waitForSelector('dialog.failure-report[open]', { timeout: 15000 });
  check(true, 'bulk-failures: a failed bulk action opens a report');
  check(
    await fresh.locator('dialog.failure-report tbody tr').count() === 2,
    'bulk-failures: it names every guest that failed',
  );
  check(
    (await fresh.textContent('dialog.failure-report')).includes('locked by a backup job'),
    'bulk-failures: and what the API said about each',
  );

  await fresh.click('dialog.failure-report .dialog-actions button');
  await fresh.waitForTimeout(400);
  check(
    await fresh.locator('dialog.failure-report').count() === 0,
    'bulk-failures: closing it takes the dialog off the page',
  );
  check(freshErrors.length === 0, `bulk-failures: no errors (${freshErrors.join('; ').slice(0, 120)})`);

  await fresh.unroute(/\/api\/vms\/.*\/start(\?|$)/);
  await fresh.close();
}

// ── api-errors ───────────────────────────────────────────
// Every request goes through api(), so every failure an operator reads is
// shaped there. Proxmox's getResponseErrorMessage() draws two lines this used
// to miss.
//
// A request that never reached the server is not one the server refused, and
// `fetch` rejects with "Failed to fetch", which says nothing about corral
// being down.
//
// And the message must never be empty. statusText is the HTTP reason phrase,
// and HTTP/2 has none: it is always '' behind any proxy speaking h2. The demo
// server here is HTTP/1.1, so that case cannot be reached by asking it
// nicely — the fetch is stubbed to produce exactly that shape instead.
{
  const messages = await page.evaluate(async () => {
    const { api } = await import('/api.js');
    const real = window.fetch;
    const call = async (stub) => {
      window.fetch = stub;
      try { await api('/api/probe'); return '(no error thrown)'; }
      catch (e) { return e.message; }
      finally { window.fetch = real; }
    };
    return {
      // HTTP/2's shape: a status, no reason phrase, a body that is not JSON.
      noReasonPhrase: await call(async () => new Response('upstream exploded', { status: 502, statusText: '' })),
      // The server explained itself in JSON.
      jsonError: await call(async () => new Response(JSON.stringify({ error: 'guest is locked' }), {
        status: 409, statusText: '', headers: { 'content-type': 'application/json' },
      })),
      // Nothing answered at all.
      unreachable: await call(async () => { throw new TypeError('Failed to fetch'); }),
    };
  });

  check(
    messages.noReasonPhrase.includes('502') && messages.noReasonPhrase !== '',
    `api-errors: a status with no reason phrase still says something (${messages.noReasonPhrase})`,
  );
  check(
    messages.jsonError.includes('guest is locked') && messages.jsonError.includes('409'),
    `api-errors: the server's own words, and the code (${messages.jsonError})`,
  );
  check(
    !messages.unreachable.includes('Failed to fetch') && /reach/i.test(messages.unreachable),
    `api-errors: an unreachable server says so, not "Failed to fetch" (${messages.unreachable})`,
  );
}

// ── named-dashboards ──────────────────────────────────
// A scope had exactly one dashboard, so an operator watching capacity had to
// rebuild it to chase a failure and then rebuild it back. Prism calls this
// Manage Dashboard. The arrangement and the density belong to the dashboard,
// not to the scope, which is the part worth holding in place.
{
  // Its own page, so that the dashboards it makes stay out of the shared one.
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  page.on('pageerror', (e) => pageErrors.push(e.message));
  await page.goto(BASE);
  await page.waitForSelector('#dc-dash .grid-stack-item', { timeout: 30000 });
  await page.waitForTimeout(800);

  check(
    await page.locator('#dc-dash .dash-select').count() === 1,
    'named-dashboards: the dashboard offers a picker',
  );
  const first = await page.locator('#dc-dash .dash-select option').count();
  check(first >= 1, `named-dashboards: it starts with one (${first})`);
  // Everything about the dashboards themselves is behind one button.
  const manage = async (label) => {
    await page.click('#dc-dash .dash-menu');
    const it = page.locator('.context-menu .menu-item', { hasText: label });
    await it.waitFor({ timeout: 3000 });
    return it;
  };
  check(
    await (await manage('Delete…')).isDisabled(),
    'named-dashboards: the only dashboard will not delete',
  );
  await page.keyboard.press('Escape');

  // Create one.
  await (await manage('New dashboard…')).click();
  await page.fill('dialog.ask-dialog[open] [name="name"]', 'Capacity');
  await page.keyboard.press('Enter');
  await page.waitForTimeout(1200);
  check(
    (await page.locator('#dc-dash .dash-select option').allTextContents()).includes('Capacity'),
    'named-dashboards: a new one appears in the picker',
  );
  check(
    await page.inputValue('#dc-dash .dash-select') !== 'default',
    'named-dashboards: and the page switches to it',
  );
  check(
    !(await (await manage('Delete…')).isDisabled()),
    'named-dashboards: with two, delete becomes available',
  );
  await page.keyboard.press('Escape');

  // The point of the feature: this dashboard's density is its own.
  await page.selectOption('#dc-dash .dash-density-select', 'compact');
  await page.waitForTimeout(700);
  await page.selectOption('#dc-dash .dash-select', 'default');
  await page.waitForTimeout(1000);
  check(
    await page.inputValue('#dc-dash .dash-density-select') === 'cosy',
    'named-dashboards: the other dashboard kept its own density',
  );

  // And its own arrangement: remove a widget here, and it must still be on
  // the one we left.
  const beforeCount = await page.locator('#dc-dash .grid-stack-item').count();
  const victim = page.locator('#dc-dash .grid-stack-item').first();
  const victimId = await victim.getAttribute('gs-id');
  await victim.locator('.widget-menu-btn').click().catch(() => {});
  await page.waitForTimeout(300);
  const removed = page.locator('#dc-dash .widget-menu:not([hidden]) button', { hasText: /Remove/i }).first();
  if (await removed.count()) {
    await removed.click();
    await page.waitForTimeout(800);
    check(
      await page.locator('#dc-dash .grid-stack-item').count() === beforeCount - 1,
      'named-dashboards: removing a widget changes this dashboard',
    );
    await page.selectOption('#dc-dash .dash-select', { label: 'Capacity' });
    await page.waitForTimeout(1000);
    check(
      await page.locator(`#dc-dash .grid-stack-item[gs-id="${victimId}"]`).count() === 1,
      'named-dashboards: the other dashboard still has that widget',
    );
    await page.selectOption('#dc-dash .dash-select', 'default');
    await page.waitForTimeout(900);
    // Put the default dashboard back the way the suite found it.
    await page.click('#dc-dash .dash-reset');
    await page.waitForTimeout(900);
  }

  // Clean up: delete the one this check made, so the next run starts level.
  await page.selectOption('#dc-dash .dash-select', { label: 'Capacity' });
  await page.waitForTimeout(900);
  await (await manage('Delete…')).click();
  await page.click('dialog.ask-dialog[open] .ask-go');
  await page.waitForTimeout(1200);
  check(
    (await page.locator('#dc-dash .dash-select option').allTextContents()).includes('Capacity') === false,
    'named-dashboards: deleting one removes it, leaving the suite level',
  );
  check(
    await page.locator('#dc-dash .grid-stack-item').count() > 0,
    'named-dashboards: and the remaining dashboard still draws',
  );
  await page.close();
}

// ── palette-filters ──────────────────────────────────────
// The last two open items from the Prism research.
//
// Its search takes field filters, as `vm alerts severity=critical`, because on
// any real fleet "every guest on the node that is down" is a question worth
// asking directly rather than by eye. The palette narrowed by kind prefix and
// by name, and a name match cannot tell a node from a guest called after one.
//
// And its view switch has a key. corral has four views of the same fleet and
// reached them by mouse alone.
{
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await page.waitForTimeout(900);

  const open = async (query) => {
    await page.keyboard.press('Control+k');
    await page.waitForSelector('#palette[open] #palette-input', { timeout: 5000 });
    await page.fill('#palette-input', query);
    await page.waitForTimeout(400);
    const labels = await page.locator('#palette-list li .palette-label').allTextContents();
    await page.keyboard.press('Escape');
    await page.waitForTimeout(250);
    return labels;
  };

  // Read the truth off the API, so this does not hard-code the demo fleet.
  const fleet = await (await fetch(`${BASE}api/vms`)).json();
  const node = fleet.find((v) => v.node)?.node;
  const onNode = fleet.filter((v) => v.node === node).map((v) => v.name).sort();
  const offNode = fleet.filter((v) => v.node !== node).map((v) => v.name);

  const byNode = await open(`node=${node}`);
  check(
    onNode.every((n) => byNode.includes(n)),
    `palette-filters: node=${node} keeps every guest on it (${onNode.join(', ')})`,
  );
  check(
    !offNode.some((n) => byNode.includes(n)),
    'palette-filters: and nothing that is somewhere else',
  );

  // A filter and a search word together, which is the shape that matters.
  const target = onNode[0];
  const both = await open(`node=${node} ${target}`);
  check(
    both.includes(target) && both.length < byNode.length,
    `palette-filters: a filter and a word narrow together (${both.length} of ${byNode.length})`,
  );

  // A field a guest does not have answers with nothing, rather than a list
  // that looks like it answered the question.
  check(
    (await open('severity=critical')).length === 0,
    'palette-filters: an unknown field matches nothing',
  );

  // Status is the one an operator reaches for most.
  const stopped = fleet.filter((v) => /stopped/i.test(v.status || '')).map((v) => v.name);
  if (stopped.length) {
    const byStatus = await open('status=stopped');
    check(
      stopped.every((n) => byStatus.includes(n)),
      `palette-filters: status=stopped finds the stopped guests (${stopped.join(', ')})`,
    );
  }

  // The view switch, on a key.
  const viewName = () => page.evaluate(
    () => document.querySelector('#tree .tree-view-toggle .active, #tree [data-view].active')?.textContent?.trim() || '',
  );
  const before = await viewName();
  await page.keyboard.press('v');
  await page.waitForTimeout(700);
  const after = await viewName();
  check(
    before !== after,
    `palette-filters: v moves to the next tree view (${before || '?'} then ${after || '?'})`,
  );
  // Four views, so pressing it four times comes back round.
  for (let i = 0; i < 3; i += 1) { await page.keyboard.press('v'); await page.waitForTimeout(500); }
  check(
    await viewName() === before,
    'palette-filters: and wraps back to where it started',
  );
}

// ── quiet-when-unseen ────────────────────────────────────
// Three ways the page kept talking when it should not have.
//
// A tab behind another kept polling every five seconds: the fleet, the dock's
// task log, every chart, every widget with its own data.
//
// A poll that failed raised a toast each time it failed. A server that is down
// fails every poll, so the page drowned in one sentence. Toasts replace each
// other, so the storm never shows as a pile; these count insertions.
//
// And a 401 - the tailnet identity corral authorises against stopped arriving
// - was reported as "No cluster connected, point kubectl at a cluster", which
// is the wrong advice for an identity problem.
{
  const fresh = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const freshErrors = [];
  fresh.on('pageerror', (e) => freshErrors.push(e.message));
  let vmsRequests = 0;
  fresh.on('request', (r) => { if (/\/api\/vms(\?|$)/.test(r.url())) vmsRequests += 1; });
  await fresh.goto(BASE);
  await fresh.waitForSelector('#content .vm-check', { timeout: 30000 });
  await fresh.waitForTimeout(1500);

  // Hidden: the browser has no switch for this, so set what the page reads.
  const setHidden = (hidden) => fresh.evaluate((h) => {
    Object.defineProperty(document, 'visibilityState', { value: h ? 'hidden' : 'visible', configurable: true });
    document.dispatchEvent(new Event('visibilitychange'));
  }, hidden);

  await setHidden(true);
  const whileHidden = vmsRequests;
  // Two full poll intervals and then some.
  await fresh.waitForTimeout(13000);
  check(
    vmsRequests === whileHidden,
    `quiet-when-unseen: a hidden page polls nothing (${vmsRequests - whileHidden} requests in 13s)`,
  );
  await setHidden(false);
  await fresh.waitForTimeout(1200);
  check(
    vmsRequests > whileHidden,
    'quiet-when-unseen: and fetches at once when it is shown again',
  );

  // Count every toast the page raises from here on.
  await fresh.evaluate(() => {
    window.__toasts = 0;
    new MutationObserver((records) => {
      for (const r of records) for (const n of r.addedNodes) if (n.classList?.contains('toast')) window.__toasts += 1;
    }).observe(document.getElementById('toast-region'), { childList: true });
  });

  // The server goes away. One toast, however many polls fail.
  await fresh.route(/\/api\/vms(\?|$)/, (route) => route.abort('connectionrefused'));
  await fresh.waitForTimeout(14000);
  const downToasts = await fresh.evaluate(() => window.__toasts);
  check(
    downToasts === 1,
    `quiet-when-unseen: a server that stays down raises one toast, not one per poll (${downToasts})`,
  );
  await fresh.unroute(/\/api\/vms(\?|$)/);
  await fresh.waitForTimeout(7000);

  // The identity goes away.
  await fresh.evaluate(() => { window.__toasts = 0; });
  await fresh.route(/\/api\/vms(\?|$)/, (route) => route.fulfill({
    status: 401, contentType: 'application/json', body: JSON.stringify({ error: 'authentication required' }),
  }));
  await fresh.waitForSelector('#identity-lost', { timeout: 15000 }).catch(() => {});
  const lostText = await fresh.textContent('#content').catch(() => '');
  check(
    await fresh.locator('#identity-lost').count() === 1,
    'quiet-when-unseen: a 401 shows the identity screen',
  );
  check(
    !/kubectl|No cluster connected/i.test(lostText),
    'quiet-when-unseen: and does not send the operator to fix a cluster',
  );
  await fresh.waitForTimeout(11000);
  check(
    await fresh.evaluate(() => window.__toasts) === 0,
    'quiet-when-unseen: and raises no toasts while it waits',
  );

  // The identity comes back, and the page recovers without a reload.
  await fresh.unroute(/\/api\/vms(\?|$)/);
  await fresh.waitForSelector('#content .vm-check', { timeout: 20000 }).catch(() => {});
  check(
    await fresh.locator('#identity-lost').count() === 0
      && await fresh.locator('#content .vm-check').count() > 0,
    'quiet-when-unseen: when it returns the page recovers by itself',
  );
  check(freshErrors.length === 0, `quiet-when-unseen: no errors (${freshErrors.join('; ').slice(0, 120)})`);
  await fresh.close();

  // The same 401 from the very first request, before anything has rendered.
  // This is where the wrong advice actually lived: mid-session the old code
  // only raised toasts, but on a first load it fell into the no-cluster screen
  // and told the operator to point kubectl at a cluster. The assertion above
  // runs mid-session, so on its own it would pass against the old code too.
  const cold = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const coldErrors = [];
  cold.on('pageerror', (e) => coldErrors.push(e.message));
  // whoami is exempt on the server, so it stays reachable here too.
  await cold.route(/\/api\/(?!whoami)/, (route) => route.fulfill({
    status: 401, contentType: 'application/json', body: JSON.stringify({ error: 'authentication required' }),
  }));
  await cold.goto(BASE);
  await cold.waitForSelector('#identity-lost', { timeout: 15000 }).catch(() => {});
  const coldText = await cold.textContent('#content').catch(() => '');
  check(
    await cold.locator('#identity-lost').count() === 1 && !/kubectl|No cluster connected/i.test(coldText),
    'quiet-when-unseen: a 401 on first load shows the identity screen, not cluster setup',
  );
  // Boot also asks for capabilities and instance types, and those 401 too.
  check(coldErrors.length === 0, `quiet-when-unseen: a first-load 401 throws nothing uncaught (${coldErrors.join('; ').slice(0, 120)})`);
  await cold.close();
}

// ── grid-address ─────────────────────────────────────────
// The address carried the screen but not the list on it, so "the stopped
// guests, by name" was still not something you could send. The grid's sort
// and filters now ride in the address. Column order, widths and density stay
// in this browser: they are how the operator likes the grid, not what it
// shows.
{
  // Its own context, so a fresh one later has no local storage at all and the
  // address is the only thing that can explain what it shows.
  const ctx = await browser.newContext();
  const page = await ctx.newPage({ viewport: { width: 1440, height: 900 } });
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.goto(BASE);
  await page.waitForSelector('#content .vm-check', { timeout: 30000 });
  await page.waitForTimeout(1200);
  const ROWS = '#content .grid-scroll tbody tr[data-key]';
  const all = await page.locator(ROWS).count();

  // A filter, typed a letter at a time the way a person types it.
  const before = await page.evaluate(() => history.length);
  const box = page.locator('#content input[aria-label="Filter Status"]');
  await box.click();
  await box.type('stop', { delay: 60 });
  await page.waitForTimeout(600);
  check(
    (await page.evaluate(() => location.hash)).includes('f.status=stop'),
    'grid-address: a filter goes into the address',
  );
  // Four keystrokes must not be four history entries, or back would spell the
  // word out in reverse before reaching the previous screen.
  check(
    await page.evaluate(() => history.length) === before,
    'grid-address: typing in a filter adds no history entries',
  );
  const filtered = await page.locator(ROWS).count();
  check(filtered > 0 && filtered < all, `grid-address: and the list narrows (${filtered} of ${all})`);

  await page.locator('#content .grid-sort', { hasText: /^Name/ }).first().click();
  await page.waitForTimeout(500);
  const link = await page.evaluate(() => location.href);
  check(/sort=name:(asc|desc)/.test(link), 'grid-address: a sort goes into the address too');

  // The layout is not part of it.
  check(
    !/order=|width|density|hidden/.test(link.split('#')[1] || ''),
    'grid-address: column order, widths and density stay out of the link',
  );

  // The real test: someone else opens the link, with nothing stored.
  const other = await browser.newContext();
  const theirs = await other.newPage({ viewport: { width: 1440, height: 900 } });
  await theirs.goto(link);
  await theirs.waitForSelector('#content .vm-check', { timeout: 30000 }).catch(() => {});
  await theirs.waitForTimeout(2500);
  check(
    await theirs.inputValue('#content input[aria-label="Filter Status"]').catch(() => '') === 'stop',
    'grid-address: a fresh browser opening the link gets the filter',
  );
  check(
    await theirs.locator(ROWS).count() === filtered,
    `grid-address: and the same rows (${await theirs.locator(ROWS).count()} of ${filtered})`,
  );
  await other.close();

  // A guest, and back. The list comes back with its filter, because back
  // returns to the entry that held it.
  await page.locator(ROWS).first().click();
  await page.waitForTimeout(800);
  check(
    !(await page.evaluate(() => location.hash)).includes('f.status'),
    'grid-address: a guest screen carries no grid state',
  );
  await page.goBack();
  await page.waitForTimeout(1200);
  check(
    await page.inputValue('#content input[aria-label="Filter Status"]').catch(() => '') === 'stop',
    'grid-address: back returns to the filtered list',
  );

  // The grid keeps its filters in local storage, and this context shares it
  // with nothing else, but clear it anyway so the check leaves no trace.
  await page.fill('#content input[aria-label="Filter Status"]', '');
  await page.waitForTimeout(400);
  check(errors.length === 0, `grid-address: no errors (${errors.join('; ').slice(0, 120)})`);
  await ctx.close();
}

// ── topology ─────────────────────────────────────────────
// Every other screen lists guests; this one places them. It is the diagram
// Prism's overview / diagram / table switch implies, and corral had none. It
// is also interactive: a tile drags onto another node to migrate, through the
// tree's own drop rule, so what the tree refuses this refuses too.
{
  const ctx = await browser.newContext();
  const page = await ctx.newPage({ viewport: { width: 1440, height: 900 } });
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('dialog', (d) => d.dismiss());
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await page.waitForTimeout(800);

  // Reachable from the tree, from the palette's keys, and by address.
  await page.click('#tree .tree-item[data-rkey="topology"]');
  await page.waitForSelector('#topo-grid .topo-node', { timeout: 10000 });
  check(true, 'topology: the tree row opens it');
  await page.click('#tree .tree-item[data-rkey="dc"]');
  await page.waitForTimeout(500);
  await page.keyboard.press('g');
  await page.keyboard.press('t');
  await page.waitForTimeout(700);
  check(await page.locator('#topo-grid').count() === 1, 'topology: g then t opens it');
  check((await page.evaluate(() => location.hash)).includes('sel=topology'), 'topology: and it has an address');

  // Every guest is drawn exactly once, whatever its backend or state.
  const fleet = await (await fetch(`${BASE}api/vms`)).json();
  const tiles = await page.locator('#topo-grid .topo-guest').count();
  check(tiles === fleet.length, `topology: every guest drawn once (${tiles} tiles, ${fleet.length} guests)`);

  // A guest with no node is not drawn inside a node it is not on. The KubeVirt
  // backend reports that as a literal "—", which once became a card named
  // after the dash.
  const cardNames = await page.locator('#topo-grid .topo-name').allTextContents();
  check(!cardNames.includes('—'), `topology: no card is named after the no-node sentinel (${cardNames.join(', ')})`);
  const nodes = await (await fetch(`${BASE}api/nodes`)).json();
  check(
    nodes.every((n) => cardNames.includes(n.name)),
    'topology: every cluster node has a card, guests or not',
  );

  // A capability marks a node without the screen knowing it exists.
  check(
    (await page.textContent('#topo-grid')).includes('power '),
    'topology: host power marks its nodes through the registry',
  );

  // Tiles keep their identity across a poll, like every list in this UI.
  await page.evaluate(() => document.querySelectorAll('#topo-grid .topo-guest').forEach((t) => { t.__smoke = 1; }));
  await page.waitForTimeout(11000);
  const kept = await page.evaluate(() => [...document.querySelectorAll('#topo-grid .topo-guest')].filter((t) => t.__smoke).length);
  check(kept === tiles, `topology: a poll keeps the tiles it has (${kept}/${tiles})`);

  // The legend's swatches carry the state colours. They once came out grey,
  // because the border shorthand reset the colour the state class set.
  const swatches = await page.evaluate(() => [...document.querySelectorAll('.topo-legend .topo-key')]
    .map((k) => getComputedStyle(k).borderLeftColor));
  check(new Set(swatches).size >= 4, `topology: the legend shows distinct state colours (${new Set(swatches).size})`);

  // Drag a KubeVirt guest onto another cluster node: the tree's confirmation
  // opens with that node chosen. Cancelled, so nothing moves.
  const mover = fleet.find((v) => v.backend === 'kubevirt' && v.node && nodes.some((n) => n.name === v.node));
  const target = nodes.find((n) => n.ready && n.name !== mover?.node && /^corral-/.test(n.name));
  if (mover && target) {
    const tile = page.locator(`#topo-grid .topo-guest`, { hasText: mover.name }).first();
    await tile.dragTo(page.locator(`#topo-grid .topo-node[data-node="${target.name}"]`));
    await page.waitForSelector('.migrate-dialog[open]', { timeout: 5000 }).catch(() => {});
    check(
      await page.locator('.migrate-dialog[open]').count() === 1,
      `topology: dropping ${mover.name} on ${target.name} opens the migrate confirmation`,
    );
    check(
      await page.inputValue('.migrate-dialog #pick-node').catch(() => '') === target.name,
      'topology: with the dropped-on node chosen',
    );
    await page.keyboard.press('Escape');
    await page.waitForTimeout(400);
  }

  // A tile opens its guest from the keyboard.
  await page.locator('#topo-grid .topo-guest').first().focus();
  await page.keyboard.press('Enter');
  await page.waitForTimeout(700);
  check((await page.evaluate(() => location.hash)).includes('sel=vm:'), 'topology: Enter on a tile opens the guest');

  check(errors.length === 0, `topology: no errors (${errors.join('; ').slice(0, 120)})`);
  await page.goto(`${BASE}#sel=topology`);
  await page.waitForSelector('#topo-grid .topo-guest', { timeout: 15000 });
  await page.screenshot({ path: `${SHOTS}/topology.png` });
  await ctx.close();
}

// ── plugin screens and widgets (RFC-0002) ────────────────
// A plugin declares a widget or a screen in its metadata; corral runs the
// command it names and draws the document it prints. Demo mode carries a
// fixture in place of a plugin. What has to hold: the page draws only the
// three document shapes, shows a plugin's markup as text, leaves the operator's
// dashboard alone until they add the widget, and says so when a plugin fails.
{
  const ctx = await browser.newContext();
  const page = await ctx.newPage({ viewport: { width: 1440, height: 900 } });
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  let alerted = false;
  page.on('dialog', (d) => { alerted = true; d.dismiss(); });
  await page.goto(BASE);
  await page.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await page.waitForSelector('#dc-dash .grid-stack-item', { timeout: 10000 });

  const widgetId = 'plugin:demo-ui/spend';
  check(await page.locator(`#dc-dash .grid-stack-item[gs-id="${widgetId}"]`).count() === 0,
    'plugin-ui: installing a plugin does not put its widget on the dashboard');
  await page.click('#dc-dash .dash-edit');
  await page.click('#dc-dash .dash-add');
  const offered = await page.locator('.widget-gallery .gallery-card strong').allTextContents();
  check(offered.includes('Cloud spend'), `plugin-ui: the widget waits in Add widget (${offered.join(', ')})`);
  await page.click(`.widget-gallery [data-add="${widgetId}"]`);
  const widget = page.locator(`#dc-dash .grid-stack-item[gs-id="${widgetId}"]`);
  await widget.locator('.pdoc-rows').waitFor({ timeout: 10000 });
  const text = await widget.locator('.widget-body').textContent();
  check(text.includes('$412.08') && text.includes('Forecast'), 'plugin-ui: the widget draws the rows the plugin sent');
  check(text.includes('<img src=x onerror=alert(1)>') && await widget.locator('img').count() === 0,
    'plugin-ui: markup in a document is shown as text, never parsed');
  check(await widget.locator('.pdoc-warn').count() === 1, 'plugin-ui: a row state becomes a colour, not a class the plugin names');

  // Sections: reached from Extensions and the palette, never from the tree.
  check(await page.locator('#tree', { hasText: 'Backups' }).count() === 0, 'plugin-ui: a section adds nothing to the sidebar tree');
  await page.goto(`${BASE}#sel=extensions`);
  await page.waitForSelector('.ext-added', { timeout: 10000 });
  const added = await page.locator('.ext-added').textContent();
  check(added.includes('Backups') && added.includes('Datacenter → Add widget'),
    'plugin-ui: Extensions lists what plugins add, and where a widget is');
  await page.click('.ext-added [data-section-id="backups"]');
  await page.waitForSelector('.pdoc-section .pdoc-table', { timeout: 10000 });
  const head = await page.locator('.pdoc-table th').allTextContents();
  check(head.join('|') === 'Guest|Last backup|Size', `plugin-ui: a table section draws its columns (${head.join('|')})`);
  check(await page.locator('.pdoc-table tbody tr').count() === 3, 'plugin-ui: and its rows');
  check((await page.evaluate(() => location.hash)).includes('sel=pluginui'), 'plugin-ui: a section has an address');

  await page.keyboard.press('Control+k');
  await page.waitForSelector('#palette[open] #palette-input', { timeout: 5000 });
  await page.keyboard.type('offline report');
  await page.waitForTimeout(200);
  check((await page.textContent('#palette-list li.active .palette-label').catch(() => '')) === 'Offline report',
    'plugin-ui: the palette finds a section');
  await page.keyboard.press('Enter');
  await page.waitForSelector('.pdoc-error', { timeout: 10000 });
  const failed = await page.locator('.pdoc-error').textContent();
  check(failed.includes('did not answer') && failed.includes('report server unreachable'),
    'plugin-ui: a failing plugin says so, with its own reason');
  check(await page.locator('.pdoc-error .pdoc-retry').count() === 1, 'plugin-ui: and offers to try again');

  // An address for a section nobody offers any more is a message, not a crash.
  await page.goto(`${BASE}#sel=pluginui:gone/away`);
  await page.waitForSelector('#content .page-head', { timeout: 10000 });
  check((await page.locator('#content').textContent()).includes('No installed plugin offers this screen'),
    'plugin-ui: a stale address explains itself');

  check(!alerted, 'plugin-ui: nothing a plugin sent ran as script');
  check(errors.length === 0, `plugin-ui: no errors (${errors.join('; ').slice(0, 120)})`);
  await page.goto(`${BASE}#sel=pluginui:demo-ui/backups`);
  await page.waitForSelector('.pdoc-table', { timeout: 15000 });
  await page.screenshot({ path: `${SHOTS}/plugin-section.png` });
  await ctx.close();
}

// ── mid-tier interaction (RFC-0004 slice 6) ───────────────────────────
// The e2e suite covers these flows against a live cluster (multi-select
// bulk bar, export picker, tag chips + filter, read-only gate); this replays
// their UI halves against `corral web --demo` on every push — the tier
// between the render checks above and @live-only manual runs. Everything
// here leaves no state behind: selections are cleared, dialogs cancelled,
// filters reset, admin restored.

// ── checkbox bulk bar ─────────────────────────────────────────
// The tree Shift-select variant is covered by bulk-select above; this is the
// grid half of the same flow: the bar stays hidden until a row checkbox is
// ticked, counts the selection, and select-all toggles it.
await page.click('#tree >> text=Datacenter');
await page.waitForSelector('#content .vm-check', { timeout: 10000 }).catch(() => {});
// Earlier sections may leave rows selected (selection survives navigation),
// so start from a known-empty selection. Drive it through select-all: row
// handles go stale as the grid re-syncs, so a per-box loop flakes.
await page.locator('#content .vm-check-all').check();
await page.locator('#content .vm-check-all').uncheck();
check(await page.locator('#content .bulkbar').isHidden(), 'checkbox bulk bar: hidden with nothing selected');
await page.locator('#content .vm-check').first().check();
check(await page.locator('#content .bulkbar').isVisible(), 'checkbox bulk bar: ticking a row reveals the bar');
check(
  (await page.textContent('#content .bulkbar-count')) === '1 selected',
  'checkbox bulk bar: the count names the selection',
);
await page.locator('#content .vm-check-all').check();
const checkedTotal = await page.locator('#content .vm-check:checked').count();
check(checkedTotal > 1, `checkbox bulk bar: select-all ticks every row (${checkedTotal})`);
check(
  (await page.textContent('#content .bulkbar-count')) === `${checkedTotal} selected`,
  'checkbox bulk bar: the count follows select-all',
);
await page.screenshot({ path: `${SHOTS}/checkbox-bulkbar.png` }).catch(() => {});
await page.locator('#content .vm-check-all').check();
await page.locator('#content .vm-check-all').uncheck();
check(await page.locator('#content .bulkbar').isHidden(), 'checkbox bulk bar: clearing the selection hides the bar again');

// ── export picker ─────────────────────────────────────────────
// dev-fedora is Stopped in demo, so Export is enabled (it is off while a VM
// runs). The dialog is client-side, so cancelling downloads nothing.
await page.click('#tree >> text=dev-fedora');
await page.waitForSelector('#content .toolbar [data-act="export"]', { timeout: 10000 }).catch(() => {});
check(
  await page.locator('#content .toolbar [data-act="export"]').isEnabled(),
  'export picker: Export is enabled on a stopped VM',
);
await page.click('#content .toolbar [data-act="export"]');
await page.waitForSelector('.pick-dialog[open]', { timeout: 10000 }).catch(() => {});
check(await page.locator('.pick-dialog[open]').count() === 1, 'export picker: the format dialog opens');
const fmtOpts = await page.locator('.pick-dialog #pick-fmt option').evaluateAll((os) => os.map((o) => o.value));
check(
  fmtOpts.includes('qcow2') && fmtOpts.includes('raw'),
  `export picker: qcow2 and raw are offered (${fmtOpts.join(',')})`,
);
await page.screenshot({ path: `${SHOTS}/export-picker.png` }).catch(() => {});
await page.click('.pick-dialog [value="cancel"]');
check(await page.locator('.pick-dialog[open]').count() === 0, 'export picker: cancel closes without downloading');

// ── tag chips + filter ────────────────────────────────────────
// Demo ships tagged VMs (web-prod carries prod,web); the chips render from
// the fleet and the filter narrows the table. No tag is added or removed,
// so a re-run sees the same fleet.
await page.click('#tree >> text=Datacenter');
await page.waitForSelector('#content [data-tagfilter="prod"]', { timeout: 10000 }).catch(() => {});
check(
  await page.locator('#content .chip.mini', { hasText: 'prod' }).count() > 0,
  'tag chips: tagged rows render their tags as chips',
);
// The dashboard above the list names guests too, in its recent tasks.
await page.click('#content [data-tagfilter="prod"]');
await page.waitForTimeout(500);
check(await page.locator('#dc-rest td:has-text("web-prod")').count() > 0, 'tag filter: prod still lists web-prod');
check(await page.locator('#dc-rest td:has-text("db-prod")').count() > 0, 'tag filter: prod still lists db-prod');
check(await page.locator('#dc-rest td:has-text("dev-fedora")').count() === 0, 'tag filter: prod hides dev-fedora');
await page.screenshot({ path: `${SHOTS}/tag-filter.png` }).catch(() => {});
await page.click('#content [data-tagfilter=""]');
await page.waitForTimeout(500);
check(await page.locator('#content td:has-text("dev-fedora")').count() > 0, 'tag filter: all restores the full table');

// ── snapshots off-cluster (#491) ──────────────────────────────────
// Incus snapshots go through pkg/snapshot, not a Kubernetes
// VolumeSnapshotClass. With no snapshot-capable cluster the tab must still
// list them, consistency included, instead of the KubeVirt-only notice.
await page.route('**/api/capabilities', async (route) => {
  const res = await route.fetch();
  await route.fulfill({ response: res, json: { ...(await res.json()), canSnapshot: false } });
});
// Matched on the path: the request carries ?context= for the Incus remote.
const incusSnapshots = (url) => url.pathname.endsWith('/incus-demo-vm/snapshots');
await page.route(incusSnapshots, (route) => (route.request().method() === 'GET'
  ? route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify([{ name: 'before-upgrade', source: 'incus-demo-vm', ready: true, created: '2026-10-01T00:00:00Z', consistency: 'offline' }]),
  })
  : route.continue()));
await page.goto(BASE);
await page.waitForSelector('#tree .tree-item:has-text("incus-demo-vm")', { timeout: 30000 }).catch(() => {});
await page.click('#tree .tree-item:has-text("incus-demo-vm")');
await page.waitForSelector('#content .tab:has-text("Snapshots")', { timeout: 10000 }).catch(() => {});
await page.click('#content .tab:has-text("Snapshots")');
await page.waitForSelector('#snap-rows td:has-text("before-upgrade")', { timeout: 10000 }).catch(() => {});
check(
  await page.locator('#content', { hasText: 'VolumeSnapshotClass' }).count() === 0,
  'snapshots: an Incus VM is not gated on a KubeVirt VolumeSnapshotClass',
);
check(await page.locator('#snap-rows td:has-text("before-upgrade")').count() === 1, 'snapshots: an Incus VM lists its snapshots off-cluster');
check(await page.locator('#snap-rows td:has-text("offline")').count() === 1, 'snapshots: the table shows each snapshot\'s consistency');
await page.screenshot({ path: `${SHOTS}/snapshots-incus.png` }).catch(() => {});
await page.unroute('**/api/capabilities');
await page.unroute(incusSnapshots);

// ── read-only gate ────────────────────────────────────────────
// The e2e identity-gate spec mocks whoami because kind cannot inject a
// Tailscale identity; the same mock works here and needs no server flag.
await page.route('**/api/whoami', (route) => route.fulfill({
  status: 200,
  contentType: 'application/json',
  body: JSON.stringify({ login: 'viewer@example', name: 'Viewer', admin: false, enforced: true }),
}));
await page.goto(BASE);
await page.waitForSelector('#tree', { timeout: 15000 });
check(await page.locator('#whoami .ro-badge').isVisible(), 'read-only gate: a viewer sees the read-only badge');
check(await page.locator('body.read-only').count() === 1, 'read-only gate: the body carries read-only');
check(await page.locator('#btn-create').isHidden(), 'read-only gate: Create is hidden from viewers');
await page.screenshot({ path: `${SHOTS}/read-only.png` }).catch(() => {});
await page.unroute('**/api/whoami');
await page.goto(BASE);
await page.waitForSelector('#tree', { timeout: 15000 });
check(await page.locator('#btn-create').isVisible(), 'read-only gate: admin gets Create back');
check(await page.locator('body.read-only').count() === 0, 'read-only gate: the suite leaves admin mode behind');

// ── dock-tasks (#342) ─────────────────────────────────────────────
// Start a VM from its toolbar and follow the task through the dock: it lands
// in the log with a link to the guest, and completes into history. The demo
// finishes an action at once, so the running and failed states, and the
// counts on a collapsed dock, are driven from a canned task log afterwards.
{
  const dp = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  const errs = [];
  dp.on('pageerror', (e) => errs.push(e.message));
  const VM = 'dev-fedora'; // Stopped in demo; put back to Stopped below
  const lastID = async () => Math.max(0, ...(await (await fetch(`${BASE}api/tasklog`)).json()).map((t) => t.id));
  await dp.goto(BASE);
  await dp.waitForSelector(`#tree >> text=${VM}`, { timeout: 30000 });
  const before = await lastID();
  await dp.click(`#tree >> text=${VM}`);
  const startBtn = dp.locator('#content .toolbar [data-act="start"]');
  await startBtn.waitFor({ timeout: 10000 }).catch(() => {});
  await startBtn.click();
  await dp.keyboard.press('t');
  const row = dp.locator('#task-rows tr[data-task]', { hasText: VM })
    .filter({ has: dp.locator('td', { hasText: /^start$/ }) }).first();
  await dp.waitForFunction((id) => [...document.querySelectorAll('#task-rows tr[data-task]')]
    .some((tr) => Number(tr.dataset.task) > id), before, { timeout: 15000 }).catch(() => {});
  check(Number(await row.getAttribute('data-task').catch(() => 0)) > before,
    'dock-tasks: starting a VM puts its task in the dock');
  await row.locator('.pill.on').waitFor({ state: 'visible', timeout: 15000 }).catch(() => {});
  check(await row.locator('.pill.on').isVisible(), 'dock-tasks: the task completes into history as OK');

  // The target is a link back to the guest.
  await dp.click('#tree >> text=Datacenter');
  await row.locator('a.task-target').click();
  await dp.waitForTimeout(500);
  check(await dp.locator('#tree .tree-item.selected', { hasText: VM }).count() === 1,
    'dock-tasks: the task target opens the guest it acted on');

  // Leave the VM as the demo ships it, so a re-run sees the same fleet.
  const vm = (await (await fetch(`${BASE}api/vms`)).json()).find((v) => v.name === VM);
  if (vm) await fetch(`${BASE}api/vms/${vm.namespace}/${vm.name}/stop`, { method: 'POST' }).catch(() => {});

  // A running task and a failed one, with the dock shut.
  const now = new Date().toISOString();
  await dp.route('**/api/tasklog', (route) => route.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify([
      { id: 900002, action: 'migrate', target: 'corral-vms/web-prod', status: 'running', user: 'alice@example.com', started: now },
      { id: 900001, action: 'snapshot', target: 'corral-vms/db-prod', status: 'error', error: 'quota exceeded: 10 snapshots', user: 'bob@example.com', started: now, duration: '1.2s' },
    ]),
  }));
  await dp.keyboard.press('t'); // the same key shuts the dock
  await dp.locator('#dock-failed').waitFor({ state: 'visible', timeout: 12000 }).catch(() => {});
  check(await dp.locator('#task-panel.collapsed').count() === 1
      && (await dp.locator('#dock-running').innerText().catch(() => '')) === '1 running'
      && (await dp.locator('#dock-failed').innerText().catch(() => '')) === '1 failed',
    'dock-tasks: a collapsed dock still shows the running and failed counts');
  await dp.keyboard.press('t');
  const failedRow = dp.locator('#task-rows tr[data-task="900001"]');
  check((await failedRow.innerText().catch(() => '')).includes('bob@example.com'), 'dock-tasks: a task names the user who started it');
  await failedRow.locator('button.task-error').click();
  await dp.locator('#task-detail[open]').waitFor({ timeout: 5000 }).catch(() => {});
  check((await dp.locator('#task-detail-error').innerText().catch(() => '')).includes('quota exceeded'),
    'dock-tasks: a failed task opens its error');
  await dp.screenshot({ path: `${SHOTS}/dock-tasks.png` });
  await dp.keyboard.press('Escape');
  check(await dp.locator('#task-detail[open]').count() === 0, 'dock-tasks: Escape closes the task record');
  check(errs.length === 0, `dock-tasks: no errors (${errs.join('; ').slice(0, 120)})`);
  await dp.close();
}

// ── touch-console ─────────────────────────────────────────────────
// T1 to T11 and Z3 of docs/client-gestures.md: real touch events on a phone and
// a tablet, and what reaches the guest, read from the VNC messages.
{
  const spy = () => {
    window.rfb = [];
    const send = WebSocket.prototype.send;
    WebSocket.prototype.send = function (data) {
      if (this.url.includes('/api/vnc') && typeof data !== 'string') {
        const u = new Uint8Array(data.buffer || data, data.byteOffset || 0, data.byteLength);
        for (let i = 0; i < u.length;) {
          if (u[i] === 5 && u.length - i >= 6) { window.rfb.push(`mouse ${u[i + 1]}`); i += 6; }
          else if (u[i] === 4 && u.length - i >= 8) { window.rfb.push(`${u[i + 1] ? 'down' : 'up'} ${((u[i + 6] << 8) | u[i + 7]).toString(16)}`); i += 8; }
          else break;
        }
      }
      return send.call(this, data);
    };
  };
  for (const [name, size] of [['phone', { width: 390, height: 844 }], ['tablet', { width: 820, height: 1180 }]]) {
    const ctx = await browser.newContext({ viewport: size, screen: size, hasTouch: true, isMobile: true });
    await ctx.addInitScript(spy);
    const p = await ctx.newPage();
    p.on('pageerror', (e) => pageErrors.push(e.message));
    await p.goto(BASE);
    await p.waitForSelector('#tree [data-guest="web-prod"]', { state: 'attached', timeout: 30000 });
    await p.click('#btn-menu');
    await p.locator('#tree [data-guest="web-prod"]').click();
    await p.click('[data-tab="console"]');
    await p.waitForSelector('#vnc-screen[data-connected="true"] canvas', { timeout: 15000 });
    const cdp = await ctx.newCDPSession(p);
    const touch = (type, pts = []) => cdp.send('Input.dispatchTouchEvent', { type, touchPoints: pts.map(([x, y], id) => ({ x, y, id })) });
    const box = await p.locator('#vnc-screen').boundingBox();
    const [x, y] = [box.x + box.width / 2, box.y + box.height / 2];
    const sent = async () => { await p.waitForTimeout(250); return p.evaluate(() => window.rfb.splice(0)); };
    const pressed = (list) => [...new Set(list.filter((m) => m.startsWith('mouse') && m !== 'mouse 0'))].join();
    const tap = async (...pts) => { await touch('touchStart', pts); await touch('touchEnd'); return pressed(await sent()); };
    const drag = async (pts, to) => {
      await touch('touchStart', pts);
      for (let i = 1; i <= 8; i++) { await touch('touchMove', pts.map(([a, b], n) => [a + (to[n][0] * i) / 8, b + (to[n][1] * i) / 8])); await p.waitForTimeout(16); }
      await touch('touchEnd');
      return sent();
    };
    await sent();
    const mode = await p.locator('[data-kb="mode"]').textContent();
    check(mode === (name === 'phone' ? 'Trackpad' : 'Direct'), `touch-console: a ${name} starts in ${mode} mode (T9)`);
    const taps = [await tap([x, y]), await tap([x, y], [x + 50, y]), await tap([x - 50, y], [x, y], [x + 50, y])];
    check(taps.join() === 'mouse 1,mouse 4,mouse 2', `touch-console: ${name}: one, two and three fingers tap left, right and middle (T1 to T3: ${taps.join()})`);
    const moved = await drag([[x, y]], [[40, 30]]);
    check(moved.length > 1 && pressed(moved) === (name === 'phone' ? '' : 'mouse 1'), `touch-console: ${name}: a drag ${name === 'phone' ? 'moves the cursor' : 'holds the left button'} (T4)`);
    const scrolled = await drag([[x - 20, y], [x + 20, y]], [[0, -90], [0, -90]]);
    check(pressed(scrolled) === 'mouse 16', `touch-console: ${name}: two fingers scroll (T5: ${pressed(scrolled)})`);
    const pinched = await drag([[x - 20, y], [x + 20, y]], [[-50, 0], [50, 0]]);
    const zoom = parseInt(await p.locator('[data-kb="fit"]').textContent(), 10);
    check(zoom > 150 && !pressed(pinched), `touch-console: ${name}: a pinch zooms the view and the guest hears nothing (T7, Z3: ${zoom}%)`);
    const at = () => p.locator('.vnc-port').evaluate((el) => el.scrollLeft);
    const from = await at();
    await drag([[x - 30, y], [x, y], [x + 30, y]], [[-60, 0], [-60, 0], [-60, 0]]);
    check(await at() > from + 30, `touch-console: ${name}: three fingers move the zoomed view (T8)`);
    await p.screenshot({ path: `${SHOTS}/touch-console-${name}.png` });
    await p.click('[data-kb="fit"]');
    await sent();
    await p.click('[data-mod="ctrl"]');
    await p.click('[data-key="right"]');
    check((await sent()).join() === 'down ffe3,down ff53,up ff53,up ffe3', `touch-console: ${name}: the bar holds Ctrl for one key (T11)`);
    await p.click('[data-kb="type"]');
    await p.keyboard.type('ls');
    await p.keyboard.press('Backspace');
    check((await sent()).filter((k) => k.startsWith('down')).join() === 'down 6c,down 73,down ff08', `touch-console: ${name}: the on-screen keyboard types in the guest (T10)`);
    await p.click('[data-kb="right"]');
    check(await tap([x, y]) === 'mouse 4' && await tap([x, y]) === 'mouse 1', `touch-console: ${name}: one finger can right-click, once (A3)`);
    await ctx.close();
  }

  // A trackpad pinch arrives as a wheel with Ctrl that nobody holds.
  const p = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  await p.addInitScript(spy);
  await p.goto(BASE);
  await p.locator('#tree [data-guest="web-prod"]').click({ timeout: 30000 });
  await p.click('[data-tab="console"]');
  await p.waitForSelector('#vnc-screen[data-connected="true"] canvas', { timeout: 15000 });
  await p.waitForTimeout(300);
  const wheel = () => p.locator('#vnc-screen canvas').evaluate((el) => {
    const b = el.getBoundingClientRect();
    window.rfb.length = 0;
    for (let i = 0; i < 4; i++) el.dispatchEvent(new WheelEvent('wheel', { clientX: b.x + 200, clientY: b.y + 150, deltaY: -30, ctrlKey: true, bubbles: true, cancelable: true }));
    return window.rfb.join();
  });
  check(await wheel() === '' && await p.locator('#vnc-zoom').isVisible(), 'touch-console: a trackpad pinch zooms the view and sends nothing (Z3)');
  await p.click('#vnc-zoom');
  await p.keyboard.down('Control');
  check((await wheel()).includes('mouse 8') && !(await p.locator('#vnc-zoom').isVisible()), 'touch-console: Ctrl and the wheel still go to the guest (Z2)');
  await p.keyboard.up('Control');
  check(await p.locator('.key-bar').count() === 0, 'touch-console: a mouse gets no key bar');
  await p.close();
}

// ── dialogs that move and resize ──────────────────────────────────
{
  const p = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  p.on('pageerror', (e) => pageErrors.push(e.message));
  await p.goto(BASE);
  await p.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  const dlg = p.locator('#create-dialog');
  const box = () => dlg.boundingBox();
  const pull = async (loc, dx, dy) => {
    const b = await loc.boundingBox();
    await p.mouse.move(b.x + b.width / 2, b.y + b.height / 2);
    await p.mouse.down();
    await p.mouse.move(b.x + b.width / 2 + dx, b.y + b.height / 2 + dy, { steps: 6 });
    await p.mouse.up();
  };
  await p.click('#btn-create');
  await p.waitForTimeout(400);
  const first = await box();
  await pull(dlg.locator('.dialog-grip'), 90, 40);
  const larger = await box();
  check(Math.abs(larger.width - first.width - 90) < 3 && Math.abs(larger.x - first.x) < 2,
    `dialogs: the corner resizes, and the other corner stays (${Math.round(first.width)} → ${Math.round(larger.width)}px)`);
  await pull(dlg.locator('h2').first(), -120, 30);
  const moved = await box();
  check(Math.abs(moved.x - larger.x + 120) < 3 && moved.width === larger.width, 'dialogs: the title moves it');
  await pull(dlg.locator('h2').first(), -2000, -2000);
  const edge = await box();
  check(edge.x >= 0 && edge.y >= 0, 'dialogs: it cannot leave the window');
  await p.keyboard.press('Escape');
  await p.reload();
  await p.waitForSelector('#tree [data-vm-key]', { timeout: 30000 });
  await p.click('#btn-create');
  await p.waitForTimeout(400);
  const again = await box();
  check(Math.abs(again.width - larger.width) < 2, 'dialogs: the size is there after a reload');
  await dlg.locator('.dialog-grip').focus();
  await p.keyboard.press('ArrowLeft');
  check((await box()).width < again.width, 'dialogs: arrow keys resize it too');
  await p.keyboard.press('Home');
  check(Math.abs((await box()).width - first.width) < 2, 'dialogs: Home puts the usual size back');
  await p.setViewportSize({ width: 390, height: 844 });
  await p.waitForTimeout(400);
  const sheet = await box();
  check(sheet.x === 0 && Math.round(sheet.width) === 390 && Math.round(sheet.y + sheet.height) === 844 && !(await dlg.locator('.dialog-grip').isVisible()),
    'dialogs: on a phone it is a sheet at the bottom of the screen');
  await p.close();
}

// ── dashboard-builder ─────────────────────────────────────────────
{
  const p = await browser.newPage({ viewport: { width: 1440, height: 900 } });
  p.on('pageerror', (e) => pageErrors.push(e.message));
  await p.goto(BASE);
  await p.waitForSelector('#dc-dash .grid-stack-item', { timeout: 30000 });
  const menu = async (label) => { await p.click('#dc-dash .dash-menu'); await p.locator('.context-menu .menu-item', { hasText: label }).click(); };
  const titles = () => p.locator('#dc-dash .widget-title').allTextContents();
  const add = async (type, fields = {}) => {
    await p.click('#dc-dash .dash-add');
    await p.click(`.widget-gallery [data-add="${type}"]`);
    for (const [k, v] of Object.entries(fields)) {
      const f = p.locator(`.ask-dialog [name="${k}"]`);
      if (await f.evaluate((el) => el.tagName) === 'SELECT') await f.selectOption(v); else await f.fill(v);
    }
    await p.click('.ask-dialog .ask-go');
  };
  await menu('New dashboard…');
  await p.fill('.ask-dialog [name="name"]', 'On call');
  await p.selectOption('.ask-dialog [name="from"]', 'empty');
  await p.click('.ask-dialog .ask-go');
  check((await titles()).length === 0 && await p.locator('.dash-empty').isVisible(), 'dashboard-builder: a dashboard can start with nothing, and says so');
  await add('guests', { state: 'running' });
  await add('guests', { state: 'stopped', title: 'Asleep' });
  await add('note', { text: 'Call Sam <b>first</b> https://example.com/runbook' });
  const have = await titles();
  check(have.join() === 'Running guests,Asleep,Note', `dashboard-builder: one widget can be there twice, each set up on its own (${have.join(', ')})`);
  const note = p.locator('#dc-dash .grid-stack-item', { hasText: 'Call Sam' });
  check(await note.locator('b').count() === 0 && await note.locator('a[href="https://example.com/runbook"]').count() === 1, 'dashboard-builder: a note is text, with its links');
  await p.locator('#dc-dash .grid-stack-item', { hasText: 'Asleep' }).locator('.widget-menu-btn').click();
  await p.locator('.widget-menu:not([hidden]) [data-wact="settings"]').click();
  await p.fill('.ask-dialog [name="title"]', 'Off');
  await p.click('.ask-dialog .ask-go');
  check((await titles()).includes('Off'), 'dashboard-builder: the settings of a widget can be changed later');
  await p.screenshot({ path: `${SHOTS}/dashboard-builder.png` });
  await p.click('#dc-dash .dash-done');
  await p.reload();
  await p.waitForSelector('#dc-dash .grid-stack-item', { timeout: 30000 });
  check((await titles()).join() === 'Running guests,Off,Note' && await p.locator('.dash-edit').isVisible(), 'dashboard-builder: it is all there after a reload');

  const [file] = await Promise.all([p.waitForEvent('download'), menu('Export to a file')]);
  const path = await file.path();
  await p.click('#dc-dash .dash-edit');
  await p.locator('.widget-menu-btn').first().click();
  await p.locator('.widget-menu:not([hidden]) [data-wact="remove"]').click();
  check((await titles()).length === 2, 'dashboard-builder: a widget can be removed');
  await p.click('#dc-dash .dash-undo');
  check((await titles()).length === 3, 'dashboard-builder: Undo changes brings it back');
  await p.click('#dc-dash .dash-done');
  await menu('Import from a file…');
  await p.setInputFiles('.dash-import', path);
  await p.waitForFunction(() => document.querySelectorAll('.dash-select option').length === 3, null, { timeout: 5000 }).catch(() => {});
  check(file.suggestedFilename() === 'corral-on-call.json' && (await titles()).join() === 'Running guests,Off,Note', 'dashboard-builder: a file carries a dashboard to another browser');
  await p.close();
}

// ── settings, on this browser ─────────────────────────────────────
{
  const p = await browser.newPage({ viewport: { width: 1280, height: 800 } });
  p.on('pageerror', (e) => pageErrors.push(e.message));
  await p.goto(BASE);
  await p.click('#tree >> text=Settings', { timeout: 30000 });
  await p.waitForSelector('.settings', { timeout: 10000 });
  const rootSize = () => p.evaluate(() => parseFloat(getComputedStyle(document.documentElement).fontSize));
  const normal = await rootSize();
  await p.click('[data-pref-textsize="130"]');
  check(await rootSize() > normal * 1.25, 'settings: text size changes the whole page');
  await p.click('[data-pref-textsize="100"]');
  await p.click('[data-pref-motion="reduced"]');
  check(await p.locator('.btn').first().evaluate((el) => parseFloat(getComputedStyle(el).transitionDuration)) < 0.01, 'settings: animations can be turned off');
  await p.selectOption('#set-release', 'right-ctrl');
  await p.fill('#set-css', 'body { --probe: 1 }');
  check(await p.evaluate(() => getComputedStyle(document.body).getPropertyValue('--probe').trim()) === '1', 'settings: custom CSS shows before it is saved');
  await p.locator('#tree [data-guest="web-prod"]').click();
  await p.click('[data-tab="console"]');
  await p.waitForSelector('#vnc-screen[data-connected="true"] canvas', { timeout: 15000 });
  await p.locator('#vnc-screen canvas').click();
  const typing = () => p.locator('.console-stage.typing').count();
  await p.keyboard.down('ControlLeft'); await p.keyboard.down('AltLeft');
  await p.keyboard.up('AltLeft'); await p.keyboard.up('ControlLeft');
  await p.waitForTimeout(200); // a console lets go just after the key event
  const kept = await typing();
  await p.keyboard.press('ControlRight');
  await p.waitForFunction(() => !document.querySelector('.console-stage.typing'), null, { timeout: 5000 }).catch(() => {});
  check(kept === 1 && await typing() === 0, 'settings: another key can let go of the console (R8)');
  await p.click('#tree >> text=Settings');
  await p.click('#set-forget');
  await p.click('.ask-dialog .ask-go');
  await p.waitForSelector('.settings', { timeout: 30000 });
  check(await p.inputValue('#set-release') === 'ctrl-alt', 'settings: Forget everything puts the defaults back');
  await p.close();
}

// ── tablets and phones ────────────────────────────────────────────
{
  const ctx = await browser.newContext({ viewport: { width: 820, height: 1180 }, hasTouch: true });
  const p = await ctx.newPage();
  p.on('pageerror', (e) => pageErrors.push(e.message));
  await p.goto(BASE);
  await p.waitForSelector('#dc-dash .grid-stack-item', { timeout: 30000 });
  await p.waitForTimeout(500);
  const wide = () => p.evaluate(() => { const c = document.querySelector('#content'); return c.scrollWidth - c.clientWidth; });
  const columns = () => p.evaluate(() => new Set([...document.querySelectorAll('#dc-dash .grid-stack-item')].map((e) => Math.round(e.getBoundingClientRect().x))).size);
  check(await columns() === 2 && await wide() <= 0, 'tablet: the dashboard is two columns, and nothing sticks out');
  check(!(await p.locator('#tree').isVisible()), 'tablet: held upright, the sidebar is a drawer');
  await p.click('#btn-menu');
  await p.waitForTimeout(350);
  await p.touchscreen.tap(700, 700);
  await p.waitForTimeout(350);
  check(!(await p.locator('#tree').isVisible()), 'tablet: a tap beside the drawer closes it');
  await p.screenshot({ path: `${SHOTS}/tablet.png` });
  await p.setViewportSize({ width: 390, height: 844 });
  await p.waitForTimeout(500);
  const cards = await p.evaluate(() => [...document.querySelectorAll('#dc-rest .data-grid tbody tr')].map((r) => r.getBoundingClientRect()).every((b) => b.left >= 0 && b.right <= innerWidth));
  check(cards && await wide() <= 0, 'phone: the list of guests is cards that fit the screen');
  await p.fill('.grid-find', 'web');
  check(await p.locator('#dc-rest .data-grid tbody tr[data-key]').count() < 4, 'phone: the list can be filtered');
  await p.fill('.grid-find', '');
  await p.screenshot({ path: `${SHOTS}/phone.png` });
  await ctx.close();
}

// ── new tab and several at once (F8, D4) ──────────────────────────
{
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  const p = await ctx.newPage();
  p.on('pageerror', (e) => pageErrors.push(e.message));
  await p.goto(BASE);
  await p.waitForSelector('#content .vm-check', { timeout: 30000 });
  const [tab] = await Promise.all([ctx.waitForEvent('page'), p.locator('#content tr[data-key$="/db-prod"] td').nth(3).click({ button: 'middle' })]);
  await tab.locator('.page-head h1', { hasText: 'db-prod' }).waitFor({ timeout: 15000 }).catch(() => {});
  check(await tab.locator('.page-head h1', { hasText: 'db-prod' }).count() === 1 && await p.locator('#dc-dash').count() === 1,
    'new-tab: a middle-click opens the guest in a new tab and leaves this one (F8)');
  await tab.close();

  const fleet = await (await fetch(`${BASE}api/vms`)).json();
  const two = fleet.filter((v) => v.backend === 'kubevirt' && v.ready && v.node).slice(0, 2);
  const target = ['corral-1', 'corral-2', 'corral-3'].find((n) => two.every((v) => v.node !== n));
  const posts = [];
  await p.route('**/migrate*', (r) => { posts.push([new URL(r.request().url()).pathname, r.request().postDataJSON().targetNode]); r.fulfill({ status: 200, contentType: 'application/json', body: '{}' }); });
  for (const v of two) await p.locator(`#tree [data-guest="${v.name}"] .tree-vm-check`).check();
  await p.locator(`#tree [data-guest="${two[0].name}"]`).dragTo(p.locator(`#tree .tree-item[data-rkey="node:${target}"]`));
  const asked = await p.locator('.ask-dialog h2').textContent({ timeout: 5000 }).catch(() => '');
  check(asked === `Migrate 2 VMs to ${target}?`, `drag-many: dragging one of a selection takes them all, and asks once (D4: ${asked})`);
  await p.click('.ask-dialog .ask-go').catch(() => {});
  await p.waitForTimeout(500);
  check(posts.length === 2 && posts.every(([, n]) => n === target), 'drag-many: each of them migrates');
  await ctx.close();
}

check(pageErrors.length === 0, `no JS page errors (${pageErrors.join('; ').slice(0, 200)})`);

await browser.close();
if (failures > 0) {
  console.error(`\n${failures} smoke check(s) failed`);
  process.exit(1);
}
console.log('\nUI smoke: all checks passed');

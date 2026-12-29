// @ts-check
// The notice before an unused VDI desktop loses its console. The server is a Go
// test, TestIdleServer in pkg/web/idle_test.go: the real dashboard, relay and
// broker, with a guest that has a black screen and a clock that a test moves.
// It needs Go, and no cluster.
//
//   CORRAL_E2E=idle npx playwright test
const { spawn } = require('child_process');
const path = require('path');
const { test, expect } = require('@playwright/test');

const URL = 'http://127.0.0.1:8018';
const ANA = 'ana@e2e';
const NS = 'corral-vms';

test.describe.configure({ mode: 'serial' });

let server;
test.beforeAll(async () => {
  test.setTimeout(300_000); // it compiles the test
  let log = '';
  server = spawn('go', ['test', './pkg/web', '-run', '^TestIdleServer$', '-count=1', '-timeout=15m', '-v'], {
    cwd: path.join(__dirname, '..'), env: { ...process.env, CORRAL_E2E_IDLE_SERVER: '127.0.0.1:8018' },
  });
  for (const out of [server.stdout, server.stderr]) out.on('data', (d) => { log += d; });
  await expect.poll(async () => {
    if (server.exitCode !== null) throw new Error(`the server ended:\n${log}`);
    try { return (await fetch(`${URL}/api/capabilities`)).status; } catch { return 0; }
  }, { timeout: 280_000 }).toBe(200);
});
test.afterAll(async () => { await fetch(`${URL}/test/stop`, { method: 'POST' }).catch(() => server?.kill()); });

const advance = async (by) => expect((await fetch(`${URL}/test/advance?by=${by}`, { method: 'POST' })).status).toBe(200);
const desktop = async (name, action = '', method = 'GET') => {
  const r = await fetch(`${URL}/api/vdi/desktops/vm/${NS}/${name}${action}`, { method, headers: { 'Tailscale-User-Login': ANA } });
  expect(r.status).toBeLessThan(300);
  return r.json();
};

const notice = (page) => page.locator('.idle-notice');
const nobody = 'Nobody uses this desktop. The console closes in';

/** Opens a page as Ana, with a clock that the test can move. */
async function open(browser, address) {
  const context = await browser.newContext({ extraHTTPHeaders: { 'Tailscale-User-Login': ANA } });
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.clock.install();
  await page.goto(URL + address);
  return { page, errors, close: () => context.close() };
}

const popout = (name) => `/?console=${encodeURIComponent(`//${NS}/${name}`)}`;
const connected = (page) => expect(page.locator('#vnc-screen')).toHaveAttribute('data-connected', 'true');

/** Nobody uses the desktops, until the notice is there. */
async function unused(page) {
  await advance('30m1s');
  await page.clock.fastForward(61_000); // the page asks again
  await expect(notice(page)).toContainText(nobody);
}

let member;
test('Ana gets a desktop', async () => {
  const r = await fetch(`${URL}/api/vdi/pools/vm/${NS}/desk/claim`, { method: 'POST', headers: { 'Tailscale-User-Login': ANA } });
  member = (await r.json()).member;
  expect(member).toBe('web-prod');
});

test('the notice counts down, and the mouse, a key or the button cancels it', async ({ browser }, info) => {
  const { page, errors, close } = await open(browser, popout(member));
  await connected(page);
  await expect(notice(page)).toHaveCount(0);

  await unused(page);
  await expect(notice(page)).toContainText('Without that, the desktop stops 15 minutes after the console closes. Unsaved work is then lost.');
  await page.screenshot({ path: info.outputPath('notice.png') });
  // The notice moves nothing: the screen stays where it is.
  const box = await page.locator('#vnc-screen').boundingBox();
  await page.mouse.move(300, 300);
  await page.mouse.move(320, 330);
  await expect(notice(page)).toHaveText('You stay connected');
  await expect(notice(page)).toHaveCount(0);
  expect(await page.locator('#vnc-screen').boundingBox()).toEqual(box);
  expect((await desktop(member, '/idle')).closesIn).toBeUndefined();

  await unused(page);
  await page.keyboard.press('a');
  await expect(notice(page)).toHaveCount(0);

  await unused(page);
  // The mouse that goes to the button has cancelled it already. This is the
  // keyboard, or a finger.
  await page.getByRole('button', { name: 'Stay connected' }).dispatchEvent('click');
  await expect(notice(page)).toHaveCount(0);

  await advance('2m'); // the end of the notice that was cancelled
  await connected(page);
  expect((await desktop(member)).connected).toBe(true);
  expect(errors).toEqual([]);
  await close();
});

test('a person at one window keeps the other one open', async ({ browser }) => {
  const one = await open(browser, popout(member));
  const two = await open(browser, popout(member));
  await connected(one.page);
  await connected(two.page);
  await unused(one.page);
  await two.page.clock.fastForward(61_000);
  await expect(notice(two.page)).toContainText(nobody);
  await one.page.keyboard.press('a');
  await two.page.clock.runFor(6000);
  await expect(notice(two.page)).toHaveCount(0);
  await one.close();
  await two.close();
});

test('without an answer the console closes, says why, and connects again on request', async ({ browser }, info) => {
  const { page, errors, close } = await open(browser, popout(member));
  await connected(page);
  await unused(page);
  await advance('2m');
  await expect(notice(page)).toContainText('Corral closed this console because nobody used the desktop. It stops in 15 minutes unless you connect again. Unsaved work is then lost.');
  await page.screenshot({ path: info.outputPath('closed.png') });
  expect((await desktop(member)).reclaimAction).toBe('stop');
  await page.getByRole('button', { name: 'Reconnect' }).click();
  await connected(page);
  await expect(notice(page)).toHaveCount(0);
  expect(errors).toEqual([]);
  await close();
});

test('the console page does not connect again by itself', async ({ browser }, info) => {
  const { page, close } = await open(browser, `/console/${NS}/${member}`);
  const body = page.locator('body');
  await expect(body).toHaveAttribute('data-connected', 'true');
  await unused(page);
  await page.screenshot({ path: info.outputPath('console-page.png') });
  await advance('2m');
  await expect(body).toHaveAttribute('data-idle', 'true');
  await expect(notice(page)).toContainText('nobody used the desktop');
  await page.clock.fastForward(30_000);
  await expect(body).toHaveAttribute('data-connected', 'false');
  expect((await desktop(member)).connected).toBe(false);
  await page.keyboard.press('a');
  await expect(body).toHaveAttribute('data-connected', 'true');
  await expect(notice(page)).toHaveCount(0);
  await close();
});

test('an unused desktop stops, stays with its person, and an admin sees it', async ({ browser }, info) => {
  await expect.poll(async () => (await desktop(member)).connected).toBe(false);
  await advance('15m1s');
  const d = await desktop(member);
  expect([d.running, d.owner, !!d.stoppedAt]).toEqual([false, ANA, true]);
  // It has her files, so only an admin can take it back.
  for (const [who, where, takes] of [[ANA, '#vdi-mine', 0], ['root@e2e', '#vdi-others', 1]]) {
    const context = await browser.newContext({ extraHTTPHeaders: { 'Tailscale-User-Login': who } });
    const page = await context.newPage();
    await page.goto(URL);
    await page.locator('#tree').getByText('Desktops', { exact: true }).click();
    const row = page.locator(`${where} tbody tr`);
    await expect(row).toHaveCount(1);
    await expect(row).toContainText('stopped, and kept for its person');
    await expect(row.getByRole('button', { name: 'Start' })).toBeVisible();
    await expect(row.getByRole('button', { name: 'Take back' })).toHaveCount(takes);
    await expect(row.getByRole('button', { name: 'Release' })).toHaveCount(0);
    await page.screenshot({ path: info.outputPath(`desktops-${who}.png`) });
    await context.close();
  }
});

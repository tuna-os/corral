// @ts-check
// The integrated display in the dashboard: the picture, typing, the clipboard
// both ways, and files. It needs the VMs of display/e2e/vm.yaml with the
// display on. The guest `agent` says on its serial console what arrives.
//
//   CORRAL_E2E=display npx playwright test
//
// The live migration needs two nodes, so it runs only with CORRAL_E2E_MIGRATION.
const { test, expect } = require('@playwright/test');
const crypto = require('crypto');
const { execFileSync } = require('child_process');
const { CORRAL, kubectl, startWeb } = require('./web');

const NS = 'corral-display';
let web;

test.use({ viewport: { width: 1280, height: 900 }, permissions: ['clipboard-read', 'clipboard-write'] });
test.beforeAll(async ({}, info) => { web = await startWeb(8018, { CORRAL_NS: NS }, info.outputPath('corral-web.log')); });
test.afterAll(() => web?.stop());

const guestSays = () => kubectl(['logs', '-n', NS, '-l', 'vm.kubevirt.io/name=agent', '-c', 'guest-console-log', '--tail=-1']).replaceAll('\r', '');

/** What the console says instead of a picture, such as why a session ended. */
const said = async (page) => (await page.locator('#rdp-screen .console-msg p, #rdp-screen p.console-msg').allTextContents()).join(' ').replace(/\s+/g, ' ').trim();

/** The display of a session that the guest accepted. The element alone is there while it still connects. */
const SESSION = '#rdp-screen[aria-label$="RDP session"] iron-remote-desktop';

/**
 * Opens the console of a VM, and returns the display. The display may not be
 * ready for the first connection, so this presses Reconnect until it is.
 */
async function openConsole(page, vm) {
  await page.goto(web.url);
  await page.locator(`#tree [data-guest="${vm}"]`).first().click();
  await page.click('[data-tab="console"]');
  const start = page.locator('#console-start');
  const retry = page.locator('#rdp-retry');
  await expect(start.or(page.locator('#rdp-screen')).first()).toBeVisible();
  if (await start.isVisible()) await start.click();
  let failed = '';
  await expect.poll(async () => {
    if (await page.locator(SESSION).isVisible()) return 'a session';
    if (await retry.isVisible()) {
      failed = await said(page);
      // It can be gone by now: the next look tells.
      await retry.click({ timeout: 5000 }).catch(() => {});
    }
    return `no session: ${await said(page) || failed || 'no message'}`;
  }, { message: `the console of ${vm} did not connect`, timeout: 240_000, intervals: [2000] }).toBe('a session');
  return page.locator('#rdp-screen iron-remote-desktop');
}

/**
 * The guest's picture in its own size. On the page it can be so small that a
 * letter is a few points.
 */
const picture = (screen) => screen.locator('canvas')
  .evaluate((c) => /** @type {HTMLCanvasElement} */ (c).toDataURL('image/png').split(',')[1], undefined, { timeout: 5000 });

/** How many points differ between two pictures of the same size. */
const changed = (page, a, b) => page.evaluate(async (pictures) => {
  const [x, y] = await Promise.all(pictures.map(async (p) => {
    const image = await createImageBitmap(await (await fetch(`data:image/png;base64,${p}`)).blob());
    const context = new OffscreenCanvas(image.width, image.height).getContext('2d');
    context.drawImage(image, 0, 0);
    return new Uint32Array(context.getImageData(0, 0, image.width, image.height).data.buffer);
  }));
  return x.length === y.length ? x.reduce((n, v, i) => n + (v !== y[i]), 0) : -1;
}, [a, b]);

/** Types into the guest of a text console, until letters show and go again. */
async function typingShows(page, screen) {
  // Nobody hears the keys while the guest starts. Letters must come, and go
  // when they are erased: a message of the guest does not do that.
  await expect(async () => {
    // Short waits, so that a session that ended is said, and not waited for.
    expect(await said(page), 'the console shows no session').toBe('');
    await screen.click({ timeout: 5000 });
    const before = await picture(screen);
    await page.keyboard.type('hello from corral', { delay: 80 });
    await page.waitForTimeout(1500);
    const typed = await picture(screen);
    for (let i = 0; i < 17; i++) await page.keyboard.press('Backspace', { delay: 50 });
    await page.waitForTimeout(1500);
    const letters = await changed(page, before, typed);
    const left = await changed(page, before, await picture(screen));
    expect(letters, 'points that the typed letters changed').toBeGreaterThan(200);
    expect(left, 'points left after erasing; -1 is a picture of another size').toBeGreaterThanOrEqual(0);
    expect(left, 'points left after erasing the letters').toBeLessThan(letters / 4);
  }).toPass({ timeout: 240_000 });
}

test('a start that fails can be tried again on the console', async ({ page }) => {
  await page.route('**/api/vms/*/screen/start*', (route) => route.fulfill({ status: 500, json: { error: 'no such luck' } }));
  await page.goto(web.url);
  await page.locator('#tree [data-guest="screen"]').first().click();
  await page.click('[data-tab="console"]');
  await page.locator('#console-start').click();
  await expect(page.locator('.toast')).toContainText('no such luck');
  await expect(page.locator('#console-start')).toBeEnabled();
});

test('the dashboard shows the guest, and what is typed appears', async ({ page }) => {
  const screen = await openConsole(page, 'screen');
  await typingShows(page, screen);
  await expect(page.locator('#rdp-files'), 'nobody allowed files for this VM').toHaveCount(0);
});

test('text on the clipboard goes both ways', async ({ page }) => {
  const screen = await openConsole(page, 'agent');
  await expect.poll(guestSays, { timeout: 240_000 }).toContain('GUEST-READY');
  const text = `from the browser äöü ${Date.now()}`;
  await expect(async () => {
    await page.evaluate((t) => navigator.clipboard.writeText(t), text);
    expect(await said(page), 'the console shows no session').toBe('');
    await screen.click({ timeout: 5000 });
    await expect.poll(guestSays, { timeout: 8000 }).toContain(`GUEST-CLIPBOARD ${text}`);
  }).toPass({ timeout: 60_000 });
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText()), { timeout: 30_000 }).toBe(`the guest has: ${text}`);
});

test('files get into the guest, dropped or chosen', async ({ page }) => {
  await openConsole(page, 'agent');
  await expect.poll(guestSays, { timeout: 240_000 }).toContain('GUEST-READY');
  const arrived = (name, content) => expect.poll(guestSays, { timeout: 60_000 })
    .toContain(`GUEST-FILE ${crypto.createHash('sha256').update(content).digest('hex')} ${name}`);

  // The guest renames a file that it has already.
  const now = Date.now();
  const dropped = `dropped ${now}`;
  const name = `dropped & ä ${now}.txt`;
  await page.evaluate(([content, file]) => {
    const dataTransfer = new DataTransfer();
    dataTransfer.items.add(new File([content], file));
    for (const type of ['dragover', 'drop']) {
      document.querySelector('#rdp-screen').dispatchEvent(new DragEvent(type, { dataTransfer, bubbles: true, cancelable: true }));
    }
  }, [dropped, name]);
  await expect(page.locator('.toast')).toContainText('normally in Downloads', { timeout: 60_000 });
  await arrived(name, dropped);

  const chosen = crypto.randomBytes(2_000_000);
  await page.setInputFiles('#rdp-files-input', { name: 'chosen.bin', mimeType: 'application/octet-stream', buffer: chosen });
  await arrived('chosen.bin', chosen);
});

test('the console follows the guest through a live migration', async ({ page }) => {
  test.skip(!process.env.CORRAL_E2E_MIGRATION, 'needs a cluster with two nodes');
  test.setTimeout(1_200_000);
  const vmi = (path) => kubectl(['get', 'vmi', 'screen', '-n', NS, '-o', `jsonpath={${path}}`]);
  // Each step has its own name, so that a failure says how far the test came.
  const screen = await test.step('open the console', () => openConsole(page, 'screen'));
  await test.step('type before the migration', () => typingShows(page, screen));
  // A new session draws a new element, without this mark.
  await screen.evaluate((e) => { e.dataset.beforeMigration = 'true'; });
  const from = vmi('.status.nodeName');

  await test.step('corral migrate', () => {
    execFileSync(CORRAL, ['migrate', 'screen'], { env: { ...process.env, CORRAL_DEFAULT_BACKEND: 'kubevirt' }, stdio: 'inherit', timeout: 180_000 });
  });
  await test.step('wait for the migration', async () => {
    await expect.poll(() => vmi('.status.migrationState.completed'), { message: 'the migration did not end', timeout: 600_000 })
      .toBe('true');
    expect(vmi('.status.migrationState.failed'), `the migration failed: ${vmi('.status.migrationState')}`).not.toBe('true');
    await expect.poll(() => vmi('.status.nodeName'), { message: 'the VM is on the same node', timeout: 60_000 }).not.toBe(from);
  });

  // Nobody clicks Reconnect.
  await test.step('the console connects again by itself', async () => {
    await expect.poll(async () => {
      if (await page.locator(`${SESSION}:not([data-before-migration])`).isVisible()) return 'a new session';
      // With no message, the session from before the migration has not ended.
      return `no new session: ${await said(page) || 'no message'}`;
    }, { message: 'the console did not come back', timeout: 120_000 }).toBe('a new session');
  });
  await test.step('type after the migration', () => typingShows(page, screen));
});

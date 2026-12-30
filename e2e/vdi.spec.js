// @ts-check
// Two people get desktops from one pool in the dashboard, each in a browser of
// their own. It starts its own `corral web` with the VDI broker, because the
// broker needs to know who asks. scripts/e2e-vdi.sh tests the same broker over
// HTTP, with the limits and the upgrade that no page shows.
//
//   CORRAL_E2E=vdi npx playwright test
const { test, expect } = require('@playwright/test');
const { kubectl, startWeb } = require('./web');

const NS = process.env.CORRAL_NS || 'corral-vms';
const IMAGE = process.env.E2E_CONTAINERDISK || 'quay.io/kubevirt/cirros-container-disk-demo:latest';
const POOL = 'e2ebrowser';
const MEMBERS = [`${POOL}-1`, `${POOL}-2`];
// A pool that nobody uses here: the page says what it gives each person.
const GIFTS = 'e2egifts';
// A pool where each person has a home disk.
const HOMES = 'e2efiles';
// What the desktops of both pools are made from again, after a release.
const GOLDEN = 'e2ebrowser-golden';
const NEXT = 'e2ebrowser-golden-2';
const ANA = 'ana@e2e';
const BEN = 'ben@e2e';
const ROOT = 'root@e2e';

test.describe.configure({ mode: 'serial' });

let web;
/** @type {Record<string, import('@playwright/test').Page>} */
const pages = {};

const lease = (member, path) => kubectl(['get', 'lease', `corral-vdi-${member}`, '-n', NS, '--ignore-not-found', '-o', `jsonpath=${path}`]);
const holder = (member) => lease(member, '{.spec.holderIdentity}');
const strategy = (member) => kubectl(['get', 'vm', member, '-n', NS, '-o', 'jsonpath={.spec.runStrategy}']);
const uid = (member) => kubectl(['get', 'vm', member, '-n', NS, '-o', 'jsonpath={.metadata.uid}']);
const mine = (page) => page.locator('#vdi-mine tbody tr');
const poolRow = (page, pool = POOL) => page.locator('#vdi-pools tbody tr', { hasText: pool });
const heldBy = (who, members = MEMBERS) => members.find((m) => holder(m) === who) || '';
const HOME_MEMBERS = [`${HOMES}-1`, `${HOMES}-2`];

/** Opens the Desktops page as it is now. */
async function desktops(page) {
  await page.goto(web.url);
  await page.locator('#tree').getByText('Desktops', { exact: true }).click();
  await expect(poolRow(page)).toBeVisible();
}

const clean = () => {
  kubectl(['delete', 'vm', '-n', NS, '-l', `corral.dev/vdi-pool=${POOL}`, '--ignore-not-found', '--timeout=170s']);
  kubectl(['delete', 'configmap', `corral-vdi-pool-${GIFTS}`, '-n', NS, '--ignore-not-found']);
  kubectl(['delete', 'vm', `${GIFTS}-1`, `${GIFTS}-2`, GOLDEN, NEXT, '-n', NS, '--ignore-not-found', '--timeout=60s']);
  kubectl(['delete', 'vm', '-n', NS, '-l', `corral.dev/vdi-pool=${HOMES}`, '--ignore-not-found', '--timeout=170s']);
  kubectl(['delete', 'lease', '-n', NS, '--ignore-not-found', ...[...MEMBERS, ...HOME_MEMBERS].map((m) => `corral-vdi-${m}`)]);
  kubectl(['delete', 'pvc', '-n', NS, '-l', `corral.dev/vdi-home-pool=${HOMES}`, '--ignore-not-found', '--timeout=60s']);
};

test.beforeAll(async ({ browser }, info) => {
  clean();
  kubectl(['apply', '-f', '-'], JSON.stringify({
    apiVersion: 'v1',
    kind: 'List',
    items: [
      { name: GOLDEN, namespace: NS },
      { name: NEXT, namespace: NS },
      ...MEMBERS.map((name) => ({
        name, namespace: NS, labels: { 'corral.dev/vdi-pool': POOL, 'corral.dev/vdi-mode': 'ephemeral' }, annotations: { 'corral.dev/vdi-golden': GOLDEN },
      })),
      ...HOME_MEMBERS.map((name) => ({
        name, namespace: NS, labels: { 'corral.dev/vdi-pool': HOMES, 'corral.dev/vdi-mode': 'ephemeral' },
        annotations: { 'corral.dev/vdi-home': '{"size":"64Mi"}', 'corral.dev/vdi-golden': GOLDEN },
      })),
      {
        name: `${GIFTS}-1`,
        namespace: NS,
        labels: { 'corral.dev/vdi-pool': GIFTS, 'corral.dev/vdi-mode': 'ephemeral' },
        // Without the name of a template, Corral does not take it for an ephemeral pool.
        annotations: { 'corral.dev/vdi-home': '{"size":"1Gi"}', 'corral.dev/vdi-accounts': 'true', 'corral.dev/vdi-golden': GOLDEN },
      },
    ].map((metadata) => ({
      apiVersion: 'kubevirt.io/v1',
      kind: 'VirtualMachine',
      metadata,
      spec: {
        runStrategy: 'Halted',
        template: {
          spec: {
            terminationGracePeriodSeconds: 0,
            domain: {
              devices: { disks: [{ name: 'root', disk: { bus: 'virtio' } }] },
              resources: { requests: { memory: '128Mi' } },
            },
            volumes: [{ name: 'root', containerDisk: { image: IMAGE } }],
          },
        },
      },
    })),
  }));
  web = await startWeb(8017, {
    CORRAL_VDI_BROKER: '1', CORRAL_VDI_NAMESPACES: NS, CORRAL_ADMINS: ROOT,
  }, info.outputPath('corral-web.log'));
  for (const who of [ANA, BEN, ROOT]) {
    // What the ingress in front of Corral sends for a person.
    const context = await browser.newContext({ extraHTTPHeaders: { 'Tailscale-User-Login': who } });
    pages[who] = await context.newPage();
  }
});

test.afterAll(async () => {
  for (const page of Object.values(pages)) await page.context().close();
  web?.stop();
  clean();
});

// The guest here has no part that makes an account, so this is about the page
// only. A test of the sign-in needs a GNOME image built with --session-disk.
test('the page says what a pool gives each person', async () => {
  await desktops(pages[ANA]);
  const row = pages[ANA].locator('#vdi-pools tbody tr', { hasText: GIFTS });
  await expect(row).toContainText('1Gi home disk · own account, signed in without a password');
  await expect(poolRow(pages[ANA])).not.toContainText('own account');
});

test('each person gets a desktop of their own, and the pool is then empty', async () => {
  for (const who of [ANA, BEN]) {
    const page = pages[who];
    await desktops(page);
    await expect(page.locator('#vdi-mine')).toContainText('You have no desktop');
    await poolRow(page).getByRole('button', { name: 'Get a desktop' }).click();
    await expect(page.locator('.toast')).toContainText('is yours');
    await expect.poll(() => heldBy(who), { message: `the Lease of ${who}` }).not.toBe('');
    await desktops(page);
    await expect(mine(page)).toHaveCount(1);
    await expect(mine(page)).toContainText(heldBy(who));
  }
  expect(heldBy(ANA)).not.toBe(heldBy(BEN));
  await expect(poolRow(pages[BEN]).getByRole('button', { name: 'Get a desktop' })).toBeDisabled();
});

test('nobody opens or releases the desktop of somebody else', async () => {
  const theirs = `vm/${NS}/${heldBy(ANA)}`;
  // The page offers no button for it, so this asks as the page would.
  const status = (path, method) => pages[BEN].evaluate(async ([p, m]) => (await fetch(p, { method: m })).status, [path, method]);
  expect(await status(`/api/vdi/desktops/${theirs}/connect`, 'GET')).toBe(403);
  expect(await status(`/api/vdi/desktops/${theirs}/release`, 'POST')).toBe(403);
  expect(await status(`/api/files/${NS}/${heldBy(ANA)}?name=x`, 'POST')).toBe(403);
  expect(heldBy(ANA)).not.toBe('');
});

test('Connect opens the console of the desktop', async () => {
  const page = pages[ANA];
  await expect(async () => {
    await desktops(page);
    await expect(mine(page).getByRole('button', { name: 'Connect' })).toBeVisible({ timeout: 2000 });
  }).toPass({ timeout: 240_000 });
  await mine(page).getByRole('button', { name: 'Connect' }).click();
  await expect(page.locator('#vnc-screen canvas')).toBeVisible({ timeout: 60_000 });
});

test('only the person of the desktop is asked about its update, and the yes is on the Lease', async () => {
  const member = heldBy(ANA);
  // What the controller of bootc-vdi writes when the fleet has a new image.
  kubectl(['annotate', 'lease', `corral-vdi-${member}`, '-n', NS, 'corral.dev/vdi-update-ready=true', `corral.dev/vdi-update-by=${new Date(Date.now() + 3 * 86400e3).toISOString()}`]);
  await desktops(pages[BEN]);
  await expect(mine(pages[BEN]).getByRole('button', { name: 'Update' })).toHaveCount(0);

  const page = pages[ANA];
  await desktops(page);
  await expect(mine(page)).toContainText('restarts for an update after');
  await mine(page).getByRole('button', { name: 'Update' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();
  const yes = '{.metadata.annotations.corral\\.dev/vdi-update-now}';
  expect(lease(member, yes), 'after Cancel').toBe('');
  await mine(page).getByRole('button', { name: 'Update' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Restart and update' }).click();
  await expect.poll(() => lease(member, yes)).not.toBe('');
  await desktops(page);
  await expect(mine(page)).toContainText('updating');
  expect(holder(member), 'an update does not take the desktop away').toBe(ANA);
});

test('Release gives the desktop back, and it is made again', async () => {
  const member = heldBy(BEN);
  const before = uid(member);
  const page = pages[BEN];
  await desktops(page);
  await mine(page).getByRole('button', { name: 'Release' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Release' }).click();
  await expect.poll(() => holder(member), { timeout: 120_000 }).toBe('');
  await expect.poll(() => strategy(member), { timeout: 60_000 }).toBe('Halted');
  expect(uid(member), 'the VM that Ben had').not.toBe(before);
  await desktops(page);
  await expect(page.locator('#vdi-mine')).toContainText('You have no desktop');
  await expect(poolRow(page).getByRole('button', { name: 'Get a desktop' })).toBeEnabled();
  expect(heldBy(ANA), 'Ana keeps hers').not.toBe('');
});

test('the page of a person has their desktop and nothing else, and opens it when it is off', async () => {
  const page = pages[BEN];
  await page.goto(`${web.url}/desk`);
  const card = (name) => page.getByRole('region', { name, exact: true });
  await card(POOL).getByRole('button', { name: 'Get a desktop' }).click();
  await expect.poll(() => heldBy(BEN), { message: 'the Lease of Ben' }).not.toBe('');
  const member = heldBy(BEN);
  // It opens by itself when it runs.
  await expect(page.locator('#vnc-screen canvas')).toBeVisible({ timeout: 240_000 });
  await page.getByRole('button', { name: 'Your desktops' }).click();
  await expect(card(member)).toBeVisible();
  await expect(card(heldBy(ANA)), "Ana's desktop").toHaveCount(0);
  await expect(card(POOL), 'the pool, for a second desktop').toHaveCount(0);
  await expect(page.locator('#tree')).toBeHidden();

  kubectl(['patch', 'vm', member, '-n', NS, '--type', 'merge', '-p', '{"spec":{"runStrategy":"Halted"}}']);
  await expect(card(member)).toContainText('Off', { timeout: 120_000 });
  await card(member).getByRole('button', { name: 'Open' }).click();
  await expect(page.locator('#vnc-screen canvas')).toBeVisible({ timeout: 240_000 });
  await expect(page.locator('.guest-head')).toBeHidden();

  await page.getByRole('button', { name: 'Your desktops' }).click();
  await card(member).getByRole('button', { name: 'Give it back' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Give it back' }).click();
  await expect.poll(() => holder(member), { timeout: 120_000 }).toBe('');
});

/** Gets a desktop with a home disk, and signs in on its terminal. Returns its name. */
async function homeDesktop(who) {
  const page = pages[who];
  await desktops(page);
  await poolRow(page, HOMES).getByRole('button', { name: 'Get a desktop' }).click();
  await expect.poll(() => heldBy(who, HOME_MEMBERS), { message: `the Lease of ${who}`, timeout: 60_000 }).not.toBe('');
  const member = heldBy(who, HOME_MEMBERS);
  const row = mine(page).filter({ hasText: member });
  await expect(async () => {
    await desktops(page);
    await expect(row.getByRole('button', { name: 'Connect' })).toBeVisible({ timeout: 2000 });
  }).toPass({ timeout: 240_000 });
  await row.getByRole('button', { name: 'Connect' }).click();
  await page.click('[data-tab="terminal"]');
  // The guest writes its prompt only once, maybe before the terminal was open.
  await expect(async () => {
    await page.keyboard.press('Enter');
    await expect(terminal(page)).toContainText('login:', { timeout: 3000 });
  }).toPass({ timeout: 240_000 });
  await page.keyboard.type('cirros\n', { delay: 30 });
  await expect(terminal(page)).toContainText('Password:');
  await page.keyboard.type('gocubsgo\n', { delay: 30 });
  await expect(terminal(page)).toContainText('$');
  return member;
}
const terminal = (page) => page.locator('.xterm-rows');
/** Types a command. It is done when the sum is there, which nobody typed. */
async function run(page, command) {
  await page.keyboard.type(`clear; ${command}; echo "done-$((40+2))"\n`, { delay: 30 });
  await expect(terminal(page)).toContainText('done-42', { timeout: 60_000 });
  return terminal(page).innerText();
}
async function giveBack(who, member) {
  const page = pages[who];
  await desktops(page);
  await mine(page).filter({ hasText: member }).getByRole('button', { name: 'Release' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Release' }).click();
  await expect.poll(() => holder(member), { timeout: 180_000 }).toBe('');
}

// The small guest has no part that makes a home folder on the disk, so they write
// on the disk itself. scripts/e2e-desktop has the folder, with a real desktop.
test('what a person leaves on the home disk is there on another desktop', async () => {
  test.setTimeout(900_000);
  const first = await homeDesktop(BEN);
  await run(pages[BEN], 'echo "ben was here" | sudo dd of=/dev/vdb conv=notrunc; sync');
  await giveBack(BEN, first);

  // Ana gets the desktop that Ben had.
  expect(await homeDesktop(ANA)).toBe(first);
  const hers = await run(pages[ANA], 'sudo head -c 12 /dev/vdb | tr "\\\\0" .');
  expect(hers).toContain('............');
  expect(hers).not.toContain('ben was here');

  const second = await homeDesktop(BEN);
  expect(second).not.toBe(first);
  expect(await run(pages[BEN], 'sudo head -c 12 /dev/vdb')).toContain('ben was here');
});

test('an admin says in the dashboard who may use a pool, and nobody else can', async () => {
  const spec = () => JSON.parse(kubectl(['get', 'configmap', `corral-vdi-pool-${GIFTS}`, '-n', NS, '-o', 'jsonpath={.data.spec}']));
  const settings = `/api/vdi/pools/vm/${NS}/${GIFTS}/settings`;
  await desktops(pages[BEN]);
  await expect(poolRow(pages[BEN], GIFTS)).toBeVisible();
  await expect(poolRow(pages[BEN], GIFTS).getByRole('button', { name: 'Settings' })).toHaveCount(0);
  for (const method of ['GET', 'PUT']) {
    const status = await pages[BEN].evaluate(async ([p, m]) => (await fetch(p, { method: m, body: m === 'PUT' ? '{}' : undefined })).status, [settings, method]);
    expect(status, method).toBe(403);
  }

  const page = pages[ROOT];
  const form = page.getByRole('dialog');
  await desktops(page);
  await poolRow(page, GIFTS).getByRole('button', { name: 'Settings' }).click();
  await form.getByLabel('Who may use it').selectOption('list');
  await form.getByLabel('People and groups').fill(ANA);
  await form.getByLabel('USB devices').check();
  await form.getByLabel('Close the screen').fill('30m');
  await form.getByRole('button', { name: 'Save' }).click();
  await expect(form, 'an error brings the form back').toHaveCount(0);
  await expect(poolRow(page, GIFTS)).toContainText(`${ANA} and admins`);
  await expect(poolRow(page, GIFTS)).toContainText('Off in this pool: USB devices');
  expect(spec()).toMatchObject({ allow: [ANA], rules: { usb: 'off' }, idle: '30m' });
  await desktops(pages[BEN]);
  await expect(poolRow(pages[BEN], GIFTS)).toHaveCount(0);
  await desktops(pages[ANA]);
  await expect(poolRow(pages[ANA], GIFTS)).toBeVisible();

  // To open it again needs a second yes.
  await poolRow(page, GIFTS).getByRole('button', { name: 'Settings' }).click();
  await form.getByLabel('Who may use it').selectOption('everybody');
  await form.getByRole('button', { name: 'Save' }).click();
  await form.getByRole('button', { name: 'Cancel' }).click();
  expect(spec().allow, 'after Cancel').toEqual([ANA]);
  await form.getByRole('button', { name: 'Save' }).click();
  await form.getByRole('button', { name: 'Open it' }).click();
  await expect(poolRow(page, GIFTS)).toContainText('everybody who signs in');
  expect(spec().allow).toBeUndefined();
  await desktops(pages[BEN]);
  await expect(poolRow(pages[BEN], GIFTS)).toBeVisible();
});

test('an admin lets a pool follow the demand in the dashboard, and the pool grows', async () => {
  const page = pages[ROOT];
  const form = page.getByRole('dialog');
  const count = () => kubectl(['get', 'vm', '-n', NS, '-l', `corral.dev/vdi-pool=${GIFTS}`, '-o', 'name']).split('\n').filter(Boolean).length;
  expect(count()).toBe(1);
  await desktops(page);
  await poolRow(page, GIFTS).getByRole('button', { name: 'Size' }).click();
  await expect(form.getByLabel('At most')).toBeHidden();
  await form.getByLabel('Number of desktops').selectOption('demand');
  await form.getByLabel('At least', { exact: true }).fill('2');
  await form.getByLabel('At most').fill('2');
  await form.getByRole('button', { name: 'Save' }).click();
  await expect(form, 'an error brings the form back').toHaveCount(0);
  await expect.poll(count, { message: 'the desktops of the pool', timeout: 180_000 }).toBe(2);
  await desktops(page);
  await expect(poolRow(page, GIFTS)).toContainText('at most 2');
});

test('an admin gives a pool a new image in the dashboard, and its free desktops are made again', async () => {
  const page = pages[ROOT];
  const form = page.getByRole('dialog');
  const members = () => kubectl(['get', 'vm', '-n', NS, '-l', `corral.dev/vdi-pool=${GIFTS}`, '-o', 'jsonpath={range .items[*]}{.metadata.name}={.metadata.annotations.corral\\.dev/vdi-made-from} {end}']).trim();
  const before = uid(`${GIFTS}-1`);
  const button = poolRow(page, GIFTS).getByRole('button', { name: 'New image' });
  await desktops(page);
  await button.click();
  await expect(form).toContainText(GOLDEN);
  const how = form.getByLabel('The new desktops are made from');
  if (await how.count()) await how.selectOption('template'); // a server that can build
  await form.getByLabel('Before anybody gets it').selectOption('no');

  // A desktop of a pool has the files of a person.
  await form.getByLabel('Template VM').fill(MEMBERS[0]);
  await form.getByRole('button', { name: 'Give it' }).click();
  await expect(poolRow(page, GIFTS)).toContainText('The new image stopped', { timeout: 30_000 });
  expect(uid(`${GIFTS}-1`)).toBe(before);

  await button.click();
  if (await how.count()) await how.selectOption('template');
  await form.getByLabel('Before anybody gets it').selectOption('no');
  await form.getByLabel('Template VM').fill(NEXT);
  await form.getByRole('button', { name: 'Give it' }).click();
  await expect(form, 'an error brings the form back').toHaveCount(0);
  await expect.poll(members, { message: 'what the desktops are made from', timeout: 240_000 })
    .toBe([1, 2].map((n) => `${GIFTS}-${n}=${NEXT}`).join(' '));
  expect(uid(`${GIFTS}-1`)).not.toBe(before);
  await expect(button, 'the page says by itself that it is done').toBeEnabled({ timeout: 60_000 });
  await expect(poolRow(page, GIFTS)).not.toContainText('new image');
});

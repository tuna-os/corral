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
const ANA = 'ana@e2e';
const BEN = 'ben@e2e';

test.describe.configure({ mode: 'serial' });

let web;
/** @type {Record<string, import('@playwright/test').Page>} */
const pages = {};

const lease = (member, path) => kubectl(['get', 'lease', `corral-vdi-${member}`, '-n', NS, '--ignore-not-found', '-o', `jsonpath=${path}`]);
const holder = (member) => lease(member, '{.spec.holderIdentity}');
const strategy = (member) => kubectl(['get', 'vm', member, '-n', NS, '-o', 'jsonpath={.spec.runStrategy}']);
const mine = (page) => page.locator('#vdi-mine tbody tr');
const poolRow = (page) => page.locator('#vdi-pools tbody tr', { hasText: POOL });
const heldBy = (who) => MEMBERS.find((m) => holder(m) === who) || '';

/** Opens the Desktops page as it is now. */
async function desktops(page) {
  await page.goto(web.url);
  await page.locator('#tree').getByText('Desktops', { exact: true }).click();
  await expect(poolRow(page)).toBeVisible();
}

const clean = () => {
  kubectl(['delete', 'vm', '-n', NS, '-l', `corral.dev/vdi-pool=${POOL}`, '--ignore-not-found', '--timeout=170s']);
  kubectl(['delete', 'vm', `${GIFTS}-1`, '-n', NS, '--ignore-not-found', '--timeout=60s']);
  kubectl(['delete', 'lease', '-n', NS, '--ignore-not-found', ...MEMBERS.map((m) => `corral-vdi-${m}`)]);
};

test.beforeAll(async ({ browser }, info) => {
  clean();
  kubectl(['apply', '-f', '-'], JSON.stringify({
    apiVersion: 'v1',
    kind: 'List',
    items: [
      ...MEMBERS.map((name) => ({ name, namespace: NS, labels: { 'corral.dev/vdi-pool': POOL } })),
      {
        name: `${GIFTS}-1`,
        namespace: NS,
        labels: { 'corral.dev/vdi-pool': GIFTS, 'corral.dev/vdi-mode': 'ephemeral' },
        annotations: { 'corral.dev/vdi-home': '{"size":"1Gi"}', 'corral.dev/vdi-accounts': 'true' },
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
    CORRAL_VDI_BROKER: '1', CORRAL_VDI_NAMESPACES: NS, CORRAL_ADMINS: 'root@e2e',
  }, info.outputPath('corral-web.log'));
  for (const who of [ANA, BEN]) {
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
  kubectl(['annotate', 'lease', `corral-vdi-${member}`, '-n', NS, 'corral.dev/vdi-update-ready=true']);
  await desktops(pages[BEN]);
  await expect(mine(pages[BEN]).getByRole('button', { name: 'Update' })).toHaveCount(0);

  const page = pages[ANA];
  await desktops(page);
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

test('Release gives the desktop back and stops it', async () => {
  const member = heldBy(BEN);
  const page = pages[BEN];
  await desktops(page);
  await mine(page).getByRole('button', { name: 'Release' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Release' }).click();
  await expect.poll(() => holder(member), { timeout: 120_000 }).toBe('');
  await expect.poll(() => strategy(member), { timeout: 60_000 }).toBe('Halted');
  await desktops(page);
  await expect(page.locator('#vdi-mine')).toContainText('You have no desktop');
  await expect(poolRow(page).getByRole('button', { name: 'Get a desktop' })).toBeEnabled();
  expect(heldBy(ANA), 'Ana keeps hers').not.toBe('');
});

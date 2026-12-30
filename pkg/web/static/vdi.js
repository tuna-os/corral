// The VDI broker adapter (#227–#229): its routes, and the one decision the
// client makes on its own: which screen opens the console that the broker
// chose. The broker decides the protocol and checks that the caller holds
// the desktop. Unit tests: pkg/web/jstest/vdi.test.mjs.

import { ctKey, vmKey } from './api.js';
import { timeParts } from './duration.js';

// A pool or desktop ID is kind/namespace/name, and each part is a DNS
// label, so it is a valid path as it stands. Each part is escaped all the
// same, so a malformed ID cannot reach another route.
const idPath = (id) => id.split('/').map(encodeURIComponent).join('/');

export const vdiPoolsURL = '/api/vdi/pools';
export const vdiDesktopsURL = '/api/vdi/desktops';
export const vdiClaimURL = (poolId) => `/api/vdi/pools/${idPath(poolId)}/claim`;
export const vdiSettingsURL = (poolId) => `/api/vdi/pools/${idPath(poolId)}/settings`;
export const vdiImageURL = (poolId) => `/api/vdi/pools/${idPath(poolId)}/image`;
export const vdiSizeURL = (poolId) => `/api/vdi/pools/${idPath(poolId)}/size`;
export const vdiDesktopURL = (id, action = '') => `/api/vdi/desktops/${idPath(id)}${action ? `/${action}` : ''}`;

// The guest tab that runs each of the broker's protocols.
const TAB_FOR = { rdp: 'rdp', vnc: 'console', terminal: 'terminal' };

// consoleSelection is where the client opens a connect target: the tab of
// the guest that runs the chosen protocol. A CT has only its terminal. The
// broker's pools are on this Corral's own cluster, so a guest from a peer
// never matches, and a guest of the default context wins over a same-named
// one elsewhere. Null when the inventory does not list the guest yet.
export function consoleSelection(target, vms, cts) {
  const d = target.desktop;
  if (d.kind === 'ct') {
    const c = cts.find((x) => x.namespace === d.namespace && x.name === d.member);
    return c ? { selected: { type: 'ct', key: ctKey(c) }, ctTab: 'terminal' } : null;
  }
  const local = vms.filter((v) => !v.peer && v.namespace === d.namespace && v.name === d.member);
  const vm = local.find((v) => !v.context) || local[0];
  return vm ? { selected: { type: 'vm', key: vmKey(vm) }, tab: TAB_FOR[target.protocol] || 'console' } : null;
}

// updateState is what a desktop's row says about an update that waits: null,
// 'ready' for a question to the owner, 'accepted' after the yes, or 'running' for
// one that began while the owner was away.
export function updateState(d) {
  if (d.updating) return 'running';
  if (!d.updateReady) return null;
  return d.updateAccepted ? 'accepted' : 'ready';
}

// updateDue says that the time for a yes is over: the desktop restarts without one.
export const updateDue = (d, now = Date.now()) => updateState(d) === 'ready' && !!d.updateBy && new Date(d.updateBy) <= now;

// updateLimit says when an update stops to wait for a yes. Empty: it never does.
export function updateLimit(d, now = Date.now()) {
  if (updateState(d) !== 'ready' || !d.updateBy) return '';
  const at = new Date(d.updateBy);
  if (updateDue(d, now)) return 'restarts soon for an update';
  return `restarts for an update after ${at.toLocaleString([], { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' })}`;
}

// desktopState is what a desktop's row says about its state. A desktop that
// was started and fits on no node waits for one. Whether something will add a
// node is not known, so the text does not say it.
export function desktopState(d) {
  return d.waiting ? 'waiting for a machine' : d.phase;
}

// freeText is a pool's free count, and why it can be lower than expected.
export function freeText(p) {
  return `${p.free} of ${p.members}${p.reserved ? `, ${p.reserved} updating` : ''}`;
}

// canClaim says whether a person who asks a pool gets a desktop: a free one, or
// one that the pool makes for them.
export const canClaim = (p) => p.free > 0 || !!p.scale?.canGrow;

// scaleText counts the desktops of a pool that changes its size by itself.
// Empty for the others.
export function scaleText(p) {
  const s = p.scale;
  if (!s) return '';
  const updating = p.reserved && p.reserved > s.making ? `${p.reserved - s.making} updating · ` : '';
  return `${s.inUse} in use · ${s.free} ready · ${s.making} being made · ${updating}${s.busy ? `at least ${s.min} now, ` : ''}at most ${s.max}`;
}

// scaleProblem says why such a pool does not have the size that it should have.
// The server gives the reason to admins only.
export function scaleProblem(p, now = Date.now()) {
  const s = p.scale;
  if (!s || (!s.failing && !s.reason)) return '';
  const next = s.nextTry ? ` · next try ${timeUntil(s.nextTry, now)}` : '';
  return `${s.failing ? 'Making a desktop failed' : 'The size cannot change now'}${s.reason ? `: ${s.reason}` : ''}${next}`;
}

// claimDesktop asks for a desktop until the person has one. ask is the request.
// While the pool makes a desktop for them, onWait gets the words of the server,
// and it asks again after pause(ms). When goOn says no, the result is null.
export async function claimDesktop({ ask, onWait, goOn, pause }) {
  let ms = 0;
  for (;;) {
    try { return await ask(); }
    catch (e) {
      // While they wait, a server that restarts is no reason to give up.
      if (!e.body?.making && !(ms && !e.status)) throw e;
      if (e.body?.making) {
        ms = Math.max(1, e.body.retryAfter || 5) * 1000;
        onWait(e.body.error);
      }
    }
    await pause(ms);
    if (!goOn()) return null;
  }
}

// poolGives is what each person gets in a pool, besides a desktop. Empty: nothing.
export function poolGives(p) {
  const gives = [];
  if (p.home) gives.push(`${p.home} home disk`);
  if (p.accounts) gives.push('own account, signed in without a password');
  return gives.join(' · ');
}

// ruleNames is how the dashboard writes what the rules of a pool turn off.
const ruleNames = { clipboard: 'clipboard', files: 'files', folders: 'shared folders', usb: 'USB devices', printers: 'printers' };

const ruleList = (off) => off.map((r) => ruleNames[r] || r).join(', ');

// poolRules says what a pool turns off for its desktops. Empty: nothing.
export function poolRules(p) {
  if (!p.rules?.length) return '';
  if (p.rulesUnread) return `Off, because Corral cannot read the settings of the pool: ${ruleList(p.rules)}`;
  return `Off in this pool: ${ruleList(p.rules)}`;
}

// oldRules says that a desktop started before a rule of its pool.
export function oldRules(d) {
  return d.oldRules ? 'the rules of the pool changed, and hold fully after the next start' : '';
}

// vmRules says what the pool of a VM turns off, for the summary of the VM.
export const vmRules = (vm) => (vm.rulesOff?.length ? ruleList(vm.rulesOff) : '');

// poolFor says who may use a pool. The server tells only admins who is on the
// list, and why only admins or nobody can get in now.
export function poolFor(p) {
  if (p.accessError) return `closed: ${p.accessError}`;
  if (p.open) return 'everybody who signs in';
  return p.allow?.length ? `${p.allow.join(', ')} and admins` : 'only people on its list';
}

// mayRelease says whether the caller can give a desktop back. A persistent one has
// the files of its person, so only an admin can take it back, and that wipes it.
export const mayRelease = (d) => d.release !== 'no';
export const wipes = (d) => d.release === 'wipe';
export const vdiReleaseURL = (d) => `${vdiDesktopURL(d.id, 'release')}${wipes(d) ? '?files=delete' : ''}`;

// releaseText is the question before a release.
export function releaseText(d) {
  if (wipes(d)) return `${d.member} is deleted with all files on it, and made again from the template of its pool. A home disk stays with ${d.owner || 'its person'}.`;
  return 'The desktop is made again for the next person. All that is on it is lost, except your home disk if the pool has them.';
}

const shortDay = { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' };

// visitText tells a person that an admin opened their desktop. Empty: nobody did.
export function visitText(d) {
  if (!d.visitor || !d.visitedAt) return '';
  return `${d.visitor} (admin) opened this desktop on ${new Date(d.visitedAt).toLocaleString([], shortDay)}`;
}

// usedText tells an admin which desktops nobody uses. Corral sees only the consoles
// that go through it.
export function usedText(d, now = Date.now()) {
  if (d.connected) return '';
  if (!d.lastUsedAt) return 'never opened';
  const days = Math.floor((now - Date.parse(d.lastUsedAt)) / 86400000);
  if (days < 1) return 'used in the last day';
  return days === 1 ? 'last used yesterday' : `last used ${days} days ago`;
}

// noAccess is why the caller cannot open or start their own desktop any more, or ''.
export function noAccess(d) {
  return d.accessError || '';
}

const shortUnits = { day: 'd', hour: 'h', minute: 'min' };

function timeUntil(at, now) {
  const mins = Math.round((Date.parse(at) - now) / 60000);
  if (mins < 1) return 'now';
  return `in ${timeParts(mins * 60).map(([n, unit]) => `${n} ${shortUnits[unit]}`).join(' ')}`;
}

// sessionText says in one line whether a desktop has a console open and what
// the broker does with it, and when. Only a desktop that forgets everything is
// released by itself; another one stops, and stays with its person. An open
// console is presence, not activity, and the text does not claim more.
export function sessionText(d, now = Date.now()) {
  if (d.stoppedAt) return 'stopped, and kept for its person';
  const what = d.reclaimAction === 'stop' ? 'stops' : 'released';
  const ends = d.reclaimReason === 'max-duration' && d.reclaimAt ? ` · ${what} ${timeUntil(d.reclaimAt, now)}` : '';
  if (d.connected) return `connected${ends}`;
  if (d.reclaimReason === 'disconnect-grace' && d.reclaimAt) return `disconnected · ${what} ${timeUntil(d.reclaimAt, now)} unless you reconnect`;
  return `not connected${ends}`;
}

// othersDesktops is what an admin sees besides their own: a stopped desktop
// still takes a place in its pool.
export const othersDesktops = (all, login) => all.filter((d) => d.owner !== login);

// canEditPool says whether the dashboard has a form for the settings of a pool.
export const canEditPool = (p, me) => !!me?.admin && p.kind === 'vm';

const countProblem = (value) => (/^\d{1,5}$/.test(value) ? '' : 'Enter a number.');
const DEMAND = 'demand';

// canGiveImage says whether a pool can get a new image here. The desktops of a
// persistent pool keep their disks, so nobody would get it.
export const canGiveImage = (p, me) => canEditPool(p, me) && p.mode === 'ephemeral';

const imageSteps = { building: 'Building a new image', trying: 'Trying the new image', giving: 'Desktops get the new image' };

// imageText says how far the new image of a pool is, and imageProblem why the last
// one stopped. The server tells admins only.
export function imageText(p) {
  const run = p.newImage;
  if (!run || run.error) return '';
  return `${imageSteps[run.step] || 'A new image is on its way'}${run.template ? `: ${run.template}` : ''}`;
}
export const imageProblem = (p) => (p.newImage?.error ? `The new image stopped: ${p.newImage.error}` : '');

// startImage is what the form begins with. After an update that stopped with a
// template that is ready, it goes on with that.
export function startImage(now, run) {
  const ready = run?.error && run.step === 'giving' ? run.template || '' : '';
  return { image: ready ? '' : now.image || '', from: ready, try: true };
}

// imageFields is the form with a new image. now is what the pool has.
export function imageFields(shown, now, catalog = []) {
  const source = (name) => (v) => (v.how || 'template') === name;
  const fields = [
    {
      name: 'image',
      label: 'Image',
      value: shown.image,
      suggestions: catalog,
      only: source('image'),
      hint: 'A name from the catalog, or a bootc image such as ghcr.io/you/desktop:latest. To build takes up to an hour.',
    },
    {
      name: 'from', label: 'Template VM', value: shown.from, only: source('template'), hint: `A VM beside the pool that is off, and that never ran. The pool has ${now.template} now.`,
    },
    {
      name: 'try',
      label: 'Before anybody gets it',
      type: 'select',
      value: shown.try ? 'yes' : 'no',
      options: [{ value: 'yes', label: 'Start one desktop, and see if it comes up' }, { value: 'no', label: 'Do not try it' }],
      hint: 'The image needs qemu-guest-agent to be tried, and the cluster needs room for one more desktop.',
    },
  ];
  if (!now.canBuild) return fields.slice(1);
  return [{
    name: 'how',
    label: 'The new desktops are made from',
    type: 'select',
    value: shown.from ? 'template' : 'image',
    options: [{ value: 'image', label: 'An image' }, { value: 'template', label: 'A template that is ready' }],
  }, ...fields];
}

// newImage is what goes back to the server.
export const newImage = (answers) => ({
  image: answers.how === 'image' ? answers.image : '', from: answers.how === 'image' ? '' : answers.from, try: answers.try === 'yes',
});

// sizeFields is the form with the size of a pool that has this many desktops.
export function sizeFields(form, members) {
  const count = (more) => (value, values) => countProblem(value) || more?.(+value, values) || '';
  const start = (value, otherwise) => String(form.fixed && !value ? otherwise : value);
  const numbers = [
    { name: 'min', label: 'At least', inputmode: 'numeric', value: start(form.min, 1), check: count((n) => (n < 1 ? 'A pool has at least 1 desktop.' : '')) },
    { name: 'max', label: 'At most', inputmode: 'numeric', value: start(form.max, Math.max(1, members)), check: count((n, v) => (n < +v.min ? '“At most” is less than “At least”.' : '')) },
    {
      name: 'ready', label: 'Free ones, ready for the next people', inputmode: 'numeric', value: start(form.ready, 1), check: count((n, v) => (n > +v.max ? 'More are ready than the pool can have.' : '')),
    },
    {
      name: 'busy',
      label: 'Busy hours',
      value: form.busy,
      optional: true,
      placeholder: 'none',
      hint: 'Such as mon-fri 07:00-10:00 Europe/Berlin. The pool then has more desktops before the people come.',
      check: (_, v) => (v.busyMin ? '' : 'Enter how many desktops there are at least in the busy hours.'),
    },
    {
      name: 'busyMin', label: 'At least, in the busy hours', inputmode: 'numeric', value: form.busyMin ? String(form.busyMin) : '', optional: true, check: count((n, v) => (v.busy ? '' : 'Enter the busy hours too.')),
    },
  ];
  return [
    {
      name: 'how',
      label: 'Number of desktops',
      type: 'select',
      value: form.fixed ? 'fixed' : DEMAND,
      options: [{ value: 'fixed', label: 'Stays as it is' }, { value: DEMAND, label: 'Follows the demand' }],
      hint: 'A pool that follows the demand makes desktops when people need them, and deletes free ones. It never deletes one that can have the files of a person.',
    },
    ...numbers.map((f) => ({ ...f, only: (v) => v.how === DEMAND })),
  ];
}

// poolSize is what goes back to the server.
export function poolSize(form, answers) {
  if (answers.how !== DEMAND) return { version: form.version, fixed: true, min: 0, max: 0, ready: 0, busy: '', busyMin: 0 };
  return {
    version: form.version, fixed: false, min: +answers.min, max: +answers.max, ready: +answers.ready, busy: answers.busy, busyMin: +answers.busyMin,
  };
}

const lines = (text) => text.split('\n').map((s) => s.trim()).filter(Boolean);
const timeProblem = (value) => (/^(0|(\d+(\.\d+)?(h|m|s))+)$/.test(value) ? '' : 'Enter a time such as 30m or 4h.');

// poolFields is the form with the settings of a pool. wasOpen says that everybody
// may use the pool now. The server has the last word on each setting.
export function poolFields(form, wasOpen = form.everybody) {
  return [
    { name: 'description', label: 'What the pool is for', value: form.description, optional: true, hint: 'A note for admins.' },
    {
      name: 'who',
      label: 'Who may use it',
      type: 'select',
      value: form.everybody ? 'everybody' : 'list',
      options: [{ value: 'everybody', label: 'Everybody who signs in' }, { value: 'list', label: 'Only the people below, and admins' }],
      check: (who, values) => {
        const some = lines(values.allow).length > 0;
        if (who === 'list' && !some) return 'Name at least one person or group.';
        return who === 'everybody' && some && wasOpen ? 'There are names on the list, but the pool is for everybody. Change one of them.' : '';
      },
    },
    {
      name: 'allow',
      label: 'People and groups',
      type: 'textarea',
      value: form.allow.join('\n'),
      optional: true,
      hint: 'One on each line: a login, or a group such as group:design. Whoever is taken off keeps their desktop, and cannot open it any more.',
    },
    {
      name: 'rulesOff',
      label: 'Turn off for all desktops',
      type: 'checks',
      value: form.rulesOff,
      options: Object.entries(ruleNames).map(([value, label]) => ({ value, label })),
      optional: true,
      hint: 'This holds for admins too.',
    },
    {
      name: 'idle', label: 'Close the screen of a desktop that nobody uses after', value: form.idle, optional: true, placeholder: 'never', hint: 'Such as 30m.', check: timeProblem,
    },
    {
      name: 'disconnectGrace', label: 'After the last screen is closed, let it run for', value: form.disconnectGrace, optional: true, placeholder: 'as the server says', hint: 'Such as 4h. 0: for ever.', check: timeProblem,
    },
  ];
}

// poolEdit is what goes back to the server.
export function poolEdit(form, answers) {
  const { who, allow, ...rest } = answers;
  return { version: form.version, ...rest, everybody: who === 'everybody', allow: who === 'everybody' ? [] : lines(allow) };
}

// opensPool says that a change lets in everybody, where it was only some.
export const opensPool = (form, edit) => !form.everybody && edit.everybody;

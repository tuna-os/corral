// The notice before an unused VDI desktop loses its console (#957). The broker
// decides: it sees keys and the mouse in every console of the desktop. This asks
// it when the notice comes, shows the notice, and tells it that somebody is
// here. pkg/vdi/idle.go is the other half.
//
// Unit tests: pkg/web/jstest/idle.test.mjs. e2e/idle.spec.js runs it.

import { timeParts } from '../duration.js';

const path = encodeURIComponent;
export const idleURL = (kind, guest) => `/api/vdi/desktops/${kind}/${path(guest.namespace)}/${path(guest.name)}/idle`
  + (guest.context ? `?context=${path(guest.context)}` : '');

// The person hears of a restart for an update this many seconds before.
const updateStages = [60, 600, 3600];

// How many seconds until the next question. 0: never, because the guest is no
// desktop of the broker. The notice lasts two minutes, so it is never missed.
export function nextQuestion(status) {
  if (!status.desktop) return 0;
  if (status.closesIn !== undefined || status.closed) return 5;
  // The notice of an update comes at updateStages, if one of them is next.
  const stage = Math.max(...updateStages.filter((s) => s < status.updateIn));
  const next = Math.min(status.noticeIn ?? 60, Number.isFinite(stage) ? status.updateIn - stage : 60);
  return Math.min(60, Math.max(5, Math.ceil(next)));
}

// updateStage is the last of updateStages that has come, or 0.
export function updateStage(status) {
  if (status.updateIn === undefined) return 0;
  return updateStages.find((s) => status.updateIn <= s) || 0;
}
const updateNoticeLasts = 60_000;

const duration = (seconds) => (seconds < 90 ? `${Math.round(seconds)} seconds`
  : timeParts(seconds).map(([n, unit]) => `${n} ${unit}${n === 1 ? '' : 's'}`).join(' '));

// clock is a countdown such as 1:05.
export const clock = (seconds) => `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;

const lost = (status) => (status.released ? 'You lose everything on it.' : 'Unsaved work is then lost.');

// noticeText is the part of the notice that does not change every second.
export const noticeText = (status) => 'Press a key or move the mouse to stay connected.'
  + (status.grace ? ` Without that, the desktop ${status.released ? 'is released' : 'stops'} ${duration(status.grace)} after the console closes. ${lost(status)}` : '');
export const closedText = (status) => 'Corral closed this console because nobody used the desktop.'
  + (status.grace ? ` It ${status.released ? 'is released' : 'stops'} in ${duration(status.grace)} unless you connect again. ${lost(status)}` : '');

export const updateTitle = (status) => (status.updateIn > 0 ? `This desktop restarts for an update in ${duration(status.updateIn)}` : 'This desktop restarts for an update soon');

// watchIdle shows the notice in `stage`, which is positioned. Input anywhere in
// `within` counts while the notice is there; input in the guest always counts,
// and the broker sees that itself. ask(method) is a request to idleURL.
//
// ended() is for a console that closed. It resolves to the reason if that was
// this policy, which then also stands in the stage.
export function watchIdle({ stage, within = document, ask, doc = document, schedule = setTimeout, cancel = clearTimeout }) {
  let stopped = false;
  let box = null;
  let timer = null;
  let tick = null;
  let at = '';
  let asked = 0;
  let told = Infinity; // the last updateStage that the person was told of

  const hide = () => {
    cancel(tick);
    box?.remove();
    box = null;
  };
  const show = (kind, title, text, action) => {
    hide();
    box = doc.createElement('div');
    box.className = 'idle-notice';
    box.dataset.kind = kind;
    const say = (tag, words, role) => {
      const el = doc.createElement(tag);
      el.textContent = words;
      if (role) el.setAttribute('role', role);
      box.appendChild(el);
      return el;
    };
    const head = say('strong', title);
    if (text) say('span', text, 'alert');
    if (action) {
      const b = say('button', action);
      b.className = 'btn sm primary';
      b.onclick = here;
    }
    stage.appendChild(box);
    return head;
  };

  function draw(status) {
    if (stopped) return;
    if (status.closesIn === undefined) {
      if (box?.dataset.kind === 'soon') hide();
      const stage = updateStage(status);
      if (!stage) told = Infinity;
      if (stage && stage < told && !box) {
        told = stage;
        show('update', updateTitle(status), 'Save your work before that.');
        tick = schedule(hide, updateNoticeLasts);
      }
      return;
    }
    if (box?.dataset.kind === 'soon') return; // it counts by itself
    let left = Math.ceil(status.closesIn);
    const title = () => (left > 0 ? `Nobody uses this desktop. The console closes in ${clock(left)}` : 'Nobody uses this desktop. The console closes now');
    const head = show('soon', title(), noticeText(status), 'Stay connected');
    const count = () => { left--; head.textContent = title(); if (left > 0) tick = schedule(count, 1000); };
    tick = schedule(count, 1000);
  }

  async function question(method = 'GET') {
    cancel(timer);
    const mine = ++asked;
    let wait = 60;
    try {
      const status = await ask(method);
      if (stopped || mine !== asked) return; // an answer from before the last question
      draw(status);
      wait = nextQuestion(status);
    } catch { /* The server restarts, or the network is away. Ask again. */ }
    cancel(timer);
    if (!stopped && mine === asked && wait) timer = schedule(question, wait * 1000);
  }

  // Somebody is here. The broker is told at once, so the notice goes in every
  // window that shows it. In this one it says so for a moment: a click on the
  // way to it must not land on what is under it.
  function here() {
    if (stopped || box?.dataset.kind !== 'soon') return;
    show('here', 'You stay connected');
    tick = schedule(hide, 2000);
    question('POST');
  }
  const moved = (e) => {
    // A browser also reports a pointer that did not move, when something appears
    // under it.
    const now = `${e.screenX},${e.screenY}`;
    if (at && at !== now) here();
    at = now;
  };
  const events = [['keydown', here], ['pointerdown', here], ['wheel', here], ['pointermove', moved]];
  events.forEach(([name, fn]) => within.addEventListener(name, fn, { capture: true, passive: true }));

  function stop() {
    stopped = true;
    cancel(timer);
    hide();
    events.forEach(([name, fn]) => within.removeEventListener(name, fn, { capture: true }));
  }

  question();
  return {
    stop,
    clear: hide,
    async ended() {
      if (stopped) return '';
      stop();
      let status;
      try { status = await ask('GET'); } catch { return ''; }
      if (!status.closed) return '';
      const text = closedText(status);
      show('closed', 'Disconnected', text);
      return text;
    },
  };
}

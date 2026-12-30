// Unit tests for the notice of an unused desktop
// (pkg/web/static/console/idle.js), with a fake clock and a fake broker.
// e2e/idle.spec.js has the real ones.

import assert from 'node:assert/strict';
import { beforeEach, describe, test } from 'node:test';

import { clock, closedText, idleURL, nextQuestion, noticeText, updateStage, updateTitle, watchIdle } from '../static/console/idle.js';

test('idleURL escapes the guest and keeps its context', () => {
  assert.equal(idleURL('vm', { namespace: 'vdi', name: 'desk-1' }), '/api/vdi/desktops/vm/vdi/desk-1/idle');
  assert.equal(idleURL('ct', { namespace: 'vdi', name: '../x', context: 'a b' }), '/api/vdi/desktops/ct/vdi/..%2Fx/idle?context=a%20b');
});

test('nextQuestion never sleeps through a notice of two minutes', () => {
  assert.equal(nextQuestion({ desktop: false }), 0);
  assert.equal(nextQuestion({ desktop: true, after: 0 }), 60);
  assert.equal(nextQuestion({ desktop: true, noticeIn: 1700 }), 60);
  assert.equal(nextQuestion({ desktop: true, noticeIn: 20.2 }), 21);
  assert.equal(nextQuestion({ desktop: true, noticeIn: 0 }), 5);
  assert.equal(nextQuestion({ desktop: true, closesIn: 100 }), 5);
});

test('the texts say what is lost', () => {
  assert.equal(clock(65), '1:05');
  assert.match(noticeText({ grace: 900 }), /the desktop stops 15 minutes after the console closes. Unsaved work is then lost/);
  assert.match(noticeText({ grace: 900, released: true }), /is released 15 minutes after the console closes. You lose everything on it/);
  assert.doesNotMatch(noticeText({ grace: 0 }), /stops/);
  assert.match(closedText({ grace: 900 }), /nobody used the desktop. It stops in 15 minutes unless you connect again/);
  assert.doesNotMatch(closedText({ grace: 0 }), /stops/);
});

test('a long grace time is said in hours and days', () => {
  assert.match(closedText({ grace: 4 * 3600 }), /It stops in 4 hours unless/);
  assert.match(closedText({ grace: 9000 }), /It stops in 2 hours 30 minutes unless/);
  assert.match(noticeText({ grace: 168 * 3600 }), /the desktop stops 7 days after the console closes/);
  assert.match(noticeText({ grace: 49 * 3600 + 60 }), /stops 2 days 1 hour after/);
  assert.match(noticeText({ grace: 121 * 60 }), /stops 2 hours 1 minute after/);
  assert.match(noticeText({ grace: 3600 }), /stops 60 minutes after/);
  assert.match(noticeText({ grace: 60 }), /stops 60 seconds after/);
});

test('a restart without a date, or far away, is not announced', () => {
  assert.equal(updateStage({ desktop: true }), 0);
  assert.equal(updateStage({ updateIn: 3601 }), 0);
  assert.equal(updateStage({ updateIn: 0 }), 60);
  assert.match(updateTitle({ updateIn: 0 }), /update soon$/);
});

describe('watchIdle', () => {
  let timers;
  let asked;
  let status;
  let stage;
  let within;
  const flush = () => new Promise(setImmediate);
  const doc = { createElement: (tag) => ({ tag, dataset: {}, children: [], setAttribute() {}, appendChild(c) { this.children.push(c); }, remove() { stage.children = stage.children.filter((c) => c !== this); } }) };
  // elapse runs what is due within ms, in order.
  const elapse = async (ms) => {
    for (;;) {
      const due = timers.filter((t) => t.ms <= ms).sort((a, b) => a.ms - b.ms)[0];
      if (!due) break;
      timers.splice(timers.indexOf(due), 1);
      timers.forEach((t) => { t.ms -= due.ms; });
      ms -= due.ms;
      due.fn();
      await flush();
    }
    timers.forEach((t) => { t.ms -= ms; });
  };
  const start = async () => {
    const w = watchIdle({
      stage, within, doc,
      ask: async (method) => { asked.push(method); if (status instanceof Error) throw status; return typeof status === 'function' ? status(method) : status; },
      schedule: (fn, ms) => { const t = { fn, ms }; timers.push(t); return t; },
      cancel: (t) => { timers = timers.filter((x) => x !== t); },
    });
    await flush();
    return w;
  };
  const title = () => stage.children[0]?.children[0].textContent;

  beforeEach(() => {
    timers = [];
    asked = [];
    stage = { children: [], appendChild(c) { this.children.push(c); } };
    const on = {};
    within = {
      on,
      addEventListener: (name, fn) => { on[name] = fn; },
      removeEventListener: (name) => { delete on[name]; },
    };
  });

  test('asks once about a guest that is no desktop', async () => {
    status = { desktop: false };
    await start();
    await elapse(3_600_000);
    assert.deepEqual(asked, ['GET']);
  });

  test('counts down, and input in the guest takes the notice away', async () => {
    status = { desktop: true, after: 1800, closesIn: 119.4, grace: 900 };
    await start();
    assert.match(title(), /closes in 2:00/);
    await elapse(3000);
    assert.match(title(), /closes in 1:57/);
    status = { desktop: true, after: 1800, noticeIn: 1798, grace: 900 }; // the broker saw a key
    await elapse(2000);
    assert.equal(stage.children.length, 0);
    assert.deepEqual(asked, ['GET', 'GET'], 'the page itself sent nothing');
  });

  test('input in the page cancels it, once', async () => {
    status = (method) => (method === 'POST' ? { desktop: true, noticeIn: 1800 } : { desktop: true, closesIn: 60, grace: 0 });
    await start();
    within.on.pointermove({ screenX: 5, screenY: 5 });
    within.on.pointermove({ screenX: 5, screenY: 5 }); // the notice appeared under it
    assert.equal(stage.children.length, 1);
    within.on.pointermove({ screenX: 6, screenY: 5 });
    within.on.keydown({});
    await flush();
    assert.equal(title(), 'You stay connected'); // so that a click still lands on it
    await elapse(2000);
    assert.equal(stage.children.length, 0);
    assert.deepEqual(asked, ['GET', 'POST']);
  });

  test('tells of a restart for an update three times, and does not stay', async () => {
    let left = 3700;
    status = () => ({ desktop: true, after: 0, updateIn: Math.max(0, left) });
    await start();
    const seen = [];
    for (; left > -300; left -= 5) {
      await elapse(5000);
      if (title() && title() !== seen.at(-1)) seen.push(title());
    }
    assert.deepEqual(seen.map((t) => t.replace('This desktop restarts for an update ', '')), ['in 60 minutes', 'in 10 minutes', 'in 60 seconds']);
    assert.equal(stage.children.length, 0);
    within.on.keydown({});
    assert.ok(!asked.includes('POST'), 'a key is no yes to the update');
  });

  test('the notice of an unused desktop goes before the one of an update', async () => {
    status = { desktop: true, closesIn: 60, grace: 0, updateIn: 500 };
    await start();
    assert.match(title(), /Nobody uses this desktop/);
  });

  test('the button cancels it', async () => {
    status = { desktop: true, closesIn: 60, grace: 0 };
    await start();
    stage.children[0].children.at(-1).onclick();
    assert.deepEqual(asked, ['GET', 'POST']);
  });

  test('says nothing to the broker without a notice', async () => {
    status = { desktop: true, noticeIn: 900 };
    await start();
    within.on.keydown({});
    within.on.pointerdown({});
    assert.deepEqual(asked, ['GET']);
  });

  test('a server that is away is asked again', async () => {
    status = new Error('Cannot reach the server');
    await start();
    status = { desktop: true, closesIn: 50, grace: 0 };
    await elapse(60_000);
    assert.equal(stage.children.length, 1);
  });

  test('ended says why, and only for this reason', async () => {
    status = { desktop: true, closed: true, grace: 900 };
    const idle = await start();
    assert.match(await idle.ended(), /nobody used the desktop/);
    assert.equal(title(), 'Disconnected');
    assert.equal(await idle.ended(), '', 'once');
    assert.deepEqual(within.on, {});

    stage.children = [];
    status = { desktop: true, noticeIn: 30 };
    assert.equal(await (await start()).ended(), '');
    assert.equal(stage.children.length, 0);
  });

  test('stop leaves nothing behind', async () => {
    status = { desktop: true, closesIn: 60, grace: 0 };
    const idle = await start();
    idle.stop();
    assert.deepEqual([timers, stage.children, within.on], [[], [], {}]);
  });
});

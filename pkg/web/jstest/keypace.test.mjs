import test from 'node:test';
import assert from 'node:assert/strict';
import { paceKeys } from '../static/console/keypace.js';

// A clock that moves only when a test says so, and QEMU's queue: one change leaves
// it every 10 ms, and what does not fit in is lost.
function setup({ late = 0, size = 340 } = {}) {
  let time = 0;
  let next = null;
  const got = [];
  let lost = 0;
  let queue = 0;
  let drained = 0;
  const rfb = {
    sendKey(keysym, code, down) {
      queue = Math.max(0, queue - (time - drained) / 10);
      drained = time;
      if (queue + 1 > size) { lost += 1; return; }
      queue += 1;
      got.push([time, keysym, down]);
    },
  };
  const drop = paceKeys(rfb, {
    now: () => time,
    later: (run, ms) => { next = { run, at: time + ms + late }; return next; },
    stop: () => { next = null; },
  });
  const run = (until = Infinity) => {
    while (next && next.at <= until) { const { run: go, at } = next; next = null; time = at; go(); }
    if (until !== Infinity) time = until;
  };
  return { rfb, got, drop, run, lost: () => lost };
}

const digits = (n) => Array.from({ length: n }, (_, i) => 0x30 + (i * 7) % 10);

for (const late of [0, 4, 1000]) {
  test(`300 digits without a pause arrive whole and in order, with timers ${late} ms late`, () => {
    const s = setup({ late });
    for (const d of digits(300)) { s.rfb.sendKey(d, 'Digit', true); s.rfb.sendKey(d, 'Digit', false); }
    s.run();
    assert.equal(s.lost(), 0);
    assert.deepEqual(s.got.map(([, k, down]) => [k, down]), digits(300).flatMap((d) => [[d, true], [d, false]]));
    if (late === 0) assert.ok(s.got.at(-1)[0] < 8000, `it took ${s.got.at(-1)[0]} ms`);
  });
}

test('typing by hand is never slower', () => {
  const s = setup();
  // 20 characters a second, much faster than people type.
  for (let i = 0; i < 400; i += 1) {
    s.run(i * 25);
    s.rfb.sendKey(0x61, 'KeyA', i % 2 === 0);
    assert.equal(s.got.at(-1)[0], i * 25);
    assert.equal(s.got.length, i + 1);
  }
});

test('a key without a direction is a press and a release', () => {
  const s = setup();
  s.rfb.sendKey(0x61, 'KeyA');
  assert.deepEqual(s.got.map(([, , down]) => down), [true, false]);
});

test('a closed console sends nothing more', () => {
  const s = setup();
  for (const d of digits(300)) s.rfb.sendKey(d, 'Digit');
  const sent = s.got.length;
  s.drop();
  s.run();
  assert.ok(sent < 600);
  assert.equal(s.got.length, sent);
});

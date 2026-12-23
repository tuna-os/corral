// Fingers on a console: T1 to T8 of docs/client-gestures.md.

import assert from 'node:assert/strict';
import { test } from 'node:test';

import { HOLD_MS, touchMachine } from '../static/console/touch.js';

// A machine with a clock that the test turns.
function rig(mode = 'direct') {
  const out = [];
  let now = 0;
  let timers = [];
  const m = touchMachine((a) => out.push(a), {
    mode: () => mode,
    clock: () => now,
    later: (fn, ms) => { const t = { fn, at: now + ms }; timers.push(t); return t; },
    cancel: (t) => { timers = timers.filter((x) => x !== t); },
  });
  const wait = (ms) => {
    now += ms;
    const due = timers.filter((t) => t.at <= now);
    timers = timers.filter((t) => t.at > now);
    due.forEach((t) => t.fn());
  };
  const down = (...pts) => pts.forEach(([x, y], id) => m.start(id, x, y));
  const up = (n = 1) => { for (let id = 0; id < n; id++) m.end(id); };
  const slide = (from, to, steps = 5) => {
    for (let i = 1; i <= steps; i++) from.forEach(([x, y], id) => m.move(id, x + ((to[id][0] - x) * i) / steps, y + ((to[id][1] - y) * i) / steps));
  };
  return { m, out, wait, down, up, slide, types: () => [...new Set(out.map((a) => a.type))] };
}
const A = [100, 100];
const B = [160, 100];
const C = [220, 100];

test('one, two and three fingers tap left, right and middle (T1 to T3)', () => {
  for (const [pts, button] of [[[A], 0], [[A, B], 2], [[A, B, C], 1]]) {
    const r = rig();
    r.down(...pts);
    r.wait(60);
    r.up(pts.length);
    assert.deepEqual(r.out, [{ type: 'click', button, x: 100, y: 100 }]);
  }
});

test('in trackpad mode a tap clicks at the cursor, so it has no place', () => {
  const r = rig('trackpad');
  r.down(A);
  r.up();
  assert.deepEqual(r.out, [{ type: 'click', button: 0 }]);
});

test('a finger that trembles still taps', () => {
  const r = rig();
  r.down(A);
  r.slide([A], [[106, 104]]);
  r.up();
  assert.deepEqual(r.types(), ['click']);
});

test('the second tap of two lands on the first, for a double-click', () => {
  const r = rig();
  r.down(A); r.up();
  r.wait(200);
  r.down([118, 90]); r.up();
  assert.deepEqual(r.out.map((a) => [a.x, a.y]), [[100, 100], [100, 100]]);
  r.wait(2000);
  r.down([118, 90]); r.up();
  assert.deepEqual([r.out[2].x, r.out[2].y], [118, 90]);
});

test('a drag presses the left button from where it began (T4)', () => {
  const r = rig();
  r.down(A);
  r.slide([A], [[200, 140]]);
  r.up();
  assert.deepEqual(r.out[0], { type: 'press', button: 0, x: 100, y: 100 });
  assert.equal(r.out.at(-2).type, 'move');
  assert.deepEqual(r.out.at(-1), { type: 'release', button: 0, x: 200, y: 140 });
});

test('in trackpad mode a drag moves the cursor and presses nothing (T4)', () => {
  const r = rig('trackpad');
  r.down(A);
  r.slide([A], [[200, 140]]);
  r.up();
  assert.deepEqual(r.types(), ['nudge']);
});

test('two fingers scroll and three move the view (T5, T8)', () => {
  let r = rig();
  r.down(A, B);
  r.slide([A, B], [[100, 200], [160, 200]]);
  r.up(2);
  assert.deepEqual(r.types(), ['scroll']);
  r = rig();
  r.down(A, B, C);
  r.slide([A, B, C], [[40, 100], [100, 100], [160, 100]]);
  r.up(3);
  assert.deepEqual(r.types(), ['pan']);
});

test('a long press is a right click, and moving away takes it back (T6)', () => {
  let r = rig();
  r.down(A);
  r.wait(HOLD_MS);
  assert.deepEqual(r.types(), ['hold']);
  r.up();
  assert.deepEqual(r.out.at(-1), { type: 'click', button: 2, x: 100, y: 100 });
  r = rig();
  r.down(A);
  r.wait(HOLD_MS);
  r.slide([A], [[180, 100]]);
  r.up();
  assert.deepEqual(r.types(), ['hold']);
});

test('in trackpad mode a long press holds the left button, to drag (T6)', () => {
  const r = rig('trackpad');
  r.down(A);
  r.wait(HOLD_MS);
  r.slide([A], [[180, 100]]);
  r.up();
  assert.deepEqual(r.types(), ['hold', 'press', 'nudge', 'release']);
});

test('a pinch zooms around the fingers and nothing else (T7)', () => {
  const r = rig();
  r.down(A, B);
  r.slide([A, B], [[70, 100], [190, 100]]);
  r.up(2);
  assert.deepEqual(r.types().filter((t) => t !== 'pan'), ['zoom']);
  const zooms = r.out.filter((a) => a.type === 'zoom');
  const factor = zooms.reduce((f, a) => f * a.factor, 1);
  assert.ok(factor > 1.3 && factor <= 2, `zoomed by ${factor}`);
  assert.equal(zooms.at(-1).x, 130);
});

test('one finger moves the view when the bar says so (A3)', () => {
  const r = rig('pan');
  r.down(A);
  r.slide([A], [[180, 100]]);
  r.up();
  assert.deepEqual(r.types(), ['pan']);
});

test('lifting one finger of two does not turn into a drag', () => {
  const r = rig();
  r.down(A, B);
  r.slide([A, B], [[100, 200], [160, 200]]);
  r.m.end(1);
  const before = r.out.length;
  r.slide([[100, 200]], [[100, 300]]);
  r.up();
  assert.equal(r.out.length, before);
});

test('a touch that the system takes away lets go of the button', () => {
  const r = rig();
  r.down(A);
  r.slide([A], [[200, 140]]);
  r.m.cancel();
  assert.equal(r.out.at(-1).type, 'release');
  r.down(A);
  r.up();
  assert.equal(r.out.at(-1).type, 'click');
});

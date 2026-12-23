// What fingers on a console mean. Rules T1 to T8 of docs/client-gestures.md.
//
// This half knows nothing of the page: it takes the touches and emits actions,
// so that it can be tested without a browser. console/view.js carries them out.
//
//   { type: 'click', button, x, y }    a tap; x and y are absent in trackpad mode
//   { type: 'press' | 'release', button, x, y }
//   { type: 'move', x, y }             direct mode: the pointer is at the finger
//   { type: 'nudge', dx, dy }          trackpad mode: move the cursor by this much
//   { type: 'scroll', x, y, dx, dy }
//   { type: 'zoom', factor, x, y }
//   { type: 'pan', dx, dy }
//   { type: 'hold' }                   a long press has begun
//
// Unit tests: pkg/web/jstest/touch.test.mjs.

export const SLOP = 12; // how far a finger wanders during a tap
export const HOLD_MS = 550;
const TAP_MS = 700; // a tap with several fingers may take this long
const AGAIN_MS = 450; // a second tap this soon is a double-click…
const AGAIN_PX = 40; // …and this near it lands exactly on the first one

// By the number of fingers: left, right, middle.
const BUTTON = [0, 0, 2, 1];

const centre = (list) => ({
  x: list.reduce((a, t) => a + t.x, 0) / list.length,
  y: list.reduce((a, t) => a + t.y, 0) / list.length,
});
const spread = (list) => (list.length < 2 ? 0 : Math.hypot(list[0].x - list[1].x, list[0].y - list[1].y));

/**
 * @param emit     called with each action
 * @param mode     () => 'direct' | 'trackpad' | 'pan'. In 'pan' one finger
 *                 moves the zoomed view, for a hand that cannot use three.
 */
export function touchMachine(emit, {
  mode = () => 'direct',
  later = (fn, ms) => setTimeout(fn, ms),
  cancel = (t) => clearTimeout(t),
  clock = () => performance.now(),
} = {}) {
  const at = new Map();
  let kind = null; // wait, drag, hold, scroll, zoom, pan or done
  let how = 'direct'; // the mode when the gesture began
  let most = 0;
  let began = 0;
  let timer = null;
  let first = null; // where the first finger landed
  let from = null; // the centre and the spread that a gesture is measured from
  let last = null;
  let pressed = false;
  let tapped = null;

  const fingers = () => [...at.values()];
  const mark = () => { const c = centre(fingers()); return { ...c, gap: spread(fingers()) }; };
  const release = (p) => {
    if (!pressed) return;
    pressed = false;
    emit({ type: 'release', button: 0, ...(how === 'direct' ? { x: p.x, y: p.y } : {}) });
  };

  function held() {
    timer = null;
    if (kind !== 'wait' || most !== 1 || how === 'pan') return;
    kind = 'hold';
    emit({ type: 'hold' });
    if (how === 'trackpad') { pressed = true; emit({ type: 'press', button: 0 }); }
  }

  function begin(now) {
    if (most === 1) {
      if (how === 'pan') { kind = 'pan'; return true; }
      kind = 'drag';
      if (how === 'direct') { pressed = true; emit({ type: 'press', button: 0, x: first.x, y: first.y }); }
      return true;
    }
    const moved = Math.hypot(now.x - from.x, now.y - from.y);
    const stretched = Math.abs(now.gap - from.gap);
    if (most === 2 && stretched > SLOP * 1.5 && stretched > moved) kind = 'zoom';
    else if (moved > SLOP) kind = most === 2 ? 'scroll' : 'pan';
    else return false;
    return true;
  }

  return {
    start(id, x, y) {
      at.set(id, { x, y });
      if (at.size === 1) {
        kind = 'wait';
        how = mode();
        most = 1;
        began = clock();
        first = { x, y };
        cancel(timer);
        timer = later(held, HOLD_MS);
      } else if (kind === 'wait' || (kind === 'drag' && how === 'trackpad')) {
        // In trackpad mode a finger that moved early only moved the cursor, so
        // the gesture may still turn into one with two fingers.
        kind = 'wait';
        most = Math.max(most, at.size);
        cancel(timer);
      }
      from = mark();
      last = from;
    },

    move(id, x, y) {
      if (!at.has(id) || !kind || kind === 'done') return;
      at.set(id, { x, y });
      const now = mark();
      if (kind === 'wait') {
        if (most === 1 && Math.hypot(x - first.x, y - first.y) <= SLOP) return;
        cancel(timer);
        if (!begin(now)) return;
      }
      const dx = now.x - last.x;
      const dy = now.y - last.y;
      if (kind === 'drag' || (kind === 'hold' && how === 'trackpad')) {
        if (how === 'direct') emit({ type: 'move', x, y });
        else emit({ type: 'nudge', dx, dy });
      } else if (kind === 'hold') {
        // A4: moving away takes a long press back.
        if (Math.hypot(x - first.x, y - first.y) > SLOP * 2) kind = 'done';
      } else if (kind === 'scroll') {
        emit({ type: 'scroll', x: now.x, y: now.y, dx, dy });
      } else if (kind === 'pan') {
        emit({ type: 'pan', dx, dy });
      } else if (kind === 'zoom' && last.gap > 0) {
        emit({ type: 'zoom', factor: now.gap / last.gap, x: now.x, y: now.y });
        if (dx || dy) emit({ type: 'pan', dx, dy });
      }
      last = now;
    },

    end(id) {
      const p = at.get(id);
      if (!p) return;
      at.delete(id);
      if (at.size) {
        // One finger is up. What the others do now is the end of the gesture
        // and not a new one.
        if (kind !== 'wait') { release(p); kind = 'done'; }
        return;
      }
      cancel(timer);
      if (kind === 'wait' && (most === 1 || clock() - began < TAP_MS)) {
        const button = BUTTON[Math.min(most, 3)];
        let where = {};
        if (how !== 'trackpad') {
          where = first;
          const again = tapped && !button && clock() - tapped.t < AGAIN_MS
            && Math.hypot(first.x - tapped.x, first.y - tapped.y) < AGAIN_PX;
          if (again) where = { x: tapped.x, y: tapped.y };
          tapped = button ? null : { ...where, t: clock() };
        }
        emit({ type: 'click', button, ...where });
      } else if (kind === 'hold' && how === 'direct') {
        emit({ type: 'click', button: 2, x: first.x, y: first.y });
      }
      release(p);
      kind = null;
    },

    /** The browser or the system took the touches away. */
    cancel() {
      cancel(timer);
      const p = fingers()[0] || first;
      at.clear();
      if (p) release(p);
      kind = null;
    },
  };
}

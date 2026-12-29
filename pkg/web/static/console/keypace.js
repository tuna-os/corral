// Sends key changes to QEMU no faster than it takes them.
//
// QEMU's VNC server passes one key change to the guest every 10 ms. The rest waits
// in a queue there, and what does not fit in it is lost without a word: a barcode
// scanner that types 300 digits at once lost up to half of them (#1060). So what is
// too fast waits here. Unit tests: pkg/web/jstest/keypace.test.mjs.

// A little slower than QEMU, so that its queue gets shorter and not longer.
const EVERY = 12;
// QEMU's queue takes hundreds of changes. This many go at once, so nobody who types
// by hand ever waits, and a browser that calls timers late catches up.
const BURST = 60;

// paceKeys takes rfb.sendKey, which noVNC itself calls for each key, and puts the
// queue before it. It returns a function that forgets what still waits.
export function paceKeys(rfb, { now = () => performance.now(), later = setTimeout, stop = clearTimeout } = {}) {
  const send = rfb.sendKey.bind(rfb);
  let waiting = [];
  let room = BURST;
  let since = now();
  let timer = null;
  const flush = () => {
    timer = null;
    const at = now();
    room = Math.min(BURST, room + (at - since) / EVERY);
    since = at;
    const n = Math.min(waiting.length, Math.floor(room));
    room -= n;
    for (const key of waiting.splice(0, n)) send(...key);
    if (waiting.length) timer = later(flush, EVERY);
  };
  rfb.sendKey = (keysym, code, down) => {
    // Without down, noVNC means a press and a release.
    if (down === undefined) waiting.push([keysym, code, true], [keysym, code, false]);
    else waiting.push([keysym, code, down]);
    if (timer === null) flush();
  };
  return () => {
    waiting = [];
    if (timer !== null) stop(timer);
    timer = null;
  };
}

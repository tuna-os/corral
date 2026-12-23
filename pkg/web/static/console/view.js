// The window onto a guest's screen: zoom, pan, and touch.
//
// noVNC scales the guest to the element it lives in and works out where the
// pointer is from the canvas on the page. So zooming is only a matter of making
// that element larger than the window around it, and panning is a scroll. The
// guest is told nothing (Z3), and clicks land where they should.
//
// Touch goes through console/touch.js and reaches noVNC as mouse events, since
// its own touch support has no trackpad mode and sends a pinch to the guest.

import { touchMachine } from './touch.js';

const MAX = 6;
const EDGE = 28; // px from the edge where a zoomed view starts to follow

const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));

export function openView(screen, { onZoom = () => {} } = {}) {
  const port = document.createElement('div');
  port.className = 'vnc-port';
  const host = document.createElement('div');
  host.className = 'vnc-zoom';
  port.append(host);
  const cursor = document.createElement('div');
  cursor.className = 'touch-cursor';
  cursor.hidden = true;
  screen.replaceChildren(port, cursor);
  const stop = new AbortController();
  const listen = (el, type, fn, opts) => el.addEventListener(type, fn, { ...opts, signal: stop.signal });

  let zoom = 1;
  const canvas = () => host.querySelector('canvas');

  // Keep the point under (x, y) where it is while the size changes.
  function zoomTo(next, x, y) {
    const z = clamp(next, 1, MAX);
    const to = Math.abs(z - 1) < 0.03 ? 1 : z;
    if (to === zoom) return;
    const box = port.getBoundingClientRect();
    const px = (x ?? box.left + box.width / 2) - box.left;
    const py = (y ?? box.top + box.height / 2) - box.top;
    const fx = (port.scrollLeft + px) / (box.width * zoom);
    const fy = (port.scrollTop + py) / (box.height * zoom);
    zoom = to;
    host.style.width = `${zoom * 100}%`;
    host.style.height = `${zoom * 100}%`;
    port.scrollLeft = fx * box.width * zoom - px;
    port.scrollTop = fy * box.height * zoom - py;
    onZoom(zoom);
    requestAnimationFrame(() => requestAnimationFrame(drawCursor)); // after noVNC has scaled
  }
  function pan(dx, dy) {
    port.scrollLeft -= dx;
    port.scrollTop -= dy;
    drawCursor();
  }

  // ── The mouse, as noVNC sees it ───────────────────────────────
  // It takes the pointer for the whole window once a button is down, and gives
  // it back when the window hears of the release.
  let buttonDown = false;
  function mouse(type, x, y, button = 0) {
    const el = canvas();
    if (!el) return;
    (buttonDown && type !== 'mousedown' ? window : el).dispatchEvent(new MouseEvent(type, {
      clientX: x, clientY: y, button, bubbles: true, cancelable: true, view: window,
    }));
    if (type === 'mousedown') buttonDown = true;
    if (type === 'mouseup') buttonDown = false;
  }
  function wheel(x, y, dx, dy) {
    canvas()?.dispatchEvent(new WheelEvent('wheel', {
      clientX: x, clientY: y, deltaX: dx, deltaY: dy, bubbles: true, cancelable: true,
    }));
  }

  // ── The trackpad cursor, as a share of the guest's screen ─────
  const spot = { x: 0.5, y: 0.5 };
  function where() {
    const box = canvas()?.getBoundingClientRect();
    return box ? { x: box.left + spot.x * box.width, y: box.top + spot.y * box.height } : { x: 0, y: 0 };
  }
  function drawCursor() {
    if (cursor.hidden) return;
    const box = screen.getBoundingClientRect();
    const p = where();
    cursor.style.translate = `${p.x - box.left - screen.clientLeft}px ${p.y - box.top - screen.clientTop}px`;
  }
  function nudge(dx, dy) {
    const box = canvas()?.getBoundingClientRect();
    if (!box?.width) return;
    // A quick stroke crosses the screen, a slow one lands on a pixel.
    const speed = clamp(Math.hypot(dx, dy) / 6, 0.8, 2.6);
    spot.x = clamp(spot.x + (dx * speed) / box.width, 0, 1 - 1 / box.width);
    spot.y = clamp(spot.y + (dy * speed) / box.height, 0, 1 - 1 / box.height);
    let p = where();
    const view = port.getBoundingClientRect();
    const over = (v, lo, hi) => (v < lo + EDGE ? v - lo - EDGE : v > hi - EDGE ? v - hi + EDGE : 0);
    port.scrollLeft += over(p.x, view.left, view.right);
    port.scrollTop += over(p.y, view.top, view.bottom);
    p = where();
    drawCursor();
    mouse('mousemove', p.x, p.y);
  }

  // ── Touch ─────────────────────────────────────────────────────
  let mode = 'direct';
  let panning = false;
  let nextButton = 0; // the bar can make the next tap a right or middle click
  let onClick = () => {};
  const machine = touchMachine((a) => {
    const p = a.x === undefined ? where() : a;
    switch (a.type) {
      case 'click': {
        const button = a.button || nextButton;
        nextButton = 0;
        mouse('mousemove', p.x, p.y);
        mouse('mousedown', p.x, p.y, button);
        mouse('mouseup', p.x, p.y, button);
        onClick();
        break;
      }
      case 'press': mouse('mousemove', p.x, p.y); mouse('mousedown', p.x, p.y); break;
      case 'release': mouse('mouseup', p.x, p.y); break;
      case 'move': mouse('mousemove', a.x, a.y); break;
      case 'nudge': nudge(a.dx, a.dy); break;
      // The content follows the finger, as everywhere else on a touch screen.
      case 'scroll': { const q = mode === 'trackpad' ? where() : a; wheel(q.x, q.y, -a.dx * 1.6, -a.dy * 1.6); break; }
      case 'zoom': zoomTo(zoom * a.factor, a.x, a.y); break;
      case 'pan': pan(a.dx, a.dy); break;
      case 'hold': navigator.vibrate?.(15); break;
      default:
    }
  }, { mode: () => (panning ? 'pan' : mode) });

  const each = (e, fn) => { for (const t of e.changedTouches) fn(t.identifier, t.clientX, t.clientY); };
  const take = (e) => {
    if (!canvas()) return false; // a message with a button is showing
    // Neither noVNC's touch support nor the browser's zoom and mouse events.
    e.stopPropagation();
    if (e.cancelable) e.preventDefault();
    return true;
  };
  const opts = { capture: true, passive: false };
  listen(port, 'touchstart', (e) => { if (take(e)) each(e, machine.start); }, opts);
  listen(port, 'touchmove', (e) => { if (take(e)) each(e, machine.move); }, opts);
  listen(port, 'touchend', (e) => { if (take(e)) each(e, machine.end); }, opts);
  listen(port, 'touchcancel', (e) => { if (take(e)) machine.cancel(); }, opts);

  // ── Pinch on a trackpad ───────────────────────────────────────
  // Browsers report it as a wheel with Ctrl set, though nobody holds Ctrl. With
  // the key really down it is Ctrl+wheel, which belongs to the guest (Z2).
  let ctrl = false;
  const watchCtrl = (e) => { ctrl = e.type === 'keydown' ? e.ctrlKey || e.key === 'Control' : e.ctrlKey && e.key !== 'Control'; };
  listen(window, 'keydown', watchCtrl, { capture: true });
  listen(window, 'keyup', watchCtrl, { capture: true });
  listen(window, 'blur', () => { ctrl = false; });
  listen(port, 'wheel', (e) => {
    if (!e.ctrlKey || ctrl) return;
    e.preventDefault();
    e.stopPropagation();
    zoomTo(zoom * Math.exp(-e.deltaY / 100), e.clientX, e.clientY);
  }, opts);
  // Safari has its own events for it.
  let pinchFrom = 1;
  listen(port, 'gesturestart', (e) => { e.preventDefault(); pinchFrom = zoom; }, opts);
  listen(port, 'gesturechange', (e) => { e.preventDefault(); if (!e.touches) zoomTo(pinchFrom * e.scale, e.clientX, e.clientY); }, opts);

  // ── Z4: a zoomed view follows a mouse that nears its edge ─────
  let drift = null;
  let frame = 0;
  const step = () => {
    frame = 0;
    if (!drift || zoom === 1) return;
    port.scrollLeft += drift.x;
    port.scrollTop += drift.y;
    frame = requestAnimationFrame(step);
  };
  listen(window, 'mousemove', (e) => {
    if (!e.isTrusted) return;
    drift = null;
    if (zoom === 1) return;
    const b = port.getBoundingClientRect();
    if (e.clientX < b.left || e.clientX > b.right || e.clientY < b.top || e.clientY > b.bottom) return;
    const pull = (v, lo, hi) => (v < lo + EDGE ? (v - lo - EDGE) / 3 : v > hi - EDGE ? (v - hi + EDGE) / 3 : 0);
    const x = pull(e.clientX, b.left, b.right);
    const y = pull(e.clientY, b.top, b.bottom);
    if (!x && !y) return;
    drift = { x, y };
    if (!frame) frame = requestAnimationFrame(step);
  }, { capture: true });
  listen(port, 'mouseleave', () => { drift = null; });

  const resized = new ResizeObserver(drawCursor);
  resized.observe(screen);

  return {
    host,
    zoom: () => zoom,
    zoomBy: (factor) => zoomTo(zoom * factor),
    resetZoom: () => zoomTo(1),
    setTouchMode(next) {
      mode = next;
      cursor.hidden = next !== 'trackpad';
      drawCursor();
    },
    setPanning(on) { panning = on; },
    setNextButton(button, used = () => {}) { nextButton = button; onClick = used; },
    close() {
      machine.cancel();
      stop.abort();
      resized.disconnect();
      cancelAnimationFrame(frame);
      cursor.remove();
    },
  };
}

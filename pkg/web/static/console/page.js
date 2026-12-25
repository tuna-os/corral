// The standalone console page (/console/{ns}/{name}, served by
// pkg/web/consolepage.go): one VM's VNC console and nothing else, for scripts
// and browser automation. Its contract:
//
//   - body[data-connected] is "true" while the console is up and "false"
//     otherwise. #vnc-screen carries the same flag, as in the dashboard.
//   - #vnc-canvas is the noVNC canvas. It gets keyboard focus on every
//     connect, so keys go to the guest.
//   - After a disconnect the page reconnects by itself. A guest reboot, a
//     logout that restarts the display server, and a VM that is not running
//     yet all end up connected again with no reload.
//   - A VDI desktop that nobody used is the exception: Corral closed it to stop
//     it. The page waits for a key, a click or a touch, and body[data-idle] is
//     "true" meanwhile.
//
// Unit tests: pkg/web/jstest/consolepage.test.mjs.

// The wait before reconnect attempt n (counted from 0): 1 s, 2 s, 4 s, then
// every 5 s.
export function retryDelay(attempt) {
  return Math.min(1000 * 2 ** attempt, 5000);
}

// open is openVNC, or a fake in the tests; schedule is setTimeout. watch(vm) is
// watchIdle for the desktop, and input(fn) calls fn once when somebody is there.
export function runConsolePage({ body, screen, status, open, schedule = setTimeout, watch = () => null, input = () => {} }) {
  const vm = { namespace: body.dataset.namespace, name: body.dataset.vm, context: body.dataset.context || '' };
  const scale = body.dataset.scale === 'fit' ? 'fit' : 'one';
  let attempt = 0;

  const setConnected = (on) => {
    body.dataset.connected = String(on);
    screen.dataset.connected = String(on);
  };
  const retry = (why) => {
    setConnected(false);
    const wait = retryDelay(attempt++);
    status.textContent = `${why} Reconnecting in ${wait / 1000} s…`;
    schedule(connect, wait);
  };

  async function connect() {
    status.textContent = 'Connecting…';
    let session;
    try {
      session = await open(screen, vm);
    } catch (e) {
      retry(`VNC failed: ${e.message}.`);
      return;
    }
    session.setScale(scale);
    const canvas = screen.querySelector('canvas');
    if (canvas) canvas.id = 'vnc-canvas';
    let ended = false;
    let idle = null;
    session.on('connect', () => {
      attempt = 0;
      setConnected(true);
      status.textContent = 'Connected.';
      idle?.stop();
      idle = watch(vm);
      session.focus();
    });
    session.on('disconnect', () => {
      if (ended) return;
      ended = true;
      setConnected(false);
      session.close(); // it still holds listeners on the window
      const again = () => retry('Console disconnected.');
      if (!idle) { again(); return; }
      idle.ended().then((why) => {
        if (!why) { again(); return; }
        body.dataset.idle = 'true';
        status.textContent = 'Press a key or click to connect again.';
        input(() => { delete body.dataset.idle; idle.clear(); connect(); });
      });
    });
  }

  return connect();
}

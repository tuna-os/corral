// RDP console transport: IronRDP through the RDCleanPath proxy (ADR-0002).
// The open/close contract is the one in console/vnc.js. Unit tests:
// pkg/web/jstest/console.test.mjs.
//
// Two vendored modules make the client. iron-remote-desktop.js is the
// <iron-remote-desktop> element: canvas, mouse, keyboard, clipboard.
// iron-remote-desktop-rdp.js is the RDP client itself, as WebAssembly. It is
// several megabytes, so both load only when an RDP console opens.

import { rdpURL } from '../api.js';

let loading = null;
function loadIronRDP() {
  loading ??= Promise.all([
    import('../vendor/iron-remote-desktop-rdp.js'),
    import('../vendor/iron-remote-desktop.js'), // defines the element
  ]).then(async ([rdp]) => {
    await rdp.init('ERROR');
    return rdp;
  }).catch((e) => { loading = null; throw e; });
  return loading;
}

// IronErrorKind and the RDCleanPath codes, from the modules' type files.
const KIND = { wrongPassword: 1, logonFailure: 2, accessDenied: 3, cleanPath: 4, proxy: 5, negotiation: 6 };
const UNREACHABLE = 103;
const TLS_FAILED = 105;
const PLAIN_TLS = 0x4000; // Corral's own, see pkg/web/rdcleanpath.go
const proxyCode = (e) => (typeof e?.kind === 'function' && e.kind() === KIND.cleanPath ? e.rdcleanpathDetails?.()?.errorCode : undefined);

/** What went wrong, for the operator. IronRDP's errors are not Error objects. */
export function rdpProblem(e, { signedIn = true } = {}) {
  if (typeof e?.kind !== 'function') return e?.message || String(e);
  switch (e.kind()) {
    case KIND.wrongPassword:
    case KIND.logonFailure: return 'The guest did not accept the user name and password.';
    case KIND.accessDenied: return 'The guest does not let this user sign in with RDP.';
    case KIND.proxy: return 'Corral did not accept the connection, or it was cut.';
    case KIND.negotiation:
      return signedIn ? 'The guest and Corral have no RDP security mode in common.'
        : 'This guest needs a user name and password before it shows its screen.';
    case KIND.cleanPath: {
      const code = proxyCode(e);
      if (code === UNREACHABLE) return 'Nothing answers RDP on the guest. Turn on remote desktop in the guest, and check its firewall.';
      if (code === TLS_FAILED) return 'The guest did not complete the encrypted connection.';
      return 'The guest offers no encrypted RDP connection.';
    }
    default: {
      // The first line says what failed. The rest is a trace.
      const line = String(e.backtrace?.() || '').split('\n')[0].trim();
      return line || 'The RDP client gave no reason.';
    }
  }
}

// RDP takes a width that is a multiple of 4, and 200 to 8192 pixels each way.
export function desktopSizeFor(width, height) {
  const fit = (v) => Math.max(200, Math.min(8192, Math.floor(v)));
  return { width: fit(width) & ~3, height: fit(height) & ~1 };
}

// The end of a session, without the client's own notes about where it was:
// "[Some::State] reason: server ended the session with error info: [x] Text".
export function endReason(text = '') {
  return text.replace(/^.*error info: /s, '').replace(/^(\[[^\]]*\]\s*)+/, '').trim();
}

const FIT = 1; // ScreenScale.Fit
const RESIZE_AFTER = 400; // ms without another change of size

/**
 * Opens an RDP session in `screen`. Resolves once the guest has accepted it.
 * Without both a user name and a password, the guest shows its own sign-in
 * screen, if it allows that. `onEnd` gets the guest's reason when the session
 * ends by itself, not after close().
 */
export async function openRDP(screen, vm, { username, password, domain, onEnd } = {}, load = loadIronRDP) {
  const rdp = await load();
  const el = document.createElement('iron-remote-desktop');
  el.setAttribute('scale', 'fit');
  el.setAttribute('flexcenter', 'true');
  el.module = rdp.Backend;
  const ready = new Promise((resolve) => {
    el.addEventListener('ready', (e) => resolve(e.detail.irgUserInteraction), { once: true });
  });
  screen.replaceChildren(el);
  const ui = await ready;

  let size = desktopSizeFor(screen.clientWidth, screen.clientHeight);
  const signedIn = !!(username && password);
  // `nla` offers network level authentication: the guest checks the password
  // before it starts a session. Only such a guest, and Corral's integrated
  // display, is asked to follow the size of the console. The others are mostly
  // xrdp, which refuses to tell a client as old as IronRDP says it is (build 0)
  // about a new size, but changes the session behind it anyway, so a part of the
  // desktop would be missing.
  let resizes = false;
  const connect = (nla) => {
    resizes = nla || !!vm.integratedDisplay;
    const config = ui.configBuilder()
      .withDestination(`${vm.name}:3389`)
      .withProxyAddress(rdpURL(vm))
      .withAuthToken('corral') // needed by the client. Corral checks the page's own sign-in.
      .withDesktopSize(size)
      .withExtension(rdp.displayControl(resizes))
      .withExtension(rdp.enableCredssp(nla));
    if (signedIn) config.withExtension(rdp.credentialsCallback(() => ({ username, password, domain: domain || undefined })));
    return ui.connect(config.build());
  };

  let info;
  try {
    info = await connect(signedIn).catch((e) => {
      if (signedIn && proxyCode(e) === PLAIN_TLS) return connect(false);
      throw e;
    });
  } catch (e) {
    el.remove();
    throw new Error(rdpProblem(e, { signedIn }));
  }
  ui.setVisibility(true);

  // The desktop is always scaled to fit, for a guest that keeps its own size.
  let timer = null;
  const watch = new ResizeObserver(() => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      const next = desktopSizeFor(screen.clientWidth, screen.clientHeight);
      if (next.width === size.width && next.height === size.height) return;
      size = next;
      if (resizes) ui.resize(size.width, size.height);
      ui.setScale(FIT);
    }, RESIZE_AFTER);
  });
  watch.observe(screen);

  let live = true;
  const stop = () => {
    live = false;
    clearTimeout(timer);
    watch.disconnect();
  };
  info.run().then((end) => endReason(end?.reason?.()), (e) => endReason(rdpProblem(e))).then((reason) => {
    if (!live) return; // closed by us
    stop();
    onEnd?.(reason);
  });

  return {
    ctrlAltDel() { if (live) ui.ctrlAltDel(); },
    focus() { el.focus(); },
    blur() { el.blur(); },
    close() {
      if (live) {
        stop();
        try { ui.shutdown(); } catch { /* already gone */ }
      }
      el.remove();
    },
  };
}

// Unit tests for the console transports (pkg/web/static/console/*.js): the
// key encoding, and the open/close contract with the vendored libraries
// replaced by fakes. The real noVNC handshake is ui-smoke's to check.

import assert from 'node:assert/strict';
import { beforeEach, describe, test } from 'node:test';

import './dom-stub.mjs';
import { openRDP } from '../static/console/rdp.js';
import { openTTY, pastedLines } from '../static/console/tty.js';
import { chordFor, keysymFor } from '../static/console/vnc.js';

globalThis.location = { protocol: 'http:', host: 'corral.test' };

describe('keysymFor', () => {
  test('Return and Tab have their own keysyms', () => {
    assert.equal(keysymFor('\n'), 0xff0d);
    assert.equal(keysymFor('\t'), 0xff09);
  });

  test('Latin-1 is its own code point', () => {
    assert.equal(keysymFor('a'), 0x61);
    assert.equal(keysymFor('é'), 0xe9);
  });

  test('the rest of Unicode sets 0x01000000', () => {
    assert.equal(keysymFor('€'), 0x010020ac);
    assert.equal(keysymFor('😀'), 0x0101f600);
  });
});

describe('chordFor', () => {
  test('Ctrl+Alt+Fn', () => {
    assert.deepEqual(chordFor('f1'), [[0xffe3, 'ControlLeft'], [0xffe9, 'AltLeft'], [0xffbe, 'F1']]);
    assert.deepEqual(chordFor('f7'), [[0xffe3, 'ControlLeft'], [0xffe9, 'AltLeft'], [0xffc4, 'F7']]);
  });

  test('PrtSc', () => {
    assert.deepEqual(chordFor('print'), [[0xff61, 'PrintScreen']]);
  });
});

describe('openTTY', () => {
  let sockets;
  let terms;
  let watched;
  let screen;
  beforeEach(() => {
    sockets = [];
    terms = [];
    watched = new Set();
    globalThis.ResizeObserver = class {
      observe(el) { watched.add(el); }
      disconnect() { watched.clear(); }
    };
    screen = { listeners: new Map(), addEventListener(ev, fn) { this.listeners.set(ev, fn); }, removeEventListener(ev) { this.listeners.delete(ev); } };
    globalThis.Terminal = class {
      constructor() { this.written = []; terms.push(this); }
      loadAddon() {}
      open(el) { this.el = el; }
      write(s) { this.written.push(s); }
      onData(fn) { this.dataFn = fn; }
      attachCustomKeyEventHandler(fn) { this.keyFn = fn; }
      focus() {}
      dispose() { this.disposed = true; }
    };
    globalThis.FitAddon = { FitAddon: class { fit() {} } };
    globalThis.WebSocket = class {
      static OPEN = 1;
      constructor(url) { this.url = url; this.sent = []; this.readyState = 1; sockets.push(this); }
      send(d) { this.sent.push(d); }
      close() { this.closed = true; }
    };
  });

  test('the key bar sends keys, and its Ctrl holds for one typed character', () => {
    const tty = openTTY(screen, { namespace: 'ns', name: 'vm1' });
    const sent = () => sockets[0].sent.splice(0).map((d) => new TextDecoder().decode(d));
    let mods = { ctrl: true };
    tty.onType(() => { const m = mods; mods = {}; return m; });
    tty.pressKey('up', {});
    terms[0].dataFn('c');
    terms[0].dataFn('c');
    assert.deepEqual(sent(), ['\x1b[A', '\x03', 'c']);
    tty.close();
  });

  test('connects the VM serial socket and types into it', () => {
    openTTY(screen, { namespace: 'ns', name: 'vm1', context: 'lab' });
    assert.equal(sockets[0].url, 'ws://corral.test/api/tty/ns/vm1?context=lab');
    assert.equal(sockets[0].binaryType, 'arraybuffer');
    terms[0].dataFn('ls\r');
    assert.deepEqual([...sockets[0].sent[0]], [...new TextEncoder().encode('ls\r')]);
  });

  test('says when the server hangs up', () => {
    let told = 0;
    openTTY(screen, { namespace: 'ns', name: 'vm1' }, { onClose: () => { told++; } });
    sockets[0].onclose();
    assert.match(terms[0].written.join(''), /\[disconnected\]/);
    assert.equal(told, 1);
  });

  test('leaves Ctrl+C to the guest, and takes copy and paste with Shift', () => {
    openTTY(screen, { namespace: 'ns', name: 'vm1' });
    const key = (code, mods) => terms[0].keyFn({ type: 'keydown', code, preventDefault() {}, ...mods });
    terms[0].hasSelection = () => false;
    assert.equal(key('KeyC', { ctrlKey: true }), true);
    assert.equal(key('KeyC', { ctrlKey: true, shiftKey: true }), false);
    assert.equal(key('KeyV', { ctrlKey: true, shiftKey: true }), false);
  });

  test('a paste of one line is not a paste of several', () => {
    assert.equal(pastedLines('ls -l\n'), 0);
    assert.equal(pastedLines('a\r\nb\r\n'), 2);
    assert.equal(pastedLines('a\nb\nc'), 3);
  });

  test('close releases the socket, the terminal and the resize listener', () => {
    const s = openTTY(screen, { namespace: 'ns', name: 'vm1' });
    assert.equal(watched.size, 1);
    s.close();
    assert.equal(sockets[0].closed, true);
    assert.equal(terms[0].disposed, true);
    assert.equal(watched.size, 0);
    assert.equal(screen.listeners.size, 0);
    // The socket's own close event arrives after: nothing is written to a
    // terminal that is gone.
    sockets[0].onclose();
    assert.deepEqual(terms[0].written, []);
  });
});

describe('openRDP', () => {
  let made;
  let sizes;
  beforeEach(() => {
    made = { configs: [], results: [], calls: [] };
    sizes = [];
    globalThis.ResizeObserver = class {
      constructor(fn) { this.fn = fn; sizes.push(this); }
      observe() {}
      disconnect() { this.off = true; }
    };
    const ui = {
      configBuilder() {
        const cfg = { ext: {} };
        const b = {
          withDestination(v) { cfg.destination = v; return b; },
          withProxyAddress(v) { cfg.proxy = v; return b; },
          withAuthToken(v) { cfg.token = v; return b; },
          withDesktopSize(v) { cfg.size = v; return b; },
          withExtension([k, v]) { cfg.ext[k] = v; return b; },
          build: () => cfg,
        };
        return b;
      },
      async connect(cfg) {
        made.configs.push(cfg);
        const result = made.results.shift();
        if (result) throw result;
        return { run: () => new Promise((resolve, reject) => { made.end = resolve; made.break = reject; }) };
      },
      setVisibility() {},
      setScale() { made.calls.push('scale'); },
      resize(w, h) { made.calls.push(`resize ${w}x${h}`); },
      ctrlAltDel() { made.calls.push('cad'); },
      shutdown() { made.calls.push('shutdown'); },
    };
    globalThis.document = { createElement: (tag) => {
      made.el = {
        tag, attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, focus() {}, blur() {}, remove() { this.gone = true; },
        // The real element says it is ready some time after it is on the page.
        addEventListener(type, fn) { if (type === 'ready') this.ready = () => fn({ detail: { irgUserInteraction: ui } }); },
      };
      return made.el;
    } };
  });

  const ext = (name) => (value) => [name, value];
  const module = {
    Backend: 'the RDP module', displayControl: ext('resize'), enableCredssp: ext('nla'), credentialsCallback: ext('login'),
  };
  const screen = () => ({ clientWidth: 1071, clientHeight: 531, replaceChildren(el) { this.child = el; setImmediate(el.ready); } });
  const guest = { namespace: 'ns', name: 'win11' };
  const open = (options = {}, el = screen()) => openRDP(el, guest, { username: 'u', password: 'p', ...options }, async () => module);
  const ironError = (kind, errorCode, trace = '') => ({
    kind: () => kind, backtrace: () => trace, rdcleanpathDetails: () => (errorCode ? { errorCode } : undefined),
  });
  const settle = () => new Promise((r) => { setImmediate(r); });

  test('connects through the RDCleanPath proxy with the credentials', async () => {
    const el = screen();
    await open({ domain: 'CORP' }, el);
    assert.equal(el.child.tag, 'iron-remote-desktop');
    assert.equal(el.child.module, 'the RDP module');
    const [cfg] = made.configs;
    assert.deepEqual(cfg.ext.login(), { username: 'u', password: 'p', domain: 'CORP' });
    delete cfg.ext.login;
    assert.deepEqual(cfg, {
      destination: 'win11:3389', proxy: 'ws://corral.test/api/rdp/ns/win11?rdcleanpath=1', token: 'corral',
      size: { width: 1068, height: 530 }, ext: { nla: true, resize: true },
    });
  });

  test('without credentials the guest asks for them itself', async () => {
    await open({ username: '', password: '' });
    assert.deepEqual(made.configs[0].ext, { nla: false, resize: false });
  });

  test('a guest that wants plain TLS gets a second connection, with the same credentials', async () => {
    made.results = [ironError(4, 0x4000)];
    await open();
    assert.equal(made.configs.length, 2);
    assert.equal(made.configs[1].ext.nla, false);
    assert.equal(made.configs[1].ext.login().password, 'p');
  });

  test('a failed connection says why and leaves nothing behind', async () => {
    for (const [error, said] of [
      [ironError(1), /did not accept the user name/],
      [ironError(4, 103), /Nothing answers RDP/],
      [ironError(4, 105), /encrypted connection/],
      [ironError(0, 0, 'connect: boom\n  at somewhere'), /^connect: boom$/],
      [new Error('refused'), /^refused$/],
    ]) {
      made.results = [error];
      await assert.rejects(open(), (e) => said.test(e.message));
      assert.equal(made.el.gone, true);
    }
    made.results = [ironError(6)];
    await assert.rejects(open({ username: '', password: '' }), /needs a user name and password/);
  });

  test('the guest follows the size of the console, if it can', async () => {
    const wait = () => new Promise((r) => { setTimeout(r, 450); });
    const el = screen();
    await open({}, el);
    el.clientWidth = 803; el.clientHeight = 601;
    sizes[0].fn();
    sizes[0].fn();
    await wait();
    assert.deepEqual(made.calls, ['resize 800x600', 'scale']);

    made.calls = [];
    made.results = [ironError(4, 0x4000)];
    const plain = screen();
    await open({}, plain);
    plain.clientWidth = 900;
    sizes[1].fn();
    await wait();
    assert.deepEqual(made.calls, ['scale']);
  });

  test('the integrated display follows the size of the console, without a sign-in', async () => {
    const el = screen();
    await openRDP(el, { ...guest, integratedDisplay: true }, { username: '', password: '' }, async () => module);
    assert.deepEqual(made.configs[0].ext, { nla: false, resize: true });
    el.clientWidth = 803; el.clientHeight = 601;
    sizes[0].fn();
    await new Promise((r) => { setTimeout(r, 450); });
    assert.deepEqual(made.calls, ['resize 800x600', 'scale']);
  });

  test('onEnd gets the reason when the guest ends the session', async () => {
    const ends = [];
    await open({ onEnd: (r) => ends.push(r) });
    made.end({ reason: () => '[A::B] reason: server ended the session with error info: [Protocol] Logged off' });
    await settle();
    assert.deepEqual(ends, ['Logged off']);
    assert.equal(sizes[0].off, true);
  });

  test('close shuts the session down, once and without onEnd', async () => {
    const ends = [];
    const s = await open({ onEnd: (r) => ends.push(r) });
    s.ctrlAltDel();
    s.close();
    s.close();
    s.ctrlAltDel();
    made.end({ reason: () => 'closed' });
    await settle();
    assert.deepEqual(made.calls, ['cad', 'shutdown']);
    assert.deepEqual(ends, []);
    assert.equal(made.el.gone, true);
  });
});

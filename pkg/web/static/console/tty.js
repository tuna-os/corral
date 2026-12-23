// Serial console transport: xterm.js over the VM's (or container's) TTY
// WebSocket. The open/close contract is the one in console/vnc.js.
//
// Terminal and FitAddon are the vendored classic scripts index.html loads.

import { wsURL } from '../api.js';
import { confirmAction } from '../ui/ask.js';
import { terminalKey, terminalText } from './keys.js';

const isMac = () => /Mac|iPhone|iPad/.test(navigator.platform);

/** How many lines a paste would run, when that is more than one. */
export function pastedLines(text) {
  const lines = text.replace(/[\r\n]+$/, '').split(/\r\n?|\n/).length;
  return lines > 1 ? lines : 0;
}

// `onClose` runs when the connection ends by itself, not after close().
export function openTTY(screen, vm, { onClose } = {}) {
  const term = new Terminal({ fontSize: 14, theme: { background: '#000000' }, cursorBlink: true });
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open(screen);
  fit.fit();
  const resize = new ResizeObserver(() => fit.fit());
  resize.observe(screen);

  // Ctrl+C is the guest's interrupt, so copy and paste take Shift, as in any
  // terminal. The browser itself pastes on Ctrl+Shift+V; xterm only has to
  // leave that key alone.
  term.attachCustomKeyEventHandler((e) => {
    const chord = isMac() ? e.metaKey && !e.ctrlKey : e.ctrlKey && e.shiftKey;
    if (!chord || e.altKey) return true;
    if (e.code === 'KeyC') {
      if (e.type === 'keydown' && term.hasSelection()) navigator.clipboard?.writeText(term.getSelection()).catch(() => {});
      e.preventDefault(); // Chrome opens its inspector on this key
      return false;
    }
    if (e.code === 'KeyV') return false;
    if (e.code === 'Equal' || e.code === 'Minus') {
      if (e.type === 'keydown') {
        term.options.fontSize = Math.max(8, Math.min(32, term.options.fontSize + (e.code === 'Equal' ? 1 : -1)));
        fit.fit();
      }
      e.preventDefault();
      return false;
    }
    return true;
  });
  // Each pasted line would run as a command, unless the shell says that it can
  // tell a paste from typing (bracketed paste).
  const onPaste = async (e) => {
    const text = e.clipboardData?.getData('text/plain') || '';
    const lines = pastedLines(text);
    if (!lines || term.modes?.bracketedPasteMode) return;
    e.preventDefault();
    e.stopPropagation();
    const shown = text.split(/\r\n?|\n/).slice(0, 8);
    if (await confirmAction({
      title: `Paste ${lines} lines into ${vm.name}?`,
      items: lines > 8 ? [...shown, `… and ${lines - 8} more`] : shown,
      note: 'A shell runs each line as it arrives.',
      action: 'Paste',
      danger: true,
    })) term.paste(text);
    term.focus();
  };
  screen.addEventListener('paste', onPaste, true);

  const ws = new WebSocket(wsURL('tty', vm));
  ws.binaryType = 'arraybuffer';
  const enc = new TextEncoder();
  let closed = false;
  ws.onmessage = (e) => term.write(new Uint8Array(e.data));
  ws.onclose = () => {
    if (closed) return;
    term.write('\r\n\x1b[33m[disconnected]\x1b[0m\r\n');
    onClose?.();
  };
  const send = (d) => { if (ws.readyState === WebSocket.OPEN) ws.send(enc.encode(d)); };
  // The key bar holds a modifier for the next key, wherever that is typed.
  let takeMods = () => ({});
  term.onData((d) => send(terminalText(d, takeMods())));
  term.focus();

  return {
    focus: () => term.focus(),
    blur: () => term.blur(),
    pressKey(name, mods) { send(terminalKey(name, mods, { application: !!term.modes?.applicationCursorKeysMode })); },
    onType(fn) { takeMods = fn; },
    close() {
      closed = true;
      resize.disconnect();
      screen.removeEventListener('paste', onPaste, true);
      try { ws.close(); } catch { /* already gone */ }
      try { term.dispose(); } catch { /* already gone */ }
    },
  };
}

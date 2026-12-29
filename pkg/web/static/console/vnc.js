// VNC console transport: one noVNC connection to a VM's VNC WebSocket.
//
// The contract every console transport keeps (#288): open*(screen, vm) puts a
// live connection in `screen` and returns a session; session.close() tears it
// down and is safe to call twice. console.js owns the toolbar around it and
// decides when to close. Unit tests: pkg/web/jstest/console.test.mjs.

import { wsURL } from '../api.js';
import { paceKeys } from './keypace.js';
import { KEYS, MODIFIERS } from './keys.js';
import { openView } from './view.js';

// The X11 keysym for a character typed into the guest: Return and Tab have
// their own, Latin-1 is its own code point, and the rest of Unicode is the
// code point with 0x01000000 set.
export function keysymFor(char) {
  const point = char.codePointAt(0);
  if (char === '\n') return 0xff0d;
  if (char === '\t') return 0xff09;
  return point <= 0xff ? point : 0x01000000 | point;
}

// The keysyms and codes for Ctrl+Alt+F1..F7 and PrtSc, as sendChord takes them.
// The rest are keys that the browser, the system or the console itself keeps.
const CHORDS = {
  esc: [[0xff1b, 'Escape']],
  super: [[0xffeb, 'MetaLeft']],
  release: [[0xffe3, 'ControlLeft'], [0xffe9, 'AltLeft']],
  fullscreen: [[0xffe3, 'ControlLeft'], [0xffe9, 'AltLeft'], [0xff0d, 'Enter']],
  end: [[0xffe3, 'ControlLeft'], [0xffe9, 'AltLeft'], [0xff57, 'End']],
};

export function chordFor(key) {
  if (CHORDS[key]) return CHORDS[key];
  if (key === 'print') return [[0xff61, 'PrintScreen']];
  const f = Number(key.slice(1));
  return [[0xffe3, 'ControlLeft'], [0xffe9, 'AltLeft'], [0xffbd + f, `F${f}`]];
}

export async function openVNC(screen, vm, { onZoom } = {}) {
  const { default: RFB } = await import('../vendor/novnc-rfb.esm.js');
  let mode = 'fit';
  // noVNC local scaling fits any window size, and it is how a zoomed view gets
  // larger. Remote resize is opt-in (the guest must support it) and must not
  // ask the guest for a desktop as large as the zoomed view.
  const applyScale = () => {
    const zoomed = view.zoom() > 1;
    rfb.scaleViewport = zoomed || mode === 'fit';
    rfb.resizeSession = !zoomed && mode === 'remote';
  };
  const view = openView(screen, { onZoom: (z) => { applyScale(); onZoom?.(z); } });
  const rfb = new RFB(view.host, wsURL('vnc', vm));
  const dropKeys = paceKeys(rfb);
  applyScale();
  const held = (mods) => Object.keys(MODIFIERS).filter((m) => mods[m]).map((m) => MODIFIERS[m]);
  const chord = (keys) => {
    for (const [keysym, code] of keys) rfb.sendKey(keysym, code, true);
    for (const [keysym, code] of [...keys].reverse()) rfb.sendKey(keysym, code, false);
  };
  return {
    view,
    on: (event, fn) => rfb.addEventListener(event, fn),
    // fit: scale locally; one: 1:1 pixels; remote: ask the guest to resize.
    setScale(next) {
      mode = next;
      view.resetZoom();
      applyScale();
    },
    // Press the keys in order, release them in reverse.
    sendChord(keys) {
      chord(keys);
      rfb.focus();
    },
    // The next two are for the key bar and the touch keyboard, which keep the
    // focus: taking it to the canvas would close the keyboard.
    pressKey(name, mods = {}) { chord([...held(mods), [KEYS[name].sym, KEYS[name].code]]); },
    typeText(text, mods = {}) {
      for (const char of text) chord([...held(mods), [keysymFor(char), '']]);
    },
    keepFocus(on) { rfb.focusOnClick = !on; },
    sendText(text) {
      for (const char of text.replace(/\r\n?/g, '\n')) rfb.sendKey(keysymFor(char), '', undefined);
      rfb.focus();
    },
    ctrlAltDel: () => rfb.sendCtrlAltDel(),
    // Keyboard focus on the canvas, so keys go to the guest.
    focus: () => rfb.focus(),
    blur: () => rfb.blur(),
    close() {
      dropKeys();
      try { rfb.disconnect(); } catch { /* already gone */ }
      view.close();
    },
  };
}

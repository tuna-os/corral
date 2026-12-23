// The keys that a touch keyboard does not have, and the text that it does.
//
// A console takes them in one of two forms: a VNC server wants X11 keysyms, a
// serial line wants the bytes that a terminal would send. Rules T10 and T11 of
// docs/client-gestures.md. Unit tests: pkg/web/jstest/keys.test.mjs.

const F = [0, 'OP', 'OQ', 'OR', 'OS', '[15~', '[17~', '[18~', '[19~', '[20~', '[21~', '[23~', '[24~'];

// name: [keysym, KeyboardEvent.code, what a terminal sends after ESC, or a
// plain character]
export const KEYS = {
  esc: { sym: 0xff1b, code: 'Escape', text: '\x1b' },
  tab: { sym: 0xff09, code: 'Tab', text: '\t' },
  enter: { sym: 0xff0d, code: 'Enter', text: '\r' },
  backspace: { sym: 0xff08, code: 'Backspace', text: '\x7f' },
  up: { sym: 0xff52, code: 'ArrowUp', cursor: 'A' },
  down: { sym: 0xff54, code: 'ArrowDown', cursor: 'B' },
  right: { sym: 0xff53, code: 'ArrowRight', cursor: 'C' },
  left: { sym: 0xff51, code: 'ArrowLeft', cursor: 'D' },
  home: { sym: 0xff50, code: 'Home', cursor: 'H' },
  end: { sym: 0xff57, code: 'End', cursor: 'F' },
  pgup: { sym: 0xff55, code: 'PageUp', seq: '[5~' },
  pgdn: { sym: 0xff56, code: 'PageDown', seq: '[6~' },
  del: { sym: 0xffff, code: 'Delete', seq: '[3~' },
};
for (let n = 1; n <= 12; n++) KEYS[`f${n}`] = { sym: 0xffbd + n, code: `F${n}`, seq: F[n] };

export const MODIFIERS = {
  ctrl: [0xffe3, 'ControlLeft'],
  alt: [0xffe9, 'AltLeft'],
  shift: [0xffe1, 'ShiftLeft'],
  super: [0xffeb, 'MetaLeft'],
};

/** The bytes for a named key on a serial line. */
export function terminalKey(name, mods = {}, { application = false } = {}) {
  const k = KEYS[name];
  const m = 1 + (mods.shift ? 1 : 0) + (mods.alt ? 2 : 0) + (mods.ctrl ? 4 : 0);
  if (k.cursor) {
    if (m > 1) return `\x1b[1;${m}${k.cursor}`;
    return `\x1b${application ? 'O' : '['}${k.cursor}`;
  }
  if (k.seq) {
    if (m === 1) return `\x1b${k.seq}`;
    if (k.seq[0] === 'O') return `\x1b[1;${m}${k.seq[1]}`;
    return `\x1b${k.seq.slice(0, -1)};${m}~`;
  }
  if (name === 'tab' && mods.shift) return '\x1b[Z';
  return (mods.alt ? '\x1b' : '') + k.text;
}

/** What typed text becomes on a serial line while a modifier is held. */
export function terminalText(text, mods = {}) {
  let out = text;
  if (mods.ctrl && text.length === 1) {
    const c = text.toUpperCase().charCodeAt(0);
    if (c >= 0x40 && c <= 0x5f) out = String.fromCharCode(c & 0x1f);
    else if (text === ' ') out = '\0';
    else if (text === '?') out = '\x7f';
  }
  return mods.alt ? `\x1b${out}` : out;
}

/**
 * What a touch keyboard did to a text field. It reports most keys only as a
 * change of the text, with corrections and whole words among them, so the
 * difference is what goes to the guest.
 */
export function typed(before, after) {
  const a = [...before];
  const b = [...after];
  let same = 0;
  while (same < a.length && same < b.length && a[same] === b[same]) same++;
  return { back: a.length - same, text: b.slice(same).join('') };
}

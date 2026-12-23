// The chords a console keeps from the guest. The list is short on purpose,
// because a guest cannot receive a chord that is on it. The Send keys menu
// offers each one. Rules R1 to R7 of docs/client-gestures.md.
//
//   left Ctrl + left Alt, pressed and released alone   let go of the keyboard
//   Ctrl+Alt+Enter (Control+Command+F on a Mac)        full screen
//   Ctrl+Alt+End                                       send Ctrl+Alt+Del
//
// The first of these can be changed in Settings (R8).
//
// Unit tests: pkg/web/jstest/chords.test.mjs.

/** The keys that let go of the keyboard, by the name of the preference. */
export const RELEASE = {
  'ctrl-alt': { keys: ['ControlLeft', 'AltLeft'], label: 'left Ctrl+left Alt', mac: 'left Control+Option' },
  'right-ctrl': { keys: ['ControlRight'], label: 'right Ctrl', mac: 'right Control' },
  'ctrl-alt-shift': { keys: ['ControlLeft', 'AltLeft', 'ShiftLeft'], label: 'left Ctrl+Alt+Shift', mac: 'left Control+Option+Shift' },
};

/**
 * A state machine over key events. down(event) and up(event) return 'release',
 * 'fullscreen', 'cad' or null. AltGr is right Alt, which Windows reports with a
 * left Ctrl, so it must not count as the release chord.
 */
export function chordWatcher({ mac = false, release = 'ctrl-alt' } = {}) {
  const wanted = RELEASE[release].keys;
  const held = new Set();
  let armed = false; // the release keys were all down together
  let spoiled = false; // another key or button was used, so it is a guest chord
  const reset = () => { held.clear(); armed = false; spoiled = false; };
  return {
    reset,
    spoil() { spoiled = true; },
    down(e) {
      if (e.repeat) return null;
      if (!held.size) { armed = false; spoiled = false; }
      held.add(e.code);
      if (!wanted.includes(e.code)) spoiled = true;
      else armed ||= wanted.every((code) => held.has(code));
      const altGr = held.has('AltRight') && !held.has('AltLeft');
      if (e.ctrlKey && e.altKey && !altGr && !e.shiftKey && !e.metaKey) {
        if (e.code === 'Enter' || e.code === 'NumpadEnter') return 'fullscreen';
        if (e.code === 'End') return 'cad';
      }
      if (mac && e.ctrlKey && e.metaKey && e.code === 'KeyF') return 'fullscreen';
      return null;
    },
    up(e) {
      held.delete(e.code);
      // macOS sends no keyup for a key that was let go while Command was down.
      if (e.code.startsWith('Meta')) held.clear();
      if (held.size) return null;
      const letGo = armed && !spoiled;
      reset();
      return letGo ? 'release' : null;
    },
  };
}

/** Watch the keys of `el` and call the matching handler. */
export function bindChords(el, handlers, options = {}) {
  const watch = chordWatcher(options);
  // Capture phase: the console's own listener stops the event, and a reserved
  // chord must not reach it.
  el.addEventListener('keydown', (e) => {
    const chord = watch.down(e);
    if (!chord) return;
    e.preventDefault();
    e.stopPropagation();
    handlers[chord]?.();
  }, true);
  el.addEventListener('keyup', (e) => {
    // After this event, so the console still sends the key's release.
    if (watch.up(e) === 'release') setTimeout(() => handlers.release?.());
  }, true);
  el.addEventListener('pointerdown', () => watch.spoil(), true);
  el.addEventListener('focusout', (e) => { if (!el.contains(e.relatedTarget)) watch.reset(); });
}

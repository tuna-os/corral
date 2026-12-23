//! Keys on their way to a guest: X11 key symbols for a display, bytes for a
//! terminal, and the chord that gives the keyboard back.
//!
//! The rules come from docs/client-gestures.md: every key goes to the guest
//! except the reserved chords, and every key that went down comes up again.

use rune::{Key, KeyEvent, Modifier};

pub const CTRL: u32 = 0xffe3;
pub const ALT: u32 = 0xffe9;
pub const SHIFT: u32 = 0xffe1;
pub const DELETE: u32 = 0xffff;
pub const PRINT: u32 = 0xff61;

pub fn f_key(n: u8) -> u32 {
    0xffbd + n as u32
}

fn char_sym(c: char) -> u32 {
    match c as u32 {
        cp @ (0x20..=0x7e | 0xa0..=0xff) => cp,
        cp => 0x0100_0000 | cp,
    }
}

fn modifier_sym(m: &Modifier) -> Option<u32> {
    Some(match m {
        Modifier::ShiftLeft => SHIFT,
        Modifier::ShiftRight => 0xffe2,
        Modifier::ControlLeft => CTRL,
        Modifier::ControlRight => 0xffe4,
        Modifier::AltLeft => ALT,
        Modifier::AltRight => 0xffea,
        Modifier::SuperLeft => 0xffeb,
        Modifier::SuperRight => 0xffec,
        Modifier::AltGraph => 0xfe03,
        _ => return None,
    })
}

/// The X11 symbol for a key, or `None` for a key that no guest knows.
pub fn symbol(key: &Key) -> Option<u32> {
    Some(match key {
        Key::Text(t) => char_sym(t.chars().next()?),
        Key::Command(c) => char_sym(*c),
        Key::Enter => 0xff0d,
        Key::Backspace => 0xff08,
        Key::Tab => 0xff09,
        Key::Escape => 0xff1b,
        Key::Delete => DELETE,
        Key::Insert => 0xff63,
        Key::Home => 0xff50,
        Key::Left => 0xff51,
        Key::Up => 0xff52,
        Key::Right => 0xff53,
        Key::Down => 0xff54,
        Key::PageUp => 0xff55,
        Key::PageDown => 0xff56,
        Key::End => 0xff57,
        Key::PrintScreen => PRINT,
        Key::Pause => 0xff13,
        Key::ScrollLock => 0xff14,
        Key::NumLock => 0xff7f,
        Key::CapsLock => 0xffe5,
        Key::ContextMenu => 0xff67,
        Key::Function(n) => f_key(*n),
        Key::Modifier { modifier, .. } => return modifier_sym(modifier),
        _ => return None,
    })
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Reserved {
    /// Give the keyboard back to this computer.
    Release,
    FullScreen,
    CtrlAltDel,
}

/// The keys that give the keyboard back, by the name of the setting (R8).
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Release {
    #[default]
    CtrlAlt,
    RightCtrl,
    CtrlAltShift,
    Off,
}

impl Release {
    pub const ALL: [(&str, Release); 4] = [
        ("ctrl-alt", Release::CtrlAlt),
        ("right-ctrl", Release::RightCtrl),
        ("ctrl-alt-shift", Release::CtrlAltShift),
        ("off", Release::Off),
    ];

    pub fn named(name: &str) -> Self {
        Self::ALL
            .iter()
            .find(|(n, _)| *n == name)
            .map_or(Self::Off, |(_, r)| *r)
    }

    pub fn label(self) -> &'static str {
        let mac = cfg!(target_os = "macos");
        match self {
            Release::CtrlAlt if mac => "Control+Option",
            Release::CtrlAlt => "left Ctrl+left Alt",
            Release::RightCtrl if mac => "right Control",
            Release::RightCtrl => "right Ctrl",
            Release::CtrlAltShift if mac => "left Control+Option+Shift",
            Release::CtrlAltShift => "left Ctrl+Alt+Shift",
            Release::Off => "Only a click outside the console",
        }
    }

    /// The bits of the keys that must be down together.
    fn keys(self) -> u8 {
        match self {
            Release::CtrlAlt => 0b0011,
            Release::CtrlAltShift => 0b0111,
            Release::RightCtrl => 0b1000,
            Release::Off => 0,
        }
    }
}

/// Finds "these keys pressed and released, and nothing else". It fires when a
/// key comes up, so a chord such as Ctrl+Alt+F2 still reaches the guest.
#[derive(Default)]
struct ReleaseChord {
    keys: Release,
    held: u8,
    armed: bool,
    spoiled: bool,
}

impl ReleaseChord {
    fn spoil(&mut self) {
        self.armed = false;
        self.spoiled = self.held != 0;
    }

    fn modifier(&mut self, m: &Modifier, pressed: bool) -> bool {
        let want = self.keys.keys();
        // On a Mac both Control keys and both Option keys count for the usual chord.
        let either = cfg!(target_os = "macos") && self.keys == Release::CtrlAlt;
        // Windows reports AltGr as left Ctrl with right Alt. Only the left keys count.
        let bit = match m {
            Modifier::ControlLeft => 1,
            Modifier::AltLeft => 2,
            Modifier::ShiftLeft => 4,
            Modifier::ControlRight if either => 1,
            Modifier::AltRight if either => 2,
            Modifier::ControlRight => 8,
            _ => 0,
        } & want;
        if bit == 0 {
            if pressed {
                self.spoil();
            }
            return false;
        }
        if pressed {
            self.held |= bit;
            self.armed = self.held == want && !self.spoiled;
            return false;
        }
        self.held &= !bit;
        let fire = std::mem::take(&mut self.armed);
        if self.held == 0 {
            self.spoiled = false;
        }
        fire
    }
}

/// The keyboard as the guest sees it.
#[derive(Default)]
pub struct Keyboard {
    held: Vec<u32>,
    chord: ReleaseChord,
}

fn is_modifier(sym: u32) -> bool {
    (0xffe1..=0xffee).contains(&sym) || sym == 0xfe03
}

fn same_letter(a: u32, b: u32) -> bool {
    a == b
        || match (char::from_u32(a), char::from_u32(b)) {
            (Some(a), Some(b)) => a.to_lowercase().eq(b.to_lowercase()),
            _ => false,
        }
}

impl Keyboard {
    /// Handles a key going down, or a modifier going down or up. `send` gets
    /// each key symbol and whether it is down.
    pub fn down(&mut self, e: &KeyEvent, send: &mut impl FnMut(u32, bool)) -> Option<Reserved> {
        if let Key::Modifier { modifier, pressed } = &e.key {
            if let Some(sym) = modifier_sym(modifier) {
                self.set(sym, *pressed, send);
            }
            return self
                .chord
                .modifier(modifier, *pressed)
                .then_some(Reserved::Release);
        }
        self.chord.spoil();
        if e.mods.ctrl && e.mods.alt {
            match e.key {
                Key::Enter => return Some(Reserved::FullScreen),
                Key::End => return Some(Reserved::CtrlAltDel),
                _ => {}
            }
        }
        if cfg!(target_os = "macos") && e.mods.ctrl && e.is_command('f') {
            return Some(Reserved::FullScreen);
        }
        let sym = symbol(&e.key)?;
        // A window that hears the right Alt only as "Alt is down" gets here
        // without the key. Text with Ctrl and Alt comes from AltGr, see below.
        let alt_held = [ALT, 0xffea, 0xfe03].iter().any(|k| self.held.contains(k));
        if e.mods.alt && !alt_held && !(e.mods.ctrl && matches!(e.key, Key::Text(_))) {
            self.set(0xffea, true, send);
        }
        // AltGr on Windows holds Ctrl and Alt while it types a character. The
        // guest must get the character, not the chord.
        if matches!(e.key, Key::Text(_)) && e.mods.ctrl && e.mods.alt {
            for m in [CTRL, 0xffe4, ALT, 0xffea] {
                self.set(m, false, send);
            }
        }
        // A key that repeats goes down again. The guest expects this.
        if !self.held.contains(&sym) {
            self.held.push(sym);
        }
        send(sym, true);
        None
    }

    pub fn up(&mut self, e: &KeyEvent, send: &mut impl FnMut(u32, bool)) {
        let Some(sym) = symbol(&e.key) else { return };
        // Shift can come up before the letter, so "A" down can end as "a" up.
        let found: Vec<u32> = self
            .held
            .iter()
            .copied()
            .filter(|h| same_letter(*h, sym))
            .collect();
        if found.is_empty() {
            // "%" down can end as "5" up. Nothing tells which key that was, so
            // let every ordinary key go: a short press beats a stuck key.
            let ordinary: Vec<u32> = self.held.iter().copied().filter(|h| !is_modifier(*h)).collect();
            ordinary.into_iter().for_each(|h| self.set(h, false, send));
        } else {
            found.into_iter().for_each(|h| self.set(h, false, send));
        }
    }

    fn set(&mut self, sym: u32, down: bool, send: &mut impl FnMut(u32, bool)) {
        let was = self.held.contains(&sym);
        if down && !was {
            self.held.push(sym);
            send(sym, true);
        } else if !down && was {
            self.held.retain(|h| *h != sym);
            send(sym, false);
        }
    }

    pub fn release_all(&mut self, send: &mut impl FnMut(u32, bool)) {
        for sym in std::mem::take(&mut self.held).into_iter().rev() {
            send(sym, false);
        }
        self.chord = ReleaseChord {
            keys: self.chord.keys,
            ..ReleaseChord::default()
        };
    }

    /// Which keys give the keyboard back.
    pub fn release_with(&mut self, keys: Release) {
        self.chord.keys = keys;
    }

    /// A press of the pointer means that Ctrl+Alt was not pressed alone.
    pub fn pointer_used(&mut self) {
        self.chord.spoil();
    }
}

/// Presses the keys in order and releases them in reverse.
pub fn press_together(keys: &[u32], send: &mut impl FnMut(u32, bool)) {
    keys.iter().for_each(|k| send(*k, true));
    keys.iter().rev().for_each(|k| send(*k, false));
}

/// Whether a character needs Shift on a US keyboard. A guest turns the symbol
/// back into a key, and without Shift it types "1" for "!".
fn needs_shift(c: char) -> bool {
    c.is_ascii_uppercase() || "~!@#$%^&*()_+{}|:\"<>?".contains(c)
}

/// Types text. The guest sees key presses, so this works without an agent.
pub fn type_text(text: &str, send: &mut impl FnMut(u32, bool)) {
    for c in text.replace("\r\n", "\n").chars() {
        let sym = match c {
            '\n' | '\r' => 0xff0d,
            '\t' => 0xff09,
            c if c.is_control() => continue,
            c => char_sym(c),
        };
        if needs_shift(c) {
            press_together(&[SHIFT, sym], send);
        } else {
            press_together(&[sym], send);
        }
    }
}

/// The bytes a terminal sends for a key. `app_cursor` is the terminal's mode
/// for arrow keys.
pub fn terminal_bytes(e: &KeyEvent, app_cursor: bool) -> Option<Vec<u8>> {
    let m = 1 + e.mods.shift as u8 + 2 * e.mods.alt as u8 + 4 * e.mods.ctrl as u8;
    let cursor = |c: char| {
        if m > 1 {
            format!("\x1b[1;{m}{c}")
        } else if app_cursor {
            format!("\x1bO{c}")
        } else {
            format!("\x1b[{c}")
        }
    };
    let tilde = |n: u8| {
        if m > 1 {
            format!("\x1b[{n};{m}~")
        } else {
            format!("\x1b[{n}~")
        }
    };
    let alt = |s: String| if e.mods.alt { format!("\x1b{s}") } else { s };
    let text = match &e.key {
        // Ctrl+Alt with a character is AltGr: it types the character.
        Key::Text(t) if e.mods.ctrl && e.mods.alt => t.clone(),
        Key::Text(t) if e.mods.ctrl && t == " " => "\0".into(),
        Key::Text(t) => alt(t.clone()),
        Key::Command(c) if e.mods.ctrl => {
            let c = c.to_ascii_uppercase();
            let code = match c {
                '@'..='_' => c as u8 & 0x1f,
                ' ' | '2' => 0,
                '3'..='7' => c as u8 - b'3' + 27,
                '8' | '?' => 127,
                '/' | '-' => 31,
                _ => return None,
            };
            alt((code as char).to_string())
        }
        Key::Enter => alt("\r".into()),
        Key::Backspace => alt(if e.mods.ctrl { "\x08".into() } else { "\x7f".into() }),
        Key::Tab if e.mods.shift => "\x1b[Z".into(),
        Key::Tab => "\t".into(),
        Key::Escape => "\x1b".into(),
        Key::Up => cursor('A'),
        Key::Down => cursor('B'),
        Key::Right => cursor('C'),
        Key::Left => cursor('D'),
        Key::Home => cursor('H'),
        Key::End => cursor('F'),
        Key::Insert => tilde(2),
        Key::Delete => tilde(3),
        Key::PageUp => tilde(5),
        Key::PageDown => tilde(6),
        Key::Function(n @ 1..=4) => {
            let c = (b'P' + n - 1) as char;
            if m > 1 {
                format!("\x1b[1;{m}{c}")
            } else {
                format!("\x1bO{c}")
            }
        }
        Key::Function(n @ 5..=12) => tilde([15, 17, 18, 19, 20, 21, 23, 24][*n as usize - 5]),
        _ => return None,
    };
    Some(text.into_bytes())
}

#[cfg(test)]
mod tests {
    use super::*;
    use rune::Mods;

    fn mods(s: &str) -> Mods {
        Mods {
            shift: s.contains('S'),
            ctrl: s.contains('C'),
            alt: s.contains('A'),
            cmd: s.contains('C') && !cfg!(target_os = "macos"),
            ..Mods::default()
        }
    }

    fn ev(key: Key, m: &str) -> KeyEvent {
        KeyEvent { key, mods: mods(m) }
    }

    fn modifier(modifier: Modifier, pressed: bool) -> KeyEvent {
        ev(Key::Modifier { modifier, pressed }, "")
    }

    #[derive(Default)]
    struct Guest(Keyboard, Vec<(u32, bool)>);

    impl Guest {
        fn down(&mut self, e: KeyEvent) -> Option<Reserved> {
            self.0.down(&e, &mut |k, d| self.1.push((k, d)))
        }
        fn up(&mut self, e: KeyEvent) {
            self.0.up(&e, &mut |k, d| self.1.push((k, d)));
        }
        fn stuck(&self) -> Vec<u32> {
            let mut down = Vec::new();
            for (k, d) in &self.1 {
                down.retain(|x| x != k);
                if *d {
                    down.push(*k);
                }
            }
            down
        }
    }

    #[test]
    fn ctrl_and_alt_alone_release_on_the_way_up() {
        let mut g = Guest::default();
        assert_eq!(g.down(modifier(Modifier::ControlLeft, true)), None);
        assert_eq!(g.down(modifier(Modifier::AltLeft, true)), None);
        assert_eq!(
            g.down(modifier(Modifier::AltLeft, false)),
            Some(Reserved::Release)
        );
        assert_eq!(
            g.down(modifier(Modifier::ControlLeft, false)),
            None,
            "it fires once"
        );
        assert!(g.stuck().is_empty());
    }

    #[test]
    fn the_release_keys_are_a_choice() {
        let tap = |g: &mut Guest, keys: &[Modifier]| {
            let mut got = None;
            for m in keys {
                got = got.or(g.down(modifier(*m, true)));
            }
            for m in keys.iter().rev() {
                got = got.or(g.down(modifier(*m, false)));
            }
            got == Some(Reserved::Release)
        };
        use Modifier::*;
        let chords: [&[Modifier]; 3] = [
            &[ControlLeft, AltLeft],
            &[ControlRight],
            &[ControlLeft, AltLeft, ShiftLeft],
        ];
        for (keys, works) in [
            (Release::CtrlAlt, [true, false, false]),
            (Release::RightCtrl, [false, true, false]),
            (Release::CtrlAltShift, [false, false, true]),
            (Release::Off, [false; 3]),
        ] {
            let mut g = Guest::default();
            g.0.release_with(keys);
            // Losing the focus must not forget the choice.
            g.0.release_all(&mut |_, _| {});
            assert_eq!(chords.map(|c| tap(&mut g, c)), works, "{keys:?}");
        }
    }

    #[test]
    fn a_chord_that_uses_ctrl_and_alt_does_not_release() {
        let mut g = Guest::default();
        g.down(modifier(Modifier::ControlLeft, true));
        g.down(modifier(Modifier::AltLeft, true));
        assert_eq!(g.down(ev(Key::Function(2), "CA")), None);
        g.up(ev(Key::Function(2), "CA"));
        assert_eq!(g.down(modifier(Modifier::AltLeft, false)), None);
        assert_eq!(g.down(modifier(Modifier::AltLeft, true)), None);
        assert_eq!(
            g.down(modifier(Modifier::AltLeft, false)),
            None,
            "Ctrl was never let go"
        );
        g.down(modifier(Modifier::ControlLeft, false));
        assert!(g.1.contains(&(f_key(2), true)));
        assert!(g.stuck().is_empty());
    }

    #[test]
    fn alt_gr_never_releases_the_keyboard_and_types_its_character() {
        let mut g = Guest::default();
        g.down(modifier(Modifier::ControlLeft, true));
        g.down(modifier(Modifier::AltRight, true));
        g.down(ev(Key::Text("@".into()), "CA"));
        assert_eq!(g.stuck(), ['@' as u32], "the guest does not see Ctrl+Alt");
        g.up(ev(Key::Text("@".into()), "CA"));
        if !cfg!(target_os = "macos") {
            assert_eq!(g.down(modifier(Modifier::AltRight, false)), None);
        }
        g.down(modifier(Modifier::ControlLeft, false));
        assert!(g.stuck().is_empty());
    }

    #[test]
    fn reserved_chords_do_not_reach_the_guest() {
        let mut g = Guest::default();
        assert_eq!(g.down(ev(Key::Enter, "CA")), Some(Reserved::FullScreen));
        assert_eq!(g.down(ev(Key::End, "CA")), Some(Reserved::CtrlAltDel));
        assert!(g.1.is_empty());
    }

    #[test]
    fn a_letter_comes_up_after_shift_did() {
        let mut g = Guest::default();
        g.down(ev(Key::Text("A".into()), "S"));
        g.up(ev(Key::Text("a".into()), ""));
        g.down(ev(Key::Text("%".into()), "S"));
        g.up(ev(Key::Text("5".into()), ""));
        assert!(g.stuck().is_empty());
    }

    #[test]
    fn losing_focus_lets_every_key_go() {
        let mut g = Guest::default();
        g.down(modifier(Modifier::ShiftLeft, true));
        g.down(ev(Key::Left, "S"));
        g.0.release_all(&mut |k, d| g.1.push((k, d)));
        assert!(g.stuck().is_empty());
    }

    #[test]
    fn symbols_for_characters_outside_latin_1() {
        assert_eq!(char_sym('a'), 0x61);
        assert_eq!(char_sym('é'), 0xe9);
        assert_eq!(char_sym('ж'), 0x0100_0436);
        assert_eq!(f_key(1), 0xffbe);
    }

    #[test]
    fn terminal_keys() {
        let b = |k, m, app| terminal_bytes(&ev(k, m), app).map(|v| String::from_utf8(v).unwrap());
        assert_eq!(b(Key::Command('c'), "C", false).unwrap(), "\x03");
        assert_eq!(b(Key::Up, "", false).unwrap(), "\x1b[A");
        assert_eq!(b(Key::Up, "", true).unwrap(), "\x1bOA");
        assert_eq!(b(Key::Right, "C", true).unwrap(), "\x1b[1;5C");
        assert_eq!(b(Key::Tab, "S", false).unwrap(), "\x1b[Z");
        assert_eq!(b(Key::Function(5), "", false).unwrap(), "\x1b[15~");
        assert_eq!(b(Key::Text("x".into()), "A", false).unwrap(), "\x1bx");
        assert_eq!(b(Key::Text("€".into()), "CA", false).unwrap(), "€");
        assert_eq!(b(Key::Command('['), "C", false).unwrap(), "\x1b");
    }

    #[test]
    fn typed_text_skips_control_characters() {
        let mut keys = Vec::new();
        type_text("a\r\n\u{1b}b", &mut |k, d| {
            if d {
                keys.push(k)
            }
        });
        assert_eq!(keys, [0x61, 0xff0d, 0x62]);
    }

    #[test]
    fn typed_symbols_hold_shift() {
        let mut keys = Vec::new();
        type_text("_-", &mut |k, d| keys.push((k, d)));
        assert_eq!(
            keys,
            [
                (SHIFT, true),
                (0x5f, true),
                (0x5f, false),
                (SHIFT, false),
                (0x2d, true),
                (0x2d, false)
            ]
        );
    }
}

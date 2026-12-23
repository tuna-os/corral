//! Where a key goes: to the console that has the focus, or to the client's
//! own shortcuts.

use crate::console::Kind;
use crate::guests::Act;
use crate::input::{ALT, CTRL, DELETE, Reserved, press_together, terminal_bytes};
use crate::model::Power;
use crate::state::{Screen, State};
use crate::ui;
use rune::{Key, KeyEvent, Tx};

/// Sees each key before anything else. With the focus in a console, every key
/// goes to the guest except the reserved chords (C2).
pub fn capture(s: &mut State, e: &KeyEvent, tx: &mut Tx) -> bool {
    let chord = s.config.release_chord;
    let Some(c) = s.focused() else { return false };
    let id = c.id;
    let reserved = match c.kind {
        Kind::Display => c.keys(|k, mut send| k.down(e, &mut send)),
        Kind::Terminal => {
            // X2 and X3: Ctrl+C is for the guest. Ctrl+Shift+C and V copy and paste, or Cmd+C and V on a Mac.
            let mac = cfg!(target_os = "macos");
            let clipboard = if mac {
                e.mods.cmd
            } else {
                e.mods.ctrl && e.mods.shift
            };
            if clipboard && e.is_command('c') {
                if let Some(t) = c.term.selected_text() {
                    tx.copy(t);
                }
                return true;
            }
            if (clipboard && e.is_command('v')) || (e.key == Key::Insert && e.mods.shift) {
                ui::paste(s, id, tx);
                return true;
            }
            if e.mods.shift && matches!(e.key, Key::PageUp | Key::PageDown) {
                let page = c.term.size().0 as i32 - 1;
                c.term.scroll(if e.key == Key::PageUp { page } else { -page });
                return true;
            }
            let reserved = c.keyboard.down(e, &mut |_, _| {});
            if reserved.is_none() && !matches!(e.key, Key::Modifier { .. }) {
                let app = c.term.screen().application_cursor();
                if let Some(bytes) = terminal_bytes(e, app) {
                    c.type_bytes(bytes);
                }
            }
            reserved
        }
    };
    match reserved {
        Some(Reserved::Release) if chord => {
            s.console_focus(id, false);
            tx.blur();
        }
        Some(Reserved::FullScreen) => {
            s.on_console(id, |c| c.release());
            let on = !s.full_screen;
            ui::set_full_screen(s, on, tx);
            tx.focus_when_shown(ui::console_key(id), false);
        }
        Some(Reserved::CtrlAltDel) => s.on_console(id, |c| {
            c.release();
            if c.kind == Kind::Display {
                c.keys(|_, mut send| press_together(&[CTRL, ALT, DELETE], &mut send));
            }
        }),
        _ => {}
    }
    true
}

pub fn capture_up(s: &mut State, e: &KeyEvent, _: &mut Tx) -> bool {
    // `shortcut` hears both halves of a modifier.
    if matches!(e.key, Key::Modifier { .. }) {
        return false;
    }
    let Some(c) = s.focused() else { return false };
    match c.kind {
        Kind::Display => c.keys(|k, mut send| k.up(e, &mut send)),
        Kind::Terminal => c.keyboard.up(e, &mut |_, _| {}),
    }
    true
}

/// The client's shortcuts, for keys that nothing else took.
pub fn shortcut(s: &mut State, e: &KeyEvent, tx: &mut Tx) -> bool {
    // Rune gives a modifier pressed on its own to this handler, and not to `capture`.
    if matches!(e.key, Key::Modifier { .. }) {
        return capture(s, e, tx);
    }
    if s.client.is_none() || s.form.is_some() || s.palette.is_some() || s.menu.is_some() {
        return false;
    }
    if e.is_command('k') {
        ui::open_palette(s, tx);
        return true;
    }
    if e.is_command('r') || e.key == Key::Function(5) {
        s.refresh();
        s.load();
        return true;
    }
    if tx.text_focused() || e.mods.ctrl || e.mods.alt || e.mods.cmd {
        return false;
    }
    // A2: one character on its own acts only while the setting allows it.
    if matches!(e.key, Key::Text(_)) && !s.config.single_keys {
        return false;
    }
    let keys: Vec<String> = match &s.screen {
        Screen::Vm(k) => vec![k.clone()],
        Screen::Guests => s.vm_table.selected().map(str::to_string).collect(),
        _ => Vec::new(),
    };
    match &e.key {
        Key::Text(t) if t == "/" => {
            if !matches!(s.screen, Screen::Guests | Screen::Containers) {
                s.go(Screen::Guests);
            }
            tx.focus_when_shown("filter", true);
        }
        // F11 and P3: this only opens the question.
        Key::Delete if !keys.is_empty() => s.act(Act::Delete, &keys),
        // P6: a key follows the same rules as a button. Start runs, Stop asks.
        Key::Text(t) if t == "s" && !keys.is_empty() => {
            let off = s.guests(&keys).iter().all(|v| v.state() == Power::Off);
            s.act(if off { Act::Start } else { Act::Stop }, &keys);
        }
        _ => return false,
    }
    true
}

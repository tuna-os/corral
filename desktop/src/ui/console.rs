//! Consoles: a guest's display, its terminal, the wall of displays, and full
//! screen. The rules C, R, Z, S, K, X and M in docs/client-gestures.md.

use super::*;
use crate::console::{Console, Kind, Status, Sticky};
use crate::form::{Field, Form};
use crate::idle::Notice;
use crate::input::{ALT, CTRL, DELETE, PRINT, Release, f_key, press_together, type_text};
use crate::layouts::LAYOUTS;
use crate::rdp;
use crate::state::{GuestWindow, Tone};
use crate::touch::{self, Action, Mode};
use rune::{Cursor, Key, KeyEvent, Modifier, Phase, PhysicalInput, PhysicalKeyCode, PointerButton};
use rune::{SharedWindowSpec, Span, TextStyle, TouchPhase};
use rune_kit::{Menu, MenuItem};
use std::time::{Duration, Instant};

#[cfg(target_os = "macos")]
const LEAVE: &str = "Control+Command+F";
#[cfg(not(target_os = "macos"))]
const LEAVE: &str = "Ctrl+Alt+Enter";

pub fn key(id: u64) -> String {
    format!("console-{id}")
}

pub fn tab(s: &State, k: &Kit, vm: &Vm, layer: &mut Vec<El>) -> El {
    let kind = if vm.backend == "container" || s.vm_tab == 2 {
        Kind::Terminal
    } else if s.vm_tab == REMOTE_TAB {
        Kind::Remote
    } else {
        Kind::Display
    };
    if !kind.offered(vm) {
        let what = match kind {
            Kind::Remote => "Remote Desktop",
            Kind::Display => "display",
            Kind::Terminal => "terminal",
        };
        return page().child(muted(
            k,
            format!("The {} backend does not offer {what} for this guest.", vm.backend),
        ));
    }
    let Some(c) = s
        .consoles
        .iter()
        .find(|c| c.vm.key() == vm.key() && c.kind == kind)
    else {
        return page().child(muted(k, "This is off. Start it to use its console."));
    };
    if c.window != MAIN {
        let (window, back) = (c.window.clone(), c.window.clone());
        return page()
            .child(muted(k, "This console is in its own window."))
            .child(
                row()
                    .gap(8.0)
                    .child(small(k, "Show the window", "window-show", move |_, tx| {
                        tx.focus_window(window.clone())
                    }))
                    .child(small(k, "Bring it back here", "window-back", move |s, _| {
                        close_window(s, &back)
                    })),
            );
    }
    col()
        .key(format!("console-tab-{}", c.id))
        .w_full()
        .grow(1.0)
        .min_h(0.0)
        .child(tools(s, c, k, layer))
        .child(surface(s, c, k))
        .children(key_bar(s, c, k))
}

// ── A window for one guest ──────────────────────────────────────

/// Opens a guest in its own window, or shows the window that it has.
pub fn open_window(s: &mut State, guest: &str, kind: Option<Kind>, tx: &mut Tx) {
    if let Some(w) = s.window_for(guest) {
        return tx.focus_window(w.key.clone());
    }
    let Some(vm) = s.vm(guest) else { return };
    let first = [Kind::Display, Kind::Terminal, Kind::Remote]
        .into_iter()
        .find(|k| k.offered(vm));
    let Some(kind) = kind.or(first) else {
        let why = format!("The {} backend offers no console for it.", vm.backend);
        let title = format!("{} has no console", vm.name);
        return s.notify(Tone::Info, title, why);
    };
    let (key, title) = (format!("guest-{guest}"), format!("{} – Corral", vm.name));
    s.windows.push(GuestWindow {
        key: key.clone(),
        guest: guest.into(),
        kind,
    });
    s.keep_consoles();
    let mut spec = SharedWindowSpec::new(key, title, (1024.0, 720.0), super::guest_view)
        .min_size((480.0, 320.0))
        .on_key(crate::keys::window_shortcut)
        .on_key_capture(crate::keys::capture)
        .on_key_up_capture(crate::keys::capture_up);
    spec.on_close = Some(|s: &mut State, tx: &mut Tx| {
        let key = window_of(tx);
        s.window_closed(&key);
    });
    let handle = tx.open_shared_window(spec);
    s.window_handles.insert(format!("guest-{guest}"), handle);
}

/// Closes a guest's window from the page of the first one.
fn close_window(s: &mut State, key: &str) {
    if let Some(h) = s.window_handles.remove(key) {
        h.close();
    }
    s.window_closed(key);
}

pub fn own_window(s: &State, key: &str, k: &Kit, layer: &mut Vec<El>) -> El {
    let Some(w) = s.windows.iter().find(|w| w.key == key) else {
        return page().child(muted(k, "This window is closing."));
    };
    if s.client.is_none() {
        return page().child(muted(k, "Not connected. Connect in the first window."));
    }
    if let Some(c) = s.consoles.iter().find(|c| c.window == key) {
        if s.full_screen.contains(key) {
            return full_screen(s, c, k, layer);
        }
        return col()
            .w_full()
            .h_full()
            .child(tools(s, c, k, layer))
            .child(surface(s, c, k))
            .children(key_bar(s, c, k));
    }
    let Some(vm) = s.vm(&w.guest) else {
        return page().child(muted(k, "This guest is gone."));
    };
    let start = vm.key();
    page().child(muted(k, format!("{} is off.", vm.name))).child(
        row().child(
            Button::new("Start")
                .variant(ButtonVariant::Submit)
                .disabled(s.read_only())
                .on_press(move |s: &mut State| s.act(Act::Start, std::slice::from_ref(&start)))
                .build(k)
                .key("console-notice"),
        ),
    )
}

/// A modifier that a person pressed on its own. Only the first window gets
/// those as keys, so the others take them from the physical keyboard.
fn modifier_event(input: &PhysicalInput) -> Option<KeyEvent> {
    let PhysicalInput::Key {
        key,
        mods,
        pressed,
        repeat: false,
        ..
    } = input
    else {
        return None;
    };
    let modifier = match key {
        PhysicalKeyCode::ShiftLeft => Modifier::ShiftLeft,
        PhysicalKeyCode::ShiftRight => Modifier::ShiftRight,
        PhysicalKeyCode::ControlLeft => Modifier::ControlLeft,
        PhysicalKeyCode::ControlRight => Modifier::ControlRight,
        PhysicalKeyCode::AltLeft => Modifier::AltLeft,
        // The right Alt can be AltGr, which types characters and which the guest must not see.
        // `Keyboard::down` presses it with the next key if it was a plain Alt.
        PhysicalKeyCode::AltRight if !pressed => Modifier::AltRight,
        PhysicalKeyCode::SuperLeft => Modifier::SuperLeft,
        PhysicalKeyCode::SuperRight => Modifier::SuperRight,
        _ => return None,
    };
    Some(KeyEvent {
        key: Key::Modifier {
            modifier,
            pressed: *pressed,
        },
        mods: *mods,
    })
}

// ── The bar of keys ─────────────────────────────────────────────

fn key_bar(s: &State, c: &Console, k: &Kit) -> Option<El> {
    let show = match s.config.key_bar.as_str() {
        "always" => true,
        "never" => false,
        _ => c.touched,
    };
    if !show || c.status != Status::Open {
        return None;
    }
    let id = c.id;
    // Every button gives the keyboard back to the console, so the next key goes there.
    let b = |label: &str, name: &str, on: bool, f: fn(&mut Console)| {
        Button::new(label)
            .variant(if on {
                ButtonVariant::Submit
            } else {
                ButtonVariant::Neutral
            })
            .on_press(move |s: &mut State, tx: &mut Tx| {
                s.on_console(id, f);
                tx.focus(key(id), false);
            })
            .build(k)
            .min_w(40.0)
            .key(format!("bar-{name}"))
    };
    let mut first = row().w_full().gap(6.0).flex_wrap();
    for m in Sticky::ALL {
        let f: fn(&mut Console) = match m {
            Sticky::Ctrl => |c| c.toggle_sticky(Sticky::Ctrl),
            Sticky::Alt => |c| c.toggle_sticky(Sticky::Alt),
            Sticky::Super => |c| c.toggle_sticky(Sticky::Super),
            Sticky::Shift => |c| c.toggle_sticky(Sticky::Shift),
        };
        let on = c.sticky.contains(&m);
        first = first.child(b(m.label(), m.label(), on, f).checked(on));
    }
    first = first
        .child(b("Esc", "Esc", false, |c| c.tap_key(Key::Escape)))
        .child(b("Tab", "Tab", false, |c| c.tap_key(Key::Tab)))
        .child(b("←", "Left", false, |c| c.tap_key(Key::Left)).label("Left"))
        .child(b("↑", "Up", false, |c| c.tap_key(Key::Up)).label("Up"))
        .child(b("↓", "Down", false, |c| c.tap_key(Key::Down)).label("Down"))
        .child(b("→", "Right", false, |c| c.tap_key(Key::Right)).label("Right"))
        .child(b("More", "More", c.more_keys, |c| c.more_keys = !c.more_keys).expanded(c.more_keys));
    let mut bar = col()
        .w_full()
        .key("key-bar")
        .px(8.0)
        .py(8.0)
        .gap(6.0)
        .fill(k.c.layer_01)
        .border_sides([1.0, 0.0, 0.0, 0.0], k.c.border_muted)
        .child(first);
    if c.more_keys {
        let mut more = row()
            .w_full()
            .gap(6.0)
            .flex_wrap()
            .child(b("Home", "Home", false, |c| c.tap_key(Key::Home)))
            .child(b("End", "End", false, |c| c.tap_key(Key::End)))
            .child(b("Page up", "PageUp", false, |c| c.tap_key(Key::PageUp)))
            .child(b("Page down", "PageDown", false, |c| c.tap_key(Key::PageDown)))
            .child(b("Del", "Del", false, |c| c.tap_key(Key::Delete)));
        for n in 1..=12u8 {
            more = more.child(
                Button::new(format!("F{n}"))
                    .on_press(move |s: &mut State, tx: &mut Tx| {
                        s.on_console(id, |c| c.tap_key(Key::Function(n)));
                        tx.focus(key(id), false);
                    })
                    .build(k)
                    .min_w(40.0)
                    .key(format!("bar-F{n}")),
            );
        }
        bar = bar.child(more);
    }
    if c.kind.is_picture() {
        let trackpad = is_trackpad(s, c);
        let pan = c.touch.mode == Mode::Pan;
        let turn = Button::new(if trackpad { "Trackpad" } else { "Direct" })
            .on_press(move |s: &mut State, tx: &mut Tx| {
                s.on_console(id, |c| {
                    c.touch_mode = Some(!trackpad);
                    c.touch.mode = Mode::Direct;
                    if !trackpad {
                        c.show_cursor();
                    }
                });
                tx.focus(key(id), false);
            })
            .build(k)
            .label(if trackpad {
                "A finger moves the cursor. Change to direct."
            } else {
                "The pointer is under the finger. Change to trackpad."
            })
            .key("bar-mode");
        bar = bar.child(
            row()
                .w_full()
                .gap(6.0)
                .flex_wrap()
                .child(turn)
                .child(b("Right click", "right", false, |c| {
                    c.click(PointerButton::Secondary, None)
                }))
                .child(b("Middle click", "middle", false, |c| {
                    c.click(PointerButton::Middle, None)
                }))
                .child(b("−", "zoom-out", false, |c| c.zoom_step(0.8)).label("Zoom out"))
                .child(b("100%", "zoom-reset", false, |c| c.reset_view(false)).label("Fit to window"))
                .child(b("+", "zoom-in", false, |c| c.zoom_step(1.25)).label("Zoom in"))
                .child(
                    b("Move view", "pan", pan, |c| {
                        c.touch.mode = if c.touch.mode == Mode::Pan {
                            Mode::Direct
                        } else {
                            Mode::Pan
                        }
                    })
                    .checked(pan),
                ),
        );
    }
    Some(bar)
}

fn is_trackpad(s: &State, c: &Console) -> bool {
    c.touch_mode.unwrap_or(s.config.touch == "trackpad")
}

fn on_finger(s: &mut State, id: u64, e: rune::TouchEvent, tx: &mut Tx) -> bool {
    let now = Duration::from_secs_f64(e.time.max(0.0));
    let trackpad = s.config.touch == "trackpad";
    let mut turn = None;
    s.on_console(id, |c| {
        let actions = match e.phase {
            TouchPhase::Started => {
                c.touched = true;
                if c.touch.mode != Mode::Pan && !c.touch.busy() {
                    c.touch.mode = if c.touch_mode.unwrap_or(trackpad) {
                        Mode::Trackpad
                    } else {
                        Mode::Direct
                    };
                    if c.touch.mode == Mode::Trackpad {
                        c.show_cursor();
                    }
                }
                turn = c.touch.start(e.id, e.x, e.y, now);
                Vec::new()
            }
            TouchPhase::Moved => c.touch.slide(e.id, e.x, e.y),
            TouchPhase::Ended => c.touch.end(e.id, now),
            _ => c.touch.cancel(),
        };
        act_on(c, actions);
    });
    if e.phase == TouchPhase::Started {
        tx.focus(key(id), false);
    }
    // A finger that stays still moves nothing, so a clock says when the press is long.
    if let Some(turn) = turn.filter(|_| s.handle.is_some()) {
        s.job(
            |_| std::thread::sleep(touch::HOLD),
            move |s, ()| {
                s.on_console(id, |c| {
                    let actions = c.touch.held(turn);
                    act_on(c, actions);
                })
            },
        );
    }
    true
}

fn act_on(c: &mut Console, actions: Vec<Action>) {
    actions.into_iter().for_each(|a| c.finger(a));
}

/// The bar above a console.
fn tools(s: &State, c: &Console, k: &Kit, layer: &mut Vec<El>) -> El {
    let id = c.id;
    let focused = c.focused && c.status == Status::Open;
    let release = Release::named(&s.config.release);
    let full = s.full_screen.contains(&c.window);
    // C4: always say where the keyboard goes and how to get it back.
    let hint = match (&c.status, focused) {
        (Status::Connecting, _) => "Connecting…".to_string(),
        (Status::Closed(_), _) => "Disconnected".into(),
        (Status::SignIn(_) | Status::Certificate { .. }, _) => "Not signed in".into(),
        (_, true) if release != Release::Off => {
            format!("Keys go to the guest. Press {} to release them.", release.label())
        }
        (_, true) => "Keys go to the guest. Click outside to release them.".into(),
        _ => "Click the console to type in the guest.".into(),
    };
    let mut bar = row()
        .w_full()
        .px(12.0)
        .py(6.0)
        .gap(6.0)
        .items_center()
        .border_sides([1.0, 0.0, 1.0, 0.0], k.c.border_muted)
        .child(
            text(hint)
                .font(k.ty.small)
                .color(if focused { k.c.text_accent } else { k.c.text_muted })
                .truncate()
                .grow(1.0)
                .min_w(0.0),
        );
    let on = |f: fn(&mut Console)| move |s: &mut State, _: &mut Tx| s.on_console(id, f);
    if c.kind.is_picture() {
        let fit = if c.actual_size || c.zoom > 1.0 {
            "Fit to window"
        } else {
            "Actual size"
        };
        bar = bar.child(small(
            k,
            fit,
            "fit",
            on(|c| c.reset_view(!c.actual_size && c.zoom <= 1.0)),
        ));
        if c.can_resize {
            bar = bar.child(small(
                k,
                "Resize the guest's display",
                "resize-guest",
                on(|c| c.ask_for_size()),
            ));
        }
        if c.guest_copy.is_some() {
            // K2 in the other direction: the guest's clipboard comes here only when asked.
            bar = bar.child(small(
                k,
                "Copy the guest's clipboard",
                "guest-copy",
                move |s, tx| {
                    if let Some(content) = s
                        .consoles
                        .iter()
                        .find(|c| c.id == id)
                        .and_then(|c| c.guest_copy.clone())
                    {
                        tx.copy_rich(content);
                    }
                },
            ));
        }
        if c.can_paste {
            // K2: this is the only way for the clipboard to reach a guest.
            bar = bar.child(small(k, "Send the clipboard", "send-clipboard", move |_, tx| {
                send_clipboard(id, tx)
            }));
        }
        bar = bar.child(keys_menu(s, id, k, layer));
    } else {
        bar = bar
            .child(
                small(
                    k,
                    "A−",
                    "font-less",
                    on(|c| c.font_size = (c.font_size - 1.0).max(8.0)),
                )
                .label("Smaller text"),
            )
            .child(
                small(
                    k,
                    "A+",
                    "font-more",
                    on(|c| c.font_size = (c.font_size + 1.0).min(32.0)),
                )
                .label("Larger text"),
            );
    }
    bar.child(small(k, "Paste as text", "paste", move |s, tx| paste(s, id, tx)))
        .child(small(
            k,
            if full { "Leave full screen" } else { "Full screen" },
            "full-screen",
            move |s, tx| {
                set_full_screen(s, !full, tx);
                tx.focus_when_shown(key(id), false);
            },
        ))
        .children((c.window == MAIN).then(|| {
            let (guest, kind) = (c.vm.key(), c.kind);
            small(k, "Own window", "own-window", move |s, tx| {
                open_window(s, &guest, Some(kind), tx)
            })
        }))
}

/// R7: every chord that this computer or this client keeps for itself.
fn keys_menu(s: &State, id: u64, k: &Kit, layer: &mut Vec<El>) -> El {
    let mut chords: Vec<(String, Vec<u32>)> = vec![("Ctrl+Alt+Delete".into(), vec![CTRL, ALT, DELETE])];
    chords.extend((1..=7).map(|n| (format!("Ctrl+Alt+F{n}"), vec![CTRL, ALT, f_key(n)])));
    chords.push(("Print Screen".into(), vec![PRINT]));
    chords.push(("Ctrl+Alt".into(), vec![CTRL, ALT]));
    chords.push(("Ctrl+Alt+Enter".into(), vec![CTRL, ALT, 0xff0d]));
    chords.push(("Ctrl+Alt+End".into(), vec![CTRL, ALT, 0xff57]));
    chords.push(("Windows key".into(), vec![0xffeb]));
    let mut menu = Menu::new("keys-menu")
        .open(s.keys_menu == Some(id))
        .on_close(|s: &mut State| s.keys_menu = None)
        .trigger(small(k, "Send keys", "send-keys", move |s, _| {
            s.keys_menu = if s.keys_menu == Some(id) { None } else { Some(id) }
        }));
    for (label, chord) in chords {
        menu = menu.item(MenuItem::new(label).on_select(move |s: &mut State| {
            s.keys_menu = None;
            s.on_console(id, |c| c.keys(|_, mut send| press_together(&chord, &mut send)));
        }));
    }
    menu.build(k, layer)
}

/// Full screen on or off, for the window that asks.
pub fn set_full_screen(s: &mut State, on: bool, tx: &mut Tx) {
    let window = window_of(tx);
    let on = on && s.consoles.iter().any(|c| c.window == window);
    if on {
        s.full_screen.insert(window.clone());
        show_hint(s, window);
    } else {
        s.full_screen.remove(&window);
    }
    tx.set_full_screen(on);
}

/// Shows the bar of the full screen for four seconds.
fn show_hint(s: &mut State, window: String) {
    s.hint_since = Some((window, Instant::now()));
    if s.handle.is_some() {
        s.job(
            |_| std::thread::sleep(HINT),
            |s, ()| s.hint_since = s.hint_since.take().filter(|(_, t)| t.elapsed() < HINT),
        );
    }
}

/// K1 and X6: the clipboard goes to the guest only from here.
pub fn paste(s: &mut State, id: u64, tx: &mut Tx) {
    if s.consoles.iter().any(|c| c.id == id && c.status == Status::Open) {
        tx.read_clipboard(move |s: &mut State, content, _| {
            let Some(t) = Some(content.text().to_string()).filter(|t| !t.is_empty()) else {
                return s.notify(Tone::Info, "The clipboard has no text", "");
            };
            paste_text(s, id, t);
        });
    }
}

/// Puts this computer's text or picture on the guest's clipboard, once.
fn send_clipboard(id: u64, tx: &mut Tx) {
    tx.read_clipboard(move |s: &mut State, content, _| {
        let Some(order) = crate::console::for_guest(content) else {
            return s.notify(Tone::Info, "The clipboard has no text and no picture", "");
        };
        s.on_console(id, |c| c.send(order));
        s.notify(Tone::Info, "The guest has it", "Paste it inside the guest.");
    });
}

fn paste_text(s: &mut State, id: u64, t: String) {
    let send = move |s: &mut State, t: &str| {
        s.on_console(id, |c| match c.kind {
            Kind::Terminal => {
                let bytes = c.term.paste(t);
                c.type_bytes(bytes);
            }
            Kind::Display | Kind::Remote => c.keys(|_, mut send| type_text(t, &mut send)),
        });
    };
    let lines = t.trim_end_matches(['\r', '\n']).lines().count();
    if lines < 2 && t.len() < 2000 {
        return send(s, &t);
    }
    let preview: String = t.chars().take(400).collect();
    let form = Form::new(format!("Paste {lines} lines?"), "Paste", move |s, _| {
        s.form = None;
        send(s, &t);
        Ok(())
    })
    .text("The guest can run each line as a command.")
    .text(preview);
    s.ask(form);
}

/// The area that shows the guest and takes the pointer and the keyboard.
fn surface(s: &State, c: &Console, k: &Kit) -> El {
    let id = c.id;
    let mut area = el()
        .key(key(id))
        .w_full()
        .grow(1.0)
        .min_h(0.0)
        .clip_rounded(0.0)
        .fill(Color::BLACK)
        .focusable(true)
        .role("application")
        .label(format!("{} of {}", c.kind.label(), c.vm.name))
        .on_focus_change(move |s: &mut State, on, tx| {
            s.console_focus(id, on);
            tx.set_inhibit_shortcuts(on);
        })
        .on_layout(move |s: &mut State, [_, _, w, h]| {
            let mut change = None;
            s.on_console(id, |c| {
                let new = std::mem::replace(&mut c.area, (w, h)) != (w, h);
                c.fit_terminal();
                if new {
                    change = c.area_changed();
                }
            });
            if let Some(change) = change {
                s.follow_later(id, change);
            }
        })
        .on_drop_files(move |s: &mut State, files, _| s.send_files(id, files.to_vec()));
    if c.window != MAIN {
        area = area.on_physical_input(|s: &mut State, input, tx| {
            if let Some(e) = modifier_event(input).filter(|_| tx.key_fallback().is_none()) {
                crate::keys::capture(s, &e, tx);
            }
            false
        });
    }
    area = match c.kind {
        Kind::Display | Kind::Remote => display(area, s, c),
        Kind::Terminal => terminal(area, c),
    };
    if c.focused && c.status == Status::Open {
        area = area.child(
            el().pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0))
                .border(2.0, k.c.text_accent)
                .inert(),
        );
    }
    match &c.status {
        Status::Closed(_) | Status::SignIn(_) if s.vm(&c.vm.key()).is_some_and(|v| !v.running) => {
            let key = c.vm.key();
            area.child(notice(
                k,
                "This guest is off",
                "The last picture stays here until you leave the page.",
                Button::new("Start")
                    .on_press(move |s: &mut State| s.act(Act::Start, std::slice::from_ref(&key)))
                    .disabled(s.read_only()),
            ))
        }
        Status::Closed(why) => area.child(
            // C7: the last picture stays, and nothing connects again on its own.
            notice(
                k,
                "Disconnected",
                why,
                Button::new("Reconnect").on_press(move |s: &mut State| s.reconnect(id)),
            ),
        ),
        Status::Connecting => area.child(
            el().pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0))
                .center()
                .inert()
                .child(text("Connecting…").font(k.ty.small).color(Color::WHITE)),
        ),
        Status::SignIn(wrong) => area.child(notice(
            k,
            "Sign in to the guest",
            wrong
                .as_deref()
                .unwrap_or("Remote Desktop needs an account inside the guest."),
            Button::new("Sign in…").on_press(move |s: &mut State| ask_login(s, id)),
        )),
        Status::Certificate { print, changed } => area.child(certificate(k, id, print, *changed)),
        Status::Open => area.children(idle_notice(c, k)),
    }
}

/// The notice of a desktop that nobody uses. It takes the pointer until somebody
/// is there: a click on the way to it must not land on what is under it.
fn idle_notice(c: &Console, k: &Kit) -> Option<El> {
    let id = c.id;
    let (title, more, soon) = match c.idle.notice(Instant::now())? {
        Notice::Soon { title, text } => (title, Some(text), true),
        Notice::Here => ("You stay connected".into(), None, false),
        // The person goes on with their work under it.
        Notice::Update { title, text } => (title, Some(text), false),
    };
    let stay = soon.then(|| {
        Button::new("Stay connected")
            .variant(ButtonVariant::Submit)
            .on_press(move |s: &mut State, tx: &mut Tx| {
                tx.focus(key(id), false);
                s.idle_here(id)
            })
            .build(k)
            .key(format!("idle-stay-{id}"))
    });
    let card = col()
        .gap(12.0)
        .padding(16.0)
        .max_w(460.0)
        .radius(8.0)
        .items_center()
        .fill(k.c.bg_base)
        .role("status")
        .live_region(rune::LiveRegion::Polite)
        .child(text(title).font(k.ty.ui_medium).color(k.c.text_base).wrap())
        .children(more.map(|t| muted(k, t)))
        .children(stay);
    let lane = col()
        .key(format!("idle-lane-{id}"))
        .pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0))
        .items_center()
        .pt(16.0)
        .child(card);
    if !soon {
        return Some(lane.inert());
    }
    Some(
        lane.pointer_buttons([PointerButton::Secondary, PointerButton::Middle])
            .on_drag(move |s: &mut State, _, tx| {
                tx.focus(key(id), false);
                s.idle_here(id)
            })
            .on_touch(move |s: &mut State, _, tx| {
                tx.focus(key(id), false);
                s.idle_here(id);
                true
            })
            .on_pointer_move_local(move |s: &mut State, e, _| s.idle_moved(id, (e.x, e.y)))
            .on_wheel(move |s: &mut State, _, _| {
                s.idle_here(id);
                true
            }),
    )
}

/// Asks for an account inside the guest.
fn ask_login(s: &mut State, id: u64) {
    let Some(c) = s.consoles.iter().find(|c| c.id == id) else {
        return;
    };
    let (name, last) = (c.vm.name.clone(), s.remote_memory(&c.vm));
    let mut form = Form::new(format!("Sign in to {name}"), "Sign in", move |s, v| {
        let on = |k| v.get(k).is_some_and(|v| v == "true");
        let folder = v.get("folder").filter(|f| !f.is_empty());
        let login = rdp::Login {
            user: v["user"].clone(),
            password: v["password"].clone(),
            sound: on("sound"),
            folder: folder
                .map(|f| rdp::shareable(f, std::env::home_dir().as_deref()))
                .transpose()?,
            keyboard: v["keyboard"].clone(),
        };
        s.form = None;
        s.on_console(id, |c| c.login = Some(login));
        s.start_remote(id);
        Ok(())
    })
    .text("The password goes to the guest through an encrypted connection. This client does not keep it.")
    .field(
        Field::text("user", "User name", &last.user)
            .hint("name, DOMAIN\\name or name@domain")
            .required(),
    )
    .field(Field::secret("password", "Password"))
    .field(Field::choice(
        "keyboard",
        "Keyboard of the guest",
        LAYOUTS
            .iter()
            .map(|l| (l.id, l.label))
            .chain([("other", "Another one: send characters")]),
        &last.keyboard,
    ));
    if cfg!(feature = "sound") {
        form = form.field(Field::toggle("sound", "Play the guest's sound", !last.silent));
    }
    if rdp::FOLDERS {
        form = form.field(
            Field::text(
                "folder",
                "Share a folder. The guest can change and delete its files.",
                "",
            )
            .hint("Optional, for example ~/for-guests"),
        );
    }
    s.ask(form);
}

/// Asks if this is really the guest. Nobody but a person can know that,
/// because guests sign their own certificates.
fn certificate(k: &Kit, id: u64, print: &str, changed: bool) -> El {
    let (title, why, accept) = if changed {
        (
            "The guest's certificate changed",
            "This happens after a new installation. It also happens when another computer pretends to be the guest. Your password was not sent. Continue only if you know why it changed.",
            "Accept the new certificate",
        )
    } else {
        (
            "Is this your guest?",
            "The guest signed its own certificate, and this client sees it for the first time. Compare the fingerprint (SHA-256) with the one inside the guest. Your password was not sent.",
            "Accept and sign in",
        )
    };
    // Two short lines are easier to compare than one long one.
    let (a, b) = print.split_at(print.len().div_ceil(2));
    let mut rows = col().items_center().gap(2.0);
    for part in [a.trim_matches(':'), b.trim_matches(':')] {
        rows = rows.child(
            text(part.to_string())
                .font(k.ty.small.mono())
                .color(k.c.text_base),
        );
    }
    el().pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0))
        .center()
        .fill(Color::BLACK.alpha(0.6))
        .child(
            col()
                .gap(12.0)
                .padding(20.0)
                .max_w(480.0)
                .radius(8.0)
                .items_center()
                .fill(k.c.bg_base)
                .child(text(title).font(k.ty.ui_medium).color(k.c.text_base))
                .child(muted(k, why))
                .child(rows.key("certificate"))
                .child(
                    row()
                        .gap(8.0)
                        .child(small(k, "Cancel", "certificate-cancel", move |s, _| {
                            s.on_console(id, |c| {
                                c.login = None;
                                c.status = Status::SignIn(None);
                            })
                        }))
                        .child(
                            Button::new(accept)
                                .variant(if changed {
                                    ButtonVariant::Danger
                                } else {
                                    ButtonVariant::Submit
                                })
                                .on_press(move |s: &mut State| s.accept_certificate(id))
                                .build(k)
                                .key("certificate-accept"),
                        ),
                ),
        )
}

/// A message over the last picture, with one thing to do.
fn notice(k: &Kit, title: &'static str, why: &str, button: Button) -> El {
    el().pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0))
        .center()
        .fill(Color::BLACK.alpha(0.6))
        .child(
            col()
                .gap(12.0)
                .padding(20.0)
                .max_w(420.0)
                .radius(8.0)
                .items_center()
                .fill(k.c.bg_base)
                .child(text(title).font(k.ty.ui_medium).color(k.c.text_base))
                .child(muted(k, why))
                .child(
                    button
                        .variant(ButtonVariant::Submit)
                        .build(k)
                        .key("console-notice"),
                ),
        )
}

fn picture(c: &Console) -> El {
    let p = c.placement();
    el().absolute(p.x, p.y)
        .size(c.screen.0 * p.scale, c.screen.1 * p.scale)
        .pixels(&c.pixels)
        .inert()
}

/// The cursor that a finger moves. The guest draws its own only sometimes.
fn cursor(s: &State, c: &Console) -> Option<El> {
    let (x, y) = c.cursor_point().filter(|_| is_trackpad(s, c))?;
    Some(
        el().absolute(x - 7.0, y - 7.0)
            .size(14.0, 14.0)
            .radius(7.0)
            .border(2.0, Color::WHITE)
            .fill(Color::BLACK.alpha(0.5))
            .inert(),
    )
}

fn display(area: El, s: &State, c: &Console) -> El {
    let id = c.id;
    area.child(picture(c))
        .children(cursor(s, c))
        .on_touch(move |s: &mut State, e, tx| on_finger(s, id, e, tx))
        .cursor(Cursor::Crosshair)
        .pointer_buttons([PointerButton::Secondary, PointerButton::Middle])
        .on_drag(move |s: &mut State, d, tx| {
            let button = tx.button();
            match d.phase {
                Phase::Down => {
                    tx.focus(key(id), false);
                    s.on_console(id, |c| c.button(button, true, d.x, d.y));
                }
                Phase::Move => s.on_console(id, |c| c.pointer_move(d.x, d.y)),
                Phase::Up => s.on_console(id, |c| c.button(button, false, d.x, d.y)),
            }
        })
        .on_pointer_move_local(move |s: &mut State, e, tx| {
            if e.window_y < 2.0 && s.hint_since.is_none() {
                let window = window_of(tx);
                if s.full_screen.contains(&window) {
                    show_hint(s, window);
                }
            }
            s.on_console(id, |c| c.pointer_move(e.x, e.y));
        })
        .on_wheel(move |s: &mut State, w, _| {
            // A notch is one step. A trackpad moves in points, and 40 of them make a step.
            let y = w.ticks.unwrap_or(w.unrouted_dy.unwrap_or(w.dy) / 40.0);
            let x = w
                .ticks_x
                .unwrap_or(if w.unrouted_dy.is_some() { 0.0 } else { w.dx / 40.0 });
            s.on_console(id, |c| c.wheel(x, y));
            true
        })
        .on_magnify(move |s: &mut State, m, _| {
            s.on_console(id, |c| {
                if m.wheel {
                    // Z2: Ctrl+wheel belongs to the guest, which already has Ctrl down.
                    c.wheel(0.0, m.ticks.unwrap_or(m.delta * 10.0));
                } else {
                    c.zoom_at(1.0 + m.delta, m.x, m.y);
                }
            });
            true
        })
}

const HINT: Duration = Duration::from_secs(4);

const ANSI: [u32; 16] = [
    0x1c1c1c, 0xe0605a, 0x7cc36e, 0xe3b04b, 0x6a9fe8, 0xc583d6, 0x55bcc0, 0xd6d6d6, 0x7a7a7a, 0xff8780,
    0x9ee08f, 0xffd07a, 0x92bdff, 0xe3a5f2, 0x7ddde0, 0xffffff,
];

fn hex(n: u32) -> Color {
    Color::srgb(n)
}

fn ink(c: vt100::Color, bright: bool) -> Option<Color> {
    match c {
        vt100::Color::Default => None,
        vt100::Color::Rgb(r, g, b) => Some(Color::srgb_u8(r, g, b)),
        vt100::Color::Idx(i @ 0..=7) if bright => Some(hex(ANSI[i as usize + 8])),
        vt100::Color::Idx(i @ 0..=15) => Some(hex(ANSI[i as usize])),
        vt100::Color::Idx(i @ 16..=231) => {
            let step = |n: u8| if n == 0 { 0 } else { 55 + n * 40 };
            let n = i - 16;
            Some(Color::srgb_u8(step(n / 36), step(n / 6 % 6), step(n % 6)))
        }
        vt100::Color::Idx(i) => Some(Color::srgb_u8(
            8 + (i - 232) * 10,
            8 + (i - 232) * 10,
            8 + (i - 232) * 10,
        )),
    }
}

fn terminal(area: El, c: &Console) -> El {
    let id = c.id;
    let height = (c.font_size * 1.3).round();
    let style = TextStyle {
        line_height: height,
        ..TextStyle::new(c.font_size, 400.0).mono()
    };
    // Ten letters, drawn where nobody sees them, give the width of a cell.
    let ruler = text("MMMMMMMMMM")
        .font(style)
        .absolute(0.0, 0.0)
        .opacity(0.0)
        .inert()
        .on_layout(move |s: &mut State, [_, _, w, _]| {
            s.on_console(id, |c| {
                c.cell = (w / 10.0, height);
                c.fit_terminal();
            })
        });
    let (fg, bg) = (hex(0xe6e6e6), Color::BLACK);
    let rows = c.term.rows().into_iter().enumerate().map(|(i, r)| {
        let spans: Vec<Span> = r
            .runs
            .iter()
            .filter_map(|run| {
                let mut front = ink(run.fg, run.bold).unwrap_or(fg);
                let mut back = ink(run.bg, false);
                if run.inverse {
                    (front, back) = (back.unwrap_or(bg), Some(front));
                }
                if run.selected {
                    (front, back) = (Color::BLACK, Some(hex(0xf0b080)));
                }
                if back.is_none() && front == fg {
                    return None;
                }
                let span = Span::new(run.range.start, run.range.end).color(front);
                Some(match back {
                    Some(b) => span.bg(b, 0.0),
                    None => span,
                })
            })
            .collect();
        text(r.text)
            .font(style)
            .color(fg)
            .spans(spans)
            .span_radius(0.0)
            .absolute(0.0, i as f32 * height)
            .h(height)
    });
    area.child(ruler)
        .child(el().w_full().h_full().inert().children(rows))
        .cursor(Cursor::Text)
        .on_drag(move |s: &mut State, d, tx| {
            let clicks = d.clicks;
            let (x, y) = (d.x, d.y);
            match d.phase {
                Phase::Down => {
                    tx.focus(key(id), false);
                    s.on_console(id, |c| {
                        c.touched |= d.touch;
                        let (row, col) = c.cell_at(x, y);
                        match clicks {
                            2 => c.term.select_word(row, col),
                            n if n > 2 => c.term.select_line(row),
                            _ => c.term.clear_selection(),
                        }
                    });
                }
                Phase::Move => {
                    let from = (d.start_x, d.start_y);
                    s.on_console(id, |c| {
                        if clicks < 2 {
                            let (a, b) = (c.cell_at(from.0, from.1), c.cell_at(x, y));
                            c.term.select(a, b);
                        }
                    });
                }
                // X1 and X4: Linux puts a selection in the primary selection.
                Phase::Up => {
                    tx.offer_primary_selection(move |s: &State| selection(s, id).unwrap_or_default())
                }
            }
        })
        .on_button(move |_: &mut State, b, tx| {
            if b != PointerButton::Middle || !cfg!(target_os = "linux") {
                return false;
            }
            tx.focus(key(id), false);
            tx.read_primary_selection(move |s: &mut State, t, _| {
                if let Some(t) = t.filter(|t| !t.is_empty()) {
                    paste_text(s, id, t);
                }
            });
            true
        })
        .on_wheel(move |s: &mut State, w, _| {
            let lines = w.ticks.map_or(w.dy / 18.0, |t| t * 3.0);
            s.on_console(id, |c| {
                let n = c.wheel_lines(lines);
                if !c.term.screen().alternate_screen() {
                    c.term.scroll(n);
                } else if n != 0 {
                    // A full-screen program has no history here. It gets arrow keys, as in other terminals.
                    let app = c.term.screen().application_cursor();
                    let arrow = match (n > 0, app) {
                        (true, false) => "\x1b[A",
                        (true, true) => "\x1bOA",
                        (false, false) => "\x1b[B",
                        (false, true) => "\x1bOB",
                    };
                    c.send(arrow.repeat(n.unsigned_abs().min(20) as usize).into_bytes());
                }
            });
            true
        })
}

pub fn selection(s: &State, id: u64) -> Option<String> {
    s.consoles.iter().find(|c| c.id == id)?.term.selected_text()
}

pub fn full_screen(s: &State, c: &Console, k: &Kit, layer: &mut Vec<El>) -> El {
    // S2 and S3: the bar shows for a moment, and again when the pointer reaches the top edge.
    let hint = s.hint_since.as_ref().is_some_and(|(w, _)| *w == c.window);
    if hint || !matches!(c.status, Status::Open) {
        let leave = text(format!(
            "Press {LEAVE} to leave full screen. Esc goes to the guest."
        ))
        .font(k.ty.small)
        .color(k.c.text_base)
        .px(12.0)
        .pt(8.0);
        let mut inner = Vec::new();
        let bar = tools(s, c, k, &mut inner);
        layer.push(
            col()
                .key("full-screen-bar")
                .pin(Some(0.0), Some(0.0), Some(0.0), None)
                .fill(k.c.bg_base)
                .child(leave)
                .child(bar),
        );
        layer.extend(inner);
    }
    col()
        .w_full()
        .h_full()
        .child(surface(s, c, k))
        .children(key_bar(s, c, k))
}

/// The sizes of a tile: the name, the label, the width and the height of its picture.
const SIZES: [(&str, &str, f32, f32); 4] = [
    ("normal", "Normal", 320.0, 200.0),
    ("wide", "Wide", 652.0, 200.0),
    ("tall", "Tall", 320.0, 412.0),
    ("large", "Large", 652.0, 412.0),
];

pub fn multiview(s: &State, k: &Kit) -> El {
    let wall = s.wall();
    if wall.is_empty() {
        return page().child(muted(k, "No running guest has a display."));
    }
    let tiles = wall.iter().map(|vm| tile(s, k, vm));
    scroller(
        "multiview",
        page()
            .child(muted(
                k,
                "Double-click a guest to open its console. Drag it, or press the arrow keys, to move it. Paused guests are left out.",
            ))
            .child(row().w_full().gap(12.0).flex_wrap().children(tiles)),
    )
}

fn tile(s: &State, k: &Kit, vm: &Vm) -> El {
    let c = s
        .consoles
        .iter()
        .find(|c| c.vm.key() == vm.key() && c.kind == Kind::Display);
    let note = match c.map(|c| (&c.status, c.window.as_str())) {
        Some((_, w)) if w != MAIN => "In its own window",
        Some((Status::Open, _)) => "",
        Some((Status::Connecting, _)) | None => "Connecting…",
        Some(_) => "Disconnected",
    };
    let size = s.config.wall_sizes.get(&vm.key());
    let at = SIZES
        .iter()
        .position(|z| Some(z.0) == size.map(String::as_str))
        .unwrap_or(0);
    let (_, label, w, h) = SIZES[at];
    let (open, by_key, resize) = (vm.key(), vm.key(), vm.key());
    let mut shown = el().w_full().h(h).fill(Color::BLACK);
    if let Some(c) = c {
        shown = shown.child(
            el().w_full()
                .h_full()
                .pixels_fit(&c.pixels, rune::SurfaceFit::Fit),
        );
        if c.status == Status::Open && c.window == MAIN {
            shown = shown.children(idle_notice(c, k));
        }
    }
    // M1 to M3: a tile only shows the guest. It takes no keys, and a double-click opens it.
    let e = col()
        .w(w)
        .radius(8.0)
        .border(1.0, k.c.border_muted)
        .clip_rounded(0.0)
        .hover_fill(k.c.hover)
        .focusable(true)
        .label(format!(
            "Display of {}. Press Enter to open it, or an arrow key to move it.",
            vm.name
        ))
        .on_key(move |s: &mut State, e, _| {
            match e.key {
                Key::Enter => s.open_tab(&by_key, 1),
                Key::Left => s.wall_step(&by_key, -1),
                Key::Right => s.wall_step(&by_key, 1),
                _ => return false,
            }
            true
        })
        .on_double_press(move |s: &mut State| s.open_tab(&open, 1))
        .child(shown)
        .child(
            row()
                .w_full()
                .px(10.0)
                .py(8.0)
                .gap(8.0)
                .items_center()
                .child(dot(k, vm.state()))
                .child(
                    text(&*vm.name)
                        .font(k.ty.small_medium)
                        .color(k.c.text_base)
                        .truncate()
                        .grow(1.0)
                        .min_w(0.0),
                )
                .child(text(note).font(k.ty.small).color(k.c.text_muted))
                .child(
                    small(k, label, &format!("size-{}", vm.key()), move |s, _| {
                        let next = SIZES[(at + 1) % SIZES.len()].0;
                        s.config.wall_sizes.insert(resize.clone(), next.into());
                        s.save_config();
                    })
                    .label(format!("Size of the tile: {label}")),
                ),
        );
    let to = vm.key();
    guest_handlers(s, e, vm.key(), Some(format!("tile-{}", vm.key()))).on_payload_drop_as(
        move |s: &mut State, d: &Dragged, _, _| {
            if let Some(from) = d.0.first() {
                s.wall_move(from, &to);
            }
        },
    )
}

impl State {
    /// Puts one guest of Multiview in the place of another.
    pub fn wall_move(&mut self, from: &str, to: &str) {
        let mut keys: Vec<String> = self.wall().iter().map(Vm::key).collect();
        let find = |k: &str| keys.iter().position(|v| v == k);
        if let (Some(a), Some(b)) = (find(from), find(to)) {
            let k = keys.remove(a);
            keys.insert(b, k);
            // Guests that are off now keep their place after these.
            keys.extend(
                self.config
                    .wall_order
                    .iter()
                    .filter(|o| !keys.contains(o))
                    .cloned()
                    .collect::<Vec<_>>(),
            );
            self.config.wall_order = keys;
            self.save_config();
        }
    }

    fn wall_step(&mut self, key: &str, by: isize) {
        let keys: Vec<String> = self.wall().iter().map(Vm::key).collect();
        let to = keys
            .iter()
            .position(|k| k == key)
            .and_then(|i| keys.get(i.checked_add_signed(by)?));
        if let Some(to) = to.cloned() {
            self.wall_move(key, &to);
        }
    }
}

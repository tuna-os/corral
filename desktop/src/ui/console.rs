//! Consoles: a guest's display, its terminal, the wall of displays, and full
//! screen. The rules C, R, Z, S, K, X and M in docs/client-gestures.md.

use super::*;
use crate::console::{Console, Kind, Status};
use crate::form::Form;
use crate::input::{ALT, CTRL, DELETE, PRINT, f_key, press_together, type_text};
use crate::state::Tone;
use rune::{Cursor, Phase, PointerButton, Span, TextStyle};
use rune_kit::{Menu, MenuItem};
use std::time::Instant;

#[cfg(target_os = "macos")]
pub const RELEASE: &str = "Control+Option";
#[cfg(not(target_os = "macos"))]
pub const RELEASE: &str = "left Ctrl+left Alt";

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
    } else {
        Kind::Display
    };
    let can = if kind == Kind::Display {
        vm.capabilities.vnc
    } else {
        vm.capabilities.tty
    };
    if !can {
        let what = if kind == Kind::Display {
            "display"
        } else {
            "terminal"
        };
        return page().child(muted(
            k,
            format!(
                "The {} backend does not offer a {what} for this guest.",
                vm.backend
            ),
        ));
    }
    let Some(c) = s
        .consoles
        .iter()
        .find(|c| c.vm.key() == vm.key() && c.kind == kind)
    else {
        return page().child(muted(k, "This is off. Start it to use its console."));
    };
    col()
        .key(format!("console-tab-{}", c.id))
        .w_full()
        .grow(1.0)
        .min_h(0.0)
        .child(tools(s, c, k, layer))
        .child(surface(s, c, k))
}

/// The bar above a console.
fn tools(s: &State, c: &Console, k: &Kit, layer: &mut Vec<El>) -> El {
    let id = c.id;
    let focused = s.focused_console == Some(id) && c.status == Status::Open;
    // C4: always say where the keyboard goes and how to get it back.
    let hint = match (&c.status, focused) {
        (Status::Connecting, _) => "Connecting…".to_string(),
        (Status::Closed(_), _) => "Disconnected".into(),
        (_, true) if s.config.release_chord => {
            format!("Keys go to the guest. Press {RELEASE} to release them.")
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
    if c.kind == Kind::Display {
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
        if c.guest_text.is_some() {
            // K2 in the other direction: the guest's clipboard comes here only when asked.
            bar = bar.child(small(
                k,
                "Copy the guest's clipboard",
                "guest-copy",
                move |s, tx| {
                    if let Some(t) = s
                        .consoles
                        .iter()
                        .find(|c| c.id == id)
                        .and_then(|c| c.guest_text.clone())
                    {
                        tx.copy(t);
                    }
                },
            ));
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
            if s.full_screen {
                "Leave full screen"
            } else {
                "Full screen"
            },
            "full-screen",
            move |s, tx| {
                set_full_screen(s, !s.full_screen, tx);
                tx.focus_when_shown(key(id), false);
            },
        ))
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
        .open(s.keys_menu)
        .on_close(|s: &mut State| s.keys_menu = false)
        .trigger(small(k, "Send keys", "send-keys", |s, _| {
            s.keys_menu = !s.keys_menu
        }));
    for (label, chord) in chords {
        menu = menu.item(MenuItem::new(label).on_select(move |s: &mut State| {
            s.keys_menu = false;
            s.on_console(id, |c| c.keys(|_, mut send| press_together(&chord, &mut send)));
        }));
    }
    menu.build(k, layer)
}

pub fn set_full_screen(s: &mut State, on: bool, tx: &mut Tx) {
    s.full_screen = on && !s.consoles.is_empty();
    if s.full_screen {
        show_hint(s);
    }
    tx.set_full_screen(s.full_screen);
}

/// Shows the bar of the full screen for four seconds.
fn show_hint(s: &mut State) {
    s.hint_since = Some(Instant::now());
    if s.handle.is_some() {
        s.job(
            |_| std::thread::sleep(HINT),
            |s, ()| s.hint_since = s.hint_since.filter(|t| t.elapsed() < HINT),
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

fn paste_text(s: &mut State, id: u64, t: String) {
    let send = move |s: &mut State, t: &str| {
        s.on_console(id, |c| match c.kind {
            Kind::Terminal => {
                let bytes = c.term.paste(t);
                c.type_bytes(bytes);
            }
            Kind::Display => c.keys(|_, mut send| type_text(t, &mut send)),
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
    let focused = s.focused_console == Some(id);
    let mut area = el()
        .key(key(id))
        .w_full()
        .grow(1.0)
        .min_h(0.0)
        .clip_rounded(0.0)
        .fill(Color::BLACK)
        .focusable(true)
        .role("application")
        .label(format!(
            "{} of {}",
            if c.kind == Kind::Display {
                "Display"
            } else {
                "Terminal"
            },
            c.vm.name
        ))
        .on_focus_change(move |s: &mut State, on, tx| {
            s.console_focus(id, on);
            tx.set_inhibit_shortcuts(on);
        })
        .on_layout(move |s: &mut State, [_, _, w, h]| {
            s.on_console(id, |c| {
                c.area = (w, h);
                c.fit_terminal();
            })
        })
        .on_drop_files(|s: &mut State, _, _| {
            // K3: a console has no way to take a file, so say so.
            s.notify(
                Tone::Info,
                "A console cannot take files",
                "To give a guest a disk image, drop it on Storage and images.",
            );
        });
    area = match c.kind {
        Kind::Display => display(area, c),
        Kind::Terminal => terminal(area, c),
    };
    if focused && c.status == Status::Open {
        area = area.child(
            el().pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0))
                .border(2.0, k.c.text_accent)
                .inert(),
        );
    }
    match &c.status {
        Status::Closed(_) if s.vm(&c.vm.key()).is_some_and(|v| !v.running) => {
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
        Status::Open => area,
    }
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

fn display(area: El, c: &Console) -> El {
    let id = c.id;
    area.child(picture(c))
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
        .on_pointer_move_local(move |s: &mut State, e, _| {
            if s.full_screen && e.window_y < 2.0 && s.hint_since.is_none() {
                show_hint(s);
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

const HINT: std::time::Duration = std::time::Duration::from_secs(4);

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
    if s.hint_since.is_some() || !matches!(c.status, Status::Open) {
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
    col().w_full().h_full().child(surface(s, c, k))
}

pub fn multiview(s: &State, k: &Kit) -> El {
    if s.consoles.is_empty() {
        return page().child(muted(k, "No running guest has a display."));
    }
    let tiles = s.consoles.iter().map(|c| {
        let id = c.id;
        let (open, enter_key) = (c.vm.key(), c.vm.key());
        let note = match &c.status {
            Status::Open => "",
            Status::Connecting => "Connecting…",
            Status::Closed(_) => "Disconnected",
        };
        // M1 to M3: a tile only shows the guest. It takes no keys, and a double-click opens it.
        col()
            .key(format!("tile-{id}"))
            .w(320.0)
            .radius(8.0)
            .border(1.0, k.c.border_muted)
            .clip_rounded(0.0)
            .hover_fill(k.c.hover)
            .focusable(true)
            .label(format!("Display of {}. Press Enter to open it.", c.vm.name))
            .on_key(move |s: &mut State, e, _| {
                let enter = e.key == rune::Key::Enter;
                if enter {
                    s.open_tab(&enter_key, 1);
                }
                enter
            })
            .on_double_press(move |s: &mut State| s.open_tab(&open, 1))
            .child(
                el().w_full().h(200.0).fill(Color::BLACK).child(
                    el().w_full()
                        .h_full()
                        .pixels_fit(&c.pixels, rune::SurfaceFit::Fit),
                ),
            )
            .child(
                row()
                    .w_full()
                    .px(10.0)
                    .py(8.0)
                    .gap(8.0)
                    .items_center()
                    .child(dot(k, c.vm.state()))
                    .child(
                        text(&*c.vm.name)
                            .font(k.ty.small_medium)
                            .color(k.c.text_base)
                            .grow(1.0),
                    )
                    .child(text(note).font(k.ty.small).color(k.c.text_muted)),
            )
    });
    scroller(
        "multiview",
        page()
            .child(muted(
                k,
                "Double-click a guest to open its console. Paused guests are left out.",
            ))
            .child(row().w_full().gap(12.0).flex_wrap().children(tiles)),
    )
}

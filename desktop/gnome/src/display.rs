//! The console: the guest's screen or terminal, and the keys on their way there.

use crate::console::{Console, Kind, Status};
use crate::direct::SECOND_WINDOW;
use crate::idle::Notice;
use crate::input::{ALT, CTRL, DELETE, Reserved, press_together, terminal_bytes};
use crate::state::{Corral, paste};
use crate::term;
use adw::{Shell, Style};
use rune::{
    Color, Cursor, El, Key, KeyEvent, Modifier, Phase, PhysicalInput, PhysicalKeyCode, PointerButton, Span,
    SurfaceFit, TextStyle, Tx, col, el, text,
};
use std::time::Instant;

type S = Shell<Corral>;

pub const KEY: &str = "console";

/// The area that shows the guest and takes the pointer and the keyboard.
pub fn surface(app: &Corral, c: &Console, style: &Style) -> El {
    let id = c.id;
    let area = el()
        .key(KEY)
        .w_full()
        .h_full()
        .clip_rounded(0.0)
        .fill(Color::BLACK)
        .focusable(true)
        .role("application")
        .label(format!("{} of {}", c.kind.label(), c.vm.name))
        .on_focus_change(move |s: &mut S, on, tx| {
            s.app.on_console(id, |c| {
                if !on {
                    c.release();
                }
                c.focused = on;
            });
            tx.set_inhibit_shortcuts(on);
            if !on {
                s.app.let_go(tx);
            }
        })
        .on_layout(move |s: &mut S, [_, _, w, h]| {
            let mut change = None;
            s.app.on_console(id, |c| {
                let new = std::mem::replace(&mut c.area, (w, h)) != (w, h);
                c.fit_terminal();
                if new {
                    change = c.area_changed();
                }
            });
            if let Some(change) = change {
                s.app.follow_later(id, change);
            }
        });
    let area = if c.kind.is_picture() {
        picture(area, app, c)
    } else {
        terminal(area, c)
    };
    let area = if c.kind == Kind::Display && c.status == Status::Open {
        area.on_drop_files(|s: &mut S, files, _| s.app.send_files(files.to_vec()))
    } else {
        area
    };
    let area = if c.window == SECOND_WINDOW {
        area.on_physical_input(|s: &mut S, input, tx| {
            let mut taken = false;
            for e in s.app.second_input(input, tx) {
                taken |= capture(s, &e, tx);
            }
            // The toolkit must still hear what the modifiers are.
            taken && matches!(input, PhysicalInput::Key { .. })
        })
    } else {
        area
    };
    let area = if c.focused && c.status == Status::Open {
        let frame = el().pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0));
        area.child(frame.border(2.0, style.accent_bg).inert())
    } else {
        area
    };
    area.children(idle_notice(c, style))
}

/// The notice of a desktop that nobody uses. It takes the pointer until somebody
/// is there: a click on the way to it must not land on what is under it.
fn idle_notice(c: &Console, style: &Style) -> Option<El> {
    let id = c.id;
    let words = |t: String, font| text(t).font(font).color(Color::WHITE).wrap().max_w(460.0);
    let (title, more, soon) = match c.idle.notice(Instant::now())? {
        Notice::Soon { title, text } => (title, Some(text), true),
        Notice::Here => ("You stay connected".into(), None, false),
        // The person goes on with their work under it.
        Notice::Update { title, text } => (title, Some(text), false),
    };
    let stay = soon.then(|| {
        text("Stay connected")
            .font(style.heading())
            .color(style.accent_fg)
            .px(14.0)
            .py(8.0)
            .radius(9.0)
            .fill(style.accent_bg)
            .key("idle-stay")
            .role("button")
            .on_press(move |s: &mut S, tx: &mut Tx| {
                tx.focus(KEY, false);
                s.app.idle_here(id)
            })
    });
    let card = col()
        .key("idle-notice")
        .gap(8.0)
        .padding(16.0)
        .radius(12.0)
        .items_center()
        .fill(style.toast_bg)
        .role("status")
        .live_region(rune::LiveRegion::Polite)
        .child(words(title, style.heading()))
        .children(more.map(|t| words(t, style.body())))
        .children(stay);
    let lane = col()
        .key("idle-lane")
        .pin(Some(0.0), Some(0.0), Some(0.0), Some(0.0))
        .items_center()
        .pt(24.0)
        .child(card);
    if !soon {
        return Some(lane.inert());
    }
    Some(
        lane.pointer_buttons([PointerButton::Secondary, PointerButton::Middle])
            .on_drag(move |s: &mut S, _, tx| {
                tx.focus(KEY, false);
                s.app.idle_here(id);
            })
            .on_pointer_move_local(move |s: &mut S, e, _| s.app.idle_moved(id, (e.x, e.y)))
            .on_wheel(move |s: &mut S, _, _| {
                s.app.idle_here(id);
                true
            }),
    )
}

fn picture(area: El, app: &Corral, c: &Console) -> El {
    let (id, p) = (c.id, c.placement());
    let (look, relative) = (app.look(c), app.is_relative(c));
    // Full screen and its bar belong to the first window.
    let first = c.window != SECOND_WINDOW;
    let pointer = look.drawn.map(|((x, y), (w, h), pixels)| {
        el().absolute(p.x + x as f32 * p.scale, p.y + y as f32 * p.scale)
            .size(w as f32 * p.scale, h as f32 * p.scale)
            .pixels(&pixels)
            .inert()
    });
    let screen = el()
        .absolute(p.x, p.y)
        .size(c.screen.0 * p.scale, c.screen.1 * p.scale)
        .inert();
    let screen = match app.gpu_screen(c) {
        Some(surface) => screen.native_surface(surface, SurfaceFit::Fill),
        None => screen.pixels(&c.pixels),
    };
    area.child(screen)
        .children(pointer)
        .cursor(look.cursor)
        .pointer_buttons([PointerButton::Secondary, PointerButton::Middle])
        .on_drag(move |s: &mut S, d, tx| {
            let button = tx.button();
            if relative {
                // The first click only gives the mouse to the guest.
                if d.phase == Phase::Down {
                    tx.focus(KEY, false);
                    s.app.grab(tx);
                }
                return;
            }
            match d.phase {
                Phase::Down => {
                    tx.focus(KEY, false);
                    s.app.on_console(id, |c| c.button(button, true, d.x, d.y));
                }
                Phase::Move => s.app.on_console(id, |c| c.pointer_move(d.x, d.y)),
                Phase::Up => s.app.on_console(id, |c| c.button(button, false, d.x, d.y)),
            }
        })
        .on_pointer_move_local(move |s: &mut S, e, _| {
            if first && s.app.full_screen && e.window_y < 2.0 {
                s.app.edge = Some(std::time::Instant::now());
            }
            if !relative {
                s.app.on_console(id, |c| c.pointer_move(e.x, e.y));
            }
        })
        .on_wheel(move |s: &mut S, w, _| {
            // A notch is one step. A trackpad moves in points, and 40 of them make a step.
            let y = w.ticks.unwrap_or(w.unrouted_dy.unwrap_or(w.dy) / 40.0);
            let sideways = if w.unrouted_dy.is_some() { 0.0 } else { w.dx / 40.0 };
            s.app
                .on_console(id, |c| c.wheel(w.ticks_x.unwrap_or(sideways), y));
            true
        })
        .on_magnify(move |s: &mut S, m, _| {
            s.app.on_console(id, |c| {
                if m.wheel {
                    // Ctrl+wheel belongs to the guest, which already has Ctrl down.
                    c.wheel(0.0, m.ticks.unwrap_or(m.delta * 10.0));
                } else {
                    c.zoom_at(1.0 + m.delta, m.x, m.y);
                }
            });
            true
        })
}

/// The colours of GNOME Console.
const ANSI: [u32; 16] = [
    0x241f31, 0xc01c28, 0x2ec27e, 0xf5c211, 0x1e78e4, 0x9841bb, 0x0ab9dc, 0xc0bfbc, 0x5e5c64, 0xed333b,
    0x57e389, 0xf8e45c, 0x51a1ff, 0xc061cb, 0x4fd2fd, 0xf6f5f4,
];

fn ink(c: vt100::Color, bright: bool) -> Option<Color> {
    match c {
        vt100::Color::Default => None,
        vt100::Color::Rgb(r, g, b) => Some(Color::srgb_u8(r, g, b)),
        vt100::Color::Idx(i @ 0..=7) if bright => Some(Color::srgb(ANSI[i as usize + 8])),
        vt100::Color::Idx(i @ 0..=15) => Some(Color::srgb(ANSI[i as usize])),
        vt100::Color::Idx(i @ 16..=231) => {
            let step = |n: u8| if n == 0 { 0 } else { 55 + n * 40 };
            let n = i - 16;
            Some(Color::srgb_u8(step(n / 36), step(n / 6 % 6), step(n % 6)))
        }
        vt100::Color::Idx(i) => {
            let grey = 8 + (i - 232) * 10;
            Some(Color::srgb_u8(grey, grey, grey))
        }
    }
}

fn line(r: term::Row, style: TextStyle, top: f32) -> El {
    let (fg, bg) = (Color::WHITE, Color::BLACK);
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
                (front, back) = (Color::WHITE, Some(Color::srgb(0x3584e4)));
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
    let line = text(r.text).font(style).color(fg).spans(spans).span_radius(0.0);
    line.absolute(0.0, top).h(style.line_height)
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
        .inert();
    let ruler = ruler.on_layout(move |s: &mut S, [_, _, w, _]| {
        s.app.on_console(id, |c| {
            c.cell = (w / 10.0, height);
            c.fit_terminal();
        });
    });
    let rows = c.term.rows().into_iter().enumerate();
    let rows = rows.map(|(i, r)| line(r, style, i as f32 * height));
    area.child(ruler)
        .child(el().w_full().h_full().inert().children(rows))
        .cursor(Cursor::Text)
        .on_drag(move |s: &mut S, d, tx| {
            let (x, y, clicks) = (d.x, d.y, d.clicks);
            let mut selected = None;
            s.app.on_console(id, |c| match d.phase {
                Phase::Down => {
                    let (row, col) = c.cell_at(x, y);
                    match clicks {
                        2 => c.term.select_word(row, col),
                        n if n > 2 => c.term.select_line(row),
                        _ => c.term.clear_selection(),
                    }
                }
                Phase::Move if clicks < 2 => {
                    let (from, to) = (c.cell_at(d.start_x, d.start_y), c.cell_at(x, y));
                    c.term.select(from, to);
                }
                Phase::Move => {}
                Phase::Up => selected = c.term.selected_text(),
            });
            if d.phase == Phase::Down {
                tx.focus(KEY, false);
            }
            // Linux puts a selection in the primary selection.
            if selected.is_some() {
                tx.offer_primary_selection(move |_: &S| selected.clone().unwrap_or_default());
            }
        })
        .on_button(move |_: &mut S, b, tx| {
            if b != PointerButton::Middle {
                return false;
            }
            tx.focus(KEY, false);
            tx.read_primary_selection(move |s: &mut S, t, _| {
                if let Some(t) = t.filter(|t| !t.is_empty()) {
                    s.app.on_console(id, |c| {
                        let bytes = c.term.paste(&t);
                        c.type_bytes(bytes);
                    });
                }
            });
            true
        })
        .on_wheel(move |s: &mut S, w, _| {
            let lines = w.ticks.map_or(w.dy / height, |t| t * 3.0);
            s.app.on_console(id, |c| {
                let n = c.wheel_lines(lines);
                if !c.term.screen().alternate_screen() {
                    c.term.scroll(n);
                } else if n != 0 {
                    // A full-screen program has no history here. It gets arrow keys, as in other terminals.
                    let arrow = match (n > 0, c.term.screen().application_cursor()) {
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

/// Sees each key before anything else. With the focus in the console, every
/// key goes to the guest except the reserved ones.
pub fn capture(s: &mut S, e: &KeyEvent, tx: &mut Tx) -> bool {
    let second = tx.window_key() == Some(SECOND_WINDOW);
    // A key anywhere in the window says that somebody is there.
    if let Some(id) = s.app.console.as_ref().map(|c| c.id) {
        s.app.idle_here(id);
    }
    let Some(c) = s.app.console_in(second).filter(|c| c.focused) else {
        return false;
    };
    let id = c.id;
    let reserved = if c.kind.is_picture() {
        c.keys(|k, mut send| k.down(e, &mut send))
    } else {
        // Ctrl+C is for the guest. Ctrl+Shift+C and V copy and paste.
        let clipboard = e.mods.ctrl && e.mods.shift;
        if clipboard && e.is_command('c') {
            if let Some(t) = c.term.selected_text() {
                tx.copy(t);
            }
            return true;
        }
        if clipboard && e.is_command('v') {
            s.act(tx, |_, ev| paste(ev, id));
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
    };
    match reserved {
        Some(Reserved::Release) => tx.blur(),
        Some(Reserved::FullScreen) if !second => {
            let on = !s.app.full_screen;
            full_screen(&mut s.app, on, tx);
        }
        Some(Reserved::CtrlAltDel) => s.app.on_console(id, |c| press(c, &[CTRL, ALT, DELETE])),
        _ => {}
    }
    true
}

/// A modifier that a person pressed on its own, from the physical keyboard.
pub fn modifier_event(input: &PhysicalInput) -> Option<KeyEvent> {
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
        // The right Alt can be AltGr, which the guest must not see as Alt.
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

pub fn capture_up(s: &mut S, e: &KeyEvent, tx: &mut Tx) -> bool {
    if matches!(e.key, Key::Modifier { .. }) {
        return false;
    }
    let second = tx.window_key() == Some(SECOND_WINDOW);
    let Some(c) = s.app.console_in(second).filter(|c| c.focused) else {
        return false;
    };
    if c.kind.is_picture() {
        c.keys(|k, mut send| k.up(e, &mut send));
    } else {
        c.keyboard.up(e, &mut |_, _| {});
    }
    true
}

/// Presses keys together in the guest's display.
pub fn press(c: &mut Console, keys: &[u32]) {
    c.release();
    if c.kind != Kind::Terminal {
        c.keys(|_, mut send| press_together(keys, &mut send));
    }
}

pub fn full_screen(app: &mut Corral, on: bool, tx: &mut Tx) {
    if let Some(c) = &mut app.console {
        c.release();
    }
    app.full_screen = on;
    app.edge = on.then(std::time::Instant::now);
    tx.set_full_screen(on);
    tx.focus_when_shown(KEY, false);
}

#[cfg(test)]
mod tests {
    use super::*;
    use rune::Mods;

    #[test]
    fn a_modifier_on_its_own_is_a_key_for_the_guest() {
        let event = |key, pressed, repeat| {
            modifier_event(&PhysicalInput::Key {
                key,
                mods: Mods::default(),
                pressed,
                repeat,
                text: None,
                consumed_mods: Mods::default(),
            })
            .map(|e| e.key.clone())
        };
        let is = |modifier, pressed| Some(Key::Modifier { modifier, pressed });
        for pressed in [true, false] {
            let ctrl = event(PhysicalKeyCode::ControlLeft, pressed, false);
            assert_eq!(ctrl, is(Modifier::ControlLeft, pressed));
        }
        // The right Alt can be AltGr: only its release goes.
        assert_eq!(event(PhysicalKeyCode::AltRight, true, false), None);
        assert_eq!(
            event(PhysicalKeyCode::AltRight, false, false),
            is(Modifier::AltRight, false)
        );
        assert_eq!(event(PhysicalKeyCode::ShiftLeft, true, true), None, "a repeat");
        assert_eq!(event(PhysicalKeyCode::KeyA, true, false), None);
    }
}

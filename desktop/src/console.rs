//! One open console: the connection, the picture and what the guest was told
//! about the keyboard and the pointer.

use crate::input::Keyboard;
use crate::model::Vm;
use crate::term::Term;
use crate::vnc::{self, Rfb};
use crate::wire::Outgoing;
use rune::{Pixels, PointerButton};
use std::sync::atomic::AtomicBool;
use std::sync::{Arc, Mutex};

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kind {
    Display,
    Terminal,
}

#[derive(Clone, Debug, PartialEq)]
pub enum Status {
    Connecting,
    Open,
    Closed(String),
}

/// Shared with the connection's thread, which decodes pictures off the
/// interface's thread.
#[derive(Default)]
pub struct Feed {
    pub rfb: Mutex<Rfb>,
    /// An update is on its way to the interface.
    pub queued: AtomicBool,
}

pub struct Console {
    /// Tells this connection from an earlier one to the same guest.
    pub id: u64,
    pub vm: Vm,
    pub kind: Kind,
    pub status: Status,
    pub feed: Arc<Feed>,
    pub pixels: Pixels,
    pub screen: (f32, f32),
    pub can_resize: bool,
    pub guest_text: Option<String>,
    pub term: Term,
    pub font_size: f32,
    /// The size of one character cell, as the toolkit draws it.
    pub cell: (f32, f32),
    pub out: Option<Outgoing>,
    pub keyboard: Keyboard,
    /// 1:1 instead of fitting the window.
    pub actual_size: bool,
    pub zoom: f32,
    pub pan: (f32, f32),
    /// The size of the area that shows the guest.
    pub area: (f32, f32),
    buttons: u8,
    at: (u16, u16),
    wheel: (f32, f32),
}

/// Where the guest's screen is drawn: a scale and the top-left corner.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct Placement {
    pub scale: f32,
    pub x: f32,
    pub y: f32,
}

fn button_bit(b: PointerButton) -> u8 {
    match b {
        PointerButton::Primary => 1,
        PointerButton::Middle => 2,
        PointerButton::Secondary => 4,
        _ => 0,
    }
}

impl Console {
    pub fn new(id: u64, vm: Vm, kind: Kind) -> Self {
        Self {
            id,
            vm,
            kind,
            status: Status::Connecting,
            feed: Arc::default(),
            pixels: Pixels::new(),
            screen: (0.0, 0.0),
            can_resize: false,
            guest_text: None,
            term: Term::default(),
            font_size: 13.0,
            cell: (0.0, 0.0),
            out: None,
            keyboard: Keyboard::default(),
            actual_size: false,
            zoom: 1.0,
            pan: (0.0, 0.0),
            area: (0.0, 0.0),
            buttons: 0,
            at: (0, 0),
            wheel: (0.0, 0.0),
        }
    }

    /// Copies what changed from the connection to the picture on screen.
    pub fn take_frame(&mut self) {
        let mut rfb = self.feed.rfb.lock().unwrap_or_else(|e| e.into_inner());
        if rfb.ready() && self.status == Status::Connecting {
            self.status = Status::Open;
        }
        self.can_resize = rfb.can_resize;
        if let Some(t) = rfb.guest_text.take() {
            self.guest_text = Some(t);
        }
        let dirty = std::mem::take(&mut rfb.screen.dirty);
        let (w, h) = (rfb.screen.w as u32, rfb.screen.h as u32);
        if dirty.is_empty() || w == 0 || h == 0 {
            return;
        }
        if self.pixels.size() != (w, h) {
            self.pixels.set(w, h, rfb.screen.rgba.clone());
        } else {
            self.pixels.update_rects(w, h, &rfb.screen.rgba, &dirty);
        }
        self.screen = (w as f32, h as f32);
    }

    pub fn send(&self, bytes: Vec<u8>) {
        if let (Some(out), Status::Open) = (&self.out, &self.status) {
            out.send(bytes);
        }
    }

    /// Runs `f` with a function that sends key symbols to the guest's display.
    pub fn keys<T>(&mut self, f: impl FnOnce(&mut Keyboard, &mut dyn FnMut(u32, bool)) -> T) -> T {
        let mut bytes = Vec::new();
        let result = f(&mut self.keyboard, &mut |sym, down| {
            bytes.extend(vnc::key(sym, down))
        });
        if !bytes.is_empty() {
            self.send(bytes);
        }
        result
    }

    /// Lets go of every key and button that the guest thinks is down.
    pub fn release(&mut self) {
        if self.kind == Kind::Display {
            self.keys(|k, mut send| k.release_all(&mut send));
            if std::mem::take(&mut self.buttons) != 0 {
                self.send(vnc::pointer(0, self.at.0, self.at.1));
            }
        }
    }

    pub fn placement(&self) -> Placement {
        let ((w, h), (aw, ah)) = (self.screen, self.area);
        if w <= 0.0 || h <= 0.0 || aw <= 0.0 || ah <= 0.0 {
            return Placement {
                scale: 1.0,
                x: 0.0,
                y: 0.0,
            };
        }
        let base = if self.actual_size {
            1.0
        } else {
            (aw / w).min(ah / h)
        };
        let scale = base * self.zoom;
        // A screen smaller than the area stays in the middle. A larger one moves, but never past its edge.
        let axis = |screen: f32, area: f32, pan: f32| {
            let spare = area - screen * scale;
            if spare >= 0.0 {
                spare / 2.0
            } else {
                (spare / 2.0 + pan).clamp(spare, 0.0)
            }
        };
        Placement {
            scale,
            x: axis(w, aw, self.pan.0),
            y: axis(h, ah, self.pan.1),
        }
    }

    /// The guest's pixel under a point in the area. Points outside the screen
    /// give the nearest edge, so a drag that leaves the window still works.
    fn guest_point(&self, x: f32, y: f32) -> (u16, u16) {
        let p = self.placement();
        let at = |v: f32, from: f32, size: f32| {
            ((v - from) / p.scale).floor().clamp(0.0, (size - 1.0).max(0.0)) as u16
        };
        (at(x, p.x, self.screen.0), at(y, p.y, self.screen.1))
    }

    pub fn pointer_move(&mut self, x: f32, y: f32) {
        self.follow(x, y);
        let at = self.guest_point(x, y);
        if at != self.at {
            self.at = at;
            self.send(vnc::pointer(self.buttons, at.0, at.1));
        }
    }

    pub fn button(&mut self, button: PointerButton, down: bool, x: f32, y: f32) {
        self.keyboard.pointer_used();
        self.at = self.guest_point(x, y);
        let bit = button_bit(button);
        self.buttons = if down {
            self.buttons | bit
        } else {
            self.buttons & !bit
        };
        self.send(vnc::pointer(self.buttons, self.at.0, self.at.1));
    }

    /// Turns the wheel in the guest. `dx` and `dy` are in steps, and a positive
    /// number moves the content right or down, as the toolkit counts.
    pub fn wheel(&mut self, dx: f32, dy: f32) {
        self.wheel.0 += dx;
        self.wheel.1 += dy;
        let mut bytes = Vec::new();
        let (at, held) = (self.at, self.buttons);
        let mut turn = |amount: &mut f32, back: u8, forward: u8| {
            // At most ten steps at once: a fast trackpad must not flood the guest.
            for _ in 0..10 {
                if amount.abs() < 1.0 {
                    return;
                }
                let bit = if *amount > 0.0 { back } else { forward };
                *amount -= amount.signum();
                bytes.extend(vnc::pointer(held | bit, at.0, at.1));
                bytes.extend(vnc::pointer(held, at.0, at.1));
            }
            *amount = 0.0;
        };
        turn(&mut self.wheel.1, 1 << 3, 1 << 4);
        turn(&mut self.wheel.0, 1 << 5, 1 << 6);
        if !bytes.is_empty() {
            self.send(bytes);
        }
    }

    /// Whole lines for a terminal. Parts of a line wait for the next turn.
    pub fn wheel_lines(&mut self, lines: f32) -> i32 {
        self.wheel.1 += lines;
        let whole = self.wheel.1.trunc();
        self.wheel.1 -= whole;
        whole as i32
    }

    /// Changes the zoom and keeps the point under the fingers in place.
    pub fn zoom_at(&mut self, factor: f32, x: f32, y: f32) {
        let before = self.placement();
        let (gx, gy) = ((x - before.x) / before.scale, (y - before.y) / before.scale);
        self.zoom = (self.zoom * factor).clamp(1.0, 8.0);
        let scale = self.placement().scale;
        let pan =
            |at: f32, guest: f32, screen: f32, area: f32| at - guest * scale - (area - screen * scale) / 2.0;
        self.pan = (
            pan(x, gx, self.screen.0, self.area.0),
            pan(y, gy, self.screen.1, self.area.1),
        );
        self.settle();
    }

    /// Drops the part of the pan that goes past the edge.
    fn settle(&mut self) {
        let p = self.placement();
        let keep = |at: f32, screen: f32, area: f32| {
            let spare = area - screen * p.scale;
            if spare >= 0.0 { 0.0 } else { at - spare / 2.0 }
        };
        self.pan = (
            keep(p.x, self.screen.0, self.area.0),
            keep(p.y, self.screen.1, self.area.1),
        );
    }

    /// Moves a zoomed screen when the pointer is near the edge of the area.
    fn follow(&mut self, x: f32, y: f32) {
        const EDGE: f32 = 32.0;
        let near = |v: f32, area: f32| {
            if v < EDGE {
                (EDGE - v) / 2.0
            } else if v > area - EDGE {
                (area - EDGE - v) / 2.0
            } else {
                0.0
            }
        };
        self.pan.0 += near(x, self.area.0);
        self.pan.1 += near(y, self.area.1);
        self.settle();
    }

    /// Fits the terminal to its area.
    pub fn fit_terminal(&mut self) {
        let ((cw, ch), (w, h)) = (self.cell, self.area);
        if cw > 1.0 && ch > 1.0 && w > 0.0 && h > 0.0 {
            self.term.resize((h / ch) as u16, (w / cw) as u16);
        }
    }

    /// The terminal's row and column under a point.
    pub fn cell_at(&self, x: f32, y: f32) -> (u16, u16) {
        let (rows, cols) = self.term.size();
        let at = |v: f32, size: f32, n: u16| (v / size.max(1.0)).clamp(0.0, n as f32 - 1.0) as u16;
        (at(y, self.cell.1, rows), at(x, self.cell.0, cols))
    }

    /// Sends what a person typed to a terminal, and shows the newest line.
    pub fn type_bytes(&mut self, bytes: Vec<u8>) {
        self.term.show_newest();
        self.term.clear_selection();
        self.send(bytes);
    }

    pub fn reset_view(&mut self, actual_size: bool) {
        self.actual_size = actual_size;
        self.zoom = 1.0;
        self.pan = (0.0, 0.0);
    }

    pub fn ask_for_size(&self) {
        let rfb = self.feed.rfb.lock().unwrap_or_else(|e| e.into_inner());
        let (w, h) = (
            self.area.0.clamp(320.0, 7680.0) as u16,
            self.area.1.clamp(200.0, 4320.0) as u16,
        );
        self.send(rfb.set_size(w, h));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::mpsc::Receiver;

    fn console() -> (Console, Receiver<Vec<u8>>) {
        let mut c = Console::new(1, Vm::default(), Kind::Display);
        let (out, rx) = Outgoing::test();
        c.out = Some(out);
        c.status = Status::Open;
        c.screen = (800.0, 600.0);
        c.area = (1600.0, 600.0);
        (c, rx)
    }

    fn sent(rx: &Receiver<Vec<u8>>) -> Vec<u8> {
        rx.try_iter().flatten().collect()
    }

    #[test]
    fn a_click_lands_on_the_right_pixel_beside_the_letterbox() {
        let (mut c, rx) = console();
        assert_eq!(
            c.placement(),
            Placement {
                scale: 1.0,
                x: 400.0,
                y: 0.0
            }
        );
        c.button(PointerButton::Primary, true, 410.0, 20.0);
        assert_eq!(sent(&rx), vnc::pointer(1, 10, 20));
        c.button(PointerButton::Primary, false, 5000.0, -50.0);
        assert_eq!(
            sent(&rx),
            vnc::pointer(0, 799, 0),
            "a release outside still arrives"
        );
    }

    #[test]
    fn a_pinch_keeps_the_point_under_the_fingers_and_sends_nothing() {
        let (mut c, rx) = console();
        c.area = (800.0, 600.0);
        let before = c.guest_point(200.0, 150.0);
        c.zoom_at(2.0, 200.0, 150.0);
        assert_eq!(c.guest_point(200.0, 150.0), before);
        assert_eq!(c.placement().scale, 2.0);
        c.zoom_at(0.01, 0.0, 0.0);
        assert_eq!(
            c.placement(),
            Placement {
                scale: 1.0,
                x: 0.0,
                y: 0.0
            }
        );
        assert!(sent(&rx).is_empty());
    }

    #[test]
    fn a_zoomed_screen_never_leaves_a_gap() {
        let (mut c, _rx) = console();
        c.area = (800.0, 600.0);
        c.zoom_at(3.0, 400.0, 300.0);
        (0..500).for_each(|_| c.pointer_move(799.0, 599.0));
        let p = c.placement();
        assert_eq!((p.x, p.y), (800.0 - 2400.0, 600.0 - 1800.0));
        assert_eq!(
            c.guest_point(799.9, 599.9),
            (799, 599),
            "the far corner can be reached"
        );
    }

    #[test]
    fn small_wheel_moves_add_up_and_a_fast_one_is_limited() {
        let (mut c, rx) = console();
        c.wheel(0.0, 0.5);
        assert!(sent(&rx).is_empty());
        c.wheel(0.0, 0.5);
        assert_eq!(sent(&rx), [vnc::pointer(8, 0, 0), vnc::pointer(0, 0, 0)].concat());
        c.wheel(0.0, -500.0);
        assert_eq!(sent(&rx).len(), 10 * 12);
        c.wheel(-1.0, 0.0);
        assert_eq!(sent(&rx)[1], 64, "the other axis works too");
    }

    #[test]
    fn losing_focus_releases_the_button() {
        let (mut c, rx) = console();
        c.button(PointerButton::Secondary, true, 500.0, 50.0);
        c.release();
        c.release();
        assert_eq!(
            sent(&rx),
            [vnc::pointer(4, 100, 50), vnc::pointer(0, 100, 50)].concat()
        );
    }

    #[test]
    fn nothing_is_sent_to_a_closed_console() {
        let (mut c, rx) = console();
        c.status = Status::Closed("x".into());
        c.button(PointerButton::Primary, true, 1.0, 1.0);
        assert!(sent(&rx).is_empty());
    }
}

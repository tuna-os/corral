//! One open console: the connection, the picture and what the guest was told
//! about the keyboard and the pointer.

use crate::idle::Idle;
use crate::input::{Keyboard, press_together, symbol, terminal_bytes};
use crate::model::Vm;
use crate::term::Term;
use crate::touch::{Action, Finger, Touch};
use crate::vnc::{self, Rfb};
use crate::wire::Outgoing;
use rune::{Key, KeyEvent, Mods, Pixels, PointerButton};
use std::sync::atomic::AtomicBool;
use std::sync::{Arc, Mutex};
use std::time::Duration;

/// How long the area keeps one size before the guest is asked for it. A drag
/// of the window changes the area at each frame.
const SETTLE: Duration = Duration::from_millis(300);

/// Runs `done` once the area had time to settle, off the interface's thread.
pub fn after_settle(done: impl FnOnce() + Send + 'static) {
    // It fails only with no thread left. The next change of the area tries again.
    let _ = rune::task::spawn_after("settle", SETTLE, done);
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kind {
    Display,
    Terminal,
    /// Remote Desktop: a picture like [`Kind::Display`], from inside the guest.
    Remote,
}

impl Kind {
    /// It shows a picture and takes a pointer.
    pub fn is_picture(self) -> bool {
        self != Kind::Terminal
    }

    /// The screen comes over RDP from Corral itself. Nobody signs in there:
    /// the rights on the server decide.
    pub fn integrated(self, vm: &Vm) -> bool {
        self == Kind::Display && vm.integrated_display
    }

    /// Its name in the server's addresses.
    pub fn path(self) -> &'static str {
        match self {
            Kind::Display => "vnc",
            Kind::Terminal => "tty",
            Kind::Remote => "rdp",
        }
    }

    /// The backend offers it for this guest.
    pub fn offered(self, vm: &Vm) -> bool {
        let c = &vm.capabilities;
        match self {
            Kind::Display => c.vnc,
            Kind::Terminal => c.tty,
            Kind::Remote => c.rdp,
        }
    }

    pub fn label(self) -> &'static str {
        match self {
            Kind::Display => "Display",
            Kind::Terminal => "Terminal",
            Kind::Remote => "Remote Desktop",
        }
    }
}

#[derive(Clone, Debug, PartialEq)]
pub enum Status {
    Connecting,
    Open,
    Closed(String),
    /// Remote Desktop needs a name and a password. The text says what went
    /// wrong with the last ones.
    SignIn(Option<String>),
    /// The guest showed a certificate that nobody accepted yet: its fingerprint,
    /// and if an earlier one was accepted.
    Certificate {
        print: String,
        changed: bool,
    },
}

/// Shared with the connection's thread, which decodes pictures off the
/// interface's thread.
#[derive(Default)]
pub struct Feed {
    pub rfb: Mutex<Rfb>,
    /// An update is on its way to the interface.
    pub queued: AtomicBool,
}

impl Feed {
    pub fn rfb(&self) -> std::sync::MutexGuard<'_, Rfb> {
        self.rfb.lock().unwrap_or_else(|e| e.into_inner())
    }
}

pub struct Console {
    /// Tells this connection from an earlier one to the same guest.
    pub id: u64,
    pub vm: Vm,
    pub kind: Kind,
    pub status: Status,
    /// The window that shows it.
    pub window: String,
    /// It has the keyboard of its window.
    pub focused: bool,
    pub feed: Arc<Feed>,
    pub pixels: Pixels,
    pub screen: (f32, f32),
    pub can_resize: bool,
    /// The guest's clipboard takes text and pictures from this client.
    pub can_paste: bool,
    /// What the guest copied last, for the clipboard of this computer.
    pub guest_copy: Option<rune::ClipboardContent>,
    pub term: Term,
    pub font_size: f32,
    /// The size of one character cell, as the toolkit draws it.
    pub cell: (f32, f32),
    pub out: Option<Outgoing>,
    /// Kept from the dialog until the guest answers, and in memory only.
    pub login: Option<crate::rdp::Login>,
    pub keyboard: Keyboard,
    /// 1:1 instead of fitting the window.
    pub actual_size: bool,
    pub zoom: f32,
    pub pan: (f32, f32),
    /// The size of the area that shows the guest.
    pub area: (f32, f32),
    pub touch: Touch,
    /// The guest's pixel under the cursor that a finger moves. `None` until a
    /// finger has used the trackpad mode.
    pub cursor: Option<(f32, f32)>,
    /// A finger has touched it, so the key bar shows.
    pub touched: bool,
    /// Trackpad mode or not, if a person chose it on the key bar.
    pub touch_mode: Option<bool>,
    /// Modifiers from the key bar. They count for the next key only.
    pub sticky: Vec<Sticky>,
    /// The key bar shows its second row.
    pub more_keys: bool,
    /// Ask the guest for the window's size as soon as it can take one.
    pub resize_at_start: bool,
    /// The pod of the integrated display that this session is with.
    pub pod: Option<String>,
    /// The session ended, and the display can be in another pod now.
    pub awaits_move: bool,
    /// The notice of a desktop that nobody uses.
    pub idle: Idle,
    /// A person chose that the guest's screen keeps the size of the area.
    pub follow: bool,
    /// It keeps the size whatever a person chose, as over a machine's own display.
    pub always_follow: bool,
    /// Counts the changes of the area, so only the last one is sent.
    changes: u64,
    /// The size that the guest was asked for last.
    asked: Option<(u16, u16)>,
    buttons: u8,
    at: (u16, u16),
    wheel: (f32, f32),
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Sticky {
    Ctrl,
    Alt,
    Super,
    Shift,
}

impl Sticky {
    pub const ALL: [Sticky; 4] = [Sticky::Ctrl, Sticky::Alt, Sticky::Super, Sticky::Shift];

    pub fn label(self) -> &'static str {
        match self {
            Sticky::Ctrl => "Ctrl",
            Sticky::Alt => "Alt",
            Sticky::Super => "Super",
            Sticky::Shift => "Shift",
        }
    }

    fn sym(self) -> u32 {
        match self {
            Sticky::Ctrl => crate::input::CTRL,
            Sticky::Alt => crate::input::ALT,
            Sticky::Super => 0xffeb,
            Sticky::Shift => crate::input::SHIFT,
        }
    }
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

/// The clipboard of this computer on its way to a guest's clipboard: the text,
/// or the picture when there is no text.
pub fn for_guest(content: &rune::ClipboardContent) -> Option<Vec<u8>> {
    match content.text() {
        "" => content.image().map(|p| vnc::picture(p.png())),
        text => Some(vnc::clipboard(text)),
    }
}

impl Console {
    pub fn new(id: u64, vm: Vm, kind: Kind) -> Self {
        Self {
            id,
            vm,
            kind,
            status: Status::Connecting,
            window: crate::state::MAIN.into(),
            focused: false,
            feed: Arc::default(),
            pixels: Pixels::new(),
            screen: (0.0, 0.0),
            can_resize: false,
            can_paste: false,
            guest_copy: None,
            term: Term::default(),
            font_size: 13.0,
            cell: (0.0, 0.0),
            out: None,
            login: None,
            pod: None,
            awaits_move: false,
            keyboard: Keyboard::default(),
            actual_size: false,
            zoom: 1.0,
            pan: (0.0, 0.0),
            area: (0.0, 0.0),
            touch: Touch::default(),
            cursor: None,
            touched: false,
            touch_mode: None,
            sticky: Vec::new(),
            more_keys: false,
            resize_at_start: false,
            idle: Idle::default(),
            follow: false,
            always_follow: false,
            changes: 0,
            asked: None,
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
        self.can_paste = rfb.can_paste;
        if let Some(copied) = rfb.copied.take() {
            self.guest_copy = match copied {
                vnc::Copied::Nothing => None,
                vnc::Copied::Text(t) => Some(rune::ClipboardContent::new(t)),
                vnc::Copied::Picture(png) => {
                    rune::ClipboardImage::from_png(png).map(|p| rune::ClipboardContent::new("").with_image(p))
                }
            };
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
        drop(rfb);
        if self.can_resize && self.area.0 > 0.0 && std::mem::take(&mut self.resize_at_start) {
            self.ask_for_size();
        }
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
        if self.kind.is_picture() {
            self.keys(|k, mut send| k.release_all(&mut send));
            if std::mem::take(&mut self.buttons) != 0 {
                self.send(vnc::pointer(0, self.at.0, self.at.1));
            }
        }
    }

    // ── The key bar ─────────────────────────────────────────────

    pub fn toggle_sticky(&mut self, m: Sticky) {
        if self.sticky.contains(&m) {
            self.sticky.retain(|s| *s != m);
        } else {
            self.sticky.push(m);
        }
    }

    /// The key as a terminal hears it with the modifiers of the key bar.
    pub fn with_sticky(&mut self, e: &KeyEvent) -> KeyEvent {
        let mut e = e.clone();
        for m in std::mem::take(&mut self.sticky) {
            match m {
                Sticky::Ctrl => e.mods.ctrl = true,
                Sticky::Alt => e.mods.alt = true,
                Sticky::Shift => e.mods.shift = true,
                Sticky::Super => {}
            }
        }
        // With Ctrl a letter is a command and not text.
        if let Key::Text(t) = &e.key
            && e.mods.ctrl
            && !e.mods.alt
            && let Some(c) = t.chars().next().filter(|c| *c != ' ')
        {
            e.key = Key::Command(c.to_ascii_lowercase());
        }
        e
    }

    /// Holds the modifiers of the key bar around the next key.
    pub fn around_sticky(&mut self, down: bool) {
        if !self.kind.is_picture() || self.sticky.is_empty() {
            return;
        }
        let held: Vec<u32> = self.sticky.iter().map(|m| m.sym()).collect();
        self.keys(|_, send| {
            if down {
                held.iter().for_each(|k| send(*k, true));
            } else {
                held.iter().rev().for_each(|k| send(*k, false));
            }
        });
        if !down {
            self.sticky.clear();
        }
    }

    /// A key of the key bar: down and up again.
    pub fn tap_key(&mut self, key: Key) {
        match self.kind {
            Kind::Display | Kind::Remote => {
                let Some(sym) = symbol(&key) else { return };
                self.around_sticky(true);
                self.keys(|_, mut send| press_together(&[sym], &mut send));
                self.around_sticky(false);
            }
            Kind::Terminal => {
                let e = self.with_sticky(&KeyEvent {
                    key,
                    mods: Mods::default(),
                });
                let app = self.term.screen().application_cursor();
                if let Some(bytes) = terminal_bytes(&e, app) {
                    self.type_bytes(bytes);
                }
            }
        }
    }

    // ── Fingers ─────────────────────────────────────────────────

    /// Where the cursor is in the area.
    pub fn cursor_point(&self) -> Option<(f32, f32)> {
        let (x, y) = self.cursor?;
        let p = self.placement();
        Some((p.x + (x + 0.5) * p.scale, p.y + (y + 0.5) * p.scale))
    }

    /// Gives the trackpad mode a cursor, where the pointer was last.
    pub fn show_cursor(&mut self) {
        if self.cursor.is_none() {
            let at = if self.at == (0, 0) {
                (self.screen.0 / 2.0, self.screen.1 / 2.0)
            } else {
                (self.at.0 as f32, self.at.1 as f32)
            };
            self.cursor = Some(at);
        }
    }

    pub fn click(&mut self, button: PointerButton, at: Option<(f32, f32)>) {
        self.press_at(button, true, at);
        self.press_at(button, false, at);
    }

    fn press_at(&mut self, button: PointerButton, down: bool, at: Option<(f32, f32)>) {
        if at.is_none() {
            self.show_cursor();
        }
        if let Some((x, y)) = at.or_else(|| self.cursor_point()) {
            self.button(button, down, x, y);
        }
    }

    /// Carries out what [`Touch`] made of the fingers.
    pub fn finger(&mut self, a: Action) {
        match a {
            Action::Click(f, at) => self.click(
                match f {
                    Finger::Left => PointerButton::Primary,
                    Finger::Middle => PointerButton::Middle,
                    Finger::Right => PointerButton::Secondary,
                },
                at,
            ),
            Action::Press(at) => self.press_at(PointerButton::Primary, true, at),
            Action::Release(at) => self.press_at(PointerButton::Primary, false, at),
            Action::Move(x, y) => self.pointer_move(x, y),
            Action::Nudge(dx, dy) => self.nudge(dx, dy),
            // The content follows the fingers. 40 points make a step.
            Action::Scroll { x, y, dx, dy } => {
                if self.touch.mode != crate::touch::Mode::Trackpad {
                    self.at = self.guest_point(x, y);
                }
                self.wheel(dx * 1.6 / 40.0, dy * 1.6 / 40.0);
            }
            Action::Zoom { factor, x, y } => self.zoom_at(factor, x, y),
            Action::Pan(dx, dy) => self.pan_by(dx, dy),
            Action::Hold => {}
        }
    }

    pub fn pan_by(&mut self, dx: f32, dy: f32) {
        self.pan.0 += dx;
        self.pan.1 += dy;
        self.settle();
    }

    /// Zooms around the middle of the area, for the buttons of the key bar.
    pub fn zoom_step(&mut self, factor: f32) {
        self.zoom_at(factor, self.area.0 / 2.0, self.area.1 / 2.0);
    }

    /// Moves the cursor as a trackpad does: a fast finger goes further.
    fn nudge(&mut self, dx: f32, dy: f32) {
        self.show_cursor();
        let speed = (dx.hypot(dy) / 6.0).clamp(0.8, 2.6);
        let scale = self.placement().scale.max(0.01);
        let to = |v: f32, d: f32, size: f32| (v + d * speed / scale).clamp(0.0, (size - 1.0).max(0.0));
        if let Some((x, y)) = self.cursor {
            self.cursor = Some((to(x, dx, self.screen.0), to(y, dy, self.screen.1)));
        }
        // A zoomed view follows the cursor.
        const EDGE: f32 = 28.0;
        let over = |v: f32, area: f32| {
            if v < EDGE {
                EDGE - v
            } else if v > area - EDGE {
                area - EDGE - v
            } else {
                0.0
            }
        };
        if let Some((x, y)) = self.cursor_point() {
            self.pan_by(over(x, self.area.0), over(y, self.area.1));
        }
        if let Some((x, y)) = self.cursor {
            let at = (x as u16, y as u16);
            if at != self.at {
                self.at = at;
                self.send(vnc::pointer(self.buttons, at.0, at.1));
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

    fn area_size(&self) -> (u16, u16) {
        (
            self.area.0.clamp(320.0, 7680.0) as u16,
            self.area.1.clamp(200.0, 4320.0) as u16,
        )
    }

    pub fn ask_for_size(&mut self) {
        if self.out.is_none() || self.status != Status::Open {
            return;
        }
        let (w, h) = self.area_size();
        self.asked = Some((w, h));
        let bytes = self.feed.rfb().set_size(w, h);
        self.send(bytes);
    }

    fn follows(&self) -> bool {
        (self.follow || self.always_follow) && self.can_resize && !self.actual_size
    }

    /// The area has a new size. If the guest follows it, this gives the number
    /// to hand to [`Console::settled`] after a while.
    pub fn area_changed(&mut self) -> Option<u64> {
        self.changes += 1;
        self.follows().then_some(self.changes)
    }

    /// Asks for the area's size, unless it changed again since `change` or the
    /// guest was asked for this size last.
    pub fn settled(&mut self, change: u64) {
        if change == self.changes && self.follows() && self.asked != Some(self.area_size()) {
            self.ask_for_size();
        }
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
    fn the_last_copy_of_the_guest_replaces_the_one_before() {
        use vnc::Copied;
        let (mut c, _rx) = console();
        let red = rune::ClipboardImage::from_rgba(1, 1, &[255, 0, 0, 255]).unwrap();
        let picture = rune::ClipboardContent::new("").with_image(red.clone());
        let text = rune::ClipboardContent::new("a");
        let mut take = |copied| {
            c.feed.rfb().copied = copied;
            c.take_frame();
            c.guest_copy.clone()
        };
        let png = || Some(Copied::Picture(red.png().to_vec()));
        assert!(take(Some(Copied::Text("a".into()))) == Some(text.clone()));
        assert!(take(png()) == Some(picture.clone()));
        assert!(take(None) == Some(picture), "nothing new keeps it");
        assert!(take(Some(Copied::Text("a".into()))) == Some(text));
        assert!(take(Some(Copied::Nothing)).is_none());
        assert!(take(png()).is_some());
        assert!(take(Some(Copied::Picture(vec![1; 50]))).is_none());
    }

    #[test]
    fn a_guest_gets_the_text_or_else_the_picture() {
        let red = rune::ClipboardImage::from_rgba(1, 1, &[255, 0, 0, 255]).unwrap();
        let png = vnc::picture(red.png());
        let text = |t| rune::ClipboardContent::new(t);
        assert_eq!(for_guest(&text("a")), Some(vnc::clipboard("a")));
        assert_eq!(for_guest(&text("").with_image(red.clone())), Some(png));
        assert_eq!(for_guest(&text("a").with_image(red)), Some(vnc::clipboard("a")));
        assert_eq!(for_guest(&text("")), None);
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

    #[test]
    fn a_tap_clicks_under_the_finger_and_the_trackpad_at_its_cursor() {
        let (mut c, rx) = console();
        c.finger(Action::Click(Finger::Right, Some((500.0, 50.0))));
        assert_eq!(
            sent(&rx),
            [vnc::pointer(4, 100, 50), vnc::pointer(0, 100, 50)].concat()
        );
        c.finger(Action::Click(Finger::Left, None));
        assert_eq!(
            sent(&rx),
            [vnc::pointer(1, 100, 50), vnc::pointer(0, 100, 50)].concat(),
            "the cursor starts where the pointer was"
        );
    }

    #[test]
    fn the_cursor_stays_on_the_screen_and_the_view_follows_it() {
        let (mut c, rx) = console();
        c.area = (800.0, 600.0);
        c.zoom_at(3.0, 0.0, 0.0);
        let before = c.placement();
        for _ in 0..400 {
            c.finger(Action::Nudge(30.0, 30.0));
        }
        let last = (c.screen.0 as u16 - 1, c.screen.1 as u16 - 1);
        assert_eq!(c.cursor, Some((last.0 as f32, last.1 as f32)));
        assert!(c.placement().x < before.x && c.placement().y < before.y);
        assert!(sent(&rx).ends_with(&vnc::pointer(0, last.0, last.1)));
        let (x, y) = c.cursor_point().unwrap();
        assert!(
            (0.0..=800.0).contains(&x) && (0.0..=600.0).contains(&y),
            "it shows"
        );
    }

    #[test]
    fn a_modifier_of_the_key_bar_counts_for_one_key() {
        let (mut c, rx) = console();
        c.toggle_sticky(Sticky::Ctrl);
        c.toggle_sticky(Sticky::Alt);
        c.tap_key(Key::Delete);
        let (ctrl, alt, del) = (crate::input::CTRL, crate::input::ALT, crate::input::DELETE);
        let want: Vec<u8> = [
            (ctrl, true),
            (alt, true),
            (del, true),
            (del, false),
            (alt, false),
            (ctrl, false),
        ]
        .into_iter()
        .flat_map(|(k, d)| vnc::key(k, d))
        .collect();
        assert_eq!(sent(&rx), want);
        c.tap_key(Key::Escape);
        assert_eq!(
            sent(&rx),
            [vnc::key(0xff1b, true), vnc::key(0xff1b, false)].concat()
        );
        c.kind = Kind::Terminal;
        c.toggle_sticky(Sticky::Ctrl);
        let typed = KeyEvent {
            key: Key::Text("c".into()),
            mods: Mods::default(),
        };
        let e = c.with_sticky(&typed);
        assert_eq!(terminal_bytes(&e, false), Some(vec![3]));
        assert!(c.sticky.is_empty());
    }

    /// Gives the area a new size, and returns the number that waits for it.
    fn area(c: &mut Console, w: f32, h: f32) -> Option<u64> {
        c.area = (w, h);
        c.area_changed()
    }

    fn size(c: &Console, w: u16, h: u16) -> Vec<u8> {
        c.feed.rfb().set_size(w, h)
    }

    #[test]
    fn quick_changes_of_the_area_ask_for_the_last_size_once() {
        let (mut c, rx) = console();
        (c.follow, c.can_resize) = (true, true);
        let first = area(&mut c, 900.0, 700.0).unwrap();
        let last = area(&mut c, 1000.0, 700.0).unwrap();
        c.settled(first);
        assert!(sent(&rx).is_empty(), "the area still changes");
        c.settled(last);
        assert_eq!(sent(&rx), size(&c, 1000, 700));
        area(&mut c, 800.0, 700.0).unwrap();
        let back = area(&mut c, 1000.0, 700.0).unwrap();
        c.settled(back);
        assert!(sent(&rx).is_empty(), "the guest was asked for this size last");
    }

    #[test]
    fn nothing_follows_unless_it_is_on_possible_and_not_in_actual_size() {
        for (follow, can_resize, actual_size) in
            [(false, true, false), (true, false, false), (true, true, true)]
        {
            let (mut c, rx) = console();
            (c.follow, c.can_resize, c.actual_size) = (follow, can_resize, actual_size);
            assert_eq!(area(&mut c, 900.0, 700.0), None);
            c.settled(1);
            assert!(sent(&rx).is_empty(), "{follow} {can_resize} {actual_size}");
        }
    }

    #[test]
    fn a_change_that_waits_is_dropped_when_following_stops() {
        let (mut c, rx) = console();
        (c.follow, c.can_resize) = (true, true);
        let change = area(&mut c, 900.0, 700.0).unwrap();
        c.follow = false;
        c.settled(change);
        assert!(sent(&rx).is_empty());
    }
}

//! Which machines on this computer have a [`Link`], and what the app does with
//! it. Without one, a console uses VNC through the engine.

#[cfg(test)]
use super::picture::Surface;
use super::{Change, Link, SECOND_WINDOW, Seen, Shape, input::motion};
use crate::api::ApiError;
use crate::console::{Console, Kind, Status};
use crate::model::Vm;
use crate::state::{Answer, Corral, HERE, local, take_frame};
use rune::{Cursor, CursorImage, NativeSurface, Pixels, PointerButton, PointerMode, Tx};
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};

const NO_LINK: &str = "This machine has 3D graphics, so only QEMU's own display can show it, \
    and that display did not work. Use SSH or the serial terminal.";

#[derive(Default)]
enum State {
    /// Nothing is under way. The next list of machines starts it.
    #[default]
    Idle,
    Opening,
    Open(Link),
    /// This QEMU has only VNC, or its display did not work.
    Refused,
}

#[derive(Default)]
pub struct Direct {
    id: u64,
    state: State,
    /// How often it did not work. A machine that starts is not ready at once.
    failed: u8,
    /// The socket of the QEMU that this was about.
    qmp: Option<(PathBuf, Option<Born>)>,
    /// The guest's mouse reports movement only.
    relative: bool,
    /// The machine has a second monitor.
    second: bool,
}

/// A link, and the socket that it came from.
type Found = (Link, (PathBuf, Option<Born>));

/// Tells the socket of one QEMU from that of the next.
type Born = (u64, i64, i64);

fn born(socket: &Path) -> Option<Born> {
    let m = std::fs::metadata(socket).ok()?;
    Some((m.ino(), m.ctime(), m.ctime_nsec()))
}

/// The guest's pointer, for the console on screen.
#[derive(Default)]
pub struct Pointer {
    /// The console that has a link.
    console: Option<u64>,
    /// The guest's screen on the GPU, in place of the picture.
    gpu: Option<NativeSurface>,
    shape: Option<Shape>,
    pixels: Pixels,
    at: (i32, i32),
    hidden: bool,
    grab: Option<Grab>,
}

impl Pointer {
    /// That of a console that has a link.
    pub(super) fn of(console: u64) -> Self {
        Self {
            console: Some(console),
            ..Self::default()
        }
    }

    /// Lets go of the buttons of a grabbed mouse.
    pub(super) fn release_buttons(&mut self, c: &mut Console) {
        if let Some(g) = &mut self.grab
            && std::mem::take(&mut g.buttons) != 0
        {
            c.send(motion(0, 0, 0));
        }
    }

    /// The guest has the mouse, with these buttons down.
    #[cfg(test)]
    pub(super) fn hold(&mut self, buttons: u8) {
        self.grab = Some(Grab {
            buttons,
            ..Grab::default()
        });
    }
}

/// The guest has the mouse of this computer.
#[derive(Default)]
struct Grab {
    buttons: u8,
    /// Less than a whole step.
    rest: [f32; 2],
}

/// A part of the picture: where, how large, and its pixels.
type Part = ((i32, i32), (u32, u32), Pixels);

/// How the pointer looks over the guest's screen.
pub struct Look {
    pub cursor: Cursor,
    /// The guest's pointer.
    pub drawn: Option<Part>,
}

impl Corral {
    /// Gives each machine that runs here a link, and forgets the others.
    pub fn keep_links(&mut self) {
        let running: Vec<String> = self.running_here().into_iter().map(|v| v.name).collect();
        self.links.retain(|name, _| running.contains(name));
        let second = self.second.as_ref().map(|s| &s.console.vm.name);
        if second.is_some_and(|name| !running.contains(name)) {
            self.close_second_monitor();
        }
        for name in running {
            let d = self.links.entry(name.clone()).or_default();
            // Another QEMU runs now.
            if let (State::Refused, Some((path, Some(old)))) = (&d.state, &d.qmp)
                && born(path).is_some_and(|new| new != *old)
            {
                *d = Direct::default();
            }
            if !matches!(d.state, State::Idle) {
                continue;
            }
            self.ids += 1;
            let id = self.ids;
            let (asked, answered) = (name.clone(), name.clone());
            let started = self.job(
                HERE,
                move |c| {
                    let answer: serde_json::Value = c.get(&local(&asked, "/display"))?;
                    let socket = PathBuf::from(answer["socket"].as_str().unwrap_or_default());
                    let born = born(&socket);
                    let link = Link::open(&socket).map_err(|message| ApiError { message, status: 0 })?;
                    Ok((link, (socket, born)))
                },
                move |app, answer| app.linked(&answered, id, answer),
            );
            if let Some(d) = self.links.get_mut(&name).filter(|_| started) {
                (d.id, d.state) = (id, State::Opening);
            }
        }
    }

    fn linked(&mut self, name: &str, id: u64, answer: Answer<Found>) {
        let Some(d) = self.links.get_mut(name).filter(|d| d.id == id) else {
            return;
        };
        match answer {
            Ok((link, qmp)) => {
                d.qmp = Some(qmp);
                if let Some(handle) = self.handle.clone() {
                    let name = name.to_string();
                    link.watch(move |change| {
                        let name = name.clone();
                        handle.update(move |s, _| s.app.link_changed(&name, id, change));
                    });
                }
                d.second = link.has_second();
                d.state = State::Open(link);
            }
            Err(e) => {
                d.failed += 1;
                let again = e.status != 404 && d.failed < 3;
                d.state = if again { State::Idle } else { State::Refused };
                if again {
                    return;
                }
                eprintln!(
                    "{name}: VNC, because QEMU's own display is not there: {}",
                    e.message
                );
            }
        }
        // A console that waited for this.
        if self.waits_for_link(name) {
            self.connect();
        }
    }

    fn waits_for_link(&self, name: &str) -> bool {
        self.is_here()
            && self.console.as_ref().is_some_and(|c| {
                c.vm.name == name
                    && c.kind == Kind::Display
                    && c.out.is_none()
                    && c.status == Status::Connecting
            })
    }

    /// The link to a machine here, if it is open.
    pub(super) fn link(&self, name: &str) -> Option<&Link> {
        match self.links.get(name).map(|d| &d.state) {
            Some(State::Open(link)) => Some(link),
            _ => None,
        }
    }

    pub(super) fn has_second(&self, name: &str) -> bool {
        self.links.get(name).is_some_and(|d| d.second)
    }

    /// Gives the console on screen a link, without a QEMU.
    #[cfg(test)]
    pub(super) fn link_console(&mut self, name: &str, id: u64, second: bool) {
        self.pointer = Pointer::of(id);
        let d = Direct {
            second,
            ..Direct::default()
        };
        self.links.insert(name.to_string(), d);
    }

    pub(super) fn link_changed(&mut self, name: &str, id: u64, change: Change) {
        let Some(d) = self.links.get_mut(name).filter(|d| d.id == id) else {
            return;
        };
        match change {
            Change::Absolute(on) => d.relative = !on,
            Change::Lost => {
                // Not again by itself: two programs would take it from each other.
                (d.state, d.second) = (State::Refused, false);
                if self.second.as_ref().is_some_and(|s| s.console.vm.name == name) {
                    self.close_second_monitor();
                }
                if let Some(c) = self.linked_console().filter(|c| c.vm.name == name) {
                    c.status = Status::Closed("QEMU ended the connection.".into());
                    (c.out, c.focused) = (None, false);
                }
            }
        }
    }

    /// Tries again because a person asked for it.
    pub fn retry_link(&mut self) {
        if let Some(d) = self.vm().map(|v| v.name.clone()).filter(|_| self.is_here())
            && let Some(d) = self
                .links
                .get_mut(&d)
                .filter(|d| matches!(d.state, State::Refused))
        {
            *d = Direct::default();
            self.keep_links();
        }
    }

    /// The console can be opened here. A machine with no VNC has a Display
    /// console too: over its link, on the computer that it runs on.
    pub fn offers(&self, kind: Kind, vm: &Vm) -> bool {
        kind.offered(vm) || kind == Kind::Display && vm.direct_display && vm.peer.is_empty() && self.is_here()
    }

    /// Shows the console on screen over its link. False means VNC.
    pub fn show_link(&mut self) -> bool {
        self.pointer = Pointer::default();
        let here = self.is_here();
        let Some(c) = &mut self.console else {
            return false;
        };
        if !here || c.kind != Kind::Display {
            return false;
        }
        let link = match self.links.get(&c.vm.name).map(|d| &d.state) {
            Some(State::Open(link)) => link,
            Some(State::Idle | State::Opening) => return true,
            // There is no VNC to fall back on.
            Some(State::Refused) | None if c.vm.direct_display => {
                c.status = Status::Closed(NO_LINK.into());
                return true;
            }
            Some(State::Refused) | None => return false,
        };
        let Some(handle) = self.handle.clone() else {
            return false;
        };
        let id = c.id;
        self.pointer.console = Some(id);
        // The guest's screen follows the window, as if it were a program here.
        (c.resize_at_start, c.always_follow) = (true, true);
        c.out = Some(link.show(0, c.feed.clone(), move |seen| {
            handle.update(move |s, _| s.app.seen(id, seen));
        }));
        true
    }

    fn linked_console(&mut self) -> Option<&mut Console> {
        let id = self.pointer.console?;
        self.console.as_mut().filter(|c| c.id == id)
    }

    /// The console has a link.
    pub fn is_linked(&self, c: &Console) -> bool {
        self.pointer_of(c).is_some()
    }

    fn pointer_of(&self, c: &Console) -> Option<&Pointer> {
        let second = self.second.as_ref().map(|s| &s.pointer);
        [Some(&self.pointer), second]
            .into_iter()
            .flatten()
            .find(|p| p.console == Some(c.id))
    }

    /// The pointer and the console of the window that a handler runs in.
    fn in_window(&mut self, tx: &Tx) -> (Option<&mut Pointer>, Option<&mut Console>) {
        if tx.window_key() == Some(SECOND_WINDOW) {
            return match &mut self.second {
                Some(s) => (Some(&mut s.pointer), Some(&mut s.console)),
                None => (None, None),
            };
        }
        (Some(&mut self.pointer), self.console.as_mut())
    }

    /// What QEMU told about the screen on screen.
    pub fn seen(&mut self, id: u64, seen: Seen) {
        let first = self.linked_console().is_some_and(|c| c.id == id);
        let second = self.second.as_mut().filter(|s| s.console.id == id);
        let pointer = match second {
            Some(s) => &mut s.pointer,
            None if first => &mut self.pointer,
            None => return,
        };
        match seen {
            Seen::Picture => self.on_console(id, take_frame),
            Seen::Gpu(surface) => {
                pointer.gpu = surface.map(|s| s.0);
                self.on_console(id, take_frame);
            }
            Seen::Shape(s) => {
                pointer.pixels.set(s.size.0, s.size.1, s.rgba.clone());
                pointer.shape = Some(s);
                pointer.hidden = false;
            }
            Seen::Place { x, y, on } => {
                pointer.at = (x, y);
                pointer.hidden = !on;
            }
            // The window goes, and the first one says why.
            Seen::Failed(why) if !first => {
                self.close_second_monitor();
                self.say(why);
            }
            Seen::Failed(why) => {
                self.pointer.gpu = None;
                self.close_second_monitor();
                self.on_console(id, |c| {
                    // The first reason is the real one.
                    if !matches!(c.status, Status::Closed(_)) {
                        c.status = Status::Closed(why);
                    }
                    (c.out, c.focused) = (None, false);
                });
            }
        }
    }

    /// What to draw in place of the console's picture.
    pub fn gpu_screen(&self, c: &Console) -> Option<&NativeSurface> {
        self.pointer_of(c)?.gpu.as_ref()
    }

    // ── The pointer ─────────────────────────────────────────────

    /// The guest takes movement only, so a pointer that is free is no use to it.
    pub fn is_relative(&self, c: &Console) -> bool {
        self.is_linked(c) && self.links.get(&c.vm.name).is_some_and(|d| d.relative)
    }

    pub fn look(&self, c: &Console) -> Look {
        let look = |cursor| Look { cursor, drawn: None };
        let Some(p) = self.pointer_of(c) else {
            return look(Cursor::Crosshair);
        };
        if self.is_relative(c) {
            let shape = p.shape.as_ref().filter(|_| !p.hidden);
            return Look {
                cursor: if p.grab.is_some() {
                    Cursor::Hidden
                } else {
                    Cursor::Default
                },
                drawn: shape.map(|s| (p.at, s.size, p.pixels.clone())),
            };
        }
        // Before the guest has a pointer, a cross shows where a click goes.
        let Some(s) = &p.shape else {
            return look(Cursor::Crosshair);
        };
        if p.hidden {
            return look(Cursor::Hidden);
        }
        // A pixel of the pointer is as large as a pixel of the screen.
        let scale = 1.0 / c.placement().scale.max(0.01);
        let image = CursorImage::rgba(s.size.0, s.size.1, &s.rgba, [s.hot.0, s.hot.1], scale);
        look(image.map_or(Cursor::Crosshair, Cursor::Image))
    }

    /// Gives the mouse to the guest, until a person takes it back.
    pub fn grab(&mut self, tx: &mut Tx) {
        let (Some(p), c) = self.in_window(tx) else {
            return;
        };
        if p.grab.is_some() {
            return;
        }
        p.grab = Some(Grab::default());
        let name = c.map(|c| c.vm.name.clone());
        tx.set_pointer_mode(PointerMode::locked());
        if let Some(name) = name {
            let keys = crate::input::Release::default().label();
            self.say(format!("{name} has the mouse. Press {keys} to take it back"));
        }
    }

    pub fn let_go(&mut self, tx: &mut Tx) {
        let (p, c) = self.in_window(tx);
        let Some((p, g)) = p.and_then(|p| p.grab.take().map(|g| (p, g))) else {
            return;
        };
        tx.set_pointer_mode(PointerMode::FREE);
        if let Some(c) = c.filter(|c| p.console == Some(c.id) && g.buttons != 0) {
            c.send(motion(0, 0, 0));
        }
    }

    /// Sends what the mouse did since the last picture.
    pub fn poll_pointer(&mut self, tx: &mut Tx) {
        let second = tx.window_key() == Some(SECOND_WINDOW);
        let (p, c) = self.in_window(tx);
        if p.is_none_or(|p| p.grab.is_none()) {
            return;
        }
        let open = c.as_ref().is_some_and(|c| c.status == Status::Open);
        let name = c.map(|c| c.vm.name.clone());
        let relative = name.and_then(|n| self.links.get(&n)).is_some_and(|d| d.relative);
        if !open || !relative {
            return self.let_go(tx);
        }
        let ([dx, dy], clicks) = (tx.take_raw_pointer_motion(), tx.take_raw_pointer_buttons());
        let (p, c) = match &mut self.second {
            Some(s) if second => (&mut s.pointer, &s.console),
            _ => match &self.console {
                Some(c) => (&mut self.pointer, c),
                None => return,
            },
        };
        let Some(g) = &mut p.grab else {
            return;
        };
        let mut whole = |i: usize, v: f32| {
            g.rest[i] += v;
            let n = g.rest[i].trunc().clamp(-32768.0, 32767.0);
            g.rest[i] -= n;
            n as i16
        };
        let by = (whole(0, dx), whole(1, dy));
        if by != (0, 0) {
            c.send(motion(g.buttons, by.0, by.1));
        }
        for click in clicks {
            let bit = match click.button {
                PointerButton::Primary => 1,
                PointerButton::Middle => 2,
                PointerButton::Secondary => 4,
                _ => continue,
            };
            g.buttons = if click.pressed {
                g.buttons | bit
            } else {
                g.buttons & !bit
            };
            c.send(motion(g.buttons, 0, 0));
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::Config;
    use crate::scenes::fill;

    /// A console that has a link, without a QEMU.
    fn linked(relative: bool) -> (Corral, std::sync::mpsc::Receiver<Vec<u8>>) {
        let mut a = Corral::new(None, Config::default());
        fill(&mut a);
        let name = a.running_here()[0].name.clone();
        let key = a.running_here()[0].key();
        a.select(Some((HERE.into(), key)));
        let (out, rx) = crate::wire::Outgoing::test();
        let c = a.console.as_mut().unwrap();
        (c.out, c.status, c.kind) = (Some(out), Status::Open, Kind::Display);
        (c.screen, c.area) = ((100.0, 100.0), (200.0, 200.0));
        a.pointer.console = Some(c.id);
        a.links.insert(
            name,
            Direct {
                relative,
                ..Direct::default()
            },
        );
        (a, rx)
    }

    fn shape() -> Shape {
        Shape {
            size: (2, 1),
            hot: (1, 0),
            rgba: vec![255; 8],
        }
    }

    #[test]
    fn the_pointer_looks_like_the_guests() {
        let (mut a, _rx) = linked(false);
        let id = a.console.as_ref().unwrap().id;
        let look = |a: &Corral| a.look(a.console.as_ref().unwrap());
        assert!(look(&a).cursor == Cursor::Crosshair, "the guest has none yet");
        a.seen(id, Seen::Shape(shape()));
        let image = CursorImage::rgba(2, 1, &[255; 8], [1, 0], 0.5).unwrap();
        assert!(
            look(&a).cursor == Cursor::Image(image),
            "twice as large, as the screen"
        );
        let place = |on| Seen::Place { x: 9, y: 9, on };
        a.seen(id, place(false));
        assert!(look(&a).cursor == Cursor::Hidden);
        a.seen(id + 1, place(true));
        assert!(look(&a).cursor == Cursor::Hidden, "that is another console");
        assert!(look(&a).drawn.is_none());
    }

    #[test]
    fn a_guest_that_takes_movement_only_gets_the_mouse() {
        let (mut a, rx) = linked(true);
        let id = a.console.as_ref().unwrap().id;
        a.seen(id, Seen::Shape(shape()));
        a.seen(id, Seen::Place { x: 9, y: 9, on: true });
        let look = a.look(a.console.as_ref().unwrap());
        assert!(look.cursor == Cursor::Default);
        assert_eq!(look.drawn.map(|d| (d.0, d.1)), Some(((9, 9), (2, 1))));
        let mut tx = Tx::default();
        a.grab(&mut tx);
        a.pointer.grab.as_mut().unwrap().buttons = 1;
        // The guest's driver came up and takes positions now.
        a.links.values_mut().for_each(|d| d.relative = false);
        a.poll_pointer(&mut tx);
        assert!(a.pointer.grab.is_none());
        assert_eq!(
            rx.try_iter().last(),
            Some(motion(0, 0, 0)),
            "no button stays down"
        );
    }

    #[test]
    fn a_link_that_is_lost_ends_its_console_and_waits_for_a_person() {
        let (mut a, _rx) = linked(false);
        let name = a.console.as_ref().unwrap().vm.name.clone();
        a.link_changed(&name, 7, Change::Lost);
        assert!(
            a.console.as_ref().unwrap().status == Status::Open,
            "an older link of the same machine"
        );
        a.link_changed(&name, 0, Change::Lost);
        assert!(matches!(a.console.as_ref().unwrap().status, Status::Closed(_)));
        a.keep_links();
        assert!(matches!(a.links[&name].state, State::Refused));
        a.retry_link();
        assert!(matches!(a.links[&name].state, State::Idle));
    }

    /// The machine here has 3D graphics, so no VNC.
    fn three_d(state: State) -> Corral {
        let mut a = Corral::new(None, Config::default());
        fill(&mut a);
        let vm = &mut a.server_mut(HERE).unwrap().vms[0];
        (vm.direct_display, vm.capabilities.vnc) = (true, false);
        let (name, key) = (vm.name.clone(), vm.key());
        let d = Direct {
            state,
            ..Direct::default()
        };
        a.links.insert(name, d);
        a.tab = crate::state::Tab::Console;
        a.select(Some((HERE.into(), key)));
        a.keep_console();
        a
    }

    #[test]
    fn a_3d_machine_here_has_a_display_console() {
        let a = three_d(State::Opening);
        let c = a.console.as_ref().expect("a console");
        assert_eq!(c.kind, Kind::Display);
        assert!(c.status == Status::Connecting, "it waits for the link");
    }

    #[test]
    fn a_3d_machine_without_a_link_says_so_and_does_not_wait() {
        let a = three_d(State::Refused);
        let c = a.console.as_ref().expect("a console");
        let Status::Closed(why) = &c.status else {
            panic!("it waits: {:?}", c.status);
        };
        assert!(why.contains("SSH"), "{why}");
        assert!(c.out.is_none(), "there is no VNC to fall back on");
    }

    #[test]
    fn a_screen_on_the_gpu_is_drawn_until_it_is_gone() {
        let (mut a, _rx) = linked(false);
        let id = a.console.as_ref().unwrap().id;
        let drawn = |a: &Corral| a.gpu_screen(a.console.as_ref().unwrap()).map(NativeSurface::id);
        let surface = NativeSurface::new();
        a.seen(id + 1, Seen::Gpu(Some(Surface(surface.clone()))));
        assert!(drawn(&a).is_none(), "that is another console");
        a.seen(id, Seen::Gpu(Some(Surface(surface.clone()))));
        assert_eq!(drawn(&a), Some(surface.id()));
        a.seen(id, Seen::Gpu(None));
        assert!(drawn(&a).is_none());
        a.seen(id, Seen::Gpu(Some(Surface(surface.clone()))));
        a.seen(id, Seen::Failed("no".into()));
        assert!(drawn(&a).is_none());
        a.seen(id, Seen::Gpu(Some(Surface(surface))));
        a.show_link();
        assert!(drawn(&a).is_none(), "a new connection starts without it");
    }

    #[test]
    fn the_first_reason_stays() {
        let (mut a, _rx) = linked(false);
        let id = a.console.as_ref().unwrap().id;
        a.seen(id, Seen::Failed("first".into()));
        a.seen(id, Seen::Failed("second".into()));
        let status = &a.console.as_ref().unwrap().status;
        assert!(*status == Status::Closed("first".into()), "{status:?}");
    }

    #[test]
    fn vnc_waits_for_an_answer_but_not_for_ever() {
        let (mut a, _rx) = linked(false);
        let name = a.console.as_ref().unwrap().vm.name.clone();
        let fail = |a: &mut Corral, status| {
            let e = ApiError {
                message: String::new(),
                status,
            };
            a.linked(&name, 0, Err(e));
        };
        fail(&mut a, 0);
        assert!(
            matches!(a.links[&name].state, State::Idle),
            "it can still be starting"
        );
        fail(&mut a, 404);
        assert!(matches!(a.links[&name].state, State::Refused));
        a.links.insert(name.clone(), Direct::default());
        (0..3).for_each(|_| fail(&mut a, 0));
        assert!(matches!(a.links[&name].state, State::Refused));
    }
}

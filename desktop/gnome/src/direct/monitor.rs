//! The second monitor of a machine, in a window of its own (#921).
//!
//! For a machine here it is a prototype: it must be made with
//! `CORRAL_QEMU_MONITORS=2`. For a KubeVirt VM of a server, somebody turned it
//! on with `corral display on --second-monitor`, and it is a second session
//! with Corral's display.

use super::Pointer;
#[cfg(test)]
use super::Seen;
use crate::console::{Console, Kind, Status};
use crate::display;
use crate::model::Vm;
use crate::rdp;
use crate::state::{Corral, connect_rdp};
use adw::{App, Preferences, Shell, Style};
use rune::{Cx, El, Key, KeyEvent, Modifier, Mods, PhysicalInput, SharedWindowSpec, Tx, WindowHandle, el};

/// The key of the window, as the toolkit names it.
pub const SECOND_WINDOW: &str = "second-monitor";

pub struct Second {
    pub console: Console,
    pub(super) pointer: Pointer,
    /// The modifiers as the computer last told them.
    mods: Mods,
    window: Option<WindowHandle>,
}

impl Second {
    fn new(id: u64, vm: Vm) -> Self {
        let mut console = Console::new(id, vm, Kind::Display);
        console.window = SECOND_WINDOW.into();
        // The window's size turns the monitor on in the guest.
        (console.resize_at_start, console.always_follow) = (true, true);
        Self {
            console,
            pointer: Pointer::of(id),
            mods: Mods::default(),
            window: None,
        }
    }
}

impl Corral {
    /// The console on screen is QEMU's own display or Corral's, and the machine
    /// has a second monitor.
    pub fn offers_second_monitor(&self) -> bool {
        self.console.as_ref().is_some_and(|c| {
            let has = if self.is_here() {
                self.is_linked(c) && self.has_second(&c.vm.name)
            } else {
                c.kind.integrated(&c.vm) && c.vm.display_monitor
            };
            has && c.vm.peer.is_empty() && c.status == Status::Open
        })
    }

    pub fn open_second_monitor(&mut self, tx: &mut Tx) {
        if self.second.is_some() {
            return tx.focus_window(SECOND_WINDOW);
        }
        if !self.offers_second_monitor() {
            return;
        }
        let Some(vm) = self.console.as_ref().map(|c| c.vm.clone()) else {
            return;
        };
        self.ids += 1;
        let id = self.ids;
        let (title, vm_name) = (format!("{} – Second Monitor", vm.name), vm.name.clone());
        let mut second = Second::new(id, vm);
        if self.is_here() {
            let Some((link, handle)) = self.link(&vm_name).cloned().zip(self.handle.clone()) else {
                return;
            };
            second.console.out = Some(link.show(1, second.console.feed.clone(), move |seen| {
                handle.update(move |s, _| s.app.seen(id, seen));
            }));
        } else {
            // Sound comes with the first session.
            second.console.login = Some(rdp::Login::default());
            second.console.status = Status::Connecting;
            let target = self.rdp_target(&second.console);
            if let Some((target, handle)) = target.zip(self.handle.clone()) {
                connect_rdp(&mut second.console, target, handle);
            }
        }
        let mut spec =
            SharedWindowSpec::new(SECOND_WINDOW, title, (1024.0, 768.0), view).min_size((360.0, 294.0));
        spec.on_key_capture = Some(display::capture);
        spec.on_key_up_capture = Some(display::capture_up);
        spec.poll = Some(|s: &mut Shell<Corral>, _, tx| {
            s.app.poll_pointer(tx);
            false
        });
        spec.on_close = Some(|s: &mut Shell<Corral>, _| s.app.close_second_monitor());
        second.window = Some(tx.open_shared_window(spec));
        self.second = Some(second);
    }

    /// Closes the window, if it is there. The end of its connection turns the
    /// monitor off and takes the listener away.
    pub fn close_second_monitor(&mut self) {
        if let Some(mut second) = self.second.take() {
            second.console.release();
            if let Some(window) = second.window {
                window.close();
            }
        }
    }

    /// The physical keyboard of the second window. The toolkit gives only the
    /// first window a modifier pressed on its own as a key, and releases it
    /// there when its key-up does not come.
    pub fn second_input(&mut self, input: &PhysicalInput, tx: &mut Tx) -> Vec<KeyEvent> {
        let Some(second) = &mut self.second else {
            return Vec::new();
        };
        match *input {
            PhysicalInput::FocusLost => {
                second.mods = Mods::default();
                second.console.release();
                second.pointer.release_buttons(&mut second.console);
                Vec::new()
            }
            PhysicalInput::Modifiers(now) => ended(std::mem::replace(&mut second.mods, now), now),
            _ => display::modifier_event(input)
                .filter(|_| tx.key_fallback().is_none())
                .into_iter()
                .collect(),
        }
    }

    /// The console of the first window, or of the second monitor's.
    pub fn console_in(&mut self, second: bool) -> Option<&mut Console> {
        if second {
            self.second.as_mut().map(|s| &mut s.console)
        } else {
            self.console.as_mut()
        }
    }
}

/// The releases of the modifiers that were on and are off now. One that was
/// never on says nothing: AltGr is down without Alt.
fn ended(was: Mods, now: Mods) -> Vec<KeyEvent> {
    use Modifier::*;
    [
        (was.shift && !now.shift, [ShiftLeft, ShiftRight]),
        (was.ctrl && !now.ctrl, [ControlLeft, ControlRight]),
        (was.alt && !now.alt, [AltLeft, AltRight]),
        (was.logo && !now.logo, [SuperLeft, SuperRight]),
    ]
    .into_iter()
    .filter(|(off, _)| *off)
    .flat_map(|(_, both)| both)
    .map(|modifier| KeyEvent {
        key: Key::Modifier {
            modifier,
            pressed: false,
        },
        mods: now,
    })
    .collect()
}

fn view(s: &Shell<Corral>, cx: &mut Cx<Shell<Corral>>) -> El {
    let style = Style::new(s.app.preferences(Preferences::system(cx)));
    cx.focus_ring(2.0, -2.0, style.focus());
    match &s.app.second {
        Some(second) => display::surface(&s.app, &second.console, &style),
        None => el(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::Config;
    use crate::direct::{Change, input::motion};
    use crate::scenes::fill;
    use crate::state::HERE;
    use crate::vnc;
    use crate::wire::Outgoing;
    use rune::{Env, PhysicalKeyCode, Runtime};
    use std::sync::mpsc::Receiver;

    /// An open console over a link, without a QEMU.
    fn linked(two: bool) -> Corral {
        let mut a = Corral::new(None, Config::default());
        fill(&mut a);
        let name = a.running_here()[0].name.clone();
        let key = a.running_here()[0].key();
        a.select(Some((HERE.into(), key)));
        let c = a.console.as_mut().unwrap();
        (c.status, c.kind) = (Status::Open, Kind::Display);
        let id = c.id;
        a.link_console(&name, id, two);
        a
    }

    fn with_second() -> (Corral, Receiver<Vec<u8>>) {
        let mut a = linked(true);
        let vm = a.console.as_ref().unwrap().vm.clone();
        let mut second = Second::new(99, vm);
        let (out, rx) = Outgoing::test();
        second.console.out = Some(out);
        a.second = Some(second);
        (a, rx)
    }

    /// Nothing holds the connection to the second monitor any more.
    fn released(rx: &Receiver<Vec<u8>>) -> bool {
        use std::sync::mpsc::TryRecvError::Disconnected;
        std::iter::from_fn(|| Some(rx.try_recv()))
            .find_map(|r| r.err())
            .is_some_and(|e| e == Disconnected)
    }

    #[test]
    fn a_second_monitor_is_offered_only_when_there_is_one() {
        assert!(linked(true).offers_second_monitor());
        assert!(!linked(false).offers_second_monitor());
        let mut a = linked(true);
        a.console.as_mut().unwrap().vm.peer = "other".into();
        assert!(!a.offers_second_monitor(), "a remote machine");
        let mut a = linked(true);
        a.console.as_mut().unwrap().id += 1;
        assert!(!a.offers_second_monitor(), "that console uses VNC");
    }

    /// An open console of the display of a server's VM.
    fn served(monitor: bool) -> Corral {
        let mut a = Corral::new(None, Config::default());
        fill(&mut a);
        let lab = &mut a.servers[1];
        (lab.vms[0].integrated_display, lab.vms[0].display_monitor) = (true, monitor);
        let at = (lab.id.clone(), lab.vms[0].key());
        a.select(Some(at));
        a.console.as_mut().unwrap().status = Status::Open;
        a
    }

    #[test]
    fn a_server_vm_offers_the_second_monitor_that_it_has() {
        assert!(served(true).offers_second_monitor());
        assert!(!served(false).offers_second_monitor());
        let mut a = served(true);
        a.console.as_mut().unwrap().vm.peer = "other".into();
        assert!(!a.offers_second_monitor(), "another Corral relays it");
        let mut a = served(true);
        a.console.as_mut().unwrap().status = Status::Connecting;
        assert!(!a.offers_second_monitor(), "no session yet");
        let mut a = served(true);
        a.console.as_mut().unwrap().kind = Kind::Remote;
        assert!(!a.offers_second_monitor(), "the guest's own server");
    }

    #[test]
    fn closing_releases_the_second_monitor() {
        let (mut a, rx) = with_second();
        assert!(!released(&rx));
        a.close_second_monitor();
        assert!(a.second.is_none() && released(&rx));
        assert!(a.console.is_some(), "the first stays");
    }

    #[test]
    fn the_second_monitor_ends_with_the_first_console() {
        let (mut a, rx) = with_second();
        a.close_console();
        assert!(a.second.is_none() && released(&rx));
        let (mut a, rx) = with_second();
        let name = a.console.as_ref().unwrap().vm.name.clone();
        a.link_changed(&name, 0, Change::Lost);
        assert!(a.second.is_none() && released(&rx));
        let (mut a, rx) = with_second();
        let id = a.console.as_ref().unwrap().id;
        a.seen(id, Seen::Failed("no".into()));
        assert!(a.second.is_none() && released(&rx));
        let (mut a, rx) = with_second();
        a.server_mut(HERE).unwrap().vms[0].running = false;
        a.keep_links();
        assert!(a.second.is_none() && released(&rx), "the machine stopped");
    }

    /// The second window without a desktop, with its console focused.
    fn window(mut a: Corral) -> Runtime<Shell<Corral>> {
        // QEMU sent a picture, so the console takes what a person does.
        a.second.as_mut().unwrap().console.status = Status::Open;
        let mut rt = Runtime::new(Shell::new(a), view, (1024.0, 768.0), Env::new(false, 1.0));
        rt.set_window_key(Some(SECOND_WINDOW));
        rt.window_focus(true);
        rt.frame(0.0);
        rt.update(|_, tx| tx.focus(display::KEY, false));
        rt.frame(0.0);
        rt
    }

    fn key(key: PhysicalKeyCode, pressed: bool) -> PhysicalInput {
        PhysicalInput::Key {
            key,
            mods: Mods::default(),
            pressed,
            repeat: false,
            text: None,
            consumed_mods: Mods::default(),
        }
    }

    fn sent(rt: &mut Runtime<Shell<Corral>>, rx: &Receiver<Vec<u8>>, input: PhysicalInput) -> Vec<Vec<u8>> {
        rt.physical_input(input);
        rt.frame(0.0);
        rx.try_iter().collect()
    }

    const CTRL: u32 = 0xffe3;

    #[test]
    fn the_second_window_leaves_no_modifier_down_when_it_is_left() {
        let (a, rx) = with_second();
        let mut rt = window(a);
        let down = sent(&mut rt, &rx, key(PhysicalKeyCode::ControlLeft, true));
        assert_eq!(down, [vnc::key(CTRL, true)]);
        rt.window_focus(false);
        rt.frame(0.0);
        assert_eq!(rx.try_iter().collect::<Vec<_>>(), [vnc::key(CTRL, false)]);
    }

    #[test]
    fn a_modifier_that_ends_without_its_key_up_is_released() {
        let (a, rx) = with_second();
        let mut rt = window(a);
        let ctrl = Mods {
            ctrl: true,
            ..Mods::default()
        };
        sent(&mut rt, &rx, key(PhysicalKeyCode::ControlLeft, true));
        assert!(sent(&mut rt, &rx, PhysicalInput::Modifiers(ctrl)).is_empty());
        let up = sent(&mut rt, &rx, PhysicalInput::Modifiers(Mods::default()));
        assert_eq!(up, [vnc::key(CTRL, false)]);
    }

    #[test]
    fn a_button_of_a_grabbed_mouse_does_not_stay_down_when_the_window_is_left() {
        let (mut a, rx) = with_second();
        a.second.as_mut().unwrap().pointer.hold(1);
        let mut rt = window(a);
        rt.window_focus(false);
        rt.frame(0.0);
        assert_eq!(rx.try_iter().collect::<Vec<_>>(), [motion(0, 0, 0)]);
    }

    #[test]
    fn the_second_window_does_not_show_the_bar_of_the_first() {
        let (mut a, _rx) = with_second();
        a.full_screen = true;
        let mut rt = window(a);
        rt.pointer_move(500.0, 1.0);
        rt.frame(0.0);
        assert!(rt.state.app.edge.is_none());
    }

    #[test]
    fn what_qemu_tells_reaches_its_own_screen() {
        let (mut a, rx) = with_second();
        a.seen(99, Seen::Picture);
        assert!(a.is_linked(&a.second.as_ref().unwrap().console));
        a.seen(99, Seen::Failed("no".into()));
        assert!(a.second.is_none() && released(&rx));
        assert!(a.console.as_ref().unwrap().status == Status::Open);
    }
}

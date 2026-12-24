//! What a person does, on its way to QEMU.
//!
//! The console writes RFB messages here as everywhere else. QEMU wants the
//! numbers of keys, as Remote Desktop does, so that code is used again.

use super::Seen;
use crate::console::Feed;
use crate::layouts::Layout;
use crate::rdp::Keys;
use crate::vnc::{self, Act};
use futures_channel::mpsc::{UnboundedReceiver, unbounded};
use futures_util::StreamExt;
use ironrdp::pdu::input::fast_path::{FastPathInputEvent, KeyboardFlags};
use qemu_display::{Console, MouseButton};
use std::sync::mpsc::{Receiver, RecvTimeoutError};
use std::time::{Duration, Instant};

/// How long the window must keep its size before the guest gets it.
const SETTLE: Duration = Duration::from_millis(250);

/// RFB has no message with this number.
const MOTION: u8 = 250;

/// The pointer moved by so much, with these buttons held.
pub fn motion(buttons: u8, dx: i16, dy: i16) -> Vec<u8> {
    let [a, b] = dx.to_be_bytes();
    let [c, d] = dy.to_be_bytes();
    vec![MOTION, buttons, a, b, c, d]
}

#[derive(Clone, Debug, PartialEq)]
enum Step {
    Do(Act),
    Motion { buttons: u8, dx: i32, dy: i32 },
}

fn steps(bytes: &[u8], out: &mut Vec<Step>) {
    if let &[MOTION, buttons, a, b, c, d] = bytes {
        let (dx, dy) = (i16::from_be_bytes([a, b]), i16::from_be_bytes([c, d]));
        join(
            Step::Motion {
                buttons,
                dx: dx.into(),
                dy: dy.into(),
            },
            out,
        );
    } else {
        vnc::acts(bytes).into_iter().for_each(|a| join(Step::Do(a), out));
    }
}

/// Adds a step. A movement that nobody waited for joins the one before it.
fn join(step: Step, out: &mut Vec<Step>) {
    match (out.last_mut(), &step) {
        (
            Some(Step::Motion {
                buttons: b,
                dx: x,
                dy: y,
            }),
            Step::Motion { buttons, dx, dy },
        ) if buttons == b => {
            *x += dx;
            *y += dy;
        }
        (
            Some(Step::Do(Act::Pointer { buttons: b, x, y })),
            Step::Do(Act::Pointer {
                buttons,
                x: to_x,
                y: to_y,
            }),
        ) if buttons == b => (*x, *y) = (*to_x, *to_y),
        _ => out.push(step),
    }
}

/// The number that QEMU has for a key.
fn qnum(e: &FastPathInputEvent) -> Option<(u32, bool)> {
    let FastPathInputEvent::KeyboardEvent(flags, code) = e else {
        // A character that a US keyboard does not have.
        return None;
    };
    let far = if flags.contains(KeyboardFlags::EXTENDED) {
        0x80
    } else {
        0
    };
    Some((u32::from(*code) | far, !flags.contains(KeyboardFlags::RELEASE)))
}

const BUTTONS: [(u8, MouseButton); 7] = [
    (1, MouseButton::Left),
    (2, MouseButton::Middle),
    (4, MouseButton::Right),
    (8, MouseButton::WheelUp),
    (16, MouseButton::WheelDown),
    (32, MouseButton::WheelLeft),
    (64, MouseButton::WheelRight),
];

/// The buttons that are held. The others are the wheel.
const HELD: u8 = 7;

struct Hands<'a> {
    console: &'a Console,
    keys: Keys,
    /// The symbols of the keys that are down.
    down: Vec<u32>,
    buttons: u8,
    at: Option<(u16, u16)>,
}

impl Hands<'_> {
    // QEMU refuses what does not fit the machine, such as a position when its
    // mouse knows movement only. That is not a reason to stop.

    async fn key(&mut self, act: Act) {
        const PAUSE: u32 = 0xff13;
        if let Act::Key { sym, down } = act {
            self.down.retain(|s| *s != sym);
            self.down.extend(down.then_some(sym));
        }
        let keys = match act {
            Act::Key { sym: PAUSE, down } => vec![(0xc6, down)],
            act => self.keys.act(act).iter().filter_map(qnum).collect(),
        };
        for (key, down) in keys {
            let keyboard = &self.console.keyboard;
            let _ = if down {
                keyboard.press(key).await
            } else {
                keyboard.release(key).await
            };
        }
    }

    async fn buttons(&mut self, now: u8) {
        let mouse = &self.console.mouse;
        let changed = now ^ std::mem::replace(&mut self.buttons, now & HELD);
        for (bit, button) in BUTTONS {
            if changed & bit == 0 {
                continue;
            }
            if now & bit != 0 {
                let _ = mouse.press(button).await;
            }
            if now & bit == 0 || bit & HELD == 0 {
                let _ = mouse.release(button).await;
            }
        }
    }

    async fn point(&mut self, buttons: u8, x: u16, y: u16) {
        if self.at.replace((x, y)) != Some((x, y)) {
            let _ = self.console.mouse.set_abs_position(x.into(), y.into()).await;
        }
        self.buttons(buttons).await;
    }

    async fn release(&mut self) {
        for sym in std::mem::take(&mut self.down) {
            self.key(Act::Key { sym, down: false }).await;
        }
        self.buttons(0).await;
    }
}

/// Reads what the console sends. A thread waits for it, because the task that
/// talks to QEMU must never block: it runs the connection too.
fn read(rx: Receiver<Vec<u8>>) -> UnboundedReceiver<Step> {
    let (tx, steps_rx) = unbounded();
    std::thread::spawn(move || {
        let mut size: Option<(Step, Instant)> = None;
        loop {
            let next = match size {
                Some((_, at)) => rx.recv_timeout(at.saturating_duration_since(Instant::now())),
                None => rx.recv().map_err(|_| RecvTimeoutError::Disconnected),
            };
            let mut todo = Vec::new();
            match next {
                Ok(bytes) => steps(&bytes, &mut todo),
                Err(RecvTimeoutError::Timeout) => {
                    if let Some((step, _)) = size.take() {
                        let _ = tx.unbounded_send(step);
                    }
                }
                Err(RecvTimeoutError::Disconnected) => return,
            }
            for step in todo {
                if let Step::Do(Act::Size { .. }) = step {
                    size = Some((step, Instant::now() + SETTLE));
                } else {
                    let _ = tx.unbounded_send(step);
                }
            }
        }
    });
    steps_rx
}

/// Passes everything on, until nobody sends any more.
pub async fn run(console: &Console, rx: Receiver<Vec<u8>>, feed: &Feed, on: &(dyn Fn(Seen) + Send + Sync)) {
    let mut keys = Keys::default();
    // What QEMU's own VNC server takes characters for.
    keys.layout = Layout::named("us");
    let mut hands = Hands {
        console,
        keys,
        down: Vec::new(),
        buttons: 0,
        at: None,
    };
    let mut rx = read(rx);
    while let Some(first) = rx.next().await {
        let mut todo = vec![first];
        // What came while QEMU was busy goes together.
        while let Ok(step) = rx.try_recv() {
            join(step, &mut todo);
        }
        for step in todo {
            match step {
                Step::Do(Act::Pointer { buttons, x, y }) => hands.point(buttons, x, y).await,
                Step::Do(Act::Size { w, h }) => {
                    let asked = console.proxy.set_ui_info(0, 0, 0, 0, w.into(), h.into()).await;
                    if let Err(qemu_display::zbus::Error::MethodError(..)) = asked {
                        // Its graphics card has one size, or the guest decides alone.
                        feed.rfb().can_resize = false;
                        on(Seen::Picture);
                    }
                }
                Step::Do(act) => hands.key(act).await,
                Step::Motion { buttons, dx, dy } => {
                    hands.at = None;
                    if (dx, dy) != (0, 0) {
                        let _ = console.mouse.rel_motion(dx, dy).await;
                    }
                    hands.buttons(buttons).await;
                }
            }
        }
    }
    hands.release().await;
}

#[cfg(test)]
mod tests {
    use super::*;

    fn all(messages: &[Vec<u8>]) -> Vec<Step> {
        let mut out = Vec::new();
        messages.iter().for_each(|m| steps(m, &mut out));
        out
    }

    #[test]
    fn movement_joins_but_a_click_keeps_its_place() {
        let point = |buttons, x, y| Step::Do(Act::Pointer { buttons, x, y });
        assert_eq!(
            all(&[
                vnc::pointer(0, 1, 1),
                vnc::pointer(0, 2, 2),
                vnc::pointer(1, 2, 2),
                vnc::pointer(0, 2, 2),
                vnc::pointer(0, 3, 3),
            ]),
            [point(0, 2, 2), point(1, 2, 2), point(0, 3, 3)]
        );
        assert_eq!(
            all(&[motion(0, 3, -2), motion(0, 300, 1), motion(1, 0, 0)]),
            [
                Step::Motion {
                    buttons: 0,
                    dx: 303,
                    dy: -1
                },
                Step::Motion {
                    buttons: 1,
                    dx: 0,
                    dy: 0
                }
            ]
        );
    }

    #[test]
    fn keys_have_the_numbers_of_qemu() {
        let mut keys = Keys::default();
        keys.layout = Layout::named("us");
        let mut press = |sym| {
            let down = keys.act(Act::Key { sym, down: true });
            let up = keys.act(Act::Key { sym, down: false });
            down.iter().chain(&up).filter_map(qnum).collect::<Vec<_>>()
        };
        assert_eq!(press(u32::from('a')), [(30, true), (30, false)]);
        // Shift comes with the character, and goes again.
        assert_eq!(
            press(u32::from('A')),
            [(42, true), (30, true), (42, false), (30, false)]
        );
        assert_eq!(press(0xffff), [(0xd3, true), (0xd3, false)], "Delete");
        assert_eq!(press(0x0100_20ac), [], "no key makes this one");
    }
}

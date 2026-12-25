use crate::agent::Agent;
use qemu_display::{Console, Display, MouseButton};

use ironrdp_server::{
    KeyboardEvent, MouseButton as RdpMouseButton, MouseEvent, RdpServerInputHandler,
};
use std::collections::BTreeSet;
use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant};
use tokio::{
    sync::mpsc::{UnboundedReceiver, UnboundedSender},
    task,
};

/// When a key or the pointer was last used, or else when this program started.
/// Only the time: nothing about which key, or where.
#[derive(Clone, Debug)]
pub struct LastInput(Arc<Mutex<Instant>>);

impl Default for LastInput {
    fn default() -> Self {
        Self(Arc::new(Mutex::new(Instant::now())))
    }
}

impl LastInput {
    pub fn idle(&self) -> Duration {
        self.0
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .elapsed()
    }

    fn now(&self) {
        *self.0.lock().unwrap_or_else(PoisonError::into_inner) = Instant::now();
    }
}

pub struct InputHandler {
    last: LastInput,
    /// Without a limit: a lost event would leave a key down in the guest.
    tx: UnboundedSender<InputEvent>,
    _task: task::JoinHandle<()>,
}

#[derive(Debug)]
enum InputEvent {
    Keyboard(KeyboardEvent),
    Mouse(MouseEvent),
}

impl RdpServerInputHandler for InputHandler {
    fn keyboard(&mut self, event: KeyboardEvent) {
        tracing::debug!(?event);
        // A client sends the state of the lock keys without anybody there.
        if !matches!(event, KeyboardEvent::Synchronize(_)) {
            self.last.now();
        }
        if let Err(e) = self.tx.send(InputEvent::Keyboard(event)) {
            eprintln!("keyboard error: {e:?}");
        }
    }

    fn mouse(&mut self, event: MouseEvent) {
        tracing::trace!(?event);
        self.last.now();
        if let Err(e) = self.tx.send(InputEvent::Mouse(event)) {
            eprintln!("mouse error: {e:?}");
        }
    }
}

/// The next event. Of pointer positions in a row, only the last one counts.
async fn next(
    rx: &mut UnboundedReceiver<InputEvent>,
    waiting: &mut Option<InputEvent>,
) -> Option<InputEvent> {
    let mut event = match waiting.take() {
        Some(e) => e,
        None => rx.recv().await?,
    };
    while let InputEvent::Mouse(MouseEvent::Move { .. }) = event {
        match rx.try_recv() {
            Ok(e @ InputEvent::Mouse(MouseEvent::Move { .. })) => event = e,
            Ok(e) => {
                *waiting = Some(e);
                break;
            }
            Err(_) => break,
        }
    }
    Some(event)
}

/// FreeRDP sends the wheel over a channel of its own, as both directions in
/// one event and 65536 times finer than the usual one.
fn plain_wheel(ev: InputEvent) -> InputEvent {
    let step = |v: i32| i16::try_from(v.signum() * 120).unwrap_or(0);
    match ev {
        InputEvent::Mouse(MouseEvent::Scroll { x, y: 0 }) => {
            InputEvent::Mouse(MouseEvent::HorizontalScroll { value: step(x) })
        }
        InputEvent::Mouse(MouseEvent::Scroll { y, .. }) => {
            InputEvent::Mouse(MouseEvent::VerticalScroll { value: step(y) })
        }
        other => other,
    }
}

async fn input_receive_task(
    mut rx: UnboundedReceiver<InputEvent>,
    console: Console,
    agent: Option<Agent>,
) {
    let mut at = (0, 0);
    let mut waiting = None;
    let mut keys = BTreeSet::new();
    let mut buttons = Vec::new();
    loop {
        let res = match next(&mut rx, &mut waiting).await.map(plain_wheel) {
            Some(InputEvent::Keyboard(ev)) => match ev {
                KeyboardEvent::Pressed {
                    code,
                    extended,
                    extended1,
                } => {
                    let key = qnum(code, extended, extended1);
                    keys.insert(key);
                    console.keyboard.press(key).await
                }
                KeyboardEvent::Released {
                    code,
                    extended,
                    extended1,
                } => {
                    let key = qnum(code, extended, extended1);
                    keys.remove(&key);
                    console.keyboard.release(key).await
                }
                KeyboardEvent::Synchronize(flags) => {
                    tracing::debug!(?flags, "lock keys sync not supported yet");
                    // console.keyboard.set_modifiers(0).await
                    Ok(())
                }
                other => {
                    eprintln!("unhandled keyboard event: {other:?}");
                    Ok(())
                }
            },
            // Without a tablet the VM's own mouse knows no positions.
            Some(InputEvent::Mouse(ev))
                if agent.is_some() && !console.mouse.is_absolute().await.unwrap_or(true) =>
            {
                if let Some(agent) = &agent {
                    by_agent(agent, &ev, &mut at, &mut buttons);
                }
                Ok(())
            }
            Some(InputEvent::Mouse(ev)) => match ev {
                MouseEvent::Move { x, y } => {
                    tracing::trace!(?x, ?y);
                    console.mouse.set_abs_position(x.into(), y.into()).await
                }
                MouseEvent::Button {
                    button, pressed, ..
                } => match known(button) {
                    Some(button) if pressed => {
                        buttons.push(button);
                        console.mouse.press(button).await
                    }
                    Some(button) => {
                        buttons.retain(|b| *b != button);
                        console.mouse.release(button).await
                    }
                    None => Ok(()),
                },
                MouseEvent::VerticalScroll { value: 0 } => Ok(()),
                MouseEvent::VerticalScroll { value } => {
                    let button = if value > 0 {
                        MouseButton::WheelUp
                    } else {
                        MouseButton::WheelDown
                    };

                    wheel(&console, button).await
                }
                MouseEvent::HorizontalScroll { value: 0 } => Ok(()),
                MouseEvent::HorizontalScroll { value } => {
                    let button = if value > 0 {
                        MouseButton::WheelRight
                    } else {
                        MouseButton::WheelLeft
                    };

                    wheel(&console, button).await
                }
                other => {
                    eprintln!("unhandled input event: {other:?}");
                    Ok(())
                }
            },
            None => break,
        };

        if let Err(e) = res {
            eprintln!("input handling error: {e:?}");
        }
    }
    // The viewer left, maybe with a key down. Nobody else would let it go.
    for key in keys {
        let _ = console.keyboard.release(key).await;
    }
    if let (Some(agent), false) = (agent, buttons.is_empty()) {
        agent.mouse(at.0, at.1, 0);
    }
    for button in buttons {
        let _ = console.mouse.release(button).await;
    }
}

impl InputHandler {
    pub async fn connect(
        display: &Display<'_>,
        agent: Option<Agent>,
        last: LastInput,
    ) -> anyhow::Result<InputHandler> {
        let console = display.console(0).await?;
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel();
        let _task = task::spawn(async move { input_receive_task(rx, console, agent).await });

        Ok(Self { _task, tx, last })
    }
}

fn known(button: RdpMouseButton) -> Option<MouseButton> {
    match button {
        RdpMouseButton::Left => Some(MouseButton::Left),
        RdpMouseButton::Right => Some(MouseButton::Right),
        RdpMouseButton::Middle => Some(MouseButton::Middle),
        RdpMouseButton::X1 => Some(MouseButton::Side),
        RdpMouseButton::X2 => Some(MouseButton::Extra),
        // `MouseButton` is non-exhaustive upstream.
        other => {
            eprintln!("unhandled mouse button: {other:?}");
            None
        }
    }
}

/// The same over the guest agent, which takes the whole state each time.
fn by_agent(agent: &Agent, ev: &MouseEvent, at: &mut (u32, u32), buttons: &mut Vec<MouseButton>) {
    let mut wheel = None;
    match ev {
        MouseEvent::Move { x, y } => *at = ((*x).into(), (*y).into()),
        MouseEvent::Button {
            button, pressed, ..
        } => {
            let Some(button) = known(*button) else { return };
            buttons.retain(|b| *b != button);
            if *pressed {
                buttons.push(button);
            }
        }
        MouseEvent::VerticalScroll { value } if *value > 0 => wheel = Some(MouseButton::WheelUp),
        MouseEvent::VerticalScroll { value } if *value < 0 => wheel = Some(MouseButton::WheelDown),
        _ => return,
    }
    let held = buttons.iter().map(|b| mask(*b)).sum();
    if let Some(wheel) = wheel {
        agent.mouse(at.0, at.1, held | mask(wheel));
    }
    agent.mouse(at.0, at.1, held);
}

/// A button as the guest agent names it.
fn mask(button: MouseButton) -> u32 {
    match button {
        MouseButton::Left => 1 << 1,
        MouseButton::Middle => 1 << 2,
        MouseButton::Right => 1 << 3,
        MouseButton::WheelUp => 1 << 4,
        MouseButton::WheelDown => 1 << 5,
        MouseButton::Side => 1 << 6,
        MouseButton::Extra => 1 << 7,
        _ => 0,
    }
}

/// QEMU's number of a key: the scancode, with the high bit for the keys that a
/// PC keyboard sends with an E0 in front, such as the arrows.
fn qnum(code: u8, extended: bool, extended1: bool) -> u32 {
    // Only Pause has an E1 in front.
    if extended1 {
        return 0xc6;
    }
    u32::from(code) | if extended { 0x80 } else { 0 }
}

/// To QEMU a step of the wheel is a button that goes down and up again.
async fn wheel(console: &Console, button: MouseButton) -> qemu_display::zbus::Result<()> {
    console.mouse.press(button).await?;
    console.mouse.release(button).await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_wheel_of_freerdp_turns_too() {
        let turned = |x, y| match plain_wheel(InputEvent::Mouse(MouseEvent::Scroll { x, y })) {
            InputEvent::Mouse(MouseEvent::VerticalScroll { value }) => (0, value),
            InputEvent::Mouse(MouseEvent::HorizontalScroll { value }) => (value, 0),
            other => panic!("{other:?}"),
        };
        assert_eq!(turned(0, 120 << 16), (0, 120));
        assert_eq!(turned(0, -120 << 16), (0, -120));
        assert_eq!(turned(-120 << 16, 0), (-120, 0));
        assert_eq!(turned(0, 0), (0, 0));
    }

    #[tokio::test]
    async fn only_positions_that_nobody_needs_are_left_out() {
        let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel();
        let at = |x| InputEvent::Mouse(MouseEvent::Move { x, y: 0 });
        let key = |code| {
            InputEvent::Keyboard(KeyboardEvent::Pressed {
                code,
                extended: false,
                extended1: false,
            })
        };
        for e in [at(1), at(2), key(3), key(3), at(4), at(5)] {
            tx.send(e).unwrap();
        }
        drop(tx);
        let mut waiting = None;
        let mut got = Vec::new();
        while let Some(e) = next(&mut rx, &mut waiting).await {
            got.push(match e {
                InputEvent::Mouse(MouseEvent::Move { x, .. }) => x,
                InputEvent::Keyboard(KeyboardEvent::Pressed { code, .. }) => code.into(),
                other => panic!("{other:?}"),
            });
        }
        assert_eq!(got, [2, 3, 3, 5]);
    }

    #[tokio::test]
    async fn keys_and_the_pointer_start_the_idle_time_anew() {
        let last = LastInput::default();
        let (tx, _rx) = tokio::sync::mpsc::unbounded_channel();
        let mut handler = InputHandler {
            tx,
            last: last.clone(),
            _task: task::spawn(async {}),
        };
        let long = Duration::from_secs(600);
        let rest = || *last.0.lock().unwrap() = Instant::now() - long;
        // A client sends the state of the lock keys by itself.
        rest();
        handler.keyboard(KeyboardEvent::Synchronize(
            ironrdp_pdu::input::fast_path::SynchronizeFlags::empty(),
        ));
        assert!(last.idle() >= long);
        handler.keyboard(KeyboardEvent::Released {
            code: 30,
            extended: false,
            extended1: false,
        });
        assert!(last.idle() < long);
        rest();
        handler.mouse(MouseEvent::Move { x: 1, y: 2 });
        assert!(last.idle() < long);
    }

    #[test]
    fn the_arrows_are_not_the_keypad() {
        assert_eq!(super::qnum(0x48, false, false), 0x48);
        assert_eq!(super::qnum(0x48, true, false), 0xc8);
    }
}

use crate::agent::Agent;
use crate::idle::{LastInput, Watch};
use qemu_display::{Console, Display, MouseButton};

use ironrdp_server::{
    KeyboardEvent, MouseButton as RdpMouseButton, MouseEvent, RdpServerInputHandler,
};
use std::collections::BTreeSet;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use tokio::{
    sync::mpsc::{UnboundedReceiver, UnboundedSender},
    task,
};

/// Whether the guest has two monitors now. All sessions share it.
pub type Two = Arc<AtomicBool>;

pub struct InputHandler {
    /// Without a limit: a lost event would leave a key down in the guest.
    tx: UnboundedSender<InputEvent>,
    watch: Watch,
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
        self.watch.keyboard(&event);
        if let Err(e) = self.tx.send(InputEvent::Keyboard(event)) {
            eprintln!("keyboard error: {e:?}");
        }
    }

    fn mouse(&mut self, event: MouseEvent) {
        tracing::trace!(?event);
        self.watch.mouse(&event);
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
    monitor: u8,
    two: Two,
) {
    let mut through_agent = false;
    let mut tablet = true;
    // Where the viewer's pointer is.
    let mut at = None;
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
            Some(InputEvent::Mouse(ev)) => {
                if let MouseEvent::Move { x, y } | MouseEvent::Button { x, y, .. } = ev {
                    at = Some((u32::from(x), u32::from(y)));
                }
                // A button goes up the way that it went down.
                if buttons.is_empty() {
                    tablet = console.mouse.is_absolute().await.unwrap_or(true);
                    let two = two.load(Ordering::Relaxed);
                    through_agent = agent
                        .as_ref()
                        .is_some_and(|a| by_the_agent(tablet, two, a.has_mouse()));
                }
                match (&agent, ev) {
                    // The agent knows no wheel to the side.
                    (Some(agent), ev)
                        if through_agent && !matches!(ev, MouseEvent::HorizontalScroll { .. }) =>
                    {
                        if let Some(at) = at {
                            by_agent(agent, monitor, &ev, at, &mut buttons);
                        }
                        Ok(())
                    }
                    (_, ev) => {
                        // A button or the wheel acts where this viewer's
                        // pointer is. The agent or the other viewer may have
                        // moved it since the tablet was last told. Not while
                        // the agent places it: the tablet would be wrong.
                        if tablet
                            && !through_agent
                            && !matches!(ev, MouseEvent::Move { .. })
                            && let Some((x, y)) = at
                            && let Err(e) = console.mouse.set_abs_position(x, y).await
                        {
                            eprintln!("input handling error: {e:?}");
                        }
                        by_qemu(&console, ev, &mut buttons).await
                    }
                }
            }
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
    if buttons.is_empty() {
        return;
    }
    match (agent, at) {
        (Some(agent), Some((x, y))) if through_agent => agent.mouse(monitor, x, y, 0),
        _ => {
            for button in buttons {
                let _ = console.mouse.release(button).await;
            }
        }
    }
}

impl InputHandler {
    pub async fn connect(
        display: &Display<'_>,
        monitor: u8,
        two: Two,
        agent: Option<Agent>,
        last: LastInput,
    ) -> anyhow::Result<InputHandler> {
        let console = display.console(monitor.into()).await?;
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel();
        let _task =
            task::spawn(async move { input_receive_task(rx, console, agent, monitor, two).await });

        Ok(Self {
            tx,
            watch: Watch::new(last),
            _task,
        })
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

/// The same over QEMU's own mouse or tablet.
async fn by_qemu(
    console: &Console,
    ev: MouseEvent,
    buttons: &mut Vec<MouseButton>,
) -> qemu_display::zbus::Result<()> {
    match ev {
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

            wheel(console, button).await
        }
        MouseEvent::HorizontalScroll { value: 0 } => Ok(()),
        MouseEvent::HorizontalScroll { value } => {
            let button = if value > 0 {
                MouseButton::WheelRight
            } else {
                MouseButton::WheelLeft
            };

            wheel(console, button).await
        }
        other => {
            eprintln!("unhandled input event: {other:?}");
            Ok(())
        }
    }
}

/// Whether the guest agent places the pointer. Without a tablet the VM's own
/// mouse knows no positions. A tablet knows no monitors, so with two of them a
/// desktop spreads it over both. It stays for a guest whose agent cannot do it.
fn by_the_agent(tablet: bool, two: bool, agent_can: bool) -> bool {
    !tablet || (two && agent_can)
}

/// The same over the guest agent, which takes the whole state each time.
fn by_agent(
    agent: &Agent,
    monitor: u8,
    ev: &MouseEvent,
    at: (u32, u32),
    buttons: &mut Vec<MouseButton>,
) {
    let mut wheel = None;
    match ev {
        MouseEvent::Move { .. } => {}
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
        agent.mouse(monitor, at.0, at.1, held | mask(wheel));
    }
    agent.mouse(monitor, at.0, at.1, held);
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
    use crate::agent::tests::{Setup, setup};
    use crate::fake::Qemu;

    #[test]
    fn a_tablet_places_the_pointer_of_one_monitor_only() {
        // (tablet, two monitors, the agent can) and whether the agent does it.
        for (tablet, two, can, agent) in [
            (true, false, true, false),
            (true, true, true, true),
            (true, true, false, false),
            (false, false, true, true),
            (false, true, false, true),
        ] {
            assert_eq!(
                by_the_agent(tablet, two, can),
                agent,
                "{tablet} {two} {can}"
            );
        }
    }

    #[tokio::test]
    async fn with_two_monitors_the_agent_places_the_pointer_on_each() {
        let qemu = Qemu::start((1024, 768), true).await;
        let mut s = setup("two", false, 1).await;
        let two = Two::default();
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel();
        let console = qemu.console().await;
        let agent = Some(s.agent.clone());
        tokio::spawn(input_receive_task(rx, console, agent, 1, two.clone()));
        let to = |x| InputEvent::Mouse(MouseEvent::Move { x, y: 20 });

        tx.send(to(10)).unwrap();
        qemu.until(|seen| seen == ["position 10 20"]).await;
        two.store(true, Ordering::Relaxed);
        tx.send(to(30)).unwrap();
        // x, y, no button, the second monitor.
        let want = [30, 0, 0, 0, 20, 0, 0, 0, 0, 0, 0, 0, 1];
        assert_eq!(s.guest.next().await.body, want);
        assert_eq!(qemu.seen(), ["position 10 20"]);
    }

    /// A viewer of the first monitor of a VM with a tablet and an agent.
    async fn viewer(name: &str) -> (Qemu, Setup, Two, UnboundedSender<InputEvent>, Task) {
        let qemu = Qemu::start((1024, 768), true).await;
        let s = setup(name, false, 1).await;
        let two = Two::default();
        let (tx, rx) = tokio::sync::mpsc::unbounded_channel();
        let console = qemu.console().await;
        let agent = Some(s.agent.clone());
        let task = tokio::spawn(input_receive_task(rx, console, agent, 0, two.clone()));
        (qemu, s, two, tx, task)
    }

    type Task = task::JoinHandle<()>;

    fn moved(x: u16, y: u16) -> InputEvent {
        InputEvent::Mouse(MouseEvent::Move { x, y })
    }

    fn left(x: u16, y: u16, pressed: bool) -> InputEvent {
        let button = RdpMouseButton::Left;
        InputEvent::Mouse(MouseEvent::Button {
            x,
            y,
            button,
            pressed,
        })
    }

    fn turned() -> InputEvent {
        InputEvent::Mouse(MouseEvent::VerticalScroll { value: 120 })
    }

    /// What the agent of the guest hears next: x, y and the buttons.
    async fn heard(s: &mut Setup) -> [u32; 3] {
        let body = s.guest.next().await.body;
        std::array::from_fn(|i| u32::from_le_bytes(body[i * 4..][..4].try_into().unwrap()))
    }

    #[tokio::test]
    async fn a_click_after_the_agent_takes_over_stays_where_the_pointer_is() {
        let (qemu, mut s, two, tx, _) = viewer("takes-over").await;
        tx.send(moved(10, 20)).unwrap();
        qemu.until(|seen| seen == ["position 10 20"]).await;
        two.store(true, Ordering::Relaxed);
        tx.send(turned()).unwrap();
        assert_eq!(heard(&mut s).await, [10, 20, 16]);
        assert_eq!(heard(&mut s).await, [10, 20, 0]);
        tx.send(left(10, 20, true)).unwrap();
        assert_eq!(heard(&mut s).await, [10, 20, 2]);
    }

    #[tokio::test]
    async fn a_click_after_the_tablet_takes_over_stays_where_the_pointer_is() {
        for (name, event, then) in [
            ("click", left(30, 40, true), "press 0"),
            ("wheel", turned(), "press 3"),
        ] {
            let (qemu, mut s, two, tx, _) = viewer(name).await;
            tx.send(moved(10, 20)).unwrap();
            qemu.until(|seen| seen == ["position 10 20"]).await;
            two.store(true, Ordering::Relaxed);
            tx.send(moved(30, 40)).unwrap();
            assert_eq!(heard(&mut s).await, [30, 40, 0]);
            two.store(false, Ordering::Relaxed);
            tx.send(event).unwrap();
            qemu.until(|seen| seen.len() >= 3).await;
            assert_eq!(qemu.seen()[1..3], ["position 30 40", then]);
        }
    }

    #[tokio::test]
    async fn a_button_at_a_new_place_goes_there() {
        let (qemu, _s, _, tx, _) = viewer("new-place").await;
        tx.send(moved(10, 20)).unwrap();
        tx.send(left(50, 60, true)).unwrap();
        tx.send(left(50, 60, false)).unwrap();
        qemu.until(|seen| seen.len() >= 5).await;
        let want = [
            "position 10 20",
            "position 50 60",
            "press 0",
            "position 50 60",
            "release 0",
        ];
        assert_eq!(qemu.seen(), want);
    }

    #[tokio::test]
    async fn a_click_goes_to_its_viewers_place_after_another_moved_the_tablet() {
        // A guest without the agent's mouse: both viewers use the one tablet.
        let (qemu, s, two, tx, _) = viewer("shared").await;
        let (other, rx) = tokio::sync::mpsc::unbounded_channel();
        let console = qemu.console().await;
        tokio::spawn(input_receive_task(rx, console, None, 1, two));
        tx.send(moved(10, 20)).unwrap();
        qemu.until(|seen| seen.len() == 1).await;
        other.send(moved(30, 40)).unwrap();
        qemu.until(|seen| seen.len() == 2).await;
        tx.send(turned()).unwrap();
        qemu.until(|seen| seen.len() >= 4).await;
        assert_eq!(qemu.seen()[2..4], ["position 10 20", "press 3"]);
        drop(s);
    }

    #[tokio::test]
    async fn a_button_still_down_goes_up_the_way_that_it_went_down() {
        let (qemu, mut s, _, tx, task) = viewer("still-down").await;
        tx.send(left(10, 20, true)).unwrap();
        drop(tx);
        task.await.unwrap();
        qemu.until(|seen| seen.last().is_some_and(|s| s == "release 0"))
            .await;
        // The agent heard nothing of it.
        s.agent.mouse(0, 1, 2, 0);
        assert_eq!(heard(&mut s).await, [1, 2, 0]);
    }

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

    #[test]
    fn the_arrows_are_not_the_keypad() {
        assert_eq!(super::qnum(0x48, false, false), 0x48);
        assert_eq!(super::qnum(0x48, true, false), 0xc8);
    }
}

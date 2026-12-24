use qemu_display::{Console, Display, MouseButton};

use ironrdp_server::{
    KeyboardEvent, MouseButton as RdpMouseButton, MouseEvent, RdpServerInputHandler,
};
use tokio::{
    sync::mpsc::{Receiver, Sender},
    task,
};

pub struct InputHandler {
    tx: Sender<InputEvent>,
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
        if let Err(e) = self.tx.try_send(InputEvent::Keyboard(event)) {
            eprintln!("keyboard error: {e:?}");
        }
    }

    fn mouse(&mut self, event: MouseEvent) {
        tracing::trace!(?event);
        if let Err(e) = self.tx.try_send(InputEvent::Mouse(event)) {
            eprintln!("mouse error: {e:?}");
        }
    }
}

async fn input_receive_task(mut rx: Receiver<InputEvent>, console: Console) {
    loop {
        let res = match rx.recv().await {
            Some(InputEvent::Keyboard(ev)) => match ev {
                KeyboardEvent::Pressed {
                    code,
                    extended,
                    extended1,
                } => {
                    console
                        .keyboard
                        .press(qnum(code, extended, extended1))
                        .await
                }
                KeyboardEvent::Released {
                    code,
                    extended,
                    extended1,
                } => {
                    console
                        .keyboard
                        .release(qnum(code, extended, extended1))
                        .await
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
            Some(InputEvent::Mouse(ev)) => match ev {
                MouseEvent::Move { x, y } => {
                    tracing::trace!(?x, ?y);
                    console.mouse.set_abs_position(x.into(), y.into()).await
                }
                MouseEvent::Button {
                    button, pressed, ..
                } => {
                    let button = match button {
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
                    };
                    match button {
                        Some(button) if pressed => console.mouse.press(button).await,
                        Some(button) => console.mouse.release(button).await,
                        None => Ok(()),
                    }
                }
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
}

impl InputHandler {
    pub async fn connect(display: &Display<'_>) -> anyhow::Result<InputHandler> {
        let console = display.console(0).await?;
        let (tx, rx) = tokio::sync::mpsc::channel(30);
        let _task = task::spawn(async move { input_receive_task(rx, console).await });

        Ok(Self { _task, tx })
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
    #[test]
    fn the_arrows_are_not_the_keypad() {
        assert_eq!(super::qnum(0x48, false, false), 0x48);
        assert_eq!(super::qnum(0x48, true, false), 0xc8);
    }
}

//! When a person last used the VM through this display.
//!
//! The connection of a viewer is encrypted up to this program, so Corral cannot
//! see its keys. A VDI pool can have an idle time, and Corral then asks here.
//! The answer is one line, `idle` and whole seconds, and never what somebody
//! pressed. The question is only that something connects to the socket.
//!
//! Nothing here knows about sessions. A viewer who comes again, or another one,
//! goes on with the same time. A display that just started says that it was used
//! at its start, because it cannot know more.

use ironrdp_server::{KeyboardEvent, MouseEvent};
use std::collections::HashSet;
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tokio::io::{AsyncWrite, AsyncWriteExt};
use tokio::net::UnixListener;
use tokio::time::Instant;
use tracing::warn;

#[derive(Clone)]
pub struct LastInput(Arc<Mutex<Last>>);

struct Last {
    when: Instant,
    /// Where the pointer was. A client that connects or gets the focus reports
    /// that again.
    pointer: Option<(u16, u16)>,
}

impl LastInput {
    pub fn new() -> Self {
        Self(Arc::new(Mutex::new(Last {
            when: Instant::now(),
            pointer: None,
        })))
    }

    fn last(&self) -> std::sync::MutexGuard<'_, Last> {
        self.0.lock().unwrap_or_else(|e| e.into_inner())
    }

    fn note(&self) {
        self.last().when = Instant::now();
    }

    /// Whole seconds, rounded down: rather used a moment later than earlier.
    fn answer(&self) -> String {
        format!("idle {}\n", self.last().when.elapsed().as_secs())
    }
}

/// Finds the input of a person in what one viewer sends.
pub struct Watch {
    last: LastInput,
    down: HashSet<Key>,
}

#[derive(Clone, Copy, PartialEq, Eq, Hash)]
enum Key {
    Code(u8, bool, bool),
    Character(u16),
}

impl Watch {
    pub fn new(last: LastInput) -> Self {
        Self {
            last,
            down: HashSet::new(),
        }
    }

    pub fn keyboard(&mut self, event: &KeyboardEvent) {
        let (key, pressed) = match *event {
            KeyboardEvent::Pressed {
                code,
                extended,
                extended1,
            } => (Key::Code(code, extended, extended1), true),
            KeyboardEvent::Released {
                code,
                extended,
                extended1,
            } => (Key::Code(code, extended, extended1), false),
            KeyboardEvent::UnicodePressed(c) => (Key::Character(c), true),
            KeyboardEvent::UnicodeReleased(c) => (Key::Character(c), false),
            // The state of Caps Lock and its like, when a window gets the focus.
            KeyboardEvent::Synchronize(_) => return,
        };
        // Clients of Microsoft and FreeRDP let go of a Tab that nobody pressed when
        // their window gets the focus.
        let real = if pressed {
            self.down.insert(key);
            true
        } else {
            self.down.remove(&key)
        };
        if real {
            self.last.note();
        }
    }

    pub fn mouse(&mut self, event: &MouseEvent) {
        let real = match *event {
            MouseEvent::Move { x, y } => self.last.last().pointer.replace((x, y)) != Some((x, y)),
            MouseEvent::Button { x, y, .. } => {
                self.last.last().pointer = Some((x, y));
                true
            }
            MouseEvent::RelMove { x, y } | MouseEvent::Scroll { x, y } => (x, y) != (0, 0),
            MouseEvent::VerticalScroll { value } | MouseEvent::HorizontalScroll { value } => {
                value != 0
            }
            // An event that this program does not know: rather a person.
            _ => true,
        };
        if real {
            self.last.note();
        }
    }
}

/// Answers whoever connects. The rights of the socket decide who can.
pub async fn serve(listener: UnixListener, last: LastInput) {
    loop {
        match listener.accept().await {
            Ok((stream, _)) => reply(stream, &last).await,
            Err(e) => {
                warn!("nobody can ask for the last input: {e}");
                tokio::time::sleep(Duration::from_secs(1)).await;
            }
        }
    }
}

async fn reply(mut to: impl AsyncWrite + Unpin, last: &LastInput) {
    let text = last.answer();
    let sent = tokio::time::timeout(Duration::from_secs(1), to.write_all(text.as_bytes())).await;
    if !matches!(sent, Ok(Ok(()))) {
        warn!("an answer about the last input did not arrive");
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use ironrdp_server::MouseButton;
    use tokio::io::AsyncReadExt;
    use tokio::net::UnixStream;

    const TAB: u8 = 0x0f;

    fn key(code: u8, down: bool) -> KeyboardEvent {
        let (extended, extended1) = (false, false);
        if down {
            KeyboardEvent::Pressed {
                code,
                extended,
                extended1,
            }
        } else {
            KeyboardEvent::Released {
                code,
                extended,
                extended1,
            }
        }
    }

    async fn pass(seconds: u64) {
        tokio::time::advance(Duration::from_secs(seconds)).await;
    }

    #[tokio::test(start_paused = true)]
    async fn a_key_a_button_the_wheel_and_a_movement_are_input() {
        let last = LastInput::new();
        let mut w = Watch::new(last.clone());
        pass(90).await;
        assert_eq!(last.answer(), "idle 90\n", "since the start");
        w.keyboard(&key(TAB, true));
        assert_eq!(last.answer(), "idle 0\n");
        pass(5).await;
        assert_eq!(last.answer(), "idle 5\n");
        w.keyboard(&key(TAB, false));
        assert_eq!(last.answer(), "idle 0\n", "a key that was down");
        let press = |pressed| MouseEvent::Button {
            x: 1,
            y: 1,
            button: MouseButton::Left,
            pressed,
        };
        for e in [
            MouseEvent::Move { x: 1, y: 1 },
            MouseEvent::Move { x: 1, y: 2 },
            press(true),
            press(false),
            MouseEvent::VerticalScroll { value: -120 },
            MouseEvent::HorizontalScroll { value: 120 },
            MouseEvent::Scroll { x: 0, y: 1 << 16 },
            MouseEvent::RelMove { x: 0, y: 1 },
        ] {
            pass(5).await;
            w.mouse(&e);
            assert_eq!(last.answer(), "idle 0\n", "{e:?}");
        }
        pass(5).await;
        w.keyboard(&KeyboardEvent::UnicodePressed(0xe4));
        assert_eq!(last.answer(), "idle 0\n");
    }

    #[tokio::test(start_paused = true)]
    async fn what_a_client_sends_by_itself_is_none() {
        let last = LastInput::new();
        let mut w = Watch::new(last.clone());
        w.mouse(&MouseEvent::Move { x: 7, y: 7 });
        pass(60).await;
        // Another viewer, or the same one again.
        w = Watch::new(last.clone());
        w.keyboard(&KeyboardEvent::Synchronize(
            ironrdp::pdu::input::fast_path::SynchronizeFlags::NUM_LOCK,
        ));
        w.keyboard(&key(TAB, false));
        w.keyboard(&KeyboardEvent::UnicodeReleased(0xe4));
        w.mouse(&MouseEvent::Move { x: 7, y: 7 });
        w.mouse(&MouseEvent::RelMove { x: 0, y: 0 });
        w.mouse(&MouseEvent::VerticalScroll { value: 0 });
        w.mouse(&MouseEvent::Scroll { x: 0, y: 0 });
        assert_eq!(last.answer(), "idle 60\n");
        // The time goes on from the last viewer who used it.
        w.keyboard(&key(TAB, true));
        drop(w);
        pass(3).await;
        assert_eq!(last.answer(), "idle 3\n");
    }

    #[tokio::test]
    async fn each_question_gets_one_line() {
        let socket = std::env::temp_dir().join(format!("idle-{}", std::process::id()));
        let listener = crate::agent::listen(&socket).unwrap();
        let task = tokio::spawn(serve(listener, LastInput::new()));
        // One who asks and leaves at once does not end it.
        drop(UnixStream::connect(&socket).await.unwrap());
        for _ in 0..2 {
            let mut text = String::new();
            let mut s = UnixStream::connect(&socket).await.unwrap();
            s.read_to_string(&mut text).await.unwrap();
            let seconds = text
                .strip_prefix("idle ")
                .unwrap()
                .strip_suffix('\n')
                .unwrap();
            assert!(seconds.parse::<u64>().unwrap() < 60, "{text}");
        }
        task.abort();
        std::fs::remove_file(socket).unwrap();
    }
}

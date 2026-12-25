//! QEMU's own display, for the machines on this computer: D-Bus over a socket
//! between the two programs, with no bus and no server between them.
//!
//! The engine names the machine's QMP socket. The app hands QEMU one end of a
//! new socket there, and keeps the other: a [`Link`]. It stays for as long as the
//! machine runs, because the sound comes over it too. A console that opens gets
//! the picture and the keyboard from it, in place of VNC.

mod input;
mod links;
mod monitor;
mod picture;
#[cfg(feature = "sound")]
mod sound;

pub use links::{Direct, Pointer};
pub use monitor::{SECOND_WINDOW, Second};
pub use picture::{Seen, Shape};

use crate::console::Feed;
use crate::wire::Outgoing;
use futures_util::{StreamExt, future::Either, future::select};
use qemu_display::{Console, Display, zbus};
use std::collections::HashMap;
use std::io::{BufRead, BufReader, IoSlice};
use std::net::Shutdown;
use std::os::fd::AsFd;
use std::os::unix::net::UnixStream;
use std::path::Path;
use std::sync::mpsc::RecvTimeoutError;
use std::sync::{Arc, Mutex};
use std::time::Duration;
use zbus::OwnedVariant;

/// QEMU answers in milliseconds. The engine can use the same socket for a
/// moment, and it takes one program at a time.
const PATIENCE: Duration = Duration::from_secs(5);

/// The display of one machine that runs.
#[derive(Clone)]
pub struct Link(Arc<Inner>);

struct Inner {
    display: Display<'static>,
    /// The number of the machine's first screen, and of its second.
    screens: (u32, Option<u32>),
    /// The console that shows each screen now.
    turns: [Mutex<()>; 2],
    #[cfg(feature = "sound")]
    _audio: Option<qemu_display::Audio>,
}

/// What a link says about itself.
pub enum Change {
    /// The guest takes positions of the pointer, or only its movement.
    Absolute(bool),
    /// QEMU ended, or another program took the display.
    Lost,
}

impl Link {
    /// Asks the QEMU behind a QMP socket for its display.
    pub fn open(qmp: &Path) -> Result<Self, String> {
        let (ours, theirs) = UnixStream::pair().map_err(|e| e.to_string())?;
        let stop = ours.try_clone().map_err(|e| e.to_string())?;
        give(qmp, &theirs)?;
        drop(theirs);
        let (tx, rx) = std::sync::mpsc::channel();
        std::thread::spawn(move || tx.send(zbus::block_on(Self::start(ours)).map_err(|e| e.to_string())));
        let answer = rx.recv_timeout(PATIENCE);
        if answer.is_err() {
            // This ends the thread too.
            let _ = stop.shutdown(Shutdown::Both);
        }
        match answer {
            Ok(link) => link,
            Err(RecvTimeoutError::Timeout) => Err("QEMU's display does not answer".into()),
            Err(RecvTimeoutError::Disconnected) => Err("QEMU's display ended".into()),
        }
    }

    async fn start(ours: UnixStream) -> qemu_display::Result<Self> {
        let conn = zbus::connection::Builder::unix_stream(ours).p2p().build().await?;
        let display = Display::new(&conn, None::<String>).await?;
        let screens = heads(&screens(&display));
        let screens = screens.ok_or(qemu_display::Error::Failed("The machine has no screen".into()))?;
        #[cfg(feature = "sound")]
        let audio = match display.audio().await? {
            Some(mut audio) => {
                audio.register_out_listener(sound::Player::new()).await?;
                audio.register_in_listener(sound::Microphone::new()).await?;
                Some(audio)
            }
            None => None,
        };
        Ok(Self(Arc::new(Inner {
            display,
            screens,
            turns: Default::default(),
            #[cfg(feature = "sound")]
            _audio: audio,
        })))
    }

    /// The machine's graphics card has a second monitor.
    pub fn has_second(&self) -> bool {
        self.0.screens.1.is_some()
    }

    fn console(&self, monitor: usize) -> qemu_display::Result<Console> {
        let id = match monitor {
            0 => Some(self.0.screens.0),
            _ => self.0.screens.1,
        };
        let id = id.ok_or(qemu_display::Error::Failed("The machine has one monitor".into()))?;
        zbus::block_on(self.0.display.console(id))
    }

    /// Tells `on` what changes, until the link is lost.
    pub fn watch(&self, on: impl Fn(Change) + Send + 'static) {
        let conn = self.0.display.inner_proxy().connection().clone();
        let console = self.console(0);
        // Not the link itself: this thread must not keep it open.
        std::thread::spawn(move || {
            zbus::block_on(async {
                if let Ok(console) = console {
                    let mut changes = console.mouse.receive_is_absolute_changed().await;
                    let mut closed = std::pin::pin!(conn.closed());
                    while let Either::Left((Some(change), _)) = select(changes.next(), closed.as_mut()).await
                    {
                        if let Ok(absolute) = change.get().await {
                            on(Change::Absolute(absolute));
                        }
                    }
                }
                conn.closed().await;
                on(Change::Lost);
            });
        });
    }

    /// Shows the machine's first monitor (0) or its second (1) in `feed` and
    /// takes what a person does. It ends when the result is dropped. `on` runs
    /// on other threads.
    pub fn show(
        &self,
        monitor: usize,
        feed: Arc<Feed>,
        on: impl Fn(Seen) + Send + Sync + 'static,
    ) -> Outgoing {
        let (out, rx) = Outgoing::new();
        let (link, on) = (self.clone(), Arc::new(on) as picture::Tell);
        std::thread::spawn(move || {
            // One at a time: QEMU 8.2 forgets the new listener when the old one goes.
            let turn = link.0.turns[monitor].lock();
            match link.listen(monitor, &feed, &on) {
                Ok((console, painter)) => {
                    zbus::block_on(input::run(&console, rx, &feed, &*on));
                    if monitor > 0 {
                        // No size turns the monitor off in the guest.
                        let _ = zbus::block_on(console.proxy.set_ui_info(0, 0, 0, 0, 0, 0));
                    }
                    console.unregister_listener();
                    painter.clear();
                    std::thread::sleep(Duration::from_millis(20));
                }
                Err(e) => on(Seen::Failed(format!("QEMU's display failed: {e}"))),
            }
            drop(turn);
        });
        out
    }

    /// Asks for the picture, until it comes. QEMU sends all of it at once.
    fn listen(
        &self,
        monitor: usize,
        feed: &Arc<Feed>,
        on: &picture::Tell,
    ) -> qemu_display::Result<(Console, picture::Painter)> {
        for _ in 0..3 {
            let console = self.console(monitor)?;
            let painter = picture::Painter::new(feed.clone(), on.clone());
            let drawn = painter.clone();
            zbus::block_on(async {
                let listener = console.listener(painter.clone()).await?;
                listener.serve_map(painter).await?.register().await
            })?;
            for _ in 0..200 {
                if feed.rfb().ready() || drawn.is_on_gpu() {
                    return Ok((console, drawn));
                }
                std::thread::sleep(Duration::from_millis(5));
            }
            console.unregister_listener();
        }
        Err(qemu_display::Error::Failed("it sends no picture".into()))
    }
}

/// What QEMU tells about one of its consoles.
#[derive(Default)]
struct Screen {
    id: u32,
    graphic: bool,
    head: u32,
    /// The graphics card that it belongs to.
    device: String,
}

/// The consoles of a display, in the order of their numbers.
fn screens(display: &Display<'_>) -> Vec<Screen> {
    let objects = display.managed_objects();
    let found = |id| {
        let path = format!("/org/qemu/Display1/Console_{id}");
        let properties = objects
            .iter()
            .find(|(p, _)| p.as_str() == path)
            .and_then(|(_, i)| i.iter().find(|(n, _)| n.as_str() == "org.qemu.Display1.Console"))
            .map(|(_, p)| p);
        screen(id, properties)
    };
    display.consoles().iter().map(|c| found(c.id)).collect()
}

/// One console, from its D-Bus properties.
fn screen(id: u32, properties: Option<&HashMap<String, OwnedVariant>>) -> Screen {
    let get = |name| properties.and_then(|p| p.get(name));
    let text = |name| {
        get(name)
            .and_then(|v| <&str>::try_from(v).ok())
            .unwrap_or_default()
    };
    let head = get("Head").and_then(|v| u32::try_from(v).ok()).unwrap_or(0);
    // On a card with more than one head, QEMU ends each label with the head.
    let label = text("Label");
    let card = label.strip_suffix(&format!(".{head}")).unwrap_or(label);
    Screen {
        id,
        graphic: text("Type") == "Graphic",
        head,
        device: format!("{} {card}", text("DeviceAddress")),
    }
}

/// The first screen, and the second monitor of the same card. Text consoles can
/// be listed between them.
fn heads(screens: &[Screen]) -> Option<(u32, Option<u32>)> {
    let first = screens.first()?;
    let second = screens
        .iter()
        .find(|s| s.graphic && first.graphic && s.head == 1 && s.device == first.device);
    Some((first.id, second.map(|s| s.id)))
}

/// Gives QEMU one end of a socket for its display.
fn give(qmp: &Path, end: &UnixStream) -> Result<(), String> {
    let stream = UnixStream::connect(qmp).map_err(|e| e.to_string())?;
    let limits = stream
        .set_read_timeout(Some(PATIENCE))
        .and_then(|()| stream.set_write_timeout(Some(PATIENCE)));
    limits.map_err(|e| e.to_string())?;
    let mut answers = BufReader::new(&stream);
    let mut call = |command: &str, end: Option<&UnixStream>| {
        use rustix::net::{SendAncillaryBuffer, SendAncillaryMessage, SendFlags, sendmsg};
        let fds: Vec<_> = end.iter().map(|e| e.as_fd()).collect();
        let mut space = [std::mem::MaybeUninit::uninit(); rustix::cmsg_space!(ScmRights(1))];
        let mut extra = SendAncillaryBuffer::new(&mut space);
        if !fds.is_empty() {
            extra.push(SendAncillaryMessage::ScmRights(&fds));
        }
        let sent = sendmsg(
            &stream,
            &[IoSlice::new(command.as_bytes())],
            &mut extra,
            SendFlags::NOSIGNAL,
        );
        // These are so short that a socket takes them whole.
        if sent.map_err(|e| e.to_string())? != command.len() {
            return Err("QEMU does not listen".to_string());
        }
        loop {
            let mut line = String::new();
            if answers.read_line(&mut line).map_err(|e| e.to_string())? == 0 {
                return Err("QEMU ended the connection".into());
            }
            let answer: serde_json::Value = serde_json::from_str(&line).map_err(|e| e.to_string())?;
            if let Some(e) = answer.get("error") {
                return Err(e["desc"].as_str().unwrap_or("QEMU refused").into());
            }
            // The greeting and the events come between the answers.
            if answer.get("return").is_some() {
                return Ok(());
            }
        }
    };
    call("{\"execute\":\"qmp_capabilities\"}\n", None)?;
    call(
        "{\"execute\":\"getfd\",\"arguments\":{\"fdname\":\"corral-display\"}}\n",
        Some(end),
    )?;
    call(
        "{\"execute\":\"add_client\",\"arguments\":{\"protocol\":\"@dbus-display\",\"fdname\":\"corral-display\"}}\n",
        None,
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    use zbus::Str;

    /// A console as QEMU reports it.
    fn console(id: u32, kind: &str, head: u32, label: &str) -> Screen {
        let text = |v: &str| OwnedVariant::from(Str::from(v));
        let properties = HashMap::from([
            ("Type".to_string(), text(kind)),
            ("Head".to_string(), OwnedVariant::from(head)),
            ("Label".to_string(), text(label)),
            // QEMU gives an address to PCI devices only, and virtio-gpu is not one.
            ("DeviceAddress".to_string(), text("")),
        ]);
        screen(id, Some(&properties))
    }

    #[test]
    fn the_second_monitor_is_head_1_of_the_first_card() {
        // A card with more than one head has the head at the end of its label.
        let list = [
            console(0, "Graphic", 0, "virtio-gpu-device.0"),
            console(1, "Text", 0, "vc1"),
            console(2, "Graphic", 1, "other-gpu.1"),
            console(3, "Graphic", 1, "virtio-gpu-device.1"),
        ];
        assert_eq!(heads(&list), Some((0, Some(3))));
        assert_eq!(heads(&list[..3]), Some((0, None)));
        let one = [console(0, "Graphic", 0, "virtio-gpu-device")];
        assert_eq!(heads(&one), Some((0, None)));
        assert_eq!(heads(&[]), None);
    }
}

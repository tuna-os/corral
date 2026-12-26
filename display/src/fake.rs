//! A QEMU for tests: one screen with its mouse, on a D-Bus of its own.

use std::os::unix::net::UnixStream;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use qemu_display::Console;
use tokio::runtime::Handle;
use zbus::connection::Builder;
use zbus::{Connection, Guid, OwnedFd};

type Shared<T> = Arc<Mutex<T>>;

struct Screen {
    /// zbus calls from a runtime of its own.
    tokio: Handle,
    size: Shared<(u32, u32)>,
    /// The connections of those who listen for the picture.
    listeners: Shared<Vec<Connection>>,
}

#[zbus::interface(name = "org.qemu.Display1.Console")]
impl Screen {
    fn register_listener(&self, listener: OwnedFd) {
        let fd = std::os::fd::OwnedFd::from(listener);
        let stream = UnixStream::from(fd);
        stream.set_nonblocking(true).unwrap();
        let listeners = self.listeners.clone();
        self.tokio.spawn(async move {
            let server = Builder::unix_stream(stream).server(Guid::generate()).p2p();
            let connection = server.build().await.unwrap();
            listeners.lock().unwrap().push(connection);
        });
    }

    #[zbus(name = "SetUIInfo")]
    #[allow(clippy::too_many_arguments)]
    fn set_ui_info(&self, _a: u16, _b: u16, _c: i32, _d: i32, _e: u32, _f: u32) {}

    #[zbus(property)]
    fn width(&self) -> u32 {
        self.size.lock().unwrap().0
    }

    #[zbus(property)]
    fn height(&self) -> u32 {
        self.size.lock().unwrap().1
    }
}

struct Mouse {
    tablet: bool,
    seen: Shared<Vec<String>>,
}

#[zbus::interface(name = "org.qemu.Display1.Mouse")]
impl Mouse {
    fn set_abs_position(&self, x: u32, y: u32) {
        self.seen.lock().unwrap().push(format!("position {x} {y}"));
    }

    fn press(&self, button: u32) {
        self.seen.lock().unwrap().push(format!("press {button}"));
    }

    fn release(&self, button: u32) {
        self.seen.lock().unwrap().push(format!("release {button}"));
    }

    #[zbus(property)]
    fn is_absolute(&self) -> bool {
        self.tablet
    }
}

pub struct Qemu {
    size: Shared<(u32, u32)>,
    seen: Shared<Vec<String>>,
    _server: Connection,
    client: Connection,
}

impl Qemu {
    pub async fn start(size: (u32, u32), tablet: bool) -> Self {
        let size = Arc::new(Mutex::new(size));
        let seen = Shared::default();
        let (ours, theirs) = UnixStream::pair().unwrap();
        for end in [&ours, &theirs] {
            end.set_nonblocking(true).unwrap();
        }
        let screen = Screen {
            tokio: Handle::current(),
            size: size.clone(),
            listeners: Shared::default(),
        };
        let mouse = Mouse {
            tablet,
            seen: Arc::clone(&seen),
        };
        let at = "/org/qemu/Display1/Console_0";
        let server = Builder::unix_stream(theirs)
            .server(Guid::generate())
            .p2p()
            .serve_at(at, screen)
            .serve_at(at, mouse);
        let client = Builder::unix_stream(ours).p2p();
        let (server, client) = tokio::try_join!(server.build(), client.build()).unwrap();
        Self {
            size,
            seen,
            _server: server,
            client,
        }
    }

    /// A new way to the screen, which has read nothing of it yet.
    #[allow(deprecated)] // `Display::console` needs a whole QEMU.
    pub async fn console(&self) -> Console {
        Console::new(&self.client, 0).await.unwrap()
    }

    pub fn resize(&self, size: (u32, u32)) {
        *self.size.lock().unwrap() = size;
    }

    /// What the mouse was told.
    pub fn seen(&self) -> Vec<String> {
        self.seen.lock().unwrap().clone()
    }

    pub async fn until(&self, done: impl Fn(&[String]) -> bool) {
        let wait = async {
            while !done(&self.seen()) {
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
        };
        tokio::time::timeout(Duration::from_secs(10), wait)
            .await
            .unwrap_or_else(|_| panic!("the mouse heard {:?}", self.seen()));
    }
}

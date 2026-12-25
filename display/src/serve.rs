//! The RDP server on its socket, and the way to it.

use crate::agent::{self, Agent};
use crate::clipboard::Clipboard;
use crate::display::DisplayHandler;
use crate::graphics::Graphics;
use crate::input::{InputHandler, LastInput};
use crate::peer::Keys;
use crate::sound::SoundHandler;
use anyhow::{Context, Result, bail};
use futures_util::StreamExt;
use ironrdp_server::RdpServer;
use qemu_display::Display;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;
use tokio::io::AsyncWriteExt;
use tokio::net::{UnixListener, UnixStream};
use tokio_rustls::TlsAcceptor;
use tokio_rustls::rustls::{ServerConfig, pki_types::PrivateKeyDer};
use tracing::{info, warn};

/// What reaches into the guest besides the keys and the mouse. Off by default,
/// because more than one person can have the right to open a VM's screen.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Allow {
    pub clipboard: bool,
    pub files: bool,
    /// The hook adds the port for it. This program has no part in it.
    pub folder: bool,
    /// The same port as for the folder.
    pub printer: bool,
}

impl Allow {
    /// Reads a list such as `clipboard,files`.
    pub fn from(list: &str) -> Result<Self> {
        let mut allow = Self::default();
        for word in list.split(',').filter(|w| !w.is_empty()) {
            match word {
                "clipboard" => allow.clipboard = true,
                "files" => allow.files = true,
                "folder" => allow.folder = true,
                "printer" => allow.printer = true,
                other => bail!("nobody can allow {other}"),
            }
        }
        Ok(allow)
    }
}

/// Serves until the VM is gone.
pub async fn run(
    bus: &str,
    socket: PathBuf,
    keys: Keys,
    port: Option<PathBuf>,
    files: Option<PathBuf>,
    allow: Allow,
) -> Result<()> {
    // First, because the guest says only once what it copied.
    let agent = port
        .map(|port| Agent::start(port, allow.clipboard, files.filter(|_| allow.files)))
        .transpose()?;
    let bus = zbus::connection::Builder::address(bus)
        .build()
        .await
        .context("connect to the VM's D-Bus")?;
    info!("waiting for QEMU");
    Display::lookup(&bus, true, None).await?;
    let vm = Display::new::<()>(&bus, None).await?;

    let listener =
        agent::listen(&socket).with_context(|| format!("listen on {}", socket.display()))?;
    // Beside the screen. A connection to it hears how long nobody typed.
    let idle = socket.with_file_name("idle.sock");
    let idle = agent::listen(&idle).with_context(|| format!("listen on {}", idle.display()))?;
    println!("ready");

    // Once for all sessions: QEMU takes one listener, and keeps it.
    let sound = SoundHandler::connect(&vm, &keys)
        .await
        .map_err(|e| info!("no sound: {e:#}"))
        .ok();
    // One for all sessions, so a new viewer does not start the time anew.
    let last = LastInput::default();
    let guest = Guest {
        vm: &vm,
        keys: &keys,
        agent: agent.as_ref(),
        sound: sound.as_ref(),
        allow,
        last: &last,
    };

    let mut gone = vm.inner_proxy().receive_owner_changed().await?;
    tokio::select! {
        _ = gone.next() => { info!("the VM is gone"); Ok(()) }
        r = accept(guest, &listener) => r,
        r = tell_idle(idle, last.clone()) => r,
    }
}

/// Says to each connection for how long no key and no pointer was used, in
/// milliseconds. The word in front is the version of the answer.
async fn tell_idle(listener: UnixListener, last: LastInput) -> Result<()> {
    loop {
        let mut asks = listener.accept().await?.0;
        let answer = format!("idle-v1 {}\n", last.idle().as_millis());
        if let Err(e) = asks.write_all(answer.as_bytes()).await {
            warn!("could not tell the idle time: {e}");
        }
    }
}

/// What a session needs of the VM.
#[derive(Clone, Copy)]
struct Guest<'a> {
    vm: &'a Display<'static>,
    keys: &'a Keys,
    agent: Option<&'a Agent>,
    sound: Option<&'a SoundHandler>,
    allow: Allow,
    last: &'a LastInput,
}

/// One viewer at a time. A new one takes the place of the one before, so a
/// connection that the network lost does not keep people out.
async fn accept(guest: Guest<'_>, listener: &UnixListener) -> Result<()> {
    let tls = acceptor()?;
    let mut next = listener.accept().await?.0;
    loop {
        tokio::select! {
            r = session(guest, tls.clone(), next) => {
                if let Err(e) = r { warn!("a session ended: {e:#}"); }
                next = listener.accept().await?.0;
            }
            newer = listener.accept() => next = newer?.0,
        }
    }
}

async fn session(guest: Guest<'_>, tls: TlsAcceptor, stream: UnixStream) -> Result<()> {
    let Guest {
        vm,
        keys,
        agent,
        sound,
        allow,
        last,
    } = guest;
    let clipboard = agent.filter(|_| allow.clipboard).map(Clipboard::new);
    let graphics = Graphics::default();
    let mut server = RdpServer::builder()
        // Never used: the stream comes from the socket.
        .with_addr(([127, 0, 0, 1], 0))
        // TLS only because RDP clients insist. The socket is the protection.
        .with_tls(tls)
        .with_input_handler(InputHandler::connect(vm, agent.cloned(), last.clone()).await?)
        .with_display_handler(DisplayHandler::connect(vm, graphics.clone(), keys.clone()).await?)
        .with_gfx_factory(Some(Box::new(graphics)))
        .with_cliprdr_factory(clipboard.map(|h| Box::new(h) as _))
        .with_sound_factory(sound.map(|h| Box::new(h.clone()) as _))
        .build();
    server.run_connection(stream).await?;
    Ok(())
}

/// A certificate for this run only.
fn acceptor() -> Result<TlsAcceptor> {
    let made = rcgen::generate_simple_self_signed(vec!["corral-display".into()])?;
    let key =
        PrivateKeyDer::try_from(made.signing_key.serialize_der()).map_err(anyhow::Error::msg)?;
    let provider = Arc::new(tokio_rustls::rustls::crypto::aws_lc_rs::default_provider());
    let config = ServerConfig::builder_with_provider(provider)
        .with_safe_default_protocol_versions()?
        .with_no_client_auth()
        .with_single_cert(vec![made.cert.der().clone()], key)?;
    Ok(TlsAcceptor::from(Arc::new(config)))
}

/// Joins the socket to this process's input and output, until one side ends.
///
/// QEMU takes one connection to a port, and lets a second one wait without a
/// word. So with `exclusive` a second one is refused, and the first hears
/// "ready" before anything else.
pub async fn connect(socket: PathBuf, exclusive: bool) -> Result<()> {
    let _held = match exclusive {
        true => Some(hold(&socket, Duration::from_secs(5)).await?),
        false => None,
    };
    let stream = UnixStream::connect(&socket)
        .await
        .with_context(|| format!("the display server is not on {}", socket.display()))?;
    let (mut from, mut to) = stream.into_split();
    let (mut stdin, mut stdout) = (tokio::io::stdin(), tokio::io::stdout());
    if exclusive {
        stdout.write_all(b"ready\n").await?;
        stdout.flush().await?;
    }
    tokio::select! {
        r = tokio::io::copy(&mut stdin, &mut to) => { r?; }
        r = tokio::io::copy(&mut from, &mut stdout) => { r?; stdout.flush().await?; }
    }
    // A read of stdin cannot be cancelled, and would keep the runtime alive.
    std::process::exit(0);
}

/// The lock is gone when this process is. The process of a share that just ended
/// may live a moment longer than the share, so this waits for it.
async fn hold(socket: &Path, patience: Duration) -> Result<std::fs::File> {
    let mut name = socket.as_os_str().to_owned();
    name.push(".lock");
    let file = std::fs::File::create(&name)?;
    let end = tokio::time::Instant::now() + patience;
    while file.try_lock().is_err() {
        if tokio::time::Instant::now() >= end {
            bail!("somebody shares a folder or a printer with this VM already");
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    Ok(file)
}

#[cfg(test)]
mod tests {
    use std::time::Duration;

    use super::{Allow, hold, tell_idle};
    use crate::input::LastInput;

    #[tokio::test]
    async fn one_folder_at_a_time() {
        let short = Duration::from_millis(200);
        let socket = std::env::temp_dir().join(format!("folder-{}", std::process::id()));
        let first = hold(&socket, short).await.unwrap();
        assert!(hold(&socket, short).await.is_err());
        // One that is about to end is no reason to refuse the next.
        tokio::spawn(async move {
            tokio::time::sleep(short).await;
            drop(first);
        });
        assert!(hold(&socket, Duration::from_secs(20)).await.is_ok());
        let _ = std::fs::remove_file(socket.with_extension("lock"));
    }

    #[tokio::test]
    async fn the_idle_time_is_told_without_the_key() {
        use tokio::io::AsyncReadExt;
        let socket = std::env::temp_dir().join(format!("idle-{}", std::process::id()));
        let listener = crate::agent::listen(&socket).unwrap();
        tokio::spawn(tell_idle(listener, LastInput::default()));
        for _ in 0..2 {
            let mut said = String::new();
            let mut ask = tokio::net::UnixStream::connect(&socket).await.unwrap();
            ask.read_to_string(&mut said).await.unwrap();
            let time = said
                .strip_prefix("idle-v1 ")
                .and_then(|s| s.strip_suffix('\n'));
            assert!(time.unwrap().parse::<u64>().unwrap() < 60_000, "{said:?}");
        }
        let _ = std::fs::remove_file(socket);
    }

    #[test]
    fn nothing_is_allowed_by_itself() {
        assert_eq!(Allow::from("").unwrap(), Allow::default());
        let files = Allow::from("files").unwrap();
        assert!(files.files && !files.clipboard);
        assert!(Allow::from("clipboard,everything").is_err());
    }
}

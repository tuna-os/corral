//! The RDP server on its socket, and the way to it.

use crate::clipboard::ClipboardHandler;
use crate::display::DisplayHandler;
use crate::graphics::Graphics;
use crate::input::InputHandler;
use crate::peer::Keys;
use crate::sound::SoundHandler;
use anyhow::{Context, Result};
use futures_util::StreamExt;
use ironrdp_server::RdpServer;
use qemu_display::Display;
use std::os::unix::fs::PermissionsExt;
use std::path::PathBuf;
use std::sync::Arc;
use tokio::io::AsyncWriteExt;
use tokio::net::{UnixListener, UnixStream};
use tokio_rustls::TlsAcceptor;
use tokio_rustls::rustls::{ServerConfig, pki_types::PrivateKeyDer};
use tracing::{info, warn};

/// Serves until the VM is gone.
pub async fn run(bus: &str, socket: PathBuf, keys: Keys) -> Result<()> {
    let bus = zbus::connection::Builder::address(bus)
        .build()
        .await
        .context("connect to the VM's D-Bus")?;
    info!("waiting for QEMU");
    Display::lookup(&bus, true, None).await?;
    let vm = Display::new::<()>(&bus, None).await?;

    // A socket that an earlier run left. A bind would fail on it.
    let _ = std::fs::remove_file(&socket);
    let listener =
        UnixListener::bind(&socket).with_context(|| format!("listen on {}", socket.display()))?;
    std::fs::set_permissions(&socket, std::fs::Permissions::from_mode(0o600))?;
    println!("ready");

    let mut gone = vm.inner_proxy().receive_owner_changed().await?;
    tokio::select! {
        _ = gone.next() => { info!("the VM is gone"); Ok(()) }
        r = accept(&vm, &listener, &keys) => r,
    }
}

/// One viewer at a time. A new one takes the place of the one before, so a
/// connection that the network lost does not keep people out.
async fn accept(vm: &Display<'static>, listener: &UnixListener, keys: &Keys) -> Result<()> {
    let tls = acceptor()?;
    let mut next = listener.accept().await?.0;
    loop {
        tokio::select! {
            r = session(vm, tls.clone(), next, keys) => {
                if let Err(e) = r { warn!("a session ended: {e:#}"); }
                next = listener.accept().await?.0;
            }
            newer = listener.accept() => next = newer?.0,
        }
    }
}

async fn session(
    vm: &Display<'static>,
    tls: TlsAcceptor,
    stream: UnixStream,
    keys: &Keys,
) -> Result<()> {
    let clipboard = ClipboardHandler::connect(vm)
        .await
        .map_err(|e| info!("no clipboard: {e:#}"))
        .ok();
    let sound = SoundHandler::connect(vm, keys)
        .await
        .map_err(|e| info!("no sound: {e:#}"))
        .ok();
    let graphics = Graphics::default();
    let mut server = RdpServer::builder()
        // Never used: the stream comes from the socket.
        .with_addr(([127, 0, 0, 1], 0))
        // TLS only because RDP clients insist. The socket is the protection.
        .with_tls(tls)
        .with_input_handler(InputHandler::connect(vm).await?)
        .with_display_handler(DisplayHandler::connect(vm, graphics.clone(), keys.clone()).await?)
        .with_gfx_factory(Some(Box::new(graphics)))
        .with_cliprdr_factory(clipboard.map(|h| Box::new(h) as _))
        .with_sound_factory(sound.map(|h| Box::new(h) as _))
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
pub async fn connect(socket: PathBuf) -> Result<()> {
    let stream = UnixStream::connect(&socket)
        .await
        .with_context(|| format!("the display server is not on {}", socket.display()))?;
    let (mut from, mut to) = stream.into_split();
    let (mut stdin, mut stdout) = (tokio::io::stdin(), tokio::io::stdout());
    tokio::select! {
        r = tokio::io::copy(&mut stdin, &mut to) => { r?; }
        r = tokio::io::copy(&mut from, &mut stdout) => { r?; stdout.flush().await?; }
    }
    // A read of stdin cannot be cancelled, and would keep the runtime alive.
    std::process::exit(0);
}

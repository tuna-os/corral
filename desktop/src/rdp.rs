//! Remote Desktop (RDP) to a guest. IronRDP does the protocol. This file does
//! the connection, the guest's certificate, the keys and the picture.
//!
//! Corral's server passes bytes on and nothing more. TLS starts here and ends
//! in the guest, so the server sees neither the password nor the session.
//! Guests sign their own certificates, so no authority can vouch for one. A
//! person accepts a certificate once, and only that one works after that. No
//! password leaves this computer before the certificate is accepted.

use crate::layouts::{Layout, Stroke};
use crate::vnc::{Act, Copied, Screen, acts};
use crate::wire::{self, Outgoing, Socket};
use corral_h264::H264Decoder;
use ironrdp::cliprdr::backend::CliprdrBackend;
use ironrdp::cliprdr::pdu::{
    ClipboardFormat, ClipboardFormatId, ClipboardGeneralCapabilityFlags, FileContentsRequest,
    FileContentsResponse, FormatDataRequest, FormatDataResponse, LockDataId, OwnedFormatDataResponse,
};
use ironrdp::cliprdr::{CliprdrClient, CliprdrSvcMessages};
use ironrdp::connector::sspi::network_client::NetworkClient;
use ironrdp::connector::{
    self, ClientConnector, ConnectionResult, ConnectorError, ConnectorErrorKind, Credentials, DesktopSize,
    Sequence as _, connection_activation::ConnectionActivationState, sspi,
};
use ironrdp::core::MonotonicInstant;
use ironrdp::displaycontrol::{client::DisplayControlClient, pdu::MonitorLayoutEntry};
use ironrdp::dvc::DrdynvcClient;
use ironrdp::graphics::image_processing::PixelFormat;
use ironrdp::input::{Database, MouseButton, MousePosition, Operation, Scancode, WheelRotations};
use ironrdp::pdu::input::fast_path::FastPathInputEvent;
use ironrdp::pdu::rdp::capability_sets::{MajorPlatformType, RailSupportLevel, client_codecs_capabilities};
use ironrdp::pdu::rdp::client_info::{PerformanceFlags, TimezoneInfo};
use ironrdp::pdu::rdp::headers::{ShareDataPdu, decode_share_data};
use ironrdp::pdu::{Action, gcc, mcs, nego::NegoRequestData};
use ironrdp::rdpdr::{Rdpdr, RdpdrBackend};
use ironrdp::session::image::DecodedImage;
use ironrdp::session::{ActiveStage, ActiveStageBuilder, ActiveStageOutput, SessionResult};
use ironrdp::svc::{SvcProcessor as _, SvcProcessorMessages};
use ironrdp_blocking::Framed;
use ironrdp_cliprdr_format::bitmap::{dib_to_png, dibv5_to_png, png_to_cf_dib};
use ironrdp_egfx::client::{GraphicsPipelineClient, GraphicsPipelineHandler};
use rustls::client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier};
use rustls::crypto::{CryptoProvider, verify_tls12_signature, verify_tls13_signature};
use rustls::pki_types::{CertificateDer, ServerName, UnixTime};
use rustls::{ClientConnection, DigitallySignedStruct, SignatureScheme, StreamOwned};
use sha2::{Digest, Sha256};
use std::collections::{HashMap, VecDeque};
use std::io::{self, Read, Write};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::mpsc::{Receiver, Sender, TryRecvError};
use std::time::{Duration, Instant};
use tungstenite::{Error, Message};
use x509_cert::der::Decode;

/// The guest must finish each step of the sign-in in this time.
const PATIENCE: Duration = Duration::from_secs(30);

#[derive(Clone, Default, PartialEq)]
pub struct Login {
    pub user: String,
    pub password: String,
    /// Play the guest's sound on this computer.
    pub sound: bool,
    /// A folder of this computer that the guest can read and change.
    pub folder: Option<PathBuf>,
    /// The guest's keyboard: a name from [`crate::layouts`]. With another name,
    /// the guest gets characters and not keys.
    pub keyboard: String,
}

/// A password never gets into a log or a test's message.
impl std::fmt::Debug for Login {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "Login({})", self.user)
    }
}

impl Login {
    /// `DOMAIN\user` in its two parts. `user@domain` goes to the guest as it is.
    fn parts(&self) -> (Option<String>, String) {
        match self.user.split_once('\\') {
            // `.\user` means an account of the guest itself.
            Some((d, u)) => (
                Some(d.to_string()).filter(|d| !d.is_empty() && d != "."),
                u.into(),
            ),
            None => (None, self.user.clone()),
        }
    }
}

#[derive(Clone)]
pub struct Target {
    pub url: String,
    pub token: Option<String>,
    pub guest: String,
    pub login: Login,
    /// The fingerprint of the certificate that a person accepted.
    pub trusted: Option<String>,
    /// Corral's own display beside the VM, not a server inside the guest. It has
    /// a new certificate for each start and takes no password: the way to it
    /// goes through Corral's server, which knows who asks.
    pub integrated: bool,
    pub size: (u16, u16),
    /// Set only when a person connects a smart card to this session.
    pub card: Option<Card>,
}

/// Makes the smart card device of one session. Only the GNOME app has one.
pub type Card = fn() -> Box<dyn RdpdrBackend>;

pub enum Event<'a> {
    /// The guest let the person in.
    Open,
    /// Parts of the picture changed: x, y, w, h.
    Picture(&'a DecodedImage, &'a [[usize; 4]]),
    /// The guest takes a new display size.
    CanResize,
    /// The guest's clipboard works.
    CanPaste,
    /// Someone copied something in the guest.
    Copied(Copied),
    Ended(End),
}

#[derive(Clone, Debug, PartialEq)]
pub enum End {
    /// Nobody has accepted this certificate. Nothing secret was sent.
    Certificate(String),
    /// The guest refused the name or the password.
    Refused(String),
    Closed(String),
}

impl From<String> for End {
    fn from(s: String) -> Self {
        End::Closed(s)
    }
}

/// Opens a connection. `on` runs on the connection's thread.
pub fn connect(target: Target, on: impl FnMut(Event) -> Result<(), String> + Send + 'static) -> Outgoing {
    let (out, rx) = Outgoing::new();
    std::thread::spawn(move || {
        let mut on = on;
        // A guest's own server never sends H.264: see `settings`.
        let h264 = target.integrated.then(corral_h264::decoder).flatten();
        let end = run(target, h264, Orders { rx, first: None }, &mut on);
        let _ = on(Event::Ended(end));
    });
    out
}

/// What the console wants: keys, the pointer and more.
struct Orders {
    rx: Receiver<Vec<u8>>,
    /// Came while a connection was made.
    first: Option<Vec<u8>>,
}

impl Orders {
    fn next(&mut self) -> Result<Vec<u8>, TryRecvError> {
        self.first.take().map_or_else(|| self.rx.try_recv(), Ok)
    }

    /// The console is closed, and nobody waits for the picture.
    fn closed(&mut self) -> bool {
        if self.first.is_none() {
            match self.rx.try_recv() {
                Ok(b) => self.first = Some(b),
                Err(e) => return e == TryRecvError::Disconnected,
            }
        }
        false
    }
}

// ── The way to the guest ────────────────────────────────────────

/// The guest's RDP port as a stream of bytes, through Corral's server.
struct Pipe {
    ws: Socket,
    left: Vec<u8>,
    at: usize,
    /// Until then a read waits for bytes. Without it, a read soon gives up.
    until: Option<Instant>,
}

fn broken(e: Error) -> io::Error {
    match e {
        Error::Io(e) => e,
        e => io::Error::other(wire::describe(e)),
    }
}

impl Read for Pipe {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        while self.at == self.left.len() {
            match self.ws.read() {
                Ok(Message::Binary(b)) => (self.left, self.at) = (b.to_vec(), 0),
                Ok(Message::Close(_)) | Err(Error::ConnectionClosed | Error::AlreadyClosed) => return Ok(0),
                Ok(_) => {}
                Err(Error::Io(e)) if wire::is_quiet(&e) => match self.until {
                    Some(t) if Instant::now() < t => {}
                    // Not one of the quiet kinds, so that nothing takes it for a pause.
                    Some(_) => return Err(io::Error::other("The guest did not answer in time.")),
                    None => return Err(io::ErrorKind::WouldBlock.into()),
                },
                Err(e) => return Err(broken(e)),
            }
        }
        let n = buf.len().min(self.left.len() - self.at);
        buf[..n].copy_from_slice(&self.left[self.at..][..n]);
        self.at += n;
        Ok(n)
    }
}

impl Write for Pipe {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        self.ws
            .send(Message::Binary(buf.to_vec().into()))
            .map_err(broken)?;
        Ok(buf.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        self.ws.flush().map_err(broken)
    }
}

/// The encrypted stream, with a repair for guests that run xrdp.
struct Tls {
    inner: StreamOwned<ClientConnection, Pipe>,
    signing_in: bool,
}

impl Tls {
    /// Until then a read waits. `None` ends the sign-in, and a read soon gives up.
    fn wait_until(&mut self, t: Option<Instant>) {
        self.inner.sock.until = t;
    }
}

impl Read for Tls {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        let n = self.inner.read(buf)?;
        if self.signing_in {
            mend_license_key(&mut buf[..n]);
        }
        Ok(n)
    }
}

impl Write for Tls {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        self.inner.write(buf)
    }

    fn flush(&mut self) -> io::Result<()> {
        self.inner.flush()
    }
}

/// xrdp asks for a licence with a fixed RSA key of 511 bits, and IronRDP 0.19
/// refuses a key below 512. The key protects nothing: TLS is around it, and xrdp
/// does not read the answer. So this sets the highest bit of such a key. A
/// server that does use a key like this one could not sign in either way.
fn mend_license_key(b: &mut [u8]) {
    // MS-RDPBCGR 2.2.1.4.3.1.1.1: "RSA1", 72 bytes of key, 512 bits, two more numbers, the key.
    const HEAD: [u8; 12] = [b'R', b'S', b'A', b'1', 72, 0, 0, 0, 0, 2, 0, 0];
    if let Some(at) = b.windows(HEAD.len()).position(|w| w == HEAD)
        && let Some(top) = b.get_mut(at + 20 + 63)
    {
        *top |= 0x80;
    }
}

// ── The certificate ─────────────────────────────────────────────

/// Checks that the guest holds the key of the certificate that it shows. If
/// this is the right certificate is the question that [`handshake`] answers.
#[derive(Debug)]
struct HoldsItsKey(Arc<CryptoProvider>);

impl ServerCertVerifier for HoldsItsKey {
    fn verify_server_cert(
        &self,
        _: &CertificateDer<'_>,
        _: &[CertificateDer<'_>],
        _: &ServerName<'_>,
        _: &[u8],
        _: UnixTime,
    ) -> Result<ServerCertVerified, rustls::Error> {
        Ok(ServerCertVerified::assertion())
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        verify_tls12_signature(message, cert, dss, &self.0.signature_verification_algorithms)
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        verify_tls13_signature(message, cert, dss, &self.0.signature_verification_algorithms)
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        self.0.signature_verification_algorithms.supported_schemes()
    }
}

/// SHA-256 of a certificate, as Windows and OpenSSL write it.
pub fn fingerprint(der: &[u8]) -> String {
    let hex: Vec<String> = Sha256::digest(der).iter().map(|b| format!("{b:02X}")).collect();
    hex.join(":")
}

/// Starts TLS. Returns the stream and the guest's public key, or
/// [`End::Certificate`] if nobody accepted this certificate and it needs that.
fn handshake(pipe: Pipe, trusted: Option<&str>, integrated: bool) -> Result<(Tls, Vec<u8>), End> {
    let provider = Arc::new(rustls::crypto::aws_lc_rs::default_provider());
    let failed = |e: &dyn std::fmt::Display| End::Closed(format!("The guest's encryption failed: {e}"));
    let mut config = rustls::ClientConfig::builder_with_provider(provider.clone())
        .with_safe_default_protocol_versions()
        .map_err(|e| failed(&e))?
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(HoldsItsKey(provider)))
        .with_no_client_auth();
    // The guest's name in Corral means nothing to the guest.
    config.enable_sni = false;
    // CredSSP needs the certificate each time.
    config.resumption = rustls::client::Resumption::disabled();
    let name = ServerName::try_from("guest.invalid").map_err(|e| failed(&e))?;
    let conn = ClientConnection::new(Arc::new(config), name).map_err(|e| failed(&e))?;
    let mut tls = StreamOwned::new(conn, pipe);
    while tls.conn.is_handshaking() {
        tls.conn.complete_io(&mut tls.sock).map_err(|e| failed(&e))?;
    }
    let der = tls
        .conn
        .peer_certificates()
        .and_then(|c| c.first())
        .ok_or_else(|| failed(&"it has no certificate"))?;
    let print = fingerprint(der);
    if !integrated && trusted != Some(&print) {
        return Err(End::Certificate(print));
    }
    let cert = x509_cert::Certificate::from_der(der).map_err(|e| failed(&e))?;
    let key = cert
        .tbs_certificate()
        .subject_public_key_info()
        .subject_public_key
        .as_bytes()
        .ok_or_else(|| failed(&"its key is damaged"))?
        .to_vec();
    let tls = Tls {
        inner: tls,
        signing_in: true,
    };
    Ok((tls, key))
}

// ── The sign-in ─────────────────────────────────────────────────

/// Kerberos would ask a domain's server. This client has no way to one, so a
/// guest gets NTLM, which needs no third party.
struct NoNetwork;

impl NetworkClient for NoNetwork {
    fn send(&self, _: &sspi::generator::NetworkRequest) -> sspi::Result<Vec<u8>> {
        Err(sspi::Error::new(
            sspi::ErrorKind::NoAuthenticatingAuthority,
            "This client cannot reach a domain controller.",
        ))
    }
}

#[allow(deprecated)] // The library wants every field, also the old one.
fn settings(login: &Login, size: (u16, u16), integrated: bool) -> connector::Config {
    let (domain, username) = login.parts();
    connector::Config {
        desktop_size: DesktopSize {
            width: size.0,
            height: size.1,
        },
        monitor_layout: None,
        desktop_scale_factor: 0,
        desktop_physical_size: None,
        desktop_orientation: None,
        device_scale_factor: None,
        monitor_extended_layout: None,
        relative_mouse_input: false,
        enable_tls: true,
        // Without a password there is nothing to prove.
        enable_credssp: !integrated,
        enable_standard_rdp_security: false,
        credentials: Credentials::UsernamePassword {
            username,
            password: login.password.clone(),
        },
        domain,
        // A guest does not change the display's size for a client from before Windows XP.
        client_build: 22_621,
        client_name: "corral".into(),
        keyboard_type: gcc::KeyboardType::IBM_ENHANCED,
        keyboard_subtype: 0,
        keyboard_functional_keys_count: 12,
        keyboard_layout: Layout::named(&login.keyboard).map_or(0x409, |l| l.code),
        connection_type: gcc::ConnectionType::Lan,
        ime_file_name: String::new(),
        bitmap: Some(connector::BitmapConfig {
            lossy_compression: true,
            color_depth: 32,
            codecs: client_codecs_capabilities(&[]).unwrap_or_default(),
            drawing_orders: false,
        }),
        dig_product_id: String::new(),
        client_dir: String::new(),
        alternate_shell: String::new(),
        work_dir: String::new(),
        remote_application_mode: false,
        rail_support_level: RailSupportLevel::empty(),
        platform: if cfg!(windows) {
            MajorPlatformType::WINDOWS
        } else if cfg!(target_os = "macos") {
            MajorPlatformType::MACINTOSH
        } else {
            MajorPlatformType::UNIX
        },
        hardware_id: None,
        // The library would send the user name here, before TLS starts.
        request_data: Some(NegoRequestData::cookie("corral".into())),
        autologon: true,
        enable_audio_playback: false,
        enable_audio_capture: false,
        redirect_multiple_audio_devices: false,
        audio_playback_mode: Some(if cfg!(feature = "sound") && login.sound {
            connector::AudioPlaybackMode::Client
        } else {
            connector::AudioPlaybackMode::Disabled
        }),
        performance_flags: PerformanceFlags::default(),
        license_cache: None,
        timezone_info: TimezoneInfo::default(),
        dynamic_time_zone: None,
        // Each compressed message needs all the earlier ones, and `between` skips some.
        compression_type: None,
        // This computer's pointer shows where the guest's is.
        enable_server_pointer: false,
        pointer_software_rendering: false,
        multitransport_flags: None,
        // Copies of what is on screen already, and exact changes. Guests with
        // a server of their own keep the bitmaps, which are tested with them.
        support_dyn_vc_gfx_protocol: integrated,
        rdp_version: gcc::RdpVersion::V5_PLUS,
    }
}

fn explain(e: ConnectorError) -> End {
    match e.kind() {
        ConnectorErrorKind::AccessDenied => {
            End::Refused("The guest does not let this user sign in with Remote Desktop.".into())
        }
        ConnectorErrorKind::Credssp(e) => {
            let why = match e.error_type {
                sspi::ErrorKind::LogonDenied | sspi::ErrorKind::UnknownCredentials => String::new(),
                _ => format!(" ({})", e.description),
            };
            End::Refused(format!(
                "The guest did not accept the user name or the password.{why}"
            ))
        }
        ConnectorErrorKind::Negotiation(e) => {
            End::Closed(format!("The guest and this client share no way to sign in: {e}"))
        }
        _ => End::Closed(format!("The sign-in failed: {}", e.report())),
    }
}

/// Has nothing to add to what the library does.
struct Quiet;
impl GraphicsPipelineHandler for Quiet {}

/// The library's side of the connection, with a channel for each thing that a
/// person allowed.
fn connector(
    target: &Target,
    clip: Clip,
    h264: Option<Box<dyn H264Decoder>>,
) -> Result<ClientConnector, End> {
    let address = std::net::SocketAddr::from(([127, 0, 0, 1], 0));
    let mut dynamic =
        DrdynvcClient::new().with_dynamic_channel(DisplayControlClient::new(|_| Ok(Vec::new())));
    if target.integrated {
        // The library puts the picture together. It tells the server that this
        // client takes H.264 only if there is a decoder.
        dynamic = dynamic.with_dynamic_channel(GraphicsPipelineClient::new(Box::new(Quiet), h264));
    }
    let mut client = ClientConnector::new(settings(&target.login, target.size, target.integrated), address)
        .with_static_channel(dynamic);
    // Only the clipboard has a limit of its own.
    client.static_channels.set_max_message_size(MAX_MESSAGE);
    client.attach_static_channel(CliprdrClient::new(Box::new(clip)));
    #[cfg(feature = "sound")]
    if target.login.sound {
        let player = ironrdp_rdpsnd_native::cpal::RdpsndBackend::new();
        client.attach_static_channel(ironrdp::rdpsnd::client::Rdpsnd::new(Box::new(player)));
    }
    // Windows sends sound only to a client that also has the channel for devices.
    // Corral's own display has no card channel.
    let card = target.card.filter(|_| !target.integrated);
    if target.login.sound || target.login.folder.is_some() || card.is_some() {
        client.attach_static_channel(devices(target.login.folder.as_deref(), card)?);
    }
    Ok(client)
}

fn sign_in(
    target: &Target,
    orders: &mut Orders,
    clip: Clip,
    h264: Option<Box<dyn H264Decoder>>,
) -> Result<(ConnectionResult, Framed<Tls>), End> {
    let pipe = Pipe {
        ws: wire::open(&target.url, target.token.as_deref())?,
        left: Vec::new(),
        at: 0,
        until: Some(Instant::now() + PATIENCE),
    };
    let mut client = connector(target, clip, h264)?;
    let mut plain = Framed::new(pipe);
    let ready = ironrdp_blocking::connect_begin(&mut plain, &mut client).map_err(|e| match e.kind() {
        ConnectorErrorKind::Negotiation(_) => explain(e),
        _ => End::Closed(
            "The guest does not answer on its Remote Desktop port. Turn Remote Desktop on inside the guest."
                .into(),
        ),
    })?;
    let (pipe, early) = plain.into_inner();
    if !early.is_empty() {
        return Err(End::Closed("The guest sent data before it was asked to.".into()));
    }
    let (mut tls, key) = handshake(pipe, target.trusted.as_deref(), target.integrated)?;
    // Someone closed the console in the meantime, so the password stays here.
    if orders.closed() {
        return Err(End::Closed("Closed.".into()));
    }
    tls.wait_until(Some(Instant::now() + PATIENCE));
    let upgraded = ironrdp_blocking::mark_as_upgraded(ready, &mut client);
    let mut framed = Framed::new(tls);
    let outcome = ironrdp_blocking::connect_finalize(
        upgraded,
        client,
        &mut framed,
        &mut NoNetwork,
        target.guest.clone().into(),
        key,
        None,
    )
    .and_then(connector::ConnectionOutcome::into_connected)
    .map_err(explain)?;
    Ok((outcome, framed))
}

/// Keeps a clipboard message over [`MAX_MESSAGE`] from the library, which would
/// end the session for it. A guest can copy a picture that large.
struct TooLong {
    /// The clipboard's channel.
    channel: Option<u16>,
    /// The message that goes by answers a request of this client.
    reply: bool,
}

impl TooLong {
    /// What the guest sent, unless it is a part of such a message. Every part
    /// says how long the whole message is, and none of them is kept. At the end
    /// of an answer, the library hears that the guest could not give it.
    fn process(
        &mut self,
        stage: &mut ActiveStage,
        image: &mut DecodedImage,
        action: Action,
        frame: &[u8],
        at: Option<MonotonicInstant>,
    ) -> SessionResult<Vec<ActiveStageOutput>> {
        // The header of a channel: the length of the message and flags. The
        // client asks for no compression, so the message's own header is next.
        const FIRST: u32 = 1;
        const LAST: u32 = 2;
        const COMPRESSED: u32 = 0x0020_0000;
        let part = matches!(action, Action::X224)
            .then(|| mcs::decode_send_data_indication(frame).ok())
            .flatten()
            .filter(|d| Some(d.channel_id) == self.channel)
            .and_then(|d| d.user_data.split_first_chunk::<8>());
        if let Some((head, data)) = part {
            let [a, b, c, d, e, f, g, h] = *head;
            let length = u32::from_le_bytes([a, b, c, d]) as usize;
            let flags = u32::from_le_bytes([e, f, g, h]);
            if length > MAX_MESSAGE && flags & COMPRESSED == 0 {
                if flags & FIRST != 0 {
                    // CB_FORMAT_DATA_RESPONSE.
                    self.reply = data.starts_with(&[5, 0]);
                }
                if flags & LAST != 0
                    && std::mem::take(&mut self.reply)
                    && let Some(c) = stage.get_svc_processor_mut::<CliprdrClient>()
                {
                    // The same answer with CB_RESPONSE_FAIL and no data. The
                    // library sends nothing back for it.
                    let _ = c.process(&[5, 0, 2, 0, 0, 0, 0, 0]);
                }
                return Ok(Vec::new());
            }
        }
        stage.process(image, action, frame, at)
    }
}

// ── The session ─────────────────────────────────────────────────

fn lost(e: impl std::fmt::Display) -> End {
    End::Closed(format!("The connection was lost: {e}"))
}

struct Session<'a> {
    stage: ActiveStage,
    image: DecodedImage,
    framed: Framed<Tls>,
    on: &'a mut dyn FnMut(Event) -> Result<(), String>,
    clip: Receiver<Clipped>,
    /// What a person gave to the guest.
    offer: Option<Offer>,
    long: TooLong,
}

/// What a second connection needs from the first.
struct Rest {
    size: (u16, u16),
    offer: Option<Offer>,
}

/// Shows the guest until the end. If a picture does not decode, it connects
/// again without H.264, and the server then sends exact pictures only. The
/// console keeps the last picture in the meantime.
fn run(
    target: Target,
    h264: Option<Box<dyn H264Decoder>>,
    mut orders: Orders,
    on: &mut impl FnMut(Event) -> Result<(), String>,
) -> End {
    let again = h264.is_some().then(|| target.clone());
    match session(target, h264, &mut orders, None, on) {
        Err(end) => end,
        Ok(rest) => {
            let Some(target) = again else {
                return End::Closed("The picture of the guest is damaged.".into());
            };
            let target = Target {
                size: rest.size,
                ..target
            };
            match session(target, None, &mut orders, Some(rest), on) {
                Err(end) => end,
                Ok(_) => End::Closed("The picture of the guest is damaged.".into()),
            }
        }
    }
}

/// One connection. It ends with [`Rest`] if it needs another one without H.264.
fn session(
    target: Target,
    h264: Option<Box<dyn H264Decoder>>,
    orders: &mut Orders,
    rest: Option<Rest>,
    on: &mut impl FnMut(Event) -> Result<(), String>,
) -> Result<Rest, End> {
    let video = h264.is_some();
    let mut size = target.size;
    let (tell, clip) = std::sync::mpsc::channel();
    let (done, mut framed) = sign_in(&target, orders, Clip::new(tell), h264)?;
    let mut keys = Keys {
        // A guest's firmware takes keys, not letters. QEMU reads letters from
        // VNC as this keyboard too.
        layout: Layout::named(&target.login.keyboard)
            .or_else(|| target.integrated.then(|| Layout::named("us")).flatten()),
        ..Keys::default()
    };
    drop(target);
    let tls = framed.get_inner_mut().0;
    tls.wait_until(None);
    tls.signing_in = false;
    if rest.is_none() {
        on(Event::Open)?;
    }
    let again = done.activation_factory;
    let long = TooLong {
        channel: done.static_channels.get_channel_id_by_type::<CliprdrClient>(),
        reply: false,
    };
    let mut s = Session {
        image: picture(done.desktop_size),
        stage: ActiveStageBuilder {
            static_channels: done.static_channels,
            user_channel_id: done.user_channel_id,
            io_channel_id: done.io_channel_id,
            message_channel_id: done.message_channel_id,
            share_id: done.share_id,
            compression_type: done.compression_type,
            enable_server_pointer: done.enable_server_pointer,
            pointer_software_rendering: done.pointer_software_rendering,
        }
        .build(),
        framed,
        on,
        clip,
        offer: rest.and_then(|r| r.offer),
        long,
    };
    // Lock keys on this computer do not count in the guest.
    s.input(&[ironrdp::input::synchronize_event(false, true, false, false)])?;
    let mut can_resize = false;
    loop {
        loop {
            match orders.next() {
                Ok(bytes) => {
                    let mut events = Vec::new();
                    for act in acts(&bytes) {
                        match act {
                            Act::Size { w, h } => size = s.resize(w, h)?,
                            Act::Clipboard(text) => s.offer(Offer::Text(text))?,
                            Act::Picture(png) => s.offer(Offer::Picture(png))?,
                            act => events.extend(keys.act(act)),
                        }
                    }
                    s.input(&events)?;
                }
                Err(TryRecvError::Empty) => break,
                Err(TryRecvError::Disconnected) => {
                    // The guest keeps the session. The next sign-in finds it again.
                    let _ = s.input(&keys.db.release_all());
                    let pipe = &mut s.framed.get_inner_mut().0.inner.sock;
                    let _ = pipe.ws.close(None);
                    let _ = pipe.ws.flush();
                    return Err(End::Closed("Closed.".into()));
                }
            }
        }
        // The card service answers when it can, which a wait for a card makes late.
        if let Some(answers) = card_answers(&mut s.stage).map_err(lost)? {
            s.framed.write_all(&answers).map_err(lost)?;
        }
        let (action, frame) = match s.framed.read_pdu() {
            Ok(f) => f,
            Err(e) if wire::is_quiet(&e) => continue,
            Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => {
                return Err(End::Closed("The guest ended the session.".into()));
            }
            Err(e) => return Err(lost(e)),
        };
        let at = s.framed.last_read_at();
        let out = s
            .long
            .process(&mut s.stage, &mut s.image, action, &frame, at)
            .map_err(lost)?;
        if s.take(out)? {
            s.activate(&again)?;
            // The old picture has the old size.
            let all = [0, 0, s.image.width().into(), s.image.height().into()];
            (s.on)(Event::Picture(&s.image, &[all]))?;
        }
        if video && s.damaged() {
            let _ = s.input(&keys.db.release_all());
            return Ok(Rest { size, offer: s.offer });
        }
        s.clipboard()?;
        if !can_resize && s.stage.display_control_ready() == Some(true) {
            can_resize = true;
            (s.on)(Event::CanResize)?;
        }
    }
}

/// The answers of the device channel that are ready now, as one frame.
fn card_answers(stage: &mut ActiveStage) -> SessionResult<Option<Vec<u8>>> {
    let Some(devices) = stage.get_svc_processor_mut::<Rdpdr>() else {
        return Ok(None);
    };
    let answers = devices
        .poll_deferred_messages()
        .map_err(|e| ironrdp::session::custom_err!("device answers", e))?;
    if answers.is_empty() {
        return Ok(None);
    }
    let answers = SvcProcessorMessages::<Rdpdr>::new(answers);
    stage.process_svc_processor_messages(answers).map(Some)
}

fn picture(size: DesktopSize) -> DecodedImage {
    DecodedImage::new(PixelFormat::RgbA32, size.width, size.height)
}

impl Session<'_> {
    fn input(&mut self, events: &[FastPathInputEvent]) -> Result<(), End> {
        let out = self
            .stage
            .process_fastpath_input(&mut self.image, events)
            .map_err(lost)?;
        self.take(out).map(drop)
    }

    /// A part of the picture did not decode, so the console shows something old.
    fn damaged(&self) -> bool {
        self.stage
            .get_dvc::<GraphicsPipelineClient>()
            .is_some_and(|g| g.processor().dropped_updates() > 0)
    }

    fn resize(&mut self, w: u16, h: u16) -> Result<(u16, u16), End> {
        let (w, h) = MonitorLayoutEntry::adjust_display_size(w.into(), h.into());
        if let Some(m) = self.stage.encode_resize(w, h, None, None) {
            self.framed.write_all(&m.map_err(lost)?).map_err(lost)?;
        }
        Ok((w as u16, h as u16))
    }

    /// Tells the guest that this computer has something for it. The guest
    /// fetches it when someone pastes.
    fn offer(&mut self, offer: Offer) -> Result<(), End> {
        let list = [ClipboardFormat::new(offer.format())];
        self.offer = Some(offer);
        self.cliprdr(|c| c.initiate_copy(&list))
    }

    fn cliprdr(
        &mut self,
        f: impl FnOnce(
            &mut CliprdrClient,
        ) -> ironrdp::pdu::PduResult<CliprdrSvcMessages<ironrdp::cliprdr::Client>>,
    ) -> Result<(), End> {
        let Some(c) = self.stage.get_svc_processor_mut::<CliprdrClient>() else {
            return Ok(());
        };
        let messages = f(c).map_err(lost)?;
        let frame = self
            .stage
            .process_svc_processor_messages(messages)
            .map_err(lost)?;
        self.framed.write_all(&frame).map_err(lost)
    }

    /// Answers what the guest asked about the clipboard.
    fn clipboard(&mut self) -> Result<(), End> {
        while let Ok(c) = self.clip.try_recv() {
            match c {
                // The first list is part of the start. It says that there is nothing.
                Clipped::Start => self.cliprdr(|c| c.initiate_copy(&[]))?,
                Clipped::Ready => {
                    if let Some(t) = self.offer.take() {
                        self.offer(t)?;
                    }
                    (self.on)(Event::CanPaste)?;
                }
                Clipped::New(format) => self.cliprdr(|c| c.initiate_paste(format))?,
                Clipped::Copied(c) => (self.on)(Event::Copied(c))?,
                Clipped::Asked(format) => {
                    let answer = answer(self.offer.as_ref(), format);
                    self.cliprdr(|c| c.submit_format_data(answer))?;
                }
            }
        }
        Ok(())
    }

    /// Carries out what the protocol asks for. `true` means that the guest
    /// starts its display again, for example with a new size.
    fn take(&mut self, out: Vec<ActiveStageOutput>) -> Result<bool, End> {
        let mut again = false;
        let mut rects = Vec::new();
        for o in out {
            match o {
                ActiveStageOutput::ResponseFrame(f) => self.framed.write_all(&f).map_err(lost)?,
                ActiveStageOutput::GraphicsUpdate(r) => rects.push([
                    r.left.into(),
                    r.top.into(),
                    (r.right + 1).saturating_sub(r.left).into(),
                    (r.bottom + 1).saturating_sub(r.top).into(),
                ]),
                ActiveStageOutput::DeactivateAll => again = true,
                ActiveStageOutput::Terminate(why) => {
                    return Err(End::Closed(format!("The guest ended the session: {why}.")));
                }
                ActiveStageOutput::ServerRedirection(_) => {
                    return Err(End::Closed(
                        "The guest sent this client to another computer. It does not follow.".into(),
                    ));
                }
                _ => {}
            }
        }
        if !rects.is_empty() {
            (self.on)(Event::Picture(&self.image, &rects))?;
        }
        Ok(again)
    }

    fn activate(
        &mut self,
        factory: &connector::connection_activation::ConnectionActivationFactory,
    ) -> Result<(), End> {
        let mut steps = factory.create();
        let mut buf = ironrdp::core::WriteBuf::new();
        self.framed
            .get_inner_mut()
            .0
            .wait_until(Some(Instant::now() + PATIENCE));
        loop {
            buf.clear();
            let written = match steps.next_pdu_hint() {
                Some(hint) => {
                    let pdu = self.framed.read_by_hint(hint).map_err(lost)?;
                    match between(&pdu, steps.io_channel_id()) {
                        Between::Step => {}
                        Between::Skip => continue,
                        Between::Channel => {
                            let at = self.framed.last_read_at();
                            let out =
                                self.long
                                    .process(&mut self.stage, &mut self.image, Action::X224, &pdu, at);
                            self.take(out.map_err(lost)?)?;
                            continue;
                        }
                    }
                    steps.step(&pdu, self.framed.last_read_at(), &mut buf)
                }
                None => steps.step_no_input(&mut buf),
            }
            .map_err(|e| lost(e.report()))?;
            if let Some(n) = written.size() {
                self.framed.write_all(&buf[..n]).map_err(lost)?;
            }
            if let ConnectionActivationState::Finalized {
                desktop_size,
                share_id,
                static_channel_chunk_size,
                enable_server_pointer,
                pointer_software_rendering,
                refresh_rect_support,
                suppress_output_support,
                ..
            } = steps.connection_activation_state()
            {
                self.image = picture(desktop_size);
                let ok = self.stage.reactivate(
                    steps.io_channel_id(),
                    steps.user_channel_id(),
                    share_id,
                    enable_server_pointer,
                    pointer_software_rendering,
                    static_channel_chunk_size,
                );
                if !ok {
                    return Err(lost("the guest changed its display in a way that does not work"));
                }
                self.framed.get_inner_mut().0.wait_until(None);
                // What the guest painted in the meantime is lost, so it paints again.
                let DesktopSize { width, height } = desktop_size;
                let again = self
                    .stage
                    .request_full_redraw(width, height, refresh_rect_support, suppress_output_support)
                    .map_err(lost)?;
                for frame in again {
                    self.framed.write_all(&frame).map_err(lost)?;
                }
                return Ok(());
            }
        }
    }
}

/// What to do with a message that comes while the display starts again.
#[derive(Debug, PartialEq)]
enum Between {
    /// It belongs to the restart.
    Step,
    /// It paints. xrdp does not stop painting, and the library calls that an error.
    Skip,
    /// It is for another channel, such as the one that changes the size.
    Channel,
}

fn between(pdu: &[u8], io_channel: u16) -> Between {
    let Ok(m) = mcs::decode_send_data_indication(pdu) else {
        return Between::Step;
    };
    if m.channel_id != io_channel {
        return Between::Channel;
    }
    match decode_share_data(m).map(|m| m.pdu) {
        Ok(
            ShareDataPdu::Update(_)
            | ShareDataPdu::Pointer(_)
            | ShareDataPdu::PlaySound(_)
            | ShareDataPdu::SetKeyboardIndicators(_)
            | ShareDataPdu::SetKeyboardImeStatus(_)
            | ShareDataPdu::SaveSessionInfo(_),
        ) => Between::Skip,
        _ => Between::Step,
    }
}

/// Copies a new part of the guest's picture to the one that the console shows.
pub fn copy(screen: &mut Screen, image: &DecodedImage, rects: &[[usize; 4]]) -> Result<(), String> {
    screen.copy_from(image.width().into(), image.height().into(), image.data(), rects)
}

// ── The clipboard and folders ───────────────────────────────────

/// The largest message that the guest can send on one channel, such as its
/// clipboard, because the library reads all of it into memory. A larger one ends
/// the session, but the clipboard's are dropped before: see [`TooLong`].
const MAX_MESSAGE: usize = 64 << 20;

/// What the clipboard channel wants from the session.
#[derive(Debug)]
enum Clipped {
    Start,
    Ready,
    /// The guest has something new, in this format.
    New(ClipboardFormatId),
    /// What this computer can take of what the guest copied.
    Copied(Copied),
    /// Someone pastes in the guest.
    Asked(ClipboardFormatId),
}

/// What a person gave to the guest.
enum Offer {
    Text(String),
    /// A PNG.
    Picture(Vec<u8>),
}

impl Offer {
    fn format(&self) -> ClipboardFormatId {
        match self {
            Offer::Text(_) => ClipboardFormatId::CF_UNICODETEXT,
            Offer::Picture(_) => ClipboardFormatId::CF_DIB,
        }
    }
}

/// What the guest gets when it asks for `format`.
fn answer(offer: Option<&Offer>, format: ClipboardFormatId) -> OwnedFormatDataResponse {
    let made = offer.filter(|o| o.format() == format).and_then(|o| match o {
        Offer::Text(t) => Some(OwnedFormatDataResponse::new_unicode_string(
            &t.replace("\r\n", "\n").replace('\n', "\r\n"),
        )),
        Offer::Picture(png) => png_to_cf_dib(png).ok().map(OwnedFormatDataResponse::new_data),
    });
    made.unwrap_or_else(OwnedFormatDataResponse::new_error)
}

/// The most that this client asks for before the guest answers.
const MAX_ASKED: usize = 8;

/// The largest picture that the clipboard of this computer takes, as a PNG.
const MAX_PNG: usize = 32 << 20;

/// Text and pictures. The guest learns nothing about this computer's clipboard
/// until a person sends it.
#[derive(Debug)]
struct Clip {
    tell: Sender<Clipped>,
    /// The formats that this client asked for. The guest answers in this order,
    /// and an answer does not name its format. `None` is for a copy that the
    /// guest has replaced since.
    asked: VecDeque<Option<ClipboardFormatId>>,
    /// [`MAX_PNG`], or less in a test.
    max_png: usize,
}

ironrdp::core::impl_as_any!(Clip);

impl Clip {
    fn new(tell: Sender<Clipped>) -> Self {
        let asked = VecDeque::new();
        let max_png = MAX_PNG;
        Clip { tell, asked, max_png }
    }

    fn tell(&self, c: Clipped) {
        let _ = self.tell.send(c);
    }
}

impl CliprdrBackend for Clip {
    fn max_message_size(&self) -> Option<usize> {
        Some(MAX_MESSAGE)
    }
    fn temporary_directory(&self) -> &str {
        ""
    }
    fn client_capabilities(&self) -> ClipboardGeneralCapabilityFlags {
        ClipboardGeneralCapabilityFlags::empty()
    }
    fn on_ready(&mut self) {
        self.tell(Clipped::Ready);
    }
    fn on_request_format_list(&mut self) {
        self.tell(Clipped::Start);
    }
    fn on_process_negotiated_capabilities(&mut self, _: ClipboardGeneralCapabilityFlags) {}
    fn on_remote_copy(&mut self, formats: &[ClipboardFormat]) {
        // The guest's last copy is history now. If the new one does not arrive,
        // this computer must not offer the old one in its place.
        self.asked.iter_mut().for_each(|a| *a = None);
        self.tell(Clipped::Copied(Copied::Nothing));
        // Text first. CF_DIB before CF_DIBV5: Windows makes one from the other,
        // and a CF_DIBV5 made so can be clear all over.
        let known = [
            ClipboardFormatId::CF_UNICODETEXT,
            ClipboardFormatId::CF_DIB,
            ClipboardFormatId::CF_DIBV5,
        ];
        let best = known.into_iter().find(|k| formats.iter().any(|f| f.id() == *k));
        if let Some(format) = best.filter(|_| self.asked.len() < MAX_ASKED) {
            self.asked.push_back(Some(format));
            self.tell(Clipped::New(format));
        }
    }
    fn on_format_data_request(&mut self, request: FormatDataRequest) {
        self.tell(Clipped::Asked(request.format));
    }
    fn on_format_data_response(&mut self, response: FormatDataResponse<'_>) {
        let Some(Some(format)) = self.asked.pop_front() else {
            return;
        };
        if response.is_error() {
            return;
        }
        // A picture that is broken or too large is dropped. The library checks
        // its width and height before it makes room for the pixels.
        let png = match format {
            ClipboardFormatId::CF_DIB => dib_to_png(response.data()),
            ClipboardFormatId::CF_DIBV5 => dibv5_to_png(response.data()),
            _ => {
                if let Ok(t) = response.to_unicode_string() {
                    self.tell(Clipped::Copied(Copied::Text(t.replace("\r\n", "\n"))));
                }
                return;
            }
        };
        if let Some(png) = png.ok().filter(|p| p.len() <= self.max_png) {
            self.tell(Clipped::Copied(Copied::Picture(png)));
        }
    }
    fn on_file_contents_request(&mut self, _: FileContentsRequest) {}
    fn on_file_contents_response(&mut self, _: FileContentsResponse<'_>) {}
    fn on_lock(&mut self, _: LockDataId) {}
    fn on_unlock(&mut self, _: LockDataId) {}
}

/// This build can give a guest a folder.
pub const FOLDERS: bool = cfg!(any(target_os = "linux", target_os = "macos"));

/// The folder that a person typed, if a guest may have it. The guest can change
/// and delete everything in it, so this refuses a home folder and what is above.
pub fn shareable(typed: &str, home: Option<&Path>) -> Result<PathBuf, String> {
    let path = match (typed.strip_prefix("~/"), home) {
        (Some(rest), Some(home)) => home.join(rest),
        _ => PathBuf::from(typed),
    };
    if !path.is_absolute() {
        return Err("Type the whole path of the folder, from the start.".into());
    }
    let path = path
        .canonicalize()
        .map_err(|e| format!("This folder does not open: {e}"))?;
    if !path.is_dir() {
        return Err("This is not a folder.".into());
    }
    let home = home.and_then(|h| h.canonicalize().ok());
    if path.parent().is_none() || home.is_some_and(|h| h.starts_with(&path)) {
        return Err("The guest could change all your files. Choose a folder inside your home folder.".into());
    }
    Ok(path)
}

/// The channel for devices, with a smart card, one folder or nothing. The
/// library opens no link and no mount in the folder, so the guest cannot leave
/// it.
///
/// IronRDP logs each card call, APDU included, at `debug` level. Neither app
/// installs a logger, so those go nowhere. Keep it so, or filter them out.
fn devices(folder: Option<&Path>, card: Option<Card>) -> Result<ironrdp::rdpdr::Rdpdr, End> {
    use ironrdp::rdpdr::{NoopRdpdrBackend, Rdpdr};

    // The one client with a card shares no folder over this channel.
    if let Some(card) = card {
        return Ok(Rdpdr::new(card(), "corral".into()).with_smartcard(1));
    }
    #[cfg(any(target_os = "linux", target_os = "macos"))]
    if let Some(folder) = folder {
        let path = folder
            .to_str()
            .ok_or_else(|| End::Closed("The folder's name has characters that do not work here.".into()))?;
        let name = folder
            .file_name()
            .map_or("folder".into(), |n| n.to_string_lossy());
        let files = files::Folder::new(path);
        return Ok(Rdpdr::new(Box::new(files), "corral".into()).with_drives(Some(vec![(1, name.into())])));
    }
    let _ = folder;
    Ok(Rdpdr::new(Box::new(NoopRdpdrBackend), "corral".into()))
}

/// The library's folder, with one more kind of list. It answers only the kind
/// that Windows asks for, and xrdp asks for a shorter one with the same facts.
#[cfg(any(target_os = "linux", target_os = "macos"))]
mod files {
    use ironrdp::core::ReadCursor;
    use ironrdp::pdu::{PduResult, decode_err, encode_err};
    use ironrdp::rdpdr::RdpdrBackend;
    use ironrdp::rdpdr::pdu::RdpdrPdu;
    use ironrdp::rdpdr::pdu::efs::{
        ClientDriveQueryDirectoryResponse, CreateDisposition, CreateOptions, DesiredAccess,
        DeviceControlRequest, DeviceCreateRequest, DeviceIoRequest, DeviceIoResponse, FileAttributes,
        FileDirectoryInformation, FileInformationClass, FileInformationClassLevel, MajorFunction,
        MinorFunction, NtStatus, ServerDeviceAnnounceResponse, ServerDriveIoRequest, SharedAccess,
    };
    use ironrdp::rdpdr::pdu::esc::{ScardCall, ScardIoCtlCode};
    use ironrdp::svc::SvcMessage;
    use ironrdp_rdpdr_native::backend::NixRdpdrBackend;

    #[derive(Debug)]
    pub struct Folder(NixRdpdrBackend);

    impl Folder {
        pub fn new(path: &str) -> Self {
            let mut all = NixRdpdrBackend::new(path.into());
            // xrdp never closes a file with the number 0, and then a deleted file
            // stays until the end of the session. An open uses up a number even
            // when it fails, and this one leads out of the folder.
            let _ = all.handle_drive_io_request(ServerDriveIoRequest::ServerCreateDriveRequest(
                DeviceCreateRequest {
                    device_io_request: DeviceIoRequest {
                        device_id: 1,
                        file_id: 0,
                        completion_id: 0,
                        major_function: MajorFunction::Create,
                        minor_function: MinorFunction::from(0),
                    },
                    desired_access: DesiredAccess::empty(),
                    allocation_size: 0,
                    file_attributes: FileAttributes::empty(),
                    shared_access: SharedAccess::empty(),
                    create_disposition: CreateDisposition::FILE_OPEN,
                    create_options: CreateOptions::empty(),
                    path: "\\..".into(),
                },
            ));
            Self(all)
        }
    }

    ironrdp::core::impl_as_any!(Folder);

    impl RdpdrBackend for Folder {
        fn max_filesystem_message_size(&self) -> Option<usize> {
            self.0.max_filesystem_message_size()
        }

        fn reset(&mut self) -> PduResult<()> {
            self.0.reset()
        }

        fn remove_drive(&mut self, id: u32) -> PduResult<Vec<SvcMessage>> {
            self.0.remove_drive(id)
        }

        fn handle_server_device_announce_response(
            &mut self,
            r: ServerDeviceAnnounceResponse,
        ) -> PduResult<()> {
            self.0.handle_server_device_announce_response(r)
        }

        fn handle_scard_call(
            &mut self,
            r: DeviceControlRequest<ScardIoCtlCode>,
            c: ScardCall,
        ) -> PduResult<Vec<SvcMessage>> {
            self.0.handle_scard_call(r, c)
        }

        fn handle_drive_io_request(&mut self, mut r: ServerDriveIoRequest) -> PduResult<Vec<SvcMessage>> {
            match &mut r {
                // xrdp writes `/hello.txt`. No name can have a slash, and the
                // library checks each part of the path after this. xrdp also
                // deletes files without asking for that right when it opens them.
                // Any guest can ask for it, so this gives xrdp nothing extra.
                ServerDriveIoRequest::ServerCreateDriveRequest(q) if q.path.starts_with('/') => {
                    q.path = q.path.replace('/', "\\");
                    q.desired_access |= DesiredAccess::DELETE;
                }
                ServerDriveIoRequest::ServerDriveSetInformationRequest(q) => {
                    if let FileInformationClass::Rename(to) = &mut q.set_buffer {
                        to.file_name = to.file_name.replace('/', "\\");
                    }
                }
                _ => {}
            }
            let ServerDriveIoRequest::ServerDriveQueryDirectoryRequest(q) = &mut r else {
                return self.0.handle_drive_io_request(r);
            };
            if q.file_info_class_lvl != FileInformationClassLevel::FILE_DIRECTORY_INFORMATION {
                return self.0.handle_drive_io_request(r);
            }
            q.file_info_class_lvl = FileInformationClassLevel::FILE_BOTH_DIRECTORY_INFORMATION;
            let io = q.device_io_request.clone();
            let answers = self.0.handle_drive_io_request(r)?;
            answers.into_iter().map(|a| shorter(a, &io)).collect()
        }
    }

    fn shorter(answer: SvcMessage, io: &DeviceIoRequest) -> PduResult<SvcMessage> {
        // A header of 4 bytes, then the device, the request and the status.
        const LENGTH: usize = 16;
        let bytes = answer.encode_unframed_pdu().map_err(|e| encode_err!(e))?;
        let Some(rest) = bytes.get(LENGTH..).filter(|b| b.len() > 4 && b[..4] != [0; 4]) else {
            return Ok(answer); // An error, or the end of the list.
        };
        let reply = || DeviceIoResponse::new(io.clone(), NtStatus::SUCCESS);
        let long = ClientDriveQueryDirectoryResponse::decode_for_class(
            FileInformationClassLevel::FILE_BOTH_DIRECTORY_INFORMATION,
            reply(),
            &mut ReadCursor::new(rest),
        )
        .map_err(|e| decode_err!(e))?;
        let Some(FileInformationClass::BothDirectory(f)) = long.buffer else {
            return Ok(answer);
        };
        let short = FileDirectoryInformation::new(
            f.creation_time,
            f.last_access_time,
            f.last_write_time,
            f.change_time,
            f.end_of_file,
            f.file_attributes,
            f.file_name,
        );
        Ok(
            RdpdrPdu::ClientDriveQueryDirectoryResponse(ClientDriveQueryDirectoryResponse {
                device_io_reply: reply(),
                buffer: Some(FileInformationClass::Directory(short)),
            })
            .into(),
        )
    }
}

// ── Keys and the pointer ────────────────────────────────────────

const SHIFTS: [Scancode; 2] = [Scancode::from_u8(false, 0x2a), Scancode::from_u8(false, 0x36)];
const ALT_GR: Scancode = Scancode::from_u8(true, 0x38);

/// The key for a symbol that is not a character. Caps Lock and Num Lock are
/// missing on purpose: the characters that arrive here already count them.
fn named_key(sym: u32) -> Option<Scancode> {
    let (extended, code) = match sym {
        0xff08 => (false, 0x0e),
        0xff09 => (false, 0x0f),
        0xff0d => (false, 0x1c),
        0xff14 => (false, 0x46),
        0xff1b => (false, 0x01),
        0xff50 => (true, 0x47),
        0xff51 => (true, 0x4b),
        0xff52 => (true, 0x48),
        0xff53 => (true, 0x4d),
        0xff54 => (true, 0x50),
        0xff55 => (true, 0x49),
        0xff56 => (true, 0x51),
        0xff57 => (true, 0x4f),
        0xff61 => (true, 0x37),
        0xff63 => (true, 0x52),
        0xff67 => (true, 0x5d),
        0xffbe..=0xffc7 => (false, 0x3b + (sym - 0xffbe) as u8),
        0xffc8 => (false, 0x57),
        0xffc9 => (false, 0x58),
        0xffca..=0xffd4 => (false, 0x64 + (sym - 0xffca) as u8),
        0xffe1 => (false, 0x2a),
        0xffe2 => (false, 0x36),
        0xffe3 => (false, 0x1d),
        0xffe4 => (true, 0x1d),
        0xffe9 => (false, 0x38),
        // AltGr (0xfe03) is missing: the character that it makes arrives here as
        // itself, and `press` adds the AltGr that the guest's keyboard needs.
        0xffea => (true, 0x38),
        0xffeb => (true, 0x5b),
        0xffec => (true, 0x5c),
        0xffff => (true, 0x53),
        _ => return None,
    };
    Some(Scancode::from_u8(extended, code))
}

/// Turns X11 key symbols and pointer states into RDP input.
#[derive(Default)]
pub(crate) struct Keys {
    db: Database,
    /// What went down for each symbol, so the same thing comes up.
    down: HashMap<u32, Operation>,
    buttons: u8,
    /// See [`Login::keyboard`].
    pub(crate) layout: Option<&'static Layout>,
}

impl Keys {
    pub(crate) fn act(&mut self, act: Act) -> Vec<FastPathInputEvent> {
        let ops = match act {
            Act::Key { sym, down: true } => self.press(sym),
            Act::Key { sym, down: false } => self.down.remove(&sym).into_iter().collect(),
            Act::Pointer { buttons, x, y } => self.pointer(buttons, x, y),
            Act::Size { .. } | Act::Clipboard(_) | Act::Picture(_) => Vec::new(),
        };
        self.db.apply(ops).into_vec()
    }

    fn press(&mut self, sym: u32) -> Vec<Operation> {
        let mut ops = Vec::new();
        if let Some(code) = named_key(sym) {
            self.down.insert(sym, Operation::KeyReleased(code));
            return vec![Operation::KeyPressed(code)];
        }
        let point = match sym {
            0x20..=0xff => sym,
            0x0100_0000..=0x0110_ffff => sym & 0x00ff_ffff,
            _ => return ops,
        };
        let Some(c) = char::from_u32(point) else {
            return ops;
        };
        let held = |c: &Scancode| self.db.is_key_pressed(*c);
        let mut commands: Vec<Scancode> = [0xffe3, 0xffe4, 0xffe9, 0xffea, 0xffeb, 0xffec]
            .into_iter()
            .filter_map(named_key)
            .filter(held)
            .collect();
        // Windows reports AltGr as these two keys. They make a character here,
        // and a shortcut in the guest.
        let alt_gr: Vec<Scancode> = [0xffe3, 0xffea].into_iter().filter_map(named_key).collect();
        if commands == alt_gr {
            ops.extend(commands.drain(..).map(Operation::KeyReleased));
        }
        let command = !commands.is_empty();
        // A shortcut needs a key, also when text goes as characters.
        let layout = self
            .layout
            .or(Layout::named("us").filter(|_| command || c == ' '));
        let Some(Stroke { key, level, dead }) = layout.and_then(|l| l.stroke(c)) else {
            // The guest's keyboard has no key for it, so the character goes as it is.
            self.down.insert(sym, Operation::UnicodeKeyReleased(c));
            ops.push(Operation::UnicodeKeyPressed(c));
            return ops;
        };
        let code = Scancode::from_u8(false, key);
        self.down.insert(sym, Operation::KeyReleased(code));
        // A shortcut is about the key. Text is about the character, and this
        // computer's keyboard can have it on a key with another Shift.
        if command {
            ops.push(Operation::KeyPressed(code));
            return ops;
        }
        let shifts: Vec<Scancode> = SHIFTS.into_iter().filter(held).collect();
        let (lift, hold): (&[_], _) = match level {
            1 if shifts.is_empty() => (&[], Some(SHIFTS[0])),
            1 => (&[], None),
            2 => (&shifts, Some(ALT_GR)),
            _ => (&shifts, None),
        };
        ops.extend(lift.iter().map(|s| Operation::KeyReleased(*s)));
        ops.extend(hold.map(Operation::KeyPressed));
        ops.push(Operation::KeyPressed(code));
        if dead {
            ops.push(Operation::KeyReleased(code));
        }
        ops.extend(hold.map(Operation::KeyReleased));
        if dead {
            let space = Scancode::from_u8(false, 0x39);
            ops.extend([Operation::KeyPressed(space), Operation::KeyReleased(space)]);
        }
        ops.extend(lift.iter().map(|s| Operation::KeyPressed(*s)));
        ops
    }

    fn pointer(&mut self, buttons: u8, x: u16, y: u16) -> Vec<Operation> {
        let mut ops = vec![Operation::MouseMove(MousePosition { x, y })];
        let changed = buttons ^ std::mem::replace(&mut self.buttons, buttons);
        for (bit, b) in [
            (1, MouseButton::Left),
            (2, MouseButton::Middle),
            (4, MouseButton::Right),
        ] {
            if changed & bit != 0 {
                ops.push(if buttons & bit != 0 {
                    Operation::MouseButtonPressed(b)
                } else {
                    Operation::MouseButtonReleased(b)
                });
            }
        }
        // RFB has a button for each direction of the wheel. One press is one notch.
        for (bit, is_vertical, rotation_units) in [
            (8, true, 120),
            (16, true, -120),
            (32, false, -120),
            (64, false, 120),
        ] {
            if changed & buttons & bit != 0 {
                ops.push(Operation::WheelRotations(WheelRotations {
                    is_vertical,
                    rotation_units,
                }));
            }
        }
        ops
    }
}

#[cfg(test)]
#[path = "rdp_video_tests.rs"]
mod video_tests;

#[cfg(test)]
mod tests {
    use super::*;
    use crate::vnc;
    use ironrdp::pdu::input::fast_path::KeyboardFlags;
    use ironrdp::pdu::x224::X224;
    use ironrdp::svc::StaticChannelSet;

    fn keys(layout: &str) -> Keys {
        Keys {
            layout: Layout::named(layout),
            ..Keys::default()
        }
    }

    fn typed(k: &mut Keys, sym: u32, down: bool) -> Vec<(u8, bool)> {
        k.act(Act::Key { sym, down })
            .into_iter()
            .map(|e| match e {
                FastPathInputEvent::KeyboardEvent(f, code) => (code, !f.contains(KeyboardFlags::RELEASE)),
                e => panic!("not a key: {e:?}"),
            })
            .collect()
    }

    #[test]
    fn a_character_brings_the_shift_it_needs() {
        let mut k = keys("us");
        assert_eq!(typed(&mut k, 'a' as u32, true), [(0x1e, true)]);
        assert_eq!(typed(&mut k, 'a' as u32, false), [(0x1e, false)]);
        // Caps Lock on this computer: a capital letter without Shift.
        assert_eq!(
            typed(&mut k, 'A' as u32, true),
            [(0x2a, true), (0x1e, true), (0x2a, false)]
        );
        assert_eq!(typed(&mut k, 'A' as u32, false), [(0x1e, false)]);
        // With Shift down, a German keyboard types a slash on the key for 7.
        assert_eq!(typed(&mut k, 0xffe1, true), [(0x2a, true)]);
        assert_eq!(
            typed(&mut k, '/' as u32, true),
            [(0x2a, false), (0x35, true), (0x2a, true)]
        );
        assert_eq!(typed(&mut k, '/' as u32, false), [(0x35, false)]);
        assert_eq!(typed(&mut k, 'B' as u32, true), [(0x30, true)]);
    }

    #[test]
    fn a_shortcut_is_only_its_keys() {
        let mut k = keys("us");
        typed(&mut k, 0xffe3, true);
        assert_eq!(typed(&mut k, 'C' as u32, true), [(0x2e, true)]);
        assert_eq!(typed(&mut k, 0xffff, true), [(0x53, true)]);
        assert!(!k.db.release_all().is_empty());
    }

    #[test]
    fn a_character_without_a_key_goes_as_text() {
        let mut k = keys("us");
        for (sym, unit) in [(0xe9, 0xe9), (0x0100_0436, 0x436)] {
            for down in [true, false] {
                let got = k.act(Act::Key { sym, down });
                let flags = if down {
                    KeyboardFlags::empty()
                } else {
                    KeyboardFlags::RELEASE
                };
                assert_eq!(got, [FastPathInputEvent::UnicodeKeyboardEvent(flags, unit)]);
            }
        }
    }

    #[test]
    fn alt_gr_makes_a_character_and_no_shortcut() {
        let mut k = keys("us");
        // X11 has a key symbol for AltGr.
        assert!(typed(&mut k, 0xfe03, true).is_empty());
        assert_eq!(
            typed(&mut k, '@' as u32, true),
            [(0x2a, true), (0x03, true), (0x2a, false)]
        );
        // Windows reports left Ctrl and right Alt.
        let mut k = keys("us");
        typed(&mut k, 0xffe3, true);
        typed(&mut k, 0xffea, true);
        assert_eq!(
            typed(&mut k, '\\' as u32, true),
            [(0x1d, false), (0x38, false), (0x2b, true)]
        );
    }

    #[test]
    fn a_character_uses_the_keys_of_the_guests_keyboard() {
        let mut k = keys("de");
        assert_eq!(
            typed(&mut k, '@' as u32, true),
            [(0x38, true), (0x10, true), (0x38, false)]
        );
        assert_eq!(typed(&mut k, '@' as u32, false), [(0x10, false)]);
        // Undo is on the key with a Z on it, which is another one than in the US.
        typed(&mut k, 0xffe3, true);
        assert_eq!(typed(&mut k, 'z' as u32, true), [(0x15, true)]);
        // This key makes nothing until Space comes.
        let mut k = keys("de");
        assert_eq!(
            typed(&mut k, '^' as u32, true),
            [(0x29, true), (0x29, false), (0x39, true), (0x39, false)]
        );
        assert!(typed(&mut k, '^' as u32, false).is_empty());
    }

    #[test]
    fn a_guest_with_its_own_layout_gets_characters_but_still_shortcuts() {
        let mut k = Keys {
            layout: None,
            ..Keys::default()
        };
        let z = k.act(Act::Key {
            sym: 'z' as u32,
            down: true,
        });
        assert_eq!(
            z,
            [FastPathInputEvent::UnicodeKeyboardEvent(
                KeyboardFlags::empty(),
                'z' as u16
            )]
        );
        typed(&mut k, 0xffe3, true);
        assert_eq!(typed(&mut k, 'c' as u32, true), [(0x2e, true)]);
    }

    #[test]
    fn a_guest_never_gets_a_whole_home_folder() {
        let home = std::env::temp_dir().join(format!("corral-share-{}", std::process::id()));
        std::fs::create_dir_all(home.join("give")).unwrap();
        std::fs::write(home.join("file"), "").unwrap();
        let share = |p: &str| shareable(p, Some(&home));
        let home_text = home.to_str().unwrap();
        assert!(share("~/give").unwrap().ends_with("give"));
        for no in ["/", "~/", "~/give/..", home_text, "give", "~/file", "~/missing"] {
            assert!(share(no).is_err(), "{no}");
        }
        assert!(share(home.parent().unwrap().to_str().unwrap()).is_err());
        std::fs::remove_dir_all(&home).unwrap();
    }

    #[test]
    fn the_guest_learns_about_the_clipboard_only_from_a_person() {
        let (tx, rx) = std::sync::mpsc::channel();
        let mut c = Clip::new(tx);
        c.on_request_format_list();
        assert!(matches!(rx.try_recv(), Ok(Clipped::Start)));
        c.on_remote_copy(&[ClipboardFormat::new(ClipboardFormatId::CF_UNICODETEXT)]);
        assert_eq!(asked(&rx), Some(ClipboardFormatId::CF_UNICODETEXT));
        c.on_format_data_response(FormatDataResponse::new_unicode_string("a\r\nü"));
        assert_eq!(copied(&rx), Some(Copied::Text("a\nü".into())));
        let mut bytes = vnc::clipboard("grüße");
        bytes.extend(vnc::key(0x61, true));
        assert_eq!(
            acts(&bytes),
            [
                Act::Clipboard("grüße".into()),
                Act::Key {
                    sym: 0x61,
                    down: true
                }
            ]
        );
    }

    /// The format that the backend asks for now, after it forgot the last copy.
    fn asked(rx: &Receiver<Clipped>) -> Option<ClipboardFormatId> {
        assert_eq!(copied(rx), Some(Copied::Nothing));
        match rx.try_recv() {
            Ok(Clipped::New(format)) => Some(format),
            _ => None,
        }
    }

    fn copied(rx: &Receiver<Clipped>) -> Option<Copied> {
        match rx.try_recv() {
            Ok(Clipped::Copied(c)) => Some(c),
            Ok(other) => panic!("{other:?}"),
            Err(_) => None,
        }
    }

    /// A red and a half-clear blue pixel, one above the other.
    const PIXELS: [u8; 8] = [255, 0, 0, 255, 0, 0, 255, 128];

    fn png() -> Vec<u8> {
        rune::ClipboardImage::from_rgba(1, 2, &PIXELS)
            .unwrap()
            .png()
            .to_vec()
    }

    #[test]
    fn a_picture_of_the_guest_comes_over_as_png() {
        let (tx, rx) = std::sync::mpsc::channel();
        let mut c = Clip::new(tx);
        let dib = ironrdp_cliprdr_format::bitmap::png_to_cf_dib(&png()).unwrap();
        let v5 = ironrdp_cliprdr_format::bitmap::png_to_cf_dibv5(&png()).unwrap();
        for (format, data) in [
            (ClipboardFormatId::CF_DIB, dib),
            (ClipboardFormatId::CF_DIBV5, v5),
        ] {
            c.on_remote_copy(&[ClipboardFormat::new(format)]);
            assert_eq!(asked(&rx), Some(format));
            c.on_format_data_response(FormatDataResponse::new_data(data));
            let Some(Copied::Picture(made)) = copied(&rx) else {
                panic!("no picture for {format:?}");
            };
            let image = rune::ClipboardImage::from_png(made).unwrap();
            assert_eq!(image.size(), (1, 2));
        }
        // Text wins over a picture of the same thing, and CF_DIB over CF_DIBV5.
        let both = [ClipboardFormatId::CF_DIB, ClipboardFormatId::CF_UNICODETEXT];
        c.on_remote_copy(&both.map(ClipboardFormat::new));
        assert_eq!(asked(&rx), Some(ClipboardFormatId::CF_UNICODETEXT));
        let both = [ClipboardFormatId::CF_DIBV5, ClipboardFormatId::CF_DIB];
        c.on_remote_copy(&both.map(ClipboardFormat::new));
        assert_eq!(asked(&rx), Some(ClipboardFormatId::CF_DIB));
    }

    #[test]
    fn a_broken_or_huge_picture_of_the_guest_is_dropped() {
        let (tx, rx) = std::sync::mpsc::channel();
        let mut c = Clip::new(tx);
        let good = ironrdp_cliprdr_format::bitmap::png_to_cf_dib(&png()).unwrap();
        // Width and height are at bytes 4 and 8 of the header.
        let sized = |w: i32, h: i32| {
            let mut d = good.clone();
            d[4..8].copy_from_slice(&w.to_le_bytes());
            d[8..12].copy_from_slice(&h.to_le_bytes());
            d[20..24].fill(0); // No declared number of bytes.
            d
        };
        let bad = [
            Vec::new(),
            vec![1; 50],
            good[..good.len() - 1].to_vec(),
            sized(10_000, 10_000),
            sized(i32::MAX, i32::MAX),
            sized(1, i32::MIN),
            sized(-1, 1),
            sized(0, 0),
        ];
        for data in bad {
            for format in [ClipboardFormatId::CF_DIB, ClipboardFormatId::CF_DIBV5] {
                c.on_remote_copy(&[ClipboardFormat::new(format)]);
                assert_eq!(asked(&rx), Some(format));
                c.on_format_data_response(FormatDataResponse::new_data(data.clone()));
                assert!(rx.try_recv().is_err(), "{} bytes", data.len());
            }
        }
        // An answer that nobody asked for does nothing.
        c.on_format_data_response(FormatDataResponse::new_data(good));
        assert!(rx.try_recv().is_err());
    }

    #[test]
    fn a_picture_over_the_limit_of_this_computer_is_dropped() {
        let (tx, rx) = std::sync::mpsc::channel();
        let mut c = Clip::new(tx);
        assert_eq!(c.max_png, MAX_PNG);
        let dib = ironrdp_cliprdr_format::bitmap::png_to_cf_dib(&png()).unwrap();
        let length = ironrdp_cliprdr_format::bitmap::dib_to_png(&dib).unwrap().len();
        for (limit, fits) in [(length, true), (length - 1, false)] {
            c.max_png = limit;
            c.on_remote_copy(&[ClipboardFormat::new(ClipboardFormatId::CF_DIB)]);
            assert_eq!(asked(&rx), Some(ClipboardFormatId::CF_DIB));
            c.on_format_data_response(FormatDataResponse::new_data(dib.clone()));
            assert_eq!(copied(&rx).is_some(), fits);
        }
    }

    #[test]
    fn a_late_answer_for_an_old_copy_is_dropped() {
        let (tx, rx) = std::sync::mpsc::channel();
        let mut c = Clip::new(tx);
        let text = [ClipboardFormat::new(ClipboardFormatId::CF_UNICODETEXT)];
        for _ in 0..2 {
            c.on_remote_copy(&text);
            assert!(asked(&rx).is_some());
        }
        c.on_format_data_response(FormatDataResponse::new_unicode_string("old"));
        assert_eq!(copied(&rx), None);
        c.on_format_data_response(FormatDataResponse::new_unicode_string("new"));
        assert_eq!(copied(&rx), Some(Copied::Text("new".into())));
        // Something that this client cannot take also ends the old copy.
        c.on_remote_copy(&[]);
        assert_eq!(copied(&rx), Some(Copied::Nothing));
    }

    #[test]
    fn a_guest_cannot_make_this_client_ask_without_end() {
        let (tx, rx) = std::sync::mpsc::channel();
        let mut c = Clip::new(tx);
        for _ in 0..1000 {
            c.on_remote_copy(&[ClipboardFormat::new(ClipboardFormatId::CF_DIB)]);
        }
        let asked = rx.try_iter().filter(|c| matches!(c, Clipped::New(_)));
        assert_eq!(asked.count(), MAX_ASKED);
    }

    #[test]
    fn a_picture_of_this_computer_is_offered_and_answered_as_a_dib() {
        let bytes = vnc::picture(&png());
        let [Act::Picture(sent)] = &acts(&bytes)[..] else {
            panic!("no picture");
        };
        assert_eq!(sent, &png());
        assert!(acts(&bytes[..bytes.len() - 1]).is_empty());
        let offer = Offer::Picture(sent.clone());
        assert_eq!(offer.format(), ClipboardFormatId::CF_DIB);
        let answer = answer(Some(&offer), ClipboardFormatId::CF_DIB);
        assert!(!answer.is_error());
        let back = ironrdp_cliprdr_format::bitmap::dib_to_png(answer.data()).unwrap();
        assert_eq!(rune::ClipboardImage::from_png(back).unwrap().size(), (1, 2));
        let text = Offer::Text("a\nb".into());
        assert_eq!(text.format(), ClipboardFormatId::CF_UNICODETEXT);
        assert!(super::answer(Some(&text), ClipboardFormatId::CF_DIB).is_error());
        assert!(super::answer(Some(&offer), ClipboardFormatId::CF_UNICODETEXT).is_error());
        assert!(super::answer(Some(&Offer::Picture(vec![1; 50])), ClipboardFormatId::CF_DIB).is_error());
        assert!(super::answer(None, ClipboardFormatId::CF_DIB).is_error());
    }

    #[test]
    fn an_oversized_picture_of_the_guest_does_not_end_the_session() {
        const CHANNEL: u16 = 1004;
        let (tx, rx) = std::sync::mpsc::channel();
        let mut channels = StaticChannelSet::new();
        channels.insert(CliprdrClient::new(Box::new(Clip::new(tx))));
        channels.attach_channel_id(std::any::TypeId::of::<CliprdrClient>(), CHANNEL);
        let mut stage = ActiveStageBuilder {
            static_channels: channels,
            user_channel_id: 1002,
            io_channel_id: 1003,
            message_channel_id: None,
            share_id: 0,
            compression_type: None,
            enable_server_pointer: false,
            pointer_software_rendering: false,
        }
        .build();
        let mut image = picture(DesktopSize { width: 4, height: 4 });
        let mut long = TooLong {
            channel: Some(CHANNEL),
            reply: false,
        };
        // One part of a message: its whole length, flags and some bytes.
        let mut guest = |stage: &mut ActiveStage, length: usize, flags: u32, data: &[u8]| {
            let part = [&(length as u32).to_le_bytes()[..], &flags.to_le_bytes(), data].concat();
            let message = mcs::SendDataIndication {
                initiator_id: 1002,
                channel_id: CHANNEL,
                user_data: part.into(),
            };
            let frame = ironrdp::core::encode_vec(&X224(message)).unwrap();
            let at = None;
            long.process(stage, &mut image, Action::X224, &frame, at).unwrap();
        };
        let paste = |stage: &mut ActiveStage, format| {
            let c = stage.get_svc_processor_mut::<CliprdrClient>().unwrap();
            drop(c.initiate_paste(format).unwrap());
        };
        // The guest is ready, takes the first list and copies a picture.
        guest(&mut stage, 8, 3, &[1, 0, 0, 0, 0, 0, 0, 0]);
        assert!(matches!(rx.try_recv(), Ok(Clipped::Start)));
        let c = stage.get_svc_processor_mut::<CliprdrClient>().unwrap();
        drop(c.initiate_copy(&[]).unwrap());
        guest(&mut stage, 8, 3, &[3, 0, 1, 0, 0, 0, 0, 0]);
        assert!(matches!(rx.try_recv(), Ok(Clipped::Ready)));
        paste(&mut stage, ClipboardFormatId::CF_DIB);
        let c = stage.get_svc_processor_mut::<CliprdrClient>().unwrap();
        let backend = c.downcast_backend_mut::<Clip>().unwrap();
        backend.on_remote_copy(&[ClipboardFormat::new(ClipboardFormatId::CF_DIB)]);
        assert_eq!(asked(&rx), Some(ClipboardFormatId::CF_DIB));

        // The answer is a 6000x4000 photo, here in three parts.
        let long_one = MAX_MESSAGE + 1;
        guest(&mut stage, long_one, 1, &[5, 0, 1, 0, 0, 0, 0, 5]);
        guest(&mut stage, long_one, 0, &[0; 100]);
        guest(&mut stage, long_one, 2, &[0; 100]);

        // The channel works, and the next answer is for the next request.
        let backend = stage
            .get_svc_processor_mut::<CliprdrClient>()
            .and_then(|c| c.downcast_backend_mut::<Clip>())
            .unwrap();
        assert!(backend.asked.is_empty());
        backend.on_remote_copy(&[ClipboardFormat::new(ClipboardFormatId::CF_UNICODETEXT)]);
        assert_eq!(asked(&rx), Some(ClipboardFormatId::CF_UNICODETEXT));
        paste(&mut stage, ClipboardFormatId::CF_UNICODETEXT);
        guest(&mut stage, 12, 3, &[5, 0, 1, 0, 4, 0, 0, 0, b'a', 0, 0, 0]);
        assert_eq!(copied(&rx), Some(Copied::Text("a".into())));
    }

    #[test]
    fn no_channel_takes_a_message_without_end() {
        let target = Target {
            url: String::new(),
            token: None,
            guest: String::new(),
            login: Login {
                sound: true,
                folder: FOLDERS.then_some(std::env::temp_dir()),
                ..Login::default()
            },
            trusted: None,
            integrated: false,
            size: (800, 600),
            card: None,
        };
        let mut client = connector(&target, Clip::new(std::sync::mpsc::channel().0), None).unwrap();
        assert_eq!(
            client.static_channels.len(),
            3 + usize::from(cfg!(feature = "sound"))
        );
        // The first part of a longer message: its whole length, a flag and some bytes.
        let part = |length: usize| [&(length as u32).to_le_bytes()[..], &[1, 0, 0, 0], &[0; 100]].concat();
        for (_, channel, _) in client.static_channels.iter_mut() {
            let name = channel.channel_name();
            assert!(channel.process(&part(MAX_MESSAGE + 1)).is_err(), "{name:?}");
            assert!(channel.process(&part(MAX_MESSAGE)).is_ok(), "{name:?}");
        }
    }

    /// A card device that has one answer ready.
    #[derive(Debug, Default)]
    struct Late(Vec<ironrdp::svc::SvcMessage>);

    ironrdp::core::impl_as_any!(Late);

    impl RdpdrBackend for Late {
        fn handle_scard_call(
            &mut self,
            _: ironrdp::rdpdr::pdu::efs::DeviceControlRequest<ironrdp::rdpdr::pdu::esc::ScardIoCtlCode>,
            _: ironrdp::rdpdr::pdu::esc::ScardCall,
        ) -> ironrdp::pdu::PduResult<Vec<ironrdp::svc::SvcMessage>> {
            Ok(Vec::new())
        }
        fn poll_deferred_messages(&mut self) -> ironrdp::pdu::PduResult<Vec<ironrdp::svc::SvcMessage>> {
            Ok(std::mem::take(&mut self.0))
        }
        fn handle_server_device_announce_response(
            &mut self,
            _: ironrdp::rdpdr::pdu::efs::ServerDeviceAnnounceResponse,
        ) -> ironrdp::pdu::PduResult<()> {
            Ok(())
        }
        fn handle_drive_io_request(
            &mut self,
            _: ironrdp::rdpdr::pdu::efs::ServerDriveIoRequest,
        ) -> ironrdp::pdu::PduResult<Vec<ironrdp::svc::SvcMessage>> {
            Ok(Vec::new())
        }
    }

    #[test]
    fn an_answer_that_comes_late_goes_to_the_guest() {
        let late = Late(vec![ironrdp::svc::SvcMessage::from(vec![0xC5_u8; 4])]);
        let mut channels = ironrdp::svc::StaticChannelSet::new();
        channels.insert(Rdpdr::new(Box::new(late), "corral".into()));
        channels.attach_channel_id(std::any::TypeId::of::<Rdpdr>(), 1005);
        let mut stage = ActiveStageBuilder {
            static_channels: channels,
            user_channel_id: 1002,
            io_channel_id: 1003,
            message_channel_id: None,
            share_id: 0,
            compression_type: None,
            enable_server_pointer: false,
            pointer_software_rendering: false,
        }
        .build();
        let frame = card_answers(&mut stage).unwrap().expect("a frame for the guest");
        assert!(frame.windows(4).any(|w| w == [0xC5; 4]), "{frame:?}");
        assert!(card_answers(&mut stage).unwrap().is_none(), "it goes once");
    }

    #[test]
    fn a_card_joins_only_a_session_of_the_guests_own_server() {
        static MADE: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
        fn card() -> Box<dyn RdpdrBackend> {
            MADE.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
            Box::new(Late::default())
        }
        let channels = |card: Option<Card>, integrated| {
            let target = Target {
                url: String::new(),
                token: None,
                guest: String::new(),
                login: Login::default(),
                trusted: None,
                integrated,
                size: (800, 600),
                card,
            };
            let clip = Clip::new(std::sync::mpsc::channel().0);
            connector(&target, clip, None).unwrap().static_channels.len()
        };
        let without = channels(None, false);
        assert_eq!(channels(Some(card), false), without + 1);
        assert_eq!(MADE.load(std::sync::atomic::Ordering::SeqCst), 1);
        assert_eq!(channels(Some(card), true), channels(None, true));
        assert_eq!(MADE.load(std::sync::atomic::Ordering::SeqCst), 1);
    }

    #[test]
    fn the_pointer_moves_before_it_presses_and_a_wheel_step_is_one_notch() {
        let mut k = keys("us");
        let down = k.act(Act::Pointer {
            buttons: 1,
            x: 10,
            y: 20,
        });
        assert_eq!(down.len(), 2);
        let turn = |k: &mut Keys, buttons| {
            k.act(Act::Pointer {
                buttons,
                x: 10,
                y: 20,
            })
        };
        let up = turn(&mut k, 1 | 16);
        let [FastPathInputEvent::MouseEvent(m)] = &up[..] else {
            panic!("{up:?}")
        };
        assert_eq!(m.number_of_wheel_rotation_units, -120);
        assert!(turn(&mut k, 1).is_empty(), "the end of a step turns nothing");
        assert_eq!(turn(&mut k, 0).len(), 1);
    }

    #[test]
    fn a_guest_can_paint_while_its_display_starts_again() {
        use ironrdp::pdu::rdp::finalization_messages::FontPdu;
        let message = |pdu| {
            let mut data = ironrdp::core::WriteBuf::new();
            // As the guest sends it: an indication, and not a request.
            ironrdp::pdu::rdp::headers::encode_share_data(1002, 1003, 7, pdu, &mut data).unwrap();
            let mut bytes = data.filled().to_vec();
            assert_eq!(bytes[7] >> 2, 25, "SendDataRequest");
            bytes[7] = 26 << 2;
            bytes
        };
        assert_eq!(
            between(&message(ShareDataPdu::Pointer(vec![0; 8])), 1003),
            Between::Skip
        );
        let font = message(ShareDataPdu::FontMap(FontPdu::default()));
        assert_eq!(between(&font, 1003), Between::Step);
        assert_eq!(between(&font, 1004), Between::Channel);
    }

    #[test]
    fn only_a_licence_key_that_is_too_short_changes() {
        let mut m = b"....RSA1\x48\0\0\0\0\x02\0\0\x3f\0\0\0\x01\0\x01\0".to_vec();
        m.extend([0x41; 72]);
        let before = m.clone();
        mend_license_key(&mut m);
        let changed: Vec<usize> = (0..m.len()).filter(|i| m[*i] != before[*i]).collect();
        assert_eq!(changed, [4 + 20 + 63]);
        assert_eq!(m[changed[0]], 0xc1);
        let mut cut = before[..60].to_vec();
        mend_license_key(&mut cut);
        assert_eq!(cut, before[..60], "a part of a message stays as it is");
    }

    #[test]
    fn a_domain_is_part_of_the_name_or_not() {
        let parts = |user: &str| {
            Login {
                user: user.into(),
                password: String::new(),
                ..Login::default()
            }
            .parts()
        };
        assert_eq!(parts("CORP\\ann"), (Some("CORP".into()), "ann".into()));
        assert_eq!(parts(".\\ann"), (None, "ann".into()));
        assert_eq!(parts("ann@corp.example"), (None, "ann@corp.example".into()));
    }

    #[test]
    fn a_password_is_not_in_what_gets_printed() {
        let l = Login {
            user: "ann".into(),
            password: "hunter2".into(),
            ..Login::default()
        };
        assert!(!format!("{l:?}").contains("hunter2"));
    }

    /// Needs Corral's display, so it does not run with the others:
    /// `RDP_URL=ws://… cargo test real_display -- --ignored --nocapture`
    /// `RDP_PASTE=…` copies a text into the guest, and `RDP_SOUND=1` plays its sound.
    #[test]
    #[ignore = "needs a VM with the integrated display"]
    fn real_display() {
        let target = Target {
            url: std::env::var("RDP_URL").unwrap(),
            token: None,
            guest: "vm".into(),
            login: Login {
                sound: std::env::var("RDP_SOUND").is_ok(),
                ..Login::default()
            },
            trusted: None,
            integrated: true,
            size: (1000, 700),
            card: None,
        };
        let screen = Arc::new(std::sync::Mutex::new((Screen::default(), 0)));
        let theirs = screen.clone();
        let (tx, rx) = std::sync::mpsc::channel();
        let out = connect(target, move |e| {
            match e {
                Event::Open => println!("open"),
                Event::CanResize => println!("can resize"),
                Event::CanPaste => println!("can paste"),
                Event::Copied(Copied::Picture(p)) => {
                    println!("the guest copied a picture of {} bytes", p.len())
                }
                Event::Copied(c) => println!("the guest copied {c:?}"),
                Event::Picture(i, r) => {
                    let mut s = theirs.lock().unwrap();
                    s.1 += 1;
                    copy(&mut s.0, i, r)?;
                }
                Event::Ended(e) => drop(tx.send(e)),
            }
            Ok(())
        });
        assert_eq!(rx.recv_timeout(Duration::from_secs(5)).ok(), None);
        let before = screen.lock().unwrap().0.rgba.clone();
        let mut keys = Vec::new();
        crate::input::type_text("Hello, World_1", &mut |s, d| keys.extend(vnc::key(s, d)));
        out.send(keys);
        std::thread::sleep(Duration::from_secs(3));
        if let Ok(text) = std::env::var("RDP_PASTE") {
            out.send(vnc::clipboard(&text));
            std::thread::sleep(Duration::from_secs(20));
        }
        let s = screen.lock().unwrap();
        println!("{} pictures, {}x{}", s.1, s.0.w, s.0.h);
        if let Ok(file) = std::env::var("RDP_SHOT") {
            std::fs::write(file, &s.0.rgba).unwrap();
        }
        assert!(before != s.0.rgba, "the guest shows nothing of what was typed");
    }

    /// Needs a real guest, so it does not run with the others:
    /// `RDP_URL=ws://… RDP_USER=… RDP_PASSWORD=… cargo test real_guest -- --ignored --nocapture`
    #[test]
    #[ignore = "needs a guest with Remote Desktop"]
    fn real_guest() {
        let var = |k: &str| std::env::var(k).unwrap_or_default();
        let target = |trusted, password: String| Target {
            url: var("RDP_URL"),
            token: Some(var("RDP_TOKEN")).filter(|t| !t.is_empty()),
            guest: "guest".into(),
            login: Login {
                user: var("RDP_USER"),
                password,
                sound: var("RDP_SOUND") == "1",
                folder: Some(PathBuf::from(var("RDP_FOLDER"))).filter(|f| f.is_absolute()),
                keyboard: std::env::var("RDP_KEYBOARD").unwrap_or("us".into()),
            },
            trusted,
            integrated: false,
            size: (1000, 700),
            card: None,
        };
        let go = |t: Target, seconds: u64, keys: Vec<u8>| {
            let (tx, rx) = std::sync::mpsc::channel();
            let screen = Arc::new(std::sync::Mutex::new(Screen::default()));
            let theirs = screen.clone();
            let out = connect(t, move |e| {
                match e {
                    Event::Open => println!("open"),
                    Event::CanResize => println!("can resize"),
                    Event::CanPaste => println!("can paste"),
                    Event::Copied(Copied::Picture(p)) => {
                        println!("the guest copied a picture of {} bytes", p.len())
                    }
                    Event::Copied(c) => println!("the guest copied {c:?}"),
                    Event::Picture(i, r) => copy(&mut theirs.lock().unwrap(), i, r)?,
                    Event::Ended(e) => drop(tx.send(e)),
                }
                Ok(())
            });
            let end = rx.recv_timeout(Duration::from_secs(seconds)).ok();
            if end.is_none() && !keys.is_empty() {
                out.send(keys);
                std::thread::sleep(Duration::from_secs(8));
            }
            let end = end.or_else(|| rx.try_recv().ok());
            (end, Arc::try_unwrap(screen))
        };
        let (end, _) = go(target(None, var("RDP_PASSWORD")), 20, Vec::new());
        println!("first: {end:?}");
        let Some(End::Certificate(print)) = end else {
            panic!("the certificate must stop the first connection")
        };
        let (end, _) = go(target(Some(print.clone()), "wrong".into()), 10, Vec::new());
        println!("wrong password: {end:?}");
        let mut keys = Vec::new();
        crate::input::type_text(
            &std::env::var("RDP_TYPE").unwrap_or("echo Hello, World_1".into()),
            &mut |s, d| keys.extend(vnc::key(s, d)),
        );
        keys.extend(vnc::pointer(0, 300, 300));
        if var("RDP_RESIZE") == "1" {
            keys.extend(vnc::Rfb::default().set_size(1200, 640));
        }
        let (end, screen) = go(target(Some(print), var("RDP_PASSWORD")), 8, keys);
        println!("right password: {end:?}");
        let screen = match screen {
            Ok(s) => s.into_inner().unwrap(),
            Err(s) => std::mem::take(&mut *s.lock().unwrap()),
        };
        println!("{} × {}", screen.w, screen.h);
        assert!(end.is_none() && screen.w > 0);
        if let Ok(path) = std::env::var("RDP_PICTURE") {
            let mut ppm = format!("P6 {} {} 255\n", screen.w, screen.h).into_bytes();
            ppm.extend(
                screen
                    .rgba
                    .as_chunks::<4>()
                    .0
                    .iter()
                    .flat_map(|p| [p[0], p[1], p[2]]),
            );
            std::fs::write(path, ppm).unwrap();
        }
    }

    #[cfg(any(target_os = "linux", target_os = "macos"))]
    #[test]
    fn a_guest_like_xrdp_can_make_and_delete_files_but_not_leave_the_folder() {
        use ironrdp::rdpdr::RdpdrBackend;
        use ironrdp::rdpdr::pdu::efs::*;
        let top = std::env::temp_dir().join(format!("corral-folder-{}", std::process::id()));
        let share = top.join("share");
        std::fs::create_dir_all(&share).unwrap();
        std::fs::write(top.join("secret"), "x").unwrap();
        std::os::unix::fs::symlink(&top, share.join("out")).unwrap();
        let mut f = files::Folder::new(share.to_str().unwrap());
        let io = |file_id, major_function| DeviceIoRequest {
            device_id: 1,
            file_id,
            completion_id: 0,
            major_function,
            minor_function: MinorFunction::from(0),
        };
        // The answer has a header of 4 bytes, the device, the request, the
        // status and then the number of the file.
        let mut ask = |r| {
            let answer = f.handle_drive_io_request(r).unwrap().remove(0);
            let bytes = answer.encode_unframed_pdu().unwrap();
            let at = |n: usize| u32::from_le_bytes(bytes[n..n + 4].try_into().unwrap());
            (at(12), at(16))
        };
        let open = |path: &str, how| {
            ServerDriveIoRequest::ServerCreateDriveRequest(DeviceCreateRequest {
                device_io_request: io(0, MajorFunction::Create),
                desired_access: DesiredAccess::FILE_READ_ATTRIBUTES,
                allocation_size: 0,
                file_attributes: FileAttributes::empty(),
                shared_access: SharedAccess::empty(),
                create_disposition: how,
                create_options: CreateOptions::empty(),
                path: path.into(),
            })
        };
        let (status, id) = ask(open("/new.txt", CreateDisposition::FILE_CREATE));
        assert_eq!(status, 0);
        assert_ne!(id, 0, "xrdp never closes this one");
        assert!(share.join("new.txt").exists());
        let set = ServerDriveSetInformationRequest {
            device_io_request: io(id, MajorFunction::SetInformation),
            set_buffer: FileInformationClass::Disposition(FileDispositionInformation { delete_pending: 1 }),
        };
        assert_eq!(
            ask(ServerDriveIoRequest::ServerDriveSetInformationRequest(set)).0,
            0
        );
        ask(ServerDriveIoRequest::DeviceCloseRequest(DeviceCloseRequest {
            device_io_request: io(id, MajorFunction::Close),
        }));
        assert!(!share.join("new.txt").exists());
        for path in [
            "/../secret",
            "/out/secret",
            "\\..\\secret",
            "/out",
            "//..//secret",
        ] {
            assert_ne!(ask(open(path, CreateDisposition::FILE_OPEN)).0, 0, "{path}");
        }
        std::fs::remove_dir_all(&top).unwrap();
    }
}

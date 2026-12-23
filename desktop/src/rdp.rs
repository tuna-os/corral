//! Remote Desktop (RDP) to a guest. IronRDP does the protocol. This file does
//! the connection, the guest's certificate, the keys and the picture.
//!
//! Corral's server passes bytes on and nothing more. TLS starts here and ends
//! in the guest, so the server sees neither the password nor the session.
//! Guests sign their own certificates, so no authority can vouch for one. A
//! person accepts a certificate once, and only that one works after that. No
//! password leaves this computer before the certificate is accepted.

use crate::vnc::{Act, Screen, acts};
use crate::wire::{self, Outgoing, Socket};
use ironrdp::connector::sspi::network_client::NetworkClient;
use ironrdp::connector::{
    self, ClientConnector, ConnectionResult, ConnectorError, ConnectorErrorKind, Credentials, DesktopSize,
    Sequence as _, connection_activation::ConnectionActivationState, sspi,
};
use ironrdp::displaycontrol::{client::DisplayControlClient, pdu::MonitorLayoutEntry};
use ironrdp::dvc::DrdynvcClient;
use ironrdp::graphics::image_processing::PixelFormat;
use ironrdp::input::{Database, MouseButton, MousePosition, Operation, Scancode, WheelRotations};
use ironrdp::pdu::input::fast_path::FastPathInputEvent;
use ironrdp::pdu::rdp::capability_sets::{MajorPlatformType, RailSupportLevel, client_codecs_capabilities};
use ironrdp::pdu::rdp::client_info::{PerformanceFlags, TimezoneInfo};
use ironrdp::pdu::rdp::headers::{ShareDataPdu, decode_share_data};
use ironrdp::pdu::{Action, gcc, mcs, nego::NegoRequestData};
use ironrdp::session::image::DecodedImage;
use ironrdp::session::{ActiveStage, ActiveStageBuilder, ActiveStageOutput};
use ironrdp_blocking::Framed;
use rustls::client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier};
use rustls::crypto::{CryptoProvider, verify_tls12_signature, verify_tls13_signature};
use rustls::pki_types::{CertificateDer, ServerName, UnixTime};
use rustls::{ClientConnection, DigitallySignedStruct, SignatureScheme, StreamOwned};
use sha2::{Digest, Sha256};
use std::collections::HashMap;
use std::io::{self, Read, Write};
use std::sync::Arc;
use std::sync::mpsc::{Receiver, TryRecvError};
use std::time::{Duration, Instant};
use tungstenite::{Error, Message};
use x509_cert::der::Decode;

/// The guest must finish each step of the sign-in in this time.
const PATIENCE: Duration = Duration::from_secs(30);

#[derive(Clone, Default, PartialEq)]
pub struct Login {
    pub user: String,
    pub password: String,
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

pub struct Target {
    pub url: String,
    pub token: Option<String>,
    pub guest: String,
    pub login: Login,
    /// The fingerprint of the certificate that a person accepted.
    pub trusted: Option<String>,
    pub size: (u16, u16),
}

pub enum Event<'a> {
    /// The guest let the person in.
    Open,
    /// Parts of the picture changed: x, y, w, h.
    Picture(&'a DecodedImage, &'a [[usize; 4]]),
    /// The guest takes a new display size.
    CanResize,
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
        let end = match run(target, &rx, &mut on) {
            Ok(never) => never,
            Err(end) => end,
        };
        let _ = on(Event::Ended(end));
    });
    out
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
/// [`End::Certificate`] if nobody accepted this certificate.
fn handshake(pipe: Pipe, trusted: Option<&str>) -> Result<(Tls, Vec<u8>), End> {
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
    if trusted != Some(&print) {
        return Err(End::Certificate(print));
    }
    let cert = x509_cert::Certificate::from_der(der).map_err(|e| failed(&e))?;
    let key = cert
        .tbs_certificate
        .subject_public_key_info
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
fn settings(login: &Login, size: (u16, u16)) -> connector::Config {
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
        enable_credssp: true,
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
        // [`Keys`] writes the key codes of this layout: English (United States).
        keyboard_layout: 0x409,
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
        audio_playback_mode: None,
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
        support_dyn_vc_gfx_protocol: false,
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

fn sign_in(target: &Target, rx: &Receiver<Vec<u8>>) -> Result<(ConnectionResult, Framed<Tls>), End> {
    let pipe = Pipe {
        ws: wire::open(&target.url, target.token.as_deref())?,
        left: Vec::new(),
        at: 0,
        until: Some(Instant::now() + PATIENCE),
    };
    let address = std::net::SocketAddr::from(([127, 0, 0, 1], 0));
    let resize = DrdynvcClient::new().with_dynamic_channel(DisplayControlClient::new(|_| Ok(Vec::new())));
    let mut client =
        ClientConnector::new(settings(&target.login, target.size), address).with_static_channel(resize);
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
    let (mut tls, key) = handshake(pipe, target.trusted.as_deref())?;
    // Someone closed the console in the meantime, so the password stays here.
    if matches!(rx.try_recv(), Err(TryRecvError::Disconnected)) {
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

// ── The session ─────────────────────────────────────────────────

fn lost(e: impl std::fmt::Display) -> End {
    End::Closed(format!("The connection was lost: {e}"))
}

struct Session<'a> {
    stage: ActiveStage,
    image: DecodedImage,
    framed: Framed<Tls>,
    on: &'a mut dyn FnMut(Event) -> Result<(), String>,
}

fn run(
    target: Target,
    rx: &Receiver<Vec<u8>>,
    on: &mut impl FnMut(Event) -> Result<(), String>,
) -> Result<End, End> {
    let (done, mut framed) = sign_in(&target, rx)?;
    drop(target);
    let tls = framed.get_inner_mut().0;
    tls.wait_until(None);
    tls.signing_in = false;
    on(Event::Open)?;
    let again = done.activation_factory;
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
    };
    let mut keys = Keys::default();
    // Lock keys on this computer do not count in the guest.
    s.input(&[ironrdp::input::synchronize_event(false, true, false, false)])?;
    let mut can_resize = false;
    loop {
        loop {
            match rx.try_recv() {
                Ok(bytes) => {
                    let mut events = Vec::new();
                    for act in acts(&bytes) {
                        if let Act::Size { w, h } = act {
                            s.resize(w, h)?;
                        } else {
                            events.extend(keys.act(act));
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
        let (action, frame) = match s.framed.read_pdu() {
            Ok(f) => f,
            Err(e) if wire::is_quiet(&e) => continue,
            Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => {
                return Err(End::Closed("The guest ended the session.".into()));
            }
            Err(e) => return Err(lost(e)),
        };
        let at = s.framed.last_read_at();
        let out = s.stage.process(&mut s.image, action, &frame, at).map_err(lost)?;
        if s.take(out)? {
            s.activate(&again)?;
            // The old picture has the old size.
            let all = [0, 0, s.image.width().into(), s.image.height().into()];
            (s.on)(Event::Picture(&s.image, &[all]))?;
        }
        if !can_resize && s.stage.display_control_ready() == Some(true) {
            can_resize = true;
            (s.on)(Event::CanResize)?;
        }
    }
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

    fn resize(&mut self, w: u16, h: u16) -> Result<(), End> {
        let (w, h) = MonitorLayoutEntry::adjust_display_size(w.into(), h.into());
        if let Some(m) = self.stage.encode_resize(w, h, None, None) {
            self.framed.write_all(&m.map_err(lost)?).map_err(lost)?;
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
                            let out = self.stage.process(&mut self.image, Action::X224, &pdu, at);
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

// ── Keys and the pointer ────────────────────────────────────────

const SHIFTS: [Scancode; 2] = [Scancode::from_u8(false, 0x2a), Scancode::from_u8(false, 0x36)];

/// The two rows of characters on each key of a US keyboard, by key code.
const US: [(u8, &str, &str); 4] = [
    (0x02, "1234567890-=", "!@#$%^&*()_+"),
    (0x10, "qwertyuiop[]", "QWERTYUIOP{}"),
    (0x1e, "asdfghjkl;'`", "ASDFGHJKL:\"~"),
    (0x2b, "\\zxcvbnm,./", "|ZXCVBNM<>?"),
];

/// The key that types a character, and if it needs Shift.
fn us_key(c: char) -> Option<(Scancode, bool)> {
    if c == ' ' {
        return Some((Scancode::from_u8(false, 0x39), false));
    }
    US.iter().find_map(|(first, plain, shifted)| {
        let code = |n: usize| Scancode::from_u8(false, first + n as u8);
        let at = |row: &str| row.chars().position(|k| k == c);
        at(plain)
            .map(|n| (code(n), false))
            .or_else(|| at(shifted).map(|n| (code(n), true)))
    })
}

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
        0xffea | 0xfe03 => (true, 0x38),
        0xffeb => (true, 0x5b),
        0xffec => (true, 0x5c),
        0xffff => (true, 0x53),
        _ => return None,
    };
    Some(Scancode::from_u8(extended, code))
}

/// Turns X11 key symbols and pointer states into RDP input.
#[derive(Default)]
struct Keys {
    db: Database,
    /// What went down for each symbol, so the same thing comes up.
    down: HashMap<u32, Operation>,
    buttons: u8,
}

impl Keys {
    fn act(&mut self, act: Act) -> Vec<FastPathInputEvent> {
        let ops = match act {
            Act::Key { sym, down: true } => self.press(sym),
            Act::Key { sym, down: false } => self.down.remove(&sym).into_iter().collect(),
            Act::Pointer { buttons, x, y } => self.pointer(buttons, x, y),
            Act::Size { .. } => Vec::new(),
        };
        self.db.apply(ops).into_vec()
    }

    fn press(&mut self, sym: u32) -> Vec<Operation> {
        let mut key = |code, ops: &mut Vec<Operation>| {
            self.down.insert(sym, Operation::KeyReleased(code));
            ops.push(Operation::KeyPressed(code));
        };
        let mut ops = Vec::new();
        if let Some(code) = named_key(sym) {
            key(code, &mut ops);
            return ops;
        }
        let point = match sym {
            0x20..=0xff => sym,
            0x0100_0000..=0x0110_ffff => sym & 0x00ff_ffff,
            _ => return ops,
        };
        let Some(c) = char::from_u32(point) else {
            return ops;
        };
        let Some((code, shift)) = us_key(c) else {
            // A US keyboard has no key for it, so the character goes as it is.
            self.down.insert(sym, Operation::UnicodeKeyReleased(c));
            return vec![Operation::UnicodeKeyPressed(c)];
        };
        let held = |c: &Scancode| self.db.is_key_pressed(*c);
        let shifts: Vec<Scancode> = SHIFTS.into_iter().filter(held).collect();
        let command = [0xffe3, 0xffe4, 0xffe9, 0xffea, 0xffeb, 0xffec]
            .into_iter()
            .filter_map(named_key)
            .any(|c| held(&c));
        // A shortcut is about the key. Text is about the character, and this
        // computer's keyboard can have it on a key with another Shift.
        if command || shift != shifts.is_empty() {
            key(code, &mut ops);
        } else if shift {
            ops.push(Operation::KeyPressed(SHIFTS[0]));
            key(code, &mut ops);
            ops.push(Operation::KeyReleased(SHIFTS[0]));
        } else {
            ops.extend(shifts.iter().map(|s| Operation::KeyReleased(*s)));
            key(code, &mut ops);
            ops.extend(shifts.iter().map(|s| Operation::KeyPressed(*s)));
        }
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
mod tests {
    use super::*;
    use crate::vnc;
    use ironrdp::pdu::input::fast_path::KeyboardFlags;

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
        let mut k = Keys::default();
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
        let mut k = Keys::default();
        typed(&mut k, 0xffe3, true);
        assert_eq!(typed(&mut k, 'C' as u32, true), [(0x2e, true)]);
        assert_eq!(typed(&mut k, 0xffff, true), [(0x53, true)]);
        assert!(!k.db.release_all().is_empty());
    }

    #[test]
    fn a_character_without_a_key_goes_as_text() {
        let mut k = Keys::default();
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
    fn every_character_of_a_us_keyboard_has_one_key() {
        let mut seen = std::collections::HashSet::new();
        for c in ' '..='~' {
            let (code, shift) = us_key(c).unwrap_or_else(|| panic!("{c:?}"));
            assert!(seen.insert((code.as_u8(), shift)), "{c:?}");
        }
        assert_eq!(us_key('=').unwrap().0.as_u8(), (false, 0x0d));
        assert_eq!(us_key(']').unwrap().0.as_u8(), (false, 0x1b));
        assert_eq!(us_key('~').unwrap().0.as_u8(), (false, 0x29));
        assert_eq!(us_key('/').unwrap().0.as_u8(), (false, 0x35));
    }

    #[test]
    fn the_pointer_moves_before_it_presses_and_a_wheel_step_is_one_notch() {
        let mut k = Keys::default();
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
        };
        assert!(!format!("{l:?}").contains("hunter2"));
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
            },
            trusted,
            size: (1000, 700),
        };
        let go = |t: Target, seconds: u64, keys: Vec<u8>| {
            let (tx, rx) = std::sync::mpsc::channel();
            let screen = Arc::new(std::sync::Mutex::new(Screen::default()));
            let theirs = screen.clone();
            let out = connect(t, move |e| {
                match e {
                    Event::Open => println!("open"),
                    Event::CanResize => println!("can resize"),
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
        crate::input::type_text("echo Hello, World_1", &mut |s, d| keys.extend(vnc::key(s, d)));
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
}

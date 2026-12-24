//! Sends the screen through RDP's graphics pipeline ([MS-RDPEGFX]), for
//! clients that have it. Others get the bitmaps of ironrdp-server.
//!
//! A client that agreed to the pipeline must not get bitmaps any more, so
//! everything goes one way: copies and exact pictures as RDP 6 Planar, and
//! what moves as H.264. A build without the feature `h264` has no encoder, and
//! then the pictures are all exact.

use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant};

use anyhow::{Context, Result};
use ironrdp::connector::DesktopSize;
use ironrdp::server::{BitmapUpdate, DisplayUpdate};
use ironrdp_dvc::encode_dvc_messages;
use ironrdp_egfx::pdu::{Avc420Region, CapabilitiesAdvertisePdu, CapabilitySet, Point};
use ironrdp_egfx::server::{
    GraphicsPipelineHandler, GraphicsPipelineServer, PlanarRegion, QoeMetrics,
};
use ironrdp_graphics::rdp6::{BgrAChannels, BitmapStreamEncoder};
use ironrdp_graphics::zgfx::CompressionMode;
use ironrdp_pdu::geometry::ExclusiveRectangle;
use ironrdp_server::{
    EgfxServerMessage, GfxContext, GfxDvcBridge, GfxServerFactory, GfxServerHandle, ServerEvent,
    ServerEventSender,
};
use ironrdp_svc::ChannelFlags;
use tokio::sync::mpsc::{self, OwnedPermit, UnboundedSender};
use tokio::sync::{Notify, watch};
use tracing::{debug, warn};

use crate::screen::{Area, Plan, Screen};
use video::Video;

/// A plan can be two frames: the exact part and the video.
const FRAMES_ON_THE_WAY: u32 = 4;
/// A client that says nothing about a frame for this long has lost it.
const LOST: Duration = Duration::from_secs(1);
/// What RDP clients are told about the video. OpenH264 chooses for each block.
const QUALITY: u8 = 26;

/// The pipeline of a session: the factory for the server, and how the display
/// reaches the client.
#[derive(Clone, Default)]
pub struct Graphics {
    sender: Arc<Mutex<Option<UnboundedSender<ServerEvent>>>>,
    /// The client is ready, or can take another frame.
    wake: Arc<Notify>,
    /// When the client last said that it shows a frame.
    shown: Arc<Mutex<Option<Instant>>>,
    /// What tests see instead of a connection.
    #[cfg(test)]
    seen: Arc<Mutex<Vec<ironrdp_dvc::DvcMessage>>>,
}

impl ServerEventSender for Graphics {
    fn set_sender(&mut self, sender: UnboundedSender<ServerEvent>) {
        *lock(&self.sender) = Some(sender);
    }
}

impl GfxServerFactory for Graphics {
    fn build_gfx_handler(&self, _: GfxContext) -> Box<dyn GraphicsPipelineHandler> {
        Box::new(self.handler())
    }

    fn build_server_with_handle(&self, _: GfxContext) -> Option<(GfxDvcBridge, GfxServerHandle)> {
        let handle = self.server();
        Some((GfxDvcBridge::new(handle.clone()), handle))
    }
}

struct Handler {
    wake: Arc<Notify>,
    shown: Arc<Mutex<Option<Instant>>>,
}

impl GraphicsPipelineHandler for Handler {
    fn capabilities_advertise(&mut self, _: &CapabilitiesAdvertisePdu) {}

    fn on_ready(&mut self, negotiated: &CapabilitySet) {
        debug!(?negotiated, "graphics pipeline");
        self.wake.notify_one();
    }

    fn on_frame_ack(&mut self, _: u32, _: u32, _: u32) {
        *lock(&self.shown) = Some(Instant::now());
        self.wake.notify_one();
    }

    fn on_qoe_metrics(&mut self, _: QoeMetrics) {}

    fn max_frames_in_flight(&self) -> u32 {
        FRAMES_ON_THE_WAY
    }
}

fn lock<T>(m: &Mutex<T>) -> std::sync::MutexGuard<'_, T> {
    m.lock().unwrap_or_else(PoisonError::into_inner)
}

enum Change {
    Bitmap(BitmapUpdate),
    Size(DesktopSize),
}

/// A place in the queue of changes.
pub struct Place(OwnedPermit<Change>);

/// Takes the changes of the screen and sends them from its own task, so that
/// the work never holds up the keyboard and the mouse.
pub struct Pipeline {
    handle: GfxServerHandle,
    graphics: Graphics,
    changes: mpsc::Sender<Change>,
    // The task ends when this is dropped.
    _alive: watch::Sender<()>,
}

impl Pipeline {
    pub fn start(handle: GfxServerHandle, graphics: Graphics, width: u16, height: u16) -> Self {
        let (changes, queue) = mpsc::channel(4);
        let (alive, gone) = watch::channel(());
        let worker = Worker {
            handle: handle.clone(),
            graphics: graphics.clone(),
            screen: Screen::new(width.into(), height.into()),
            surface: None,
            video: None,
            start: Instant::now(),
            last: None,
        };
        tokio::spawn(worker.run(queue, gone));
        Self {
            handle,
            graphics,
            changes,
            _alive: alive,
        }
    }

    pub async fn place(&self) -> Option<Place> {
        self.changes.clone().reserve_owned().await.ok().map(Place)
    }

    /// Gives an update to the pipeline. What comes back goes the old way.
    pub fn take(&self, place: Option<Place>, update: DisplayUpdate) -> Option<DisplayUpdate> {
        let ready = lock(&self.handle).is_ready();
        let Some(Place(place)) = place else {
            return Some(update);
        };
        match update {
            DisplayUpdate::Bitmap(b) => {
                // The worker keeps the screen also before the client is ready.
                place.send(Change::Bitmap(b.clone()));
                (!ready).then_some(DisplayUpdate::Bitmap(b))
            }
            DisplayUpdate::Resize(size) if ready => {
                let mut server = lock(&self.handle);
                server.resize(size.width, size.height);
                self.graphics.send(&mut server);
                place.send(Change::Size(size));
                Some(DisplayUpdate::GraphicsResize(size))
            }
            other => Some(other),
        }
    }
}

impl Graphics {
    fn handler(&self) -> Handler {
        Handler {
            wake: self.wake.clone(),
            shown: self.shown.clone(),
        }
    }

    fn server(&self) -> GfxServerHandle {
        let handler = Box::new(self.handler());
        Arc::new(Mutex::new(GraphicsPipelineServer::with_compression(
            handler,
            CompressionMode::Auto,
        )))
    }

    /// Gives what the pipeline has to the connection. Call it with the lock
    /// held, so that the messages stay in order.
    fn send(&self, server: &mut GraphicsPipelineServer) {
        let Some(channel) = server.channel_id() else {
            return;
        };
        let messages = server.drain_output();
        if messages.is_empty() {
            return;
        }
        #[cfg(test)]
        let messages = {
            lock(&self.seen).extend(messages);
            Vec::new()
        };
        match encode_dvc_messages(channel, messages, ChannelFlags::SHOW_PROTOCOL) {
            Ok(messages) => {
                if let Some(sender) = lock(&self.sender).as_ref() {
                    // It fails when the connection has ended.
                    let _ = sender.send(ServerEvent::Egfx(EgfxServerMessage::SendMessages {
                        messages,
                    }));
                }
            }
            Err(e) => warn!("a frame was not sent: {e}"),
        }
    }
}

struct Worker {
    handle: GfxServerHandle,
    graphics: Graphics,
    screen: Screen,
    surface: Option<u16>,
    video: Option<Video>,
    start: Instant,
    /// When the last pictures were taken.
    last: Option<Instant>,
}

impl Worker {
    async fn run(mut self, mut queue: mpsc::Receiver<Change>, mut gone: watch::Receiver<()>) {
        loop {
            let refresh = self.screen.next_refresh();
            tokio::select! {
                _ = gone.changed() => return,
                change = queue.recv() => match change {
                    Some(c) => self.take(c),
                    None => return,
                },
                () = self.graphics.wake.notified() => {}
                () = async {
                    match refresh {
                        Some(t) => tokio::time::sleep_until(t.max(Instant::now() + Duration::from_millis(5)).into()).await,
                        None => std::future::pending().await,
                    }
                } => {}
            }
            // A slow client gets fewer pictures, not older ones.
            while let Ok(c) = queue.try_recv() {
                self.take(c);
            }
            if let Err(e) = tokio::task::block_in_place(|| self.send(Instant::now())) {
                warn!("the screen goes again: {e:#}");
                self.video = None;
                self.screen.forget();
            }
        }
    }

    fn take(&mut self, change: Change) {
        match change {
            Change::Bitmap(b) => {
                let at = Area {
                    x: b.x.into(),
                    y: b.y.into(),
                    w: b.width.get().into(),
                    h: b.height.get().into(),
                };
                self.screen.apply(at, &b.data, b.stride.get());
            }
            Change::Size(s) => {
                self.screen = Screen::new(s.width.into(), s.height.into());
                (self.surface, self.video) = (None, None);
            }
        }
    }

    fn send(&mut self, now: Instant) -> Result<()> {
        let handle = self.handle.clone();
        let began = Instant::now();
        let (surface, h264) = {
            let mut server = lock(&handle);
            if !server.is_ready() {
                return Ok(());
            }
            let surface = match self.surface {
                Some(s) => s,
                None => self.make_surface(&mut server)?,
            };
            if server.frames_in_flight() + 2 > FRAMES_ON_THE_WAY {
                let lost = Instant::now().checked_sub(LOST);
                if lost.is_none_or(|t| server.expire_frames(t).is_empty()) {
                    return Ok(());
                }
            }
            // From the last pictures until the client had them on its screen.
            self.screen.busy = self.last.map_or(Duration::ZERO, |last| {
                let shown = match *lock(&self.graphics.shown) {
                    Some(t) if server.frames_in_flight() == 0 => t,
                    _ => began,
                };
                shown.saturating_duration_since(last)
            });
            (surface, video::BUILT && server.supports_avc420())
        };
        let plan = self.screen.plan(now, h264);
        if plan != Plan::default() {
            self.last = Some(began);
        }
        let time = self.start.elapsed().as_millis() as u32;

        // The slow part, without the lock: the connection needs it for input.
        let mut exact = Vec::with_capacity(plan.exact.len());
        for a in &plan.exact {
            exact.push(PlanarRegion {
                destination: rectangle(*a),
                bitmap_data: planar(&self.screen, *a)?,
                alpha: None,
            });
        }
        let video = if plan.video.is_empty() {
            None
        } else {
            let encoder = match &mut self.video {
                Some(v) => v,
                none => none.insert(Video::new(&self.screen)?),
            };
            Some(encoder.encode(&self.screen, time)?)
        };

        let mut server = lock(&handle);
        if plan.copy.is_some() || !exact.is_empty() {
            let copy = plan.copy.map(|(from, y)| {
                let to = Point {
                    x: from.x as u16,
                    y: y as u16,
                };
                (rectangle(from), to)
            });
            server.try_send_planar_update(surface, copy, exact, time)?;
        }
        if let Some(h264) = video {
            let regions: Vec<_> = plan
                .video
                .iter()
                .map(|a| {
                    let r = rectangle(*a);
                    Avc420Region::new(r.left, r.top, r.right, r.bottom, QUALITY, 100)
                })
                .collect();
            server.try_send_avc420_frame(surface, &h264, &regions, time)?;
        }
        self.graphics.send(&mut server);
        Ok(())
    }

    fn make_surface(&mut self, server: &mut GraphicsPipelineServer) -> Result<u16> {
        let (width, height) = (self.screen.width as u16, self.screen.height as u16);
        server.resize(width, height);
        let surface = server
            .create_surface(width, height)
            .context("no surface for the screen")?;
        server.map_surface_to_output(surface, 0, 0);
        self.graphics.send(server);
        self.screen.forget();
        self.surface = Some(surface);
        Ok(surface)
    }
}

fn rectangle(a: Area) -> ExclusiveRectangle {
    ExclusiveRectangle {
        left: a.x as u16,
        top: a.y as u16,
        right: (a.x + a.w) as u16,
        bottom: (a.y + a.h) as u16,
    }
}

/// An exact picture of an area, as an RDP 6 bitmap stream.
fn planar(screen: &Screen, area: Area) -> Result<Vec<u8>> {
    let raw = area.w * area.h * 3 + 2;
    let mut out = vec![0; raw];
    let mut encoder = BitmapStreamEncoder::new(area.w, area.h);
    let pixels = (0..area.h)
        .flat_map(|y| screen.row(area, y).as_chunks::<4>().0)
        .map(<[u8; 4]>::as_slice);
    // A photo can be larger with run lengths than without. Then it does not
    // fit, and goes as it is.
    let len = encoder
        .encode_pixels_stream::<_, BgrAChannels>(pixels.clone(), &mut out, true)
        .or_else(|_| encoder.encode_pixels_stream::<_, BgrAChannels>(pixels, &mut out, false))
        .map_err(|e| anyhow::anyhow!("planar: {e:?}"))?;
    out.truncate(len);
    Ok(out)
}

#[cfg(feature = "h264")]
mod video {
    use crate::screen::Screen;
    use anyhow::Result;
    use openh264::encoder::{
        BitRate, Complexity, Encoder, EncoderConfig, FrameRate, RateControlMode, UsageType,
    };
    use openh264::formats::YUVSlices;
    use openh264::{OpenH264API, Timestamp};
    use yuv::{
        YuvChromaSubsampling, YuvConversionMode, YuvPlanarImageMut, YuvRange, YuvStandardMatrix,
    };

    pub const BUILT: bool = true;

    pub struct Video {
        encoder: Encoder,
        yuv: YuvPlanarImageMut<'static, u8>,
    }

    impl Video {
        pub fn new(screen: &Screen) -> Result<Self> {
            let (w, h) = (screen.stride as u32, screen.lines as u32);
            // 0.1 bit for a pixel: 12 Mbit/s for 1080p at 60 pictures a second.
            let bits = (w * h * 6).max(1_000_000);
            let config = EncoderConfig::new()
                .usage_type(UsageType::ScreenContentRealTime)
                .complexity(Complexity::Low)
                .rate_control_mode(RateControlMode::Bitrate)
                .bitrate(BitRate::from_bps(bits))
                .max_frame_rate(FrameRate::from_hz(60.0))
                .skip_frames(false)
                .scene_change_detect(false)
                .background_detection(false)
                .adaptive_quantization(false)
                .num_threads(1);
            Ok(Self {
                encoder: Encoder::with_api_config(OpenH264API::from_source(), config)?,
                yuv: YuvPlanarImageMut::alloc(w, h, YuvChromaSubsampling::Yuv420),
            })
        }

        pub fn encode(&mut self, screen: &Screen, time: u32) -> Result<Vec<u8>> {
            // MS-RDPEGFX 3.3.8.3.1: BT.709 with the full range.
            yuv::bgra_to_yuv420(
                &mut self.yuv,
                screen.pixels(),
                screen.stride as u32 * 4,
                YuvRange::Full,
                YuvStandardMatrix::Bt709,
                YuvConversionMode::Balanced,
            )?;
            let (y, u, v) = (&self.yuv.y_plane, &self.yuv.u_plane, &self.yuv.v_plane);
            let source = YUVSlices::new(
                (y.borrow(), u.borrow(), v.borrow()),
                (screen.stride, screen.lines),
                (
                    self.yuv.y_stride as usize,
                    self.yuv.u_stride as usize,
                    self.yuv.v_stride as usize,
                ),
            );
            let time = Timestamp::from_millis(time.into());
            Ok(self.encoder.encode_at(&source, time)?.to_vec())
        }
    }
}

/// A build without H.264. The screen never plans a video then.
#[cfg(not(feature = "h264"))]
mod video {
    use crate::screen::Screen;
    use anyhow::{Result, bail};

    pub const BUILT: bool = false;

    pub struct Video;

    impl Video {
        pub fn new(_: &Screen) -> Result<Self> {
            bail!("this build has no H.264")
        }

        pub fn encode(&mut self, _: &Screen, _: u32) -> Result<Vec<u8>> {
            bail!("this build has no H.264")
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use ironrdp_dvc::DvcProcessor;
    use ironrdp_egfx::client::{self, GraphicsPipelineClient};
    use ironrdp_egfx::decode::OpenH264Decoder;

    const W: usize = 1920;
    const H: usize = 1080;

    struct Quiet;
    impl client::GraphicsPipelineHandler for Quiet {}

    /// The worker and IronRDP's client, without a network.
    struct Pair {
        worker: Worker,
        client: GraphicsPipelineClient,
        output: Vec<u8>,
        bytes: usize,
        now: Instant,
    }

    impl Pair {
        fn new(h264: bool) -> Self {
            let graphics = Graphics::default();
            let handle = graphics.server();
            let decoder = h264.then(|| Box::new(OpenH264Decoder::new().unwrap()) as _);
            let mut pair = Self {
                worker: Worker {
                    handle,
                    graphics,
                    screen: Screen::new(W, H),
                    surface: None,
                    video: None,
                    start: Instant::now(),
                    last: None,
                },
                client: GraphicsPipelineClient::new(Box::new(Quiet), decoder),
                output: vec![0; W * H * 4],
                bytes: 0,
                now: Instant::now(),
            };
            lock(&pair.worker.handle).start(1).unwrap();
            let hello = pair.client.start(1).unwrap();
            pair.give_server(hello);
            pair.give_client();
            pair
        }

        fn give_server(&mut self, messages: Vec<ironrdp_dvc::DvcMessage>) {
            for m in messages {
                let m = ironrdp::core::encode_vec(m.as_ref()).unwrap();
                let answer = lock(&self.worker.handle).process(1, &m).unwrap();
                lock(&self.worker.graphics.seen).extend(answer);
            }
        }

        fn give_client(&mut self) {
            let messages = std::mem::take(&mut *lock(&self.worker.graphics.seen));
            for m in messages {
                let m = ironrdp::core::encode_vec(m.as_ref()).unwrap();
                self.bytes += m.len();
                let answer = self.client.process(1, &m).unwrap();
                self.give_server(answer);
            }
            for u in self.client.drain_output() {
                let row = usize::from(u.region.right - u.region.left) * 4;
                for (i, line) in u.data.chunks_exact(row).enumerate() {
                    let at = ((usize::from(u.region.top) + i) * W + usize::from(u.region.left)) * 4;
                    self.output[at..at + row].copy_from_slice(line);
                }
            }
        }

        fn wait(&mut self, ms: u64) {
            self.now += Duration::from_millis(ms);
            self.worker.send(self.now).unwrap();
            self.give_client();
        }

        /// Shows a picture. Returns the bytes that it took.
        fn show(&mut self, picture: &[u8]) -> usize {
            let before = self.bytes;
            let all = Area {
                x: 0,
                y: 0,
                w: W,
                h: H,
            };
            self.worker.screen.apply(all, picture, W * 4);
            self.wait(33);
            self.bytes - before
        }

        /// The mean difference of a colour between the VM and the viewer.
        fn error(&self) -> f64 {
            let mut sum = 0u64;
            for (p, o) in self
                .worker
                .screen
                .pixels()
                .as_chunks::<4>()
                .0
                .iter()
                .zip(self.output.as_chunks::<4>().0)
            {
                for (a, b) in [(p[2], o[0]), (p[1], o[1]), (p[0], o[2])] {
                    sum += u64::from(a.abs_diff(b));
                }
            }
            sum as f64 / (W * H * 3) as f64
        }
    }

    /// A desktop with text, and a film in the middle of it.
    fn picture(scroll: usize, film: Option<usize>) -> Vec<u8> {
        let mut v = Vec::with_capacity(W * H * 4);
        for y in 0..H {
            for x in 0..W {
                let in_film = (320..1600).contains(&x) && (180..900).contains(&y);
                match film.filter(|_| in_film) {
                    Some(t) => {
                        let (a, b, t) = (x as f32 * 0.02, y as f32 * 0.03, t as f32 * 0.15);
                        let wave =
                            |p: f32| (128.0 + 90.0 * (a + p + t).sin() * (b - t).cos()) as u8;
                        v.extend([wave(0.0), wave(1.0), wave(2.0), 255]);
                    }
                    None => {
                        let (line, dot) = ((y + scroll) / 16, (y + scroll) % 16);
                        let letter = (line * 7919 + x / 8 * 104_729) % 97;
                        let on =
                            dot < 11 && letter > 30 && (letter * (dot + 3) * (x % 8 + 5)) % 5 < 2;
                        v.extend(if on {
                            [40, 30, 20, 255]
                        } else {
                            [250, 250, 250, 255]
                        });
                    }
                }
            }
        }
        v
    }

    #[test]
    fn text_arrives_exactly_and_scrolling_is_small() {
        let mut p = Pair::new(true);
        let whole = p.show(&picture(0, None));
        assert_eq!(p.error(), 0.0);
        // Long enough for the uncovered part to look like a film.
        for i in 1..20 {
            let bytes = p.show(&picture(i * 40, None));
            assert!(bytes * 6 < whole, "{bytes} of {whole}");
            assert_eq!(p.error(), 0.0);
        }
        assert!(p.worker.video.is_none(), "scrolling became video");
    }

    #[cfg(feature = "h264")]
    #[test]
    fn a_film_is_video_and_the_last_picture_is_exact() {
        let mut p = Pair::new(true);
        p.show(&picture(0, None));
        let mut exact = 0;
        let mut bytes = 0;
        for i in 0..20 {
            bytes = p.show(&picture(0, Some(i)));
            exact = exact.max(bytes);
            assert!(p.error() < 2.0, "{}", p.error());
        }
        assert!(p.worker.video.is_some(), "it never became video");
        assert!(p.error() > 0.0 && bytes * 5 < exact, "{bytes} of {exact}");
        p.wait(300);
        assert_eq!(p.error(), 0.0);
    }

    /// With a client that could show H.264.
    #[cfg(not(feature = "h264"))]
    #[test]
    fn a_build_without_h264_shows_a_film_exactly() {
        let mut p = Pair::new(true);
        p.show(&picture(0, None));
        for i in 0..12 {
            p.show(&picture(0, Some(i)));
            assert_eq!(p.error(), 0.0);
        }
        assert!(p.worker.video.is_none());
    }

    #[test]
    fn a_client_without_h264_gets_exact_pictures_only() {
        let mut p = Pair::new(false);
        lock(&p.worker.handle).set_max_frames_in_flight(FRAMES_ON_THE_WAY);
        for i in 0..12 {
            p.show(&picture(0, Some(i)));
            if p.client.codec_capabilities().avc420 {
                return; // The client says it can, so the server may.
            }
            assert_eq!(p.error(), 0.0);
        }
        assert!(p.worker.video.is_none());
    }

    /// Numbers for docs/rfc/0005: cargo test --release measure -- --ignored --nocapture
    #[test]
    #[ignore = "a measurement"]
    fn measure() {
        type Make = fn(usize) -> Vec<u8>;
        let kinds: [(&str, Make); 3] = [
            ("typing", |i| {
                let mut v = picture(0, None);
                for y in 500..511 {
                    v[(y * W + 700) * 4..][..32 * i].fill(20);
                }
                v
            }),
            ("scroll", |i| picture(i * 24, None)),
            ("film", |i| picture(0, Some(i))),
        ];
        for (name, make) in kinds {
            let mut p = Pair::new(true);
            p.show(&picture(0, None));
            let (mut times, mut sizes) = (vec![], vec![]);
            for i in 1..60 {
                let next = make(i);
                let all = Area {
                    x: 0,
                    y: 0,
                    w: W,
                    h: H,
                };
                let before = p.bytes;
                let t = Instant::now();
                p.worker.screen.apply(all, &next, W * 4);
                p.now += Duration::from_millis(16);
                p.worker.send(p.now).unwrap();
                times.push(t.elapsed());
                p.give_client();
                sizes.push(p.bytes - before);
            }
            let (mut t, mut s) = (times.split_off(20), sizes.split_off(20));
            t.sort();
            s.sort();
            println!(
                "{name}: {:?}, {} KiB, error {:.2}",
                t[t.len() / 2],
                s[s.len() / 2] / 1024,
                p.error()
            );
        }
    }
}

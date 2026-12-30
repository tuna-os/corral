//! H.264 from the integrated display: the decoder, the graphics channel, and
//! the whole way from a VM. Also the sound of a VM.

use super::*;
use crate::vnc;

/// The graphics channel after the server said yes to H.264, with a screen
/// of 16 by 16.
fn graphics(h264: Option<Box<dyn H264Decoder>>) -> (GraphicsPipelineClient, Vec<u8>) {
    use ironrdp_egfx::pdu::*;
    let mut c = GraphicsPipelineClient::new(Box::new(Quiet), h264);
    let hello = ironrdp::dvc::DvcProcessor::start(&mut c, 1).unwrap();
    let hello = ironrdp::core::encode_vec(hello[0].as_ref()).unwrap();
    let confirm = CapabilitySet::V10_7 {
        flags: CapabilitiesV107Flags::empty(),
    };
    give(
        &mut c,
        GfxPdu::CapabilitiesConfirm(CapabilitiesConfirmPdu::from_typed(&confirm)),
    );
    give(
        &mut c,
        GfxPdu::ResetGraphics(ResetGraphicsPdu {
            width: 16,
            height: 16,
            monitors: Vec::new(),
        }),
    );
    give(
        &mut c,
        GfxPdu::CreateSurface(CreateSurfacePdu {
            surface_id: 1,
            width: 16,
            height: 16,
            pixel_format: PixelFormat::XRgb,
        }),
    );
    give(
        &mut c,
        GfxPdu::MapSurfaceToOutput(MapSurfaceToOutputPdu {
            surface_id: 1,
            output_origin_x: 0,
            output_origin_y: 0,
        }),
    );
    (c, hello)
}

fn give(c: &mut GraphicsPipelineClient, pdu: ironrdp_egfx::pdu::GfxPdu) {
    let plain = ironrdp::core::encode_vec(&pdu).unwrap();
    // One part, not compressed.
    let bytes = [&[0xe0, 0x04][..], &plain].concat();
    ironrdp::dvc::DvcProcessor::process(c, 1, &bytes).unwrap();
}

/// Shows `data` in the left half of the screen. Returns what changed.
fn show(c: &mut GraphicsPipelineClient, data: &[u8]) -> Vec<(u16, u16, Vec<u8>)> {
    use ironrdp_egfx::pdu::*;
    let half = ironrdp::pdu::geometry::ExclusiveRectangle {
        left: 0,
        top: 0,
        right: 8,
        bottom: 16,
    };
    give(
        c,
        GfxPdu::StartFrame(StartFramePdu {
            timestamp: Timestamp {
                milliseconds: 0,
                seconds: 0,
                minutes: 0,
                hours: 0,
            },
            frame_id: 1,
        }),
    );
    let stream = Avc420BitmapStream {
        rectangles: vec![half.clone()],
        quant_qual_vals: vec![QuantQuality {
            quantization_parameter: 26,
            progressive: false,
            quality: 100,
        }],
        data,
    };
    give(
        c,
        GfxPdu::WireToSurface1(WireToSurface1Pdu {
            surface_id: 1,
            codec_id: Codec1Type::Avc420,
            pixel_format: PixelFormat::XRgb,
            destination_rectangle: half,
            bitmap_data: ironrdp::core::encode_vec(&stream).unwrap(),
        }),
    );
    give(c, GfxPdu::EndFrame(EndFramePdu { frame_id: 1 }));
    c.drain_output()
        .into_iter()
        .map(|u| (u.region.right, u.region.bottom, u.data))
        .collect()
}

/// This computer's decoder. CI has one, so the tests cannot pass there
/// without it.
fn decoder() -> Option<Box<dyn H264Decoder>> {
    let found = corral_h264::decoder();
    if found.is_none() {
        assert!(
            std::env::var_os("CI").is_none() || cfg!(not(target_os = "linux")),
            "no H.264 decoder"
        );
        println!("not tested: this computer has no H.264 decoder");
    }
    found
}

#[test]
fn video_shows_in_the_colours_of_the_server_and_only_where_it_says() {
    let Some(h264) = decoder() else { return };
    let (mut c, _) = graphics(Some(h264));
    // The second stream has a key frame too, as after a new start of the server.
    for width in [16, 8] {
        let out = show(&mut c, corral_h264::RED);
        assert_eq!(c.dropped_updates(), 0);
        // The first time the whole screen is new.
        let [(right, 16, data)] = &out[..] else {
            panic!("{} parts", out.len())
        };
        assert_eq!(*right, width);
        for (i, p) in data.as_chunks::<4>().0.iter().enumerate() {
            // BT.709 with the full range. BT.601 would give 235, 28, 15 or so.
            let want = if i % usize::from(width) < 8 {
                [255u8, 0, 0]
            } else {
                [0; 3]
            };
            let off = p.iter().zip(want).map(|(a, b)| a.abs_diff(b)).max();
            assert!(off < Some(4), "{i}: {p:?}");
        }
    }
}

#[test]
fn a_damaged_video_is_an_error_and_never_a_crash() {
    if decoder().is_none() {
        return;
    }
    let red = corral_h264::RED;
    // A picture of 16384 by 16384 must not take a gigabyte.
    let huge = [
        0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x3c, 0xda, 0x00, 0x08, 0x00, 0x20, 0x01, 0x00, 0x40, 0,
    ];
    let mut bad: Vec<Vec<u8>> = vec![
        Vec::new(),
        vec![0; 40],
        b"no video at all".to_vec(),
        // Parameter sets and no picture.
        red[..red.len() - 24].to_vec(),
        [&huge[..], &red[29..]].concat(),
        // The end of the picture is missing.
        red[..red.len() - 8].to_vec(),
    ];
    for at in 4..red.len() {
        for flip in [0x01, 0x80, 0xff] {
            let mut b = red.to_vec();
            b[at] ^= flip;
            bad.push(b);
        }
    }
    let mut refused = 0;
    for (i, b) in bad.iter().enumerate() {
        let (mut c, _) = graphics(corral_h264::decoder());
        show(&mut c, b);
        refused += c.dropped_updates();
        assert!(i > 5 || c.dropped_updates() == 1, "{i} was taken for a picture");
        // The decoder is good again for a new stream.
        show(&mut c, red);
        assert!(c.dropped_updates() <= 1, "{i}");
    }
    assert!(refused > 40, "{refused}");
}

#[test]
fn a_client_says_h264_only_with_a_decoder() {
    use ironrdp_egfx::pdu::{CapabilitySet, GfxPdu};
    let takes = |hello: &[u8]| {
        let Ok(GfxPdu::CapabilitiesAdvertise(a)) = ironrdp::core::decode(hello) else {
            panic!("not a hello")
        };
        let sets: Vec<_> = a.0.iter().flat_map(|c| c.parsed()).collect();
        assert!(!sets.is_empty());
        !matches!(sets[..], [Some(CapabilitySet::V8 { .. })])
    };
    assert!(!takes(&graphics(None).1));
    if let Some(h264) = decoder() {
        assert!(takes(&graphics(Some(h264)).1));
    }
}

/// A WebSocket to the socket of corral-display, in place of Corral's
/// server. Counts what comes from the display.
fn bridge(socket: PathBuf, bytes: Arc<std::sync::atomic::AtomicUsize>) -> String {
    use std::os::unix::net::UnixStream;
    let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let url = format!("ws://{}", listener.local_addr().unwrap());
    std::thread::spawn(move || {
        for tcp in listener.incoming() {
            let (socket, bytes) = (socket.clone(), bytes.clone());
            std::thread::spawn(move || {
                let mut unix = UnixStream::connect(socket).unwrap();
                let mut ws = tungstenite::accept(tcp.unwrap()).unwrap();
                let turn = Some(Duration::from_millis(1));
                ws.get_ref().set_read_timeout(turn).unwrap();
                unix.set_read_timeout(turn).unwrap();
                let mut buf = vec![0; 1 << 18];
                loop {
                    match ws.read() {
                        Ok(Message::Binary(b)) => unix.write_all(&b).unwrap(),
                        Ok(_) => {}
                        Err(Error::Io(e)) if wire::is_quiet(&e) => {}
                        Err(_) => return,
                    }
                    match unix.read(&mut buf) {
                        Ok(0) => return drop(ws.close(None)),
                        Ok(n) => {
                            bytes.fetch_add(n, std::sync::atomic::Ordering::Relaxed);
                            if ws.send(Message::Binary(buf[..n].to_vec().into())).is_err() {
                                return;
                            }
                        }
                        Err(e) if wire::is_quiet(&e) => {}
                        Err(_) => return,
                    }
                }
            });
        }
    });
    url
}

/// Counts pictures and their times, and fails when a test wants it.
struct Watched {
    real: Box<dyn H264Decoder>,
    times: Arc<std::sync::Mutex<Vec<Duration>>>,
    fails_after: usize,
}

impl H264Decoder for Watched {
    fn decode(
        &mut self,
        _: &[u8],
    ) -> ironrdp_egfx::decode::DecoderResult<ironrdp_egfx::decode::DecodedFrame> {
        unreachable!()
    }
    fn decode_yuv420(
        &mut self,
        data: &[u8],
    ) -> ironrdp_egfx::decode::DecoderResult<ironrdp_egfx::decode::Yuv420Frame> {
        let start = Instant::now();
        let mut times = self.times.lock().unwrap();
        if times.len() >= self.fails_after {
            return self.real.decode_yuv420(b"damaged");
        }
        let out = self.real.decode_yuv420(data)?;
        times.push(start.elapsed());
        Ok(out)
    }
    fn supports_yuv420(&self) -> bool {
        true
    }
    fn reset(&mut self) {
        self.real.reset();
    }
}

/// As in display/e2e/film/film.c.
const FRAMES: usize = 500;

/// The picture of display/e2e/film/film.c when it rests at `t`.
fn film(t: usize) -> Vec<u8> {
    let wave = |v: usize| {
        let v = v % 390;
        30 + if v < 195 { v } else { 390 - v } as u8
    };
    let mut out = Vec::with_capacity(1920 * 1080 * 4);
    for y in 0..1080 {
        for x in 0..1920 {
            if (320..1600).contains(&x) && (180..900).contains(&y) {
                out.extend([
                    wave((x * x + y * y) / 1024 + t * 6),
                    wave((x * x + y * 300) / 1024 + t * 4),
                    wave((x * 500 + y * y) / 1024 + t * 9),
                    255,
                ]);
                continue;
            }
            let (dot, letter) = (y % 16, (y / 16 * 7919 + x / 8 * 104_729) % 97);
            let on = dot < 11 && letter > 30 && letter * (dot + 3) * (x % 8 + 5) % 5 < 2;
            out.extend(if on {
                [0x28, 0x1e, 0x14, 255]
            } else {
                [250, 250, 250, 255]
            });
        }
    }
    out
}

/// The mean and the largest difference of a colour.
fn difference(a: &[u8], b: &[u8]) -> (f64, u8) {
    assert_eq!(a.len(), b.len());
    let (mut sum, mut max) = (0u64, 0);
    for (a, b) in a.as_chunks::<4>().0.iter().zip(b.as_chunks::<4>().0) {
        for i in 0..3 {
            let d = a[i].abs_diff(b[i]);
            (sum, max) = (sum + u64::from(d), max.max(d));
        }
    }
    (sum as f64 / (a.len() / 4 * 3) as f64, max)
}

/// QEMU, corral-display and this client. display/e2e/film.sh starts the
/// first two and then this.
#[test]
#[ignore = "needs QEMU and corral-display"]
fn real_film() {
    use std::sync::Mutex;
    use std::sync::atomic::{AtomicUsize, Ordering};
    let bytes = Arc::new(AtomicUsize::new(0));
    let url = bridge(std::env::var("DISPLAY_SOCKET").unwrap().into(), bytes.clone());
    // What the build of the server is for.
    let expect_h264 = std::env::var("DISPLAY_H264").is_ok_and(|v| v == "1");
    #[derive(Default)]
    struct Seen {
        screen: Screen,
        video: Option<Vec<u8>>,
        decoded: usize,
        pictures: Vec<Instant>,
        opened: usize,
    }
    for (round, (name, fails_after)) in [
        ("exact only", None),
        ("H.264", Some(usize::MAX)),
        ("H.264 that breaks", Some(20)),
    ]
    .into_iter()
    .enumerate()
    {
        let times = Arc::new(Mutex::new(Vec::new()));
        let h264 = fails_after.map(|fails_after| {
            Box::new(Watched {
                real: corral_h264::decoder().expect("a decoder"),
                times: times.clone(),
                fails_after,
            }) as _
        });
        let target = Target {
            url: url.clone(),
            token: None,
            guest: "vm".into(),
            login: Login::default(),
            trusted: None,
            integrated: true,
            size: (1920, 1080),
            card: None,
        };
        let seen = Arc::new(Mutex::new(Seen::default()));
        let (theirs, their_times) = (seen.clone(), times.clone());
        let (out, rx) = Outgoing::new();
        let thread = std::thread::spawn(move || {
            run(target, h264, Orders { rx, first: None }, &mut |e| {
                let mut s = theirs.lock().unwrap();
                match e {
                    Event::Open => s.opened += 1,
                    Event::Picture(i, r) => {
                        copy(&mut s.screen, i, r)?;
                        s.pictures.push(Instant::now());
                        let decoded = their_times.lock().unwrap().len();
                        if std::mem::replace(&mut s.decoded, decoded) != decoded {
                            s.video = Some(s.screen.rgba.clone());
                        }
                    }
                    _ => {}
                }
                Ok(())
            })
        });
        // Until the picture is this one.
        let wait = |want: &[u8]| {
            let end = Instant::now() + Duration::from_secs(60);
            loop {
                std::thread::sleep(Duration::from_millis(200));
                let s = seen.lock().unwrap();
                if s.screen.rgba == want {
                    return;
                }
                let (len, pictures) = (s.screen.rgba.len(), s.pictures.len());
                assert!(
                    Instant::now() < end && !thread.is_finished(),
                    "{name}: not the right picture: {len} bytes, {pictures} pictures"
                );
            }
        };
        wait(&film(round * FRAMES));
        bytes.store(0, Ordering::Relaxed);
        seen.lock().unwrap().pictures.clear();
        out.send([vnc::key(0x20, true), vnc::key(0x20, false)].concat());
        let rest = film((round + 1) * FRAMES);
        wait(&rest);
        let mut s = seen.lock().unwrap();
        let took = *s.pictures.last().unwrap() - s.pictures[0];
        println!(
            "{name}: {} pictures in {took:.1?}, the longest wait {:.1?}, {} KiB, {} of them H.264",
            s.pictures.len(),
            s.pictures.windows(2).map(|w| w[1] - w[0]).max().unwrap(),
            bytes.load(Ordering::Relaxed) / 1024,
            s.decoded
        );
        let mut times = times.lock().unwrap();
        if let Some(video) = s.video.take() {
            times.sort();
            println!(
                "  decode: middle {:.1?}, slowest {:.1?}",
                times[times.len() / 2],
                times[times.len() - 1]
            );
            if fails_after == Some(usize::MAX) {
                let (mean, max) = difference(&video, &rest);
                println!("  the last H.264 picture and the exact one: mean {mean:.2}, largest {max}");
                assert!(mean < 2.0, "the colours are not the server's");
            }
        }
        assert_eq!(s.opened, 1, "a second connection is no news for the console");
        assert_eq!(s.decoded > 5, expect_h264 && fails_after.is_some(), "{name}");
        if expect_h264 && fails_after == Some(20) {
            assert_eq!(s.decoded, 20);
        }
        drop(s);
        drop(out);
        assert_eq!(thread.join().unwrap(), End::Closed("Closed.".into()));
    }
}

/// A VM that plays a tone, and this client with the guest's sound on.
/// display/e2e/agent.sh records what this computer plays, and makes the file
/// `SOUND_STOP` when it has heard the tone.
#[test]
#[ignore = "needs a VM with the integrated display and a sound server"]
fn real_sound() {
    let url = bridge(std::env::var("DISPLAY_SOCKET").unwrap().into(), Arc::default());
    let stop = PathBuf::from(std::env::var("SOUND_STOP").unwrap());
    let target = Target {
        url,
        token: None,
        guest: "vm".into(),
        login: Login {
            sound: true,
            ..Login::default()
        },
        trusted: None,
        integrated: true,
        size: (1024, 768),
        card: None,
    };
    let (tx, rx) = std::sync::mpsc::channel();
    let out = connect(target, move |e| {
        match e {
            Event::Open => println!("open"),
            Event::Ended(e) => drop(tx.send(e)),
            _ => {}
        }
        Ok(())
    });
    let end = Instant::now() + Duration::from_secs(120);
    while !stop.exists() {
        assert!(Instant::now() < end, "nobody heard the guest");
        if let Ok(e) = rx.recv_timeout(Duration::from_millis(200)) {
            panic!("the connection ended: {e:?}");
        }
    }
    drop(out);
    assert_eq!(
        rx.recv_timeout(Duration::from_secs(10)),
        Ok(End::Closed("Closed.".into()))
    );
}

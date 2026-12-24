//! H.264 for the integrated display, with a decoder that the computer already
//! has. This program contains none and brings none: who pays for the patents
//! on H.264 is the business of who installed the decoder.
//!
//! On Linux this is FFmpeg's libavcodec, found when it is needed. It is the
//! one library that ordinary distributions and Flatpak's runtime both have,
//! and it uses Cisco's OpenH264 where the distribution builds it that way.
//! Without it, or without H.264 in it, [`decoder`] gives nothing, and the
//! server then sends exact pictures only.

pub use ironrdp_egfx::decode::H264Decoder;

/// A decoder that has shown that it works, if this computer has one.
pub fn decoder() -> Option<Box<dyn H264Decoder>> {
    #[cfg(target_os = "linux")]
    return ffmpeg::decoder().map(|d| Box::new(d) as _);
    #[cfg(not(target_os = "linux"))]
    None
}

/// A whole stream of one red picture, 16 by 16: parameter sets and a key frame.
pub const RED: &[u8] = &[
    0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xc0, 0x0a, 0xd9, 0x1e, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04, 0x00,
    0x00, 0x03, 0x00, 0xc8, 0x3c, 0x48, 0x99, 0x20, 0x00, 0x00, 0x00, 0x01, 0x68, 0xcb, 0x80, 0x43, 0x2c,
    0x80, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84, 0x3a, 0x11, 0x8a, 0x00, 0x02, 0xd3, 0x31, 0xc0, 0x00, 0x45,
    0xd6, 0x38, 0x00, 0x0b, 0x73, 0x60,
];

#[cfg(target_os = "linux")]
mod ffmpeg {
    use ironrdp_egfx::decode::{DecodedFrame, DecoderError, DecoderResult, H264Decoder, Yuv420Frame};
    use libloading::Library;
    use std::ffi::{CStr, c_char, c_int, c_void};
    use std::ptr::{NonNull, null_mut};
    use std::sync::OnceLock;

    /// The versions of libavcodec, newest first: FFmpeg 8 to 4. In all of them
    /// the two structures below start this way. Another one can be different,
    /// so this list grows only after a look at its headers.
    const MAJORS: std::ops::RangeInclusive<u32> = 58..=62;
    /// The most pixels of a picture: 8K. The server's screen is never larger.
    const MAX_PIXELS: i64 = 8192 * 4320;
    /// The most bytes of a picture. It is more than one of that size takes.
    const MAX_BYTES: usize = 32 << 20;
    /// AV_PIX_FMT_YUV420P, and the old name of the same thing with full range.
    const YUV420P: [c_int; 2] = [0, 12];

    /// The start of FFmpeg's AVPacket.
    #[repr(C)]
    struct Packet {
        buf: *mut c_void,
        pts: i64,
        dts: i64,
        data: *mut u8,
        size: c_int,
    }

    /// The start of FFmpeg's AVFrame.
    #[repr(C)]
    struct Frame {
        data: [*mut u8; 8],
        linesize: [c_int; 8],
        extended_data: *mut *mut u8,
        width: c_int,
        height: c_int,
        nb_samples: c_int,
        format: c_int,
    }

    macro_rules! functions {
        ($($name:ident: fn($($arg:ty),*) $(-> $out:ty)?;)*) => {
            /// FFmpeg's functions. The library is never unloaded.
            struct Api {
                $($name: unsafe extern "C" fn($($arg),*) $(-> $out)?,)*
                codec: *const c_void,
            }

            impl Api {
                /// # Safety
                /// The library must be a libavcodec of [`MAJORS`].
                unsafe fn new(lib: &Library) -> Option<Self> {
                    // SAFETY: these are the types that FFmpeg's headers give them.
                    unsafe {
                        Some(Self {
                            $($name: *lib.get(concat!(stringify!($name), "\0").as_bytes()).ok()?,)*
                            codec: std::ptr::null(),
                        })
                    }
                }
            }
        };
    }

    // Those of libavutil come from the one that this libavcodec uses.
    functions! {
        avcodec_version: fn() -> u32;
        avcodec_find_decoder_by_name: fn(*const c_char) -> *const c_void;
        avcodec_alloc_context3: fn(*const c_void) -> *mut c_void;
        avcodec_free_context: fn(*mut *mut c_void);
        avcodec_open2: fn(*mut c_void, *const c_void, *mut *mut c_void) -> c_int;
        avcodec_send_packet: fn(*mut c_void, *const Packet) -> c_int;
        avcodec_receive_frame: fn(*mut c_void, *mut Frame) -> c_int;
        av_packet_alloc: fn() -> *mut Packet;
        av_packet_free: fn(*mut *mut Packet);
        av_packet_unref: fn(*mut Packet);
        av_new_packet: fn(*mut Packet, c_int) -> c_int;
        av_frame_alloc: fn() -> *mut Frame;
        av_frame_free: fn(*mut *mut Frame);
        av_opt_set: fn(*mut c_void, *const c_char, *const c_char, c_int) -> c_int;
        av_opt_set_int: fn(*mut c_void, *const c_char, i64, c_int) -> c_int;
    }

    // SAFETY: functions, and a description of a codec that never changes.
    unsafe impl Send for Api {}
    // SAFETY: as above.
    unsafe impl Sync for Api {}

    /// FFmpeg with a decoder that made the right picture out of [`super::RED`].
    fn api() -> Option<&'static Api> {
        static API: OnceLock<Option<Api>> = OnceLock::new();
        API.get_or_init(|| MAJORS.rev().find_map(load)).as_ref()
    }

    fn load(major: u32) -> Option<Api> {
        // SAFETY: the system's own library, by its name and in the system's own
        // places. Loading it runs nothing but what every program with it runs.
        let lib = unsafe { Library::new(format!("libavcodec.so.{major}")) }.ok()?;
        // SAFETY: that name is this version of libavcodec, and the next lines check it.
        let mut api = unsafe { Api::new(&lib) }?;
        // The functions, and FFmpeg's own state, must stay.
        std::mem::forget(lib);
        // SAFETY: it takes nothing.
        if unsafe { (api.avcodec_version)() } >> 16 != major {
            return None;
        }
        // FFmpeg's own decoder, or Cisco's. Not one of the hardware: some hold
        // pictures back, and not every one says why it fails.
        [c"h264", c"libopenh264"].into_iter().find_map(|name| {
            // SAFETY: a name that ends with a zero.
            api.codec = unsafe { (api.avcodec_find_decoder_by_name)(name.as_ptr()) };
            if api.codec.is_null() {
                return None;
            }
            // A distribution can have an OpenH264 that does nothing.
            let red = Stream::open(&api).ok()?.decode(super::RED).ok()?;
            let is = |row: Option<&[u8]>, want: u8| {
                row.is_some_and(|r| !r.is_empty() && r.iter().all(|v| v.abs_diff(want) < 3))
            };
            (red.width() == 16
                && red.height() == 16
                && is(red.luma_row(15), 54)
                && is(red.u_row(7), 99)
                && is(red.v_row(7), 255))
            .then_some(())
        })?;
        Some(api)
    }

    pub fn decoder() -> Option<Decoder> {
        api().map(|api| Decoder { api, stream: None })
    }

    pub struct Decoder {
        api: &'static Api,
        /// Open from the first picture to the end of the stream, or to an error.
        stream: Option<Stream<'static>>,
    }

    impl H264Decoder for Decoder {
        fn decode(&mut self, data: &[u8]) -> DecoderResult<DecodedFrame> {
            self.decode_yuv420(data).map(|f| f.to_rgba())
        }

        fn decode_yuv420(&mut self, data: &[u8]) -> DecoderResult<Yuv420Frame> {
            let mut stream = match self.stream.take() {
                Some(s) => s,
                None => Stream::open(self.api)?,
            };
            let picture = stream.decode(data)?;
            self.stream = Some(stream);
            Ok(picture)
        }

        /// The library then turns them to RGB as the specification says, and
        /// can do AVC444 too.
        fn supports_yuv420(&self) -> bool {
            true
        }

        fn reset(&mut self) {
            self.stream = None;
        }
    }

    /// One open decoder. The three pointers are its own.
    struct Stream<'a> {
        api: &'a Api,
        context: NonNull<c_void>,
        packet: NonNull<Packet>,
        frame: NonNull<Frame>,
    }

    // SAFETY: FFmpeg's objects may go to another thread, and only one uses them
    // at a time because everything here takes `&mut self`.
    unsafe impl Send for Stream<'_> {}

    impl Drop for Stream<'_> {
        fn drop(&mut self) {
            let (mut c, mut p, mut f) = (self.context.as_ptr(), self.packet.as_ptr(), self.frame.as_ptr());
            // SAFETY: each came from its own function and is freed once.
            unsafe {
                (self.api.av_frame_free)(&mut f);
                (self.api.av_packet_free)(&mut p);
                (self.api.avcodec_free_context)(&mut c);
            }
        }
    }

    fn error(what: &str) -> DecoderError {
        DecoderError::msg(format!("FFmpeg: {what}"))
    }

    fn check(code: c_int, what: &str) -> DecoderResult<()> {
        if code < 0 {
            return Err(error(&format!("{what} ({code})")));
        }
        Ok(())
    }

    impl<'a> Stream<'a> {
        fn open(api: &'a Api) -> DecoderResult<Self> {
            // SAFETY: each function gets what an earlier one made, and `free`
            // takes back what there is if one of them made nothing.
            let s = unsafe {
                let mut context = (api.avcodec_alloc_context3)(api.codec);
                let mut packet = (api.av_packet_alloc)();
                let mut frame = (api.av_frame_alloc)();
                match (NonNull::new(context), NonNull::new(packet), NonNull::new(frame)) {
                    (Some(context), Some(packet), Some(frame)) => Self {
                        api,
                        context,
                        packet,
                        frame,
                    },
                    _ => {
                        (api.av_frame_free)(&mut frame);
                        (api.av_packet_free)(&mut packet);
                        (api.avcodec_free_context)(&mut context);
                        return Err(error("no memory"));
                    }
                }
            };
            s.set(c"max_pixels", MAX_PIXELS)?;
            // More threads would hold pictures back.
            s.set(c"threads", 1)?;
            // A damaged picture is an error, and not something that looks like it.
            for (name, value) in [(c"flags", c"+low_delay"), (c"err_detect", c"+explode")] {
                // SAFETY: a context, and texts that end with a zero.
                let set = unsafe { (api.av_opt_set)(s.context.as_ptr(), name.as_ptr(), value.as_ptr(), 0) };
                check(set, "an option is missing")?;
            }
            // SAFETY: the codec that the context was made for, and no options.
            check(
                unsafe { (api.avcodec_open2)(s.context.as_ptr(), api.codec, null_mut()) },
                "the decoder does not start",
            )?;
            Ok(s)
        }

        fn set(&self, name: &CStr, value: i64) -> DecoderResult<()> {
            // SAFETY: a context, and a name that ends with a zero.
            check(
                unsafe { (self.api.av_opt_set_int)(self.context.as_ptr(), name.as_ptr(), value, 0) },
                "an option is missing",
            )
        }

        /// Gives the picture that `data` has, and no earlier one.
        fn decode(&mut self, data: &[u8]) -> DecoderResult<Yuv420Frame> {
            if data.is_empty() || data.len() > MAX_BYTES {
                return Err(error("the size of the data is wrong"));
            }
            let (context, packet, frame) = (self.context.as_ptr(), self.packet.as_ptr(), self.frame.as_ptr());
            // SAFETY: `av_new_packet` makes room for `data` and for the zeros
            // that decoders read after it. `receive_frame` empties the frame
            // first, so nothing of an earlier picture is left in it.
            unsafe {
                check((self.api.av_new_packet)(packet, data.len() as c_int), "no memory")?;
                std::ptr::copy_nonoverlapping(data.as_ptr(), (*packet).data, data.len());
                let sent = (self.api.avcodec_send_packet)(context, packet);
                (self.api.av_packet_unref)(packet);
                check(sent, "the data is damaged")?;
                check(
                    (self.api.avcodec_receive_frame)(context, frame),
                    "the data has no picture",
                )?;
            }
            // SAFETY: FFmpeg filled it, and nothing changes it before the next call.
            unsafe { copy(&*frame) }
        }
    }

    /// # Safety
    /// The frame must be one that FFmpeg gave.
    unsafe fn copy(f: &Frame) -> DecoderResult<Yuv420Frame> {
        let (Ok(width), Ok(height)) = (u16::try_from(f.width), u16::try_from(f.height)) else {
            return Err(error("the picture is too large"));
        };
        if width == 0 || height == 0 || !YUV420P.contains(&f.format) {
            return Err(error("this kind of picture does not work here"));
        }
        let plane = |i: usize, w: usize, h: usize| {
            let stride = f.linesize[i] as isize;
            if f.data[i].is_null() || stride.unsigned_abs() < w {
                return Err(error("the picture is damaged"));
            }
            let mut out = Vec::with_capacity(w * h);
            for y in 0..h as isize {
                // SAFETY: for this format a plane has `h` rows, `stride` bytes
                // apart, and each has at least `w` bytes.
                out.extend_from_slice(unsafe { std::slice::from_raw_parts(f.data[i].offset(y * stride), w) });
            }
            Ok(out)
        };
        let (w, h) = (usize::from(width), usize::from(height));
        let (cw, ch) = (w.div_ceil(2), h.div_ceil(2));
        Yuv420Frame::new(
            width,
            height,
            plane(0, w, h)?,
            w,
            plane(1, cw, ch)?,
            plane(2, cw, ch)?,
            cw,
        )
    }
}

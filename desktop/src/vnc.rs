//! The RFB (VNC) protocol, client side: RFC 6143 version 3.8, with raw,
//! copy-rectangle and ZRLE pictures and guest display resizing.
//!
//! [`Rfb`] is a state machine that takes bytes in and gives bytes out, so the
//! tests can run it without a network.

use flate2::{Decompress, FlushDecompress, Status};

/// A picture larger than this is a broken or hostile server, not a display.
const MAX_SIDE: usize = 16_384;
const MAX_PIXELS: usize = 64 << 20;
const MAX_TEXT: usize = 1 << 20;
const MAX_PACKED: usize = 256 << 20;

const RAW: i32 = 0;
const COPY_RECT: i32 = 1;
const ZRLE: i32 = 16;
const DESKTOP_SIZE: i32 = -223;
const EXTENDED_DESKTOP_SIZE: i32 = -308;

#[derive(Default)]
pub struct Screen {
    pub w: usize,
    pub h: usize,
    pub rgba: Vec<u8>,
    /// Rectangles that changed since the picture was last shown: x, y, w, h.
    pub dirty: Vec<[u32; 4]>,
}

impl Screen {
    /// Copies rectangles from a picture of another protocol: x, y, w, h.
    pub fn copy_from(&mut self, w: usize, h: usize, rgba: &[u8], rects: &[[usize; 4]]) -> Result<(), String> {
        if (w, h) != (self.w, self.h) {
            self.resize(w, h)?;
        }
        for &[x, y, rw, rh] in rects {
            let (x, y) = (x.min(w), y.min(h));
            let r = Rect {
                x,
                y,
                w: rw.min(w - x),
                h: rh.min(h - y),
            };
            if r.w == 0 || r.h == 0 {
                continue;
            }
            for row in r.y..r.y + r.h {
                let at = (row * w + r.x) * 4..(row * w + r.x + r.w) * 4;
                let Some(from) = rgba.get(at.clone()) else { break };
                self.rgba[at.clone()].copy_from_slice(from);
                // The fourth byte is not always opaque in what a guest sends.
                self.rgba[at]
                    .as_chunks_mut::<4>()
                    .0
                    .iter_mut()
                    .for_each(|p| p[3] = 255);
            }
            self.mark(r);
        }
        Ok(())
    }

    fn resize(&mut self, w: usize, h: usize) -> Result<(), String> {
        if w > MAX_SIDE || h > MAX_SIDE || w * h > MAX_PIXELS {
            return Err(format!("The guest's display is too large ({w} × {h})."));
        }
        let mut rgba = [0, 0, 0, 255].repeat(w * h);
        for y in 0..h.min(self.h) {
            let n = w.min(self.w) * 4;
            rgba[y * w * 4..][..n].copy_from_slice(&self.rgba[y * self.w * 4..][..n]);
        }
        *self = Self {
            w,
            h,
            rgba,
            dirty: vec![[0, 0, w as u32, h as u32]],
        };
        Ok(())
    }

    fn mark(&mut self, r: Rect) {
        if self.dirty.len() > 256 {
            self.dirty = vec![[0, 0, self.w as u32, self.h as u32]];
        }
        self.dirty.push([r.x as u32, r.y as u32, r.w as u32, r.h as u32]);
    }

    #[inline]
    fn put(&mut self, x: usize, y: usize, c: [u8; 3]) {
        let i = (y * self.w + x) * 4;
        self.rgba[i..i + 3].copy_from_slice(&c);
    }

    fn fill(&mut self, r: Rect, c: [u8; 3]) {
        for y in r.y..r.y + r.h {
            for px in self.rgba[(y * self.w + r.x) * 4..][..r.w * 4]
                .as_chunks_mut::<4>()
                .0
            {
                px[..3].copy_from_slice(&c);
            }
        }
    }
}

#[derive(Clone, Copy, Debug)]
struct Rect {
    x: usize,
    y: usize,
    w: usize,
    h: usize,
}

#[derive(PartialEq, Debug)]
enum Stage {
    Version,
    Security,
    SecurityResult,
    Init,
    Message,
    Rects(u16),
}

pub struct Rfb {
    stage: Stage,
    input: Vec<u8>,
    at: usize,
    zlib: Decompress,
    pub screen: Screen,
    pub name: String,
    /// The guest accepts a new display size.
    pub can_resize: bool,
    /// It takes text from [`clipboard`] and pictures from [`picture`].
    pub can_paste: bool,
    /// The last text the guest copied. The client shows it only when asked.
    pub guest_text: Option<String>,
    /// The same for a picture, as a PNG. Only one of the two is there.
    pub guest_picture: Option<Vec<u8>>,
    screen_id: u32,
}

/// `None` means that more bytes are needed.
type Step<T> = Result<Option<T>, String>;

macro_rules! need {
    ($e:expr) => {
        match $e {
            Some(v) => v,
            None => return Ok(None),
        }
    };
}

fn be16(b: &[u8]) -> u16 {
    u16::from_be_bytes([b[0], b[1]])
}

fn be32(b: &[u8]) -> u32 {
    u32::from_be_bytes([b[0], b[1], b[2], b[3]])
}

impl Default for Rfb {
    fn default() -> Self {
        Self {
            stage: Stage::Version,
            input: Vec::new(),
            at: 0,
            zlib: Decompress::new(true),
            screen: Screen::default(),
            name: String::new(),
            can_resize: false,
            can_paste: false,
            guest_text: None,
            guest_picture: None,
            screen_id: 0,
        }
    }
}

impl Rfb {
    /// The picture comes from another protocol, which has signed in.
    /// The guest copied this text. It replaces a picture.
    pub fn copied_text(&mut self, text: String) {
        (self.guest_text, self.guest_picture) = (Some(text), None);
    }

    /// The guest copied this picture, a PNG. It replaces a text.
    pub fn copied_picture(&mut self, png: Vec<u8>) {
        (self.guest_text, self.guest_picture) = (None, Some(png));
    }

    pub fn open_as_picture(&mut self) {
        self.stage = Stage::Message;
    }

    pub fn ready(&self) -> bool {
        matches!(self.stage, Stage::Message | Stage::Rects(_))
    }

    /// Takes bytes from the server. Returns the bytes to send back.
    pub fn feed(&mut self, bytes: &[u8]) -> Result<Vec<u8>, String> {
        self.input.extend_from_slice(bytes);
        let mut out = Vec::new();
        while self.step(&mut out)?.is_some() {}
        self.input.drain(..self.at);
        self.at = 0;
        Ok(out)
    }

    fn peek(&self, n: usize) -> Option<&[u8]> {
        self.input.get(self.at..self.at + n)
    }

    fn step(&mut self, out: &mut Vec<u8>) -> Step<()> {
        match self.stage {
            Stage::Version => {
                let v = need!(self.peek(12)).to_vec();
                if !v.starts_with(b"RFB ") {
                    return Err("The server did not answer as a VNC display.".into());
                }
                if &v[4..11] < b"003.008".as_slice() {
                    return Err("The guest's VNC version is too old for this client.".into());
                }
                self.at += 12;
                out.extend_from_slice(b"RFB 003.008\n");
                self.stage = Stage::Security;
            }
            Stage::Security => {
                let n = need!(self.peek(1))[0] as usize;
                if n == 0 {
                    return self.refusal(1);
                }
                let kinds = &need!(self.peek(1 + n))[1..];
                if !kinds.contains(&1) {
                    return Err(
                        "The guest's display asks for a password, which this client does not support.".into(),
                    );
                }
                self.at += 1 + n;
                out.push(1);
                self.stage = Stage::SecurityResult;
            }
            Stage::SecurityResult => {
                if be32(need!(self.peek(4))) != 0 {
                    return self.refusal(4);
                }
                self.at += 4;
                out.push(1); // Share the display: do not disconnect other people.
                self.stage = Stage::Init;
            }
            Stage::Init => {
                let head = need!(self.peek(24));
                let (w, h, n) = (
                    be16(head) as usize,
                    be16(&head[2..]) as usize,
                    be32(&head[20..]) as usize,
                );
                if n > MAX_TEXT {
                    return Err("The guest's display sent a bad name.".into());
                }
                self.name = String::from_utf8_lossy(&need!(self.peek(24 + n))[24..]).into_owned();
                self.at += 24 + n;
                self.screen.resize(w, h)?;
                // SetPixelFormat: 32 bits, little-endian, bytes in the order R G B x.
                out.extend_from_slice(&[
                    0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 0, 8, 16, 0, 0, 0,
                ]);
                let encodings = [ZRLE, COPY_RECT, RAW, DESKTOP_SIZE, EXTENDED_DESKTOP_SIZE];
                out.extend_from_slice(&[2, 0, 0, encodings.len() as u8]);
                for e in encodings {
                    out.extend_from_slice(&e.to_be_bytes());
                }
                self.request(false, out);
                self.stage = Stage::Message;
            }
            Stage::Message => match need!(self.peek(1))[0] {
                0 => {
                    let n = be16(&need!(self.peek(4))[2..]);
                    self.at += 4;
                    self.stage = Stage::Rects(n);
                }
                1 => {
                    let n = be16(&need!(self.peek(6))[4..]) as usize;
                    need!(self.peek(6 + n * 6));
                    self.at += 6 + n * 6;
                }
                2 => self.at += 1,
                3 => {
                    let n = be32(&need!(self.peek(8))[4..]) as usize;
                    if n > MAX_TEXT {
                        return Err("The guest sent too much clipboard text.".into());
                    }
                    let text = &need!(self.peek(8 + n))[8..];
                    self.copied_text(text.iter().map(|&b| b as char).collect()); // Latin-1.
                    self.at += 8 + n;
                }
                kind => return Err(format!("The guest's display sent an unknown message ({kind}).")),
            },
            Stage::Rects(0) => {
                self.request(true, out);
                self.stage = Stage::Message;
            }
            Stage::Rects(n) => {
                need!(self.rect()?);
                self.stage = Stage::Rects(n - 1);
            }
        }
        Ok(Some(()))
    }

    /// The server's own words for a refusal: a length, then the text.
    fn refusal(&mut self, skip: usize) -> Step<()> {
        let n = be32(&need!(self.peek(skip + 4))[skip..]) as usize;
        let text = need!(self.peek(skip + 4 + n.min(4096)));
        Err(format!(
            "The guest's display refused: {}",
            String::from_utf8_lossy(&text[skip + 4..])
        ))
    }

    fn request(&self, incremental: bool, out: &mut Vec<u8>) {
        out.extend_from_slice(&[3, incremental as u8, 0, 0, 0, 0]);
        out.extend_from_slice(&(self.screen.w as u16).to_be_bytes());
        out.extend_from_slice(&(self.screen.h as u16).to_be_bytes());
    }

    fn rect(&mut self) -> Step<()> {
        let head = need!(self.peek(12));
        let r = Rect {
            x: be16(head) as usize,
            y: be16(&head[2..]) as usize,
            w: be16(&head[4..]) as usize,
            h: be16(&head[6..]) as usize,
        };
        let encoding = be32(&head[8..]) as i32;
        match encoding {
            DESKTOP_SIZE => {
                self.at += 12;
                self.screen.resize(r.w, r.h)?;
                return Ok(Some(()));
            }
            EXTENDED_DESKTOP_SIZE => {
                let n = need!(self.peek(16))[12] as usize;
                let body = need!(self.peek(16 + n * 16));
                let id = if n > 0 { be32(&body[16..]) } else { 0 };
                self.at += 16 + n * 16;
                self.screen_id = id;
                self.can_resize = true;
                // A non-zero y means that the guest refused a new size.
                if r.y == 0 && (r.w, r.h) != (self.screen.w, self.screen.h) {
                    self.screen.resize(r.w, r.h)?;
                }
                return Ok(Some(()));
            }
            _ => {}
        }
        if r.x + r.w > self.screen.w || r.y + r.h > self.screen.h {
            return Err("The guest's display sent a picture outside the screen.".into());
        }
        match encoding {
            RAW => {
                let n = r.w * r.h * 4;
                need!(self.peek(12 + n));
                let from = self.at + 12;
                for y in 0..r.h {
                    let src = &self.input[from + y * r.w * 4..][..r.w * 4];
                    let to = ((r.y + y) * self.screen.w + r.x) * 4;
                    let dst = &mut self.screen.rgba[to..][..r.w * 4];
                    dst.copy_from_slice(src);
                    dst.as_chunks_mut::<4>().0.iter_mut().for_each(|p| p[3] = 255);
                }
                self.at += 12 + n;
            }
            COPY_RECT => {
                let b = &need!(self.peek(16))[12..];
                let (sx, sy) = (be16(b) as usize, be16(&b[2..]) as usize);
                if sx + r.w > self.screen.w || sy + r.h > self.screen.h {
                    return Err("The guest's display copied from outside the screen.".into());
                }
                let stride = self.screen.w * 4;
                let mut row = |y: usize| {
                    let from = (sy + y) * stride + sx * 4;
                    self.screen
                        .rgba
                        .copy_within(from..from + r.w * 4, (r.y + y) * stride + r.x * 4);
                };
                // The areas can overlap: copy the far rows first when moving down.
                if sy < r.y {
                    (0..r.h).rev().for_each(&mut row)
                } else {
                    (0..r.h).for_each(&mut row)
                }
                self.at += 16;
            }
            ZRLE => {
                let n = be32(&need!(self.peek(16))[12..]) as usize;
                if n > MAX_PACKED {
                    return Err("The guest's display sent a picture that is too large.".into());
                }
                need!(self.peek(16 + n));
                let from = self.at + 16;
                // At most one palette or mode byte plus three bytes a pixel, with some room.
                let limit = r.w * r.h * 4 + (r.w / 64 + 1) * (r.h / 64 + 1) * 400 + 64;
                let tiles = inflate(&mut self.zlib, &self.input[from..from + n], limit)?;
                zrle(&mut self.screen, r, &tiles)?;
                self.at += 16 + n;
            }
            e => {
                return Err(format!(
                    "The guest's display used an unknown picture format ({e})."
                ));
            }
        }
        self.screen.mark(r);
        Ok(Some(()))
    }

    /// Asks the guest for a new display size.
    pub fn set_size(&self, w: u16, h: u16) -> Vec<u8> {
        let mut m = vec![251, 0];
        m.extend_from_slice(&w.to_be_bytes());
        m.extend_from_slice(&h.to_be_bytes());
        m.extend_from_slice(&[1, 0]);
        m.extend_from_slice(&self.screen_id.to_be_bytes());
        m.extend_from_slice(&[0, 0, 0, 0]);
        m.extend_from_slice(&w.to_be_bytes());
        m.extend_from_slice(&h.to_be_bytes());
        m.extend_from_slice(&[0; 4]);
        m
    }
}

pub fn key(sym: u32, down: bool) -> Vec<u8> {
    let mut m = vec![4, down as u8, 0, 0];
    m.extend_from_slice(&sym.to_be_bytes());
    m
}

pub fn pointer(buttons: u8, x: u16, y: u16) -> Vec<u8> {
    let mut m = vec![5, buttons];
    m.extend_from_slice(&x.to_be_bytes());
    m.extend_from_slice(&y.to_be_bytes());
    m
}

/// What a person does to a display. The consoles write it as RFB messages, and
/// Remote Desktop reads it back from them.
#[derive(Clone, Debug, PartialEq)]
pub enum Act {
    Key {
        sym: u32,
        down: bool,
    },
    Pointer {
        buttons: u8,
        x: u16,
        y: u16,
    },
    Size {
        w: u16,
        h: u16,
    },
    /// The clipboard, because a person asked for it.
    Clipboard(String),
    /// A picture of the clipboard as a PNG, because a person asked for it.
    Picture(Vec<u8>),
}

/// Text for the guest's clipboard. Only for [`acts`]: a VNC server reads other text.
pub fn clipboard(text: &str) -> Vec<u8> {
    let mut m = vec![6, 0, 0, 0];
    m.extend_from_slice(&(text.len() as u32).to_be_bytes());
    m.extend_from_slice(text.as_bytes());
    m
}

/// A PNG for the guest's clipboard. Only for [`acts`], like [`clipboard`].
pub fn picture(png: &[u8]) -> Vec<u8> {
    let mut m = vec![252, 0, 0, 0];
    m.extend_from_slice(&(png.len() as u32).to_be_bytes());
    m.extend_from_slice(png);
    m
}

pub fn acts(mut b: &[u8]) -> Vec<Act> {
    let mut out = Vec::new();
    while let Some(kind) = b.first() {
        let (len, act) = match kind {
            4 if b.len() >= 8 => (
                8,
                Act::Key {
                    sym: be32(&b[4..]),
                    down: b[1] != 0,
                },
            ),
            5 if b.len() >= 6 => (
                6,
                Act::Pointer {
                    buttons: b[1],
                    x: be16(&b[2..]),
                    y: be16(&b[4..]),
                },
            ),
            251 if b.len() >= 24 => (
                24,
                Act::Size {
                    w: be16(&b[2..]),
                    h: be16(&b[4..]),
                },
            ),
            6 if b.len() >= 8 && b.len() - 8 >= be32(&b[4..]) as usize => {
                let end = 8 + be32(&b[4..]) as usize;
                (end, Act::Clipboard(String::from_utf8_lossy(&b[8..end]).into()))
            }
            252 if b.len() >= 8 && b.len() - 8 >= be32(&b[4..]) as usize => {
                let end = 8 + be32(&b[4..]) as usize;
                (end, Act::Picture(b[8..end].to_vec()))
            }
            _ => break,
        };
        out.push(act);
        b = &b[len..];
    }
    out
}

/// One zlib stream runs through the whole connection. Each rectangle ends on a flush.
fn inflate(z: &mut Decompress, src: &[u8], limit: usize) -> Result<Vec<u8>, String> {
    let bad = || "The guest's display sent a damaged picture.".to_string();
    let mut out = Vec::with_capacity((src.len() * 4).clamp(4096, limit.max(4096)));
    let start = z.total_in();
    loop {
        let used = (z.total_in() - start) as usize;
        if out.len() == out.capacity() {
            out.reserve(out.len().max(4096));
        }
        let before = out.len();
        let status = z
            .decompress_vec(&src[used..], &mut out, FlushDecompress::Sync)
            .map_err(|_| bad())?;
        if out.len() > limit {
            return Err(bad());
        }
        let now = (z.total_in() - start) as usize;
        if status == Status::StreamEnd || (now == src.len() && out.len() < out.capacity()) {
            return Ok(out);
        }
        if now == used && out.len() == before && status == Status::BufError {
            return Err(bad());
        }
    }
}

struct Tiles<'a>(&'a [u8]);

impl Tiles<'_> {
    fn byte(&mut self) -> Result<u8, String> {
        let (&b, rest) = self
            .0
            .split_first()
            .ok_or("The guest's display sent a short picture.")?;
        self.0 = rest;
        Ok(b)
    }

    fn colour(&mut self) -> Result<[u8; 3], String> {
        Ok([self.byte()?, self.byte()?, self.byte()?])
    }

    fn run(&mut self) -> Result<usize, String> {
        let mut n = 1;
        loop {
            let b = self.byte()?;
            n += b as usize;
            if b != 255 {
                return Ok(n);
            }
            if n > 64 * 64 {
                return Err("The guest's display sent a run that is too long.".into());
            }
        }
    }
}

fn zrle(s: &mut Screen, r: Rect, data: &[u8]) -> Result<(), String> {
    let mut t = Tiles(data);
    for ty in (0..r.h).step_by(64) {
        for tx in (0..r.w).step_by(64) {
            tile(
                s,
                Rect {
                    x: r.x + tx,
                    y: r.y + ty,
                    w: (r.w - tx).min(64),
                    h: (r.h - ty).min(64),
                },
                &mut t,
            )?;
        }
    }
    Ok(())
}

fn tile(s: &mut Screen, r: Rect, t: &mut Tiles) -> Result<(), String> {
    let mode = t.byte()?;
    let size = r.w * r.h;
    let palette = (0..mode & 0x7f).map(|_| if mode == 128 { Ok([0; 3]) } else { t.colour() });
    match mode {
        0 => {
            for i in 0..size {
                let c = t.colour()?;
                s.put(r.x + i % r.w, r.y + i / r.w, c);
            }
        }
        1 => {
            let c = t.colour()?;
            s.fill(r, c);
        }
        2..=16 => {
            let palette = palette.collect::<Result<Vec<_>, _>>()?;
            let bits = match mode {
                2 => 1,
                3..=4 => 2,
                _ => 4,
            };
            for y in 0..r.h {
                let (mut byte, mut left) = (0u8, 0);
                for x in 0..r.w {
                    if left == 0 {
                        byte = t.byte()?;
                        left = 8;
                    }
                    left -= bits;
                    let i = (byte >> left) as usize & ((1 << bits) - 1);
                    let c = palette
                        .get(i)
                        .ok_or("The guest's display used an unknown colour.")?;
                    s.put(r.x + x, r.y + y, *c);
                }
            }
        }
        128 | 130..=255 => {
            let palette = palette.collect::<Result<Vec<_>, _>>()?;
            let mut i = 0;
            while i < size {
                let (c, n) = if mode == 128 {
                    (t.colour()?, t.run()?)
                } else {
                    let b = t.byte()?;
                    let c = palette
                        .get(b as usize & 0x7f)
                        .ok_or("The guest's display used an unknown colour.")?;
                    (*c, if b & 0x80 != 0 { t.run()? } else { 1 })
                };
                if i + n > size {
                    return Err("The guest's display sent a run that is too long.".into());
                }
                for p in i..i + n {
                    s.put(r.x + p % r.w, r.y + p / r.w, c);
                }
                i += n;
            }
        }
        m => return Err(format!("The guest's display used an unknown tile ({m}).")),
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use flate2::{Compress, Compression, FlushCompress};

    fn hello(w: u16, h: u16) -> Vec<u8> {
        let mut m = b"RFB 003.008\n".to_vec();
        m.extend([1, 1, 0, 0, 0, 0]);
        m.extend(w.to_be_bytes());
        m.extend(h.to_be_bytes());
        m.extend([0; 16]);
        m.extend([0, 0, 0, 2, b'v', b'm']);
        m
    }

    fn open(w: u16, h: u16) -> Rfb {
        let mut r = Rfb::default();
        r.feed(&hello(w, h)).unwrap();
        r
    }

    fn update(x: u16, y: u16, w: u16, h: u16, encoding: i32, body: &[u8]) -> Vec<u8> {
        let mut m = vec![0, 0, 0, 1];
        for v in [x, y, w, h] {
            m.extend(v.to_be_bytes());
        }
        m.extend(encoding.to_be_bytes());
        m.extend(body);
        m
    }

    fn at(r: &Rfb, x: usize, y: usize) -> [u8; 4] {
        r.screen.rgba[(y * r.screen.w + x) * 4..][..4].try_into().unwrap()
    }

    fn packed(z: &mut Compress, tiles: &[u8]) -> Vec<u8> {
        let mut out = Vec::with_capacity(tiles.len() * 2 + 256);
        z.compress_vec(tiles, &mut out, FlushCompress::Sync).unwrap();
        [&(out.len() as u32).to_be_bytes()[..], &out].concat()
    }

    #[test]
    fn the_handshake_works_one_byte_at_a_time() {
        let mut r = Rfb::default();
        let mut out = Vec::new();
        for b in hello(8, 4) {
            out.extend(r.feed(&[b]).unwrap());
        }
        assert!(r.ready());
        assert_eq!((r.screen.w, r.screen.h, r.name.as_str()), (8, 4, "vm"));
        assert!(out.starts_with(b"RFB 003.008\n\x01\x01"));
        assert!(
            out.ends_with(&[3, 0, 0, 0, 0, 0, 0, 8, 0, 4]),
            "asks for the whole picture"
        );
    }

    #[test]
    fn a_password_or_a_refusal_is_explained() {
        let mut r = Rfb::default();
        r.feed(b"RFB 003.008\n").unwrap();
        assert!(r.feed(&[1, 2]).unwrap_err().contains("password"));
        let mut r = Rfb::default();
        r.feed(b"RFB 003.008\n").unwrap();
        assert!(
            r.feed(&[0, 0, 0, 0, 4, b'b', b'u', b's', b'y'])
                .unwrap_err()
                .ends_with("busy")
        );
    }

    #[test]
    fn raw_then_copy() {
        let mut r = open(4, 4);
        let out = r
            .feed(&update(0, 0, 2, 1, RAW, &[1, 2, 3, 0, 4, 5, 6, 0]))
            .unwrap();
        assert_eq!(at(&r, 1, 0), [4, 5, 6, 255]);
        assert_eq!(out, [3, 1, 0, 0, 0, 0, 0, 4, 0, 4], "asks for the next change");
        r.feed(&update(1, 2, 2, 1, COPY_RECT, &[0, 0, 0, 0])).unwrap();
        assert_eq!(at(&r, 2, 2), [4, 5, 6, 255]);
    }

    #[test]
    fn a_copy_down_over_itself_keeps_the_source() {
        let mut r = open(1, 3);
        r.feed(&update(0, 0, 1, 3, RAW, &[1, 0, 0, 0, 2, 0, 0, 0, 3, 0, 0, 0]))
            .unwrap();
        r.feed(&update(0, 1, 1, 2, COPY_RECT, &[0, 0, 0, 0])).unwrap();
        assert_eq!([at(&r, 0, 0)[0], at(&r, 0, 1)[0], at(&r, 0, 2)[0]], [1, 1, 2]);
    }

    #[test]
    fn every_zrle_tile_kind_and_one_stream_for_all() {
        let mut r = open(66, 2);
        let mut z = Compress::new(Compression::default(), true);
        // A solid 64 × 2 tile, then a raw 2 × 2 tile.
        let tiles = [&[1, 9, 8, 7][..], &[0, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4, 4]].concat();
        r.feed(&update(0, 0, 66, 2, ZRLE, &packed(&mut z, &tiles)))
            .unwrap();
        assert_eq!(at(&r, 63, 1), [9, 8, 7, 255]);
        assert_eq!(at(&r, 65, 1), [4, 4, 4, 255]);
        // Two colours, one bit a pixel, each row on its own byte.
        let body = packed(&mut z, &[2, 0, 0, 0, 5, 5, 5, 0b0100_0000, 0b1000_0000]);
        r.feed(&update(0, 0, 2, 2, ZRLE, &body)).unwrap();
        assert_eq!(
            [at(&r, 0, 0)[0], at(&r, 1, 0)[0], at(&r, 0, 1)[0], at(&r, 1, 1)[0]],
            [0, 5, 5, 0]
        );
        // Plain runs: three of one colour, one of another.
        let body = packed(&mut z, &[128, 6, 6, 6, 2, 7, 7, 7, 0]);
        r.feed(&update(0, 0, 2, 2, ZRLE, &body)).unwrap();
        assert_eq!([at(&r, 0, 1)[0], at(&r, 1, 1)[0]], [6, 7]);
        // Palette runs.
        let body = packed(&mut z, &[130, 1, 1, 1, 2, 2, 2, 0x81, 2, 0]);
        r.feed(&update(0, 0, 2, 2, ZRLE, &body)).unwrap();
        assert_eq!([at(&r, 0, 0)[0], at(&r, 0, 1)[0], at(&r, 1, 1)[0]], [2, 2, 1]);
    }

    #[test]
    fn a_large_zrle_picture_decodes() {
        let (w, h) = (640u16, 480u16);
        let mut r = open(w, h);
        let mut tiles = Vec::new();
        for ty in (0..h).step_by(64) {
            for tx in (0..w).step_by(64) {
                tiles.push(0);
                for y in ty..(ty + 64).min(h) {
                    for x in tx..(tx + 64).min(w) {
                        tiles.extend([x as u8, y as u8, (x ^ y) as u8]);
                    }
                }
            }
        }
        let mut z = Compress::new(Compression::fast(), true);
        r.feed(&update(0, 0, w, h, ZRLE, &packed(&mut z, &tiles)))
            .unwrap();
        for (x, y) in [(0, 0), (639, 479), (300, 200)] {
            assert_eq!(at(&r, x, y), [x as u8, y as u8, (x ^ y) as u8, 255]);
        }
    }

    #[test]
    fn a_hostile_server_gets_an_error_not_a_crash() {
        let mut z = Compress::new(Compression::default(), true);
        let long_run = packed(&mut z, &[128, 6, 6, 6, 200]);
        for bad in [
            update(3, 0, 2, 1, RAW, &[0; 8]),
            update(0, 0, 1, 1, COPY_RECT, &[0, 9, 0, 9]),
            update(0, 0, 65535, 65535, DESKTOP_SIZE, &[]),
            update(0, 0, 2, 2, ZRLE, &long_run),
            update(0, 0, 2, 2, ZRLE, &[0, 0, 0, 3, 1, 2, 3]),
            update(0, 0, 2, 2, 77, &[]),
            vec![9],
            vec![3, 0, 0, 0, 255, 255, 255, 255],
        ] {
            assert!(open(4, 4).feed(&bad).is_err(), "{bad:?}");
        }
    }

    #[test]
    fn a_new_display_size_keeps_the_picture() {
        let mut r = open(2, 2);
        r.feed(&update(0, 0, 1, 1, RAW, &[7, 7, 7, 0])).unwrap();
        let body = [&[1, 0, 0, 0][..], &[0, 0, 0, 5], &[0; 12]].concat();
        r.feed(&update(0, 0, 3, 3, EXTENDED_DESKTOP_SIZE, &body)).unwrap();
        assert_eq!((r.screen.w, r.screen.h, r.can_resize), (3, 3, true));
        assert_eq!(at(&r, 0, 0), [7, 7, 7, 255]);
        assert_eq!(&r.set_size(800, 600)[8..12], [0, 0, 0, 5]);
    }
}

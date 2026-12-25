//! The machine's screen and pointer, as QEMU tells about them.

use crate::console::Feed;
use crate::vnc::Screen;
use qemu_display::{
    ConsoleListenerHandler, ConsoleListenerMapHandler, Cursor, MouseSet, Scanout, ScanoutDMABUF, ScanoutMap,
    Update, UpdateDMABUF, UpdateMap,
};
use std::fs::File;
use std::os::unix::fs::FileExt;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

/// What a console learns beside the picture itself.
#[derive(Debug, PartialEq)]
pub enum Seen {
    /// The feed has something new.
    Picture,
    Shape(Shape),
    /// Where the corner of the guest's pointer is, and if it shows.
    Place {
        x: i32,
        y: i32,
        on: bool,
    },
    Failed(String),
}

/// Takes what is seen, on any thread.
pub type Tell = Arc<dyn Fn(Seen) + Send + Sync>;

/// The picture of the guest's pointer.
#[derive(Clone, Debug, PartialEq)]
pub struct Shape {
    pub size: (u32, u32),
    pub hot: (u32, u32),
    pub rgba: Vec<u8>,
}

const ON_GPU: &str = "This app cannot show the 3D picture of this machine yet. \
    Use SSH or the serial terminal.";

/// Memory that QEMU draws in.
struct Shared {
    memory: File,
    start: u64,
    size: (usize, usize),
    stride: usize,
    format: u32,
}

#[derive(Clone)]
pub struct Painter {
    feed: Arc<Feed>,
    on: Tell,
    shared: Arc<Mutex<Option<Shared>>>,
    /// The picture is on the GPU, where this app cannot read it.
    on_gpu: Arc<AtomicBool>,
    size: Arc<Mutex<(usize, usize)>>,
}

impl Painter {
    pub fn new(feed: Arc<Feed>, on: Tell) -> Self {
        Self {
            feed,
            on,
            shared: Arc::default(),
            size: Arc::default(),
            on_gpu: Arc::default(),
        }
    }

    /// No picture that this app can show will come.
    pub fn is_on_gpu(&self) -> bool {
        self.on_gpu.load(Ordering::Acquire)
    }

    fn paint(&self, size: (usize, usize), rect: [usize; 4], data: &[u8], stride: usize, format: u32) {
        let mut rfb = self.feed.rfb();
        rfb.can_resize |= !rfb.ready();
        rfb.open_as_picture();
        let painted = paint(&mut rfb.screen, size, rect, data, stride, format);
        let same = rfb.screen.dirty.is_empty();
        drop(rfb);
        if let Err(e) = painted {
            return (self.on)(Seen::Failed(e));
        }
        if same {
            return;
        }
        // One update can take many pictures. The next one waits for it.
        if !self.feed.queued.swap(true, Ordering::AcqRel) {
            (self.on)(Seen::Picture);
        }
    }

    fn paint_shared(&self, rect: [usize; 4]) {
        let guard = self.shared.lock().unwrap_or_else(|e| e.into_inner());
        let Some(s) = &*guard else { return };
        let [x, y, w, h] = clip(rect, s.size);
        let pixel = (s.format >> 24) as usize / 8;
        if w == 0 || h == 0 || (x + w) * pixel > s.stride {
            return;
        }
        // Read, not mapped: a file that gets shorter is an error and not a crash.
        let mut data = vec![0; (h - 1) * s.stride + w * pixel];
        let at = s.start + (y * s.stride + x * pixel) as u64;
        match s.memory.read_exact_at(&mut data, at) {
            Ok(()) => self.paint(s.size, [x, y, w, h], &data, s.stride, s.format),
            Err(e) => (self.on)(Seen::Failed(format!("The guest's picture is not readable: {e}"))),
        }
    }
}

#[async_trait::async_trait]
impl ConsoleListenerHandler for Painter {
    async fn scanout(&mut self, s: Scanout) {
        let size = (s.width as usize, s.height as usize);
        *self.shared.lock().unwrap_or_else(|e| e.into_inner()) = None;
        *self.size.lock().unwrap_or_else(|e| e.into_inner()) = size;
        self.paint(size, [0, 0, size.0, size.1], &s.data, s.stride as usize, s.format);
    }

    async fn update(&mut self, u: Update) {
        let size = *self.size.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(rect) = rect(u.x, u.y, u.w, u.h) {
            self.paint(size, rect, &u.data, u.stride as usize, u.format);
        }
    }

    // Only a QEMU with OpenGL sends these, for a guest that draws on the GPU.
    async fn scanout_dmabuf(&mut self, _: ScanoutDMABUF) {
        self.on_gpu.store(true, Ordering::Release);
        (self.on)(Seen::Failed(ON_GPU.into()));
    }
    async fn update_dmabuf(&mut self, _: UpdateDMABUF) {}

    async fn disable(&mut self) {
        *self.shared.lock().unwrap_or_else(|e| e.into_inner()) = None;
        let (w, h) = {
            let rfb = self.feed.rfb();
            (rfb.screen.w.max(640), rfb.screen.h.max(480))
        };
        self.paint((w, h), [0, 0, w, h], &vec![0; w * h * 4], w * 4, X8R8G8B8);
    }

    async fn mouse_set(&mut self, set: MouseSet) {
        (self.on)(Seen::Place {
            x: set.x,
            y: set.y,
            on: set.on != 0,
        });
    }

    async fn cursor_define(&mut self, c: Cursor) {
        if let Some(shape) = shape(&c) {
            (self.on)(Seen::Shape(shape));
        }
    }

    fn disconnected(&mut self) {}

    fn interfaces(&self) -> Vec<String> {
        vec!["org.qemu.Display1.Listener.Unix.Map".into()]
    }
}

#[async_trait::async_trait]
impl ConsoleListenerMapHandler for Painter {
    async fn scanout_map(&mut self, s: ScanoutMap) {
        let size = (s.width as usize, s.height as usize);
        *self.shared.lock().unwrap_or_else(|e| e.into_inner()) = Some(Shared {
            memory: s.fd.into(),
            start: s.offset.into(),
            size,
            stride: s.stride as usize,
            format: s.format,
        });
        self.paint_shared([0, 0, size.0, size.1]);
    }

    async fn update_map(&mut self, u: UpdateMap) {
        if let Some(rect) = rect(u.x, u.y, u.w, u.h) {
            self.paint_shared(rect);
        }
    }
}

fn rect(x: i32, y: i32, w: i32, h: i32) -> Option<[usize; 4]> {
    let n = |v: i32| usize::try_from(v).ok();
    Some([n(x)?, n(y)?, n(w)?, n(h)?])
}

fn clip([x, y, w, h]: [usize; 4], (sw, sh): (usize, usize)) -> [usize; 4] {
    let (x, y) = (x.min(sw), y.min(sh));
    [x, y, w.min(sw - x), h.min(sh - y)]
}

/// Pixman's name for four bytes in the order blue, green, red, nothing.
const X8R8G8B8: u32 = 0x2002_0888;

/// Where a colour is in a pixel: how far to shift, and how many bits.
type Part = (u32, u32);

/// Red, green and blue in a pixel of a Pixman format.
fn parts(format: u32) -> Option<[Part; 3]> {
    let bits = |at: u32| (format >> at) & 15;
    let (size, r, g, b) = (format >> 24, bits(8), bits(4), bits(0));
    if !matches!(size, 16 | 24 | 32) || r + g + b > size || [r, g, b].iter().any(|n| !(1..=8).contains(n)) {
        return None;
    }
    let at = match (format >> 16) & 0x3f {
        2 => [g + b, b, 0],
        3 => [0, r, r + g],
        8 => [size - b - g - r, size - b - g, size - b],
        9 => [size - r, size - r - g, size - r - g - b],
        _ => return None,
    };
    Some([(at[0], r), (at[1], g), (at[2], b)])
}

/// Puts pixels in the screen. `data` starts at the first pixel of `rect`. Linux
/// says that all of the screen is new after each letter, so this looks for the
/// rows that are.
fn paint(
    screen: &mut Screen,
    size: (usize, usize),
    rect: [usize; 4],
    data: &[u8],
    stride: usize,
    format: u32,
) -> Result<(), String> {
    let parts =
        parts(format).ok_or_else(|| format!("QEMU sent a picture in an unknown format ({format:x})."))?;
    let pixel = (format >> 24) as usize / 8;
    // This checks the size too, and makes room for it.
    screen.copy_from(size.0, size.1, &[], &[])?;
    let [x, y, w, h] = clip(rect, size);
    if w == 0 || h == 0 {
        return Ok(());
    }
    let need = (h - 1).checked_mul(stride).map(|n| n + w * pixel);
    if stride < w * pixel || need.is_none_or(|n| n > data.len()) {
        return Err("QEMU sent a picture that is too short.".into());
    }
    let plain = format & 0x00ff_0fff == X8R8G8B8 & 0x00ff_0fff && pixel == 4;
    let mut rows = Vec::new();
    for (row, from) in data.chunks(stride).take(h).enumerate() {
        let mut differs = 0;
        let to = &mut screen.rgba[((y + row) * size.0 + x) * 4..][..w * 4];
        let to = to.as_chunks_mut::<4>().0;
        let mut put = |to: &mut [u8; 4], new: [u8; 4]| {
            differs |= u32::from_ne_bytes(*to) ^ u32::from_ne_bytes(new);
            *to = new;
        };
        if plain {
            for (to, from) in to.iter_mut().zip(from.as_chunks::<4>().0) {
                put(to, [from[2], from[1], from[0], 255]);
            }
            rows.extend((differs != 0).then_some(y + row));
            continue;
        }
        for (to, from) in to.iter_mut().zip(from.chunks_exact(pixel)) {
            let v = from.iter().rev().fold(0u32, |v, b| v << 8 | u32::from(*b));
            let part = |(at, bits): Part| {
                let max = (1 << bits) - 1;
                ((v >> at & max) * 255 / max) as u8
            };
            put(to, [part(parts[0]), part(parts[1]), part(parts[2]), 255]);
        }
        rows.extend((differs != 0).then_some(y + row));
    }
    let (Some(first), Some(last)) = (rows.first(), rows.last()) else {
        return Ok(());
    };
    let changed = [x, *first, w, last + 1 - first];
    if screen.dirty.len() > 256 {
        screen.dirty = vec![[0, 0, size.0 as u32, size.1 as u32]];
    }
    screen.dirty.push(changed.map(|v| v as u32));
    Ok(())
}

fn shape(c: &Cursor) -> Option<Shape> {
    let side = |v: i32| u32::try_from(v).ok().filter(|v| (1..=256).contains(v));
    let (w, h) = (side(c.width)?, side(c.height)?);
    let pixels = c.data.as_chunks::<4>().0;
    if pixels.len() != (w * h) as usize {
        return None;
    }
    // Linux guests send colours that are already multiplied with the opacity.
    // Nothing says so, but others have brighter colours than that allows.
    let multiplied = pixels.iter().all(|p| p[..3].iter().all(|v| *v <= p[3]));
    let colour = |v: u8, a: u8| match a {
        1..=254 if multiplied => (u32::from(v) * 255 / u32::from(a)) as u8,
        _ => v,
    };
    let rgba = pixels
        .iter()
        .flat_map(|&[b, g, r, a]| [colour(r, a), colour(g, a), colour(b, a), a]);
    Some(Shape {
        size: (w, h),
        hot: (c.hot_x.max(0) as u32, c.hot_y.max(0) as u32),
        rgba: rgba.collect(),
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_part_of_the_picture_lands_in_its_place() {
        let mut s = Screen::default();
        let red = [0, 0, 200, 0];
        // Two rows of one pixel, and four bytes between them that are not part of it.
        let data = [red, [9; 4], red].concat();
        paint(&mut s, (3, 3), [1, 1, 1, 2], &data, 8, X8R8G8B8).unwrap();
        let at = |x: usize, y: usize| s.rgba[(y * 3 + x) * 4..][..4].to_vec();
        assert_eq!((at(1, 1), at(1, 2)), (vec![200, 0, 0, 255], vec![200, 0, 0, 255]));
        assert_eq!((at(0, 0), at(2, 1)), (vec![0, 0, 0, 255], vec![0, 0, 0, 255]));
        assert_eq!(s.dirty.last(), Some(&[1, 1, 1, 2]));
        s.dirty.clear();
        paint(&mut s, (3, 3), [1, 1, 1, 2], &data, 8, X8R8G8B8).unwrap();
        assert!(s.dirty.is_empty(), "nothing is new");
        let data = [red, [9; 4], [1; 4]].concat();
        paint(&mut s, (3, 3), [1, 1, 1, 2], &data, 8, X8R8G8B8).unwrap();
        assert_eq!(s.dirty, [[1, 2, 1, 1]], "only the second row");
    }

    #[test]
    fn a_picture_that_cannot_be_right_is_an_error() {
        let mut s = Screen::default();
        let mut bad = |size, rect, len: usize, stride, format| {
            paint(&mut s, size, rect, &vec![0; len], stride, format).is_err()
        };
        assert!(bad((2, 2), [0, 0, 2, 2], 15, 8, X8R8G8B8), "too short");
        assert!(bad((2, 2), [0, 0, 2, 2], 16, 0, X8R8G8B8), "no stride");
        assert!(bad((1 << 20, 1), [0, 0, 1, 1], 4, 4, X8R8G8B8), "too large");
        assert!(bad((1, 1), [0, 0, 1, 1], 4, 4, 0x0801_8000), "no colours");
        assert!(!bad((2, 2), [1, 1, 9, 9], 4, 4, X8R8G8B8), "the rest is cut off");
    }

    #[test]
    fn other_formats_have_the_right_colours() {
        for (format, data) in [
            (0x1002_0565, &[0x00, 0xf8][..]), // r5g6b5
            (0x1002_0555, &[0x00, 0x7c]),     // x1r5g5b5
            (0x1802_0888, &[0, 0, 255]),      // r8g8b8
            (0x2003_0888, &[255, 0, 0, 0]),   // x8b8g8r8
            (0x2008_0888, &[7, 255, 0, 0]),   // b8g8r8x8
            (0x2009_0888, &[7, 0, 0, 255]),   // r8g8b8x8
            (0x2002_8888, &[0, 0, 255, 0]),   // a8r8g8b8
        ] {
            let mut s = Screen::default();
            paint(&mut s, (1, 1), [0, 0, 1, 1], data, 4, format).unwrap();
            assert_eq!(s.rgba, [255, 0, 0, 255], "{format:x}");
        }
    }

    #[test]
    fn a_picture_on_the_gpu_is_said_and_not_left_stale() {
        let (tx, rx) = std::sync::mpsc::channel();
        let tell: Tell = Arc::new(move |seen| tx.send(seen).unwrap());
        let mut painter = Painter::new(Arc::default(), tell);
        let dmabuf = ScanoutDMABUF {
            fd: [-1; 4],
            width: 1,
            height: 1,
            offset: [0; 4],
            stride: [4; 4],
            fourcc: 0,
            modifier: 0,
            y0_top: false,
            num_planes: 1,
        };
        qemu_display::zbus::block_on(painter.scanout_dmabuf(dmabuf));
        let Ok(Seen::Failed(why)) = rx.try_recv() else {
            panic!("nothing was said");
        };
        assert!(why.contains("3D") && why.contains("SSH"), "{why}");
    }

    #[test]
    fn a_pointer_has_straight_colours() {
        let c = |data: Vec<u8>| Cursor {
            width: 2,
            height: 1,
            hot_x: 1,
            hot_y: -1,
            data,
        };
        let s = shape(&c(vec![0, 0, 64, 128, 0, 0, 0, 0])).unwrap();
        assert_eq!(s.rgba, [127, 0, 0, 128, 0, 0, 0, 0]);
        assert_eq!(s.hot, (1, 0));
        let s = shape(&c(vec![0, 0, 255, 128, 0, 0, 0, 0])).unwrap();
        assert_eq!(s.rgba[..4], [255, 0, 0, 128], "it was straight already");
        assert!(shape(&c(vec![0; 4])).is_none());
    }
}

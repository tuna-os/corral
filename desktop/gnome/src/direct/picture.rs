//! The machine's screen and pointer, as QEMU tells about them.

use crate::console::Feed;
use crate::vnc::Screen;
use qemu_display::{
    ConsoleListenerHandler, ConsoleListenerMapHandler, Cursor, MouseSet, Scanout, ScanoutDMABUF, ScanoutMap,
    Update, UpdateDMABUF, UpdateMap,
};
use rune::NativeSurface;
#[cfg(target_os = "linux")]
use rune::native_surface::{
    Orient,
    linux::{Dmabuf, DmabufBuffer, DmabufPlane},
};
use std::fs::File;
#[cfg(target_os = "linux")]
use std::os::fd::{FromRawFd, OwnedFd, RawFd};
use std::os::unix::fs::FileExt;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};

/// What a console learns beside the picture itself.
#[derive(Debug, PartialEq)]
pub enum Seen {
    /// The feed has something new.
    Picture,
    /// The guest's screen is now this buffer on the GPU. `None`: it is the
    /// picture in the feed again.
    Gpu(Option<Surface>),
    Shape(Shape),
    /// Where the corner of the guest's pointer is, and if it shows.
    Place {
        x: i32,
        y: i32,
        on: bool,
    },
    Failed(String),
}

/// The window's side of a buffer on the GPU.
#[derive(Clone)]
pub struct Surface(pub NativeSurface);

impl PartialEq for Surface {
    fn eq(&self, other: &Self) -> bool {
        self.0.id() == other.0.id()
    }
}

impl std::fmt::Debug for Surface {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "Surface({:?})", self.0.id())
    }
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

const ON_GPU: &str = "This app cannot show the 3D picture of this machine here. \
    Use SSH or the serial terminal.";

/// The buffer on the GPU that shows the guest's screen. The window samples it
/// while the guest draws in it, so it can tear.
#[derive(Default)]
struct Gpu {
    surface: NativeSurface,
    #[cfg(target_os = "linux")]
    buffer: Option<(Arc<DmabufBuffer>, Orient)>,
    /// The size that the console was told about.
    size: Option<(usize, usize)>,
    frames: u64,
}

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
    gpu: Arc<Mutex<Gpu>>,
    /// Tells a late error about a buffer from one about the screen of now.
    era: Arc<AtomicU64>,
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
            gpu: Arc::default(),
            era: Arc::default(),
        }
    }

    /// The picture is on the GPU, so the feed gets none.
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
        self.redraw();
    }

    /// Forgets the buffer on the GPU, and closes its files.
    pub fn clear(&self) {
        let mut gpu = self.gpu.lock().unwrap_or_else(|e| e.into_inner());
        self.era.fetch_add(1, Ordering::AcqRel);
        #[cfg(target_os = "linux")]
        {
            gpu.buffer = None;
        }
        gpu.size = None;
        gpu.surface.clear();
    }

    /// Goes back from the buffer to a picture, which is in the feed by now.
    fn leave_gpu(&self) {
        if self.on_gpu.swap(false, Ordering::AcqRel) {
            self.clear();
            (self.on)(Seen::Gpu(None));
        }
    }

    fn not_shown(&self, why: String) {
        self.clear();
        (self.on)(Seen::Failed(format!("{ON_GPU} ({why})")));
    }

    #[cfg(target_os = "linux")]
    fn show_buffer(&self, s: ScanoutDMABUF) -> Result<(), String> {
        let size = (s.width as usize, s.height as usize);
        let orient = if s.y0_top { Orient::FLIP_V } else { Orient::UP };
        let buffer = Arc::new(buffer(s)?);
        let mut gpu = self.gpu.lock().unwrap_or_else(|e| e.into_inner());
        gpu.buffer = Some((buffer, orient));
        self.push(&mut gpu)?;
        // A guest that flips between buffers sends one of these for each picture.
        if gpu.size == Some(size) {
            drop(gpu);
            self.redraw();
            return Ok(());
        }
        // The console takes its size, and that it is open, from the feed. The
        // picture there is not drawn while the buffer is.
        {
            let mut rfb = self.feed.rfb();
            rfb.can_resize |= !rfb.ready();
            rfb.open_as_picture();
            rfb.screen.copy_from(size.0, size.1, &[], &[])?;
            rfb.screen.dirty = vec![[0, 0, size.0 as u32, size.1 as u32]];
        }
        gpu.size = Some(size);
        (self.on)(Seen::Gpu(Some(Surface(gpu.surface.clone()))));
        Ok(())
    }

    /// Gives the window the buffer as a new frame. This does not wait until it
    /// is read: a buffer that is sampled directly is read until the next one.
    #[cfg(target_os = "linux")]
    fn push(&self, gpu: &mut Gpu) -> Result<(), String> {
        let Some((buffer, orient)) = gpu.buffer.clone() else {
            return Ok(());
        };
        gpu.frames += 1;
        let (now, era, on) = (
            self.era.load(Ordering::Acquire),
            self.era.clone(),
            self.on.clone(),
        );
        let frame = Dmabuf::new(buffer).on_read(move |read| {
            if let Err(e) = read
                && era.load(Ordering::Acquire) == now
            {
                on(Seen::Failed(format!("{ON_GPU} ({e})")));
            }
        });
        gpu.surface.push_dmabuf_oriented(frame, gpu.frames, orient)
    }

    /// Asks for the window to be drawn again. One request can take many pictures.
    fn redraw(&self) {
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
        self.leave_gpu();
    }

    async fn update(&mut self, u: Update) {
        let size = *self.size.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(rect) = rect(u.x, u.y, u.w, u.h) {
            self.paint(size, rect, &u.data, u.stride as usize, u.format);
        }
    }

    // Only a QEMU with OpenGL sends these, for a guest that draws on the GPU.
    async fn scanout_dmabuf(&mut self, s: ScanoutDMABUF) {
        self.on_gpu.store(true, Ordering::Release);
        *self.shared.lock().unwrap_or_else(|e| e.into_inner()) = None;
        #[cfg(target_os = "linux")]
        let shown = self.show_buffer(s);
        #[cfg(not(target_os = "linux"))]
        let shown = {
            drop(s);
            Err("only Linux has this kind of buffer".to_string())
        };
        if let Err(why) = shown {
            self.not_shown(why);
        }
    }

    // QEMU waits for the answer, so nothing here waits for the window.
    async fn update_dmabuf(&mut self, _: UpdateDMABUF) {
        #[cfg(target_os = "linux")]
        {
            let mut gpu = self.gpu.lock().unwrap_or_else(|e| e.into_inner());
            if gpu.buffer.is_none() {
                return;
            }
            let pushed = self.push(&mut gpu);
            drop(gpu);
            match pushed {
                Ok(()) => self.redraw(),
                Err(why) => self.not_shown(why),
            }
        }
    }

    async fn disable(&mut self) {
        *self.shared.lock().unwrap_or_else(|e| e.into_inner()) = None;
        let (w, h) = {
            let rfb = self.feed.rfb();
            (rfb.screen.w.max(640), rfb.screen.h.max(480))
        };
        self.paint((w, h), [0, 0, w, h], &vec![0; w * h * 4], w * 4, X8R8G8B8);
        self.leave_gpu();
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
        self.leave_gpu();
    }

    async fn update_map(&mut self, u: UpdateMap) {
        if let Some(rect) = rect(u.x, u.y, u.w, u.h) {
            self.paint_shared(rect);
        }
    }
}

/// The buffer that QEMU named, with its files. Those that no plane uses, and
/// all of them after an error, are closed here.
#[cfg(target_os = "linux")]
fn buffer(s: ScanoutDMABUF) -> Result<DmabufBuffer, String> {
    let size = [s.width, s.height];
    let (offset, stride, fourcc, modifier) = (s.offset, s.stride, s.fourcc, s.modifier);
    let count = s.num_planes as usize;
    let files = s.into_raw_fds().map(owned);
    if !(1..=files.len()).contains(&count) {
        return Err(format!("QEMU sent a buffer with {count} planes"));
    }
    let planes = files.into_iter().zip(offset).zip(stride).take(count);
    let planes = planes.map(|((fd, offset), stride)| {
        let fd = fd.ok_or("QEMU sent a buffer without its file")?;
        Ok::<_, String>(DmabufPlane {
            fd,
            offset,
            stride,
            modifier,
        })
    });
    DmabufBuffer::from_planes(planes.collect::<Result<_, _>>()?, size, fourcc)
}

/// Takes a file that `ScanoutDMABUF::into_raw_fds` gave up.
#[cfg(target_os = "linux")]
#[allow(unsafe_code)]
fn owned(fd: RawFd) -> Option<OwnedFd> {
    // SAFETY: qemu-display duplicated the descriptor for the scanout, and
    // `into_raw_fds` made us its only owner. A negative one is an empty place.
    (fd >= 0).then(|| unsafe { OwnedFd::from_raw_fd(fd) })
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

    /// A file stands in for a dmabuf: nothing here asks the GPU.
    fn dmabuf(fourcc: u32) -> ScanoutDMABUF {
        use std::os::fd::IntoRawFd;
        static FILES: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
        let n = FILES.fetch_add(1, Ordering::Relaxed);
        let path = std::env::temp_dir().join(format!("corral-dmabuf-{}-{n}", std::process::id()));
        let file = File::create_new(&path).unwrap();
        std::fs::remove_file(path).unwrap();
        file.set_len(16).unwrap();
        ScanoutDMABUF {
            fd: [file.into_raw_fd(), -1, -1, -1],
            width: 2,
            height: 2,
            offset: [0; 4],
            stride: [8, 0, 0, 0],
            fourcc,
            modifier: 0,
            y0_top: false,
            num_planes: 1,
        }
    }

    /// "XR24", four bytes in the order blue, green, red, nothing.
    const XR24: u32 = 0x3432_5258;

    fn painter() -> (Painter, std::sync::mpsc::Receiver<Seen>) {
        let (tx, rx) = std::sync::mpsc::channel();
        let tell: Tell = Arc::new(move |seen| tx.send(seen).unwrap());
        (Painter::new(Arc::default(), tell), rx)
    }

    #[test]
    fn a_picture_on_the_gpu_that_cannot_be_shown_is_said_and_not_left_stale() {
        // Not with `..dmabuf()`: the value that it takes from closes the file.
        let changed = |change: fn(&mut ScanoutDMABUF)| {
            let mut d = dmabuf(XR24);
            change(&mut d);
            d
        };
        let no_file = changed(|d| drop(owned(std::mem::replace(&mut d.fd[0], -1))));
        let none = changed(|d| d.num_planes = 0);
        let five = changed(|d| d.num_planes = 5);
        let implicit = changed(|d| d.modifier = 0x00ff_ffff_ffff_ffff);
        for bad in [no_file, none, five, implicit, dmabuf(0)] {
            let (mut painter, rx) = painter();
            qemu_display::zbus::block_on(painter.scanout_dmabuf(bad));
            let seen: Vec<Seen> = rx.try_iter().collect();
            let [Seen::Failed(why)] = &seen[..] else {
                panic!("{seen:?}");
            };
            assert!(why.contains("3D") && why.contains("SSH"), "{why}");
        }
    }

    fn surface_of(seen: &std::sync::mpsc::Receiver<Seen>) -> NativeSurface {
        let seen: Vec<Seen> = seen.try_iter().collect();
        match &seen[..] {
            [Seen::Gpu(Some(surface))] => surface.0.clone(),
            _ => panic!("{seen:?}"),
        }
    }

    #[test]
    fn a_picture_on_the_gpu_is_handed_to_the_window() {
        let (mut painter, rx) = painter();
        let mut flipped = dmabuf(XR24);
        flipped.y0_top = true;
        qemu_display::zbus::block_on(painter.scanout_dmabuf(flipped));
        let surface = surface_of(&rx);
        let first = surface.latest().unwrap();
        assert_eq!((first.size, first.orient), ([2, 2], Orient::FLIP_V));
        assert!(painter.is_on_gpu() && painter.feed.rfb().ready());
        let size = |s: &Screen| (s.w, s.h);
        assert_eq!(size(&painter.feed.rfb().screen), (2, 2));
        // What the app does with it.
        painter.feed.queued.store(false, Ordering::Release);
        let all = UpdateDMABUF {
            x: 0,
            y: 0,
            w: 2,
            h: 2,
        };
        qemu_display::zbus::block_on(painter.update_dmabuf(all));
        assert!(surface.latest().unwrap().id > first.id, "a new frame");
        assert_eq!(rx.try_iter().collect::<Vec<_>>(), [Seen::Picture]);
        // The next buffer of a guest that flips between them.
        painter.feed.queued.store(false, Ordering::Release);
        qemu_display::zbus::block_on(painter.scanout_dmabuf(dmabuf(XR24)));
        assert_eq!(rx.try_iter().collect::<Vec<_>>(), [Seen::Picture]);
        assert_eq!(surface.latest().unwrap().orient, Orient::UP);
    }

    #[test]
    fn a_picture_in_memory_takes_the_place_of_the_one_on_the_gpu() {
        let (mut painter, rx) = painter();
        qemu_display::zbus::block_on(painter.scanout_dmabuf(dmabuf(XR24)));
        let surface = surface_of(&rx);
        painter.feed.queued.store(false, Ordering::Release);
        let plain = Scanout {
            width: 1,
            height: 1,
            stride: 4,
            format: X8R8G8B8,
            data: vec![0, 0, 200, 0],
        };
        qemu_display::zbus::block_on(painter.scanout(plain));
        let seen: Vec<Seen> = rx.try_iter().collect();
        assert_eq!(seen, [Seen::Picture, Seen::Gpu(None)]);
        assert!(surface.latest().is_none() && !painter.is_on_gpu());
        let all = UpdateDMABUF {
            x: 0,
            y: 0,
            w: 1,
            h: 1,
        };
        qemu_display::zbus::block_on(painter.update_dmabuf(all));
        assert!(surface.latest().is_none(), "the old buffer is gone");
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

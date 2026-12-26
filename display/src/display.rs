use std::{
    num::NonZeroUsize,
    os::unix::net::UnixStream,
    sync::{Arc, Mutex, mpsc},
    thread,
    time::Duration,
};

use anyhow::Result;
use ironrdp_server::{DisplayContext, ServerError, ServerErrorExt, ServerResult};
use qemu_display::{
    Console, ConsoleListenerHandler, ConsoleListenerMapHandler, Cursor, Display, MouseSet, Scanout,
    ScanoutMap, ScanoutMmap, Update, UpdateMap,
};

use ironrdp::{
    connector::DesktopSize,
    displaycontrol::pdu::DisplayControlMonitorLayout,
    server::{BitmapUpdate, DisplayUpdate, RGBAPointer, RdpServerDisplay, RdpServerDisplayUpdates},
};
use tracing::{debug, warn};

use crate::graphics::{Graphics, Pipeline};
use crate::peer::{self, Keys};
use crate::{cast, utils::PixmanFormat};

mod queue;
use queue::DisplayQueue;

/// How long a new viewer of the second monitor waits for the guest to take its size.
const PATIENCE: Duration = Duration::from_secs(5);

/// What QEMU tells the guest about a monitor. No size turns it off.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct UiInfo {
    mm: (u16, u16),
    at: (i32, i32),
    size: (u32, u32),
}

impl UiInfo {
    pub const OFF: Self = Self {
        mm: (0, 0),
        at: (0, 0),
        size: (0, 0),
    };
}

/// The way of those to one monitor. All its sessions share it, so that what
/// one asked for cannot arrive after the monitor was turned off.
pub type Layouts = mpsc::Sender<UiInfo>;

pub async fn layouts(display: &Display<'_>, monitor: u8) -> Result<Layouts> {
    let proxy = display.console(monitor.into()).await?.proxy.clone();
    Ok(in_order(move |info: UiInfo| {
        let ((width_mm, height_mm), (xoff, yoff), (width, height)) = (info.mm, info.at, info.size);
        crate::utils::block_on(async {
            let _ = proxy
                .set_ui_info(width_mm, height_mm, xoff, yoff, width, height)
                .await;
        });
    }))
}

pub struct DisplayHandler {
    console: Console,
    monitor: u8,
    graphics: Graphics,
    keys: Keys,
    /// The sizes that clients ask for, on their way to QEMU.
    layouts: Layouts,
}

struct DisplayUpdates {
    receiver: queue::Receiver,
    pipeline: Option<Pipeline>,
    /// QEMU sends the picture until this ends.
    _qemu: zbus::Connection,
}

impl DisplayHandler {
    pub async fn connect(
        display: &Display<'_>,
        monitor: u8,
        layouts: Layouts,
        graphics: Graphics,
        keys: Keys,
    ) -> Result<Self> {
        Ok(Self {
            console: display.console(monitor.into()).await?,
            monitor,
            graphics,
            keys,
            layouts,
        })
    }

    async fn listen(&self, ctx: &DisplayContext) -> Result<DisplayUpdates> {
        let (sender, receiver) = DisplayQueue::channel();
        let (width, height) = (
            self.console.width().await? as _,
            self.console.height().await? as _,
        );
        let desktop_size = DesktopSize { width, height };
        let listener = Listener::new(sender, desktop_size);
        let (ours, theirs) = UnixStream::pair()?;
        self.console
            .proxy
            .register_listener((&theirs).into())
            .await?;
        drop(theirs);
        let qemu = peer::connect(ours, self.keys.clone())
            .await?
            .serve_at(peer::SCREEN, peer::Screen(listener.clone()))
            .serve_at(peer::SCREEN, peer::ScreenMap(listener))
            .build()
            .await?;

        let pipeline = ctx
            .gfx_handle
            .clone()
            .map(|handle| Pipeline::start(handle, self.graphics.clone(), width, height));
        Ok(DisplayUpdates {
            receiver,
            pipeline,
            _qemu: qemu,
        })
    }
}

#[async_trait::async_trait]
impl RdpServerDisplayUpdates for DisplayUpdates {
    async fn next_update(&mut self) -> ServerResult<Option<DisplayUpdate>> {
        let Some(pipeline) = &self.pipeline else {
            return Ok(self.receiver.recv().await);
        };
        loop {
            // The place first: this future can end at each await, and an
            // update that was taken must not be lost.
            let place = pipeline.place().await;
            let Some(update) = self.receiver.recv().await else {
                return Ok(None);
            };
            if let Some(update) = pipeline.take(place, update) {
                return Ok(Some(update));
            }
        }
    }
}

#[async_trait::async_trait]
impl RdpServerDisplay for DisplayHandler {
    async fn size(&mut self) -> DesktopSize {
        let width = self.console.proxy.width().await.unwrap() as u16;
        let height = self.console.proxy.height().await.unwrap() as u16;
        DesktopSize { height, width }
    }

    /// The second monitor is off until a viewer comes, so the guest hears the
    /// viewer's size at once. The first one keeps the size that it has.
    async fn request_initial_size(&mut self, client_size: DesktopSize) -> DesktopSize {
        if self.monitor == 0 {
            return self.size().await;
        }
        let asked = UiInfo {
            size: (client_size.width.into(), client_size.height.into()),
            ..UiInfo::default()
        };
        let _ = self.layouts.send(asked);
        let end = tokio::time::Instant::now() + PATIENCE;
        loop {
            let size = self.size().await;
            if size == client_size || tokio::time::Instant::now() >= end {
                return size;
            }
            tokio::time::sleep(Duration::from_millis(100)).await;
        }
    }

    async fn updates(
        &mut self,
        ctx: DisplayContext,
    ) -> ServerResult<Box<dyn RdpServerDisplayUpdates>> {
        let updates = self
            .listen(&ctx)
            .await
            .map_err(|e| ServerError::reason("qemu console listener", format!("{e:#}")))?;

        Ok(Box::new(updates))
    }

    fn request_layout(&mut self, layout: DisplayControlMonitorLayout) {
        // One monitor for each connection.
        let Some(monitor) = layout.monitors().first() else {
            return;
        };
        let (width_mm, height_mm) = monitor.physical_dimensions().unwrap_or_default();
        let _ = self.layouts.send(UiInfo {
            mm: (width_mm as u16, height_mm as u16),
            at: monitor.position().unwrap_or_default(),
            size: monitor.dimensions(),
        });
    }
}

/// Gives each request to `apply` on one thread, in the order that they came.
fn in_order<T: Send + 'static>(apply: impl FnMut(T) + Send + 'static) -> mpsc::Sender<T> {
    let (requests, queue) = mpsc::channel();
    // It ends when the sender goes.
    thread::spawn(move || queue.into_iter().for_each(apply));
    requests
}

struct Inner {
    sender: queue::Sender,
    desktop_size: DesktopSize,
    cursor_hot: (i32, i32),
    scanout_mmap: Option<ScanoutMmap>,
}

#[derive(Clone)]
struct Listener {
    inner: Arc<Mutex<Inner>>,
}

impl Listener {
    fn new(sender: queue::Sender, desktop_size: DesktopSize) -> Self {
        let inner = Inner {
            sender,
            desktop_size,
            cursor_hot: (0, 0),
            scanout_mmap: None,
        };
        Self {
            inner: Arc::new(Mutex::new(inner)),
        }
    }

    async fn send(&mut self, update: DisplayUpdate) {
        let sender = self.inner.lock().unwrap().sender.clone();

        if let Err(e) = sender.send(update).await {
            println!("{e:?}");
        };
    }

    async fn set_desktop_size(&mut self, width: u32, height: u32) {
        let desktop_size = DesktopSize {
            width: cast!(width),
            height: cast!(height),
        };

        debug!(?desktop_size);

        {
            let mut inner = self.inner.lock().unwrap();

            if desktop_size == inner.desktop_size {
                return;
            }

            inner.desktop_size = desktop_size;
        }

        self.send(DisplayUpdate::Resize(desktop_size)).await;
    }
}

#[async_trait::async_trait]
impl ConsoleListenerMapHandler for Listener {
    async fn scanout_map(&mut self, scanout: ScanoutMap) {
        self.set_desktop_size(scanout.width, scanout.height).await;
        match scanout.mmap() {
            Ok(mmap) => self.inner.lock().unwrap().scanout_mmap = Some(mmap),
            Err(err) => warn!("Failed to mmap: {}", err),
        }
    }

    async fn update_map(&mut self, update: UpdateMap) {
        let update = {
            let inner = self.inner.lock().unwrap();
            let Some(mmap) = &inner.scanout_mmap else {
                warn!("Update with no map!");
                return;
            };
            let (stride, format) = (mmap.stride(), mmap.format());
            if format != 0x20020888 {
                warn!("Format not yet supported: {:X}", format);
                return;
            }
            // FIXME: use arc of data
            let data = mmap.as_ref()[update.y as usize * stride as usize + update.x as usize * 4..]
                .to_vec();
            Update {
                x: update.x,
                y: update.y,
                w: update.w,
                h: update.h,
                stride,
                format,
                data,
            }
        };
        self.update(update).await
    }
}

#[async_trait::async_trait]
impl ConsoleListenerHandler for Listener {
    async fn scanout(&mut self, scanout: Scanout) {
        self.set_desktop_size(scanout.width, scanout.height).await;

        self.update(Update {
            x: 0,
            y: 0,
            w: cast!(scanout.width),
            h: cast!(scanout.height),
            stride: scanout.stride,
            format: scanout.format,
            data: scanout.data,
        })
        .await
    }

    async fn update(&mut self, update: Update) {
        let Ok(format) = PixmanFormat(update.format).try_into() else {
            println!("Unhandled format {}", update.format);
            return;
        };

        let width: u16 = cast!(update.w);
        let height: u16 = cast!(update.h);

        let Some(stride) = NonZeroUsize::new(update.stride as usize) else {
            eprintln!("Error: zero stride");
            return;
        };
        let bitmap = DisplayUpdate::Bitmap(BitmapUpdate {
            // TODO: fix scary conversion
            x: cast!(update.x),
            y: cast!(update.y),
            width: cast!(width),
            height: cast!(height),
            format,
            data: update.data.into(),
            stride,
        });

        self.send(bitmap).await;
    }

    #[cfg(unix)]
    async fn scanout_dmabuf(&mut self, scanout: qemu_display::ScanoutDMABUF) {
        debug!(?scanout);
    }

    #[cfg(unix)]
    async fn update_dmabuf(&mut self, update: qemu_display::UpdateDMABUF) {
        debug!(?update);
    }

    async fn disable(&mut self) {
        debug!("disable");
    }

    async fn mouse_set(&mut self, set: MouseSet) {
        debug!(?set);

        // FIXME: this create weird effects on the client
        //
        // self.send(DisplayUpdate::PointerPosition(ironrdp_pdu::PointerPositionAttribute {
        //     x: cast!(set.x + self.cursor_hot.0),
        //     y: cast!(set.y + self.cursor_hot.1),
        // }))
        // .await;
        //

        if set.on == 0 {
            self.send(DisplayUpdate::HidePointer).await;
        }
    }

    async fn cursor_define(&mut self, cursor: Cursor) {
        debug!(?cursor);

        {
            let mut inner = self.inner.lock().unwrap();
            inner.cursor_hot = (cursor.hot_x, cursor.hot_y);
        }

        fn flip_vertically(image: Vec<u8>, width: usize, height: usize) -> Vec<u8> {
            let row_length = width * 4; // 4 bytes per pixel
            let mut flipped_image = vec![0; image.len()]; // Initialize a vector for the flipped image

            for y in 0..height {
                let source_row_start = y * row_length;
                let dest_row_start = (height - 1 - y) * row_length;

                // Copy the whole row from the source position to the destination position
                flipped_image[dest_row_start..dest_row_start + row_length]
                    .copy_from_slice(&image[source_row_start..source_row_start + row_length]);
            }

            flipped_image
        }

        let data = flip_vertically(cursor.data, cast!(cursor.width), cast!(cursor.height));

        self.send(DisplayUpdate::RGBAPointer(RGBAPointer {
            cache_index: 0,
            width: cast!(cursor.width),
            height: cast!(cursor.height),
            hot_x: cast!(cursor.hot_x),
            hot_y: cast!(cursor.hot_y),
            data,
        }))
        .await;
    }

    fn disconnected(&mut self) {
        debug!("console listener disconnected");
    }

    fn interfaces(&self) -> Vec<String> {
        if cfg!(unix) {
            vec!["org.qemu.Display1.Listener.Unix.Map".to_string()]
        } else {
            vec![]
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn size_requests_are_applied_in_order_so_the_last_one_wins() {
        let (done, applied) = mpsc::channel();
        let requests = in_order(move |(size, takes)| {
            thread::sleep(Duration::from_millis(takes));
            done.send(size).unwrap();
        });
        // QEMU is slow to answer the first one.
        for request in [(1, 200), (2, 0), (3, 0)] {
            requests.send(request).unwrap();
        }
        drop(requests);
        assert_eq!(applied.iter().collect::<Vec<_>>(), [1, 2, 3]);
    }
}

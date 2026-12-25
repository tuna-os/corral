use std::{
    num::NonZeroUsize,
    os::unix::net::UnixStream,
    sync::{Arc, Mutex, mpsc},
    thread,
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

pub struct DisplayHandler {
    console: Console,
    graphics: Graphics,
    keys: Keys,
    /// The sizes that clients ask for, on their way to QEMU.
    layouts: mpsc::Sender<DisplayControlMonitorLayout>,
}

struct DisplayUpdates {
    receiver: queue::Receiver,
    pipeline: Option<Pipeline>,
    /// QEMU sends the picture until this ends.
    _qemu: zbus::Connection,
}

impl DisplayHandler {
    pub async fn connect(display: &Display<'_>, graphics: Graphics, keys: Keys) -> Result<Self> {
        let console = display.console(0).await?;
        let proxy = console.proxy.clone();
        let layouts = in_order(move |layout: DisplayControlMonitorLayout| {
            // TODO: multi-monitor
            let Some(monitor) = layout.monitors().first() else {
                return;
            };
            let (xoff, yoff) = monitor.position().unwrap_or_default();
            let (width, height) = monitor.dimensions();
            let (width_mm, height_mm) = monitor.physical_dimensions().unwrap_or_default();
            crate::utils::block_on(async {
                let _ = proxy
                    .set_ui_info(width_mm as u16, height_mm as u16, xoff, yoff, width, height)
                    .await;
            });
        });

        Ok(Self {
            console,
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
        let _ = self.layouts.send(layout);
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
    use std::time::Duration;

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

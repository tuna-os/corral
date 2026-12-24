//! The connections over which QEMU sends the picture and the sound.
//!
//! QEMU gets one end of a socket pair for each, and asks who is on the other.
//! `EXTERNAL` answers that with the process at the other end. In a pod QEMU
//! cannot see this process, because it is in another container, and refuses.
//! Then a cookie proves it: QEMU writes a secret into a folder that only the
//! two containers have. qemu-display and zbus do not know that way.

use anyhow::{Context, Result, bail};
use qemu_display::{
    AudioOutHandler, ConsoleListenerHandler, ConsoleListenerMapHandler, Cursor, MouseSet, PCMInfo,
    Scanout, ScanoutMap, Update, UpdateMap, Volume,
};
use rustix::net::{RecvAncillaryBuffer, RecvAncillaryMessage, RecvFlags};
use sha1::{Digest, Sha1};
use std::io::{self, IoSliceMut, Read, Write};
use std::os::fd::{AsFd, BorrowedFd, OwnedFd};
use std::os::unix::net::UnixStream;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;
use tokio::io::Interest;
use zbus::Fd;
use zbus::connection::Builder;
use zbus::connection::socket::{ReadHalf, Socket, Split, WriteHalf};
use zbus::export::async_trait::async_trait;

/// Where QEMU keeps its cookies, if it was told to.
pub type Keys = Option<PathBuf>;

/// A connection to QEMU, which has the other end of the pair by now. The
/// caller adds what it serves before QEMU can ask for it.
pub async fn connect(stream: UnixStream, keys: Keys) -> Result<Builder<'static>> {
    let (stream, guid) = tokio::task::spawn_blocking(move || {
        let guid = sign_in(&stream, keys.as_deref())?;
        anyhow::Ok((stream, guid))
    })
    .await??;
    stream.set_nonblocking(true)?;
    let stream = Stream(tokio::net::UnixStream::from_std(stream)?);
    Ok(Builder::authenticated_socket(stream, guid).p2p())
}

/// Says who this is, and gives the name of the connection.
fn sign_in(mut s: &UnixStream, keys: Option<&Path>) -> Result<String> {
    // QEMU does nothing else until this is over.
    s.set_read_timeout(Some(Duration::from_secs(5)))?;
    s.set_write_timeout(Some(Duration::from_secs(5)))?;
    let user = hex(rustix::process::geteuid().as_raw().to_string().as_bytes());
    s.write_all(format!("\0AUTH EXTERNAL {user}\r\n").as_bytes())?;
    let mut answer = line(s)?;
    if let (true, Some(keys)) = (answer.starts_with("REJECTED"), keys) {
        s.write_all(format!("AUTH DBUS_COOKIE_SHA1 {user}\r\n").as_bytes())?;
        let question = line(s)?;
        let reply = question
            .strip_prefix("DATA ")
            .and_then(unhex)
            .with_context(|| format!("QEMU wants no cookie: {question}"))?;
        let mut mine = [0; 16];
        rustix::rand::getrandom(&mut mine, rustix::rand::GetRandomFlags::empty())?;
        s.write_all(
            format!(
                "DATA {}\r\n",
                hex(prove(&reply, &hex(&mine), keys)?.as_bytes())
            )
            .as_bytes(),
        )?;
        answer = line(s)?;
    }
    let Some(guid) = answer.strip_prefix("OK ") else {
        bail!("QEMU refused the connection: {answer}");
    };
    s.write_all(b"NEGOTIATE_UNIX_FD\r\n")?;
    let files = line(s)?;
    if files != "AGREE_UNIX_FD" {
        bail!("QEMU does not share its memory: {files}");
    }
    s.write_all(b"BEGIN\r\n")?;
    Ok(guid.to_string())
}

/// The answer to QEMU's question: a hash that only who has the cookie can make.
fn prove(question: &str, mine: &str, keys: &Path) -> Result<String> {
    let mut words = question.split(' ');
    let (Some(file), Some(id), Some(theirs)) = (words.next(), words.next(), words.next()) else {
        bail!("QEMU's question is not valid");
    };
    if file.is_empty() || file.starts_with('.') || file.contains('/') {
        bail!("QEMU names a cookie file that is not valid");
    }
    let path = keys.join(file);
    let cookies =
        std::fs::read_to_string(&path).with_context(|| format!("read {}", path.display()))?;
    let cookie = cookies
        .lines()
        .find_map(|l| l.strip_prefix(id)?.strip_prefix(' ')?.split(' ').nth(1))
        .context("QEMU's cookie is not in its file")?;
    let hash = Sha1::digest(format!("{theirs}:{mine}:{cookie}"));
    Ok(format!("{mine} {}", hex(&hash)))
}

/// One byte at a time: what comes after the last line is for zbus.
fn line(mut s: &UnixStream) -> Result<String> {
    let mut text = Vec::new();
    let mut byte = [0];
    while !text.ends_with(b"\r\n") {
        if text.len() > 4096 {
            bail!("QEMU's answer is too long");
        }
        s.read_exact(&mut byte).context("QEMU does not answer")?;
        text.push(byte[0]);
    }
    text.truncate(text.len() - 2);
    Ok(String::from_utf8(text)?)
}

fn hex(bytes: &[u8]) -> String {
    bytes.iter().map(|b| format!("{b:02x}")).collect()
}

fn unhex(text: &str) -> Option<String> {
    let bytes = text.as_bytes().chunks(2).map(|c| {
        let digits = std::str::from_utf8(c).ok().filter(|c| c.len() == 2)?;
        u8::from_str_radix(digits, 16).ok()
    });
    String::from_utf8(bytes.collect::<Option<_>>()?).ok()
}

/// A socket that is signed in. zbus has its own for all others only.
#[derive(Debug)]
struct Stream(tokio::net::UnixStream);

#[derive(Debug)]
struct Half(Arc<tokio::net::UnixStream>);

impl Socket for Stream {
    type ReadHalf = Half;
    type WriteHalf = Half;

    fn split(self) -> Split<Half, Half> {
        let stream = Arc::new(self.0);
        Split::new(Half(stream.clone()), Half(stream))
    }
}

#[async_trait]
impl ReadHalf for Half {
    async fn recvmsg(&mut self, buf: &mut [u8]) -> io::Result<(usize, Vec<OwnedFd>)> {
        self.0
            .async_io(Interest::READABLE, || {
                let mut space =
                    [std::mem::MaybeUninit::uninit(); rustix::cmsg_space!(ScmRights(8))];
                let mut extra = RecvAncillaryBuffer::new(&mut space);
                let got = rustix::net::recvmsg(
                    self.0.as_fd(),
                    &mut [IoSliceMut::new(buf)],
                    &mut extra,
                    RecvFlags::CMSG_CLOEXEC,
                )?;
                let files = extra.drain().filter_map(|m| match m {
                    RecvAncillaryMessage::ScmRights(files) => Some(files),
                    _ => None,
                });
                Ok((got.bytes, files.flatten().collect()))
            })
            .await
    }

    fn can_pass_unix_fd(&self) -> bool {
        true
    }
}

#[async_trait]
impl WriteHalf for Half {
    /// Only answers go to QEMU, and those have no files.
    async fn sendmsg(&mut self, buf: &[u8], files: &[BorrowedFd<'_>]) -> io::Result<usize> {
        if !files.is_empty() {
            return Err(io::ErrorKind::InvalidInput.into());
        }
        self.0
            .async_io(Interest::WRITABLE, || self.0.try_write(buf))
            .await
    }

    async fn close(&mut self) -> io::Result<()> {
        Ok(rustix::net::shutdown(
            self.0.as_fd(),
            rustix::net::Shutdown::Both,
        )?)
    }
}

// ── What QEMU calls ─────────────────────────────────────────────

/// Where QEMU looks for [`Screen`] and [`ScreenMap`].
pub const SCREEN: &str = "/org/qemu/Display1/Listener";
/// Where QEMU looks for [`Sound`].
pub const SOUND: &str = "/org/qemu/Display1/AudioOutListener";

pub struct Screen<H>(pub H);

// `spawn = false` keeps the calls in their order.
#[zbus::interface(name = "org.qemu.Display1.Listener", spawn = false)]
impl<H: ConsoleListenerHandler> Screen<H> {
    async fn scanout(
        &mut self,
        width: u32,
        height: u32,
        stride: u32,
        format: u32,
        data: serde_bytes::ByteBuf,
    ) {
        let data = data.into_vec();
        self.0
            .scanout(Scanout {
                width,
                height,
                stride,
                format,
                data,
            })
            .await;
    }

    #[allow(clippy::too_many_arguments)]
    async fn update(
        &mut self,
        x: i32,
        y: i32,
        w: i32,
        h: i32,
        stride: u32,
        format: u32,
        data: serde_bytes::ByteBuf,
    ) {
        let data = data.into_vec();
        self.0
            .update(Update {
                x,
                y,
                w,
                h,
                stride,
                format,
                data,
            })
            .await;
    }

    async fn disable(&mut self) {
        self.0.disable().await;
    }

    async fn mouse_set(&mut self, x: i32, y: i32, on: i32) {
        self.0.mouse_set(MouseSet { x, y, on }).await;
    }

    async fn cursor_define(
        &mut self,
        width: i32,
        height: i32,
        hot_x: i32,
        hot_y: i32,
        data: serde_bytes::ByteBuf,
    ) {
        let data = data.into_vec();
        self.0
            .cursor_define(Cursor {
                width,
                height,
                hot_x,
                hot_y,
                data,
            })
            .await;
    }

    #[zbus(property)]
    fn interfaces(&self) -> Vec<String> {
        self.0.interfaces()
    }
}

/// The picture in memory that QEMU shares, so no frame is copied over D-Bus.
pub struct ScreenMap<H>(pub H);

#[zbus::interface(name = "org.qemu.Display1.Listener.Unix.Map", spawn = false)]
impl<H: ConsoleListenerMapHandler> ScreenMap<H> {
    async fn scanout_map(
        &mut self,
        fd: Fd<'_>,
        offset: u32,
        width: u32,
        height: u32,
        stride: u32,
        format: u32,
    ) -> zbus::fdo::Result<()> {
        let fd = fd
            .as_fd()
            .try_clone_to_owned()
            .map_err(|e| zbus::fdo::Error::Failed(e.to_string()))?;
        self.0
            .scanout_map(ScanoutMap {
                fd,
                offset,
                width,
                height,
                stride,
                format,
            })
            .await;
        Ok(())
    }

    async fn update_map(&mut self, x: i32, y: i32, w: i32, h: i32) -> zbus::fdo::Result<()> {
        self.0.update_map(UpdateMap { x, y, w, h }).await;
        Ok(())
    }
}

pub struct Sound<H>(pub H);

#[zbus::interface(name = "org.qemu.Display1.AudioOutListener", spawn = false)]
impl<H: AudioOutHandler> Sound<H> {
    #[allow(clippy::too_many_arguments)]
    async fn init(
        &mut self,
        id: u64,
        bits: u8,
        is_signed: bool,
        is_float: bool,
        freq: u32,
        nchannels: u8,
        bytes_per_frame: u32,
        bytes_per_second: u32,
        be: bool,
    ) {
        let info = PCMInfo {
            bits,
            is_signed,
            is_float,
            freq,
            nchannels,
            bytes_per_frame,
            bytes_per_second,
            be,
        };
        self.0.init(id, info).await;
    }

    async fn fini(&mut self, id: u64) {
        self.0.fini(id).await;
    }

    async fn set_enabled(&mut self, id: u64, enabled: bool) {
        self.0.set_enabled(id, enabled).await;
    }

    async fn set_volume(&mut self, id: u64, mute: bool, volume: serde_bytes::ByteBuf) {
        let volume = volume.into_vec();
        self.0.set_volume(id, Volume { mute, volume }).await;
    }

    async fn write(&mut self, id: u64, data: serde_bytes::ByteBuf) {
        self.0.write(id, data.into_vec()).await;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// QEMU's side of the sign-in, for a peer that it cannot see.
    fn qemu(mut s: UnixStream, cookie: &'static str) -> std::thread::JoinHandle<Vec<String>> {
        std::thread::spawn(move || {
            let mut heard = vec![line(&s).unwrap()];
            s.write_all(b"REJECTED EXTERNAL DBUS_COOKIE_SHA1\r\n")
                .unwrap();
            let Ok(asks) = line(&s) else { return heard };
            heard.push(asks);
            let question = hex(b"org_gtk_gdbus_general 7 abc");
            s.write_all(format!("DATA {question}\r\n").as_bytes())
                .unwrap();
            let Ok(answer) = line(&s) else { return heard };
            let answer = unhex(answer.strip_prefix("DATA ").unwrap()).unwrap();
            let (theirs, hash) = answer.split_once(' ').unwrap();
            let want = hex(&Sha1::digest(format!("abc:{theirs}:{cookie}")));
            if hash != want {
                s.write_all(b"REJECTED\r\n").unwrap();
                return heard;
            }
            s.write_all(b"OK 0123456789abcdef0123456789abcdef\r\n")
                .unwrap();
            heard.push(line(&s).unwrap());
            // The first call comes right behind the answer, and is not lost.
            s.write_all(b"AGREE_UNIX_FD\r\nl").unwrap();
            heard.push(line(&s).unwrap());
            heard
        })
    }

    fn keys(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("corral-keys-{}-{name}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(
            dir.join("org_gtk_gdbus_general"),
            "77 1700000000 wrong\n7 1700000000 secret\n",
        )
        .unwrap();
        dir
    }

    #[test]
    fn a_cookie_proves_who_this_is() {
        let dir = keys("good");
        let (us, them) = UnixStream::pair().unwrap();
        let qemu = qemu(them, "secret");
        assert_eq!(
            sign_in(&us, Some(&dir)).unwrap(),
            "0123456789abcdef0123456789abcdef"
        );
        let mut next = [0];
        (&us).read_exact(&mut next).unwrap();
        assert_eq!(&next, b"l");
        let heard = qemu.join().unwrap();
        assert!(heard[0].starts_with("\0AUTH EXTERNAL "), "{heard:?}");
        assert_eq!(heard[3], "BEGIN");
        std::fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn a_wrong_cookie_or_none_is_an_error() {
        let dir = keys("bad");
        for (cookie, keys) in [("other", Some(dir.as_path())), ("secret", None)] {
            let (us, them) = UnixStream::pair().unwrap();
            let qemu = qemu(them, cookie);
            let e = sign_in(&us, keys).unwrap_err().to_string();
            assert!(e.contains("refused"), "{e}");
            drop(us);
            qemu.join().unwrap();
        }
        std::fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn a_question_cannot_name_another_file() {
        for file in ["../x", "/etc/passwd", ".x", ""] {
            let e = prove(&format!("{file} 7 abc"), "m", Path::new("/")).unwrap_err();
            assert!(e.to_string().contains("not valid"), "{e}");
        }
    }
}

//! The guest agent: spice-vdagent on Linux, the SPICE guest tools on Windows.
//!
//! QEMU has its own part for it, which carries text only, and one port has one
//! owner. So this program holds the port. It does the clipboard, and the mouse
//! of a VM without a tablet, for the viewer. For files it only passes the
//! messages on, between the guest and Corral: `pkg/vdagent` has that part of
//! the protocol, and the VMs on a person's own computer use it too.
//!
//! The guest is not trusted. It gets what a person copied when it asks for it,
//! and what comes from it has a size limit.

use anyhow::{Result, bail};
use std::collections::{HashMap, VecDeque};
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::Duration;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::net::{UnixListener, UnixStream};
use tokio::sync::{Semaphore, mpsc, oneshot, watch};
use tracing::{debug, info, warn};

// The messages of spice/vd_agent.h.
const MOUSE: u32 = 1;
const CLIPBOARD: u32 = 4;
const CAPABILITIES: u32 = 6;
const GRAB: u32 = 7;
const REQUEST: u32 = 8;
const RELEASE: u32 = 9;
const FILE_START: u32 = 10;
const FILE_STATUS: u32 = 11;
const FILE_DATA: u32 = 12;

const CAP_MOUSE: u32 = 0;
const CAP_CLIPBOARD: u32 = 3;
const CAP_BY_DEMAND: u32 = 5;
const CAP_SELECTION: u32 = 6;
const CAP_CRLF: u32 = 9;
const CAP_ERRORS: u32 = 14;

const PROTOCOL: u32 = 1;
const CLIENT_PORT: u32 = 1;
const CHUNK: usize = 2048;
const HEADER: usize = 20;
const CAN_SEND: u32 = 0;
const CANCELLED: u32 = 1;

/// The largest clipboard that goes either way.
pub const MAX_CLIPBOARD: usize = 32 << 20;
/// The largest message of Corral about a file. A block of a file is 64 KiB.
const MAX_FILE_MESSAGE: usize = 1 << 20;
/// How many files Corral may send at once.
const MAX_SENDERS: usize = 8;
/// How long the guest may not read at all.
const WRITE_LIMIT: Duration = Duration::from_secs(30);

/// What is in a clipboard.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
#[repr(u32)]
pub enum Kind {
    Text = 1,
    Png = 2,
}

impl Kind {
    fn from(n: u32) -> Option<Self> {
        [Kind::Text, Kind::Png].into_iter().find(|k| *k as u32 == n)
    }
}

type Answer = oneshot::Sender<Option<Vec<u8>>>;

/// The guest wants what the viewer copied.
pub struct Wanted {
    pub kind: Kind,
    pub answer: Answer,
}

#[derive(Debug, PartialEq)]
pub(crate) struct Message {
    kind: u32,
    pub(crate) body: Vec<u8>,
}

/// The way to the guest agent. It exists before the agent does.
#[derive(Clone, Debug)]
pub struct Agent(Arc<Shared>);

#[derive(Debug)]
struct Shared {
    clipboard: bool,
    /// What must not wait behind a file.
    first: mpsc::Sender<Message>,
    /// Files, and what is in a clipboard. Who sends waits for the guest.
    bulk: mpsc::Sender<Message>,
    /// What the agent can do. Nothing until it has answered.
    caps: watch::Sender<Option<Vec<u32>>>,
    /// What the guest copied last.
    offered: watch::Sender<Vec<Kind>>,
    /// How much a guest can make us send at once.
    answering: Arc<Semaphore>,
    state: Mutex<State>,
}

#[derive(Debug, Default)]
struct State {
    /// Who has the screen, and a number for it.
    viewer: Option<(u64, mpsc::Sender<Wanted>)>,
    /// The guest was told that the viewer copied something.
    grabbed: bool,
    /// What the viewer copied, until somebody copies something else. An agent
    /// that starts later hears of it then.
    copied: Vec<Kind>,
    /// What the viewer waits for. The guest answers in this order.
    asked: VecDeque<(Kind, Answer)>,
    senders: HashMap<u64, mpsc::Sender<Message>>,
    /// The number of a file at the guest, and whose it is, with the number there.
    files: HashMap<u32, (u64, u32)>,
    last: u64,
    last_file: u32,
}

fn numbers(b: &[u8]) -> impl Iterator<Item = u32> + '_ {
    b.as_chunks().0.iter().map(|c| u32::from_le_bytes(*c))
}

fn le32(values: impl IntoIterator<Item = u32>) -> Vec<u8> {
    values.into_iter().flat_map(u32::to_le_bytes).collect()
}

/// A message as it goes over the port: in chunks that both ends can take.
fn frame(m: &Message) -> Vec<u8> {
    let mut whole = le32([PROTOCOL, m.kind, 0, 0, m.body.len() as u32]);
    whole.extend_from_slice(&m.body);
    whole
        .chunks(CHUNK)
        .flat_map(|c| [&le32([CLIENT_PORT, c.len() as u32])[..], c].concat())
        .collect()
}

struct Reader<R> {
    from: R,
    part: Vec<u8>,
    limit: usize,
}

impl<R: AsyncRead + Unpin> Reader<R> {
    fn new(from: R, limit: usize) -> Self {
        Self {
            from,
            part: Vec::new(),
            limit,
        }
    }

    async fn next(&mut self) -> Result<Message> {
        loop {
            if let Some(m) = self.take()? {
                return Ok(m);
            }
            let port = self.from.read_u32_le().await?;
            let size = self.from.read_u32_le().await? as usize;
            if !(1..=2).contains(&port) || size > 1 << 20 {
                bail!("that is not a guest agent");
            }
            let start = self.part.len();
            self.part.resize(start + size, 0);
            self.from.read_exact(&mut self.part[start..]).await?;
            if port != CLIENT_PORT {
                self.part.truncate(start);
            }
        }
    }

    fn take(&mut self) -> Result<Option<Message>> {
        if self.part.len() < HEADER {
            return Ok(None);
        }
        let head: Vec<u32> = numbers(&self.part[..HEADER]).collect();
        let (kind, length) = (head[1], head[4] as usize);
        if length > self.limit {
            bail!("a message of {length} bytes is too long");
        }
        if self.part.len() < HEADER + length {
            return Ok(None);
        }
        let rest = self.part.split_off(HEADER + length);
        let body = std::mem::replace(&mut self.part, rest).split_off(HEADER);
        Ok(Some(Message { kind, body }))
    }
}

impl Agent {
    /// Looks for the guest agent behind QEMU's `socket` from now on. With
    /// `files`, Corral can send files over the socket of that name.
    pub fn start(socket: PathBuf, clipboard: bool, files: Option<PathBuf>) -> Result<Self> {
        let (first, first_rx) = mpsc::channel(64);
        let (bulk_tx, bulk_rx) = mpsc::channel(2);
        let agent = Self(Arc::new(Shared {
            clipboard,
            first,
            bulk: bulk_tx,
            answering: Arc::new(Semaphore::new(4)),
            caps: watch::Sender::new(None),
            offered: watch::Sender::new(Vec::new()),
            state: Mutex::default(),
        }));
        if let Some(path) = files {
            let listener = listen(&path)?;
            let agent = agent.clone();
            tokio::spawn(async move { agent.accept(listener).await });
        }
        let run = agent.clone();
        tokio::spawn(async move { run.run(&socket, first_rx, bulk_rx).await });
        Ok(agent)
    }

    fn state(&self) -> MutexGuard<'_, State> {
        self.0.state.lock().unwrap()
    }

    fn has(&self, cap: u32) -> bool {
        let caps = self.0.caps.borrow();
        let word = caps.as_ref().and_then(|c| c.get(cap as usize / 32));
        word.is_some_and(|w| w & (1 << (cap % 32)) != 0)
    }

    async fn run(
        &self,
        socket: &Path,
        mut first: mpsc::Receiver<Message>,
        mut bulk: mpsc::Receiver<Message>,
    ) {
        loop {
            // QEMU makes the socket, and that can come after this program.
            if let Ok(stream) = UnixStream::connect(socket).await {
                info!("the agent's port is open");
                while first.try_recv().is_ok() || bulk.try_recv().is_ok() {}
                let (from, to) = stream.into_split();
                let announce = self.announcement(true);
                let end = tokio::select! {
                    r = self.read(from) => r,
                    r = write(to, announce, &mut first, &mut bulk) => r,
                };
                info!("the agent's port closed: {:#}", end.unwrap_err());
                self.forget();
            }
            tokio::time::sleep(Duration::from_secs(1)).await;
        }
    }

    fn forget(&self) {
        self.0.caps.send_replace(None);
        self.0.offered.send_replace(Vec::new());
        let mut s = self.state();
        s.asked.clear();
        s.senders.clear();
        s.files.clear();
    }

    fn announcement(&self, ask: bool) -> Message {
        let mut caps = 1 << CAP_MOUSE | 1 << CAP_ERRORS;
        if self.0.clipboard {
            caps |= 1 << CAP_CLIPBOARD | 1 << CAP_BY_DEMAND | 1 << CAP_SELECTION;
        }
        Message {
            kind: CAPABILITIES,
            body: le32([ask.into(), caps]),
        }
    }

    /// Sends something small. What the guest does not read is lost.
    fn send(&self, kind: u32, body: Vec<u8>) {
        if self.0.first.try_send(Message { kind, body }).is_err() {
            debug!(kind, "the guest agent does not read");
        }
    }

    async fn read(&self, from: impl AsyncRead + Unpin) -> Result<()> {
        let mut from = Reader::new(from, MAX_CLIPBOARD + 8);
        loop {
            let m = from.next().await?;
            self.heard(m);
        }
    }

    fn heard(&self, m: Message) {
        let mut body = &m.body[..];
        if matches!(m.kind, GRAB | RELEASE | REQUEST | CLIPBOARD) {
            if !self.0.clipboard {
                return;
            }
            if self.has(CAP_SELECTION) {
                // The selection of the mouse is not the clipboard.
                let Some((&[0, ..], rest)) = body.split_first_chunk::<4>() else {
                    return;
                };
                body = rest;
            }
        }
        match m.kind {
            CAPABILITIES => {
                let mut words = numbers(body);
                let ask = words.next();
                let new = self.0.caps.send_replace(Some(words.collect())).is_none();
                if ask == Some(1) {
                    // A new agent. It does not know of anything before.
                    self.state().asked.clear();
                    self.0.offered.send_replace(Vec::new());
                    let m = self.announcement(false);
                    self.send(m.kind, m.body);
                }
                if new || ask == Some(1) {
                    self.tell_copied();
                }
            }
            GRAB => {
                let mut s = self.state();
                s.grabbed = false;
                s.copied.clear();
                drop(s);
                self.0
                    .offered
                    .send_replace(numbers(body).filter_map(Kind::from).collect());
            }
            RELEASE => {
                self.0.offered.send_replace(Vec::new());
            }
            REQUEST => self.requested(numbers(body).next().unwrap_or(0)),
            CLIPBOARD => {
                let Some((kind, data)) = body.split_first_chunk::<4>() else {
                    return;
                };
                if let Some((asked, answer)) = self.state().asked.pop_front() {
                    let same = u32::from_le_bytes(*kind) == asked as u32;
                    let _ = answer.send(same.then(|| data.to_vec()));
                }
            }
            FILE_STATUS => {
                let mut s = self.state();
                let Some(id) = numbers(body).next() else {
                    return;
                };
                let Some(&(sender, theirs)) = s.files.get(&id) else {
                    return;
                };
                let body = [&theirs.to_le_bytes()[..], &body[4..]].concat();
                if let Some(tx) = s.senders.get_mut(&sender) {
                    // An agent says two or three things about a file, not more.
                    let _ = tx.try_send(Message { kind: m.kind, body });
                }
                if numbers(&m.body).nth(1) != Some(CAN_SEND) {
                    s.files.remove(&id); // the last word about it
                }
            }
            _ => {}
        }
    }

    // ── The clipboard ───────────────────────────────────────────

    /// Starts the clipboard messages of an agent that knows more than one.
    fn selection(&self) -> Vec<u8> {
        vec![0; if self.has(CAP_SELECTION) { 4 } else { 0 }]
    }

    fn requested(&self, kind: u32) {
        let Ok(turn) = self.0.answering.clone().try_acquire_owned() else {
            return;
        };
        let (answer, data) = oneshot::channel();
        if let (Some(kind), Some((_, tx))) = (Kind::from(kind), &self.state().viewer) {
            // Too many at once get no data: `answer` goes away.
            let _ = tx.try_send(Wanted { kind, answer });
        }
        let agent = self.clone();
        tokio::spawn(async move {
            let data = data.await.ok().flatten();
            let kind = if data.is_some() { kind } else { 0 };
            let mut body = agent.selection();
            body.extend(kind.to_le_bytes());
            body.extend(data.unwrap_or_default());
            let kind = CLIPBOARD;
            // An error means that this program ends.
            let _ = agent.0.bulk.send(Message { kind, body }).await;
            drop(turn);
        });
    }

    /// Tells the guest what the viewer copied last, once its agent can hear it.
    fn tell_copied(&self) {
        if !self.has(CAP_BY_DEMAND) {
            return;
        }
        let mut s = self.state();
        if s.copied.is_empty() {
            return;
        }
        s.grabbed = true;
        let kinds = le32(s.copied.iter().map(|k| *k as u32));
        drop(s);
        self.0.offered.send_replace(Vec::new());
        self.send(GRAB, [self.selection(), kinds].concat());
    }

    /// Makes the caller the one that has the screen. It gets what the guest
    /// wants, until it is dropped or somebody else comes.
    pub fn view(&self) -> (Viewer, mpsc::Receiver<Wanted>) {
        let (tx, rx) = mpsc::channel(8);
        let mut s = self.state();
        s.last += 1;
        s.copied.clear();
        s.viewer = Some((s.last, tx));
        let viewer = Viewer {
            agent: self.clone(),
            id: s.last,
        };
        (viewer, rx)
    }

    /// What the guest copied last, and news about it.
    pub fn offered(&self) -> watch::Receiver<Vec<Kind>> {
        self.0.offered.subscribe()
    }

    /// The guest's clipboard, if it gives it.
    pub async fn fetch(&self, kind: Kind) -> Option<Vec<u8>> {
        let (tx, rx) = oneshot::channel();
        if !self.0.offered.borrow().contains(&kind) {
            return None;
        }
        {
            let mut s = self.state();
            if s.asked.len() > 32 {
                return None;
            }
            s.asked.push_back((kind, tx));
        }
        let mut body = self.selection();
        body.extend((kind as u32).to_le_bytes());
        self.send(REQUEST, body);
        let wait = tokio::time::timeout(Duration::from_secs(10), rx);
        wait.await.ok()?.ok()?
    }

    /// Whether the guest ends its lines as Windows does.
    pub fn crlf(&self) -> bool {
        self.has(CAP_CRLF)
    }

    // ── The mouse ───────────────────────────────────────────────

    /// Whether the guest's agent can move the pointer.
    pub fn has_mouse(&self) -> bool {
        self.has(CAP_MOUSE)
    }

    /// Moves the guest's pointer. For a VM whose own mouse has no positions.
    pub fn mouse(&self, monitor: u8, x: u32, y: u32, buttons: u32) {
        if self.has_mouse() {
            let mut body = le32([x, y, buttons]);
            body.push(monitor);
            self.send(MOUSE, body);
        }
    }

    // ── Files ───────────────────────────────────────────────────

    async fn accept(&self, listener: UnixListener) {
        loop {
            match listener.accept().await {
                Ok((stream, _)) => {
                    let agent = self.clone();
                    tokio::spawn(async move { agent.sender(stream).await });
                }
                Err(e) => {
                    warn!("nobody can send files for now: {e}");
                    tokio::time::sleep(Duration::from_secs(1)).await;
                }
            }
        }
    }

    /// Serves one Corral that sends files.
    async fn sender(&self, stream: UnixStream) {
        let (tx, rx) = mpsc::channel(16);
        let me = {
            let mut s = self.state();
            if s.senders.len() >= MAX_SENDERS {
                return;
            }
            s.last += 1;
            let me = s.last;
            s.senders.insert(me, tx);
            me
        };
        let (from, to) = stream.into_split();
        let answers = tokio::spawn(answer(to, self.0.caps.subscribe(), rx));
        let mut from = Reader::new(from, MAX_FILE_MESSAGE);
        while let Ok(m) = from.next().await {
            let Some(m) = self.of_file(me, m) else {
                continue;
            };
            // It waits here while the guest is slow, and so does Corral.
            if self.0.bulk.send(m).await.is_err() {
                break;
            }
        }
        answers.abort();
        let open: Vec<u32> = {
            let mut s = self.state();
            s.senders.remove(&me);
            let mine = s.files.iter().filter(|(_, f)| f.0 == me);
            mine.map(|(id, _)| *id).collect()
        };
        for id in open {
            self.state().files.remove(&id);
            let body = le32([id, CANCELLED]);
            let kind = FILE_STATUS;
            if self.0.bulk.send(Message { kind, body }).await.is_err() {
                return;
            }
        }
    }

    /// The message with the number that its file has at the guest. Only what
    /// is about files gets through.
    fn of_file(&self, sender: u64, mut m: Message) -> Option<Message> {
        if !matches!(m.kind, FILE_START | FILE_STATUS | FILE_DATA) {
            return None;
        }
        let theirs = numbers(&m.body).next()?;
        let mut s = self.state();
        let known = s.files.iter().find(|(_, f)| **f == (sender, theirs));
        let id = match (known.map(|(id, _)| *id), m.kind) {
            (None, FILE_START) if s.senders.contains_key(&sender) && s.files.len() < 256 => {
                loop {
                    s.last_file = s.last_file.wrapping_add(1);
                    if !s.files.contains_key(&s.last_file) {
                        break;
                    }
                }
                let id = s.last_file;
                s.files.insert(id, (sender, theirs));
                id
            }
            (Some(id), FILE_STATUS | FILE_DATA) => id,
            _ => return None,
        };
        m.body[..4].copy_from_slice(&id.to_le_bytes());
        Some(m)
    }
}

/// The one that has the screen.
#[derive(Debug)]
pub struct Viewer {
    agent: Agent,
    id: u64,
}

impl Viewer {
    pub fn agent(&self) -> &Agent {
        &self.agent
    }

    /// Tells the guest what the viewer copied. An empty list takes it back.
    pub fn offer(&self, kinds: &[Kind]) {
        let mut s = self.agent.state();
        if s.viewer.as_ref().is_none_or(|v| v.0 != self.id) {
            return; // Somebody else has the screen now.
        }
        s.copied = kinds.to_vec();
        if !kinds.is_empty() {
            drop(s);
            return self.agent.tell_copied();
        }
        // What the guest itself copied stays.
        let had = std::mem::take(&mut s.grabbed);
        drop(s);
        if had {
            self.agent.send(RELEASE, self.agent.selection());
        }
    }
}

impl Drop for Viewer {
    fn drop(&mut self) {
        let mut s = self.agent.state();
        if s.viewer.as_ref().is_some_and(|v| v.0 == self.id) {
            s.viewer = None;
            s.copied.clear();
            if std::mem::take(&mut s.grabbed) {
                drop(s);
                self.agent.send(RELEASE, self.agent.selection());
            }
        }
    }
}

/// A socket for programs of this container only.
pub fn listen(path: &Path) -> Result<UnixListener> {
    // A socket that an earlier run left. A bind would fail on it.
    let _ = std::fs::remove_file(path);
    let listener = UnixListener::bind(path)?;
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600))?;
    Ok(listener)
}

async fn write(
    mut to: impl AsyncWrite + Unpin,
    announcement: Message,
    first: &mut mpsc::Receiver<Message>,
    bulk: &mut mpsc::Receiver<Message>,
) -> Result<()> {
    let mut next = announcement;
    loop {
        for chunk in frame(&next).chunks(CHUNK + 8) {
            tokio::time::timeout(WRITE_LIMIT, to.write_all(chunk)).await??;
        }
        next = tokio::select! {
            biased;
            Some(m) = first.recv() => m,
            Some(m) = bulk.recv() => m,
            else => bail!("nobody is left"),
        };
    }
}

/// Tells Corral what the guest says about files. First what the agent can do,
/// once there is one.
async fn answer(
    mut to: impl AsyncWrite + Unpin,
    mut caps: watch::Receiver<Option<Vec<u32>>>,
    mut news: mpsc::Receiver<Message>,
) {
    let Ok(caps) = caps.wait_for(Option::is_some).await.map(|c| c.clone()) else {
        return;
    };
    let mut next = Message {
        kind: CAPABILITIES,
        body: le32([0].into_iter().chain(caps.unwrap_or_default())),
    };
    while to.write_all(&frame(&next)).await.is_ok() {
        match news.recv().await {
            Some(m) => next = m,
            None => break,
        }
    }
    // The guest is gone, and Corral should know.
    let _ = to.shutdown().await;
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;
    use tokio::net::unix::{OwnedReadHalf, OwnedWriteHalf};

    /// The other end of a port, or of the socket for files.
    pub(crate) struct End(Reader<OwnedReadHalf>, OwnedWriteHalf);

    impl End {
        fn new(s: UnixStream) -> Self {
            let (r, w) = s.into_split();
            Self(Reader::new(r, MAX_CLIPBOARD), w)
        }

        pub(crate) async fn next(&mut self) -> Message {
            let next = tokio::time::timeout(Duration::from_secs(5), self.0.next());
            next.await.expect("no message").unwrap()
        }

        async fn say(&mut self, kind: u32, body: Vec<u8>) {
            self.1
                .write_all(&frame(&Message { kind, body }))
                .await
                .unwrap();
        }
    }

    pub(crate) struct Setup {
        pub(crate) agent: Agent,
        pub(crate) guest: End,
        files: PathBuf,
        dir: PathBuf,
    }

    impl Drop for Setup {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.dir);
        }
    }

    /// A guest whose agent can do what `caps` says.
    pub(crate) async fn setup(name: &str, clipboard: bool, caps: u32) -> Setup {
        let dir = std::env::temp_dir().join(format!("corral-{name}-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let (port, files) = (dir.join("port"), dir.join("files"));
        let qemu = listen(&port).unwrap();
        let agent = Agent::start(port, clipboard, Some(files.clone())).unwrap();
        let mut guest = End::new(qemu.accept().await.unwrap().0);
        let hello = guest.next().await;
        assert_eq!(hello.kind, CAPABILITIES);
        let sees: Vec<u32> = numbers(&hello.body).collect();
        assert_eq!(sees[0], 1, "it asks what the agent can do");
        assert_eq!(sees[1] & (1 << CAP_CLIPBOARD) != 0, clipboard);
        guest.say(CAPABILITIES, le32([0, caps])).await;
        let mut known = agent.0.caps.subscribe();
        known.wait_for(Option::is_some).await.unwrap();
        Setup {
            agent,
            guest,
            files,
            dir,
        }
    }

    const MODERN: u32 = 1 << CAP_BY_DEMAND | 1 << CAP_SELECTION;

    #[tokio::test]
    async fn the_clipboard_goes_both_ways() {
        let mut s = setup("clip", true, MODERN).await;
        // Out of the guest. The picture is larger than a chunk.
        let mut offered = s.agent.offered();
        s.guest.say(GRAB, le32([0, 2])).await;
        offered.wait_for(|k| k[..] == [Kind::Png]).await.unwrap();
        assert_eq!(s.agent.fetch(Kind::Text).await, None, "it has no text");
        let picture = vec![7; 5000];
        let (got, ()) = tokio::join!(s.agent.fetch(Kind::Png), async {
            let m = s.guest.next().await;
            assert_eq!((m.kind, m.body), (REQUEST, le32([0, 2])));
            let body = [le32([0, 2]), picture.clone()].concat();
            s.guest.say(CLIPBOARD, body).await;
        });
        assert_eq!(got, Some(picture));

        // Into the guest, only once it asks.
        let (viewer, mut wanted) = s.agent.view();
        viewer.offer(&[Kind::Text]);
        let m = s.guest.next().await;
        assert_eq!((m.kind, m.body), (GRAB, le32([0, 1])));
        s.guest.say(REQUEST, le32([0, 1])).await;
        let w = wanted.recv().await.unwrap();
        assert_eq!(w.kind, Kind::Text);
        w.answer.send(Some(b"hi".into())).unwrap();
        let m = s.guest.next().await;
        assert_eq!(
            (m.kind, m.body),
            (CLIPBOARD, [&le32([0, 1])[..], b"hi"].concat())
        );
        // The guest gets nothing of a viewer that left.
        drop(viewer);
        assert_eq!(s.guest.next().await.kind, RELEASE);
        s.guest.say(REQUEST, le32([0, 1])).await;
        assert_eq!(s.guest.next().await.body, le32([0, 0]));
    }

    #[tokio::test]
    async fn an_agent_that_starts_later_hears_what_was_copied() {
        let mut s = setup("late", true, 0).await;
        let (viewer, _wanted) = s.agent.view();
        viewer.offer(&[Kind::Text]);
        // The one that starts now can do more, and asks what we can do.
        s.guest.say(CAPABILITIES, le32([1, MODERN])).await;
        assert_eq!(s.guest.next().await.kind, CAPABILITIES);
        let m = s.guest.next().await;
        assert_eq!((m.kind, m.body), (GRAB, le32([0, 1])));

        // The guest copies something, so the next agent hears nothing old.
        s.guest.say(GRAB, le32([0, 1])).await;
        s.guest.say(CAPABILITIES, le32([1, MODERN])).await;
        assert_eq!(s.guest.next().await.kind, CAPABILITIES);

        // Nor what somebody copied who no longer has the screen.
        let (_second, _wanted) = s.agent.view();
        viewer.offer(&[Kind::Text]);
        s.guest.say(CAPABILITIES, le32([1, MODERN])).await;
        assert_eq!(s.guest.next().await.kind, CAPABILITIES);
        s.guest.say(CAPABILITIES, le32([1, MODERN])).await;
        assert_eq!(s.guest.next().await.kind, CAPABILITIES);
    }

    #[tokio::test]
    async fn the_clipboard_stays_shut_without_the_permission() {
        let mut s = setup("shut", false, MODERN).await;
        s.guest.say(GRAB, le32([0, 1])).await;
        s.guest.say(REQUEST, le32([0, 1])).await;
        s.guest.say(CAPABILITIES, le32([1, MODERN])).await;
        // The answer to the last question is the first thing it says.
        assert_eq!(s.guest.next().await.kind, CAPABILITIES);
        assert!(s.agent.offered().borrow().is_empty());
    }

    #[tokio::test]
    async fn files_of_two_senders_do_not_mix() {
        let mut s = setup("files", true, MODERN).await;
        let mut a = End::new(UnixStream::connect(&s.files).await.unwrap());
        let mut b = End::new(UnixStream::connect(&s.files).await.unwrap());
        let hello = a.next().await;
        assert_eq!((hello.kind, hello.body), (CAPABILITIES, le32([0, MODERN])));
        b.next().await;
        // Only files get through this socket.
        a.say(GRAB, le32([0, 1])).await;
        a.say(FILE_DATA, le32([9, 0, 0])).await;
        a.say(FILE_START, [&le32([1])[..], b"a"].concat()).await;
        let first = s.guest.next().await;
        assert_eq!((first.kind, &first.body[4..]), (FILE_START, &b"a"[..]));
        b.say(FILE_START, [&le32([1])[..], b"b"].concat()).await;
        let second = s.guest.next().await;
        assert_eq!((second.kind, &second.body[4..]), (FILE_START, &b"b"[..]));
        assert_ne!(first.body[..4], second.body[..4]);

        // The answers find the way back.
        let id = |m: &Message| numbers(&m.body).next().unwrap();
        s.guest
            .say(FILE_STATUS, le32([id(&second), CAN_SEND]))
            .await;
        let m = b.next().await;
        assert_eq!((m.kind, m.body), (FILE_STATUS, le32([1, CAN_SEND])));

        // Somebody who goes away leaves no half of a file.
        drop(b);
        let m = s.guest.next().await;
        assert_eq!(
            (m.kind, m.body),
            (FILE_STATUS, le32([id(&second), CANCELLED]))
        );
        // A file that the guest has needs no end.
        s.guest.say(FILE_STATUS, le32([id(&first), 3])).await;
        a.next().await;
        drop(a);
        s.agent.mouse(0, 1, 2, 0);
        s.agent.send(RELEASE, Vec::new());
        assert_eq!(s.guest.next().await.kind, RELEASE);
    }

    #[tokio::test]
    async fn a_viewer_without_a_tablet_moves_the_mouse() {
        let mut s = setup("mouse", false, 1 << CAP_MOUSE).await;
        s.agent.mouse(0, 300, 200, 2);
        let m = s.guest.next().await;
        let want = [le32([300, 200, 2]), vec![0]].concat();
        assert_eq!((m.kind, m.body), (MOUSE, want));
    }

    #[tokio::test]
    async fn a_message_has_a_limit() {
        let whole = frame(&Message {
            kind: CLIPBOARD,
            body: vec![0; 3000],
        });
        assert!(Reader::new(&whole[..], 2999).next().await.is_err());
        let m = Reader::new(&whole[..], 3000).next().await.unwrap();
        assert_eq!(m.body.len(), 3000);
    }
}

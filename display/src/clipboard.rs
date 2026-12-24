//! The clipboard of the viewer and that of the guest, as one: text and
//! pictures. RDP has pictures as Windows does, and the guest agent as PNG.
//!
//! Neither side gets the content before somebody pastes it.

use crate::agent::{Agent, Kind, MAX_CLIPBOARD, Viewer, Wanted};
use ironrdp::cliprdr::backend::{ClipboardMessage, CliprdrBackend, CliprdrBackendFactory};
use ironrdp::cliprdr::pdu::{
    ClipboardFormat, ClipboardFormatId, ClipboardGeneralCapabilityFlags, FileContentsRequest,
    FileContentsResponse, FormatDataRequest, FormatDataResponse, LockDataId,
    OwnedFormatDataResponse,
};
use ironrdp::core::{ReadCursor, impl_as_any};
use ironrdp::pdu::utils::{CharacterSet, read_string_from_cursor};
use ironrdp::server::{CliprdrServerFactory, ServerEvent, ServerEventSender};
use ironrdp_cliprdr_format::bitmap::{dib_to_png, dibv5_to_png, png_to_cf_dib};
use std::collections::VecDeque;
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::Duration;
use tokio::sync::{mpsc, oneshot};
use tracing::{debug, warn};

const TEXT: ClipboardFormatId = ClipboardFormatId::CF_UNICODETEXT;
const DIB: ClipboardFormatId = ClipboardFormatId::CF_DIB;
const DIBV5: ClipboardFormatId = ClipboardFormatId(17);

/// The clipboard of one session.
#[derive(Clone, Debug)]
pub struct Clipboard(Arc<Session>);

#[derive(Debug)]
struct Session {
    viewer: Viewer,
    requests: mpsc::Sender<ClipboardFormatId>,
    /// Goes away with the session.
    _open: oneshot::Sender<()>,
    state: Mutex<State>,
}

#[derive(Debug, Default)]
struct State {
    rdp: Option<mpsc::UnboundedSender<ServerEvent>>,
    /// The viewer has said what it has. Before that it takes no news.
    ready: bool,
    formats: Vec<ClipboardFormatId>,
    /// Who waits for the viewer. It answers in the order of the questions.
    waiting: VecDeque<oneshot::Sender<Option<Vec<u8>>>>,
}

impl Clipboard {
    pub fn new(agent: &Agent) -> Self {
        let (viewer, wanted) = agent.view();
        let (requests, asked) = mpsc::channel(16);
        let (open, mut closed) = oneshot::channel();
        let session = Arc::new(Session {
            viewer,
            requests,
            _open: open,
            state: Mutex::default(),
        });
        let mut offered = agent.offered();
        // These end with the session, because they do not keep it.
        let weak = Arc::downgrade(&session);
        tokio::spawn(async move {
            loop {
                tokio::select! {
                    _ = &mut closed => return,
                    Ok(()) = offered.changed() => {}
                }
                let Some(s) = weak.upgrade() else { return };
                let kinds = offered.borrow_and_update().clone();
                s.tell(&kinds);
            }
        });
        let weak = Arc::downgrade(&session);
        tokio::spawn(for_the_guest(weak, wanted));
        let weak = Arc::downgrade(&session);
        tokio::spawn(for_the_viewer(weak, asked));
        Self(session)
    }
}

/// Gives the guest what it wants, one after the other.
async fn for_the_guest(session: std::sync::Weak<Session>, mut wanted: mpsc::Receiver<Wanted>) {
    while let Some(w) = wanted.recv().await {
        let Some(s) = session.upgrade() else { return };
        let Some((format, data)) = s.ask(w.kind) else {
            continue;
        };
        let crlf = s.viewer.agent().crlf();
        drop(s);
        let data = tokio::time::timeout(Duration::from_secs(10), data).await;
        if let Ok(Ok(Some(data))) = data {
            let _ = w
                .answer
                .send(apart(move || to_guest(format, &data, crlf)).await);
        }
    }
}

/// Gives the viewer what it asks for, one after the other. It waits for an
/// answer to each question, also when there is none.
async fn for_the_viewer(
    session: std::sync::Weak<Session>,
    mut asked: mpsc::Receiver<ClipboardFormatId>,
) {
    while let Some(format) = asked.recv().await {
        let Some(agent) = session.upgrade().map(|s| s.viewer.agent().clone()) else {
            return;
        };
        let kind = if format == TEXT {
            Kind::Text
        } else {
            Kind::Png
        };
        let answer = match agent.fetch(kind).await {
            Some(data) => apart(move || to_viewer(kind, &data)).await,
            None => None,
        };
        let Some(s) = session.upgrade() else { return };
        s.say(ClipboardMessage::SendFormatData(
            answer.unwrap_or_else(OwnedFormatDataResponse::new_error),
        ));
    }
}

/// A large picture takes a while, and the screen must not wait for it.
async fn apart<T: Send + 'static>(f: impl FnOnce() -> Option<T> + Send + 'static) -> Option<T> {
    tokio::task::spawn_blocking(f).await.ok().flatten()
}

fn to_guest(format: ClipboardFormatId, data: &[u8], crlf: bool) -> Option<Vec<u8>> {
    let made = match format {
        TEXT => {
            let mut from = ReadCursor::new(data);
            let text = read_string_from_cursor(&mut from, CharacterSet::Unicode, true).ok()?;
            let text = text.replace("\r\n", "\n");
            if crlf {
                text.replace('\n', "\r\n").into_bytes()
            } else {
                text.into_bytes()
            }
        }
        DIB => dib_to_png(data).map_err(|e| warn!("{e}")).ok()?,
        _ => dibv5_to_png(data).map_err(|e| warn!("{e}")).ok()?,
    };
    (made.len() <= MAX_CLIPBOARD).then_some(made)
}

fn to_viewer(kind: Kind, data: &[u8]) -> Option<OwnedFormatDataResponse> {
    Some(match kind {
        Kind::Text => {
            let text = String::from_utf8_lossy(data);
            let text = text.trim_end_matches('\0').replace("\r\n", "\n");
            OwnedFormatDataResponse::new_unicode_string(&text.replace('\n', "\r\n"))
        }
        Kind::Png => {
            let picture = png_to_cf_dib(data).map_err(|e| warn!("{e}")).ok()?;
            OwnedFormatDataResponse::new_data(picture)
        }
    })
}

impl Session {
    fn state(&self) -> MutexGuard<'_, State> {
        self.state.lock().unwrap()
    }

    fn say(&self, message: ClipboardMessage) {
        if let Some(rdp) = &self.state().rdp {
            // An error means that the session ends.
            let _ = rdp.send(ServerEvent::Clipboard(message));
        }
    }

    /// Tells the viewer what the guest has.
    fn tell(&self, kinds: &[Kind]) {
        if !self.state().ready || kinds.is_empty() {
            return;
        }
        let formats = kinds.iter().map(|k| match k {
            Kind::Text => ClipboardFormat::new(TEXT),
            Kind::Png => ClipboardFormat::new(DIB),
        });
        self.say(ClipboardMessage::SendInitiateCopy(formats.collect()));
    }

    /// Asks the viewer for what it copied.
    fn ask(&self, kind: Kind) -> Option<(ClipboardFormatId, oneshot::Receiver<Option<Vec<u8>>>)> {
        let of_kind: &[_] = match kind {
            Kind::Text => &[TEXT],
            Kind::Png => &[DIB, DIBV5],
        };
        let (tx, rx) = oneshot::channel();
        let format = {
            let mut s = self.state();
            let format = *of_kind.iter().find(|f| s.formats.contains(f))?;
            s.waiting.push_back(tx);
            format
        };
        self.say(ClipboardMessage::SendInitiatePaste(format));
        Some((format, rx))
    }
}

impl ServerEventSender for Clipboard {
    fn set_sender(&mut self, sender: mpsc::UnboundedSender<ServerEvent>) {
        self.0.state().rdp = Some(sender);
    }
}

impl CliprdrServerFactory for Clipboard {}

impl CliprdrBackendFactory for Clipboard {
    fn build_cliprdr_backend(&self) -> Box<dyn CliprdrBackend> {
        Box::new(Backend(self.0.clone()))
    }
}

#[derive(Debug)]
struct Backend(Arc<Session>);

impl_as_any!(Backend);

impl CliprdrBackend for Backend {
    fn max_message_size(&self) -> Option<usize> {
        // A screen of 5120x2880 without compression.
        Some(64 << 20)
    }

    fn temporary_directory(&self) -> &str {
        ".cliprdr"
    }

    /// No files: those have a way of their own, see `agent`.
    fn client_capabilities(&self) -> ClipboardGeneralCapabilityFlags {
        ClipboardGeneralCapabilityFlags::empty()
    }

    fn on_ready(&mut self) {}

    fn on_process_negotiated_capabilities(&mut self, _: ClipboardGeneralCapabilityFlags) {}

    fn on_remote_copy(&mut self, formats: &[ClipboardFormat]) {
        debug!(?formats, "the viewer has");
        let ids: Vec<_> = formats.iter().map(ClipboardFormat::id).collect();
        let mut kinds = Vec::new();
        if ids.contains(&TEXT) {
            kinds.push(Kind::Text);
        }
        if ids.contains(&DIB) || ids.contains(&DIBV5) {
            kinds.push(Kind::Png);
        }
        let first = {
            let mut s = self.0.state();
            s.formats = ids;
            !std::mem::replace(&mut s.ready, true)
        };
        if !kinds.is_empty() || !first {
            return self.0.viewer.offer(&kinds);
        }
        // The viewer comes with nothing. Maybe the guest has something.
        let kinds = self.0.viewer.agent().offered().borrow().clone();
        self.0.tell(&kinds);
    }

    fn on_format_data_request(&mut self, request: FormatDataRequest) {
        let known = [TEXT, DIB].contains(&request.format);
        if !known || self.0.requests.try_send(request.format).is_err() {
            self.0.say(ClipboardMessage::SendFormatData(
                OwnedFormatDataResponse::new_error(),
            ));
        }
    }

    fn on_format_data_response(&mut self, response: FormatDataResponse<'_>) {
        let data = (!response.is_error()).then(|| response.into_data().into());
        if let Some(who) = self.0.state().waiting.pop_front() {
            let _ = who.send(data);
        }
    }

    fn on_file_contents_request(&mut self, _: FileContentsRequest) {}
    fn on_file_contents_response(&mut self, _: FileContentsResponse<'_>) {}
    fn on_lock(&mut self, _: LockDataId) {}
    fn on_unlock(&mut self, _: LockDataId) {}
    fn on_request_format_list(&mut self) {}
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn text_gets_the_line_ends_of_who_reads_it() {
        let Some(answer) = to_viewer(Kind::Text, "ä\nb\0".as_bytes()) else {
            panic!("no text");
        };
        let wire = answer.data().to_vec();
        assert_eq!(
            wire,
            "ä\r\nb\0"
                .encode_utf16()
                .flat_map(u16::to_le_bytes)
                .collect::<Vec<_>>()
        );
        assert_eq!(to_guest(TEXT, &wire, false).unwrap(), "ä\nb".as_bytes());
        assert_eq!(to_guest(TEXT, &wire, true).unwrap(), "ä\r\nb".as_bytes());
    }

    #[test]
    fn a_picture_that_is_none_gives_no_answer() {
        assert!(to_viewer(Kind::Png, b"not a picture").is_none());
        assert!(to_guest(DIB, &[1; 50], false).is_none());
        assert!(to_guest(DIBV5, &[1; 50], false).is_none());
    }
}

//! One console connection: a thread that owns a WebSocket and moves bytes in
//! both directions.

use std::sync::mpsc::{Receiver, Sender, TryRecvError, channel};
use std::time::Duration;
use tungstenite::client::IntoClientRequest;
use tungstenite::stream::MaybeTlsStream;
use tungstenite::{Error, Message};

/// Dropping this closes the connection.
#[derive(Clone)]
pub struct Outgoing(Sender<Vec<u8>>);

impl Outgoing {
    pub fn send(&self, bytes: Vec<u8>) {
        // The thread is gone after a disconnect. The receiver reports that.
        let _ = self.0.send(bytes);
    }

    /// A connection that goes nowhere. The receiver sees what would be sent.
    #[cfg(test)]
    pub fn test() -> (Self, Receiver<Vec<u8>>) {
        let (tx, rx) = channel();
        (Self(tx), rx)
    }
}

pub enum Event {
    Open,
    Data(Vec<u8>),
    Closed(String),
}

/// How long the thread waits for the server before it looks at the outgoing
/// queue again. This is the longest a key press waits before it is sent.
const TURN: Duration = Duration::from_millis(8);

/// Opens a connection. `on` runs on the connection's thread, and the bytes it
/// returns go back to the server.
pub fn connect(
    url: String,
    token: Option<String>,
    on: impl FnMut(Event) -> Vec<u8> + Send + 'static,
) -> Outgoing {
    let (tx, rx) = channel();
    std::thread::spawn(move || {
        let mut on = on;
        let reason = run(&url, token.as_deref(), &rx, &mut on);
        on(Event::Closed(reason));
    });
    Outgoing(tx)
}

fn describe(e: Error) -> String {
    match e {
        Error::ConnectionClosed | Error::AlreadyClosed => "The server closed the connection.".into(),
        Error::Http(r) if r.status() == 401 || r.status() == 403 => {
            "You do not have permission to open this console.".into()
        }
        Error::Http(r) => format!("The server refused the console ({}).", r.status().as_u16()),
        Error::Io(e) => format!("The connection was lost: {e}"),
        e => format!("The connection failed: {e}"),
    }
}

fn run(
    url: &str,
    token: Option<&str>,
    rx: &Receiver<Vec<u8>>,
    on: &mut impl FnMut(Event) -> Vec<u8>,
) -> String {
    let mut request = match url.into_client_request() {
        Ok(r) => r,
        Err(e) => return describe(e),
    };
    if let Some(t) = token {
        match format!("Bearer {t}").parse() {
            Ok(v) => request.headers_mut().insert("Authorization", v),
            Err(_) => return "The token has characters that cannot be sent.".into(),
        };
    }
    let mut ws = match tungstenite::connect(request) {
        Ok((ws, _)) => ws,
        Err(e) => return describe(e),
    };
    let tcp = match ws.get_mut() {
        MaybeTlsStream::Plain(s) => s,
        MaybeTlsStream::Rustls(s) => s.get_mut(),
        _ => return "This kind of connection is not supported.".into(),
    };
    let _ = tcp.set_nodelay(true);
    if let Err(e) = tcp.set_read_timeout(Some(TURN)) {
        return format!("The connection was lost: {e}");
    }
    on(Event::Open);
    loop {
        loop {
            match rx.try_recv() {
                Ok(bytes) => {
                    if let Err(e) = ws.send(Message::Binary(bytes.into())) {
                        return describe(e);
                    }
                }
                Err(TryRecvError::Empty) => break,
                Err(TryRecvError::Disconnected) => {
                    let _ = ws.close(None);
                    let _ = ws.flush();
                    return "Closed.".into();
                }
            }
        }
        let data = match ws.read() {
            Ok(Message::Binary(b)) => b.to_vec(),
            Ok(Message::Text(t)) => t.as_bytes().to_vec(),
            Ok(_) => continue,
            // Unix reports an expired read as WouldBlock, Windows as TimedOut.
            Err(Error::Io(e))
                if matches!(
                    e.kind(),
                    std::io::ErrorKind::WouldBlock | std::io::ErrorKind::TimedOut
                ) =>
            {
                continue;
            }
            Err(e) => return describe(e),
        };
        let reply = on(Event::Data(data));
        if !reply.is_empty()
            && let Err(e) = ws.send(Message::Binary(reply.into()))
        {
            return describe(e);
        }
    }
}

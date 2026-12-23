//! One console connection: a thread that owns a WebSocket and moves bytes in
//! both directions.

use std::net::TcpStream;
use std::sync::mpsc::{Receiver, Sender, TryRecvError, channel};
use std::time::Duration;
use tungstenite::client::IntoClientRequest;
use tungstenite::stream::MaybeTlsStream;
use tungstenite::{Error, Message, WebSocket};

/// Dropping this closes the connection.
#[derive(Clone)]
pub struct Outgoing(Sender<Vec<u8>>);

impl Outgoing {
    pub fn new() -> (Self, Receiver<Vec<u8>>) {
        let (tx, rx) = channel();
        (Self(tx), rx)
    }

    pub fn send(&self, bytes: Vec<u8>) {
        // The thread is gone after a disconnect. The receiver reports that.
        let _ = self.0.send(bytes);
    }

    /// A connection that goes nowhere. The receiver sees what would be sent.
    #[cfg(test)]
    pub fn test() -> (Self, Receiver<Vec<u8>>) {
        Self::new()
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
    let (out, rx) = Outgoing::new();
    std::thread::spawn(move || {
        let mut on = on;
        let reason = run(&url, token.as_deref(), &rx, &mut on);
        on(Event::Closed(reason));
    });
    out
}

pub type Socket = WebSocket<MaybeTlsStream<TcpStream>>;

/// Opens a WebSocket whose reads wait for [`TURN`] at most.
pub fn open(url: &str, token: Option<&str>) -> Result<Socket, String> {
    let mut request = url.into_client_request().map_err(describe)?;
    if let Some(t) = token {
        let value = format!("Bearer {t}")
            .parse()
            .map_err(|_| "The token has characters that cannot be sent.")?;
        request.headers_mut().insert("Authorization", value);
    }
    let (mut ws, _) = tungstenite::connect(request).map_err(describe)?;
    let tcp = match ws.get_mut() {
        MaybeTlsStream::Plain(s) => s,
        MaybeTlsStream::Rustls(s) => s.get_mut(),
        _ => return Err("This kind of connection is not supported.".into()),
    };
    let _ = tcp.set_nodelay(true);
    tcp.set_read_timeout(Some(TURN))
        .map_err(|e| format!("The connection was lost: {e}"))?;
    Ok(ws)
}

/// Nothing came within [`TURN`]. Unix says WouldBlock, Windows says TimedOut.
pub fn is_quiet(e: &std::io::Error) -> bool {
    use std::io::ErrorKind::{TimedOut, WouldBlock};
    matches!(e.kind(), WouldBlock | TimedOut)
}

pub fn describe(e: Error) -> String {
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
    let mut ws = match open(url, token) {
        Ok(ws) => ws,
        Err(e) => return e,
    };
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
            Err(Error::Io(e)) if is_quiet(&e) => continue,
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

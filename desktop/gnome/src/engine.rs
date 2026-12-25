//! The private Corral server that runs the machines on this computer.
//!
//! It is the ordinary `corral web`, on a free loopback port and with a token
//! that only this process knows. So machines here and machines on a server go
//! through the same API.

use crate::api::Client;
use std::io::{BufRead, BufReader, Read};
use std::process::{Child, Command, Stdio};

pub struct Engine {
    child: Child,
}

impl Engine {
    /// Starts the server and waits until it listens.
    pub fn start() -> Result<(Self, Client), String> {
        Self::start_with(&[])
    }

    /// The same, with more in the server's environment.
    pub fn start_with(env: &[(&str, &str)]) -> Result<(Self, Client), String> {
        let token = token().map_err(|e| format!("Cannot make a token: {e}"))?;
        let program = program();
        let mut child = Command::new(&program)
            .args(["--json", "web", "--addr", "127.0.0.1:0"])
            .env("CORRAL_DESKTOP", "1")
            .env("CORRAL_AUTH_REQUIRED", "1")
            .env("CORRAL_PEER_TOKEN", &token)
            .envs(env.iter().copied())
            // The server ends when this end closes, also after a crash here.
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .map_err(|e| format!("Cannot start {}: {e}", program.display()))?;
        let mut line = String::new();
        if let Some(out) = child.stdout.take() {
            // The address is one short line.
            let read = BufReader::new(out.take(4096)).read_line(&mut line);
            read.map_err(|e| e.to_string())?;
        }
        let url = serde_json::from_str::<serde_json::Value>(&line)
            .ok()
            .and_then(|v| v["url"].as_str().map(str::to_string));
        let engine = Self { child };
        match url {
            Some(url) => Ok((engine, Client::new(url, Some(token)))),
            None => Err("Corral ended before it was ready. Start the app from a terminal to see why.".into()),
        }
    }
}

impl Drop for Engine {
    fn drop(&mut self) {
        drop(self.child.stdin.take());
        // It gives the USB devices back to this computer first.
        for _ in 0..40 {
            if !matches!(self.child.try_wait(), Ok(None)) {
                break;
            }
            std::thread::sleep(std::time::Duration::from_millis(50));
        }
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

/// `CORRAL_BIN`, or `corral` beside this program, or the one on the PATH.
fn program() -> std::path::PathBuf {
    if let Some(p) = std::env::var_os("CORRAL_BIN") {
        return p.into();
    }
    std::env::current_exe()
        .ok()
        .map(|p| p.with_file_name("corral"))
        .filter(|p| p.is_file())
        .unwrap_or_else(|| "corral".into())
}

fn token() -> std::io::Result<String> {
    let mut bytes = [0u8; 32];
    std::fs::File::open("/dev/urandom")?.read_exact(&mut bytes)?;
    Ok(bytes.iter().map(|b| format!("{b:02x}")).collect())
}

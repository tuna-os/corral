//! What the client remembers between runs. The token goes to the system's
//! credential store and never to this file.

use serde::{Deserialize, Serialize};
use std::path::PathBuf;

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Config {
    pub server: String,
    /// `system`, `light` or `dark`.
    pub appearance: String,
    /// Ctrl+Alt on its own gives the keyboard back.
    pub release_chord: bool,
    /// Shortcuts of one character, such as `s` and `/` (WCAG 2.1.4).
    pub single_keys: bool,
}

impl Default for Config {
    fn default() -> Self {
        Self {
            server: "http://127.0.0.1:8006".into(),
            appearance: "system".into(),
            release_chord: true,
            single_keys: true,
        }
    }
}

fn path() -> Option<PathBuf> {
    let var = |k: &str| std::env::var_os(k).filter(|v| !v.is_empty()).map(PathBuf::from);
    let dir = if cfg!(target_os = "macos") {
        var("HOME")?.join("Library/Application Support")
    } else if cfg!(windows) {
        var("APPDATA")?
    } else {
        var("XDG_CONFIG_HOME").or_else(|| Some(var("HOME")?.join(".config")))?
    };
    Some(dir.join("corral-desktop").join("config.json"))
}

pub fn load() -> Config {
    path()
        .and_then(|p| std::fs::read(p).ok())
        .and_then(|b| serde_json::from_slice(&b).ok())
        .unwrap_or_default()
}

pub fn save(c: &Config) -> Result<(), String> {
    let path = path().ok_or("There is no folder for settings.")?;
    let write = || -> std::io::Result<()> {
        if let Some(dir) = path.parent() {
            std::fs::create_dir_all(dir)?;
        }
        std::fs::write(&path, serde_json::to_vec_pretty(c)?)
    };
    write().map_err(|e| format!("Cannot save settings: {e}"))
}

/// One token for each server, so a token never goes to another one.
fn service(server: &str) -> String {
    format!("corral-desktop {server}")
}

pub fn token(server: &str) -> Option<String> {
    let found = rune::credentials::Credentials::system()
        .read(&service(server))
        .ok()??;
    String::from_utf8(found.secret().to_vec()).ok()
}

pub fn set_token(server: &str, token: Option<&str>) -> Result<(), String> {
    let store = rune::credentials::Credentials::system();
    match token {
        Some(t) => store
            .write(&service(server), "token", t.as_bytes())
            .map_err(|e| e.to_string()),
        None => store
            .delete(&service(server))
            .map(|_| ())
            .map_err(|e| e.to_string()),
    }
}

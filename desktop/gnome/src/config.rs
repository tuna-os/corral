//! What the app remembers: the servers, and choices for Remote Desktop. A
//! token goes to the system's keyring and never into the file.

use rune::credentials::Credentials;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::path::PathBuf;

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
#[serde(default)]
pub struct Config {
    pub servers: Vec<Address>,
    /// By machine: the last account, and the certificate that a person accepted.
    pub remote: BTreeMap<String, Remote>,
    /// The machine that was on screen last comes first.
    pub recent_first: bool,
    /// By machine: when it was last on screen, in seconds since 1970.
    pub used: BTreeMap<String, u64>,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
#[serde(default)]
pub struct Address {
    pub name: String,
    pub url: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
#[serde(default)]
pub struct Remote {
    pub user: String,
    pub certificate: String,
}

fn file() -> Option<PathBuf> {
    let base = std::env::var_os("XDG_CONFIG_HOME")
        .filter(|v| !v.is_empty())
        .map(PathBuf::from)
        .or_else(|| Some(std::env::home_dir()?.join(".config")))?;
    Some(base.join("corral-gnome").join("settings.json"))
}

pub fn load() -> Config {
    file()
        .and_then(|f| std::fs::read(f).ok())
        .and_then(|b| serde_json::from_slice(&b).ok())
        .unwrap_or_default()
}

pub fn save(c: &Config) -> Result<(), String> {
    let Some(path) = file() else {
        return Err("This system has no folder for settings.".into());
    };
    let write = || -> std::io::Result<()> {
        if let Some(dir) = path.parent() {
            std::fs::create_dir_all(dir)?;
        }
        // A crash in the middle of a write must not lose the old settings.
        let part = path.with_extension("part");
        std::fs::write(&part, serde_json::to_vec_pretty(c)?)?;
        std::fs::rename(&part, &path)
    };
    write().map_err(|e| format!("Cannot save the settings: {e}"))
}

/// One entry for each server, so a token never goes to another one.
fn service(url: &str) -> String {
    format!("corral-gnome {url}")
}

pub fn token(url: &str) -> Option<String> {
    let found = Credentials::system().read(&service(url)).ok()??;
    String::from_utf8(found.secret().to_vec()).ok()
}

pub fn set_token(url: &str, token: Option<&str>) -> Result<(), String> {
    let store = Credentials::system();
    match token {
        Some(t) => store
            .write(&service(url), "token", t.as_bytes())
            .map_err(|e| format!("Cannot save the token: {e}")),
        None => store
            .delete(&service(url))
            .map(|_| ())
            .map_err(|e| format!("Cannot remove the token: {e}")),
    }
}

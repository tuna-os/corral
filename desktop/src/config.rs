//! What the client remembers between runs. The token goes to the system's
//! credential store and never to this file.

use crate::boards::Boards;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::path::PathBuf;

/// A filter and an order of the guest table that has a name.
#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct SavedView {
    pub name: String,
    pub filter: String,
    pub sort: String,
    pub descending: bool,
    pub hidden: Vec<String>,
}

#[derive(Clone, Debug, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Config {
    pub server: String,
    /// Connect to `server` when the client starts.
    pub auto_connect: bool,
    /// The last sign-in worked, and nobody pressed Disconnect after it.
    pub signed_in: bool,
    /// `system`, `light` or `dark`.
    pub appearance: String,
    /// `#rrggbb`, or empty for the server's colour.
    pub accent: String,
    /// Percent.
    pub text_size: u32,
    /// How close the rows of a table are: `compact`, `cosy` or `roomy`.
    pub density: String,
    /// `system`, `on` or `off`.
    pub motion: String,
    /// The keys that give the keyboard back: `ctrl-alt`, `right-ctrl`,
    /// `ctrl-alt-shift`, or `off`.
    pub release: String,
    /// How older versions stored `release`. Read once and not written again.
    #[serde(skip_serializing)]
    release_chord: Option<bool>,
    /// Shortcuts of one character, such as `s` and `/` (WCAG 2.1.4).
    pub single_keys: bool,
    /// How a display opens: `fit`, `actual` or `resize`.
    pub display: String,
    /// `auto`, `direct` or `trackpad`.
    pub touch: String,
    /// `auto`, `always` or `never`.
    pub key_bar: String,
    /// How the sidebar groups guests: `node`, `namespace`, `pool` or `storage`.
    pub tree: String,
    pub sidebar_hidden: bool,
    pub sidebar_width: f32,
    /// `tasks`, `events`, or empty for closed.
    pub dock: String,
    pub dialog_size: Option<[f32; 2]>,
    /// The dashboards of each scope: `dc` and `node`.
    pub boards: BTreeMap<String, Boards>,
    pub hidden_columns: Vec<String>,
    pub views: Vec<SavedView>,
    /// The order and the sizes of the tiles in Multiview, by guest.
    pub wall_order: Vec<String>,
    pub wall_sizes: BTreeMap<String, String>,
    /// Remote Desktop, by server and guest.
    pub remote: BTreeMap<String, Remote>,
}

/// What the client remembers about Remote Desktop to one guest. Never the password.
#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Remote {
    pub user: String,
    /// The fingerprint of the certificate that a person accepted.
    pub certificate: String,
    /// Do not play the guest's sound.
    pub silent: bool,
    /// The guest's keyboard, a name from [`crate::layouts`].
    pub keyboard: String,
}

impl Default for Config {
    fn default() -> Self {
        Self {
            server: "http://127.0.0.1:8006".into(),
            auto_connect: true,
            signed_in: false,
            appearance: "system".into(),
            accent: String::new(),
            text_size: 100,
            density: "cosy".into(),
            motion: "system".into(),
            release: "ctrl-alt".into(),
            release_chord: None,
            single_keys: true,
            display: "fit".into(),
            touch: "auto".into(),
            key_bar: "auto".into(),
            tree: "node".into(),
            sidebar_hidden: false,
            sidebar_width: 248.0,
            dock: String::new(),
            dialog_size: None,
            boards: BTreeMap::new(),
            hidden_columns: Vec::new(),
            views: Vec::new(),
            wall_order: Vec::new(),
            wall_sizes: BTreeMap::new(),
            remote: BTreeMap::new(),
        }
    }
}

impl Config {
    /// Reads settings, and puts back a value that this version does not know.
    /// The file can come from another version or from another person.
    pub fn parse(bytes: &[u8]) -> Result<Self, String> {
        let mut c: Self = serde_json::from_slice(bytes).map_err(|e| e.to_string())?;
        let new = Self::default();
        if c.release_chord.take() == Some(false) {
            c.release = "off".into();
        }
        let keep = |v: &mut String, known: &[&str], or: &str| {
            if !known.contains(&v.as_str()) {
                *v = or.into();
            }
        };
        keep(&mut c.appearance, &["system", "light", "dark"], &new.appearance);
        keep(&mut c.density, &["compact", "cosy", "roomy"], &new.density);
        keep(&mut c.motion, &["system", "on", "off"], &new.motion);
        keep(
            &mut c.release,
            &["ctrl-alt", "right-ctrl", "ctrl-alt-shift", "off"],
            &new.release,
        );
        keep(&mut c.display, &["fit", "actual", "resize"], &new.display);
        keep(&mut c.touch, &["auto", "direct", "trackpad"], &new.touch);
        keep(&mut c.key_bar, &["auto", "always", "never"], &new.key_bar);
        keep(&mut c.tree, &["node", "namespace", "pool", "storage"], &new.tree);
        keep(&mut c.dock, &["", "tasks", "events"], "");
        if !c.accent.is_empty() && colour(&c.accent).is_none() {
            c.accent.clear();
        }
        c.text_size = c.text_size.clamp(80, 160);
        c.sidebar_width = if c.sidebar_width.is_finite() {
            c.sidebar_width.clamp(200.0, 420.0)
        } else {
            new.sidebar_width
        };
        c.dialog_size = c.dialog_size.filter(|s| s.iter().all(|v| v.is_finite()));
        c.boards.values_mut().for_each(Boards::repair);
        c.views.truncate(50);
        Ok(c)
    }

    /// The settings as a file for another computer. The server's address and
    /// the sign-in stay here.
    pub fn export(&self) -> String {
        let mut v = serde_json::to_value(self).unwrap_or_default();
        if let Some(o) = v.as_object_mut() {
            o.remove("server");
            o.remove("signed_in");
            // To accept a certificate is a decision of this person on this computer.
            o.remove("remote");
            o.insert("corralDesktop".into(), 1.into());
        }
        serde_json::to_string_pretty(&v).unwrap_or_default()
    }

    /// Reads a file that [`Self::export`] wrote. The connection does not change.
    pub fn import(&self, bytes: &[u8]) -> Result<Self, String> {
        let v: serde_json::Value =
            serde_json::from_slice(bytes).map_err(|_| "This is not a settings file.".to_string())?;
        if v["corralDesktop"] != 1 {
            return Err("This is not a settings file from this client.".into());
        }
        let c = Self::parse(bytes)?;
        Ok(Self {
            server: self.server.clone(),
            signed_in: self.signed_in,
            remote: self.remote.clone(),
            ..c
        })
    }

    pub fn row_height(&self) -> f32 {
        match self.density.as_str() {
            "compact" => 28.0,
            "roomy" => 48.0,
            _ => 38.0,
        }
    }
}

/// `#rrggbb` as a number.
pub fn colour(s: &str) -> Option<u32> {
    let hex = s.trim().strip_prefix('#')?;
    (hex.len() == 6 && hex.bytes().all(|b| b.is_ascii_hexdigit()))
        .then(|| u32::from_str_radix(hex, 16).ok())
        .flatten()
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
        .and_then(|b| Config::parse(&b).ok())
        .unwrap_or_default()
}

pub fn save(c: &Config) -> Result<(), String> {
    let path = path().ok_or("There is no folder for settings.")?;
    let write = || -> std::io::Result<()> {
        if let Some(dir) = path.parent() {
            std::fs::create_dir_all(dir)?;
        }
        // A crash in the middle of a write must not lose the old settings.
        let part = path.with_extension("part");
        std::fs::write(&part, serde_json::to_vec_pretty(c)?)?;
        std::fs::rename(&part, &path)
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

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn settings_from_the_first_version_still_load() {
        let old = br#"{"server":"http://a","appearance":"dark","release_chord":false,"single_keys":false}"#;
        let c = Config::parse(old).unwrap();
        assert_eq!((c.server.as_str(), c.release.as_str()), ("http://a", "off"));
        assert!(!c.single_keys && c.auto_connect && !c.signed_in);
        let again = Config::parse(&serde_json::to_vec(&c).unwrap()).unwrap();
        assert_eq!(again, c, "what is written reads back the same");
        let c = Config::parse(br#"{"release_chord":true}"#).unwrap();
        assert_eq!(c.release, "ctrl-alt");
    }

    #[test]
    fn values_that_nobody_knows_go_back_to_the_default() {
        let c = Config::parse(br##"{"tree":"x","accent":"#zzz","text_size":9000,"release":"q"}"##).unwrap();
        assert_eq!(
            (c.tree.as_str(), c.accent.as_str(), c.text_size),
            ("node", "", 160)
        );
        assert_eq!(c.release, "ctrl-alt");
    }

    #[test]
    fn an_exported_file_holds_no_connection_and_keeps_the_one_here() {
        let mine = Config {
            server: "https://mine".into(),
            signed_in: true,
            density: "roomy".into(),
            remote: [("https://mine|web".to_string(), Remote::default())].into(),
            ..Config::default()
        };
        let file = mine.export();
        assert!(!file.contains("mine") && !file.contains("signed_in"));
        // A file from somewhere else must not make this client accept a certificate.
        let planted = file.replacen('{', r#"{"remote":{"https://other|web":{"certificate":"AA"}},"#, 1);
        let other = Config {
            server: "https://other".into(),
            ..Config::default()
        };
        assert!(other.import(planted.as_bytes()).unwrap().remote.is_empty());
        let got = other.import(file.as_bytes()).unwrap();
        assert_eq!(
            (got.server.as_str(), got.density.as_str()),
            ("https://other", "roomy")
        );
        assert!(other.import(b"{}").is_err());
        assert!(other.import(b"no").is_err());
    }

    #[test]
    fn colours_are_six_digits() {
        assert_eq!(colour("#f0883e"), Some(0xf0883e));
        for bad in ["f0883e", "#fff", "#+12345", ""] {
            assert_eq!(colour(bad), None, "{bad}");
        }
    }
}

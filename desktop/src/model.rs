//! The parts of Corral's HTTP API that this client reads. Every field has a
//! default, so a server that is older or newer than the client still loads.

use serde::{Deserialize, Deserializer, Serialize};
use std::collections::BTreeMap;

/// Reads `null` as the default. Go writes a nil slice as `null`.
fn nullable<'de, D: Deserializer<'de>, T: Default + Deserialize<'de>>(d: D) -> Result<T, D::Error> {
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Capabilities {
    pub start: bool,
    pub stop: bool,
    pub delete: bool,
    pub ssh: bool,
    pub tty: bool,
    pub vnc: bool,
    pub rdp: bool,
    pub metrics: bool,
    pub snapshots: bool,
    pub migrate: bool,
    pub volumes: bool,
    pub gpu: bool,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct Vm {
    pub id: String,
    pub name: String,
    pub backend: String,
    pub status: String,
    pub ready: bool,
    pub running: bool,
    pub context: String,
    pub peer: String,
    /// A local VM with no VNC: only QEMU's own display shows its screen.
    #[serde(rename = "directDisplay")]
    pub direct_display: bool,
    pub capabilities: Capabilities,
    #[serde(deserialize_with = "nullable")]
    pub endpoints: BTreeMap<String, String>,
    pub cpu: u32,
    pub mem: String,
    pub disk: String,
    pub node: String,
    pub ip: String,
    pub namespace: String,
    pub live_migratable: bool,
    pub agent_connected: bool,
    /// Corral serves the screen over RDP, and VNC does not work.
    pub integrated_display: bool,
    /// That screen also takes files for the guest.
    pub display_files: bool,
    /// Who opens the console can share a folder with the guest.
    pub display_folder: bool,
    /// That screen has a second monitor too.
    pub display_monitor: bool,
    pub is_template: bool,
    pub bootc: bool,
    #[serde(deserialize_with = "nullable")]
    pub tags: Vec<String>,
    pub ephemeral: bool,
    pub expires_at: String,
}

impl Vm {
    /// The key the web dashboard uses: peer, context, namespace and name.
    pub fn key(&self) -> String {
        format!("{}/{}/{}/{}", self.peer, self.context, self.namespace, self.name)
    }

    pub fn is_kubevirt(&self) -> bool {
        self.backend == "kubevirt"
    }

    pub fn is_paused(&self) -> bool {
        self.status.contains("Paused")
    }

    /// The status without the glyph that some backends put in front of it.
    pub fn status_text(&self) -> &str {
        self.status.trim_start_matches(|c: char| !c.is_alphanumeric())
    }

    pub fn state(&self) -> Power {
        if self.is_paused() {
            Power::Paused
        } else if self.ready {
            Power::On
        } else if self.running || self.status.contains("Starting") || self.status.contains("Creating") {
            Power::Changing
        } else {
            Power::Off
        }
    }

    /// The node, or nothing. KubeVirt writes a guest without one as a dash.
    pub fn place(&self) -> &str {
        if self.node == "—" { "" } else { &self.node }
    }

    /// The group that a dashboard counts the guest in. Each guest is in one.
    pub fn group(&self) -> Group {
        let s = self.status.to_lowercase();
        let has = |words: &[&str]| words.iter().any(|w| s.contains(w));
        if has(&["error", "fail", "crash", "unschedulable"]) {
            Group::Failed
        } else {
            match self.state() {
                Power::Paused => Group::Paused,
                Power::On => Group::Running,
                Power::Changing => Group::Starting,
                Power::Off => Group::Stopped,
            }
        }
    }

    /// True if any of the filter's words fails to match, the guest is hidden.
    pub fn matches(&self, filter: &str) -> bool {
        filter.split_whitespace().all(|word| {
            let word = word.to_lowercase();
            if let Some((field, want)) = word.split_once('=') {
                return match field {
                    "node" => self.node.to_lowercase() == want,
                    "namespace" | "ns" => self.namespace.to_lowercase() == want,
                    "status" => self.status_text().to_lowercase().starts_with(want),
                    "backend" => self.backend.to_lowercase() == want,
                    "tag" => self.tags.iter().any(|t| t.to_lowercase() == want),
                    _ => false,
                };
            }
            self.name.to_lowercase().contains(&word)
                || self.ip.contains(&word)
                || self.tags.iter().any(|t| t.to_lowercase().contains(&word))
        })
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Power {
    On,
    Off,
    Paused,
    Changing,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Group {
    Running,
    Starting,
    Paused,
    Stopped,
    Failed,
}

impl Group {
    pub const ALL: [(&str, &str, Group); 5] = [
        ("running", "Running", Group::Running),
        ("starting", "Starting", Group::Starting),
        ("paused", "Paused", Group::Paused),
        ("stopped", "Stopped", Group::Stopped),
        ("failed", "Failed", Group::Failed),
    ];
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Ct {
    pub name: String,
    pub namespace: String,
    pub node: String,
    pub phase: String,
    pub ready: bool,
    pub image: String,
    pub cpu: u32,
    pub mem: String,
    pub privileged: bool,
    pub backend: String,
}

impl Ct {
    pub fn key(&self) -> String {
        format!("{}/{}", self.namespace, self.name)
    }

    pub fn running(&self) -> bool {
        self.ready || self.phase == "Running"
    }

    /// The console code works with guests. A container has a terminal only.
    pub fn as_guest(&self) -> Vm {
        Vm {
            name: self.name.clone(),
            namespace: self.namespace.clone(),
            backend: "container".into(),
            running: self.running(),
            capabilities: Capabilities {
                tty: true,
                ..Capabilities::default()
            },
            ..Vm::default()
        }
    }
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Node {
    pub name: String,
    pub ready: bool,
    pub roles: String,
    pub kubelet: String,
    pub arch: String,
}

/// How the server names and colours itself. An administrator changes it.
#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Theme {
    pub accent: String,
    pub accent_2: String,
    pub brand_title: String,
    pub brand_emoji: String,
    pub brand_subtitle: String,
    pub custom_css: String,
}

/// Sizes and presets that a cluster offers for a new guest.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Presets {
    #[serde(deserialize_with = "nullable")]
    pub instancetypes: Vec<String>,
    #[serde(deserialize_with = "nullable")]
    pub preferences: Vec<String>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Whoami {
    pub login: String,
    pub name: String,
    pub admin: bool,
    pub enforced: bool,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct Caps {
    pub bootc: bool,
    pub can_expand: bool,
    pub can_snapshot: bool,
    pub default_namespace: String,
    pub local: bool,
    pub storage_class: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Context {
    pub name: String,
    pub backend: String,
    pub context: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Contexts {
    #[serde(deserialize_with = "nullable")]
    pub contexts: Vec<Context>,
    pub default: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct Image {
    pub name: String,
    pub description: String,
    pub container_disk: String,
    pub url: String,
    pub iso: String,
    pub image: String,
    pub source: String,
    pub variant: String,
    pub default_user: String,
    pub custom: bool,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct DataVolume {
    pub name: String,
    pub namespace: String,
    pub phase: String,
    pub progress: String,
    pub size: String,
    pub source: String,
}

impl DataVolume {
    /// `namespace/name`. Volumes in two namespaces can share a name.
    pub fn path(&self) -> String {
        if self.namespace.is_empty() {
            return self.name.clone();
        }
        format!("{}/{}", self.namespace, self.name)
    }
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct TaskEntry {
    pub id: i64,
    pub action: String,
    pub target: String,
    pub status: String,
    pub error: String,
    pub user: String,
    pub started: String,
    pub duration: String,
}

/// A long task that the server runs and the client polls.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Task {
    pub status: String,
    pub log: String,
    pub error: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Sample {
    pub t: i64,
    /// Millicores.
    pub cpu: f64,
    /// Bytes.
    pub mem: f64,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct TopVm {
    pub namespace: String,
    pub name: String,
    pub node: String,
    pub cpu: f64,
    pub mem: f64,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Snapshot {
    pub name: String,
    pub ready: bool,
    pub consistency: String,
    pub created: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct SnapSchedule {
    pub schedule: String,
    pub last_run: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct PowerSchedule {
    pub start: String,
    pub stop: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Check {
    pub name: String,
    pub ok: bool,
    pub detail: String,
    pub fixable: bool,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Host {
    pub id: String,
    pub name: String,
    pub node: String,
    pub state: String,
    #[serde(deserialize_with = "nullable")]
    pub actions: Vec<String>,
    pub detail: String,
    pub plugin: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Hosts {
    #[serde(deserialize_with = "nullable")]
    pub hosts: Vec<Host>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Folder {
    pub path: String,
    #[serde(deserialize_with = "nullable")]
    pub members: Vec<Vm>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Folders {
    #[serde(deserialize_with = "nullable")]
    pub folders: Vec<Folder>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Destination {
    pub backend: String,
    pub context: String,
    pub can: bool,
    pub reason: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Destinations {
    #[serde(deserialize_with = "nullable")]
    pub destinations: Vec<Destination>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Step {
    pub name: String,
    pub detail: String,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Refusal {
    pub reason: String,
    pub remedy: String,
}

/// What a move between backends would do.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct MovePlan {
    pub ok: bool,
    #[serde(deserialize_with = "nullable")]
    pub steps: Vec<Step>,
    #[serde(deserialize_with = "nullable")]
    pub warnings: Vec<String>,
    #[serde(deserialize_with = "nullable")]
    pub dropped: Vec<String>,
    #[serde(deserialize_with = "nullable")]
    pub refusals: Vec<Refusal>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct UiItem {
    pub id: String,
    pub title: String,
    pub refresh_ms: u64,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct PluginUi {
    pub name: String,
    #[serde(deserialize_with = "nullable")]
    pub widgets: Vec<UiItem>,
    #[serde(deserialize_with = "nullable")]
    pub sections: Vec<UiItem>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct PluginUis {
    #[serde(deserialize_with = "nullable")]
    pub plugins: Vec<PluginUi>,
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct VdiPool {
    pub id: String,
    pub name: String,
    pub namespace: String,
    pub kind: String,
    pub mode: String,
    pub free: u32,
    pub members: u32,
    pub reserved: u32,
    /// The size of the home disk that each person gets, or empty.
    pub home: String,
    /// The desktops sign their person in without a password.
    pub accounts: bool,
    pub scale: Option<VdiScale>,
}

/// The size of a pool that makes and removes desktops by itself.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct VdiScale {
    pub in_use: u32,
    pub free: u32,
    pub making: u32,
    pub max: u32,
    /// A person who asks gets a desktop, also if none is free.
    pub can_grow: bool,
}

impl VdiPool {
    /// A person who asks gets a desktop, now or when the pool has made it.
    pub fn can_claim(&self) -> bool {
        self.free > 0 || self.scale.as_ref().is_some_and(|s| s.can_grow)
    }

    /// The free desktops, and why there can be fewer than expected.
    pub fn free_text(&self) -> String {
        if let Some(s) = &self.scale {
            return format!(
                "{} in use, {} ready, {} being made, at most {}, {}",
                s.in_use, s.free, s.making, s.max, self.mode
            );
        }
        let updating = match self.reserved {
            0 => String::new(),
            n => format!(", {n} updating"),
        };
        format!("{} of {} free{updating}, {}", self.free, self.members, self.mode)
    }

    /// How many are free, and what each person gets besides a desktop.
    pub fn about(&self) -> String {
        let all: Vec<String> = [self.free_text()].into_iter().chain(self.gives()).collect();
        all.join(" · ")
    }

    fn gives(&self) -> Vec<String> {
        let home = (!self.home.is_empty()).then(|| format!("{} for your files", self.home));
        let account = self.accounts.then(|| "signs you in".to_string());
        home.into_iter().chain(account).collect()
    }
}

#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct VdiDesktop {
    pub id: String,
    pub member: String,
    pub pool: String,
    pub namespace: String,
    pub kind: String,
    pub phase: String,
    pub running: bool,
    pub start_error: String,
    /// The version of an update that waits for the owner, or empty.
    pub update_ready: String,
    pub update_accepted: bool,
    /// The seconds until it restarts without a yes, if there is such a limit.
    pub update_in: Option<f64>,
    /// An update runs now, while nobody uses the desktop.
    pub updating: bool,
    /// It was started, and no machine of the cluster has room for it yet.
    pub waiting: bool,
    /// Why the person cannot start or open it any more.
    pub access_error: String,
    /// The files are on a disk that the next desktop has too.
    pub home: bool,
    /// Whether the person can give it back: "yes", "no", or "wipe" for an admin, who
    /// does that in the web page. A server from before this is empty.
    pub release: String,
}

impl VdiDesktop {
    /// The person can give it back here. A desktop that keeps their files cannot go to
    /// the next person.
    pub fn can_release(&self) -> bool {
        matches!(self.release.as_str(), "" | "yes")
    }

    /// What happens when the person gives it back.
    pub fn release_text(&self) -> &'static str {
        match self.home {
            true => {
                "The next person gets this desktop. Your home folder stays, and your next desktop has it."
            }
            false => {
                "The desktop goes back to its pool. The next person can get it with the files that are on it, or the pool makes it new and they are gone."
            }
        }
    }

    /// The server lets the person start or open it now.
    fn usable(&self) -> bool {
        self.access_error.is_empty() && !self.updating
    }

    pub fn can_start(&self) -> bool {
        self.usable() && !self.running && !self.waiting
    }

    pub fn can_connect(&self) -> bool {
        self.usable() && self.running
    }

    pub fn asks_to_update(&self) -> bool {
        self.usable() && !self.update_ready.is_empty() && !self.update_accepted
    }

    /// When the update stops to wait for a yes, if it does.
    pub fn update_limit(&self) -> Option<String> {
        let left = self.update_in.filter(|_| self.asks_to_update())?;
        let (n, unit) = match left / 60.0 {
            ..1.0 => return Some("restarts soon for an update".into()),
            m @ ..120.0 => (m, "minutes"),
            m @ ..2880.0 => (m / 60.0, "hours"),
            m => (m / 1440.0, "days"),
        };
        Some(format!("restarts for an update in {} {unit}", n.floor()))
    }

    /// What the person agrees to with a yes to the update.
    pub fn update_text(&self) -> String {
        let otherwise = self.update_limit();
        format!(
            "The desktop restarts. Save your work first. If you do nothing, it {}.",
            otherwise.as_deref().unwrap_or("updates after you give it back")
        )
    }

    /// Its state, and why the person cannot open it if that is so.
    pub fn about(&self) -> String {
        let phase = if self.waiting {
            "Waiting for a machine"
        } else {
            &self.phase
        };
        let update = match (self.updating, self.update_accepted) {
            (true, _) => ", updating while nobody uses it. Try again in some minutes",
            (_, true) => ", updating",
            _ => "",
        };
        let mut text = format!("{phase} from {}{update}", self.pool);
        if let Some(limit) = self.update_limit() {
            text = format!("{text}, {limit}");
        }
        for why in [&self.access_error, &self.start_error] {
            if !why.is_empty() {
                text = format!("{text}. {why}");
            }
        }
        text
    }
}

/// Bytes as GiB, or MiB below one GiB.
pub fn bytes(n: f64) -> String {
    const GIB: f64 = 1_073_741_824.0;
    if n >= GIB {
        format!("{:.1} GiB", n / GIB)
    } else {
        format!("{:.0} MiB", n / 1_048_576.0)
    }
}

/// Millicores as cores.
pub fn cores(milli: f64) -> String {
    if milli >= 1000.0 {
        format!("{:.1} cores", milli / 1000.0)
    } else {
        format!("{milli:.0}m")
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_pool_that_grows_gives_a_desktop_when_none_is_free() {
        let read = |grow: bool| {
            let j = format!(
                r#"{{"mode":"ephemeral","reserved":1,"scale":{{"inUse":4,"making":1,"max":9,"canGrow":{grow}}}}}"#
            );
            serde_json::from_str::<VdiPool>(&j).unwrap()
        };
        assert!(read(true).can_claim() && !read(false).can_claim());
        assert_eq!(
            read(true).free_text(),
            "4 in use, 0 ready, 1 being made, at most 9, ephemeral"
        );
    }

    #[test]
    fn a_desktop_offers_only_what_the_server_allows() {
        // What it offers: start, connect, update. And what it says.
        for (json, offers, says) in [
            (r#"{}"#, [true, false, false], "Off from office"),
            (r#"{"running":true}"#, [false, true, false], "Off from office"),
            (
                r#"{"waiting":true}"#,
                [false, false, false],
                "Waiting for a machine",
            ),
            (
                r#"{"updating":true}"#,
                [false, false, false],
                "Try again in some minutes",
            ),
            (
                r#"{"updating":true,"running":true,"updateReady":"v2"}"#,
                [false, false, false],
                "updating while nobody uses it",
            ),
            (
                r#"{"running":true,"updateReady":"v2","accessError":"The pool is not for you"}"#,
                [false, false, false],
                "The pool is not for you",
            ),
            (r#"{"startError":"no room"}"#, [true, false, false], "no room"),
        ] {
            let mut d: VdiDesktop = serde_json::from_str(json).unwrap();
            (d.phase, d.pool) = ("Off".into(), "office".into());
            assert_eq!(
                [d.can_start(), d.can_connect(), d.asks_to_update()],
                offers,
                "{json}"
            );
            assert!(d.about().contains(says), "{json}: {}", d.about());
        }
    }

    #[test]
    fn a_desktop_says_when_it_restarts_without_a_yes() {
        for (seconds, says) in [
            (0.0, "Off from office, restarts soon for an update"),
            (90.0 * 60.0, "restarts for an update in 90 minutes"),
            (47.5 * 3600.0, "restarts for an update in 47 hours"),
            (7.0 * 86400.0 - 1.0, "restarts for an update in 6 days"),
        ] {
            let mut d = VdiDesktop {
                phase: "Off".into(),
                pool: "office".into(),
                update_ready: "v2".into(),
                update_in: Some(seconds),
                ..VdiDesktop::default()
            };
            assert!(d.about().ends_with(says), "{}", d.about());
            assert!(d.update_text().contains("If you do nothing, it restarts"));
            d.update_accepted = true;
            assert_eq!(d.update_limit(), None);
        }
        assert!(
            VdiDesktop::default()
                .update_text()
                .ends_with("after you give it back.")
        );
    }

    #[test]
    fn a_desktop_asks_to_update_once() {
        let read = |j: &str| serde_json::from_str::<VdiDesktop>(j).unwrap();
        assert!(!read("{}").asks_to_update());
        assert!(read(r#"{"updateReady":"v2"}"#).asks_to_update());
        assert!(!read(r#"{"updateReady":"v2","updateAccepted":true}"#).asks_to_update());
        let pool: VdiPool =
            serde_json::from_str(r#"{"free":1,"members":3,"reserved":2,"mode":"persistent"}"#).unwrap();
        assert_eq!(pool.free_text(), "1 of 3 free, 2 updating, persistent");
        assert!(pool.gives().is_empty());
        assert!(pool.can_claim() && !VdiPool::default().can_claim());
        let pool: VdiPool = serde_json::from_str(r#"{"home":"20Gi","accounts":true}"#).unwrap();
        assert_eq!(pool.gives(), ["20Gi for your files", "signs you in"]);
        let desktop: VdiDesktop = serde_json::from_str(r#"{"home":true}"#).unwrap();
        assert!(desktop.release_text().contains("Your home folder stays"));
        assert!(
            VdiDesktop::default()
                .release_text()
                .contains("The next person can get it with the files")
        );
    }

    fn vm(json: &str) -> Vm {
        serde_json::from_str(json).unwrap()
    }

    #[test]
    fn a_null_list_is_an_empty_list() {
        assert!(vm(r#"{"name":"a","tags":null,"endpoints":null}"#).tags.is_empty());
        let f: Folders = serde_json::from_str(r#"{"folders":null,"errors":null}"#).unwrap();
        assert!(f.folders.is_empty());
    }

    #[test]
    fn the_state_follows_the_status_text() {
        assert_eq!(
            vm(r#"{"status":"⏸ Paused","ready":true,"running":true}"#).state(),
            Power::Paused
        );
        assert_eq!(vm(r#"{"status":"● Running","ready":true}"#).state(), Power::On);
        assert_eq!(vm(r#"{"status":"◐ Starting"}"#).state(), Power::Changing);
        assert_eq!(vm(r#"{"status":"○ Stopped"}"#).state(), Power::Off);
        assert_eq!(vm(r#"{"status":"● Running"}"#).status_text(), "Running");
    }

    #[test]
    fn a_filter_needs_every_word_and_an_unknown_field_matches_nothing() {
        let v = vm(r#"{"name":"web-prod","node":"n1","tags":["prod"],"status":"● Running"}"#);
        assert!(v.matches(""));
        assert!(v.matches("web node=n1"));
        assert!(v.matches("tag=prod status=run"));
        assert!(!v.matches("web node=n2"));
        assert!(!v.matches("colour=red"));
    }

    #[test]
    fn numbers_read_as_sizes() {
        assert_eq!(bytes(1_649_410_048.0), "1.5 GiB");
        assert_eq!(bytes(104_857_600.0), "100 MiB");
        assert_eq!(cores(2509.0), "2.5 cores");
        assert_eq!(cores(214.0), "214m");
    }

    #[test]
    fn only_a_desktop_that_does_not_keep_files_is_given_back_here() {
        for (says, want) in [("", true), ("yes", true), ("no", false), ("wipe", false)] {
            let d = VdiDesktop {
                release: says.into(),
                ..Default::default()
            };
            assert_eq!(d.can_release(), want, "{says:?}");
        }
    }
}

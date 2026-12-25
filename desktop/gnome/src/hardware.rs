//! What `/api/local` says about a machine on this computer. See
//! `pkg/qemu/hardware.go` for what each field means.

use serde::{Deserialize, Deserializer, Serialize};

/// Reads `null` as the default. Go writes a nil slice as `null`.
fn nullable<'de, D: Deserializer<'de>, T: Default + Deserialize<'de>>(d: D) -> Result<T, D::Error> {
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct Hardware {
    pub cpu: u32,
    pub memory: String,
    pub iso: String,
    pub boot_disc: bool,
    pub sound: bool,
    pub microphone: bool,
    pub clipboard: bool,
    pub printers: bool,
    #[serde(deserialize_with = "nullable")]
    pub forwards: Vec<Forward>,
    #[serde(deserialize_with = "nullable")]
    pub shares: Vec<Share>,
    #[serde(deserialize_with = "nullable")]
    pub usb: Vec<Usb>,
    #[serde(skip_serializing)]
    pub pending: bool,
    #[serde(skip_serializing)]
    pub paused: bool,
    #[serde(skip_serializing)]
    pub running: bool,
    /// Bytes on this computer. Zero if unknown.
    #[serde(skip_serializing)]
    pub disk_used: f64,
    #[serde(skip_serializing)]
    pub disk_free: f64,
    /// Leads to the guest's SSH. Zero if there is none.
    #[serde(skip_serializing)]
    pub ssh_port: u16,
}

#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Forward {
    pub protocol: String,
    pub host: u16,
    pub guest: u16,
}

#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct Share {
    pub path: String,
    pub tag: String,
    pub read_only: bool,
}

#[derive(Clone, Debug, Default, Deserialize, Serialize, PartialEq)]
#[serde(default)]
pub struct Usb {
    pub vendor: u16,
    pub product: u16,
    pub name: String,
}

impl Usb {
    pub fn same(&self, other: &Usb) -> bool {
        (self.vendor, self.product) == (other.vendor, other.product)
    }

    pub fn id(&self) -> String {
        format!("{:04x}{:04x}", self.vendor, self.product)
    }
}

/// What a server says about USB devices for one of its machines.
#[derive(Clone, Copy, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct UsbPorts {
    /// The machine gets ports at each start.
    pub enabled: bool,
    /// It runs and has them.
    pub ready: bool,
    pub running: bool,
    /// The server passes devices on.
    pub allowed: bool,
}

/// A USB device of this computer that a machine on a server has, or had.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct UsbShare {
    pub id: u32,
    pub server: String,
    pub namespace: String,
    pub name: String,
    pub context: String,
    pub device: Usb,
    pub active: bool,
    /// Why it ended.
    pub error: String,
}

/// A folder of this computer that a machine on a server can open, or could.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct FolderShare {
    pub id: u32,
    pub server: String,
    pub namespace: String,
    pub name: String,
    pub context: String,
    pub folder: String,
    pub write: bool,
    pub active: bool,
    /// Why it ended.
    pub error: String,
}

/// The ends of the logs of a machine.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct Logs {
    pub qemu: String,
    pub serial: String,
}

/// Counters since the machine started.
#[derive(Clone, Copy, Debug, Default, Deserialize, PartialEq)]
#[serde(default, rename_all = "camelCase")]
pub struct Stats {
    pub cpu_millis: i64,
    pub memory_bytes: i64,
    pub read_bytes: i64,
    pub write_bytes: i64,
    /// The agent inside the guest answers.
    pub agent: bool,
}

/// A size such as `4G`, `512M` or `4Gi`, in GiB.
pub fn gib(size: &str) -> f64 {
    let digits = size.trim_end_matches(|c: char| c.is_ascii_alphabetic());
    let n: f64 = digits.trim().parse().unwrap_or(0.0);
    match size[digits.len()..]
        .chars()
        .next()
        .map(|c| c.to_ascii_uppercase())
    {
        Some('T') => n * 1024.0,
        Some('M') => n / 1024.0,
        Some('K') => n / 1_048_576.0,
        _ => n,
    }
}

/// GiB as the engine writes memory: whole mebibytes.
pub fn memory(gib: f64) -> String {
    format!("{}M", (gib * 1024.0).round() as u64)
}

/// Bytes for a person.
pub fn bytes(n: f64) -> String {
    const UNITS: [&str; 5] = ["B", "KiB", "MiB", "GiB", "TiB"];
    let (mut n, mut unit) = (n.max(0.0), 0);
    while n >= 1024.0 && unit < UNITS.len() - 1 {
        n /= 1024.0;
        unit += 1;
    }
    if unit == 0 || n >= 100.0 {
        format!("{n:.0} {}", UNITS[unit])
    } else {
        format!("{n:.1} {}", UNITS[unit])
    }
}

/// A name for a shared folder that a guest can type.
pub fn tag(path: &str, taken: &[Share]) -> String {
    let base: String = path
        .rsplit('/')
        .find(|p| !p.is_empty())
        .unwrap_or("share")
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() {
                c.to_ascii_lowercase()
            } else {
                '-'
            }
        })
        .take(24)
        .collect();
    let base = match base.trim_matches('-') {
        "" => "share",
        b => b,
    };
    let free = |t: &String| !taken.iter().any(|s| s.tag == *t);
    std::iter::once(base.to_string())
        .chain((2..).map(|n| format!("{base}{n}")))
        .find(free)
        .unwrap_or_default()
}

//! Dialogs that make or change things other than a guest's power.

use crate::api::{escape, join_query, vm_path};
use crate::form::{Field, Form, Values};
use crate::guests::check_name;
use crate::model::{DataVolume, Image, Presets, Vm};
use crate::state::{State, Tone};
use serde_json::{Map, Value, json};

const INSTALLERS: &[&str] = &["iso", "windows"];
const CLOUD: &[&str] = &["image", "disk", "url", "pvc"];

/// Builds the request for a new guest. Empty fields are left out, so the
/// server's defaults apply.
fn create_body(v: &Values, qemu: bool, images: &[Image]) -> Result<Value, String> {
    let get = |k: &str| v.get(k).map(|s| s.trim()).filter(|s| !s.is_empty());
    let name = get("name").unwrap_or_default();
    check_name(name)?;
    let cpu: u32 = get("cpu")
        .and_then(|c| c.parse().ok())
        .filter(|c| *c > 0)
        .ok_or("Processors must be a whole number above zero.")?;
    let mut b = Map::new();
    b.insert("name".into(), json!(name));
    b.insert("cpu".into(), json!(cpu));
    let mut put = |key: &str, value: Option<&str>| {
        if let Some(value) = value {
            b.insert(key.into(), json!(value));
        }
    };
    for key in ["mem", "disk", "target"] {
        put(key, get(key));
    }
    let source = get("source").unwrap_or_default();
    let picked = get("image").and_then(|n| images.iter().find(|i| i.name == n));
    if qemu {
        // A local guest takes only a disk to copy or an installer.
        match source {
            "image" => {
                let url = picked.map(|i| i.url.as_str()).filter(|u| !u.is_empty());
                put(
                    "import",
                    Some(url.ok_or("This image cannot run on this computer's QEMU. Choose a disk URL.")?),
                );
            }
            "url" => put("import", get("url")),
            "iso" => put("iso", get("iso")),
            _ => {
                return Err(
                    "This source needs a cluster. Choose an image, a disk URL or an installer ISO.".into(),
                );
            }
        }
        return Ok(Value::Object(b));
    }
    for (key, from) in [
        ("namespace", "namespace"),
        ("storageClass", "storage"),
        ("node", "node"),
        ("firmware", "firmware"),
        ("instancetype", "instancetype"),
        ("preference", "preference"),
        ("sshKey", "ssh"),
        ("cloudInit", "cloudinit"),
    ] {
        put(key, get(from));
    }
    match source {
        "image" => put("image", get("image")),
        "disk" => put("containerDisk", get("container")),
        "url" => put("import", get("url")),
        "iso" | "windows" => put("iso", get("iso")),
        "bootc" => put("bootc", get("bootc")),
        // A guest can only use a volume in its own namespace.
        "pvc" => match get("pvc").and_then(|p| p.split_once('/')) {
            Some((ns, name)) => {
                put("namespace", Some(ns));
                put("pvc", Some(name));
            }
            None => put("pvc", get("pvc")),
        },
        _ => {}
    }
    if source == "windows" {
        b.insert("windows".into(), json!(true));
    }
    Ok(Value::Object(b))
}

/// The policies to choose from. The guest can have another one, such as Halted
/// from a power schedule. That one stays chosen, so that saving keeps it.
fn run_policies(now: &str) -> Vec<(String, String)> {
    let mut list = vec![
        (
            "Always".to_string(),
            "Always: start it again if it stops".to_string(),
        ),
        ("Manual".into(), "Only when a person starts it".into()),
    ];
    if !list.iter().any(|p| p.0 == now) {
        list.push((now.into(), format!("{now}: as it is now")));
    }
    list
}

/// Only what differs from the guest, whose firmware is `was`.
fn firmware_body(v: &Values, was: &str) -> Map<String, Value> {
    let mut b = Map::new();
    if v["firmware"] != was {
        b.insert("firmware".into(), json!(v["firmware"]));
    }
    if !v["machine"].is_empty() {
        b.insert("machineType".into(), json!(v["machine"]));
    }
    b
}

/// The name of something that the cluster offers. A server can send plain names
/// or objects.
fn offer_name(v: &Value) -> Option<String> {
    if let Some(name) = v.as_str() {
        return Some(name.into());
    }
    let get = |k: &str| v[k].as_str().filter(|s| !s.is_empty());
    if let Some(r) = get("resource").or(get("resourceName")).or(get("deviceName")) {
        return Some(r.into());
    }
    let name = get("name")?;
    Some(get("namespace").map_or(name.into(), |ns| format!("{ns}/{name}")))
}

impl State {
    fn may_change(&mut self) -> bool {
        if self.read_only() {
            self.notify(Tone::Info, "You can look at this server but not change it.", "");
        }
        !self.read_only()
    }

    pub fn ask_create_vm(&mut self) {
        if !self.may_change() {
            return;
        }
        self.ask_create_from("image", "");
    }

    /// Opens the dialog for a new guest with its source filled in: `image` or
    /// `pvc`, and which one. A volume is `namespace/name`.
    pub fn ask_create_from(&mut self, source: &'static str, item: &str) {
        if !self.may_change() {
            return;
        }
        let item = item.to_string();
        // These lists fill the dialog. Without them, a person types instead.
        self.job(
            |c| {
                (
                    c.get::<Option<Vec<Image>>>("/api/images").ok().flatten(),
                    c.get::<Option<Vec<DataVolume>>>("/api/datavolumes")
                        .ok()
                        .flatten(),
                    c.get::<Presets>("/api/instancetypes").unwrap_or_default(),
                )
            },
            move |s, (images, volumes, presets)| {
                s.lists.images = images.unwrap_or_default();
                s.lists.volumes = volumes.unwrap_or_default();
                s.lists.presets = presets;
                s.show_create_vm(source, &item);
            },
        );
    }

    fn show_create_vm(&mut self, source: &str, item: &str) {
        let images: Vec<(String, String)> = self
            .lists
            .images
            .iter()
            .map(|i| {
                (
                    i.name.clone(),
                    if i.description.is_empty() {
                        i.name.clone()
                    } else {
                        i.description.clone()
                    },
                )
            })
            .collect();
        let targets: Vec<(String, String)> = self
            .contexts
            .iter()
            .filter(|c| matches!(c.backend.as_str(), "kubevirt" | "qemu"))
            .map(|c| (c.name.clone(), format!("{} ({})", c.name, c.backend)))
            .collect();
        let start = self
            .contexts
            .iter()
            .find(|c| c.backend == "kubevirt")
            .map(|c| c.name.clone())
            .unwrap_or_default();
        let mut nodes = vec![(String::new(), "Any node".to_string())];
        nodes.extend(self.fleet.nodes.iter().map(|n| (n.name.clone(), n.name.clone())));
        let mut sources = vec![
            ("image", "Image from the catalog"),
            ("url", "Disk from a URL"),
            ("iso", "Installer ISO"),
            ("windows", "Windows installer"),
            ("disk", "Container disk"),
            ("pvc", "Existing volume"),
        ];
        if self.caps.bootc {
            sources.push(("bootc", "Bootable container"));
        }
        let plain = |first: &str, list: &[String]| {
            let mut o = vec![(String::new(), first.to_string())];
            o.extend(list.iter().map(|v| (v.clone(), v.clone())));
            o
        };
        let disks: Vec<String> = self
            .lists
            .volumes
            .iter()
            .filter(|v| v.phase == "Succeeded")
            .map(DataVolume::path)
            .collect();
        // A disk that the list does not have can still be typed in.
        let disk = if disks.is_empty()
            || (!item.is_empty() && source == "pvc" && !disks.iter().any(|d| d == item))
        {
            Field::text("pvc", "Volume", if source == "pvc" { item } else { "" }).hint("namespace/name")
        } else {
            Field::choice(
                "pvc",
                "Volume",
                disks.iter().map(|d| (d.clone(), d.clone())),
                item,
            )
        };
        let presets = self.lists.presets.clone();
        let form = Form::new("New virtual machine", "Create", |s, v| {
            let target = v.get("target").cloned().unwrap_or_default();
            let qemu = s.contexts.iter().any(|c| c.name == target && c.backend == "qemu");
            let body = create_body(v, qemu, &s.lists.images)?;
            s.submit(
                format!("Create {}", v["name"]),
                "POST",
                "/api/vms".into(),
                Some(body),
            );
            Ok(())
        })
        .field(Field::text("name", "Name", "").required())
        .field(Field::choice("target", "Where", targets, &start))
        .field(Field::choice("source", "Start from", sources, source))
        .field(Field::choice("image", "Image", images, item).when("source", &["image"]))
        .field(
            Field::text("url", "Disk URL", "")
                .hint("qcow2 or raw")
                .when("source", &["url"])
                .required(),
        )
        .field(
            Field::text("iso", "ISO URL", "")
                .when("source", INSTALLERS)
                .required(),
        )
        .field(
            Field::text("container", "Container disk", "")
                .when("source", &["disk"])
                .required(),
        )
        .field(
            Field::text("bootc", "Container image", "")
                .when("source", &["bootc"])
                .required(),
        )
        .field(disk.when("source", &["pvc"]).required())
        .field(Field::text("cpu", "Processors", "2").required())
        .field(Field::text("mem", "Memory", "4Gi").required())
        .field(Field::text("disk", "Disk", "30Gi"))
        .field(Field::toggle("more", "More settings", false))
        .field(Field::text("namespace", "Namespace", &self.caps.default_namespace).when("more", &["true"]))
        .field(Field::text("storage", "Storage class", &self.caps.storage_class).when("more", &["true"]))
        .field(Field::choice("node", "Node", nodes, "").when("more", &["true"]))
        .field(
            Field::choice(
                "firmware",
                "Firmware",
                [("", "Default"), ("uefi", "UEFI"), ("bios", "BIOS")],
                "",
            )
            .when("more", &["true"]),
        )
        .field(
            Field::choice(
                "instancetype",
                "Size preset",
                plain("None: use the numbers above", &presets.instancetypes),
                "",
            )
            .when("more", &["true"]),
        )
        .field(
            Field::choice(
                "preference",
                "Guest system preset",
                plain("None", &presets.preferences),
                "",
            )
            .when("more", &["true"]),
        )
        .field(Field::text("ssh", "SSH public key", "").when("more", &["true"]))
        .field(Field::area("cloudinit", "Cloud-init user data").when("source", CLOUD));
        self.ask(form);
    }

    pub fn ask_create_ct(&mut self) {
        if !self.may_change() {
            return;
        }
        self.ask(
            Form::new("New container", "Create", |s, v| {
                check_name(&v["name"])?;
                let cpu: u32 = v["cpu"]
                    .parse()
                    .map_err(|_| "Processors must be a whole number.")?;
                let body = json!({
                    "name": v["name"], "image": v["image"], "namespace": v["namespace"],
                    "storageClass": v["storage"], "cpu": cpu, "mem": v["mem"], "disk": v["disk"],
                    "privileged": v["privileged"] == "true",
                });
                s.submit(
                    format!("Create {}", v["name"]),
                    "POST",
                    "/api/cts".into(),
                    Some(body),
                );
                Ok(())
            })
            .field(Field::text("name", "Name", "").required())
            .field(
                Field::text("image", "Image", "")
                    .hint("docker.io/library/debian:13")
                    .required(),
            )
            .field(Field::text("cpu", "Processors", "1").required())
            .field(Field::text("mem", "Memory", "512Mi").required())
            .field(Field::text("disk", "Disk", "5Gi").required())
            .field(Field::text(
                "namespace",
                "Namespace",
                &self.caps.default_namespace,
            ))
            .field(Field::text("storage", "Storage class", &self.caps.storage_class))
            .field(Field::toggle(
                "privileged",
                "Privileged: it can control its node",
                false,
            )),
        );
    }

    // ── Hardware ────────────────────────────────────────────────

    pub fn ask_hardware(&mut self, vm: Vm, what: &'static str, item: String) {
        if !self.may_change() {
            return;
        }
        if matches!(what, "gpu" | "nic") {
            // The cluster knows what it has. The dialog offers that.
            let path = if what == "gpu" { "/api/gpus" } else { "/api/nads" };
            self.fetch::<Option<Vec<Value>>>(path, move |s, r| {
                let list = r.ok().flatten().unwrap_or_default();
                s.show_hardware(vm, what, item, list);
            });
        } else {
            self.show_hardware(vm, what, item, Vec::new());
        }
    }

    fn show_hardware(&mut self, vm: Vm, what: &'static str, item: String, offers: Vec<Value>) {
        let name = vm.name.clone();
        let offer = |key: &'static str, label: &str, hint: &str| {
            let names = offers.iter().filter_map(offer_name).map(|n| (n.clone(), n));
            let names: Vec<(String, String)> = names.collect();
            if names.is_empty() {
                Field::text(key, label, "").hint(hint).required()
            } else {
                Field::choice(key, label, names, "").required()
            }
        };
        let form = match what {
            "disk" => Form::new(format!("Add a disk to {name}"), "Add", move |s, v| {
                s.submit(
                    "Add disk",
                    "POST",
                    vm_path(&vm, "/volumes"),
                    Some(json!({"size": v["size"]})),
                );
                Ok(())
            })
            .field(Field::text("size", "Size", "10Gi").required()),
            "expand" => Form::new(format!("Expand {item}"), "Expand", move |s, v| {
                let body = json!({"pvc": item, "size": v["size"]});
                s.submit("Expand disk", "POST", vm_path(&vm, "/expand"), Some(body));
                Ok(())
            })
            .text("A disk can grow but not shrink. The guest's file system can need its own resize.")
            .field(
                Field::text("size", "New size", "")
                    .hint("For example 60Gi")
                    .required(),
            ),
            "detach" => {
                let path = vm_path(&vm, &format!("/volumes/{}", escape(&item)));
                Form::new(format!("Detach {item}?"), "Detach", move |s, _| {
                    s.submit("Detach disk", "DELETE", path.clone(), None);
                    Ok(())
                })
                .text(format!(
                    "{name} loses this disk at once. Unmount it in the guest first."
                ))
                .danger()
            }
            "gpu" => Form::new(format!("Add a device to {name}"), "Add", move |s, v| {
                s.submit(
                    "Add device",
                    "POST",
                    vm_path(&vm, "/gpus"),
                    Some(json!({"device": v["device"]})),
                );
                Ok(())
            })
            .text("The guest gets the device at its next restart.")
            .field(offer(
                "device",
                "Device resource",
                "For example nvidia.com/GA102GL",
            )),
            "remove-gpu" => {
                let path = vm_path(&vm, &format!("/gpus/{}", escape(&item)));
                Form::new(format!("Remove device {item}?"), "Remove", move |s, _| {
                    s.submit("Remove device", "DELETE", path.clone(), None);
                    Ok(())
                })
                .text(format!("{name} runs without it after its next restart."))
                .danger()
            }
            _ => Form::new(format!("Add a network to {name}"), "Add", move |s, v| {
                s.submit(
                    "Add network",
                    "POST",
                    vm_path(&vm, "/nics"),
                    Some(json!({"nad": v["nad"]})),
                );
                Ok(())
            })
            .field(offer(
                "nad",
                "Network attachment",
                "namespace/name of a NetworkAttachmentDefinition",
            )),
        };
        self.ask(form);
    }

    pub fn ask_option(&mut self, vm: Vm, what: &'static str, now: String) {
        if !self.may_change() {
            return;
        }
        let name = vm.name.clone();
        let was = now.clone();
        let form = match what {
            "run" => Form::new(format!("When {name} runs"), "Save", move |s, v| {
                let body = json!({"runStrategy": v["run"]});
                s.submit("Run policy", "POST", vm_path(&vm, "/options"), Some(body));
                Ok(())
            })
            .text("Changing this can start the guest.")
            .field(Field::choice("run", "Policy", run_policies(&now), &now)),
            "firmware" => Form::new(format!("Firmware of {name}"), "Save", move |s, v| {
                let body = firmware_body(v, &was);
                if body.is_empty() {
                    return Err("Nothing has changed.".into());
                }
                s.submit(
                    "Firmware",
                    "POST",
                    vm_path(&vm, "/options"),
                    Some(Value::Object(body)),
                );
                Ok(())
            })
            .text("A guest that was installed with one firmware usually does not start with the other.")
            .field(Field::choice(
                "firmware",
                "Firmware",
                [("bios", "BIOS"), ("uefi", "UEFI")],
                &now,
            ))
            .field(Field::text("machine", "Machine type", "").hint("Leave empty to keep it")),
            "boot" => Form::new(format!("Boot order of {name}"), "Save", move |s, v| {
                let devices = v["order"].split([',', ' ']).filter(|d| !d.is_empty());
                let order: Map<String, Value> = devices
                    .enumerate()
                    .map(|(i, d)| (d.to_string(), json!(i + 1)))
                    .collect();
                s.submit(
                    "Boot order",
                    "POST",
                    vm_path(&vm, "/options"),
                    Some(json!({"bootOrder": order})),
                );
                Ok(())
            })
            .field(
                Field::text("order", "Devices", &now)
                    .hint("The first one is tried first")
                    .required(),
            ),
            "power" => {
                let (start, stop) = now.split_once('\n').unwrap_or_default();
                Form::new(format!("Power schedule of {name}"), "Save", move |s, v| {
                    let path = vm_path(&vm, "/powerschedule");
                    if v["start"].is_empty() && v["stop"].is_empty() {
                        s.submit("Remove power schedule", "DELETE", path, None);
                    } else {
                        s.submit("Power schedule", "POST", path, Some(json!({"start": v["start"], "stop": v["stop"]})));
                    }
                    Ok(())
                })
                .text("Use cron times, for example 0 8 * * 1-5 for 08:00 on weekdays. Leave both empty to remove the schedule.")
                .field(Field::text("start", "Start at", start))
                .field(Field::text("stop", "Stop at", stop))
            }
            _ => {
                let every = [
                    ("30m", "30 minutes"),
                    ("1h", "hour"),
                    ("6h", "6 hours"),
                    ("12h", "12 hours"),
                    ("24h", "day"),
                    ("off", "Never"),
                ];
                Form::new(format!("Automatic snapshots of {name}"), "Save", move |s, v| {
                    let path = vm_path(&vm, "/snapschedule");
                    if v["every"] == "off" {
                        s.submit("Remove snapshot schedule", "DELETE", path, None);
                        return Ok(());
                    }
                    let keep: u32 = v["keep"]
                        .parse()
                        .ok()
                        .filter(|k| *k > 0)
                        .ok_or("Keep must be a whole number above zero.")?;
                    s.submit(
                        "Snapshot schedule",
                        "POST",
                        path,
                        Some(json!({"every": v["every"], "keep": keep})),
                    );
                    Ok(())
                })
                .field(Field::choice("every", "Take one every", every, "24h"))
                .field(
                    Field::text("keep", "Keep the newest", "7")
                        .when("every", &["30m", "1h", "6h", "12h", "24h"])
                        .required(),
                )
            }
        };
        self.ask(form);
    }

    // ── Storage and pools ───────────────────────────────────────

    pub fn ask_import(&mut self) {
        if !self.may_change() {
            return;
        }
        self.ask(
            Form::new("Import a disk image", "Import", |s, v| {
                check_name(&v["name"])?;
                let body = json!({"name": v["name"], "namespace": v["namespace"], "url": v["url"], "size": v["size"]});
                s.submit(format!("Import {}", v["name"]), "POST", "/api/datavolumes".into(), Some(body));
                Ok(())
            })
            .field(Field::text("name", "Name", "").required())
            .field(Field::text("url", "URL", "").required())
            .field(Field::text("size", "Volume size", "30Gi").required())
            .field(Field::text("namespace", "Namespace", &self.caps.default_namespace)),
        );
    }

    /// D5: a dropped file opens this with the file filled in.
    pub fn ask_upload(&mut self, file: std::path::PathBuf) {
        if !self.may_change() {
            return;
        }
        let size = match std::fs::metadata(&file) {
            Ok(m) if m.is_file() => m.len(),
            _ => {
                return self.notify(
                    Tone::Bad,
                    "Cannot upload this",
                    format!("{} is not a file.", file.display()),
                );
            }
        };
        let stem = file
            .file_stem()
            .map(|s| s.to_string_lossy().to_lowercase())
            .unwrap_or_default();
        let name: String = stem
            .chars()
            .map(|c| if c.is_ascii_alphanumeric() { c } else { '-' })
            .take(40)
            .collect();
        let shown = file
            .file_name()
            .map(|s| s.to_string_lossy().into_owned())
            .unwrap_or_default();
        self.ask(
            Form::new("Upload a disk image", "Upload", move |s, v| {
                check_name(&v["name"])?;
                let query = ["name", "namespace", "size"].map(|k| format!("{k}={}", escape(&v[k])));
                let path = join_query("/api/datavolumes/upload", &query);
                let file = file.clone();
                s.form = None;
                s.notify(
                    Tone::Info,
                    format!("Uploading {}", v["name"]),
                    "You can keep working.",
                );
                s.submit_then(
                    format!("Upload {}", v["name"]),
                    move |c| c.upload(&path, &file),
                    |_, _| {},
                );
                Ok(())
            })
            .text(format!("{shown} ({})", crate::model::bytes(size as f64)))
            .field(Field::text("name", "Name", name.trim_matches('-')).required())
            .field(
                Field::text(
                    "size",
                    "Volume size",
                    &format!("{}Gi", size.div_ceil(1 << 30) + 1),
                )
                .hint("The contents must fit")
                .required(),
            )
            .field(Field::text(
                "namespace",
                "Namespace",
                &self.caps.default_namespace,
            )),
        );
    }

    pub fn ask_source(&mut self) {
        if !self.may_change() {
            return;
        }
        self.ask(
            Form::new("Add to the image catalog", "Add", |s, v| {
                let body = json!({"name": v["name"], "kind": v["kind"], "uri": v["uri"], "description": v["description"]});
                s.submit(format!("Add {}", v["name"]), "POST", "/api/sources".into(), Some(body));
                Ok(())
            })
            .field(Field::text("name", "Name", "").required())
            .field(Field::choice(
                "kind",
                "Kind",
                [("containerDisk", "Container disk"), ("url", "Disk URL"), ("iso", "Installer ISO")],
                "",
            ))
            .field(Field::text("uri", "Address", "").required())
            .field(Field::text("description", "Description", "")),
        );
    }

    /// A question before something is removed by one request.
    pub fn ask_remove(&mut self, title: String, effect: &str, path: String) {
        if !self.may_change() {
            return;
        }
        let what = title.trim_end_matches('?').to_string();
        self.ask(
            Form::new(title, "Delete", move |s, _| {
                s.submit(what.clone(), "DELETE", path.clone(), None);
                Ok(())
            })
            .text(effect)
            .danger(),
        );
    }

    pub fn ask_pool_in(&mut self, parent: &str) {
        if !self.may_change() {
            return;
        }
        let parent = parent.to_string();
        self.ask(
            Form::new(format!("New pool in {parent}"), "Create", move |s, v| {
                let path = format!("{parent}/{}", v["name"].trim_matches('/'));
                s.submit(
                    format!("Pool {path}"),
                    "POST",
                    "/api/folders".into(),
                    Some(json!({"path": path})),
                );
                Ok(())
            })
            .field(Field::text("name", "Name", "").required()),
        );
    }

    pub fn ask_pool_name(&mut self, from: Option<String>) {
        if !self.may_change() {
            return;
        }
        let old = from.clone().unwrap_or_default();
        let title = if from.is_some() {
            format!("Rename {old}")
        } else {
            "New pool".into()
        };
        self.ask(
            Form::new(title, "Save", move |s, v| {
                let (path, body) = match &from {
                    Some(old) => ("/api/folders/move", json!({"from": old, "to": v["path"]})),
                    None => ("/api/folders", json!({"path": v["path"]})),
                };
                s.submit(format!("Pool {}", v["path"]), "POST", path.into(), Some(body));
                Ok(())
            })
            .field(
                Field::text("path", "Name", &old)
                    .hint("Use / to put a pool in another one")
                    .required(),
            ),
        );
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn values(pairs: &[(&'static str, &str)]) -> Values {
        let base = [("name", "web"), ("cpu", "2"), ("mem", "4Gi"), ("disk", "")];
        base.iter()
            .chain(pairs)
            .map(|(k, v)| (*k, v.to_string()))
            .collect()
    }

    #[test]
    fn a_cluster_guest_sends_only_what_was_filled_in() {
        let v = values(&[
            ("source", "image"),
            ("image", "fedora"),
            ("target", "kubevirt"),
            ("ssh", ""),
            ("namespace", "ns"),
        ]);
        assert_eq!(
            create_body(&v, false, &[]).unwrap(),
            json!({"name": "web", "cpu": 2, "mem": "4Gi", "target": "kubevirt", "namespace": "ns", "image": "fedora"})
        );
    }

    #[test]
    fn a_windows_guest_sets_the_installer_flow() {
        let b = create_body(
            &values(&[("source", "windows"), ("iso", "http://x/w.iso")]),
            false,
            &[],
        )
        .unwrap();
        assert_eq!(
            (b["windows"].clone(), b["iso"].clone()),
            (json!(true), json!("http://x/w.iso"))
        );
    }

    #[test]
    fn a_local_guest_gets_a_disk_to_copy() {
        let images = [
            Image {
                name: "u".into(),
                url: "http://x/u.img".into(),
                ..Image::default()
            },
            Image {
                name: "c".into(),
                container_disk: "quay.io/c".into(),
                ..Image::default()
            },
        ];
        let body = |image| {
            create_body(
                &values(&[("source", "image"), ("image", image), ("ssh", "k")]),
                true,
                &images,
            )
        };
        let b = body("u").unwrap();
        assert_eq!(b["import"], "http://x/u.img");
        assert!(b.get("sshKey").is_none() && b.get("image").is_none());
        assert!(body("c").is_err());
    }

    #[test]
    fn a_guest_goes_where_its_volume_is() {
        let body = |pvc| {
            let v = values(&[("source", "pvc"), ("pvc", pvc), ("namespace", "vms")]);
            let b = create_body(&v, false, &[]).unwrap();
            (b["namespace"].clone(), b["pvc"].clone())
        };
        assert_eq!(body("images/debian"), (json!("images"), json!("debian")));
        assert_eq!(body("debian"), (json!("vms"), json!("debian")));
    }

    #[test]
    fn a_volume_is_offered_with_its_namespace() {
        let mut s = crate::guests::tests::state();
        s.lists.volumes = ["vms", "images"]
            .map(|ns| DataVolume {
                name: "debian".into(),
                namespace: ns.into(),
                phase: "Succeeded".into(),
                ..DataVolume::default()
            })
            .into();
        s.show_create_vm("pvc", "images/debian");
        let form = s.form.as_ref().unwrap();
        let pvc = form.fields.iter().find(|f| f.key == "pvc").unwrap();
        assert_eq!(pvc.value(), "images/debian");
    }

    #[test]
    fn a_run_policy_that_is_not_offered_is_kept() {
        let chosen = |now: &str| Field::choice("run", "Policy", run_policies(now), now).value();
        for now in ["Always", "Manual", "Halted", "RerunOnFailure", "Once"] {
            assert_eq!(chosen(now), now);
        }
        assert_eq!(run_policies("Manual").len(), 2);
    }

    #[test]
    fn a_new_machine_type_leaves_the_firmware_alone() {
        let body = |firmware, machine| {
            let v = values(&[("firmware", firmware), ("machine", machine)]);
            Value::Object(firmware_body(&v, "bios"))
        };
        assert_eq!(body("bios", "q35"), json!({"machineType": "q35"}));
        assert_eq!(body("uefi", ""), json!({"firmware": "uefi"}));
        assert_eq!(body("bios", ""), json!({}));
    }

    #[test]
    fn bad_input_stays_in_the_dialog() {
        assert!(create_body(&values(&[("name", "Bad Name"), ("source", "image")]), false, &[]).is_err());
        assert!(create_body(&values(&[("cpu", "0"), ("source", "image")]), false, &[]).is_err());
    }
}

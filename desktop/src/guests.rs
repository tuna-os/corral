//! What a person can do with guests: which actions apply, which ones ask
//! first, and the dialogs. The rules P1 to P6 in docs/client-gestures.md
//! apply to every way in: buttons, menus, keys and drops.

use crate::api::{ct_path, escape, vm_path};
use crate::form::{Field, Form};
use crate::model::{Ct, Destinations, MovePlan, Power, Snapshot, Vm};
use crate::state::{REMOTE_TAB, Screen, State, Tone, VM_TABS};
use serde_json::{Value, json};

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Act {
    Open,
    Console,
    Terminal,
    Remote,
    Window,
    Start,
    Resume,
    Pause,
    Restart,
    Stop,
    Snapshot,
    Migrate,
    Clone,
    Resize,
    Tag,
    Pool,
    Move,
    Template,
    Export,
    Upgrade,
    Delete,
}

impl Act {
    pub const ALL: [Act; 21] = [
        Act::Open,
        Act::Console,
        Act::Terminal,
        Act::Remote,
        Act::Window,
        Act::Start,
        Act::Resume,
        Act::Pause,
        Act::Restart,
        Act::Stop,
        Act::Snapshot,
        Act::Migrate,
        Act::Clone,
        Act::Resize,
        Act::Tag,
        Act::Pool,
        Act::Move,
        Act::Template,
        Act::Export,
        Act::Upgrade,
        Act::Delete,
    ];

    pub fn label(self) -> &'static str {
        match self {
            Act::Open => "Details",
            Act::Console => "Console",
            Act::Terminal => "Terminal",
            Act::Remote => "Remote Desktop",
            Act::Window => "Open in its own window",
            Act::Start => "Start",
            Act::Resume => "Resume",
            Act::Pause => "Pause",
            Act::Restart => "Restart",
            Act::Stop => "Stop",
            Act::Snapshot => "Take snapshot",
            Act::Migrate => "Migrate…",
            Act::Clone => "Clone…",
            Act::Resize => "Resize…",
            Act::Tag => "Tags…",
            Act::Pool => "Move to pool…",
            Act::Move => "Move to another backend…",
            Act::Template => "Template on or off",
            Act::Export => "Export disk…",
            Act::Upgrade => "Upgrade image…",
            Act::Delete => "Delete…",
        }
    }

    /// Actions that work on several guests at once.
    pub fn is_bulk(self) -> bool {
        use Act::*;
        matches!(
            self,
            Start | Resume | Pause | Restart | Stop | Snapshot | Migrate | Tag | Pool | Delete
        )
    }

    /// A new group starts before this action in a menu.
    pub fn starts_group(self) -> bool {
        matches!(
            self,
            Act::Start | Act::Snapshot | Act::Tag | Act::Template | Act::Delete
        )
    }

    /// The action applies to this guest at all. Actions that do not are left out of menus.
    pub fn applies(self, vm: &Vm) -> bool {
        let c = &vm.capabilities;
        let kube = vm.is_kubevirt();
        match self {
            Act::Open | Act::Tag | Act::Pool => true,
            Act::Console => c.vnc && !vm.is_template,
            Act::Terminal => c.tty && !vm.is_template,
            Act::Remote => c.rdp && !vm.is_template,
            Act::Window => (c.vnc || c.tty) && !vm.is_template,
            Act::Start => c.start && !vm.is_template && vm.state() == Power::Off,
            Act::Stop => c.stop && vm.running,
            Act::Restart => c.stop && c.start && vm.running,
            Act::Pause => kube && vm.running && !vm.is_paused(),
            Act::Resume => kube && vm.is_paused(),
            Act::Snapshot => c.snapshots,
            Act::Migrate => kube && c.migrate && vm.running,
            Act::Clone | Act::Template | Act::Export => kube,
            Act::Resize => true,
            Act::Move => !vm.is_template,
            Act::Upgrade => kube && vm.bootc,
            Act::Delete => c.delete,
        }
    }

    /// Why the action cannot run now, if it applies but cannot.
    pub fn blocked(self, s: &State, vm: &Vm) -> Option<String> {
        if s.read_only()
            && !matches!(
                self,
                Act::Open | Act::Console | Act::Terminal | Act::Remote | Act::Window | Act::Export
            )
        {
            return Some("You can look at this server but not change it.".into());
        }
        match self {
            Act::Console | Act::Terminal | Act::Remote if !vm.running => {
                Some("The guest is not running.".into())
            }
            Act::Migrate if !vm.ready => Some("The guest is not ready.".into()),
            Act::Migrate if !vm.live_migratable => Some(
                "This guest cannot move while it runs, for example because its disk is on one node.".into(),
            ),
            Act::Snapshot if vm.is_kubevirt() && !s.caps.can_snapshot => {
                Some("The cluster's storage does not support snapshots.".into())
            }
            Act::Export if vm.running => Some("Stop the guest first.".into()),
            Act::Upgrade if !s.caps.bootc => Some("The bootc plugin is not installed on the server.".into()),
            _ => None,
        }
    }
}

fn plural(n: usize) -> String {
    format!("{n} guest{}", if n == 1 { "" } else { "s" })
}

/// "web" for one guest, "3 guests" for more.
fn name_of(vms: &[Vm]) -> String {
    match vms {
        [vm] => vm.name.clone(),
        _ => plural(vms.len()),
    }
}

fn number(v: &str, what: &str) -> Result<u32, String> {
    v.parse()
        .ok()
        .filter(|n| *n > 0)
        .ok_or(format!("{what} must be a whole number above zero."))
}

/// A name that Kubernetes accepts.
pub fn check_name(name: &str) -> Result<(), String> {
    let ok = |c: char| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '-';
    if name.is_empty()
        || name.len() > 63
        || !name.chars().all(ok)
        || name.starts_with('-')
        || name.ends_with('-')
    {
        return Err(
            "Use lowercase letters, digits and hyphens in the name, and no hyphen at either end.".into(),
        );
    }
    Ok(())
}

impl State {
    pub fn guests(&self, keys: &[String]) -> Vec<Vm> {
        keys.iter().filter_map(|k| self.vm(k)).cloned().collect()
    }

    pub fn act(&mut self, act: Act, keys: &[String]) {
        self.menu = None;
        self.more = false;
        // A list can be stale. Guests that the action does not fit are left out.
        let vms: Vec<Vm> = self
            .guests(keys)
            .into_iter()
            .filter(|v| act.applies(v) && act.blocked(self, v).is_none())
            .collect();
        let Some(vm) = vms.first().cloned() else {
            let why = self
                .guests(keys)
                .iter()
                .find_map(|v| act.blocked(self, v))
                .unwrap_or("The action does not fit the guest's state.".into());
            return self.notify(
                Tone::Info,
                format!("Cannot do this: {}", act.label().trim_end_matches('…')),
                why,
            );
        };
        match act {
            Act::Open => self.go(Screen::Vm(vm.key())),
            Act::Console => self.open_tab(&vm.key(), 1),
            Act::Terminal => self.open_tab(&vm.key(), 2),
            Act::Remote => self.open_tab(&vm.key(), REMOTE_TAB),
            Act::Window => {
                // Only an event has the toolkit's handle to windows, so this asks for one.
                if let Some(h) = self.handle.clone() {
                    h.update(move |s, tx| crate::ui::open_window(s, &vm.key(), None, tx));
                }
            }
            // P1: these lose nothing, so they run at once.
            Act::Start => self.each("Start", vms, "POST", "/start"),
            Act::Resume => self.each("Resume", vms, "POST", "/unpause"),
            Act::Pause => self.each("Pause", vms, "POST", "/pause"),
            Act::Snapshot => self.each("Snapshot", vms, "POST", "/snapshots"),
            // P2 and P5: these ask once.
            Act::Stop => self.ask_each(
                "Stop",
                "It shuts down, and people who use it are disconnected.",
                vms,
                "/stop",
            ),
            Act::Restart => self.ask_each(
                "Restart",
                "People who use it are disconnected until it is back.",
                vms,
                "/restart",
            ),
            Act::Delete => self.ask_delete(vms),
            Act::Migrate => self.ask_migrate(vms, ""),
            Act::Tag => self.ask_tag(vms),
            Act::Pool => self.ask_pool(vms),
            Act::Clone => self.ask(
                Form::new(format!("Clone {}", vm.name), "Clone", {
                    let vm = vm.clone();
                    move |s, v| {
                        check_name(&v["target"])?;
                        let body = json!({"target": v["target"]});
                        s.submit(
                            format!("Clone {}", vm.name),
                            "POST",
                            vm_path(&vm, "/clone"),
                            Some(body),
                        );
                        Ok(())
                    }
                })
                .field(
                    Field::text("target", "Name of the new guest", &format!("{}-clone", vm.name)).required(),
                ),
            ),
            Act::Resize => self.ask_resize(vm),
            Act::Move => self.ask_move(vm, None),
            Act::Template => {
                let on = !vm.is_template;
                let what = if on {
                    "Make a template of"
                } else {
                    "Make a guest of"
                };
                self.change(
                    format!("{what} {}", vm.name),
                    "POST",
                    vm_path(&vm, "/template"),
                    Some(json!({"on": on})),
                );
            }
            Act::Export => self.ask_export(vm),
            Act::Upgrade => self.ask(
                Form::new(format!("Upgrade {}", vm.name), "Build and upgrade", {
                    let vm = vm.clone();
                    move |s, v| {
                        let mut body = json!({});
                        if !v["image"].is_empty() {
                            body["image"] = json!(v["image"]);
                        }
                        s.submit(
                            format!("Upgrade {}", vm.name),
                            "POST",
                            vm_path(&vm, "/bootc/rebuild"),
                            Some(body),
                        );
                        Ok(())
                    }
                })
                .text("The server builds a new disk from the image, and the guest restarts with it.")
                .field(
                    Field::text("image", "Bootable container image", "")
                        .hint("Leave empty to build the same image again"),
                ),
            ),
        }
    }

    /// Runs one request for each guest and names every guest that failed.
    fn each(&mut self, verb: &'static str, vms: Vec<Vm>, method: &'static str, suffix: &'static str) {
        let work: Vec<(String, String)> = vms.iter().map(|v| (v.name.clone(), vm_path(v, suffix))).collect();
        self.run_each(verb, method, work, None);
    }

    pub fn run_each(
        &mut self,
        verb: &'static str,
        method: &'static str,
        work: Vec<(String, String)>,
        body: Option<Value>,
    ) {
        let form = self.form.as_mut().map(|f| {
            f.busy = true;
            f.id
        });
        self.job(
            move |c| {
                work.into_iter()
                    .map(|(name, path)| (name, c.call(method, &path, body.clone()).map_err(|e| e.message)))
                    .collect::<Vec<_>>()
            },
            move |s, results| {
                if s.form.as_ref().is_some_and(|f| Some(f.id) == form) {
                    s.form = None;
                }
                let failed: Vec<String> = results
                    .iter()
                    .filter_map(|(n, r)| r.as_ref().err().map(|e| format!("{n}: {e}")))
                    .collect();
                let notes: Vec<&str> = results
                    .iter()
                    .filter_map(|(_, r)| r.as_ref().ok()?.get("notice")?.as_str())
                    .collect();
                let total = results.len();
                if failed.is_empty() {
                    let who = if total == 1 {
                        results[0].0.clone()
                    } else {
                        plural(total)
                    };
                    s.notify(Tone::Good, format!("{verb} {who}: done"), notes.join("\n"));
                } else {
                    let title = if total == 1 {
                        format!("{verb} {} failed", results[0].0)
                    } else {
                        format!("{verb}: {} of {total} guests failed", failed.len())
                    };
                    s.notify(Tone::Bad, title, failed.join("\n"));
                }
                s.refresh();
                s.load();
            },
        );
    }

    fn ask_each(&mut self, verb: &'static str, effect: &str, vms: Vec<Vm>, suffix: &'static str) {
        let mut form = Form::new(format!("{verb} {}?", name_of(&vms)), verb, {
            let vms = vms.clone();
            move |s, _| {
                s.each(verb, vms.clone(), "POST", suffix);
                Ok(())
            }
        })
        .danger();
        form.text = names(&vms);
        self.ask(form.text(effect));
    }

    fn ask_delete(&mut self, vms: Vec<Vm>) {
        let libvirt = vms.iter().any(|v| v.backend == "libvirt");
        // One guest: type its name. Several: type how many, because one name would not say it all.
        let word = if let [vm] = vms.as_slice() {
            vm.name.clone()
        } else {
            vms.len().to_string()
        };
        let mut form = Form::new(format!("Delete {}?", name_of(&vms)), "Delete", {
            let vms = vms.clone();
            move |s, v| {
                let storage = v.get("storage").is_some_and(|v| v == "true");
                let work = vms
                    .iter()
                    .map(|vm| {
                        let path = vm_path(vm, "");
                        let path = match vm.backend == "libvirt" && storage {
                            true => crate::api::join_query(&path, &["destroyStorage=true".into()]),
                            false => path,
                        };
                        (vm.name.clone(), path)
                    })
                    .collect();
                if s.open_vm()
                    .is_some_and(|o| vms.iter().any(|v| v.key() == o.key()))
                {
                    s.go(Screen::Guests);
                }
                s.run_each("Delete", "DELETE", work, None);
                Ok(())
            }
        })
        .confirm(word);
        form.text = names(&vms);
        form = form.text("The guest and its data are removed. You cannot undo this.");
        if libvirt {
            form = form.field(Field::toggle("storage", "Also delete libvirt disk files", false));
        }
        self.ask(form);
    }

    /// D1 ends here too: a drop on a node opens this with the node filled in.
    pub fn ask_migrate(&mut self, vms: Vec<Vm>, node: &str) {
        let mut nodes = vec![(String::new(), "Let the cluster choose".to_string())];
        nodes.extend(
            self.fleet
                .nodes
                .iter()
                .filter(|n| n.ready && vms.iter().any(|v| v.node != n.name))
                .map(|n| (n.name.clone(), n.name.clone())),
        );
        let mut form = Form::new(format!("Migrate {}", name_of(&vms)), "Migrate", {
            let vms = vms.clone();
            move |s, v| {
                let body = json!({"targetNode": v["node"]});
                if let [vm] = vms.as_slice() {
                    s.submit(
                        format!("Migrate {}", vm.name),
                        "POST",
                        vm_path(vm, "/migrate"),
                        Some(body),
                    );
                } else {
                    let work = vms
                        .iter()
                        .filter(|vm| vm.node != v["node"])
                        .map(|v| (v.name.clone(), vm_path(v, "/migrate")))
                        .collect();
                    s.run_each("Migrate", "POST", work, Some(body));
                }
                Ok(())
            }
        })
        .field(Field::choice("node", "To node", nodes, node));
        form.text = names(&vms);
        self.ask(form.text("The guest keeps running while it moves."));
    }

    fn ask_tag(&mut self, vms: Vec<Vm>) {
        let has: Vec<String> = match vms.as_slice() {
            [vm] => vm.tags.clone(),
            _ => Vec::new(),
        };
        let now = has.join(" ");
        let single = vms.len() == 1;
        let form = Form::new(format!("Tags of {}", name_of(&vms)), "Save", move |s, v| {
            let want: Vec<String> = v["tags"]
                .split([' ', ','])
                .filter(|t| !t.is_empty())
                .map(str::to_string)
                .collect();
            let mut work: Vec<(String, bool)> = want
                .iter()
                .filter(|t| !has.contains(t))
                .map(|t| (t.clone(), true))
                .collect();
            work.extend(
                has.iter()
                    .filter(|t| !want.contains(t))
                    .map(|t| (t.clone(), false)),
            );
            if work.is_empty() {
                s.form = None;
                return Ok(());
            }
            let vms = vms.clone();
            s.submit_then(
                "Tags",
                move |c| {
                    for vm in &vms {
                        for (tag, on) in &work {
                            c.call("POST", &vm_path(vm, "/tags"), Some(json!({"tag": tag, "on": on})))
                                .map_err(|mut e| {
                                    e.message = format!("{}: {}", vm.name, e.message);
                                    e
                                })?;
                        }
                    }
                    Ok(Value::Null)
                },
                |_, _| {},
            );
            Ok(())
        });
        let label = if single { "Tags" } else { "Tags to add" };
        self.ask(form.field(Field::text("tags", label, &now).hint("Separate tags with spaces.")));
    }

    fn ask_pool(&mut self, vms: Vec<Vm>) {
        let pools = self
            .fleet
            .folders
            .iter()
            .map(|f| (f.path.clone(), f.path.clone()));
        let options: Vec<_> = pools.chain([(String::new(), "No pool".to_string())]).collect();
        self.ask(
            Form::new(
                format!("Move {} to a pool", name_of(&vms)),
                "Move",
                move |s, v| {
                    s.move_to_pool(vms.clone(), &v["path"]);
                    Ok(())
                },
            )
            .field(Field::choice("path", "Pool", options, "")),
        );
    }

    /// Puts guests in a pool, or takes them out of every pool.
    pub fn move_to_pool(&mut self, vms: Vec<Vm>, path: &str) {
        let path = path.to_string();
        let title = format!(
            "{} to {}",
            name_of(&vms),
            if path.is_empty() { "no pool" } else { &path }
        );
        self.submit_then(
            title,
            move |c| {
                for vm in &vms {
                    if path.is_empty() {
                        c.call(
                            "DELETE",
                            &format!("/api/folders/members?ref={}", escape(&vm.id)),
                            None,
                        )?;
                    } else {
                        c.call(
                            "POST",
                            "/api/folders/members",
                            Some(json!({"path": path, "ref": vm.id})),
                        )?;
                    }
                }
                Ok(Value::Null)
            },
            |_, _| {},
        );
    }

    fn ask_resize(&mut self, vm: Vm) {
        let text = if vm.is_kubevirt() && vm.running && vm.live_migratable {
            "The guest gets the new size while it runs if the cluster supports it, or at its next restart."
        } else {
            "A running guest gets the new size at its next restart."
        };
        self.ask(
            Form::new(format!("Resize {}", vm.name), "Resize", {
                let vm = vm.clone();
                move |s, v| {
                    let mut body = json!({});
                    let cpu = number(&v["cpu"], "Processors")?;
                    if cpu != vm.cpu {
                        body["cpu"] = json!(cpu);
                    }
                    if v["mem"] != vm.mem {
                        body["mem"] = json!(v["mem"]);
                    }
                    if body == json!({}) {
                        s.form = None;
                        return Ok(());
                    }
                    s.submit(
                        format!("Resize {}", vm.name),
                        "POST",
                        vm_path(&vm, "/scale"),
                        Some(body),
                    );
                    Ok(())
                }
            })
            .text(text)
            .field(Field::text("cpu", "Processors", &vm.cpu.to_string()).required())
            .field(
                Field::text("mem", "Memory", &vm.mem)
                    .hint("For example 4Gi")
                    .required(),
            ),
        );
    }

    fn ask_export(&mut self, vm: Vm) {
        let dir = ["HOME", "USERPROFILE"]
            .iter()
            .find_map(|k| std::env::var(k).ok())
            .unwrap_or_default();
        let to = std::path::Path::new(&dir)
            .join("Downloads")
            .join(format!("{}.qcow2", vm.name));
        self.ask(
            Form::new(format!("Export {}", vm.name), "Export", {
                let vm = vm.clone();
                move |s, v| {
                    let raw = v["format"] == "raw";
                    let to = std::path::PathBuf::from(&v["to"]);
                    if to.exists() {
                        return Err("That file exists. Choose another name.".into());
                    }
                    let path = vm_path(&vm, "/export");
                    let path = if raw { path } else { crate::api::join_query(&path, &["format=qcow2".into()]) };
                    let title = format!("Export {}", vm.name);
                    // The download can take an hour, so the dialog closes at once.
                    s.form = None;
                    s.notify(Tone::Info, format!("Exporting {}", vm.name), to.display().to_string());
                    s.submit_then(
                        title,
                        move |c| c.download(&path, &to).map(|n| json!({"notice": format!("{} ({})", to.display(), crate::model::bytes(n as f64))})),
                        |_, _| {},
                    );
                    Ok(())
                }
            })
            .field(Field::choice("format", "Format", [("qcow2", "qcow2"), ("raw", "Raw, compressed")], ""))
            .field(Field::text("to", "Save as", &to.display().to_string()).required()),
        );
    }

    /// D3: a move to another backend always shows its plan first.
    pub fn ask_move(&mut self, vm: Vm, to: Option<String>) {
        self.job(
            |c| c.get::<Destinations>("/api/move/destinations"),
            move |s, r| {
                let all = match r {
                    Ok(d) => d.destinations,
                    Err(e) => return s.notify(Tone::Bad, "Cannot plan a move", e.message),
                };
                let options: Vec<(String, String)> = all
                    .iter()
                    .filter(|d| d.can && d.backend != vm.backend)
                    .map(|d| (d.backend.clone(), d.backend.clone()))
                    .collect();
                if options.is_empty() {
                    let why: Vec<String> = all
                        .iter()
                        .filter(|d| !d.can)
                        .map(|d| format!("{}: {}", d.backend, d.reason))
                        .collect();
                    return s.notify(Tone::Info, "There is no other backend to move to", why.join("\n"));
                }
                if let Some(to) = to {
                    return s.plan_move(vm, to);
                }
                let next = vm.clone();
                s.ask(
                    Form::new(
                        format!("Move {} to another backend", vm.name),
                        "Show the plan",
                        move |s, v| {
                            s.plan_move(next.clone(), v["to"].clone());
                            Ok(())
                        },
                    )
                    .field(Field::choice("to", "Backend", options, "")),
                );
            },
        );
    }

    fn plan_move(&mut self, vm: Vm, to: String) {
        let body = json!({"ref": vm.id, "toBackend": to});
        let ask = body.clone();
        self.submit_plan(ask, move |s, plan| {
            let lines = |title: &str, items: Vec<String>| {
                (!items.is_empty()).then(|| format!("{title}\n{}", items.join("\n")))
            };
            let steps = plan
                .steps
                .iter()
                .enumerate()
                .map(|(i, p)| format!("{}. {}: {}", i + 1, p.name, p.detail))
                .collect();
            let refused: Vec<String> = plan
                .refusals
                .iter()
                .map(|r| format!("• {} {}", r.reason, r.remedy).trim_end().to_string())
                .collect();
            let blocked = !refused.is_empty() || !plan.ok;
            let bullets = |v: &[String]| v.iter().map(|w| format!("• {w}")).collect::<Vec<_>>();
            let name = vm.name.clone();
            let mut form = Form::new(
                format!("Move {name} to {to}"),
                if blocked { "Close" } else { "Move" },
                move |s, v| {
                    if blocked {
                        s.form = None;
                        return Ok(());
                    }
                    let mut body = body.clone();
                    body["deleteSource"] = json!(v["delete"] == "true");
                    s.form = None;
                    s.notify(
                        Tone::Info,
                        format!("Moving {name}"),
                        "This takes as long as copying its disk. You can keep working.",
                    );
                    s.submit_then(
                        format!("Move {name}"),
                        move |c| c.call_slow("POST", "/api/move", Some(body)),
                        |_, _| {},
                    );
                    Ok(())
                },
            );
            form.text = [
                lines("This move cannot run:", refused),
                lines("Steps:", steps),
                lines("Settings that do not move:", bullets(&plan.dropped)),
                lines("Warnings:", bullets(&plan.warnings)),
            ]
            .into_iter()
            .flatten()
            .collect();
            if !blocked {
                form = form.field(Field::toggle(
                    "delete",
                    "Delete the original when the copy is complete",
                    false,
                ));
            }
            s.ask(form);
        });
    }

    fn submit_plan(&mut self, body: Value, then: impl FnOnce(&mut State, MovePlan) + Send + 'static) {
        if let Some(f) = &mut self.form {
            f.busy = true;
        }
        self.job(
            move |c| c.call("POST", "/api/move/preflight", Some(body)),
            move |s, r| match r.map(serde_json::from_value::<MovePlan>) {
                Ok(Ok(plan)) => then(s, plan),
                Ok(Err(e)) => s.notify(Tone::Bad, "Cannot read the plan", e.to_string()),
                Err(e) => {
                    s.form = None;
                    s.notify(Tone::Bad, "Cannot plan the move", e.message)
                }
            },
        );
    }

    // ── Snapshots ───────────────────────────────────────────────

    pub fn ask_restore(&mut self, vm: Vm, snap: Snapshot) {
        let path = vm_path(&vm, &format!("/snapshots/{}/restore", escape(&snap.name)));
        self.ask(
            Form::new(format!("Restore {} from {}?", vm.name, snap.name), "Restore", {
                let name = vm.name.clone();
                move |s, _| {
                    s.submit(format!("Restore {name}"), "POST", path.clone(), None);
                    Ok(())
                }
            })
            .text(format!(
                "Everything that changed on {} after {} is lost.",
                vm.name, snap.created
            ))
            .danger(),
        );
    }

    pub fn ask_delete_snapshot(&mut self, vm: Vm, snap: Snapshot) {
        let path = vm_path(&vm, &format!("/snapshots/{}", escape(&snap.name)));
        self.ask(
            Form::new(
                format!("Delete snapshot {}?", snap.name),
                "Delete",
                move |s, _| {
                    s.submit("Delete snapshot", "DELETE", path.clone(), None);
                    Ok(())
                },
            )
            .text(format!("You can no longer restore {} to this point.", vm.name))
            .danger(),
        );
    }

    // ── Containers ──────────────────────────────────────────────

    pub fn ct_act(&mut self, ct: Ct, verb: &'static str) {
        self.menu = None;
        if self.read_only() {
            return self.notify(Tone::Info, "You can look at this server but not change it.", "");
        }
        match verb {
            "Start" => self.change(format!("Start {}", ct.name), "POST", ct_path(&ct, "/start"), None),
            "Stop" => self.ask(
                Form::new(format!("Stop {}?", ct.name), "Stop", {
                    let ct = ct.clone();
                    move |s, _| {
                        s.submit(format!("Stop {}", ct.name), "POST", ct_path(&ct, "/stop"), None);
                        Ok(())
                    }
                })
                .text("Programs in the container end.")
                .danger(),
            ),
            "Resize" => self.ask(
                Form::new(format!("Resize {}", ct.name), "Resize", {
                    let ct = ct.clone();
                    move |s, v| {
                        let body = json!({"cpu": number(&v["cpu"], "Processors")?, "mem": v["mem"]});
                        s.submit(
                            format!("Resize {}", ct.name),
                            "PUT",
                            ct_path(&ct, "/scale"),
                            Some(body),
                        );
                        Ok(())
                    }
                })
                .field(Field::text("cpu", "Processors", &ct.cpu.to_string()).required())
                .field(Field::text("mem", "Memory", &ct.mem).required()),
            ),
            _ => self.ask(
                Form::new(format!("Delete {}?", ct.name), "Delete", {
                    let ct = ct.clone();
                    move |s, _| {
                        if s.screen == Screen::Ct(ct.key()) {
                            s.go(Screen::Containers);
                        }
                        s.submit(format!("Delete {}", ct.name), "DELETE", ct_path(&ct, ""), None);
                        Ok(())
                    }
                })
                .text("The container and its data are removed. You cannot undo this.")
                .confirm(ct.name.clone()),
            ),
        }
    }

    pub fn host_power(&mut self, host: crate::model::Host, action: String) {
        let path = format!(
            "/api/hostpower/{}/{}?id={}",
            escape(&host.plugin),
            escape(&action),
            escape(&host.id)
        );
        if action != "stop" {
            return self.change(format!("Start host {}", host.name), "POST", path, None);
        }
        let on: Vec<String> = self
            .fleet
            .vms
            .iter()
            .filter(|v| v.running && !host.node.is_empty() && v.node == host.node)
            .map(|v| v.name.clone())
            .collect();
        let what = if on.is_empty() {
            "Corral sees no running guests on this host.".to_string()
        } else {
            format!("These guests run on it and lose power: {}.", on.join(", "))
        };
        self.ask(
            Form::new(
                format!("Power off host {}?", host.name),
                "Power off",
                move |s, _| {
                    s.submit(format!("Power off {}", host.name), "POST", path.clone(), None);
                    Ok(())
                },
            )
            .text(what)
            .danger(),
        );
    }

    /// F2 and F3: what a double-click or Enter opens.
    pub fn open_guest(&mut self, key: &str) {
        let Some(vm) = self.vm(key).cloned() else { return };
        let tab = if vm.is_template || !vm.running {
            0 // A stopped guest is never started by a double-click. Its page has a Start button.
        } else if vm.capabilities.vnc {
            1
        } else if vm.capabilities.tty {
            2
        } else if vm.capabilities.rdp {
            REMOTE_TAB
        } else {
            0
        };
        debug_assert!(tab < VM_TABS.len());
        self.open_tab(key, tab);
    }
}

/// The names in a question about several guests. One name is in the title.
fn names(vms: &[Vm]) -> Vec<String> {
    if vms.len() < 2 {
        return Vec::new();
    }
    let shown: Vec<&str> = vms.iter().take(12).map(|v| v.name.as_str()).collect();
    let more = vms.len().saturating_sub(12);
    let more = if more > 0 {
        format!(" and {more} more")
    } else {
        String::new()
    };
    vec![format!("{}{more}", shown.join(", "))]
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use crate::config::Config;

    pub fn state() -> State {
        let mut s = State::new(None, Config::default());
        s.fleet.vms = serde_json::from_value(json!([
            {"name": "web", "backend": "kubevirt", "status": "● Running", "ready": true, "running": true,
             "capabilities": {"start": true, "stop": true, "delete": true, "vnc": true, "tty": true}},
            {"name": "db", "backend": "kubevirt", "status": "○ Stopped",
             "capabilities": {"start": true, "stop": true, "delete": true, "vnc": true}},
            {"name": "gold", "backend": "kubevirt", "status": "○ Stopped", "isTemplate": true,
             "capabilities": {"start": true, "delete": true, "vnc": true}},
        ]))
        .unwrap();
        s
    }

    pub fn key(s: &State, name: &str) -> String {
        s.fleet.vms.iter().find(|v| v.name == name).unwrap().key()
    }

    #[test]
    fn stop_asks_and_names_the_guest() {
        let mut s = state();
        let k = key(&s, "web");
        s.act(Act::Stop, &[k]);
        let f = s.form.as_ref().unwrap();
        assert!(f.title.contains("web") && f.danger && f.confirm.is_none());
    }

    #[test]
    fn start_does_not_ask() {
        let mut s = state();
        let k = key(&s, "db");
        s.act(Act::Start, &[k]);
        assert!(s.form.is_none());
    }

    #[test]
    fn delete_needs_the_name_or_the_count() {
        let mut s = state();
        let (a, b) = (key(&s, "web"), key(&s, "db"));
        s.act(Act::Delete, std::slice::from_ref(&a));
        assert_eq!(s.form.as_ref().unwrap().confirm.as_ref().unwrap().0, "web");
        s.act(Act::Delete, &[a, b]);
        let f = s.form.as_ref().unwrap();
        assert_eq!(f.confirm.as_ref().unwrap().0, "2");
        assert_eq!(f.text[0], "web, db");
        s.send_form();
        assert!(s.form.is_some(), "nothing happens before the count is typed");
    }

    #[test]
    fn a_bulk_action_leaves_out_guests_that_it_does_not_fit() {
        let mut s = state();
        let keys = [key(&s, "web"), key(&s, "db"), key(&s, "gold")];
        s.act(Act::Stop, &keys);
        assert!(s.form.as_ref().unwrap().title.contains("web"));
    }

    #[test]
    fn a_double_click_never_starts_a_guest() {
        let mut s = state();
        for (name, tab) in [("web", 1), ("db", 0), ("gold", 0)] {
            let k = key(&s, name);
            s.open_guest(&k);
            assert_eq!((s.screen.clone(), s.vm_tab), (Screen::Vm(k), tab), "{name}");
        }
        assert!(s.notices.is_empty());
    }

    #[test]
    fn a_reader_cannot_change_anything() {
        let mut s = state();
        s.who.enforced = true;
        let k = key(&s, "web");
        for act in [Act::Stop, Act::Delete, Act::Restart, Act::Pause] {
            s.act(act, std::slice::from_ref(&k));
            assert!(s.form.is_none(), "{act:?}");
        }
        let vm = s.vm(&k).unwrap();
        assert!(Act::Console.blocked(&s, vm).is_none());
    }

    #[test]
    fn names_that_kubernetes_accepts() {
        assert!(check_name("web-1").is_ok());
        for bad in ["", "-a", "a-", "Web", "a.b", &"a".repeat(64)] {
            assert!(check_name(bad).is_err(), "{bad}");
        }
    }
}

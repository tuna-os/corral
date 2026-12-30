//! The right-click menus of everything that is not a guest.

use super::*;
use crate::api::{Claim, escape, vdi_path};
use crate::form::Form;
use crate::model::Host;
use crate::state::{Taking, Target, Tone};
use rune_kit::{Menu, MenuItem};
use std::rc::Rc;
use std::time::Duration;

pub struct Item {
    pub label: String,
    pub danger: bool,
    pub off: bool,
    pub run: Rc<dyn Fn(&mut State)>,
}

fn item(label: &str, off: bool, run: impl Fn(&mut State) + 'static) -> Item {
    Item {
        label: label.into(),
        danger: false,
        off,
        run: Rc::new(run),
    }
}

fn danger(label: &str, off: bool, run: impl Fn(&mut State) + 'static) -> Item {
    Item {
        danger: true,
        ..item(label, off, run)
    }
}

/// Start, stop and restart for every guest of a group.
fn all_of(s: &State, vms: Vec<Vm>, acts: &[Act]) -> Vec<Item> {
    let keys: Vec<String> = vms.iter().map(Vm::key).collect();
    acts.iter()
        .map(|act| {
            let (act, keys) = (*act, keys.clone());
            let off = s.read_only() || !vms.iter().any(|v| act.applies(v));
            item(&format!("{} all", act.label()), off, move |s| s.act(act, &keys))
        })
        .collect()
}

fn power(s: &State, h: &Host) -> Vec<Item> {
    h.actions
        .iter()
        .map(|a| {
            let (host, action) = (h.clone(), a.clone());
            let label = if a == "stop" { "Power off…" } else { "Power on" };
            item(label, s.read_only(), move |s| {
                s.host_power(host.clone(), action.clone())
            })
        })
        .collect()
}

/// The menu's title and what is in it. `None` stands for a line between groups.
pub fn target_items(s: &State, t: &Target) -> (String, Vec<Option<Item>>) {
    let ro = s.read_only();
    let mut out: Vec<Option<Item>> = Vec::new();
    let title = match t {
        Target::Ct(key) => {
            let Some(ct) = s.ct(key) else {
                return Default::default();
            };
            let (open, shell) = (key.clone(), key.clone());
            out.push(Some(item("Details", false, move |s| {
                s.go(Screen::Ct(open.clone()))
            })));
            out.push(Some(item("Terminal", !ct.running(), move |s| {
                s.go(Screen::Ct(shell.clone()));
                s.set_tab(1);
            })));
            out.push(None);
            let verbs = [if ct.running() { "Stop" } else { "Start" }, "Resize", "Delete"];
            for verb in verbs {
                let c = ct.clone();
                let run = move |s: &mut State| s.ct_act(c.clone(), verb);
                out.push(Some(if verb == "Delete" {
                    danger("Delete…", ro, run)
                } else {
                    item(verb, ro, run)
                }));
            }
            ct.name.clone()
        }
        Target::Node(name) => {
            let to = name.clone();
            out.push(Some(item("Details", false, move |s| {
                s.go(Screen::Node(to.clone()))
            })));
            if let Some(h) = s.fleet.hosts.iter().find(|h| h.node == *name) {
                out.push(None);
                out.extend(power(s, h).into_iter().map(Some));
            }
            name.clone()
        }
        Target::Host(name) => {
            let Some(h) = s.fleet.hosts.iter().find(|h| h.name == *name) else {
                return Default::default();
            };
            out.push(Some(item("Host power", false, |s| s.go(Screen::Hosts))));
            out.extend(power(s, h).into_iter().map(Some));
            name.clone()
        }
        Target::Namespace(ns) => {
            let to = ns.clone();
            out.push(Some(item("Details", false, move |s| {
                s.go(Screen::Namespace(to.clone()))
            })));
            out.push(None);
            let vms = s
                .fleet
                .vms
                .iter()
                .filter(|v| v.namespace == *ns)
                .cloned()
                .collect();
            out.extend(all_of(s, vms, &[Act::Start, Act::Stop]).into_iter().map(Some));
            if ns.is_empty() {
                "No namespace".into()
            } else {
                ns.clone()
            }
        }
        Target::Pool(path) => {
            let member = |v: &&Vm| {
                s.fleet
                    .folders
                    .iter()
                    .any(|f| f.path == *path && f.members.iter().any(|m| m.id == v.id))
            };
            let vms = s.fleet.vms.iter().filter(member).cloned().collect();
            out.extend(
                all_of(s, vms, &[Act::Start, Act::Stop, Act::Restart])
                    .into_iter()
                    .map(Some),
            );
            out.push(None);
            let (inside, from, gone) = (path.clone(), path.clone(), path.clone());
            out.push(Some(item("New pool inside…", ro, move |s| {
                s.ask_pool_in(&inside)
            })));
            out.push(Some(item("Rename…", ro, move |s| {
                s.ask_pool_name(Some(from.clone()))
            })));
            out.push(Some(danger("Delete pool…", ro, move |s| {
                s.ask_remove(
                    format!("Delete pool {gone}?"),
                    "The guests in it stay, without a pool.",
                    format!("/api/folders?path={}", escape(&gone)),
                )
            })));
            path.clone()
        }
        Target::NoPool => {
            out.push(Some(item("New pool…", ro, |s| s.ask_pool_name(None))));
            "Not in a pool".into()
        }
        Target::Volume(v) => {
            // Only KubeVirt can start a guest from a disk that is in the cluster.
            let ready = v.phase == "Succeeded" && s.contexts.iter().any(|c| c.backend == "kubevirt");
            let (disk, gone) = (v.path(), v.clone());
            out.push(Some(item("New VM from this disk…", ro || !ready, move |s| {
                s.ask_create_from("pvc", &disk)
            })));
            out.push(Some(danger("Delete…", ro, move |s| {
                s.ask_remove(
                    format!("Delete volume {}?", gone.name),
                    "The volume and its data are removed. You cannot undo this.",
                    format!(
                        "/api/datavolumes/{}/{}",
                        escape(&gone.namespace),
                        escape(&gone.name)
                    ),
                )
            })));
            v.name.clone()
        }
        Target::Image(name) => {
            let (from, gone) = (name.clone(), name.clone());
            out.push(Some(item("New VM from this image…", ro, move |s| {
                s.ask_create_from("image", &from)
            })));
            if s.lists.images.iter().any(|i| i.name == *name && i.custom) {
                out.push(Some(danger("Delete from the catalog…", ro, move |s| {
                    s.ask_remove(
                        format!("Delete {gone} from the catalog?"),
                        "Guests that were made from it stay.",
                        format!("/api/sources/{}", escape(&gone)),
                    )
                })));
            }
            name.clone()
        }
        Target::Desktop(id) => {
            let Some(d) = s.lists.desktops.iter().find(|d| d.id == *id).cloned() else {
                return Default::default();
            };
            let (start, back) = (d.clone(), d.clone());
            if d.can_connect() {
                let guest = s
                    .fleet
                    .vms
                    .iter()
                    .find(|v| v.name == d.member && v.namespace == d.namespace)
                    .map(Vm::key);
                out.push(Some(item("Connect", guest.is_none(), move |s| {
                    if let Some(key) = &guest {
                        s.open_guest(key);
                    }
                })));
            } else if d.can_start() {
                out.push(Some(item("Start", false, move |s| s.start_desktop(&start))));
            }
            if d.asks_to_update() {
                let update = d.clone();
                out.push(Some(item("Restart and update…", false, move |s| {
                    s.ask_update(&update)
                })));
            }
            if d.can_release() {
                out.push(Some(danger("Give back…", false, move |s| s.ask_release(&back))));
            }
            d.member
        }
        Target::VdiPool(id) => {
            let Some(p) = s.lists.vdi_pools.iter().flatten().find(|p| p.id == *id) else {
                return Default::default();
            };
            let waits = s.taking.as_ref().is_some_and(|t| t.pool == *id);
            let pool = p.clone();
            out.push(Some(item("Take a desktop", waits || !p.can_claim(), move |s| {
                s.take_desktop(&pool)
            })));
            p.name.clone()
        }
    };
    (title, out)
}

pub fn build(s: &State, k: &Kit, t: &Target, at: rune::PointerPress, layer: &mut Vec<El>) {
    let (title, items) = target_items(s, t);
    if items.is_empty() {
        return;
    }
    let mut menu = Menu::new("target-menu")
        .at(at.x, at.y)
        .open(true)
        .label(title.clone())
        .on_close(|s: &mut State| s.target = None)
        .group_label(title);
    for i in items {
        menu = match i {
            None => menu.separator(),
            Some(i) => {
                let run = i.run.clone();
                menu.item(
                    MenuItem::new(i.label.clone())
                        .key(format!("target-{}", i.label))
                        .danger(i.danger)
                        .disabled(i.off)
                        .on_select(move |s: &mut State| {
                            s.target = None;
                            run(s);
                        }),
                )
            }
        };
    }
    menu.build_overlay(k, layer);
}

/// Gives an element the menu of what it stands for.
pub fn target_handler(e: El, t: Target) -> El {
    e.on_secondary_press(move |s: &mut State, at, _| {
        s.menu = None;
        s.target = Some((t.clone(), at));
    })
}

impl State {
    /// Asks a pool for a desktop. While the pool makes one, it asks again.
    pub fn take_desktop(&mut self, p: &crate::model::VdiPool) {
        let ticket = self.id();
        self.taking = Some(Taking {
            ticket,
            pool: p.id.clone(),
            name: p.name.clone(),
            says: None,
        });
        self.ask_vdi_pool(ticket);
    }

    /// Asks the pool, if the person still waits for its desktop.
    fn ask_vdi_pool(&mut self, ticket: u64) {
        let Some(t) = self.taking.as_ref().filter(|t| t.ticket == ticket) else {
            return;
        };
        let pool = t.pool.clone();
        self.job(move |c| c.claim(&pool), move |s, r| s.pool_answered(ticket, r));
    }

    pub fn pool_answered(&mut self, ticket: u64, answer: crate::api::Result<Claim>) {
        let ours = self.taking.as_mut().filter(|t| t.ticket == ticket);
        let wait = match (answer, ours) {
            (Ok(Claim::Making(says, wait)), Some(t)) => {
                t.says = Some(says);
                wait
            }
            // They stopped waiting.
            (Ok(Claim::Making(..)), None) => return,
            // While they wait, a server that restarts is no reason to give up.
            (Err(e), Some(t)) if e.status == 0 && t.says.is_some() => Duration::from_secs(5),
            (answer, ours) => {
                let name = ours.map(|t| t.name.clone());
                if name.is_some() {
                    self.taking = None;
                }
                let name = name.unwrap_or("the pool".into());
                match answer {
                    Err(e) => self.notify(Tone::Bad, format!("Desktop from {name} failed"), e.message),
                    Ok(Claim::Desktop(d)) if !d.start_error.is_empty() => {
                        self.notify(Tone::Bad, format!("{} did not start", d.member), d.start_error)
                    }
                    Ok(_) => self.notify(Tone::Good, "You have a desktop", ""),
                }
                self.refresh();
                return self.load();
            }
        };
        // Without a window, nothing runs later.
        if self.handle.is_some() {
            self.after(wait, move |s| s.ask_vdi_pool(ticket));
        }
    }

    pub fn start_desktop(&mut self, d: &crate::model::VdiDesktop) {
        let path = vdi_path("desktops", &d.id, "start");
        self.change(format!("Start {}", d.member), "POST", path, None);
    }

    pub fn ask_update(&mut self, d: &crate::model::VdiDesktop) {
        let path = vdi_path("desktops", &d.id, "update");
        self.ask(
            Form::new(
                format!("Update {}?", d.member),
                "Restart and update",
                move |s, _| {
                    s.submit("Update desktop", "POST", path.clone(), None);
                    Ok(())
                },
            )
            .text(d.update_text()),
        );
    }

    pub fn ask_release(&mut self, d: &crate::model::VdiDesktop) {
        let path = vdi_path("desktops", &d.id, "release");
        self.ask(
            Form::new(format!("Give back {}?", d.member), "Give back", move |s, _| {
                s.submit("Give back desktop", "POST", path.clone(), None);
                Ok(())
            })
            .text(d.release_text())
            .danger(),
        );
    }
}

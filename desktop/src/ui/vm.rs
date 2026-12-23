//! One guest's page.

use super::*;
use rune_kit::{Menu, MenuItem, SegmentedControl};
use serde_json::Value;

pub fn view(s: &State, k: &Kit, key: &str, layer: &mut Vec<El>) -> El {
    let Some(vm) = s.vm(key) else {
        return page().child(muted(
            k,
            if s.loaded {
                "This guest is gone."
            } else {
                "Loading…"
            },
        ));
    };
    let first = [
        Act::Start,
        Act::Resume,
        Act::Pause,
        Act::Restart,
        Act::Stop,
        Act::Snapshot,
    ];
    let mut head = row()
        .w_full()
        .gap(8.0)
        .items_center()
        .flex_wrap()
        .child(
            text(&*vm.name)
                .font(k.ty.body_medium)
                .color(k.c.text_base)
                .selectable(true),
        )
        .child(status(k, vm))
        .child(el().grow(1.0));
    for act in first.into_iter().filter(|a| a.applies(vm)) {
        head = head.child(act_button(s, k, vm, act));
    }
    let mut menu = Menu::new("more-menu")
        .open(s.more)
        .on_close(|s: &mut State| s.more = false)
        .trigger(small(k, "More", "more", |s, _| s.more = !s.more));
    for act in Act::ALL
        .into_iter()
        .filter(|a| !first.contains(a) && *a != Act::Open && a.applies(vm))
    {
        if act == Act::Delete {
            menu = menu.separator();
        }
        menu = menu.item(menu_item(s, act, vm, vec![vm.key()]));
    }
    head = head.child(menu.build(k, layer));

    let tabs: Vec<usize> = (0..VM_TABS.len())
        .filter(|i| *i != REMOTE_TAB || vm.capabilities.rdp)
        .collect();
    let names: Vec<&str> = tabs.iter().map(|i| VM_TABS[*i]).collect();
    let at = tabs.iter().position(|i| *i == s.vm_tab);
    let tabs = SegmentedControl::new(&names, at)
        .as_tabs()
        .fit()
        .label("Guest pages")
        .on_pick(move |s: &mut State, i, _: &mut Tx| s.set_tab(tabs[i]))
        .build(k)
        .key("vm-tabs");
    let bar = col().w_full().px(20.0).py(12.0).gap(12.0).child(head).child(tabs);
    let body = match VM_TABS[s.vm_tab] {
        "Console" | "Terminal" | "RDP" => {
            return col()
                .w_full()
                .h_full()
                .min_h(0.0)
                .child(bar)
                .child(console::tab(s, k, vm, layer));
        }
        "Summary" => summary(s, k, vm),
        _ if !vm.is_kubevirt() && VM_TABS[s.vm_tab] != "Snapshots" => {
            muted(k, format!("The {} backend does not offer this page.", vm.backend))
        }
        "Hardware" => hardware(s, k, vm),
        "Options" => options(s, k, vm),
        "Snapshots" => snapshots(s, k, vm),
        _ => definition(s, k),
    };
    let mut content = page().py(4.0);
    if let Some(e) = &s.detail.error {
        content = content.child(super::pages::failure(k, e));
    }
    col()
        .w_full()
        .h_full()
        .min_h(0.0)
        .child(bar)
        .child(scroller("vm-scroll", content.child(body)))
}

pub fn menu_item(s: &State, act: Act, vm: &Vm, keys: Vec<String>) -> MenuItem {
    let blocked = if keys.len() == 1 { act.blocked(s, vm) } else { None };
    let mut item = MenuItem::new(act.label())
        .shortcut(match act {
            Act::Console => "c",
            Act::Window => "w",
            Act::Start | Act::Stop => "s",
            _ => "",
        })
        .key(format!("menu-{act:?}"))
        .danger(act == Act::Delete)
        .aria_disabled(blocked.is_some())
        .on_select(move |s: &mut State| s.act(act, &keys));
    if let Some(why) = blocked {
        item = item.help(why);
    }
    item
}

fn summary(s: &State, k: &Kit, vm: &Vm) -> El {
    let mut facts = col()
        .w_full()
        .gap(6.0)
        .child(fact(k, "Status", vm.status_text()))
        .child(fact(
            k,
            "Backend",
            if vm.context.is_empty() {
                vm.backend.clone()
            } else {
                format!("{} ({})", vm.backend, vm.context)
            },
        ))
        .child(fact(k, "Namespace", &*vm.namespace))
        .child(fact(k, "Node", &*vm.node))
        .child(fact(k, "Address", &*vm.ip))
        .child(fact(k, "Processors", vm.cpu.to_string()))
        .child(fact(k, "Memory", &*vm.mem))
        .child(fact(k, "Disk", &*vm.disk))
        .child(fact(k, "Tags", vm.tags.join(", ")));
    if vm.ephemeral {
        facts = facts.child(fact(
            k,
            "Temporary guest",
            format!("Removed at {}", vm.expires_at),
        ));
    }
    for (name, at) in &vm.endpoints {
        facts = facts.child(fact(k, &name.to_uppercase(), &**at));
    }
    if vm.capabilities.rdp && vm.running {
        let port = match s.detail.rdp {
            Some(true) => "The guest answers on its Remote Desktop port.",
            Some(false) => {
                "The guest does not answer on its Remote Desktop port. Turn Remote Desktop on inside the guest."
            }
            None => "",
        };
        if !port.is_empty() {
            facts = facts.child(muted(k, port));
        }
    }
    let mut out = col().w_full().gap(16.0);
    if vm.state() == Power::Off && !vm.is_template {
        out = out.child(muted(k, "This guest is off. Start it to use its console."));
    }
    out = out.child(card(k, "Details", facts));
    if vm.capabilities.metrics && vm.running {
        out = out.child(card(k, "Use", usage(s, k, &s.detail.history)));
    }
    if let Some(os) = s
        .detail
        .guest
        .as_ref()
        .and_then(|g| g.get("os"))
        .filter(|o| o.is_object())
    {
        let get = |f: &str| os.get(f).and_then(Value::as_str).unwrap_or_default().to_string();
        out = out.child(card(
            k,
            "Inside the guest",
            col()
                .w_full()
                .gap(6.0)
                .child(fact(k, "System", get("prettyName")))
                .child(fact(k, "Kernel", get("kernelRelease")))
                .child(fact(k, "Host name", get("hostname"))),
        ));
    }
    let disks = s
        .detail
        .guest
        .as_ref()
        .map(|g| list(at(g, "/filesystems")))
        .unwrap_or_default();
    if !disks.is_empty() {
        out = out.child(card(
            k,
            "File systems",
            col().w_full().gap(8.0).children(disks.iter().map(|d| {
                let name = [&d["mountPoint"], &d["name"]]
                    .into_iter()
                    .map(word)
                    .find(|n| !n.is_empty())
                    .unwrap_or_default();
                let size = |key: &str| d[key].as_f64().unwrap_or(0.0);
                let (used, total) = (size("usedBytes"), size("totalBytes"));
                let part = if total > 0.0 {
                    format!(", {:.0}%", used / total * 100.0)
                } else {
                    String::new()
                };
                fact(
                    k,
                    &name,
                    format!(
                        "{} of {}{part}  {}",
                        bytes(used),
                        bytes(total),
                        word(&d["fileSystemType"])
                    ),
                )
            })),
        ));
    }
    if !s.detail.events.is_empty() {
        let mut list = col().w_full().gap(6.0);
        for e in s.detail.events.iter().take(30) {
            list = list.child(super::dock::event(k, e));
        }
        out = out.child(card(k, "Events", list));
    }
    out
}

fn at<'a>(v: &'a Value, path: &str) -> &'a Value {
    v.pointer(path).unwrap_or(&Value::Null)
}

fn list(v: &Value) -> &[Value] {
    v.as_array().map_or(&[], Vec::as_slice)
}

fn word(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        Value::Null => String::new(),
        v => v.to_string(),
    }
}

const DOMAIN: &str = "/spec/template/spec/domain";

fn hard_button(k: &Kit, s: &State, vm: &Vm, label: &str, what: &'static str, item: String) -> El {
    let vm = vm.clone();
    Button::new(label)
        .control_size(ControlSize::Small)
        .disabled(s.read_only())
        .on_press({
            let item = item.clone();
            move |s: &mut State| s.ask_hardware(vm.clone(), what, item.clone())
        })
        .build(k)
        .key(format!("hw-{what}-{item}"))
}

fn hardware(s: &State, k: &Kit, vm: &Vm) -> El {
    let Some(spec) = &s.detail.spec else {
        return muted(k, "Loading…");
    };
    let domain = at(spec, DOMAIN);
    let volumes = list(at(spec, "/spec/template/spec/volumes"));
    let mut disks = col().w_full().gap(8.0);
    for d in list(at(domain, "/devices/disks")) {
        let name = word(&d["name"]);
        let volume = volumes
            .iter()
            .find(|v| v["name"] == d["name"])
            .unwrap_or(&Value::Null);
        let claim = ["/persistentVolumeClaim/claimName", "/dataVolume/name"]
            .iter()
            .map(|p| word(at(volume, p)))
            .find(|c| !c.is_empty());
        let what = claim.clone().unwrap_or_else(|| {
            volume
                .as_object()
                .and_then(|o| o.keys().find(|k| *k != "name"))
                .cloned()
                .unwrap_or_default()
        });
        let mut r = row()
            .w_full()
            .gap(8.0)
            .items_center()
            .child(fact(k, &name, what).grow(1.0));
        if let Some(claim) = claim.filter(|_| s.caps.can_expand) {
            r = r.child(hard_button(k, s, vm, "Expand", "expand", claim));
        }
        if name.contains("-hp-") {
            r = r.child(hard_button(k, s, vm, "Detach", "detach", name));
        }
        disks = disks.child(r);
    }
    let mut nets = col().w_full().gap(8.0);
    let networks = list(at(spec, "/spec/template/spec/networks"));
    for i in list(at(domain, "/devices/interfaces")) {
        let net = networks
            .iter()
            .find(|n| n["name"] == i["name"])
            .unwrap_or(&Value::Null);
        let to = word(at(net, "/multus/networkName"));
        nets = nets.child(fact(
            k,
            &word(&i["name"]),
            if to.is_empty() { "Pod network".into() } else { to },
        ));
    }
    let mut gpus = col().w_full().gap(8.0);
    for g in list(at(domain, "/devices/gpus"))
        .iter()
        .chain(list(at(domain, "/devices/hostDevices")))
    {
        let name = word(&g["name"]);
        let r = row()
            .w_full()
            .gap(8.0)
            .items_center()
            .child(fact(k, &name, word(&g["deviceName"])).grow(1.0));
        gpus = gpus.child(r.child(hard_button(k, s, vm, "Remove", "remove-gpu", name)));
    }
    let cpu = at(domain, "/cpu");
    col()
        .w_full()
        .gap(16.0)
        .child(card(
            k,
            "Processors and memory",
            col()
                .w_full()
                .gap(8.0)
                .child(fact(
                    k,
                    "Processors",
                    format!(
                        "{} ({} sockets, {} cores, {} threads)",
                        vm.cpu,
                        word(&cpu["sockets"]),
                        word(&cpu["cores"]),
                        word(&cpu["threads"])
                    ),
                ))
                .child(fact(k, "Memory", word(at(domain, "/memory/guest"))))
                .child(row().child(act_button(s, k, vm, Act::Resize))),
        ))
        .child(card(
            k,
            "Disks",
            disks.child(row().child(hard_button(k, s, vm, "Add disk", "disk", String::new()))),
        ))
        .child(card(
            k,
            "Networks",
            nets.child(row().child(hard_button(k, s, vm, "Add network", "nic", String::new()))),
        ))
        .child(card(
            k,
            "Devices",
            gpus.child(row().child(hard_button(k, s, vm, "Add device", "gpu", String::new()))),
        ))
}

fn options(s: &State, k: &Kit, vm: &Vm) -> El {
    let Some(spec) = &s.detail.spec else {
        return muted(k, "Loading…");
    };
    let line = |label: &str, value: String, what: &'static str, now: String| {
        let vm = vm.clone();
        row()
            .w_full()
            .gap(8.0)
            .items_center()
            .child(fact(k, label, value).grow(1.0))
            .child(
                Button::new("Change")
                    .control_size(ControlSize::Small)
                    .disabled(s.read_only())
                    .on_press(move |s: &mut State| s.ask_option(vm.clone(), what, now.clone()))
                    .build(k)
                    .label(format!("Change {label}"))
                    .key(format!("opt-{what}")),
            )
    };
    let run = word(at(spec, "/spec/runStrategy"));
    let run = if run.is_empty() {
        if spec["spec"]["running"] == true {
            "Always".into()
        } else {
            "Manual".to_string()
        }
    } else {
        run
    };
    let uefi = at(spec, &format!("{DOMAIN}/firmware/bootloader/efi")).is_object();
    let firmware = if uefi { "uefi" } else { "bios" };
    let mut order: Vec<(u64, String)> = ["disks", "interfaces"]
        .iter()
        .flat_map(|d| list(at(spec, &format!("{DOMAIN}/devices/{d}"))))
        .filter_map(|d| Some((d["bootOrder"].as_u64()?, word(&d["name"]))))
        .collect();
    order.sort();
    let order = order.into_iter().map(|o| o.1).collect::<Vec<_>>().join(", ");
    let p = &s.detail.power_schedule;
    let schedule = match (p.start.as_str(), p.stop.as_str()) {
        ("", "") => "None".to_string(),
        (a, b) => format!(
            "Start: {}  Stop: {}",
            if a.is_empty() { "–" } else { a },
            if b.is_empty() { "–" } else { b }
        ),
    };
    card(
        k,
        "Options",
        col()
            .w_full()
            .gap(12.0)
            .child(line("Run policy", run.clone(), "run", run))
            .child(line(
                "Firmware",
                firmware.to_uppercase(),
                "firmware",
                firmware.into(),
            ))
            .child(fact(
                k,
                "Machine type",
                word(at(spec, &format!("{DOMAIN}/machine/type"))),
            ))
            .child(line(
                "Boot order",
                if order.is_empty() {
                    "Not set".into()
                } else {
                    order.clone()
                },
                "boot",
                order,
            ))
            .child(line(
                "Power schedule",
                schedule,
                "power",
                format!("{}\n{}", p.start, p.stop),
            )),
    )
}

fn snapshots(s: &State, k: &Kit, vm: &Vm) -> El {
    if !vm.capabilities.snapshots {
        return muted(k, "This backend does not support snapshots.");
    }
    let Some(snaps) = &s.detail.snapshots else {
        return muted(k, "Loading…");
    };
    let mut rows = col().w_full().gap(8.0);
    if snaps.is_empty() {
        rows = rows.child(muted(k, "There are no snapshots."));
    }
    for snap in snaps {
        let state = if snap.ready {
            snap.created.clone()
        } else {
            format!("{} (not ready)", snap.created)
        };
        let button = |label: &str, off: bool, f: fn(&mut State, Vm, crate::model::Snapshot)| {
            let (vm, snap) = (vm.clone(), snap.clone());
            Button::new(label)
                .control_size(ControlSize::Small)
                .disabled(off || s.read_only())
                .on_press(move |s: &mut State| f(s, vm.clone(), snap.clone()))
                .build(k)
        };
        rows = rows.child(
            row()
                .w_full()
                .gap(8.0)
                .items_center()
                .child(fact(k, &snap.name, format!("{state} {}", snap.consistency)).grow(1.0))
                .child(
                    button("Restore", !snap.ready, State::ask_restore).key(format!("restore-{}", snap.name)),
                )
                .child(
                    button("Delete", false, State::ask_delete_snapshot).key(format!("delete-{}", snap.name)),
                ),
        );
    }
    let mut out = col().w_full().gap(16.0).child(card(
        k,
        "Snapshots",
        rows.child(row().child(act_button(s, k, vm, Act::Snapshot).key("snap-now"))),
    ));
    if vm.is_kubevirt() {
        let sched = &s.detail.snap_schedule;
        let v = vm.clone();
        out = out.child(card(
            k,
            "Automatic snapshots",
            row()
                .w_full()
                .gap(8.0)
                .items_center()
                .child(
                    fact(
                        k,
                        "Schedule",
                        if sched.schedule.is_empty() {
                            "None"
                        } else {
                            &sched.schedule
                        },
                    )
                    .grow(1.0),
                )
                .child(
                    Button::new("Change")
                        .control_size(ControlSize::Small)
                        .disabled(s.read_only())
                        .on_press(move |s: &mut State| s.ask_option(v.clone(), "snaps", String::new()))
                        .build(k)
                        .key("snap-schedule"),
                ),
        ));
    }
    out
}

fn definition(s: &State, k: &Kit) -> El {
    let Some(spec) = &s.detail.spec else {
        return muted(k, "Loading…");
    };
    let json = serde_json::to_string_pretty(spec).unwrap_or_default();
    let copy = json.clone();
    col()
        .w_full()
        .gap(12.0)
        .child(row().child(small(k, "Copy", "copy-definition", move |_, tx| tx.copy(&*copy))))
        .child(
            text(json)
                .font(k.ty.mono)
                .color(k.c.text_base)
                .wrap()
                .selectable(true),
        )
}

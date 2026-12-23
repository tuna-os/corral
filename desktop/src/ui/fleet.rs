//! Where guests are: the topology, one node and one namespace.

use super::*;
use crate::model::{Ct, Group};
use crate::state::Target;

/// A machine on the topology page, and the guests that are on it.
struct Place<'a> {
    name: String,
    node: Option<&'a crate::model::Node>,
    vms: Vec<&'a Vm>,
}

fn places(s: &State) -> Vec<Place<'_>> {
    let f = &s.fleet;
    let guests: Vec<&Vm> = f.vms.iter().filter(|v| !v.is_template).collect();
    let on = |name: &str| {
        guests
            .iter()
            .copied()
            .filter(|v| v.place() == name)
            .collect::<Vec<_>>()
    };
    // Every node of the cluster shows, also an empty one: it can take guests.
    let mut out: Vec<Place> = f
        .nodes
        .iter()
        .map(|n| Place {
            name: n.name.clone(),
            node: Some(n),
            vms: on(&n.name),
        })
        .collect();
    let mut others: Vec<&str> = guests.iter().map(|v| v.place()).collect();
    others.retain(|p| !p.is_empty() && !f.nodes.iter().any(|n| n.name == *p));
    others.sort();
    others.dedup();
    out.extend(others.into_iter().map(|p| Place {
        name: p.into(),
        node: None,
        vms: on(p),
    }));
    let rest = on("");
    if !rest.is_empty() {
        out.push(Place {
            name: String::new(),
            node: None,
            vms: rest,
        });
    }
    out
}

pub fn topology(s: &State, k: &Kit) -> El {
    if !s.loaded {
        return page().child(muted(k, "Loading…"));
    }
    let legend = row()
        .gap(16.0)
        .flex_wrap()
        .children(Group::ALL.map(|(_, label, g)| {
            row()
                .gap(6.0)
                .items_center()
                .child(el().size(8.0, 8.0).radius(2.0).fill(dash::group_color(k, g)))
                .child(text(label).font(k.ty.small).color(k.c.text_muted))
        }));
    let cards = places(s).into_iter().map(|p| {
        let on: Vec<&&Vm> = p.vms.iter().filter(|v| v.running).collect();
        let cpu: u32 = on.iter().map(|v| v.cpu).sum();
        let mem = on
            .iter()
            .map(|v| crate::state::quantity(&v.mem))
            .fold(0.0, |a, b| a + b);
        let about = if p.vms.is_empty() {
            "No guests".into()
        } else {
            let s = if p.vms.len() == 1 { "" } else { "s" };
            format!(
                "{} guest{s}, {} running, {cpu} vCPU, {}",
                p.vms.len(),
                on.len(),
                bytes(mem)
            )
        };
        let label = if p.name.is_empty() {
            "Not on a node"
        } else {
            &p.name
        };
        let mut head = row().w_full().gap(8.0).items_center();
        let mut name = text(label.to_string())
            .font(k.ty.ui_medium)
            .color(k.c.text_base)
            .role("heading");
        if let Some(n) = p.node {
            let to = n.name.clone();
            let mark = if n.ready {
                k.c.success.icon
            } else {
                k.c.danger.icon
            };
            head = head.child(el().size(8.0, 8.0).radius(4.0).fill(mark));
            name = name
                .focusable(true)
                .label(format!(
                    "{}, {}",
                    n.name,
                    if n.ready { "ready" } else { "not ready" }
                ))
                .on_press(move |s: &mut State| s.go(Screen::Node(to.clone())))
                .key(format!("topo-name-{}", n.name));
        }
        head = head.child(name).child(el().grow(1.0));
        if let Some(n) = p.node.filter(|n| !n.roles.is_empty()) {
            head = head.child(text(&*n.roles).font(k.ty.small).color(k.c.text_faint).truncate());
        }
        if let Some(h) = s
            .fleet
            .hosts
            .iter()
            .find(|h| !p.name.is_empty() && (h.node == p.name || h.name == p.name))
        {
            head = head.child(
                Badge::new(format!("Power: {}", h.state))
                    .variant(BadgeVariant::Neutral)
                    .build(k),
            );
        }
        let tiles = p.vms.iter().map(|vm| tile(s, k, vm));
        let mut c = col()
            .key(format!("topo-{label}"))
            .w(340.0)
            .grow(1.0)
            .padding(14.0)
            .gap(10.0)
            .radius(8.0)
            .border(1.0, k.c.border_muted)
            .child(head)
            .child(muted(k, about))
            .child(row().w_full().gap(6.0).flex_wrap().children(tiles));
        if let Some(n) = p.node {
            c = target_handler(c, Target::Node(n.name.clone()));
            if n.ready && !s.read_only() {
                c = node_target(c, n.name.clone());
            }
        }
        c
    });
    scroller(
        "topology",
        page()
            .child(muted(
                k,
                "Drag a guest to another node to migrate it. A double-click opens its console.",
            ))
            .child(legend)
            .child(row().w_full().gap(12.0).flex_wrap().children(cards)),
    )
}

fn tile(s: &State, k: &Kit, vm: &Vm) -> El {
    let (key, open, del) = (vm.key(), vm.key(), vm.key());
    let color = dash::group_color(k, vm.group());
    let e = row()
        .px(8.0)
        .py(5.0)
        .gap(6.0)
        .radius(6.0)
        .items_center()
        .border(1.0, color)
        .fill(color.alpha(0.12))
        .hover_fill(k.c.hover)
        .focusable(true)
        .label(format!("{}, {}", vm.name, vm.status_text()))
        .on_press(move |s: &mut State| s.go(Screen::Vm(key.clone())))
        .on_double_press(move |s: &mut State| s.open_guest(&open))
        .on_key(move |s: &mut State, e, _| {
            let hit = e.key == rune::Key::Delete;
            if hit {
                s.act(Act::Delete, std::slice::from_ref(&del));
            }
            hit
        })
        .child(dot(k, vm.state()))
        .child(text(&*vm.name).font(k.ty.small).color(k.c.text_base));
    guest_handlers(s, e, vm.key(), Some(format!("topo-vm-{}", vm.key())))
}

fn lists(s: &State, k: &Kit, vms: Vec<&Vm>, cts: Vec<&Ct>, place: &str, where_: &str) -> El {
    let mut guests = col().w_full().gap(2.0);
    if vms.is_empty() {
        guests = guests.child(muted(k, format!("There are no virtual machines {where_}.")));
    }
    for vm in vms {
        guests = guests.child(pages::guest_line(s, k, vm, place));
    }
    let mut boxes = col().w_full().gap(2.0);
    if cts.is_empty() {
        boxes = boxes.child(muted(k, format!("There are no containers {where_}.")));
    }
    for ct in cts {
        let to = ct.key();
        let r = row()
            .w_full()
            .px(8.0)
            .py(6.0)
            .gap(8.0)
            .radius(4.0)
            .items_center()
            .hover_fill(k.c.hover)
            .focusable(true)
            .label(ct.name.clone())
            .on_press(move |s: &mut State| s.go(Screen::Ct(to.clone())))
            .key(format!("{place}-ct-{}", ct.key()))
            .child(text(&*ct.name).font(k.ty.small).color(k.c.text_base).grow(1.0))
            .child(text(&*ct.phase).font(k.ty.small).color(k.c.text_muted));
        boxes = boxes.child(target_handler(r, Target::Ct(ct.key())));
    }
    col()
        .w_full()
        .gap(16.0)
        .child(card(k, "Virtual machines", guests))
        .child(card(k, "Containers", boxes))
}

pub fn node(s: &State, k: &Kit, name: &str, wide: f32, layer: &mut Vec<El>) -> El {
    if s.loaded && !s.fleet.nodes.iter().any(|n| n.name == name) {
        return page().child(muted(k, "This node is gone."));
    }
    let vms = s.fleet.vms.iter().filter(|v| v.node == name).collect();
    let cts = s.fleet.cts.iter().filter(|c| c.node == name).collect();
    let below = lists(s, k, vms, cts, "on-node", "on this node");
    dash::view(s, k, name, wide, Some(below), layer)
}

pub fn namespace(s: &State, k: &Kit, ns: &str) -> El {
    let vms: Vec<&Vm> = s.fleet.vms.iter().filter(|v| v.namespace == ns).collect();
    let cts: Vec<&Ct> = s.fleet.cts.iter().filter(|c| c.namespace == ns).collect();
    let on = vms.iter().filter(|v| v.running).count();
    let title = if ns.is_empty() { "No namespace" } else { ns };
    let head = target_handler(
        row()
            .w_full()
            .gap(12.0)
            .items_center()
            .child(
                text(title.to_string())
                    .font(k.ty.body_medium)
                    .color(k.c.text_base),
            )
            .child(muted(
                k,
                format!(
                    "{on} of {} virtual machines run. {} containers.",
                    vms.len(),
                    cts.len()
                ),
            )),
        Target::Namespace(ns.into()),
    )
    .key("namespace-head");
    scroller(
        "namespace",
        page()
            .child(head)
            .child(lists(s, k, vms, cts, "in-ns", "in this namespace")),
    )
}

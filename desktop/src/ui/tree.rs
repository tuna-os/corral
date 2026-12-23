//! The sidebar: the pages, and the guests by node, namespace, pool or storage.

use super::*;
use crate::state::Target;
use rune_kit::{Select, SelectAppearance, SelectOption, TextInput};

pub const VIEWS: [(&str, &str); 4] = [
    ("node", "By node"),
    ("namespace", "By namespace"),
    ("pool", "By pool"),
    ("storage", "By storage"),
];

/// A line of the tree that holds others.
struct Branch<'a> {
    key: String,
    label: String,
    note: String,
    depth: usize,
    page: Option<Screen>,
    target: Option<Target>,
    vms: Vec<&'a Vm>,
    /// Containers, disks and images, which are not virtual machines.
    leaves: Vec<(String, String, Target)>,
}

fn branches(s: &State) -> Vec<Branch<'_>> {
    let f = &s.fleet;
    let words = s.tree_filter.text.to_string();
    let mut vms: Vec<&Vm> = f.vms.iter().filter(|v| v.matches(&words)).collect();
    vms.sort_by(|a, b| a.name.cmp(&b.name));
    let boxes = |here: &dyn Fn(&crate::model::Ct) -> bool| -> Vec<(String, String, Target)> {
        let word = words.to_lowercase();
        let hit = f
            .cts
            .iter()
            .filter(|c| here(c) && c.name.to_lowercase().contains(&word));
        hit.map(|c| (c.name.clone(), "container".into(), Target::Ct(c.key())))
            .collect()
    };
    let branch = |key: String, label: &str| Branch {
        key,
        label: label.into(),
        note: String::new(),
        depth: 0,
        page: None,
        target: None,
        vms: Vec::new(),
        leaves: Vec::new(),
    };
    let mut out: Vec<Branch> = Vec::new();
    match s.config.tree.as_str() {
        "namespace" => {
            let mut names: Vec<&str> = f.vms.iter().map(|v| v.namespace.as_str()).collect();
            names.extend(f.cts.iter().map(|c| c.namespace.as_str()));
            names.sort();
            names.dedup();
            for n in names {
                let label = if n.is_empty() { "No namespace" } else { n };
                out.push(Branch {
                    page: Some(Screen::Namespace(n.into())),
                    target: Some(Target::Namespace(n.into())),
                    vms: vms.iter().copied().filter(|v| v.namespace == n).collect(),
                    leaves: boxes(&|c| c.namespace == n),
                    ..branch(format!("ns-{n}"), label)
                });
            }
        }
        "pool" => {
            for p in &f.folders {
                let name = p.path.rsplit('/').next().unwrap_or(&p.path);
                out.push(Branch {
                    depth: p.path.matches('/').count(),
                    page: Some(Screen::Pools),
                    target: Some(Target::Pool(p.path.clone())),
                    vms: vms
                        .iter()
                        .copied()
                        .filter(|v| p.members.iter().any(|m| m.id == v.id))
                        .collect(),
                    ..branch(format!("pool-{}", p.path), name)
                });
            }
            let free = |v: &&Vm| !f.folders.iter().any(|p| p.members.iter().any(|m| m.id == v.id));
            out.push(Branch {
                page: Some(Screen::Pools),
                target: Some(Target::NoPool),
                vms: vms.iter().copied().filter(free).collect(),
                ..branch("pool-".into(), "Not in a pool")
            });
        }
        "storage" => {
            let words = words.to_lowercase();
            let hit = |n: &str| n.to_lowercase().contains(&words);
            let mut sources: Vec<&str> = s.lists.images.iter().map(|i| i.source.as_str()).collect();
            sources.sort();
            sources.dedup();
            for from in sources {
                let images = s.lists.images.iter().filter(|i| i.source == from && hit(&i.name));
                out.push(Branch {
                    page: Some(Screen::Storage),
                    leaves: images
                        .map(|i| (i.name.clone(), i.variant.clone(), Target::Image(i.name.clone())))
                        .collect(),
                    ..branch(
                        format!("images-{from}"),
                        if from.is_empty() { "Images" } else { from },
                    )
                });
            }
            let mut places: Vec<&str> = s.lists.volumes.iter().map(|v| v.namespace.as_str()).collect();
            places.sort();
            places.dedup();
            for ns in places {
                let disks = s
                    .lists
                    .volumes
                    .iter()
                    .filter(|v| v.namespace == ns && hit(&v.name));
                out.push(Branch {
                    page: Some(Screen::Storage),
                    leaves: disks
                        .map(|v| (v.name.clone(), v.size.clone(), Target::Volume(v.clone())))
                        .collect(),
                    ..branch(format!("disks-{ns}"), &format!("Disks in {ns}"))
                });
            }
        }
        _ => {
            for n in &f.nodes {
                out.push(Branch {
                    note: if n.ready {
                        String::new()
                    } else {
                        "not ready".into()
                    },
                    page: Some(Screen::Node(n.name.clone())),
                    target: Some(Target::Node(n.name.clone())),
                    vms: vms.iter().copied().filter(|v| v.node == n.name).collect(),
                    leaves: boxes(&|c| c.node == n.name),
                    ..branch(format!("node-{}", n.name), &n.name)
                });
            }
            let rest: Vec<&Vm> = vms
                .iter()
                .copied()
                .filter(|v| !f.nodes.iter().any(|n| n.name == v.node))
                .collect();
            let loose = boxes(&|c| !f.nodes.iter().any(|n| n.name == c.node));
            if !rest.is_empty() || !loose.is_empty() || f.nodes.is_empty() {
                let label = if f.nodes.is_empty() {
                    "Guests"
                } else {
                    "Not on a node"
                };
                out.push(Branch {
                    vms: rest,
                    leaves: loose,
                    ..branch("node-".into(), label)
                });
            }
        }
    }
    if !words.trim().is_empty() {
        out.retain(|b| !b.vms.is_empty() || !b.leaves.is_empty());
    }
    out
}

fn branch(s: &State, k: &Kit, b: &Branch, rows: &mut Vec<El>) {
    let count = b.vms.len() + b.leaves.len();
    // A filter opens everything: what it finds must show.
    let open = !s.closed.contains(&b.key) || !s.tree_filter.text.is_empty();
    let key = b.key.clone();
    let turn = el()
        .size(16.0, 16.0)
        .center()
        .radius(4.0)
        .hover_fill(k.c.hover)
        .focusable(true)
        .expanded(open)
        .label(format!("{} {}", if open { "Close" } else { "Open" }, b.label))
        .on_press(move |s: &mut State| {
            if !s.closed.remove(&key) {
                s.closed.insert(key.clone());
            }
        })
        .child(
            rune::icon(
                if open {
                    &glyphs::TRIANGLE_DOWN
                } else {
                    &glyphs::TRIANGLE_RIGHT
                },
                10.0,
            )
            .color(k.c.icon_faint),
        );
    let detail = if b.note.is_empty() {
        count.to_string()
    } else {
        b.note.clone()
    };
    let mut r = SidebarRow::new(&*b.label)
        .selected(b.page.as_ref() == Some(&s.screen) && !matches!(s.screen, Screen::Pools | Screen::Storage))
        .avatar(turn)
        .detail(detail);
    if let Some(page) = b.page.clone() {
        r = r.on_select(move |s: &mut State, _| s.go(page.clone()));
    }
    let mut r = r.build(k).key(b.key.clone());
    if let Some(t) = &b.target {
        r = target_handler(r, t.clone());
    }
    if !s.read_only() {
        r = match &b.target {
            // D1: a drop opens the migrate dialog with this node filled in.
            Some(Target::Node(n)) if b.note.is_empty() => node_target(r, n.clone()),
            Some(Target::Pool(p)) => pool_target(r, p.clone()),
            Some(Target::NoPool) => pool_target(r, String::new()),
            _ => r,
        };
    }
    rows.push(indent(r, b.depth).key(format!("in-{}", b.key)));
    if !open {
        return;
    }
    for vm in &b.vms {
        rows.push(indent(guest(s, k, vm), b.depth + 1).key(format!("in-{}-{}", b.key, vm.key())));
    }
    for (name, detail, target) in &b.leaves {
        let to = match target {
            Target::Ct(key) => Screen::Ct(key.clone()),
            _ => Screen::Storage,
        };
        let r = SidebarRow::new(&**name)
            .selected(matches!(target, Target::Ct(_)) && s.screen == to)
            .detail(detail.clone())
            .on_select(move |s: &mut State, _| s.go(to.clone()))
            .build(k)
            .key(format!("leaf-{}-{name}", b.key));
        rows.push(indent(target_handler(r, target.clone()), b.depth + 1).key(format!("in-{}-{name}", b.key)));
    }
}

fn indent(e: El, depth: usize) -> El {
    row()
        .w_full()
        .pl(depth as f32 * 12.0)
        .child(e.grow(1.0).min_w(0.0))
}

fn guest(s: &State, k: &Kit, vm: &Vm) -> El {
    let (key, open) = (vm.key(), vm.key());
    let picked = s.picked.contains(&key);
    let r = SidebarRow::new(&*vm.name)
        .selected(picked || s.screen == Screen::Vm(vm.key()))
        .avatar(dot(k, vm.state()))
        .on_select(move |s: &mut State, tx| {
            // F2: with Ctrl or Command a click adds to the selection.
            if tx.mods().cmd || tx.mods().ctrl {
                s.toggle_guest(&key);
            } else {
                s.picked.clear();
                s.go(Screen::Vm(key.clone()));
            }
        })
        .on_double_click(move |s: &mut State, _| s.open_guest(&open))
        .build(k)
        .label(format!("{}, {}", vm.name, vm.status_text()));
    guest_handlers(s, r, vm.key(), Some(format!("tree-{}", vm.key())))
}

fn pages(s: &State) -> Vec<(String, Screen, Option<usize>)> {
    let page = |name: &str, to: Screen| (name.to_string(), to, None);
    let guests = s.fleet.vms.iter().filter(|v| !v.is_template).count();
    let mut all = vec![
        page("Overview", Screen::Overview),
        page("Topology", Screen::Topology),
        ("Virtual machines".into(), Screen::Guests, Some(guests)),
        ("Containers".into(), Screen::Containers, Some(s.fleet.cts.len())),
        page("Multiview", Screen::Multiview),
        page("Storage and images", Screen::Storage),
        page("Pools", Screen::Pools),
    ];
    if !s.fleet.hosts.is_empty() {
        all.push(page("Host power", Screen::Hosts));
    }
    all.push(page("Desktops", Screen::Desktops));
    for p in &s.lists.plugin_uis {
        for i in &p.sections {
            all.push(page(&i.title, Screen::Plugin(p.name.clone(), i.id.clone())));
        }
    }
    all.extend([
        page("Doctor", Screen::Doctor),
        page("Extensions", Screen::Extensions),
        page("Settings", Screen::Settings),
    ]);
    all
}

/// Every page, for the command palette.
pub fn all_pages(s: &State) -> Vec<(String, Screen)> {
    pages(s).into_iter().map(|(n, to, _)| (n, to)).collect()
}

pub fn sidebar(s: &State, k: &Kit, layer: &mut Vec<El>) -> El {
    let links = pages(s).into_iter().map(|(label, screen, count)| {
        let on = s.screen == screen;
        let mut r = SidebarRow::new(&*label)
            .selected(on)
            .on_select(move |s: &mut State, _| s.go(screen.clone()));
        if let Some(n) = count {
            r = r.detail(n.to_string());
        }
        r.build(k).key(format!("nav-{label}"))
    });
    let t = &s.fleet.theme;
    let name = if t.brand_title.is_empty() {
        "Corral"
    } else {
        &t.brand_title
    };
    let title = format!("{} {name}", t.brand_emoji).trim().to_string();
    let server = s
        .client
        .as_ref()
        .map(|c| c.base().to_string())
        .unwrap_or_default();
    let view = Select::options("tree-view", VIEWS.map(|(id, label)| SelectOption::new(id, label)))
        .appearance(SelectAppearance::Field)
        .fill()
        .label("How to group the guests")
        .current(Some(&s.config.tree))
        .open(s.open_select.as_deref() == Some("tree-view"))
        .on_toggle(|s: &mut State| {
            let open = s.open_select.as_deref() == Some("tree-view");
            s.open_select = (!open).then(|| "tree-view".into());
        })
        .on_close(|s: &mut State| s.open_select = None)
        .on_choose(|s: &mut State, v: &str, _: &mut Tx| {
            s.open_select = None;
            s.set_tree(v);
        })
        .build(k, layer);
    let filter = TextInput::new(&s.tree_filter)
        .label("Filter the tree")
        .width(None)
        .placeholder("Filter")
        .leading_icon(&glyphs::SEARCH)
        .on_edit(|s: &mut State| &mut s.tree_filter);
    let filter = if s.tree_filter.text.is_empty() {
        filter
    } else {
        filter.clear_button()
    };
    let filter = filter.build(k).key("tree-filter");
    let mut rows = Vec::new();
    for b in branches(s) {
        branch(s, k, &b, &mut rows);
    }
    if rows.is_empty() {
        rows.push(muted(k, "Nothing matches.").px(8.0));
    }
    Sidebar::new()
        .label(name)
        .header(
            col()
                .px(8.0)
                .py(8.0)
                .child(text(title).font(k.ty.body_medium).color(k.c.text_base).truncate())
                .child(
                    text(server)
                        .font(k.ty.text_xsmall)
                        .color(k.c.text_faint)
                        .truncate(),
                ),
        )
        .section(
            SidebarSection::new("Server")
                .key("sec-server")
                .collapsed(s.closed.contains("pages"))
                .on_toggle(|s: &mut State, _| {
                    if !s.closed.remove("pages") {
                        s.closed.insert("pages".into());
                    }
                })
                .rows(links.collect::<Vec<_>>()),
        )
        .child(
            col()
                .w_full()
                .px(8.0)
                .pt(12.0)
                .pb(4.0)
                .gap(6.0)
                .child(view)
                .child(filter),
        )
        .child(col().w_full().px(8.0).pb(12.0).key("tree").children(rows))
        .build(k)
}

impl State {
    pub fn set_tree(&mut self, view: &str) {
        self.config.tree = view.into();
        self.save_config();
        if view == "storage" {
            self.load_storage();
        }
    }
}

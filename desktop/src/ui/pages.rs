//! The pages other than one guest and its console.

use super::*;
use crate::api::{escape, vdi_path};
use crate::model::Ct;
use crate::state::Target;
use rune_kit::{Callout, Cell, Menu, MenuItem, SegmentedControl, Table, TableColumn, TextInput};
use serde_json::{Value, json};
use std::borrow::Cow;

pub fn failure(k: &Kit, why: &str) -> El {
    Callout::danger()
        .title("The server reported a problem")
        .description(why.to_string())
        .build(k)
}

/// The columns of the guest table. The name always shows.
pub const COLUMNS: &[(&str, &str)] = &[
    ("status", "Status"),
    ("node", "Node"),
    ("ip", "Address"),
    ("cpu", "CPU"),
    ("mem", "Memory"),
    ("backend", "Backend"),
    ("namespace", "Namespace"),
    ("tags", "Tags"),
];

fn filter_box(s: &State, k: &Kit) -> El {
    let input = TextInput::new(&s.filter)
        .label("Filter")
        .width(None)
        .placeholder("Filter: name, tag=prod, node=…, status=running")
        .leading_icon(&glyphs::SEARCH)
        .on_edit(|s: &mut State| &mut s.filter)
        .on_change(|s: &mut State, _: &mut Tx| s.arrange());
    let input = if s.filter.text.is_empty() {
        input
    } else {
        input.clear_button()
    };
    input.build(k).key("filter").grow(1.0).min_w(160.0)
}

/// The menu of columns, and the menu of saved views.
fn table_menus(s: &State, k: &Kit, layer: &mut Vec<El>) -> [El; 2] {
    let toggle = |which: &'static str| {
        move |s: &mut State, _: &mut Tx| {
            s.table_menu = if s.table_menu == Some(which) {
                None
            } else {
                Some(which)
            }
        }
    };
    let mut columns = Menu::new("columns-menu")
        .open(s.table_menu == Some("columns"))
        .on_close(|s: &mut State| s.table_menu = None)
        .trigger(small(k, "Columns", "columns", toggle("columns")));
    for (id, label) in COLUMNS {
        columns = columns.item(
            MenuItem::new(*label)
                .key(format!("column-{id}"))
                .checked(!s.config.hidden_columns.iter().any(|c| c == id))
                .on_select(move |s: &mut State| s.toggle_column(id)),
        );
    }
    let mut views = Menu::new("views-menu")
        .open(s.table_menu == Some("views"))
        .on_close(|s: &mut State| s.table_menu = None)
        .trigger(small(k, "Views", "views", toggle("views")));
    for (i, v) in s.config.views.iter().enumerate() {
        views = views.item(
            MenuItem::new(&*v.name)
                .key(format!("view-{i}"))
                .on_select(move |s: &mut State| s.use_view(i)),
        );
    }
    if !s.config.views.is_empty() {
        views = views.separator();
    }
    views = views
        .item(
            MenuItem::new("Save this view…")
                .key("view-save")
                .on_select(State::ask_view),
        )
        .item(
            MenuItem::new("Delete a view…")
                .disabled(s.config.views.is_empty())
                .on_select(State::ask_delete_view),
        )
        .item(MenuItem::new("Export as CSV…").on_select_tx(|s: &mut State, tx| {
            s.table_menu = None;
            let text = s.csv();
            s.save_as(tx, "guests.csv", text);
        }));
    [columns.build(k, layer), views.build(k, layer)]
}

/// The tags of all guests. A press filters by one.
fn tag_chips(s: &State, k: &Kit) -> Option<El> {
    let mut tags: Vec<&str> = s
        .fleet
        .vms
        .iter()
        .flat_map(|v| &v.tags)
        .map(String::as_str)
        .collect();
    tags.sort();
    tags.dedup();
    let words: Vec<&str> = s.filter.text.split_whitespace().collect();
    let chips = tags.iter().take(40).map(|t| {
        let on = words.contains(&format!("tag={t}").as_str());
        let tag = t.to_string();
        row()
            .key(format!("tag-{t}"))
            .px(8.0)
            .py(3.0)
            .radius(10.0)
            .border(1.0, if on { k.c.text_accent } else { k.c.border_muted })
            .hover_fill(k.c.hover)
            .focusable(true)
            .role("checkbox")
            .checked(on)
            .label(format!("Tag {t}"))
            .on_press(move |s: &mut State| s.filter_tag(&tag))
            .child(text(t.to_string()).font(k.ty.small).color(if on {
                k.c.text_accent
            } else {
                k.c.text_muted
            }))
    });
    (!tags.is_empty()).then(|| {
        row()
            .w_full()
            .px(12.0)
            .pb(8.0)
            .gap(6.0)
            .items_center()
            .flex_wrap()
            .child(text("Tags").font(k.ty.small).color(k.c.text_faint))
            .children(chips)
    })
}

pub fn guests(s: &State, k: &Kit, layer: &mut Vec<El>) -> El {
    let picked = s.selection();
    let mut bar = row()
        .w_full()
        .padding(12.0)
        .gap(8.0)
        .items_center()
        .child(
            SegmentedControl::new(&["Guests", "Templates"], Some(usize::from(s.templates)))
                .label("What the table shows")
                .fit()
                .on_pick(|s: &mut State, i, _: &mut Tx| {
                    s.templates = i == 1;
                    s.clear_selection();
                    s.arrange();
                })
                .build(k)
                .key("templates"),
        )
        .child(filter_box(s, k));
    if picked.is_empty() {
        bar = bar.children(table_menus(s, k, layer));
    }
    if !picked.is_empty() {
        bar = bar.child(
            text(format!("{} selected", picked.len()))
                .font(k.ty.small)
                .color(k.c.text_muted),
        );
        let vms = s.guests(&picked);
        for act in [
            Act::Start,
            Act::Restart,
            Act::Stop,
            Act::Snapshot,
            Act::Migrate,
            Act::Tag,
            Act::Delete,
        ] {
            if vms.iter().any(|v| act.applies(v)) {
                let keys = picked.clone();
                let variant = if act == Act::Delete {
                    ButtonVariant::Danger
                } else {
                    ButtonVariant::Neutral
                };
                bar = bar.child(
                    Button::new(act.label())
                        .variant(variant)
                        .control_size(ControlSize::Small)
                        .disabled(s.read_only())
                        .on_press(move |s: &mut State| s.act(act, &keys))
                        .build(k)
                        .key(format!("bulk-{act:?}")),
                );
            }
        }
    }
    let body = if !s.loaded {
        page().child(muted(k, "Loading…"))
    } else if s.vm_rows.is_empty() {
        page().child(muted(
            k,
            if s.templates && s.filter.text.is_empty() {
                "There are no templates. A guest becomes one from its menu."
            } else if s.fleet.vms.is_empty() {
                "There are no virtual machines. Use New VM to make one."
            } else {
                "No guest matches the filter."
            },
        ))
    } else {
        let column = |id: &'static str, title: &'static str| TableColumn::new(id, title).sortable();
        Table::new(
            |s: &State| &s.vm_table,
            |s: &mut State| &mut s.vm_table,
            |s: &State| s.vm_rows.len(),
            |s: &State, i| Cow::Owned(s.vm_rows[i].key()),
        )
        .name("Virtual machines")
        .column(column("name", "Name").flex(2.0).min(140.0))
        .column(column("status", "Status").width(120.0))
        .column(column("node", "Node").flex(1.0).min(80.0))
        .column(column("ip", "Address").flex(1.0).min(90.0))
        .column(column("cpu", "CPU").width(64.0).align(rune::Align::End))
        .column(column("mem", "Memory").width(84.0).align(rune::Align::End))
        .column(column("backend", "Backend").width(96.0))
        .column(column("namespace", "Namespace").flex(1.0).min(80.0))
        .column(TableColumn::new("tags", "Tags").flex(1.0).min(80.0))
        .cell({
            let k = k.clone();
            move |s: &State, i, col| {
                let vm = &s.vm_rows[i];
                match col {
                    "name" => Cell::text(&*vm.name),
                    "status" => Cell::el(status(&k, vm)),
                    "node" => Cell::text(&*vm.node).muted(),
                    "ip" => Cell::text(&*vm.ip).muted(),
                    "cpu" => Cell::text(vm.cpu.to_string()),
                    "mem" => Cell::text(&*vm.mem),
                    "backend" => Cell::text(&*vm.backend).muted(),
                    "namespace" => Cell::text(&*vm.namespace).muted(),
                    _ => Cell::text(vm.tags.join(", ")).muted(),
                }
            }
        })
        .row(|s: &State, i, r| guest_handlers(s, r, s.vm_rows[i].key(), None))
        .virtual_row_heights(|s: &State, _| s.config.row_height())
        .virtual_row_heights_version(&s.config.density)
        .on_sort(|s: &mut State, _, _, _| s.arrange())
        .on_select(|s: &mut State, _, _| s.picked.clear())
        .on_open(|s: &mut State, id, _| s.open_guest(id))
        .build(s, k)
        .grow(1.0)
        .min_h(0.0)
    };
    col()
        .w_full()
        .h_full()
        .min_h(0.0)
        .child(bar)
        .children(tag_chips(s, k))
        .child(body)
}

pub fn containers(s: &State, k: &Kit) -> El {
    let bar = row()
        .w_full()
        .padding(12.0)
        .gap(8.0)
        .items_center()
        .child(filter_box(s, k))
        .child(
            Button::new("New container")
                .control_size(ControlSize::Small)
                .disabled(s.read_only())
                .on_press(State::ask_create_ct)
                .build(k)
                .key("new-ct"),
        );
    let body = if s.ct_rows.is_empty() {
        page().child(muted(
            k,
            if s.fleet.cts.is_empty() {
                "There are no containers."
            } else {
                "No container matches the filter."
            },
        ))
    } else {
        let column = TableColumn::new;
        Table::new(
            |s: &State| &s.ct_table,
            |s: &mut State| &mut s.ct_table,
            |s: &State| s.ct_rows.len(),
            |s: &State, i| Cow::Owned(s.ct_rows[i].key()),
        )
        .name("Containers")
        .column(column("name", "Name").flex(1.0).min(140.0))
        .column(column("phase", "Status").width(110.0))
        .column(column("node", "Node").flex(1.0).min(80.0))
        .column(column("image", "Image").flex(2.0).min(120.0))
        .column(column("cpu", "CPU").width(64.0).align(rune::Align::End))
        .column(column("mem", "Memory").width(84.0).align(rune::Align::End))
        .cell({
            let k = k.clone();
            move |s: &State, i, col| {
                let ct = &s.ct_rows[i];
                match col {
                    "name" => Cell::text(&*ct.name),
                    "phase" => Cell::el(ct_status(&k, ct)),
                    "node" => Cell::text(&*ct.node).muted(),
                    "image" => Cell::text(&*ct.image).muted(),
                    "cpu" => Cell::text(ct.cpu.to_string()),
                    _ => Cell::text(&*ct.mem),
                }
            }
        })
        .virtual_row_heights(|s: &State, _| s.config.row_height())
        .virtual_row_heights_version(&s.config.density)
        .row(|s: &State, i, r| target_handler(r, Target::Ct(s.ct_rows[i].key())))
        .on_open(|s: &mut State, id, _| s.go(Screen::Ct(id.to_string())))
        .build(s, k)
        .grow(1.0)
        .min_h(0.0)
    };
    col().w_full().h_full().min_h(0.0).child(bar).child(body)
}

fn ct_status(k: &Kit, ct: &Ct) -> El {
    let variant = if ct.running() {
        BadgeVariant::Success
    } else {
        BadgeVariant::Neutral
    };
    Badge::new(if ct.phase.is_empty() { "Stopped" } else { &ct.phase })
        .variant(variant)
        .build(k)
}

pub fn container(s: &State, k: &Kit, key: &str) -> El {
    let Some(ct) = s.ct(key) else {
        return page().child(muted(
            k,
            if s.loaded {
                "This container is gone."
            } else {
                "Loading…"
            },
        ));
    };
    let mut head = row()
        .w_full()
        .gap(8.0)
        .items_center()
        .child(text(&*ct.name).font(k.ty.body_medium).color(k.c.text_base))
        .child(ct_status(k, ct))
        .child(el().grow(1.0));
    let power = if ct.running() { "Stop" } else { "Start" };
    for verb in [power, "Resize", "Delete"] {
        let ct = ct.clone();
        head = head.child(
            Button::new(verb)
                .variant(if verb == "Delete" {
                    ButtonVariant::Danger
                } else {
                    ButtonVariant::Neutral
                })
                .control_size(ControlSize::Small)
                .disabled(s.read_only())
                .on_press(move |s: &mut State| s.ct_act(ct.clone(), verb))
                .build(k)
                .key(format!("ct-{verb}")),
        );
    }
    let tabs = SegmentedControl::new(&["Summary", "Terminal"], Some(s.vm_tab.min(1)))
        .as_tabs()
        .fit()
        .label("Container pages")
        .on_pick(|s: &mut State, i, _: &mut Tx| s.set_tab(i))
        .build(k)
        .key("ct-tabs");
    let bar = col().w_full().px(20.0).py(12.0).gap(12.0).child(head).child(tabs);
    let body = if s.vm_tab == 1 {
        console::tab(s, k, &ct.as_guest(), &mut Vec::new())
    } else {
        page().child(card(
            k,
            "Details",
            col()
                .w_full()
                .gap(6.0)
                .child(fact(k, "Image", &*ct.image))
                .child(fact(k, "Namespace", &*ct.namespace))
                .child(fact(k, "Node", &*ct.node))
                .child(fact(k, "Processors", ct.cpu.to_string()))
                .child(fact(k, "Memory", &*ct.mem))
                .child(fact(
                    k,
                    "Privileged",
                    if ct.privileged {
                        "Yes: it can control its node"
                    } else {
                        "No"
                    },
                )),
        ))
    };
    col().w_full().h_full().min_h(0.0).child(bar).child(body)
}

/// One guest in a card. It opens, drags and has a menu like everywhere else.
pub fn guest_line(s: &State, k: &Kit, vm: &Vm, place: &str) -> El {
    let (key, open) = (vm.key(), vm.key());
    let r = row()
        .w_full()
        .px(8.0)
        .py(6.0)
        .gap(8.0)
        .radius(4.0)
        .items_center()
        .hover_fill(k.c.hover)
        .focusable(true)
        .label(format!("{}, {}", vm.name, vm.status_text()))
        .on_press(move |s: &mut State| s.go(Screen::Vm(key.clone())))
        .on_double_press(move |s: &mut State| s.open_guest(&open))
        .child(dot(k, vm.state()))
        .child(text(&*vm.name).font(k.ty.small).color(k.c.text_base).grow(1.0))
        .child(text(vm.status_text()).font(k.ty.small).color(k.c.text_muted));
    guest_handlers(s, r, vm.key(), Some(format!("{place}-{}", vm.key())))
}

/// A line with a name, a detail and buttons at the end.
fn line(k: &Kit, name: &str, detail: String, buttons: Vec<El>) -> El {
    row()
        .w_full()
        .gap(8.0)
        .items_center()
        .child(fact(k, name, detail).grow(1.0))
        .children(buttons)
}

fn delete_button(s: &State, k: &Kit, key: String, title: String, effect: &'static str, path: String) -> El {
    Button::new("Delete")
        .control_size(ControlSize::Small)
        .disabled(s.read_only())
        .on_press(move |s: &mut State| s.ask_remove(title.clone(), effect, path.clone()))
        .build(k)
        .key(key)
}

pub fn storage(s: &State, k: &Kit) -> El {
    let mut volumes = col().w_full().gap(8.0);
    for v in &s.lists.volumes {
        let path = format!("/api/datavolumes/{}/{}", escape(&v.namespace), escape(&v.name));
        let ready = v.phase == "Succeeded";
        let state = if ready {
            v.phase.clone()
        } else {
            format!("{} {}", v.phase, v.progress)
        };
        let disk = v.path();
        let l = line(
            k,
            &v.name,
            format!("{} {state}  {} {}", v.size, v.namespace, v.source),
            vec![
                small(k, "New VM", &format!("dv-new-{}", v.name), move |s, _| {
                    s.ask_create_from("pvc", &disk)
                }),
                delete_button(
                    s,
                    k,
                    format!("dv-{}", v.name),
                    format!("Delete volume {}?", v.name),
                    "The volume and its data are removed. You cannot undo this.",
                    path,
                ),
            ],
        );
        volumes = volumes.child(target_handler(l, Target::Volume(v.clone())));
    }
    if s.lists.volumes.is_empty() {
        volumes = volumes.child(muted(
            k,
            "There are no imported disks. Drop an ISO or disk image here to upload it.",
        ));
    }
    let button = |label: &str, key: &str, f: fn(&mut State)| {
        Button::new(label)
            .control_size(ControlSize::Small)
            .disabled(s.read_only())
            .on_press(f)
            .build(k)
            .key(key)
    };
    let upload = Button::new("Upload file")
        .control_size(ControlSize::Small)
        .disabled(s.read_only())
        .on_press(|_: &mut State, tx: &mut Tx| {
            tx.open_files(
                rune::FileDialogOptions::default(),
                |s: &mut State, r, _| match r {
                    Ok(Some(files)) => files.into_iter().take(1).for_each(|f| s.ask_upload(f)),
                    Ok(None) => {}
                    Err(e) => s.notify(
                        crate::state::Tone::Bad,
                        "Cannot open the file dialog",
                        e.to_string(),
                    ),
                },
            )
        })
        .build(k)
        .key("upload");
    let mut images = col().w_full().gap(8.0);
    for i in &s.lists.images {
        let from = [&i.container_disk, &i.url, &i.iso, &i.image]
            .into_iter()
            .find(|v| !v.is_empty())
            .cloned()
            .unwrap_or_default();
        let mut buttons = Vec::new();
        if i.custom {
            buttons.push(delete_button(
                s,
                k,
                format!("src-{}", i.name),
                format!("Delete {} from the catalog?", i.name),
                "Guests that were made from it stay.",
                format!("/api/sources/{}", escape(&i.name)),
            ));
        }
        let name = i.name.clone();
        buttons.insert(
            0,
            small(k, "New VM", &format!("img-new-{}", i.name), move |s, _| {
                s.ask_create_from("image", &name)
            }),
        );
        let l = line(k, &i.name, format!("{}  {from}", i.description), buttons);
        images = images.child(target_handler(l, Target::Image(i.name.clone())));
    }
    let mut out = page();
    if let Some(e) = &s.lists.error {
        out = out.child(failure(k, e));
    }
    let out = out
        .child(card(
            k,
            "Imported disks",
            volumes.child(
                row()
                    .gap(8.0)
                    .child(button("Import from URL", "import", State::ask_import))
                    .child(upload),
            ),
        ))
        .child(card(
            k,
            "Image catalog",
            images.child(row().child(button("Add image", "add-source", State::ask_source))),
        ));
    scroller("storage", out).on_drop_files(|s: &mut State, files, _| {
        if let [file, rest @ ..] = files {
            if !rest.is_empty() {
                s.notify(
                    crate::state::Tone::Info,
                    "One file at a time",
                    "Only the first file is used.",
                );
            }
            s.ask_upload(file.clone());
        }
    })
}

pub fn pools(s: &State, k: &Kit) -> El {
    let mut out = page().child(
        row()
            .gap(12.0)
            .items_center()
            .child(
                Button::new("New pool")
                    .control_size(ControlSize::Small)
                    .disabled(s.read_only())
                    .on_press(|s: &mut State| s.ask_pool_name(None))
                    .build(k)
                    .key("new-pool"),
            )
            .child(muted(k, "Drag guests onto a pool to move them.")),
    );
    let mut free: Vec<&Vm> = s.fleet.vms.iter().collect();
    for f in &s.fleet.folders {
        free.retain(|v| !f.members.iter().any(|m| m.id == v.id));
        let mut rows = col().w_full().gap(2.0);
        for vm in &f.members {
            // The pool's copy can be older than the fleet's.
            rows = rows.child(guest_line(s, k, s.vm(&vm.key()).unwrap_or(vm), "in-pool"));
        }
        if f.members.is_empty() {
            rows = rows.child(muted(k, "This pool is empty."));
        }
        let keys: Vec<String> = f.members.iter().map(Vm::key).collect();
        let mut buttons = row().gap(8.0);
        for act in [Act::Start, Act::Stop, Act::Restart] {
            let keys = keys.clone();
            buttons = buttons.child(
                Button::new(format!("{} all", act.label()))
                    .control_size(ControlSize::Small)
                    .disabled(s.read_only() || !s.guests(&keys).iter().any(|v| act.applies(v)))
                    .on_press(move |s: &mut State| s.act(act, &keys))
                    .build(k)
                    .key(format!("pool-{act:?}-{}", f.path)),
            );
        }
        let from = f.path.clone();
        buttons = buttons
            .child(small(
                k,
                "Rename",
                &format!("pool-rename-{}", f.path),
                move |s, _| s.ask_pool_name(Some(from.clone())),
            ))
            .child(delete_button(
                s,
                k,
                format!("pool-delete-{}", f.path),
                format!("Delete pool {}?", f.path),
                "The guests in it stay, without a pool.",
                format!("/api/folders?path={}", escape(&f.path)),
            ));
        let c = card(k, &f.path, rows.child(buttons)).key(format!("pool-card-{}", f.path));
        let c = target_handler(c, Target::Pool(f.path.clone()));
        out = out.child(if s.read_only() {
            c
        } else {
            pool_target(c, f.path.clone())
        });
    }
    let mut rows = col().w_full().gap(2.0);
    for vm in &free {
        rows = rows.child(guest_line(s, k, vm, "no-pool"));
    }
    if free.is_empty() {
        rows = rows.child(muted(k, "Every guest is in a pool."));
    }
    let c = card(k, "Not in a pool", rows).key("pool-card-none");
    scroller(
        "pools",
        out.child(if s.read_only() {
            c
        } else {
            pool_target(c, String::new())
        }),
    )
}

pub fn hosts(s: &State, k: &Kit) -> El {
    let mut rows = col().w_full().gap(8.0);
    for h in &s.fleet.hosts {
        let buttons = h.actions.iter().map(|a| {
            let (host, action) = (h.clone(), a.clone());
            let label = if a == "stop" { "Power off" } else { "Start" };
            Button::new(label)
                .control_size(ControlSize::Small)
                .disabled(s.read_only())
                .on_press(move |s: &mut State| s.host_power(host.clone(), action.clone()))
                .build(k)
                .key(format!("host-{a}-{}", h.name))
        });
        let l = line(
            k,
            &h.name,
            format!("{}  {}", h.state, h.detail),
            buttons.collect(),
        );
        rows = rows.child(target_handler(l, Target::Host(h.name.clone())));
    }
    scroller("hosts", page().child(card(k, "Hosts", rows)))
}

pub fn desktops(s: &State, k: &Kit) -> El {
    let Some(pools) = &s.lists.vdi_pools else {
        let why = s.lists.error.clone().unwrap_or("Loading…".into());
        return page().child(muted(k, why));
    };
    let button = |label: &str, key: String, path: String, what: String| {
        Button::new(label)
            .control_size(ControlSize::Small)
            .on_press(move |s: &mut State| s.change(what.clone(), "POST", path.clone(), None))
            .build(k)
            .key(key)
    };
    let mut mine = col().w_full().gap(8.0);
    for d in &s.lists.desktops {
        let mut buttons = Vec::new();
        if d.running {
            let vm = s
                .fleet
                .vms
                .iter()
                .find(|v| v.name == d.member && v.namespace == d.namespace)
                .map(Vm::key);
            if let Some(key) = vm {
                buttons.push(small(k, "Connect", &format!("vdi-open-{}", d.id), move |s, _| {
                    s.open_guest(&key)
                }));
            }
        } else {
            buttons.push(button(
                "Start",
                format!("vdi-start-{}", d.id),
                vdi_path("desktops", &d.id, "start"),
                format!("Start {}", d.member),
            ));
        }
        if d.asks_to_update() {
            let update = d.clone();
            let id = format!("vdi-update-{}", d.id);
            buttons.push(small(k, "Update", &id, move |s, _| s.ask_update(&update)));
        }
        let back = d.clone();
        buttons.push(small(
            k,
            "Give back",
            &format!("vdi-release-{}", d.id),
            move |s, _| s.ask_release(&back),
        ));
        let l = line(
            k,
            &d.member,
            format!(
                "{} from {}{} {}",
                d.phase,
                d.pool,
                if d.update_accepted { ", updating" } else { "" },
                d.start_error
            ),
            buttons,
        );
        mine = mine.child(target_handler(l, Target::Desktop(d.id.clone())));
    }
    if s.lists.desktops.is_empty() {
        mine = mine.child(muted(k, "You have no desktops. Take one from a pool."));
    }
    let mut from = col().w_full().gap(8.0);
    for p in pools {
        let b = button(
            "Take a desktop",
            format!("vdi-claim-{}", p.id),
            vdi_path("pools", &p.id, "claim"),
            format!("Desktop from {}", p.name),
        );
        let about: Vec<String> = [p.free_text()].into_iter().chain(p.gives()).collect();
        let l = line(k, &p.name, about.join(" · "), vec![b]);
        from = from.child(target_handler(l, Target::VdiPool(p.id.clone())));
    }
    if pools.is_empty() {
        from = from.child(muted(k, "There are no desktop pools."));
    }
    scroller(
        "desktops",
        page()
            .child(card(k, "Your desktops", mine))
            .child(card(k, "Pools", from)),
    )
}

pub fn doctor(s: &State, k: &Kit) -> El {
    let Some(checks) = &s.lists.checks else {
        return page().child(match &s.lists.error {
            Some(e) => failure(k, e),
            None => muted(k, "Checking…"),
        });
    };
    let mut rows = col().w_full().gap(10.0);
    for c in checks {
        let mut r = row()
            .w_full()
            .gap(8.0)
            .items_center()
            .child(
                el().w(40.0).child(
                    Badge::new(if c.ok { "Pass" } else { "Fail" })
                        .variant(if c.ok {
                            BadgeVariant::Success
                        } else {
                            BadgeVariant::Danger
                        })
                        .build(k),
                ),
            )
            .child(
                col()
                    .grow(1.0)
                    .min_w(0.0)
                    .child(text(&*c.name).font(k.ty.small_medium).color(k.c.text_base))
                    .child(muted(k, &*c.detail)),
            );
        if c.fixable && !c.ok {
            let name = c.name.clone();
            r = r.child(
                Button::new("Fix")
                    .control_size(ControlSize::Small)
                    .disabled(s.read_only())
                    .on_press(move |s: &mut State| {
                        s.change(
                            format!("Fix {name}"),
                            "POST",
                            "/api/doctor/fix".into(),
                            Some(json!({"check": name})),
                        )
                    })
                    .build(k)
                    .key(format!("fix-{}", c.name)),
            );
        }
        rows = rows.child(r);
    }
    scroller("doctor", page().child(card(k, "Health checks", rows)))
}

fn word(v: &Value, key: &str) -> String {
    v.get(key).and_then(Value::as_str).unwrap_or_default().to_string()
}

fn words(v: &Value, key: &str) -> String {
    let list = v.get(key).and_then(Value::as_array).into_iter().flatten();
    list.filter_map(Value::as_str).collect::<Vec<_>>().join(", ")
}

pub fn extensions(s: &State, k: &Kit) -> El {
    let mut out = page();
    let mut screens = col().w_full().gap(8.0);
    let mut any = false;
    for p in &s.lists.plugin_uis {
        for item in &p.sections {
            any = true;
            let to = Screen::Plugin(p.name.clone(), item.id.clone());
            let open = small(k, "Open", &format!("ui-{}-{}", p.name, item.id), move |s, _| {
                s.go(to.clone())
            });
            screens = screens.child(line(k, &item.title, format!("Page from {}", p.name), vec![open]));
        }
        for item in &p.widgets {
            any = true;
            screens = screens.child(line(
                k,
                &item.title,
                format!(
                    "Widget from {}. Add it to a dashboard with Edit on the Overview.",
                    p.name
                ),
                Vec::new(),
            ));
        }
    }
    if any {
        out = out.child(card(k, "What extensions add", screens));
    }
    let mut rows = col().w_full().gap(10.0);
    for p in &s.lists.plugins {
        let name = word(p, "name");
        let installed = p["installed"] == true;
        let button = if installed {
            let path = format!("/api/plugins/{}", escape(&name));
            Some(delete_button(
                s,
                k,
                format!("rm-{name}"),
                format!("Remove extension {name}?"),
                "What it adds to Corral stops working.",
                path,
            ))
        } else if p["inStore"] == true {
            let p = p.clone();
            Some(
                Button::new("Install")
                    .control_size(ControlSize::Small)
                    .disabled(s.read_only())
                    .on_press(move |s: &mut State| s.ask_install(&p))
                    .build(k)
                    .key(format!("add-{name}")),
            )
        } else {
            None
        };
        rows = rows.child(line(
            k,
            &name,
            format!(
                "{} {}{}",
                word(p, "version"),
                word(p, "description"),
                if installed { " (installed)" } else { "" }
            ),
            button.into_iter().collect(),
        ));
    }
    if s.lists.plugins.is_empty() {
        rows = rows.child(muted(k, "The server lists no extensions."));
    }
    scroller("extensions", out.child(card(k, "Extensions", rows)))
}

impl State {
    fn ask_install(&mut self, p: &Value) {
        let (name, source, permissions) = (word(p, "name"), word(p, "source"), words(p, "permissions"));
        let mut path = format!("/api/plugins/{}/install", escape(&name));
        if !source.is_empty() {
            path = format!("{path}?source={}", escape(&source));
        }
        let accept = !permissions.is_empty();
        let what = if accept {
            format!("It asks for: {permissions}. If you install it, you grant this.")
        } else {
            "It asks for no permissions.".into()
        };
        let from = [word(p, "publisher"), source]
            .into_iter()
            .filter(|v| !v.is_empty())
            .collect::<Vec<_>>()
            .join(", ");
        let title = format!("Install {name}?");
        self.ask(
            crate::form::Form::new(title, "Install", move |s, _| {
                let body = json!({"acceptPermissions": accept});
                s.submit(format!("Install {name}"), "POST", path.clone(), Some(body));
                Ok(())
            })
            .text(if from.is_empty() {
                "Its source is not known.".into()
            } else {
                format!("From: {from}")
            })
            .text(what),
        );
    }
}

/// A page that a plugin declares.
pub fn plugin(s: &State, k: &Kit, plugin: &str, id: &str) -> El {
    let found = s.lists.plugin_uis.iter().find(|p| p.name == plugin);
    let Some(item) = found.and_then(|p| p.sections.iter().find(|i| i.id == id)) else {
        return page().child(muted(
            k,
            "No extension offers this page now. See Extensions for what is installed.",
        ));
    };
    let body = match s.data.get(&crate::widgets::plugin_path(plugin, id)) {
        None => muted(k, "Loading…"),
        Some(Err(why)) => failure(k, why),
        Some(Ok(crate::widgets::Data::Document(d))) => document(k, d),
        Some(Ok(_)) => el(),
    };
    scroller(
        &format!("plugin-{plugin}-{id}"),
        page()
            .child(muted(k, format!("From corral-{plugin}. An extension can show information here, but it cannot change anything.")))
            .child(card(k, &item.title, body)),
    )
}

/// Draws what a plugin sent. Only the three shapes that Corral defines are
/// known, and all of it is plain text.
pub fn document(k: &Kit, doc: &Value) -> El {
    let list = |key: &str| {
        doc.get(key)
            .and_then(Value::as_array)
            .cloned()
            .unwrap_or_default()
    };
    match word(doc, "kind").as_str() {
        "rows" => col().w_full().gap(6.0).children(list("rows").iter().map(|r| {
            let color = match word(r, "state").as_str() {
                "ok" => k.c.success.fg,
                "warn" => k.c.warning.fg,
                "bad" => k.c.danger.fg,
                "muted" => k.c.text_muted,
                _ => k.c.text_base,
            };
            row()
                .w_full()
                .gap(12.0)
                .child(
                    text(word(r, "label"))
                        .font(k.ty.small)
                        .color(k.c.text_muted)
                        .w(160.0),
                )
                .child(
                    text(word(r, "value"))
                        .font(k.ty.small)
                        .color(color)
                        .wrap()
                        .grow(1.0)
                        .min_w(0.0),
                )
        })),
        "table" => {
            let cells = |v: &[Value], color: Color| {
                row().w_full().gap(12.0).children(v.iter().map(|c| {
                    let c = c.as_str().map_or_else(|| c.to_string(), str::to_string);
                    text(c).font(k.ty.small).color(color).truncate().grow(1.0).w(0.0)
                }))
            };
            col()
                .w_full()
                .gap(6.0)
                .child(cells(&list("columns"), k.c.text_muted))
                .children(
                    list("rows")
                        .iter()
                        .filter_map(Value::as_array)
                        .map(|r| cells(r, k.c.text_base)),
                )
        }
        "message" => muted(k, [word(doc, "text"), word(doc, "message")].concat()),
        _ => muted(k, "The extension sent something that this client cannot show."),
    }
}

/// A cell of a CSV file. A spreadsheet runs a cell that starts like a formula,
/// so those get a mark in front that makes them text.
fn csv_cell(v: &str) -> String {
    let safe = if v.starts_with(['=', '+', '-', '@', '\t', '\r']) {
        format!("'{v}")
    } else {
        v.to_string()
    };
    format!("\"{}\"", safe.replace('"', "\"\""))
}

impl State {
    fn toggle_column(&mut self, id: &str) {
        let hidden = &mut self.config.hidden_columns;
        if hidden.iter().any(|c| c == id) {
            hidden.retain(|c| c != id);
        } else {
            hidden.push(id.into());
        }
        self.set_config();
    }

    pub fn filter_tag(&mut self, tag: &str) {
        let word = format!("tag={tag}");
        let mut words: Vec<&str> = self.filter.text.split_whitespace().collect();
        if words.contains(&word.as_str()) {
            words.retain(|w| *w != word);
        } else {
            words.push(&word);
        }
        self.filter = rune::TextEdit::new(words.join(" "));
        self.arrange();
    }

    fn ask_view(&mut self) {
        self.ask(
            crate::form::Form::new("Save this view", "Save", |s, v| {
                let sort = s
                    .vm_table
                    .sort()
                    .map(|(c, d)| (c.to_string(), d == rune_kit::SortDir::Descending));
                let (sort, descending) = sort.unwrap_or_default();
                let view = crate::config::SavedView {
                    name: v["name"].clone(),
                    filter: s.filter.text.to_string(),
                    sort,
                    descending,
                    hidden: s.config.hidden_columns.clone(),
                };
                // The same name again replaces the old view.
                s.config.views.retain(|o| o.name != view.name);
                s.config.views.push(view);
                s.form = None;
                s.save_config();
                Ok(())
            })
            .text("A view keeps the filter, the order and the columns of the table.")
            .field(crate::form::Field::text("name", "Name", "").required()),
        );
        self.table_menu = None;
    }

    pub fn use_view(&mut self, i: usize) {
        self.table_menu = None;
        let Some(v) = self.config.views.get(i).cloned() else {
            return;
        };
        self.filter = rune::TextEdit::new(v.filter);
        if !v.sort.is_empty() {
            let dir = if v.descending {
                rune_kit::SortDir::Descending
            } else {
                rune_kit::SortDir::Ascending
            };
            self.vm_table.set_sort(v.sort, dir);
        }
        self.config.hidden_columns = v.hidden;
        self.set_config();
        self.arrange();
    }

    fn ask_delete_view(&mut self) {
        self.table_menu = None;
        let names: Vec<(String, String)> = self
            .config
            .views
            .iter()
            .map(|v| (v.name.clone(), v.name.clone()))
            .collect();
        self.ask(
            crate::form::Form::new("Delete a view", "Delete", |s, v| {
                s.config.views.retain(|o| o.name != v["name"]);
                s.form = None;
                s.save_config();
                Ok(())
            })
            .field(crate::form::Field::choice("name", "View", names, "")),
        );
    }

    /// The rows and columns that show, as CSV.
    pub fn csv(&self) -> String {
        let mut columns = vec![("name", "Name")];
        columns.extend(
            COLUMNS
                .iter()
                .filter(|(id, _)| !self.config.hidden_columns.iter().any(|c| c == id)),
        );
        let line = |cells: Vec<String>| cells.join(",") + "\r\n";
        let mut out = line(columns.iter().map(|c| csv_cell(c.1)).collect());
        for v in &self.vm_rows {
            out += &line(
                columns
                    .iter()
                    .map(|(id, _)| match *id {
                        "name" => csv_cell(&v.name),
                        "status" => csv_cell(v.status_text()),
                        "node" => csv_cell(v.place()),
                        "ip" => csv_cell(&v.ip),
                        "cpu" => csv_cell(&v.cpu.to_string()),
                        "mem" => csv_cell(&v.mem),
                        "backend" => csv_cell(&v.backend),
                        "namespace" => csv_cell(&v.namespace),
                        _ => csv_cell(&v.tags.join(" ")),
                    })
                    .collect(),
            );
        }
        out
    }
}

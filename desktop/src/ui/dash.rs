//! A dashboard: a grid of widgets that a person arranges.

use super::*;
use crate::boards::{self, DENSITIES, Entry};
use crate::model::Group;
use crate::widgets::{DashMenu, Data, Drag};
use rune::{Cursor, Phase};
use rune_kit::{Dialog, Menu, MenuItem, TextInput};

/// The space around a widget, and the height of a row.
fn metrics(density: &str) -> (f32, f32) {
    match density {
        "compact" => (4.0, 62.0),
        "roomy" => (10.0, 98.0),
        _ => (6.0, 80.0),
    }
}

/// How many columns fit.
fn columns(width: f32) -> u32 {
    if width < 620.0 {
        1
    } else if width < 900.0 {
        2
    } else {
        boards::COLUMNS
    }
}

/// The dashboard of the open page, with `below` under it.
pub fn view(s: &State, k: &Kit, title: &str, window: f32, below: Option<El>, layer: &mut Vec<El>) -> El {
    if !s.loaded {
        return page().child(muted(k, "Loading…"));
    }
    // The first frame has no width yet, so it takes a good guess.
    let side = if s.sidebar.is_open() {
        s.sidebar.width()
    } else {
        0.0
    };
    let width = if s.dash.width > 0.0 {
        s.dash.width
    } else {
        (window - side - 40.0).max(200.0)
    };
    let boards = s.boards();
    let board = boards.current();
    let (margin, height) = metrics(&board.density);
    let cell = (width / boards::COLUMNS as f32, height);
    let narrow = columns(width) < boards::COLUMNS;
    let edit = s.dash.edit && !narrow;
    let base = s.layout();
    let drag = s.dash.drag.as_ref().filter(|_| edit);
    let shown = match drag {
        Some(d) => d.result(),
        None => boards::reflow(&base, columns(width)),
    };
    let rows = boards::height(&shown) + if edit { 2 } else { 0 };
    let place = |e: &Entry| {
        [
            e.x as f32 * cell.0 + margin,
            e.y as f32 * cell.1 + margin,
            e.w as f32 * cell.0 - 2.0 * margin,
            e.h as f32 * cell.1 - 2.0 * margin,
        ]
    };
    let mut grid = el()
        .key("dash-grid")
        .w_full()
        .h(rows as f32 * cell.1)
        .on_layout(|s: &mut State, [_, _, w, _]| s.dash.width = w);
    for e in &shown {
        let at = place(e);
        let mut at_pointer = at;
        if let Some(d) = drag.filter(|d| d.id == e.id) {
            // The frame shows where the widget goes. The widget itself is under the pointer.
            grid = grid.child(
                el().key("dash-landing")
                    .absolute(at[0], at[1])
                    .size(at[2], at[3])
                    .radius(8.0)
                    .border(1.5, k.c.text_accent)
                    .fill(k.c.text_accent.alpha(0.12))
                    .inert(),
            );
            if let Some(from) = d.base.iter().find(|b| b.id == e.id) {
                at_pointer = place(from);
                let i = if d.resize { 2 } else { 0 };
                at_pointer[i] = (at_pointer[i] + d.dx).max(if d.resize { 80.0 } else { 0.0 });
                at_pointer[i + 1] = (at_pointer[i + 1] + d.dy).max(if d.resize { 60.0 } else { 0.0 });
            }
        }
        grid = grid.child(tile(s, k, e, at_pointer, cell, edit, layer));
    }
    if shown.is_empty() {
        let hint = if edit {
            "Use Add widget to start."
        } else {
            "This dashboard is empty. Use Edit to add widgets."
        };
        grid = grid.child(muted(k, hint).absolute(margin, margin));
    }
    let mut out = page()
        .child(bar(s, k, title, edit, narrow, layer))
        // The outer widgets line up with the rest of the page.
        .child(col().w_full().child(grid));
    if let Some(b) = below {
        out = out.child(b);
    }
    gallery(s, k, layer);
    scroller(&format!("dash-{}", s.scope()), out)
}

fn bar(s: &State, k: &Kit, title: &str, edit: bool, narrow: bool, layer: &mut Vec<El>) -> El {
    let boards = s.boards();
    let now = boards.current().clone();
    let toggle = |m: DashMenu| {
        move |s: &mut State, _: &mut Tx| {
            s.dash.menu = if s.dash.menu.as_ref() == Some(&m) {
                None
            } else {
                Some(m.clone())
            }
        }
    };
    let mut pick = Menu::new("boards-menu")
        .open(s.dash.menu == Some(DashMenu::Boards))
        .on_close(|s: &mut State| s.dash.menu = None)
        .trigger(small(
            k,
            &format!("Dashboard: {}", now.name),
            "boards",
            toggle(DashMenu::Boards),
        ));
    for (i, b) in boards.list.iter().enumerate() {
        pick = pick.item(
            MenuItem::new(&*b.name)
                .key(format!("board-{i}"))
                .checked(i == boards.at)
                .on_select(move |s: &mut State| s.show_board(i)),
        );
    }
    let item = |label: &str, f: fn(&mut State)| {
        MenuItem::new(label).on_select(move |s: &mut State| {
            s.dash.menu = None;
            f(s);
        })
    };
    pick = pick
        .separator()
        .item(item("New dashboard…", State::ask_new_board).key("board-new"))
        .item(item("Duplicate", State::copy_board))
        .item(item("Rename…", State::ask_board_name))
        .item(MenuItem::new("Export to a file…").on_select_tx(|s: &mut State, tx| s.export_board(tx)))
        .item(MenuItem::new("Import from a file…").on_select_tx(|s: &mut State, tx| s.import_board(tx)))
        .separator()
        .item(
            item("Delete…", State::ask_delete_board)
                .danger(true)
                .disabled(boards.list.len() < 2),
        );
    let mut r = row()
        .w_full()
        .gap(8.0)
        .items_center()
        .flex_wrap()
        .child(
            text(title.to_string())
                .font(k.ty.body_medium)
                .color(k.c.text_base)
                .role("heading"),
        )
        .child(el().grow(1.0))
        .child(pick.build(k, layer));
    if !edit {
        let b = Button::new("Edit")
            .control_size(ControlSize::Small)
            .disabled(narrow)
            .on_press(|s: &mut State| s.dash.edit = true)
            .build(k)
            .key("dash-edit");
        return r.child(if narrow {
            b.help("Make the window wider to arrange widgets.")
        } else {
            b
        });
    }
    let mut density = Menu::new("density-menu")
        .open(s.dash.menu == Some(DashMenu::Density))
        .on_close(|s: &mut State| s.dash.menu = None)
        .trigger(small(k, "Spacing", "density", toggle(DashMenu::Density)));
    for (d, label) in DENSITIES.into_iter().zip(["Compact", "Normal", "Roomy"]) {
        density = density.item(MenuItem::new(label).checked(d == now.density).on_select(
            move |s: &mut State| {
                s.dash.menu = None;
                s.change_board(|b| b.density = d.into());
            },
        ));
    }
    r = r
        .child(small(k, "Add widget", "dash-add", |s, tx| {
            s.dash.gallery = Some(rune::TextEdit::new(""));
            tx.focus_when_shown("gallery-filter", false);
        }))
        .child(density.build(k, layer))
        .child(
            Button::new("Undo")
                .control_size(ControlSize::Small)
                .disabled(s.dash.undo.is_empty())
                .on_press(State::undo_board)
                .build(k)
                .key("dash-undo"),
        )
        .child(small(k, "Reset", "dash-reset", |s, _| {
            s.change_board(|b| b.layout = None)
        }));
    r.child(
        Button::new("Done")
            .variant(ButtonVariant::Submit)
            .control_size(ControlSize::Small)
            .on_press(|s: &mut State| s.dash.leave())
            .build(k)
            .key("dash-done"),
    )
}

fn tile(
    s: &State,
    k: &Kit,
    e: &Entry,
    [x, y, w, h]: [f32; 4],
    cell: (f32, f32),
    edit: bool,
    layer: &mut Vec<El>,
) -> El {
    let name = s.widget_title(e);
    let floating = s.dash.drag.as_ref().is_some_and(|d| d.id == e.id);
    let mut head = row().w_full().h(34.0).px(12.0).gap(8.0).items_center().child(
        text(name.clone())
            .font(k.ty.small_medium)
            .color(k.c.text_base)
            .role("heading")
            .truncate()
            .grow(1.0)
            .min_w(0.0),
    );
    let mut out = col()
        .key(format!("widget-{}", e.id))
        .absolute(x, y)
        .size(w, h)
        .radius(8.0)
        .border(1.0, k.c.border_muted)
        .fill(k.c.bg_base)
        .clip_rounded(8.0);
    if edit {
        let start = |resize: bool| {
            let id = e.id.clone();
            move |s: &mut State, d: &mut rune::Drag, _: &mut Tx| match d.phase {
                Phase::Down => {
                    s.dash.drag = Some(Drag {
                        id: id.clone(),
                        resize,
                        base: s.layout(),
                        dx: 0.0,
                        dy: 0.0,
                        cell,
                    })
                }
                Phase::Move => {
                    if let Some(g) = &mut s.dash.drag {
                        (g.dx, g.dy) = (d.dx, d.dy);
                    }
                }
                Phase::Up => {
                    if let Some(g) = s.dash.drag.take()
                        && !d.cancelled
                    {
                        s.set_layout(g.result());
                    }
                }
            }
        };
        head = head
            .cursor(Cursor::Grab)
            .on_drag(start(false))
            .key(format!("grab-{}", e.id));
        out = out.focusable(true).label(format!(
            "{name}. Arrow keys move it, Shift and arrow keys change its size, Delete removes it."
        ));
        out = out.on_key({
            let id = e.id.clone();
            move |s: &mut State, key, _| {
                let step = match key.key {
                    rune::Key::Left => (-1, 0),
                    rune::Key::Right => (1, 0),
                    rune::Key::Up => (0, -1),
                    rune::Key::Down => (0, 1),
                    rune::Key::Delete => {
                        s.remove_widget(&id);
                        return true;
                    }
                    rune::Key::Enter => {
                        s.set_widget(&id);
                        return true;
                    }
                    _ => return false,
                };
                s.step_widget(&id, key.mods.shift, step.0, step.1);
                true
            }
        });
        out = out.child(
            row()
                .w_full()
                .h(34.0)
                .min_h(34.0)
                .fill(k.c.layer_01)
                .items_center()
                .child(head.grow(1.0).min_w(0.0))
                .child(widget_menu(s, k, e, layer)),
        );
        out = out.child(
            col()
                .w_full()
                .grow(1.0)
                .min_h(0.0)
                .px(12.0)
                .pt(4.0)
                .pb(10.0)
                .child(content(s, k, e, h - 50.0).inert()),
        );
        out = out.child(
            el().key(format!("size-{}", e.id))
                .pin(None, None, Some(0.0), Some(0.0))
                .size(20.0, 20.0)
                .center()
                .cursor(Cursor::ResizeNwse)
                .child(rune::icon(&glyphs::RESIZE_GRIP, 12.0).color(k.c.icon_faint))
                .on_drag(start(true)),
        );
    } else {
        out = out.child(head).child(
            col()
                .key(format!("body-{}", e.id))
                .w_full()
                .grow(1.0)
                .min_h(0.0)
                .px(12.0)
                .pb(10.0)
                .scroll(ScrollSpec::default())
                .child(content(s, k, e, h - 50.0)),
        );
    }
    if floating {
        out = out.shadow(6.0, 24.0, Color::BLACK.alpha(0.35)).raise();
    }
    out
}

fn widget_menu(s: &State, k: &Kit, e: &Entry, layer: &mut Vec<El>) -> El {
    let which = DashMenu::Widget(e.id.clone());
    let many = s.widgets().iter().any(|w| w.kind == e.kind() && w.many);
    let mut menu = Menu::new(format!("widget-menu-{}", e.id))
        .open(s.dash.menu.as_ref() == Some(&which))
        .on_close(|s: &mut State| s.dash.menu = None)
        .trigger(
            Button::new("⋯")
                .variant(ButtonVariant::Ghost)
                .control_size(ControlSize::Small)
                .on_press(move |s: &mut State| s.dash.menu = Some(which.clone()))
                .build(k)
                .key(format!("widget-more-{}", e.id))
                .label("What to do with this widget"),
        );
    let item = |label: &str, f: fn(&mut State, &str)| {
        let id = e.id.clone();
        MenuItem::new(label).on_select(move |s: &mut State| {
            s.dash.menu = None;
            f(s, &id);
        })
    };
    if s.has_settings(e) {
        menu = menu.item(item("Settings…", State::set_widget));
    }
    if many {
        menu = menu.item(item("Duplicate", State::copy_widget));
    }
    menu.item(item("Move left", |s, id| s.step_widget(id, false, -1, 0)))
        .item(item("Move right", |s, id| s.step_widget(id, false, 1, 0)))
        .item(item("Move up", |s, id| s.step_widget(id, false, 0, -1)))
        .item(item("Move down", |s, id| s.step_widget(id, false, 0, 1)))
        .item(item("Wider", |s, id| s.step_widget(id, true, 1, 0)))
        .item(item("Narrower", |s, id| s.step_widget(id, true, -1, 0)))
        .separator()
        .item(item("Remove", State::remove_widget).danger(true))
        .build(k, layer)
}

fn gallery(s: &State, k: &Kit, layer: &mut Vec<El>) {
    let Some(q) = &s.dash.gallery else { return };
    let layout = s.layout();
    let words = q.text.to_lowercase();
    let mut list = col().w_full().gap(4.0);
    let mut any = false;
    for w in s.widgets() {
        let all = format!("{} {}", w.title, w.about).to_lowercase();
        if !words.split_whitespace().all(|q| all.contains(q)) {
            continue;
        }
        any = true;
        let there = !w.many && layout.iter().any(|e| e.id == w.kind);
        let note = if there {
            "On this dashboard"
        } else if w.many {
            "As many as you like"
        } else {
            ""
        };
        let kind = w.kind.clone();
        let mut r = row()
            .key(format!("add-{}", w.kind))
            .w_full()
            .px(10.0)
            .py(8.0)
            .gap(12.0)
            .radius(6.0)
            .items_center()
            .child(
                col()
                    .grow(1.0)
                    .min_w(0.0)
                    .gap(2.0)
                    .child(text(w.title.clone()).font(k.ty.small_medium).color(if there {
                        k.c.text_muted
                    } else {
                        k.c.text_base
                    }))
                    .child(muted(k, w.about)),
            )
            .child(text(note).font(k.ty.small).color(k.c.text_faint));
        if !there {
            r = r
                .hover_fill(k.c.hover)
                .focusable(true)
                .label(format!("Add {}", w.title))
                .on_press(move |s: &mut State| s.add_widget(&kind));
        }
        list = list.child(r);
    }
    if !any {
        list = list.child(muted(k, "Nothing matches."));
    }
    let body = col()
        .w_full()
        .padding(16.0)
        .gap(12.0)
        .child(
            TextInput::new(q)
                .label("Find a widget")
                .width(None)
                .placeholder("Find a widget")
                .leading_icon(&glyphs::SEARCH)
                .on_edit(|s: &mut State| match &mut s.dash.gallery {
                    Some(e) => e,
                    None => &mut s.scratch,
                })
                .build(k)
                .key("gallery-filter"),
        )
        .child(list);
    Dialog::new("gallery", "Add a widget")
        .open(true)
        .width(560.0)
        .fit()
        .body_scrollable(true)
        .on_close(|s: &mut State| s.dash.gallery = None)
        .child(body)
        .build(k, layer);
}

/// A line of a list in a widget: a mark, a name and details at the end.
fn entry(k: &Kit, mark: Option<El>, name: &str, details: &[&str]) -> El {
    let mut r = row().w_full().py(4.0).gap(8.0).radius(4.0).items_center();
    if let Some(m) = mark {
        r = r.child(m);
    }
    r = r.child(
        text(name.to_string())
            .font(k.ty.small)
            .color(k.c.text_base)
            .truncate()
            .grow(1.0)
            .min_w(0.0),
    );
    for d in details.iter().filter(|d| !d.is_empty()) {
        r = r.child(
            text(d.to_string())
                .font(k.ty.small)
                .color(k.c.text_muted)
                .truncate()
                .max_w(160.0),
        );
    }
    r
}

fn link(e: El, k: &Kit, label: String, to: Screen) -> El {
    e.hover_fill(k.c.hover)
        .focusable(true)
        .label(label)
        .on_press(move |s: &mut State| s.go(to.clone()))
}

fn guest(s: &State, k: &Kit, vm: &Vm, place: &str, details: &[&str]) -> El {
    let r = entry(k, Some(dot(k, vm.state())), &vm.name, details);
    let r = link(
        r,
        k,
        format!("{}, {}", vm.name, vm.status_text()),
        Screen::Vm(vm.key()),
    );
    guest_handlers(s, r, vm.key(), Some(format!("w-{place}-{}", vm.key())))
}

/// A part of a whole as a bar.
fn meter(k: &Kit, part: f32, color: Color) -> El {
    let part = if part.is_finite() {
        part.clamp(0.0, 1.0)
    } else {
        0.0
    };
    el().h(6.0)
        .radius(3.0)
        .fill(k.c.layer_02)
        .clip_rounded(3.0)
        .child(el().h_full().w_frac(part).radius(3.0).fill(color))
}

fn content(s: &State, k: &Kit, e: &Entry, height: f32) -> El {
    let list = |rows: Vec<El>, none: &str| {
        if rows.is_empty() {
            muted(k, none)
        } else {
            col().w_full().children(rows)
        }
    };
    let f = &s.fleet;
    let kind = e.kind();
    if let Some(path) = s.widget_path(e) {
        return match s.data.get(&path) {
            None => muted(k, "Loading…"),
            Some(Err(why)) => muted(k, format!("Not available: {why}")),
            Some(Ok(d)) => data(s, k, e, d, height),
        };
    }
    match kind {
        "info" => {
            let Screen::Node(name) = &s.screen else {
                return el();
            };
            let Some(n) = f.nodes.iter().find(|n| n.name == *name) else {
                return muted(k, "This node is gone.");
            };
            let vms = f.vms.iter().filter(|v| v.node == n.name).count();
            let cts = f.cts.iter().filter(|c| c.node == n.name).count();
            col()
                .w_full()
                .gap(6.0)
                .child(fact(k, "Status", if n.ready { "Ready" } else { "Not ready" }))
                .child(fact(k, "Roles", &*n.roles))
                .child(fact(k, "Kubelet", &*n.kubelet))
                .child(fact(k, "Architecture", &*n.arch))
                .child(fact(k, "Virtual machines", vms.to_string()))
                .child(fact(k, "Containers", cts.to_string()))
        }
        "capacity" => {
            let on: Vec<&Vm> = f.vms.iter().filter(|v| v.ready).collect();
            let mem: f64 = on.iter().map(|v| crate::state::quantity(&v.mem)).sum();
            let cpu: u32 = on.iter().map(|v| v.cpu).sum();
            let vms = f.vms.iter().filter(|v| !v.is_template).count();
            col()
                .w_full()
                .gap(6.0)
                .child(
                    link(
                        fact(k, "Virtual machines", format!("{} running of {vms}", on.len())),
                        k,
                        "Virtual machines".into(),
                        Screen::Guests,
                    )
                    .key("cap-vms"),
                )
                .child(
                    link(
                        fact(
                            k,
                            "Containers",
                            format!(
                                "{} running of {}",
                                f.cts.iter().filter(|c| c.running()).count(),
                                f.cts.len()
                            ),
                        ),
                        k,
                        "Containers".into(),
                        Screen::Containers,
                    )
                    .key("cap-cts"),
                )
                .child(fact(
                    k,
                    "Nodes",
                    format!(
                        "{} ready of {}",
                        f.nodes.iter().filter(|n| n.ready).count(),
                        f.nodes.len()
                    ),
                ))
                .child(fact(
                    k,
                    "Allowed to guests",
                    format!("{cpu} vCPU, {}", bytes(mem)),
                ))
        }
        "alerts" => {
            let rows = s.alerts().into_iter().map(|a| {
                row()
                    .w_full()
                    .py(4.0)
                    .gap(8.0)
                    .items_center()
                    .child(rune::icon(&glyphs::WARNING, 14.0).color(k.c.danger.icon))
                    .child(
                        text(a)
                            .font(k.ty.small)
                            .color(k.c.text_base)
                            .wrap()
                            .grow(1.0)
                            .min_w(0.0),
                    )
            });
            list(rows.collect(), "Nothing needs attention.")
        }
        "tasks" => {
            let rows =
                f.tasks.iter().take(20).map(|t| {
                    task_row(k, &t.status, &format!("{} {}", t.action, t.target), &t.error, "").py(3.0)
                });
            list(rows.collect(), "Nothing has run since the server started.")
        }
        "states" => {
            let vms: Vec<Group> = f
                .vms
                .iter()
                .filter(|v| {
                    !v.is_template && (e.opt("namespace").is_empty() || v.namespace == e.opt("namespace"))
                })
                .map(Vm::group)
                .collect();
            col().w_full().children(Group::ALL.map(|(_, label, g)| {
                let n = vms.iter().filter(|v| **v == g).count();
                row()
                    .w_full()
                    .py(5.0)
                    .gap(8.0)
                    .items_center()
                    .child(text(label).font(k.ty.small).color(k.c.text_base).w(76.0))
                    .child(
                        text(n.to_string())
                            .font(k.ty.small_medium)
                            .color(k.c.text_base)
                            .w(32.0)
                            .align(rune::Align::End),
                    )
                    .child(meter(k, n as f32 / vms.len().max(1) as f32, group_color(k, g)).grow(1.0))
            }))
        }
        "guests" => {
            let rows = s.guests_of(e);
            let more = rows.len().saturating_sub(100);
            let mut rows: Vec<El> = rows
                .into_iter()
                .take(100)
                .map(|v| guest(s, k, v, &e.id, &[v.status_text(), v.place()]))
                .collect();
            if more > 0 {
                rows.push(muted(k, format!("and {more} more")));
            }
            list(rows, "No guest matches.")
        }
        "guest" => {
            let Some(vm) = s.vm(e.opt("vm")) else {
                return muted(k, "This guest is not in the fleet now.");
            };
            let (open, look) = (vm.key(), vm.key());
            let console = vm.capabilities.vnc || vm.capabilities.tty;
            let mut links = row().gap(8.0).child(small(
                k,
                "Details",
                &format!("w-details-{}", e.id),
                move |s, _| s.go(Screen::Vm(open.clone())),
            ));
            if console && vm.running {
                links = links.child(small(
                    k,
                    "Console",
                    &format!("w-console-{}", e.id),
                    move |s, _| s.open_guest(&look),
                ));
            }
            col()
                .w_full()
                .gap(6.0)
                .child(
                    row().gap(8.0).items_center().child(status(k, vm)).child(
                        text(&*vm.ip)
                            .font(k.ty.small)
                            .color(k.c.text_base)
                            .selectable(true),
                    ),
                )
                .child(muted(k, format!("{} vCPU, {}", vm.cpu, vm.mem)))
                .child(links)
        }
        "nodes" => {
            let rows = f.nodes.iter().map(|n| {
                let here = f.vms.iter().filter(|v| v.node == n.name).count();
                let mark = el().size(8.0, 8.0).radius(4.0).fill(if n.ready {
                    k.c.success.icon
                } else {
                    k.c.danger.icon
                });
                let state = if n.ready { "ready" } else { "not ready" };
                link(
                    entry(k, Some(mark), &n.name, &[state, &format!("{here} guests")]),
                    k,
                    format!("{}, {state}", n.name),
                    Screen::Node(n.name.clone()),
                )
                .key(format!("w-node-{}", n.name))
            });
            list(rows.collect(), "No nodes. Guests run on this machine.")
        }
        "power" => {
            let rows = f.hosts.iter().map(|h| {
                let mut r = entry(k, None, &h.name, &[&h.state]);
                for a in &h.actions {
                    let (host, action) = (h.clone(), a.clone());
                    r = r.child(
                        Button::new(if a == "stop" { "Power off" } else { "Start" })
                            .control_size(ControlSize::Small)
                            .disabled(s.read_only())
                            .on_press(move |s: &mut State| s.host_power(host.clone(), action.clone()))
                            .build(k)
                            .key(format!("w-host-{a}-{}", h.name)),
                    );
                }
                r
            });
            list(rows.collect(), "No machines.")
        }
        "note" => note(k, e.opt("text")),
        "guest-chart" => muted(k, "This guest is not in the fleet now."),
        _ => muted(
            k,
            "This client does not have this widget. The extension that adds it can be missing.",
        ),
    }
}

pub fn group_color(k: &Kit, g: Group) -> Color {
    match g {
        Group::Running => k.c.success.icon,
        Group::Starting => k.c.warning.icon,
        Group::Paused => k.c.info.icon,
        Group::Stopped => k.c.icon_faint,
        Group::Failed => k.c.danger.icon,
    }
}

fn data(s: &State, k: &Kit, e: &Entry, d: &Data, height: f32) -> El {
    match d {
        Data::History(h) => {
            let mem = e.kind() == "mem" || e.opt("metric") == "mem";
            chart(s, k, &format!("w-{}", e.id), h, mem, (height - 56.0).max(60.0))
        }
        Data::Top(rows) => {
            let mem = e.kind() == "top-mem";
            let value = |t: &crate::model::TopVm| if mem { t.mem } else { t.cpu };
            let most = rows.iter().map(value).fold(1.0, f64::max);
            if rows.is_empty() {
                return muted(k, "No measurements yet.");
            }
            col().w_full().children(rows.iter().map(|t| {
                let v = value(t);
                let r = row()
                    .w_full()
                    .py(5.0)
                    .gap(8.0)
                    .radius(4.0)
                    .items_center()
                    .child(
                        text(&*t.name)
                            .font(k.ty.small)
                            .color(k.c.text_base)
                            .truncate()
                            .grow(1.0)
                            .w(0.0),
                    )
                    .child(meter(k, (v / most) as f32, k.c.text_accent).grow(1.0).w(0.0))
                    .child(
                        text(if mem { bytes(v) } else { cores(v) })
                            .font(k.ty.small)
                            .color(k.c.text_muted)
                            .w(72.0)
                            .align(rune::Align::End),
                    );
                match s
                    .fleet
                    .vms
                    .iter()
                    .find(|v| v.name == t.name && v.namespace == t.namespace)
                {
                    Some(vm) => guest_handlers(
                        s,
                        link(r, k, t.name.clone(), Screen::Vm(vm.key())),
                        vm.key(),
                        Some(format!("w-{}-{}", e.id, vm.key())),
                    ),
                    None => r,
                }
            }))
        }
        Data::Volumes(v) if v.is_empty() => muted(k, "There are no imported disks."),
        Data::Volumes(v) => col().w_full().children(v.iter().map(|d| {
            let state = if d.phase == "Succeeded" {
                "ready".to_string()
            } else {
                format!("{} {}", d.phase, d.progress)
            };
            entry(k, None, &d.name, &[&d.size, &state])
        })),
        Data::Checks(c) => {
            let bad: Vec<_> = c.iter().filter(|c| !c.ok).collect();
            if bad.is_empty() {
                return muted(k, format!("All {} checks pass.", c.len()));
            }
            col().w_full().children(bad.into_iter().map(|c| {
                link(
                    entry(
                        k,
                        Some(rune::icon(&glyphs::WARNING, 14.0).color(k.c.danger.icon)),
                        &c.name,
                        &[],
                    ),
                    k,
                    c.name.clone(),
                    Screen::Doctor,
                )
                .key(format!("w-check-{}", c.name))
            }))
        }
        Data::Document(d) => pages::document(k, d),
    }
}

/// A person's own text. Web addresses are links, and the rest is as typed.
fn note(k: &Kit, t: &str) -> El {
    let is_link = |w: &str| w.starts_with("https://") || w.starts_with("http://");
    col().w_full().gap(2.0).children(t.lines().map(|line| {
        if !line.split_whitespace().any(is_link) {
            return text(if line.is_empty() {
                " ".into()
            } else {
                line.to_string()
            })
            .font(k.ty.small)
            .color(k.c.text_base)
            .wrap()
            .selectable(true);
        }
        row()
            .w_full()
            .flex_wrap()
            .gap(4.0)
            .children(line.split_whitespace().map(|w| {
                let t = text(w.to_string()).font(k.ty.small);
                if is_link(w) {
                    t.color(k.c.text_accent).href(w)
                } else {
                    t.color(k.c.text_base)
                }
            }))
    }))
}

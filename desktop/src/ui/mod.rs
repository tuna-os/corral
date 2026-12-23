//! The view: the window's frame and the pieces that every page uses.

mod connect;
mod console;
mod overlay;
mod pages;
mod vm;

pub use console::{key as console_key, paste, set_full_screen};
pub use overlay::open_palette;

use crate::guests::Act;
use crate::model::{Power, Sample, Vm, bytes, cores};
use crate::state::{Screen, State, VM_TABS};
use rune::{Color, Cx, DragPayload, El, ScrollSpec, Tx, col, el, row, text};
use rune_kit::{
    Badge, BadgeVariant, Button, ButtonVariant, ControlSize, Kit, LineChart, Sidebar, SidebarRow,
    SidebarSection, SplitView, glyphs,
};

/// Guests on their way to a node or a pool.
#[derive(Clone)]
pub struct Dragged(pub Vec<String>);

/// Corral's orange, in steps that keep text readable on it and as text.
fn kit(dark: bool) -> Kit {
    let mut k = Kit::neutral(dark);
    let hex = |n: u32| Color::srgb(n);
    if dark {
        k.c.bg_accent = hex(0xf0883e);
        k.c.bg_icon_button_contrast = hex(0xf0883e);
        k.c.submit_fg = hex(0x1b1006);
        k.c.submit_icon = hex(0x1b1006);
        k.c.text_accent = hex(0xf5a263);
    } else {
        k.c.bg_accent = hex(0xad4e08);
        k.c.bg_icon_button_contrast = hex(0xad4e08);
        k.c.text_accent = hex(0xa04606);
        // The track of a switch that is off. The kit's own is white on white here.
        k.c.layer_04 = hex(0xc2c5cc);
    }
    k.c.border_focus = k.c.text_accent;
    k
}

pub fn view(s: &State, cx: &mut Cx<State>) -> El {
    // Without this, Return does nothing on a focused button, as on a Mac.
    cx.press_on_return();
    let k = &kit(s.dark(cx.system_dark()));
    let mut layer = Vec::new();
    let body = if s.client.is_none() {
        connect::view(s, k)
    } else if let Some(c) = s.consoles.first().filter(|_| s.full_screen) {
        console::full_screen(s, c, k, &mut layer)
    } else {
        shell(s, k, &mut layer)
    };
    overlay::build(s, k, &mut layer);
    rune_kit::root(body.fill(k.c.page), layer).on_window_focus(|s: &mut State, on, _| {
        // The guest never hears the key-up of a key that is let go in another window.
        if !on && let Some(id) = s.focused_console {
            s.on_console(id, crate::console::Console::release);
        }
    })
}

fn shell(s: &State, k: &Kit, layer: &mut Vec<El>) -> El {
    let page = match &s.screen {
        Screen::Overview => pages::overview(s, k),
        Screen::Guests => pages::guests(s, k, layer),
        Screen::Containers => pages::containers(s, k),
        Screen::Node(n) => pages::node(s, k, n),
        Screen::Vm(key) => vm::view(s, k, key, layer),
        Screen::Ct(key) => pages::container(s, k, key),
        Screen::Storage => pages::storage(s, k),
        Screen::Pools => pages::pools(s, k),
        Screen::Hosts => pages::hosts(s, k),
        Screen::Desktops => pages::desktops(s, k),
        Screen::Doctor => pages::doctor(s, k),
        Screen::Extensions => pages::extensions(s, k),
        Screen::Multiview => console::multiview(s, k),
        Screen::Settings => pages::settings(s, k),
    };
    let mut main = col()
        .w_full()
        .h_full()
        .min_h(0.0)
        .fill(k.c.bg_base)
        .child(top_bar(s, k));
    if let Some(why) = &s.offline {
        main = main.child(banner(
            k,
            true,
            "The server does not answer. This page shows the last known state.",
            why,
        ));
    }
    if s.read_only() {
        main = main.child(banner(
            k,
            false,
            "You can look at this server but not change it.",
            "",
        ));
    }
    main = main.child(col().w_full().grow(1.0).min_h(0.0).child(page));
    if s.show_tasks {
        main = main.child(tasks(s, k));
    }
    SplitView::new(main)
        .sidebar(&s.sidebar, |s: &mut State| &mut s.sidebar, sidebar(s, k))
        .titlebar(false)
        .flat_main(true)
        .build(k)
}

fn banner(k: &Kit, bad: bool, title: &str, detail: &str) -> El {
    let c = if bad { &k.c.danger } else { &k.c.info };
    row()
        .w_full()
        .px(16.0)
        .py(8.0)
        .gap(8.0)
        .items_center()
        .fill(c.bg)
        .child(rune::icon(&glyphs::WARNING, 14.0).color(c.icon))
        .child(text(title).font(k.ty.small_medium).color(k.c.text_base))
        .child(
            text(detail)
                .font(k.ty.small)
                .color(k.c.text_muted)
                .truncate()
                .grow(1.0)
                .min_w(0.0),
        )
}

fn top_bar(s: &State, k: &Kit) -> El {
    let title = match &s.screen {
        Screen::Overview => "Overview",
        Screen::Guests => "Virtual machines",
        Screen::Containers => "Containers",
        Screen::Node(_) => "Node",
        Screen::Vm(_) => "Virtual machine",
        Screen::Ct(_) => "Container",
        Screen::Storage => "Storage and images",
        Screen::Pools => "Pools",
        Screen::Hosts => "Host power",
        Screen::Desktops => "Desktops",
        Screen::Doctor => "Doctor",
        Screen::Extensions => "Extensions",
        Screen::Multiview => "Multiview",
        Screen::Settings => "Settings",
    };
    let running = s.watches.iter().filter(|w| w.task.status == "running").count();
    let tasks = if running > 0 {
        format!("Tasks ({running} running)")
    } else {
        "Tasks".into()
    };
    row()
        .w_full()
        .h(48.0)
        .px(16.0)
        .gap(8.0)
        .items_center()
        .border_sides([0.0, 0.0, 1.0, 0.0], k.c.border_muted)
        .child(
            Button::new("Back")
                .variant(ButtonVariant::Ghost)
                .control_size(ControlSize::Small)
                .disabled(s.back.is_empty())
                .on_press(State::go_back)
                .build(k)
                .key("back"),
        )
        .child(
            text(title)
                .font(k.ty.body_medium)
                .color(k.c.text_base)
                .role("heading"),
        )
        .child(el().grow(1.0))
        .child(small(
            k,
            "Search and commands",
            "palette-open",
            |s: &mut State, tx: &mut Tx| overlay::open_palette(s, tx),
        ))
        .child(small(k, &tasks, "tasks-open", |s: &mut State, _: &mut Tx| {
            s.show_tasks = !s.show_tasks
        }))
        .child(
            Button::new("New VM")
                .variant(ButtonVariant::Submit)
                .control_size(ControlSize::Small)
                .icon(&glyphs::PLUS)
                .disabled(s.read_only())
                .on_press(State::ask_create_vm)
                .build(k)
                .key("new-vm"),
        )
}

fn sidebar(s: &State, k: &Kit) -> El {
    let link = |label: &str, screen: Screen, count: Option<usize>| {
        let on = s.screen == screen;
        let key = format!("nav-{label}");
        let mut r = SidebarRow::new(label)
            .selected(on)
            .on_select(move |s: &mut State, _| s.go(screen.clone()));
        if let Some(n) = count {
            r = r.detail(n.to_string());
        }
        r.build(k).key(key)
    };
    let mut links = vec![
        link("Overview", Screen::Overview, None),
        link("Virtual machines", Screen::Guests, Some(s.fleet.vms.len())),
        link("Containers", Screen::Containers, Some(s.fleet.cts.len())),
        link("Multiview", Screen::Multiview, None),
        link("Storage and images", Screen::Storage, None),
        link("Pools", Screen::Pools, None),
    ];
    if !s.fleet.hosts.is_empty() {
        links.push(link("Host power", Screen::Hosts, None));
    }
    links.extend([
        link("Desktops", Screen::Desktops, None),
        link("Doctor", Screen::Doctor, None),
        link("Extensions", Screen::Extensions, None),
        link("Settings", Screen::Settings, None),
    ]);
    let mut bar = Sidebar::new()
        .label("Corral")
        .header(
            col()
                .px(8.0)
                .py(8.0)
                .child(text("Corral").font(k.ty.body_medium).color(k.c.text_base))
                .child(
                    text(
                        s.client
                            .as_ref()
                            .map(|c| c.base().to_string())
                            .unwrap_or_default(),
                    )
                    .font(k.ty.text_xsmall)
                    .color(k.c.text_faint)
                    .truncate(),
                ),
        )
        .section(SidebarSection::new("Server").key("sec-server").rows(links));
    if !s.fleet.nodes.is_empty() {
        let rows = s.fleet.nodes.iter().map(|n| {
            let (name, target) = (n.name.clone(), n.name.clone());
            let refuse = if n.ready { None } else { Some("not ready") };
            let on = s.screen == Screen::Node(n.name.clone());
            let r = SidebarRow::new(&*n.name)
                .selected(on)
                .detail(refuse.unwrap_or_default())
                .on_select(move |s: &mut State, _| s.go(Screen::Node(name.clone())))
                .build(k)
                .key(format!("node-{}", n.name));
            // D1: a drop opens the migrate dialog with this node filled in.
            if refuse.is_some() || s.read_only() {
                return r;
            }
            let to = target.clone();
            r.on_payload_drop_as(move |s: &mut State, d: &Dragged, _, _| s.drop_on_node(&d.0, &target))
                .accepts_payload(move |s: &State, p: &DragPayload| {
                    p.downcast_ref::<Dragged>()
                        .is_some_and(|d| s.guests(&d.0).iter().any(|v| v.node != to))
                })
        });
        bar = bar.section(
            SidebarSection::new("Nodes")
                .key("sec-nodes")
                .rows(rows.collect::<Vec<_>>()),
        );
    }
    if !s.fleet.folders.is_empty() {
        let rows = s.fleet.folders.iter().map(|f| {
            let path = f.path.clone();
            let r = SidebarRow::new(&*f.path)
                .detail(f.members.len().to_string())
                .on_select(|s: &mut State, _| s.go(Screen::Pools))
                .build(k)
                .key(format!("pool-{}", f.path));
            if s.read_only() { r } else { pool_target(r, path) }
        });
        bar = bar.section(
            SidebarSection::new("Pools")
                .key("sec-pools")
                .rows(rows.collect::<Vec<_>>()),
        );
    }
    let mut vms: Vec<&Vm> = s.fleet.vms.iter().collect();
    vms.sort_by(|a, b| a.name.cmp(&b.name));
    let rows = vms.into_iter().map(|vm| {
        let (key, open) = (vm.key(), vm.key());
        let r = SidebarRow::new(&*vm.name)
            .selected(s.screen == Screen::Vm(vm.key()))
            .avatar(dot(k, vm.state()))
            .on_select(move |s: &mut State, _| s.go(Screen::Vm(key.clone())))
            .on_double_click(move |s: &mut State, _| s.open_guest(&open))
            .build(k)
            .label(format!("{}, {}", vm.name, vm.status_text()));
        guest_handlers(s, r, vm.key(), Some(format!("tree-{}", vm.key())))
    });
    bar.section(
        SidebarSection::new("Guests")
            .key("sec-guests")
            .rows(rows.collect::<Vec<_>>()),
    )
    .build(k)
}

/// D2: a drop on a pool moves the guests there at once.
fn pool_target(e: El, path: String) -> El {
    e.on_payload_drop_as(move |s: &mut State, d: &Dragged, _, _| {
        let vms = s.guests(&d.0);
        s.move_to_pool(vms, &path);
    })
}

/// The right-click menu and the drag that every guest has, wherever it shows.
fn guest_handlers(s: &State, e: El, key: String, id: Option<String>) -> El {
    let menu = key.clone();
    let label = match s.vm_table.selected_len() {
        n if n > 1 && s.vm_table.is_selected(&key) => format!("{n} guests"),
        _ => s.vm(&key).map(|v| v.name.clone()).unwrap_or_default(),
    };
    let e = match id {
        Some(id) => e.key(id),
        None => e,
    };
    e.drag_preview_label(label)
        .on_secondary_press(move |s: &mut State, at, _| {
            // F5: the menu is for the whole selection if this guest is in it. F4: it never changes the selection.
            let keys = if s.vm_table.is_selected(&menu) {
                s.vm_table.selected().map(str::to_string).collect()
            } else {
                vec![menu.clone()]
            };
            s.menu = Some((keys, at));
        })
        .draggable(move |s: &State| {
            let keys = if s.vm_table.is_selected(&key) {
                s.vm_table.selected().map(str::to_string).collect()
            } else {
                vec![key.clone()]
            };
            Some(DragPayload::new(Dragged(keys)))
        })
}

fn tasks(s: &State, k: &Kit) -> El {
    let mut list = col().w_full().gap(4.0);
    for w in &s.watches {
        let last = w
            .task
            .log
            .trim_end()
            .lines()
            .last()
            .unwrap_or_default()
            .to_string();
        list = list.child(task_row(
            k,
            &w.task.status,
            &w.title,
            if w.task.error.is_empty() {
                &last
            } else {
                &w.task.error
            },
            "",
        ));
    }
    for t in s.fleet.tasks.iter().take(60) {
        let who = if t.user.is_empty() {
            t.target.clone()
        } else {
            format!("{} by {}", t.target, t.user)
        };
        list = list.child(task_row(
            k,
            &t.status,
            &format!("{}: {who}", t.action),
            &t.error,
            &t.duration,
        ));
    }
    if s.watches.is_empty() && s.fleet.tasks.is_empty() {
        list = list.child(muted(k, "Nothing has run since the server started."));
    }
    col()
        .w_full()
        .h(200.0)
        .key("tasks")
        .border_sides([1.0, 0.0, 0.0, 0.0], k.c.border_muted)
        .fill(k.c.layer_01)
        .child(scroller("tasks-scroll", col().w_full().padding(12.0).child(list)))
}

fn task_row(k: &Kit, status: &str, title: &str, detail: &str, took: &str) -> El {
    let (label, variant) = match status {
        "ok" | "done" => ("Done", BadgeVariant::Success),
        "error" => ("Failed", BadgeVariant::Danger),
        _ => ("Running", BadgeVariant::Warning),
    };
    row()
        .w_full()
        .gap(8.0)
        .items_center()
        .child(Badge::new(label).variant(variant).build(k))
        .child(text(title).font(k.ty.small).color(k.c.text_base))
        .child(
            text(detail)
                .font(k.ty.small)
                .color(k.c.text_muted)
                .truncate()
                .grow(1.0)
                .min_w(0.0),
        )
        .child(text(took).font(k.ty.small).color(k.c.text_faint))
}

// ── Pieces ──────────────────────────────────────────────────────

fn small(k: &Kit, label: &str, key: &str, f: impl Fn(&mut State, &mut Tx) + 'static) -> El {
    Button::new(label)
        .control_size(ControlSize::Small)
        .on_press(f)
        .build(k)
        .key(key)
}

fn muted(k: &Kit, t: impl Into<String>) -> El {
    text(t.into()).font(k.ty.small).color(k.c.text_muted).wrap()
}

/// The page's scrolling body.
fn page() -> El {
    col().w_full().padding(20.0).gap(16.0)
}

fn scroller(key: &str, content: El) -> El {
    col()
        .key(key)
        .w_full()
        .grow(1.0)
        .min_h(0.0)
        .scroll(ScrollSpec::default())
        .child(content)
}

fn card(k: &Kit, title: &str, content: El) -> El {
    col()
        .w_full()
        .padding(16.0)
        .gap(12.0)
        .radius(8.0)
        .border(1.0, k.c.border_muted)
        .child(
            text(title)
                .font(k.ty.ui_medium)
                .color(k.c.text_base)
                .role("heading"),
        )
        .child(content)
}

/// A label and its value on one line.
fn fact(k: &Kit, label: &str, value: impl Into<String>) -> El {
    let value = value.into();
    let value = if value.is_empty() {
        "–".to_string()
    } else {
        value
    };
    row()
        .w_full()
        .gap(12.0)
        .child(text(label).font(k.ty.small).color(k.c.text_muted).w(140.0))
        .child(
            text(value)
                .font(k.ty.small)
                .color(k.c.text_base)
                .wrap()
                .selectable(true)
                .grow(1.0)
                .min_w(0.0),
        )
}

fn power_color(k: &Kit, p: Power) -> Color {
    match p {
        Power::On => k.c.success.icon,
        Power::Off => k.c.icon_faint,
        Power::Paused => k.c.info.icon,
        Power::Changing => k.c.warning.icon,
    }
}

/// Shape as well as colour: a ring means that the guest is off.
fn dot(k: &Kit, p: Power) -> El {
    let c = power_color(k, p);
    let d = el().size(8.0, 8.0);
    match p {
        Power::Off => d.radius(4.0).border(1.5, c),
        Power::Paused => d.radius(1.0).fill(c),
        _ => d.radius(4.0).fill(c),
    }
}

fn status(k: &Kit, vm: &Vm) -> El {
    let variant = match vm.state() {
        Power::On => BadgeVariant::Success,
        Power::Off => BadgeVariant::Neutral,
        Power::Paused => BadgeVariant::Subtle,
        Power::Changing => BadgeVariant::Warning,
    };
    Badge::new(if vm.is_template {
        "Template"
    } else {
        vm.status_text()
    })
    .variant(variant)
    .build(k)
}

/// Processor and memory use, one chart each, because their units differ.
fn usage(s: &State, k: &Kit, history: &[Sample]) -> El {
    if history.len() < 2 {
        return muted(k, "No measurements yet.");
    }
    let last = history.last().map_or(0, |h| h.t);
    let ago: Vec<String> = history
        .iter()
        .map(|h| match (last - h.t) / 60_000 {
            0 => "now".into(),
            m => format!("{m} min ago"),
        })
        .collect();
    let chart = |i: usize, title: &str, values: Vec<f32>, units: [(f32, &'static str); 2]| {
        let now = values.last().copied().unwrap_or(0.0);
        let top = values.iter().copied().fold(0.0, f32::max) * 1.15;
        // The axis counts in the unit that it shows, so its steps are round numbers.
        let (size, unit) = units[usize::from(top >= units[1].0)];
        let values: Vec<f32> = values.into_iter().map(|v| v / size).collect();
        let format = move |v: f32| format!("{} {unit}", (v * 10.0).round() / 10.0);
        col()
            .grow(1.0)
            .min_w(260.0)
            .gap(6.0)
            .child(
                row()
                    .w_full()
                    .justify_between()
                    .child(text(title).font(k.ty.small).color(k.c.text_muted))
                    .child(
                        text(format(now / size))
                            .font(k.ty.small_medium)
                            .color(k.c.text_base),
                    ),
            )
            .child(
                LineChart::new(format!("chart-{i}"))
                    .label(title)
                    .labels(ago.clone())
                    .max_x_labels(5)
                    .series_colored(title, values, k.c.text_accent)
                    .range(0.0, (top / size).max(0.1))
                    .height(150.0)
                    .format(format)
                    .hovered(s.chart_hover[i])
                    .on_hover(move |s: &mut State, at| s.chart_hover[i] = at)
                    .build(k),
            )
    };
    row()
        .w_full()
        .gap(24.0)
        .flex_wrap()
        .child(chart(
            0,
            "Processor",
            history.iter().map(|h| h.cpu as f32).collect(),
            [(1.0, "millicores"), (1000.0, "cores")],
        ))
        .child(chart(
            1,
            "Memory",
            history.iter().map(|h| h.mem as f32).collect(),
            [(1_048_576.0, "MiB"), (1_073_741_824.0, "GiB")],
        ))
}

fn act_button(s: &State, k: &Kit, vm: &Vm, act: Act) -> El {
    let blocked = act.blocked(s, vm);
    let key = vm.key();
    let variant = if act == Act::Start {
        ButtonVariant::Submit
    } else {
        ButtonVariant::Neutral
    };
    let b = Button::new(act.label())
        .variant(variant)
        .control_size(ControlSize::Small)
        .disabled(blocked.is_some())
        .on_press(move |s: &mut State| s.act(act, std::slice::from_ref(&key)))
        .build(k)
        .key(format!("act-{act:?}"));
    match blocked {
        Some(why) => b.help(why),
        None => b,
    }
}

impl State {
    fn drop_on_node(&mut self, keys: &[String], node: &str) {
        let (fit, not): (Vec<Vm>, Vec<Vm>) = self.guests(keys).into_iter().partition(|v| {
            Act::Migrate.applies(v) && Act::Migrate.blocked(self, v).is_none() && v.node != node
        });
        if fit.is_empty() {
            let why = not
                .iter()
                .find_map(|v| Act::Migrate.blocked(self, v))
                .unwrap_or("Only a running cluster guest can move to a node.".into());
            return self.notify(crate::state::Tone::Info, format!("Cannot migrate to {node}"), why);
        }
        self.ask_migrate(fit, node);
    }

    pub fn set_tab(&mut self, i: usize) {
        self.vm_tab = i.min(VM_TABS.len() - 1);
        let screen = self.screen.clone();
        self.go(screen);
    }
}

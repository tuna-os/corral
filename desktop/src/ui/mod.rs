//! The view: the window's frame and the pieces that every page uses.

mod accent;
mod connect;
mod console;
mod dash;
mod dock;
mod fleet;
mod menus;
mod overlay;
mod pages;
mod settings;
mod tree;
mod vm;

pub use console::{key as console_key, open_window, paste, set_full_screen};
use dock::task_row;
use menus::target_handler;
pub use overlay::open_palette;
pub use pages::COLUMNS;
pub use tree::VIEWS as TREE_VIEWS;

use crate::guests::Act;
use crate::model::{Power, Sample, Vm, bytes, cores};
use crate::state::{MAIN, REMOTE_TAB, Screen, State, VM_TABS, window_of};
use rune::{Color, Cx, DragPayload, El, ScrollSpec, Tx, col, el, row, text};
use rune_kit::{
    Badge, BadgeVariant, Button, ButtonVariant, ControlSize, Kit, LineChart, Sidebar, SidebarRow,
    SidebarSection, SplitView, glyphs,
};

/// Guests on their way to a node or a pool.
#[derive(Clone)]
pub struct Dragged(pub Vec<String>);

/// The look: the theme, the accent colour and the size of text.
fn kit(s: &State, dark: bool) -> Kit {
    let mut k = Kit::neutral(dark);
    let hex = |n: u32| Color::srgb(n);
    let colour = [&s.config.accent, &s.fleet.theme.accent]
        .into_iter()
        .find_map(|c| crate::config::colour(c));
    let a = accent::derive(colour.unwrap_or(0xf0883e), dark);
    k.c.bg_accent = hex(a.fill);
    k.c.bg_icon_button_contrast = hex(a.fill);
    k.c.submit_fg = hex(a.on_fill);
    k.c.submit_icon = hex(a.on_fill);
    k.c.text_accent = hex(a.text);
    if !dark {
        // The track of a switch that is off. The kit's own is white on white here.
        k.c.layer_04 = hex(0xc2c5cc);
    }
    k.c.border_focus = k.c.text_accent;
    if s.config.text_size == 100 {
        k
    } else {
        k.with_text_scale(s.config.text_size as f32 / 100.0)
    }
}

/// What every window does before it draws.
fn start(s: &State, cx: &mut Cx<State>) -> Kit {
    // Without this, Return does nothing on a focused button, as on a Mac.
    cx.press_on_return();
    if s.config.motion != "system" {
        cx.reduced_motion(s.config.motion == "off");
    }
    kit(s, s.dark(cx.system_dark()))
}

fn window(s: &State, k: &Kit, key: &str, body: El, mut layer: Vec<El>) -> El {
    // A dialog or a message shows once, in the window that a person used last.
    if s.active == key {
        overlay::build(s, k, &mut layer);
    }
    rune_kit::root(body.fill(k.c.page), layer).on_window_focus(|s: &mut State, on, tx: &mut Tx| {
        let key = window_of(tx);
        if on {
            s.active = key;
        } else if let Some(c) = s.focused(&key) {
            // The guest never hears the key-up of a key that is let go in another window.
            c.release();
        }
    })
}

pub fn view(s: &State, cx: &mut Cx<State>) -> El {
    let k = &start(s, cx);
    let wide = cx.window_width();
    let mut layer = Vec::new();
    let full = s.consoles.iter().find(|c| c.window == MAIN);
    let body = if s.client.is_none() {
        connect::view(s, k)
    } else if let Some(c) = full.filter(|_| s.full_screen.contains(MAIN)) {
        console::full_screen(s, c, k, &mut layer)
    } else {
        shell(s, k, wide, &mut layer)
    };
    window(s, k, MAIN, body, layer)
}

/// The view of a guest's own window.
pub fn guest_view(s: &State, cx: &mut Cx<State>) -> El {
    let k = &start(s, cx);
    let key = cx.window_key().unwrap_or_default().to_string();
    let mut layer = Vec::new();
    let body = console::own_window(s, &key, k, &mut layer);
    window(s, k, &key, body, layer)
}

fn shell(s: &State, k: &Kit, wide: f32, layer: &mut Vec<El>) -> El {
    let page = match &s.screen {
        Screen::Overview => dash::view(s, k, "", wide, None, layer),
        Screen::Topology => fleet::topology(s, k),
        Screen::Namespace(n) => fleet::namespace(s, k, n),
        Screen::Plugin(plugin, id) => pages::plugin(s, k, plugin, id),
        Screen::Guests => pages::guests(s, k, layer),
        Screen::Containers => pages::containers(s, k),
        Screen::Node(n) => fleet::node(s, k, n, wide, layer),
        Screen::Vm(key) => vm::view(s, k, key, layer),
        Screen::Ct(key) => pages::container(s, k, key),
        Screen::Storage => pages::storage(s, k),
        Screen::Pools => pages::pools(s, k),
        Screen::Hosts => pages::hosts(s, k),
        Screen::Desktops => pages::desktops(s, k),
        Screen::Doctor => pages::doctor(s, k),
        Screen::Extensions => pages::extensions(s, k),
        Screen::Multiview => console::multiview(s, k),
        Screen::Settings => settings::view(s, k),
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
    if !s.config.dock.is_empty() {
        main = main.child(dock::view(s, k));
    }
    let side = tree::sidebar(s, k, layer);
    SplitView::new(main)
        .sidebar(&s.sidebar, |s: &mut State| &mut s.sidebar, side)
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
        Screen::Topology => "Topology",
        Screen::Namespace(_) => "Namespace",
        Screen::Plugin(..) => "Extension",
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
            rune_kit::IconButton::new(&rune_kit::shell::SIDEBAR)
                .label("Show or hide the sidebar")
                .on_press(|s: &mut State| s.toggle_sidebar())
                .build(k)
                .key("sidebar-toggle"),
        )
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
            s.toggle_dock("tasks")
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

/// D1: a drop on a node opens the migrate dialog with the node filled in.
fn node_target(e: El, node: String) -> El {
    let to = node.clone();
    e.on_payload_drop_as(move |s: &mut State, d: &Dragged, _, _| s.drop_on_node(&d.0, &node))
        .accepts_payload(move |s: &State, p: &DragPayload| {
            p.downcast_ref::<Dragged>()
                .is_some_and(|d| s.guests(&d.0).iter().any(|v| v.node != to))
        })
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
    let (menu, held) = (key.clone(), key.clone());
    let label = match s.with_selection(&key).len() {
        n if n > 1 => format!("{n} guests"),
        _ => s.vm(&key).map(|v| v.name.clone()).unwrap_or_default(),
    };
    let e = match id {
        Some(id) => e.key(id),
        None => e,
    };
    let own = key.clone();
    e.drag_preview_label(label)
        // The middle button opens a guest in its own window, as a link does in a browser.
        .on_button(move |s: &mut State, b, tx| {
            let middle = b == rune::PointerButton::Middle;
            if middle {
                open_window(s, &own, None, tx);
            }
            middle
        })
        // F7: a finger has no right button, so holding it opens the menu.
        .on_long_press(move |s: &mut State, e: rune::PointerEvent, _| {
            let at = rune::PointerPress {
                x: e.window_x,
                y: e.window_y,
            };
            s.menu = Some((s.with_selection(&held), at));
        })
        .long_press_pointer_kinds([rune::PointerKind::Touch])
        .on_secondary_press(move |s: &mut State, at, _| {
            // F5: the menu is for the whole selection if this guest is in it. F4: it never changes the selection.
            s.menu = Some((s.with_selection(&menu), at));
        })
        .draggable(move |s: &State| Some(DragPayload::new(Dragged(s.with_selection(&key)))))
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

/// Processor or memory use over time.
fn chart(s: &State, k: &Kit, id: &str, history: &[Sample], mem: bool, height: f32) -> El {
    if history.len() < 2 {
        return muted(k, "No measurements yet.");
    }
    let last = history.last().map_or(0, |h| h.t);
    let ago = history.iter().map(|h| match (last - h.t) / 60_000 {
        0 => "now".into(),
        m => format!("{m} min ago"),
    });
    let (title, units): (_, [(f32, &'static str); 2]) = if mem {
        ("Memory", [(1_048_576.0, "MiB"), (1_073_741_824.0, "GiB")])
    } else {
        ("Processor", [(1.0, "millicores"), (1000.0, "cores")])
    };
    let values: Vec<f32> = history
        .iter()
        .map(|h| if mem { h.mem } else { h.cpu } as f32)
        .collect();
    let now = values.last().copied().unwrap_or(0.0);
    let top = values.iter().copied().fold(0.0, f32::max) * 1.15;
    // The axis counts in the unit that it shows, so its steps are round numbers.
    let (size, unit) = units[usize::from(top >= units[1].0)];
    let values: Vec<f32> = values.into_iter().map(|v| v / size).collect();
    let format = move |v: f32| format!("{} {unit}", (v * 10.0).round() / 10.0);
    let at = id.to_string();
    col()
        .w_full()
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
            LineChart::new(format!("chart-{id}"))
                .label(title)
                .labels(ago.collect::<Vec<String>>())
                .max_x_labels(3)
                .series_colored(title, values, k.c.text_accent)
                .range(0.0, (top / size).max(0.1))
                .height(height)
                .format(format)
                .hovered(s.chart_hover.as_ref().filter(|h| h.0 == id).map(|h| h.1))
                .on_hover(move |s: &mut State, i: Option<usize>| s.chart_hover = i.map(|i| (at.clone(), i)))
                .build(k),
        )
}

/// Processor and memory use, one chart each, because their units differ.
fn usage(s: &State, k: &Kit, history: &[Sample]) -> El {
    let half = |id, mem| {
        col()
            .grow(1.0)
            .min_w(260.0)
            .child(chart(s, k, id, history, mem, 150.0))
    };
    row()
        .w_full()
        .gap(24.0)
        .flex_wrap()
        .child(half("cpu", false))
        .child(half("mem", true))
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

    pub fn toggle_dock(&mut self, tab: &str) {
        self.config.dock = if self.config.dock == tab {
            String::new()
        } else {
            tab.into()
        };
        self.save_config();
        if self.config.dock == "events" {
            self.load_dock_events();
        }
    }

    pub fn toggle_sidebar(&mut self) {
        self.sidebar.toggle();
        self.keep_sidebar();
    }

    /// Remembers the sidebar's width and whether it shows.
    pub fn keep_sidebar(&mut self) {
        let now = (!self.sidebar.is_open(), self.sidebar.width());
        if now != (self.config.sidebar_hidden, self.config.sidebar_width) && !self.sidebar.is_resizing() {
            (self.config.sidebar_hidden, self.config.sidebar_width) = now;
            self.save_config();
        }
    }

    pub fn set_tab(&mut self, i: usize) {
        self.vm_tab = i.min(VM_TABS.len() - 1);
        let screen = self.screen.clone();
        self.go(screen);
    }
}

//! The widgets of a dashboard: which there are, what each one asks the server
//! for, and what a person can do with a dashboard. `ui::dash` draws them.
//!
//! The names of the widgets and of their settings are those of the web
//! dashboard, so a file from one opens in the other.

use crate::api::escape;
use crate::boards::{self, Board, Boards, Entry};
use crate::form::{Field, Form, Values};
use crate::model::*;
use crate::state::{Screen, State, Tone};
use rune::{FileDialogOptions, TextEdit, Tx};
use serde::de::DeserializeOwned;
use serde_json::Value;

/// An answer that a widget shows.
#[derive(Clone, Debug)]
pub enum Data {
    History(Vec<Sample>),
    Top(Vec<TopVm>),
    Volumes(Vec<DataVolume>),
    Checks(Vec<Check>),
    /// What a plugin sent.
    Document(Value),
}

impl Data {
    /// The path says which kind of answer it is.
    pub fn read(path: &str, v: Value) -> Option<Self> {
        fn list<T: DeserializeOwned>(v: Value) -> Option<Vec<T>> {
            serde_json::from_value::<Option<Vec<T>>>(v)
                .ok()
                .map(Option::unwrap_or_default)
        }
        if path.starts_with("/api/plugins/") {
            return Some(Data::Document(v["document"].clone()));
        }
        match path.split('?').next()? {
            "/api/metrics/top" => list(v).map(Data::Top),
            "/api/datavolumes" => list(v).map(Data::Volumes),
            "/api/doctor" => list(v).map(Data::Checks),
            p if p.ends_with("/metrics/history") => list(v).map(Data::History),
            _ => None,
        }
    }
}

pub fn plugin_path(plugin: &str, id: &str) -> String {
    format!("/api/plugins/{}/ui/{}", escape(plugin), escape(id))
}

/// A widget that a person can add.
pub struct Widget {
    pub kind: String,
    pub title: String,
    pub about: &'static str,
    pub size: (u32, u32),
    /// It can be on a dashboard more than once, each time with its own settings.
    pub many: bool,
}

/// A widget that moves or changes its size under the pointer.
#[derive(Clone, Debug)]
pub struct Drag {
    pub id: String,
    pub resize: bool,
    /// The layout when it began.
    pub base: Vec<Entry>,
    pub dx: f32,
    pub dy: f32,
    /// The size of one cell of the grid.
    pub cell: (f32, f32),
}

impl Drag {
    /// The layout if the pointer lets go now.
    pub fn result(&self) -> Vec<Entry> {
        let Some(e) = self.base.iter().find(|e| e.id == self.id) else {
            return self.base.clone();
        };
        let (dx, dy) = (
            (self.dx / self.cell.0.max(1.0)).round() as i32,
            (self.dy / self.cell.1.max(1.0)).round() as i32,
        );
        let (x, y, w, h) = (e.x as i32, e.y as i32, e.w as i32, e.h as i32);
        if self.resize {
            // The right edge stops at the grid's. It does not push the widget left.
            let w = (w + dx).min(boards::COLUMNS as i32 - x);
            boards::place(&self.base, &self.id, x, y, w, h + dy)
        } else {
            boards::place(&self.base, &self.id, x + dx, y + dy, w, h)
        }
    }
}

#[derive(Clone, Debug, PartialEq)]
pub enum DashMenu {
    /// Which dashboard, and what to do with it.
    Boards,
    Density,
    Widget(String),
}

#[derive(Default)]
pub struct Dash {
    pub edit: bool,
    /// The width of the grid at the last frame.
    pub width: f32,
    pub drag: Option<Drag>,
    pub undo: Vec<Board>,
    /// The list of widgets to add is open, with its filter.
    pub gallery: Option<TextEdit>,
    pub menu: Option<DashMenu>,
}

impl Dash {
    pub fn leave(&mut self) {
        *self = Self {
            width: self.width,
            ..Self::default()
        };
    }
}

const METRICS: [(&str, &str); 2] = [("cpu", "Processor"), ("mem", "Memory")];

fn usual(scope: &str, hosts: bool) -> Vec<Entry> {
    let e = Entry::new;
    if scope == "node" {
        return vec![
            e("info", 0, 0, 4, 3),
            e("cpu", 4, 0, 4, 3),
            e("mem", 8, 0, 4, 3),
            e("top-cpu", 0, 3, 4, 3),
            e("top-mem", 4, 3, 4, 3),
        ];
    }
    let mut l = vec![
        e("capacity", 0, 0, 4, 2),
        e("alerts", 4, 0, 4, 2),
        e("tasks", 8, 0, 4, 3),
        e("cpu", 0, 2, 4, 3),
        e("mem", 4, 2, 4, 3),
        e("top-cpu", 0, 5, 4, 3),
        e("top-mem", 4, 5, 4, 3),
    ];
    if hosts {
        l.push(e("power", 8, 3, 4, 3));
    }
    l
}

/// Layouts that a new dashboard can start from.
fn template(name: &str) -> Vec<Entry> {
    let e = Entry::new;
    let guests = |id, state, at| Entry::of(id, "guests", &[("state", state)], at);
    match name {
        "capacity" => vec![
            e("capacity", 0, 0, 4, 2),
            e("nodes", 4, 0, 4, 2),
            e("states", 8, 0, 4, 3),
            e("cpu", 0, 2, 4, 4),
            e("mem", 4, 2, 4, 4),
            e("top-cpu", 0, 6, 6, 3),
            e("top-mem", 6, 6, 6, 3),
            e("images", 8, 3, 4, 3),
        ],
        "trouble" => vec![
            e("alerts", 0, 0, 6, 3),
            e("tasks", 6, 0, 6, 3),
            guests("failed", "failed", [0, 3, 4, 3]),
            guests("stopped", "stopped", [4, 3, 4, 3]),
            e("nodes", 8, 3, 4, 3),
        ],
        _ => Vec::new(),
    }
}

impl State {
    /// The set of dashboards that the open page uses.
    pub fn scope(&self) -> &'static str {
        if matches!(self.screen, Screen::Node(_)) {
            "node"
        } else {
            "datacenter"
        }
    }

    fn scope_node(&self) -> Option<&str> {
        match &self.screen {
            Screen::Node(n) => Some(n),
            _ => None,
        }
    }

    pub fn boards(&self) -> Boards {
        self.config.boards.get(self.scope()).cloned().unwrap_or_default()
    }

    pub fn layout(&self) -> Vec<Entry> {
        let saved = self.config.boards.get(self.scope());
        saved
            .and_then(|b| b.current().layout.clone())
            .unwrap_or_else(|| usual(self.scope(), !self.fleet.hosts.is_empty()))
    }

    /// Changes the dashboards of this page and keeps the change.
    pub fn edit_boards(&mut self, f: impl FnOnce(&mut Boards)) {
        let scope = self.scope();
        f(self.config.boards.entry(scope.into()).or_default());
        self.save_config();
        self.load();
    }

    /// Changes the dashboard that shows, so that Undo can take it back.
    pub fn change_board(&mut self, f: impl FnOnce(&mut Board)) {
        let before = self.boards().current().clone();
        self.dash.undo.push(before);
        if self.dash.undo.len() > 50 {
            self.dash.undo.remove(0);
        }
        self.edit_boards(|b| f(b.current_mut()));
    }

    pub fn set_layout(&mut self, layout: Vec<Entry>) {
        if layout != self.layout() {
            self.change_board(|b| b.layout = Some(layout));
        }
    }

    pub fn undo_board(&mut self) {
        if let Some(b) = self.dash.undo.pop() {
            self.edit_boards(|all| *all.current_mut() = b);
        }
    }

    /// Every widget that this page can show.
    pub fn widgets(&self) -> Vec<Widget> {
        let mut all: Vec<Widget> = Vec::new();
        let mut add = |kind: &str, title: &str, about: &'static str, size: (u32, u32), many: bool| {
            all.push(Widget {
                kind: kind.into(),
                title: title.into(),
                about,
                size,
                many,
            });
        };
        let node = self.scope() == "node";
        if node {
            add(
                "info",
                "This node",
                "Its state, its roles and its versions.",
                (4, 3),
                false,
            );
        } else {
            add(
                "capacity",
                "Capacity",
                "The number of guests and nodes, and what running guests are allowed to use.",
                (4, 2),
                false,
            );
            add(
                "alerts",
                "Alerts",
                "Nodes that are down, guests that failed and tasks that did not finish.",
                (4, 2),
                false,
            );
            add(
                "tasks",
                "Recent tasks",
                "What was done last, by whom, and how it went.",
                (4, 3),
                false,
            );
        }
        add(
            "cpu",
            "Processor use",
            "What all guests here use, over time.",
            (4, 3),
            false,
        );
        add(
            "mem",
            "Memory use",
            "What all guests here use, over time.",
            (4, 3),
            false,
        );
        add(
            "top-cpu",
            "Busiest guests by processor",
            "The five that use the most now.",
            (4, 3),
            false,
        );
        add(
            "top-mem",
            "Busiest guests by memory",
            "The five that use the most now.",
            (4, 3),
            false,
        );
        add(
            "states",
            "Guests by state",
            "How many guests run, are stopped or have failed.",
            (4, 3),
            true,
        );
        add(
            "guests",
            "Guest list",
            "The guests that match a state, a namespace, a node or a tag.",
            (4, 4),
            true,
        );
        add(
            "guest",
            "One guest",
            "The state, address and console of a guest that you watch.",
            (4, 2),
            true,
        );
        add(
            "guest-chart",
            "Use of a guest",
            "The processor or memory that one guest uses, over time.",
            (4, 3),
            true,
        );
        add(
            "nodes",
            "Nodes",
            "Every node, whether it is ready, and how many guests are on it.",
            (4, 3),
            false,
        );
        add(
            "node-chart",
            "Use of a node",
            "The processor or memory that the guests on one node use, over time.",
            (4, 3),
            true,
        );
        add(
            "images",
            "Disk images",
            "The image library, and how far each import has come.",
            (4, 3),
            false,
        );
        add(
            "note",
            "Note",
            "Text of your own: who is on call, what to check first.",
            (4, 2),
            true,
        );
        add(
            "health",
            "Health checks",
            "The checks of the Doctor page that fail.",
            (4, 2),
            false,
        );
        if !self.fleet.hosts.is_empty() {
            add(
                "power",
                "Host power",
                "The machines, and whether each one is on.",
                (4, 3),
                false,
            );
        }
        if !node {
            for p in &self.lists.plugin_uis {
                for w in &p.widgets {
                    let kind = format!("plugin:{}/{}", p.name, w.id);
                    add(&kind, &w.title, "From an extension.", (4, 3), false);
                }
            }
        }
        all
    }

    /// The title of a widget with its settings.
    pub fn widget_title(&self, e: &Entry) -> String {
        let guest = || {
            let key = e.opt("vm");
            self.vm(key)
                .map(|v| v.name.clone())
                .unwrap_or_else(|| key.rsplit('/').next().unwrap_or_default().to_string())
        };
        let metric = if e.opt("metric") == "mem" {
            "memory"
        } else {
            "processor"
        };
        match e.kind() {
            "guest" => guest(),
            "guest-chart" => format!("{}: {metric}", guest()),
            "node-chart" => format!("{}: {metric}", e.opt("node")),
            "states" if !e.opt("namespace").is_empty() => format!("Guests in {}", e.opt("namespace")),
            "guests" => {
                let state = Group::ALL.iter().find(|g| g.0 == e.opt("state")).map(|g| g.1);
                let mut t = match state {
                    Some(s) => format!("{s} guests"),
                    None => "Guests".into(),
                };
                for (key, word) in [("tag", "tagged"), ("namespace", "in"), ("node", "on")] {
                    if !e.opt(key).is_empty() {
                        t = format!("{t} {word} {}", e.opt(key));
                    }
                }
                t
            }
            kind => self
                .widgets()
                .into_iter()
                .find(|w| w.kind == kind)
                .map_or_else(|| "Not available".into(), |w| w.title),
        }
    }

    /// What one widget needs from the server besides the fleet.
    pub fn widget_path(&self, e: &Entry) -> Option<String> {
        let node = self.scope_node();
        let of_node = |n: &str| format!("/api/nodes/{}/metrics/history", escape(n));
        Some(match e.kind() {
            "cpu" | "mem" => node.map_or("/api/metrics/history".into(), of_node),
            "top-cpu" | "top-mem" => {
                let by = &e.kind()[4..];
                let on = node.map(|n| format!("&node={}", escape(n))).unwrap_or_default();
                format!("/api/metrics/top?by={by}&limit=5{on}")
            }
            "guest-chart" => crate::api::vm_path(self.vm(e.opt("vm"))?, "/metrics/history"),
            "node-chart" => of_node(Some(e.opt("node")).filter(|n| !n.is_empty())?),
            "images" => "/api/datavolumes".into(),
            "health" => "/api/doctor".into(),
            kind => {
                let (plugin, id) = kind.strip_prefix("plugin:")?.split_once('/')?;
                // An extension that is gone is not asked again and again.
                let known = self
                    .lists
                    .plugin_uis
                    .iter()
                    .any(|p| p.name == plugin && p.widgets.iter().any(|w| w.id == id));
                known.then(|| plugin_path(plugin, id))?
            }
        })
    }

    pub fn widget_paths(&self) -> Vec<String> {
        let mut paths: Vec<String> = self.layout().iter().filter_map(|e| self.widget_path(e)).collect();
        paths.sort();
        paths.dedup();
        paths
    }

    pub fn guests_of(&self, e: &Entry) -> Vec<&Vm> {
        let group = Group::ALL.iter().find(|g| g.0 == e.opt("state")).map(|g| g.2);
        let is = |key: &str, v: &str| e.opt(key).is_empty() || e.opt(key) == v;
        self.fleet
            .vms
            .iter()
            .filter(|v| {
                !v.is_template
                    && group.is_none_or(|g| v.group() == g)
                    && is("namespace", &v.namespace)
                    && is("node", v.place())
                    && (e.opt("tag").is_empty() || v.tags.iter().any(|t| t == e.opt("tag")))
            })
            .collect()
    }

    /// Lines for the "Alerts" widget.
    pub fn alerts(&self) -> Vec<String> {
        let f = &self.fleet;
        let mut all: Vec<String> = f
            .nodes
            .iter()
            .filter(|n| !n.ready)
            .map(|n| format!("Node {} is not ready", n.name))
            .collect();
        let failed = f.vms.iter().filter(|v| v.group() == Group::Failed);
        all.extend(failed.map(|v| format!("Guest {}: {}", v.name, v.status_text())));
        for h in f.hosts.iter().filter(|h| h.state == "stopped") {
            let n = f
                .vms
                .iter()
                .filter(|v| !h.node.is_empty() && v.node == h.node)
                .count();
            if n > 0 {
                all.push(format!("{} is off, and {n} guests belong on it", h.name));
            }
        }
        let tasks = f.tasks.iter().filter(|t| t.status == "error").take(5);
        all.extend(tasks.map(|t| format!("{} {} failed: {}", t.action, t.target, t.error)));
        all
    }

    // ── What a person does with a dashboard ─────────────────────

    /// The questions of a widget that has settings.
    fn widget_fields(&self, kind: &str, now: &Entry) -> Vec<Field> {
        let some = |all: &str, mut list: Vec<String>| {
            list.retain(|v| !v.is_empty());
            list.sort();
            list.dedup();
            let mut o = vec![(String::new(), all.to_string())];
            o.extend(list.into_iter().map(|v| (v.clone(), v)));
            o
        };
        let vms = &self.fleet.vms;
        let names = |f: fn(&Vm) -> String| vms.iter().map(f).collect::<Vec<_>>();
        let nodes: Vec<String> = self.fleet.nodes.iter().map(|n| n.name.clone()).collect();
        let metric = || Field::choice("metric", "Show", METRICS, now.opt("metric"));
        let guest = || {
            let mut all: Vec<(String, String)> = vms
                .iter()
                .map(|v| {
                    (
                        v.key(),
                        format!(
                            "{} ({})",
                            v.name,
                            if v.namespace.is_empty() {
                                &v.backend
                            } else {
                                &v.namespace
                            }
                        ),
                    )
                })
                .collect();
            all.sort_by(|a, b| a.1.cmp(&b.1));
            Field::choice("vm", "Guest", all, now.opt("vm")).required()
        };
        let namespace = || {
            Field::choice(
                "namespace",
                "Namespace",
                some("All namespaces", names(|v| v.namespace.clone())),
                now.opt("namespace"),
            )
        };
        match kind {
            "states" => vec![namespace()],
            "guests" => {
                let mut states = vec![("", "Any state")];
                states.extend(Group::ALL.iter().map(|g| (g.0, g.1)));
                let tags = vms.iter().flat_map(|v| v.tags.clone()).collect();
                vec![
                    Field::choice("state", "State", states, now.opt("state")),
                    namespace(),
                    Field::choice("node", "Node", some("All nodes", nodes), now.opt("node")),
                    Field::choice("tag", "Tag", some("Any tag", tags), now.opt("tag")),
                ]
            }
            "guest" => vec![guest()],
            "guest-chart" => vec![guest(), metric()],
            "node-chart" => {
                let all = nodes.into_iter().map(|n| (n.clone(), n));
                vec![
                    Field::choice("node", "Node", all, now.opt("node")).required(),
                    metric(),
                ]
            }
            "note" => {
                let mut f = Field::area("text", "Text");
                f.input = crate::form::Input::Area(TextEdit::new(now.opt("text")));
                vec![f]
            }
            _ => Vec::new(),
        }
    }

    pub fn has_settings(&self, e: &Entry) -> bool {
        matches!(
            e.kind(),
            "states" | "guests" | "guest" | "guest-chart" | "node-chart" | "note"
        )
    }

    fn ask_widget(
        &mut self,
        title: String,
        submit: &str,
        e: Entry,
        put: impl Fn(&mut State, Entry) + 'static,
    ) {
        let mut form = Form::new(title, submit, {
            let e = e.clone();
            move |s: &mut State, v: &Values| {
                let mut e = e.clone();
                e.opts = v
                    .iter()
                    .filter(|(_, v)| !v.is_empty())
                    .map(|(k, v)| (k.to_string(), v.chars().take(4000).collect()))
                    .collect();
                s.form = None;
                put(s, e);
                Ok(())
            }
        });
        for f in self.widget_fields(e.kind(), &e) {
            form = form.field(f);
        }
        self.ask(form);
    }

    pub fn add_widget(&mut self, kind: &str) {
        let Some(w) = self.widgets().into_iter().find(|w| w.kind == kind) else {
            return;
        };
        self.dash.gallery = None;
        let layout = self.layout();
        let taken = |id: &str| layout.iter().any(|e| e.id == id);
        let mut e = Entry::new(kind, 0, 0, w.size.0, w.size.1);
        if w.many {
            e.id = boards::fresh(&format!("{kind}-"), taken);
            e.kind = kind.into();
        } else if taken(kind) {
            return;
        }
        let put = |s: &mut State, e: Entry| {
            let layout = boards::insert(&s.layout(), e);
            s.set_layout(layout);
        };
        if self.has_settings(&e) {
            self.ask_widget(format!("Add: {}", w.title), "Add", e, put);
        } else {
            put(self, e);
        }
    }

    pub fn set_widget(&mut self, id: &str) {
        let Some(e) = self.layout().into_iter().find(|e| e.id == id) else {
            return;
        };
        if self.has_settings(&e) {
            let title = format!("Settings: {}", self.widget_title(&e));
            self.ask_widget(title, "Save", e, |s, e| {
                let mut layout = s.layout();
                if let Some(old) = layout.iter_mut().find(|o| o.id == e.id) {
                    old.opts = e.opts;
                }
                s.set_layout(layout);
            });
        }
    }

    pub fn copy_widget(&mut self, id: &str) {
        let layout = self.layout();
        let Some(mut e) = layout.iter().find(|e| e.id == id).cloned() else {
            return;
        };
        let kind = e.kind().to_string();
        e.id = boards::fresh(&format!("{kind}-"), |id| layout.iter().any(|e| e.id == id));
        e.kind = kind;
        self.set_layout(boards::insert(&layout, e));
    }

    pub fn remove_widget(&mut self, id: &str) {
        let mut layout = self.layout();
        layout.retain(|e| e.id != id);
        self.set_layout(boards::pack(layout, ""));
    }

    /// Moves a widget or changes its size by whole cells, for the keyboard.
    pub fn step_widget(&mut self, id: &str, resize: bool, dx: i32, dy: i32) {
        let drag = Drag {
            id: id.into(),
            resize,
            base: self.layout(),
            dx: dx as f32,
            dy: dy as f32,
            cell: (1.0, 1.0),
        };
        // One step down can be less than the widget below is high, and then the
        // widget would go straight back up. Step until something moves.
        let step = |n: i32| {
            Drag {
                dy: (dy * n) as f32,
                ..drag.clone()
            }
            .result()
        };
        let next = (1..=12).map(step).find(|l| *l != drag.base);
        if let Some(l) = next {
            self.set_layout(l);
        }
    }

    pub fn show_board(&mut self, at: usize) {
        self.dash.menu = None;
        self.dash.undo.clear();
        self.edit_boards(|b| b.at = at);
    }

    pub fn ask_new_board(&mut self) {
        let mut from = vec![("usual", "The usual widgets")];
        if self.scope() == "datacenter" {
            from.push(("capacity", "Capacity: what is in use, and by whom"));
            from.push(("trouble", "Trouble: what failed, and what is down"));
        }
        from.push(("copy", "A copy of this dashboard"));
        from.push(("empty", "Nothing"));
        self.ask(
            Form::new("New dashboard", "Create", |s, v| {
                let layout = match v["from"].as_str() {
                    "usual" => None,
                    "copy" => Some(s.layout()),
                    name => Some(template(name)),
                };
                let density = s.boards().current().density.clone();
                s.form = None;
                s.dash.undo.clear();
                s.edit_boards(|b| b.add(&v["name"], &density, layout));
                s.dash.edit = v["from"] == "empty";
                Ok(())
            })
            .field(Field::text("name", "Name", "").required())
            .field(Field::choice("from", "Start with", from, "")),
        );
    }

    pub fn copy_board(&mut self) {
        let b = self.boards().current().clone();
        self.dash.menu = None;
        self.dash.undo.clear();
        self.edit_boards(|all| all.add(&format!("{} copy", b.name), &b.density, b.layout));
    }

    pub fn ask_board_name(&mut self) {
        let now = self.boards().current().name.clone();
        self.ask(
            Form::new("Rename dashboard", "Rename", |s, v| {
                let name: String = v["name"].chars().take(60).collect();
                s.form = None;
                s.edit_boards(|b| b.current_mut().name = name);
                Ok(())
            })
            .field(Field::text("name", "Name", &now).required()),
        );
    }

    pub fn ask_delete_board(&mut self) {
        let name = self.boards().current().name.clone();
        self.ask(
            Form::new(format!("Delete dashboard {name}?"), "Delete", |s, _| {
                s.form = None;
                s.dash.undo.clear();
                s.edit_boards(Boards::delete);
                Ok(())
            })
            .text("Its arrangement is lost. The guests do not change.")
            .danger(),
        );
    }

    pub fn export_board(&mut self, tx: &mut Tx) {
        self.dash.menu = None;
        let b = self.boards().current().clone();
        let file = boards::to_file(self.scope(), &b, &self.layout());
        self.save_as(tx, &format!("{}.corral-dashboard.json", b.name), file);
    }

    pub fn import_board(&mut self, tx: &mut Tx) {
        self.dash.menu = None;
        self.open_text(tx, |s, bytes| {
            let kinds: Vec<String> = s.widgets().into_iter().map(|w| w.kind).collect();
            match boards::from_file(&bytes, |k| kinds.iter().any(|w| w == k)) {
                Err(e) => s.notify(Tone::Bad, "The dashboard was not imported", e),
                Ok((b, missing)) => {
                    let detail = match missing {
                        0 => String::new(),
                        n => format!("{n} widgets are not known here and were left out."),
                    };
                    s.dash.undo.clear();
                    s.edit_boards(|all| all.add(&b.name, &b.density, b.layout.clone()));
                    s.notify(Tone::Good, format!("Imported {}", b.name), detail);
                }
            }
        });
    }

    // ── Files ───────────────────────────────────────────────────

    /// Asks where to save, and writes there.
    pub fn save_as(&mut self, tx: &mut Tx, name: &str, text: String) {
        let name: String = name
            .chars()
            .map(|c| {
                if c.is_alphanumeric() || " .-_".contains(c) {
                    c
                } else {
                    '-'
                }
            })
            .collect();
        let options = FileDialogOptions {
            file_name: Some(name),
            ..FileDialogOptions::default()
        };
        tx.save_file(options, move |s: &mut State, r, _| match r {
            Ok(Some(path)) => match std::fs::write(&path, &text) {
                Ok(()) => s.notify(Tone::Good, "Saved", path.display().to_string()),
                Err(e) => s.notify(Tone::Bad, "The file was not saved", e.to_string()),
            },
            Ok(None) => {}
            Err(e) => s.notify(Tone::Bad, "Cannot open the file dialog", e.to_string()),
        });
    }

    /// Asks for a JSON file and hands over what is in it.
    pub fn open_text(&mut self, tx: &mut Tx, then: impl FnOnce(&mut State, Vec<u8>) + 'static) {
        tx.open_file(FileDialogOptions::default(), move |s: &mut State, r, _| match r {
            Ok(Some(path)) => {
                // Nothing that this client reads is near this size.
                let small = std::fs::metadata(&path).is_ok_and(|m| m.len() < 4_000_000);
                match std::fs::read(&path) {
                    Ok(bytes) if small => then(s, bytes),
                    Ok(_) => s.notify(Tone::Bad, "The file is too large", ""),
                    Err(e) => s.notify(Tone::Bad, "Cannot read the file", e.to_string()),
                }
            }
            Ok(None) => {}
            Err(e) => s.notify(Tone::Bad, "Cannot open the file dialog", e.to_string()),
        });
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::guests::tests::{key, state};

    fn send(s: &mut State, set: &[(&str, &str)]) {
        for (k, v) in set {
            let f = s
                .form
                .as_mut()
                .unwrap()
                .fields
                .iter_mut()
                .find(|f| f.key == *k)
                .unwrap();
            match &mut f.input {
                crate::form::Input::Text(e) | crate::form::Input::Secret(e) | crate::form::Input::Area(e) => {
                    *e = TextEdit::new(*v)
                }
                crate::form::Input::Choice { at, .. } => *at = v.to_string(),
                crate::form::Input::Toggle(on) => *on = *v == "true",
            }
        }
        s.send_form();
        assert!(s.form.is_none());
    }

    #[test]
    fn a_dashboard_starts_with_the_usual_widgets_and_keeps_a_change() {
        let mut s = state();
        assert_eq!(s.layout(), usual("datacenter", false));
        s.remove_widget("alerts");
        assert!(!s.layout().iter().any(|e| e.id == "alerts"));
        s.undo_board();
        assert_eq!(s.layout(), usual("datacenter", false));
        assert!(s.boards().current().layout.is_none(), "it follows Corral again");
    }

    #[test]
    fn a_widget_with_settings_asks_first() {
        let mut s = state();
        let web = key(&s, "web");
        s.add_widget("guest");
        let before = s.layout().len();
        send(&mut s, &[("vm", &web)]);
        assert_eq!(s.layout().len(), before + 1);
        let e = s.layout().pop().unwrap();
        assert_eq!((e.kind(), s.widget_title(&e).as_str()), ("guest", "web"));
        s.copy_widget(&e.id);
        assert_eq!(s.layout().len(), before + 2);
        s.add_widget("alerts");
        assert_eq!(s.layout().len(), before + 2, "there is one already");
    }

    #[test]
    fn dashboards_have_names_and_the_nodes_have_their_own() {
        let mut s = state();
        s.ask_new_board();
        send(&mut s, &[("name", "Night"), ("from", "trouble")]);
        assert_eq!(s.boards().current().name, "Night");
        let failed = s.layout().into_iter().find(|e| e.id == "failed").unwrap();
        assert_eq!(s.widget_title(&failed), "Failed guests");
        s.screen = Screen::Node("n1".into());
        assert_eq!(s.boards().current().name, "Default");
        assert_eq!(s.layout()[0].id, "info");
        let paths = s.widget_paths();
        assert!(paths.contains(&"/api/nodes/n1/metrics/history".to_string()));
        assert!(paths.contains(&"/api/metrics/top?by=mem&limit=5&node=n1".to_string()));
    }

    #[test]
    fn the_templates_fit_the_grid_and_use_known_widgets() {
        let s = state();
        let known: Vec<String> = s.widgets().into_iter().map(|w| w.kind).collect();
        for l in [
            usual("datacenter", false),
            template("capacity"),
            template("trouble"),
        ] {
            assert!(l.iter().all(|e| known.iter().any(|k| k == e.kind())));
            assert_eq!(boards::pack(l.clone(), ""), l, "nothing moves at the first edit");
        }
        let l = usual("node", false);
        assert_eq!(boards::pack(l.clone(), ""), l);
    }

    #[test]
    fn keys_move_a_widget_past_the_one_below() {
        let mut s = state();
        s.step_widget("capacity", false, 0, 1);
        let l = s.layout();
        let at = |id: &str| l.iter().find(|e| e.id == id).unwrap().y;
        assert!(at("capacity") > at("cpu"), "{l:?}");
        s.step_widget("cpu", true, 1, 0);
        assert_eq!(s.layout().iter().find(|e| e.id == "cpu").unwrap().w, 5);
    }

    #[test]
    fn answers_are_read_by_their_path() {
        let v = serde_json::json!([{"t": 1, "cpu": 2.0, "mem": 3.0}]);
        let read = Data::read("/api/nodes/a/metrics/history", v);
        assert!(matches!(read, Some(Data::History(h)) if h.len() == 1));
        assert!(matches!(Data::read("/api/doctor", Value::Null), Some(Data::Checks(c)) if c.is_empty()));
        assert!(Data::read("/api/metrics/top?by=cpu", Value::Bool(true)).is_none());
    }
}

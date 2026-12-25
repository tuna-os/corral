//! Pages for `--snap`, filled from a running server. Debug builds only.
//! Start `corral web --demo --addr 127.0.0.1:8099`, or set `CORRAL_SERVER`.

use crate::state::{Screen, State};
use rune::TextEdit;

fn open(s: &mut State) {
    let server = std::env::var("CORRAL_SERVER").unwrap_or("http://127.0.0.1:8099".into());
    s.connect.server = TextEdit::new(server);
    s.sign_in();
}

fn guest(s: &mut State, name: &str, tab: usize) {
    open(s);
    if let Some(key) = s.fleet.vms.iter().find(|v| v.name == name).map(|v| v.key()) {
        s.open_tab(&key, tab);
    }
}

fn page(s: &mut State, screen: Screen) {
    open(s);
    s.go(screen);
}

#[allow(clippy::type_complexity)] // This is the type that `AppSpec::scenes` takes.
pub const ALL: &[(&str, fn(&mut State))] = &[
    ("connect", |_| {}),
    ("overview", open),
    ("board-edit", |s| {
        open(s);
        s.dash.edit = true;
    }),
    ("board-gallery", |s| {
        open(s);
        s.dash.edit = true;
        s.dash.gallery = Some(TextEdit::new(""));
    }),
    ("topology", |s| page(s, Screen::Topology)),
    ("namespace", |s| {
        s.config.tree = "namespace".into();
        page(s, Screen::Namespace("default".into()));
    }),
    ("plugin", |s| {
        page(s, Screen::Plugin("demo-ui".into(), "backups".into()))
    }),
    ("tasks", |s| {
        s.config.dock = "tasks".into();
        s.config.tree = "pool".into();
        page(s, Screen::Guests);
    }),
    ("events", |s| {
        s.config.dock = "events".into();
        s.config.tree = "storage".into();
        guest(s, "web-prod", 0);
    }),
    ("node-menu", |s| {
        page(s, Screen::Topology);
        let at = rune::PointerPress { x: 400.0, y: 300.0 };
        s.target = Some((crate::state::Target::Node("corral-1".into()), at));
    }),
    ("shortcuts", |s| {
        open(s);
        s.shortcuts = true;
    }),
    ("multiview", |s| page(s, Screen::Multiview)),
    ("key-bar", |s| {
        s.config.key_bar = "always".into();
        guest(s, "web-prod", 1);
        for c in &mut s.consoles {
            c.status = crate::console::Status::Open;
            c.more_keys = true;
        }
    }),
    ("idle-notice", |s| {
        guest(s, "web-prod", 1);
        for c in &mut s.consoles {
            c.status = crate::console::Status::Open;
            c.idle.nobody();
        }
    }),
    ("guests", |s| page(s, Screen::Guests)),
    ("containers", |s| page(s, Screen::Containers)),
    ("storage", |s| page(s, Screen::Storage)),
    ("pools", |s| page(s, Screen::Pools)),
    ("hosts", |s| page(s, Screen::Hosts)),
    ("doctor", |s| page(s, Screen::Doctor)),
    ("extensions", |s| page(s, Screen::Extensions)),
    ("desktops", |s| page(s, Screen::Desktops)),
    ("settings", |s| page(s, Screen::Settings)),
    ("node", |s| page(s, Screen::Node("corral-1".into()))),
    ("guest", |s| guest(s, "web-prod", 0)),
    ("hardware", |s| guest(s, "web-prod", 4)),
    ("options", |s| guest(s, "web-prod", 5)),
    ("snapshots", |s| guest(s, "web-prod", 6)),
    ("definition", |s| guest(s, "web-prod", 7)),
    ("new-vm", |s| {
        page(s, Screen::Guests);
        s.ask_create_vm();
    }),
    ("delete", |s| {
        guest(s, "web-prod", 0);
        let key = s.open_vm().map(|v| v.key()).unwrap_or_default();
        s.act(crate::guests::Act::Delete, &[key]);
    }),
    ("palette", |s| {
        page(s, Screen::Guests);
        s.palette = Some(TextEdit::new("web"));
    }),
];

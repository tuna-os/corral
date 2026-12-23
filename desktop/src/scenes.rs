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
    ("hardware", |s| guest(s, "web-prod", 3)),
    ("options", |s| guest(s, "web-prod", 4)),
    ("snapshots", |s| guest(s, "web-prod", 5)),
    ("definition", |s| guest(s, "web-prod", 6)),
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

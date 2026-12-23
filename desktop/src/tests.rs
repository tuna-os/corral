//! The gestures in docs/client-gestures.md, through the toolkit's own event
//! path. There is no window and no server.

use crate::api::Client;
use crate::console::{Console, Kind, Status};
use crate::guests::tests::{key, state};
use crate::state::{Screen, State};
use crate::wire::Outgoing;
use rune::{Env, Key, KeyEvent, Mods, PhysicalInput, PhysicalKeyCode as Code, Runtime};
use std::sync::mpsc::Receiver;

fn client() -> Runtime<State> {
    let mut rt = crate::app().headless_runtime((1280.0, 800.0), Env::new(false, 1.0));
    let mut s = state();
    // Nothing listens on port 1, so a request fails at once.
    s.client = Some(Client::new("http://127.0.0.1:1".into(), None));
    s.loaded = true;
    s.screen = Screen::Guests;
    s.arrange();
    rt.state = s;
    settle(&mut rt);
    rt
}

fn settle(rt: &mut Runtime<State>) {
    rt.invalidate();
    for _ in 0..4 {
        rt.frame(0.05);
    }
}

fn press(rt: &mut Runtime<State>, k: Key, mods: Mods) {
    rt.key(KeyEvent { key: k, mods });
    settle(rt);
}

fn click(rt: &mut Runtime<State>, key: &str) {
    let (x, y) = rt.find(key).unwrap_or_else(|| panic!("{key} is not on the page"));
    rt.pointer_down(x, y);
    rt.pointer_up(x, y);
    settle(rt);
}

fn modifier(rt: &mut Runtime<State>, code: Code, pressed: bool, mods: Mods) {
    rt.physical_input(PhysicalInput::Key {
        key: code,
        mods,
        pressed,
        repeat: false,
        text: None,
        consumed_mods: Mods::default(),
    });
    settle(rt);
}

fn picked(rt: &Runtime<State>) -> Vec<String> {
    rt.state.vm_table.selected().map(str::to_string).collect()
}

#[test]
fn one_click_selects_and_two_open_the_guest() {
    let mut rt = client();
    let web = key(&rt.state, "web");
    click(&mut rt, &web);
    assert_eq!(picked(&rt), std::slice::from_ref(&web));
    assert_eq!(rt.state.screen, Screen::Guests);
    click(&mut rt, &web);
    assert_eq!(rt.state.screen, Screen::Vm(web));
    assert_eq!(rt.state.vm_tab, 1, "a running guest opens on its console");
}

#[test]
fn a_right_click_opens_the_menu_and_keeps_the_selection() {
    let mut rt = client();
    let (web, db) = (key(&rt.state, "web"), key(&rt.state, "db"));
    click(&mut rt, &web);
    let (x, y) = rt.find(&db).unwrap();
    rt.secondary_down(x, y);
    rt.secondary_up(x, y);
    settle(&mut rt);
    assert_eq!(rt.state.menu.as_ref().unwrap().0, [db]);
    assert_eq!(picked(&rt), [web]);
    press(&mut rt, Key::Escape, Mods::default());
    assert!(rt.state.menu.is_none());
}

#[test]
fn delete_only_asks_and_escape_leaves() {
    let mut rt = client();
    let web = key(&rt.state, "web");
    click(&mut rt, &web);
    press(&mut rt, Key::Delete, Mods::default());
    assert!(
        !rt.state.form.as_ref().unwrap().confirmed(),
        "the name is not typed yet"
    );
    press(&mut rt, Key::Escape, Mods::default());
    assert!(rt.state.form.is_none());
}

#[test]
fn slash_goes_to_the_filter_and_typing_filters() {
    let mut rt = client();
    press(&mut rt, Key::Text("/".into()), Mods::default());
    for c in ["d", "b"] {
        press(&mut rt, Key::Text(c.into()), Mods::default());
    }
    assert_eq!(&*rt.state.filter.text, "db");
    assert_eq!(rt.state.vm_rows.len(), 1);
}

#[test]
fn single_keys_can_be_turned_off() {
    let mut rt = client();
    rt.state.config.single_keys = false;
    let web = key(&rt.state, "web");
    click(&mut rt, &web);
    press(&mut rt, Key::Text("s".into()), Mods::default());
    assert!(rt.state.form.is_none(), "s does nothing");
    press(&mut rt, Key::Text("/".into()), Mods::default());
    press(&mut rt, Key::Text("d".into()), Mods::default());
    assert_eq!(&*rt.state.filter.text, "", "/ does nothing");
    // Delete is not a character, so it still asks.
    press(&mut rt, Key::Delete, Mods::default());
    assert!(rt.state.form.is_some());
}

#[test]
fn the_palette_finds_a_guest_and_enter_opens_it() {
    let mut rt = client();
    let ctrl = Mods {
        ctrl: true,
        cmd: true,
        ..Mods::default()
    };
    press(&mut rt, Key::Command('k'), ctrl);
    assert!(rt.state.palette.is_some());
    for c in ["d", "b"] {
        press(&mut rt, Key::Text(c.into()), Mods::default());
    }
    press(&mut rt, Key::Enter, Mods::default());
    assert_eq!(rt.state.screen, Screen::Vm(key(&rt.state, "db")));
}

fn with_console(kind: Kind) -> (Runtime<State>, Receiver<Vec<u8>>) {
    let mut rt = client();
    let web = key(&rt.state, "web");
    let vm = rt.state.vm(&web).unwrap().clone();
    let mut c = Console::new(77, vm, kind);
    let (out, rx) = Outgoing::test();
    c.out = Some(out);
    c.status = Status::Open;
    c.screen = (640.0, 400.0);
    rt.state.consoles = vec![c];
    rt.state.screen = Screen::Vm(web);
    rt.state.vm_tab = if kind == Kind::Display { 1 } else { 2 };
    settle(&mut rt);
    click(&mut rt, &crate::ui::console_key(77));
    assert_eq!(rt.state.focused_console, Some(77));
    rx.try_iter().for_each(drop);
    (rt, rx)
}

fn sent(rx: &Receiver<Vec<u8>>) -> Vec<u8> {
    rx.try_iter().flatten().collect()
}

#[test]
fn a_focused_display_gets_modifiers_and_the_clients_own_shortcuts() {
    let (mut rt, rx) = with_console(Kind::Display);
    modifier(&mut rt, Code::ShiftLeft, true, Mods::default());
    assert_eq!(sent(&rx), crate::vnc::key(0xffe1, true));
    modifier(&mut rt, Code::ShiftLeft, false, Mods::default());
    assert_eq!(sent(&rx), crate::vnc::key(0xffe1, false));
    let ctrl = Mods {
        ctrl: true,
        cmd: true,
        ..Mods::default()
    };
    press(&mut rt, Key::Command('k'), ctrl);
    assert_eq!(sent(&rx), crate::vnc::key(0x6b, true));
    assert!(
        rt.state.palette.is_none(),
        "the shortcut belongs to the guest now"
    );
    press(&mut rt, Key::Escape, Mods::default());
    assert!(
        sent(&rx).ends_with(&crate::vnc::key(0xff1b, true)),
        "so does Escape"
    );
}

#[test]
fn left_ctrl_and_left_alt_give_the_keyboard_back() {
    let (mut rt, rx) = with_console(Kind::Display);
    modifier(&mut rt, Code::ControlLeft, true, Mods::default());
    modifier(
        &mut rt,
        Code::AltLeft,
        true,
        Mods {
            ctrl: true,
            cmd: true,
            ..Mods::default()
        },
    );
    modifier(
        &mut rt,
        Code::AltLeft,
        false,
        Mods {
            ctrl: true,
            cmd: true,
            alt: true,
            ..Mods::default()
        },
    );
    assert_eq!(rt.state.focused_console, None);
    let up = |k| crate::vnc::key(k, false);
    let all = sent(&rx);
    for k in [crate::input::CTRL, crate::input::ALT] {
        assert!(
            all.windows(8).any(|w| w == up(k)),
            "no key stays down in the guest"
        );
    }
    press(&mut rt, Key::Text("/".into()), Mods::default());
    assert!(sent(&rx).is_empty(), "keys belong to the client again");
}

#[test]
fn a_terminal_gets_ctrl_c_and_ctrl_shift_c_copies() {
    let (mut rt, rx) = with_console(Kind::Terminal);
    let ctrl = Mods {
        ctrl: true,
        cmd: !cfg!(target_os = "macos"),
        ..Mods::default()
    };
    press(&mut rt, Key::Command('c'), ctrl);
    assert_eq!(sent(&rx), [3]);
    if !cfg!(target_os = "macos") {
        press(&mut rt, Key::Command('c'), Mods { shift: true, ..ctrl });
        assert!(sent(&rx).is_empty());
    }
}

#[test]
fn the_keyboard_opens_the_menu_for_the_selection() {
    for (k, shift) in [(Key::ContextMenu, false), (Key::Function(10), true)] {
        let mut rt = client();
        let web = key(&rt.state, "web");
        click(&mut rt, &web);
        press(
            &mut rt,
            k,
            Mods {
                shift,
                ..Mods::default()
            },
        );
        assert_eq!(rt.state.menu.as_ref().expect("a menu").0, [web]);
    }
}

#[test]
fn a_dialog_opens_ready_to_type_and_a_question_on_cancel() {
    let mut rt = client();
    click(&mut rt, "new-vm");
    press(&mut rt, Key::Text("x".into()), Mods::default());
    let f = rt.state.form.as_ref().unwrap();
    assert_eq!(f.values()["name"], "x");
    press(&mut rt, Key::Escape, Mods::default());
    let web = key(&rt.state, "web");
    rt.state.act(crate::guests::Act::Stop, &[web]);
    settle(&mut rt);
    press(&mut rt, Key::Enter, Mods::default());
    assert!(
        rt.state.form.is_none(),
        "Enter on a new question must not stop the guest"
    );
    assert!(rt.state.notices.is_empty());
}

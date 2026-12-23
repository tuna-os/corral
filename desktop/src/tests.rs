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
    assert!(rt.state.focused("main").is_some());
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
    assert!(rt.state.focused("main").is_none());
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

/// Puts the guest's console in its own window, as "Own window" does.
fn with_window() -> (Runtime<State>, Receiver<Vec<u8>>, String) {
    let (mut rt, rx) = with_console(Kind::Display);
    let web = key(&rt.state, "web");
    let guest = web.clone();
    rt.update(move |s, tx| crate::ui::open_window(s, &guest, tx));
    settle(&mut rt);
    let window = format!("guest-{web}");
    assert_eq!(rt.shared_window_keys(), std::slice::from_ref(&window));
    rx.try_iter().for_each(drop);
    (rt, rx, window)
}

#[test]
fn a_guest_moves_to_its_own_window_and_keeps_its_connection() {
    let (mut rt, rx, window) = with_window();
    assert_eq!(rt.state.consoles.len(), 1, "one guest never connects twice");
    assert_eq!(
        (rt.state.consoles[0].id, &rt.state.consoles[0].window),
        (77, &window)
    );
    assert!(
        rt.find("window-back").is_some(),
        "the page says where the console is"
    );
    rt.with_window(&window, |w| {
        w.frame(0.05);
        w.frame(0.05);
        let (x, y) = w
            .find(&crate::ui::console_key(77))
            .expect("the console is in the window");
        w.pointer_down(x, y);
        w.pointer_up(x, y);
        w.frame(0.05);
        w.key(KeyEvent {
            key: Key::Text("a".into()),
            mods: Mods::default(),
        });
        w.frame(0.05);
    });
    assert!(rt.state.focused(&window).is_some());
    assert!(
        rt.state.focused("main").is_none(),
        "each window has its own focus"
    );
    assert!(sent(&rx).ends_with(&crate::vnc::key(0x61, true)));
    // The other window still has the client's shortcuts.
    press(&mut rt, Key::Text("?".into()), Mods::default());
    assert!(rt.state.shortcuts);
    rt.state.window_closed(&window);
    assert_eq!(rt.state.consoles[0].window, "main", "it is back on the page");
}

#[test]
fn a_window_of_its_own_hears_a_modifier_that_is_pressed_alone() {
    let (mut rt, rx, window) = with_window();
    let code = |key, pressed, mods| PhysicalInput::Key {
        key,
        mods,
        pressed,
        repeat: false,
        text: None,
        consumed_mods: Mods::default(),
    };
    let ctrl = Mods {
        ctrl: true,
        ..Mods::default()
    };
    rt.with_window(&window, |w| {
        w.frame(0.05);
        w.frame(0.05);
        let (x, y) = w.find(&crate::ui::console_key(77)).unwrap();
        w.pointer_down(x, y);
        w.pointer_up(x, y);
        w.frame(0.05);
        w.physical_input(code(Code::ControlLeft, true, Mods::default()));
        w.physical_input(code(Code::AltLeft, true, ctrl));
        w.physical_input(code(Code::AltLeft, false, ctrl));
        w.frame(0.05);
    });
    let all = sent(&rx);
    let down = crate::vnc::key(crate::input::CTRL, true);
    assert!(all.windows(8).any(|w| w == down), "the guest gets Ctrl");
    assert!(
        rt.state.focused(&window).is_none(),
        "and the chord gives the keyboard back"
    );
}

#[test]
fn a_finger_clicks_and_the_key_bar_shows() {
    let (mut rt, rx) = with_console(Kind::Display);
    assert!(rt.find("key-bar").is_none());
    let (x, y) = rt.find(&crate::ui::console_key(77)).unwrap();
    rt.touch(1, rune::TouchPhase::Started, x, y, 0.0);
    rt.touch(1, rune::TouchPhase::Ended, x, y, 0.1);
    settle(&mut rt);
    let all = sent(&rx);
    let presses = all.chunks(6).filter(|m| m[0] == 5 && m[1] == 1).count();
    assert_eq!(presses, 1, "one tap is one click: {all:?}");
    assert!(rt.find("key-bar").is_some());
    click(&mut rt, "bar-Ctrl");
    assert!(
        rt.state.focused("main").is_some(),
        "the bar gives the keyboard back"
    );
    sent(&rx);
    press(&mut rt, Key::Text("c".into()), Mods::default());
    let k = crate::vnc::key;
    let want = [k(0xffe3, true), k(0x63, true), k(0x63, false), k(0xffe3, false)].concat();
    assert_eq!(sent(&rx), want);
    assert!(rt.state.consoles[0].sticky.is_empty(), "Ctrl counts for one key");
}

#[test]
fn a_finger_moves_the_cursor_in_trackpad_mode() {
    let (mut rt, rx) = with_console(Kind::Display);
    rt.state.config.touch = "trackpad".into();
    settle(&mut rt);
    let (x, y) = rt.find(&crate::ui::console_key(77)).unwrap();
    rt.touch(1, rune::TouchPhase::Started, x + 100.0, y, 0.0);
    rt.frame(0.016);
    let from = rt.state.consoles[0].cursor.unwrap();
    for i in 1..6 {
        rt.touch(
            1,
            rune::TouchPhase::Moved,
            x + 100.0 + 12.0 * i as f32,
            y,
            0.05 * i as f64,
        );
        rt.frame(0.016);
    }
    rt.touch(1, rune::TouchPhase::Ended, x + 160.0, y, 0.4);
    settle(&mut rt);
    let to = rt.state.consoles[0].cursor.unwrap();
    assert!(to.0 > from.0 && to.1 == from.1, "{from:?} to {to:?}");
    let all = sent(&rx);
    assert!(all.chunks(6).all(|m| m[1] == 0), "moving presses no button");
}

#[test]
fn a_dashboard_widget_moves_with_the_pointer() {
    let mut rt = client();
    rt.state.go(Screen::Overview);
    settle(&mut rt);
    click(&mut rt, "dash-edit");
    assert!(rt.state.dash.edit);
    let before = rt.state.layout();
    let (x, y) = rt.find("grab-capacity").unwrap();
    rt.pointer_down(x, y);
    for i in 1..=10 {
        rt.pointer_move(x + 40.0 * i as f32, y);
        rt.frame(0.016);
    }
    rt.pointer_up(x + 400.0, y);
    settle(&mut rt);
    let at = |l: &[crate::boards::Entry]| l.iter().find(|e| e.id == "capacity").unwrap().x;
    assert_eq!(at(&before), 0);
    assert!(at(&rt.state.layout()) > 2, "{:?}", rt.state.layout());
    rt.state.undo_board();
    assert_eq!(rt.state.layout(), before);
}

#[test]
fn the_keys_that_go_to_a_page() {
    let mut rt = client();
    let text = |t: &str| Key::Text(t.into());
    press(&mut rt, text("g"), Mods::default());
    press(&mut rt, text("t"), Mods::default());
    assert_eq!(rt.state.screen, Screen::Topology);
    assert_eq!(rt.state.config.dock, "", "t after g does not open the tasks");
    press(&mut rt, text("t"), Mods::default());
    assert_eq!(rt.state.config.dock, "tasks");
    // The sidebar would go to "Topology" for a t. The shortcut comes first.
    click(&mut rt, "nav-Settings");
    press(&mut rt, text("t"), Mods::default());
    assert_eq!(
        (&rt.state.screen, &*rt.state.config.dock),
        (&Screen::Settings, "")
    );
    press(&mut rt, text("v"), Mods::default());
    assert_eq!(rt.state.config.tree, "namespace");
}

#[test]
fn ctrl_picks_guests_in_the_tree() {
    let mut rt = client();
    let (web, db) = (key(&rt.state, "web"), key(&rt.state, "db"));
    rt.state.toggle_guest(&web);
    rt.state.toggle_guest(&db);
    assert_eq!(rt.state.with_selection(&db), [web.clone(), db.clone()]);
    rt.state.toggle_guest(&web);
    assert_eq!(rt.state.selection(), [db]);
}

#[test]
fn a_view_brings_back_the_filter_and_a_csv_file_runs_no_formula() {
    let mut rt = client();
    let s = &mut rt.state;
    s.config.views.push(crate::config::SavedView {
        name: "Databases".into(),
        filter: "db".into(),
        hidden: crate::ui::COLUMNS
            .iter()
            .map(|c| c.0.to_string())
            .filter(|c| c != "tags")
            .collect(),
        ..Default::default()
    });
    s.use_view(0);
    assert_eq!(s.vm_rows.len(), 1);
    s.vm_rows[0].tags = vec!["=1+1".into()];
    assert_eq!(s.csv(), "\"Name\",\"Tags\"\r\n\"db\",\"'=1+1\"\r\n");
}

#[test]
fn a_long_press_on_a_guest_opens_its_menu() {
    let mut rt = client();
    let web = key(&rt.state, "web");
    for at in [web.clone(), format!("tree-{web}")] {
        let (x, y) = rt.find(&at).unwrap();
        rt.touch(1, rune::TouchPhase::Started, x, y, 0.0);
        for _ in 0..16 {
            rt.frame(0.05);
        }
        let menu = rt.state.menu.take();
        assert_eq!(
            menu.unwrap_or_else(|| panic!("no menu on {at}")).0,
            std::slice::from_ref(&web)
        );
        rt.touch(1, rune::TouchPhase::Ended, x, y, 0.8);
        settle(&mut rt);
        assert_eq!(
            rt.state.screen,
            Screen::Guests,
            "the finger that lifts is not a tap"
        );
    }
}

//! The gestures in docs/client-gestures.md, through the toolkit's own event
//! path. There is no window and no server.

use crate::api::{ApiError, Claim, Client};
use crate::console::{Console, Kind, Status};
use crate::guests::Act;
use crate::guests::tests::{key, state};
use crate::idle::Method;
use crate::model::{VdiPool, VdiScale};
use crate::state::{Screen, State, Taking};
use crate::wire::Outgoing;
use rune::{Env, Key, KeyEvent, Mods, PhysicalInput, PhysicalKeyCode as Code, Runtime};
use std::sync::mpsc::Receiver;
use std::time::Duration;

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
    rt.update(move |s, tx| crate::ui::open_window(s, &guest, None, tx));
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

fn remote() -> (Runtime<State>, u64, String) {
    let mut rt = client();
    let web = key(&rt.state, "web");
    let at = rt.state.fleet.vms.iter().position(|v| v.key() == web).unwrap();
    rt.state.fleet.vms[at].capabilities.rdp = true;
    rt.state.open_tab(&web, crate::state::REMOTE_TAB);
    settle(&mut rt);
    let c = &rt.state.consoles[0];
    assert_eq!((c.kind, &c.status), (Kind::Remote, &Status::SignIn(None)));
    let id = c.id;
    (rt, id, web)
}

/// Signs in through the dialog.
fn sign_in(rt: &mut Runtime<State>) {
    click(rt, "console-notice");
    settle(rt);
    let f = rt.state.form.as_mut().expect("the dialog opens");
    for (field, value) in f.fields.iter_mut().zip(["ann", " secret word "]) {
        match &mut field.input {
            crate::form::Input::Text(e) | crate::form::Input::Secret(e) => *e = rune::TextEdit::new(value),
            _ => panic!("another field"),
        }
    }
    rt.state.send_form();
    settle(rt);
}

#[test]
fn a_new_certificate_needs_a_person_and_only_then_the_password_goes_out() {
    use crate::rdp::End;
    let (mut rt, id, web) = remote();
    sign_in(&mut rt);
    let c = &rt.state.consoles[0];
    assert_eq!(c.status, Status::Connecting);
    assert_eq!(
        c.login.as_ref().unwrap().password,
        " secret word ",
        "spaces are part of a password"
    );

    rt.state.remote_ended(id, End::Certificate("AA:BB:CC:DD".into()));
    settle(&mut rt);
    let vm = rt.state.vm(&web).unwrap().clone();
    assert_eq!(
        rt.state.remote_memory(&vm).certificate,
        "",
        "nothing accepts it alone"
    );
    click(&mut rt, "certificate-accept");
    assert_eq!(rt.state.remote_memory(&vm).certificate, "AA:BB:CC:DD");
    assert_eq!(rt.state.consoles[0].status, Status::Connecting);

    // Another certificate later is not the same as a first one.
    rt.state.remote_ended(id, End::Certificate("EE:FF:00:11".into()));
    settle(&mut rt);
    assert!(matches!(
        rt.state.consoles[0].status,
        Status::Certificate { changed: true, .. }
    ));
    click(&mut rt, "certificate-cancel");
    let c = &rt.state.consoles[0];
    assert_eq!((&c.status, &c.login), (&Status::SignIn(None), &None));
    assert_eq!(rt.state.remote_memory(&vm).certificate, "AA:BB:CC:DD");
}

#[test]
fn the_client_keeps_the_user_name_and_never_the_password() {
    use crate::rdp::End;
    let (mut rt, id, web) = remote();
    sign_in(&mut rt);
    rt.state.remote_open(id);
    settle(&mut rt);
    let c = &rt.state.consoles[0];
    assert_eq!((&c.status, &c.login), (&Status::Open, &None));
    let vm = rt.state.vm(&web).unwrap().clone();
    assert_eq!(rt.state.remote_memory(&vm).user, "ann");
    assert!(
        !serde_json::to_string(&rt.state.config)
            .unwrap()
            .contains("secret")
    );

    rt.state.remote_ended(id, End::Refused("No.".into()));
    settle(&mut rt);
    assert_eq!(rt.state.consoles[0].status, Status::SignIn(Some("No.".into())));
}

#[test]
fn only_a_guest_that_offers_it_has_the_remote_desktop_page() {
    let mut rt = client();
    let web = key(&rt.state, "web");
    rt.state.open_tab(&web, 0);
    settle(&mut rt);
    let vm = rt.state.vm(&web).unwrap().clone();
    assert!(!Act::Remote.applies(&vm));
    rt.state.open_tab(&web, crate::state::REMOTE_TAB);
    settle(&mut rt);
    assert!(rt.state.consoles.is_empty());
}

/// Gives the console a notice, as the broker's answer does.
fn nobody_there(rt: &mut Runtime<State>) {
    rt.state.consoles[0].idle.nobody();
    settle(rt);
}

/// True if the app tells the broker that somebody is there.
fn told(rt: &Runtime<State>) -> bool {
    rt.state.consoles[0].idle.method() == Method::Post
}

type Use = fn(&mut Runtime<State>);

#[test]
fn any_input_cancels_the_notice_of_an_unused_desktop() {
    for kind in [Kind::Display, Kind::Terminal] {
        let uses: [(&str, Use); 5] = [
            ("a key", |rt| press(rt, Key::Text("a".into()), Mods::default())),
            ("a modifier", |rt| {
                modifier(rt, Code::ShiftLeft, true, Mods::default())
            }),
            ("the mouse", |rt| {
                let (x, y) = rt.find("idle-lane-77").unwrap();
                rt.pointer_move(x, y);
                settle(rt);
                assert!(!told(rt), "a pointer that rests is nobody");
                rt.pointer_move(x + 3.0, y);
            }),
            ("a click", |rt| click(rt, "idle-lane-77")),
            ("the button", |rt| click(rt, "idle-stay-77")),
        ];
        for (what, use_it) in uses {
            let (mut rt, rx) = with_console(kind);
            press(&mut rt, Key::Text("a".into()), Mods::default());
            assert!(!sent(&rx).is_empty());
            assert!(rt.find("idle-lane-77").is_none() && !told(&rt), "no notice yet");
            nobody_there(&mut rt);
            assert!(rt.find("idle-stay-77").is_some() && !told(&rt));
            use_it(&mut rt);
            settle(&mut rt);
            assert!(told(&rt), "{what} on {kind:?}");
            assert!(rt.find("idle-stay-77").is_none(), "{what}");
            sent(&rx);
            press(&mut rt, Key::Text("b".into()), Mods::default());
            assert!(!sent(&rx).is_empty(), "after {what}, keys go to the guest");
        }
    }
}

/// A server that gives each request the next of `answers`, and says what came.
fn broker(answers: Vec<(&'static str, &'static str)>) -> (Client, Receiver<String>) {
    use std::io::{BufRead, BufReader, Write};
    let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let url = format!("http://{}", listener.local_addr().unwrap());
    let (tx, rx) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        for (status, body) in answers {
            let (mut stream, _) = listener.accept().unwrap();
            let mut lines = BufReader::new(&stream).lines().map(Result::unwrap);
            let request = lines.next().unwrap();
            for _ in lines.by_ref().take_while(|l| !l.is_empty()) {}
            drop(lines);
            tx.send(request).unwrap();
            let length = body.len();
            write!(
                stream,
                "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {length}\r\nConnection: close\r\n\r\n{body}"
            )
            .unwrap();
        }
    });
    (Client::new(url, None), rx)
}

#[test]
fn the_broker_hears_that_somebody_is_there_and_says_why_it_closed_a_console() {
    let (mut rt, _rx) = with_console(Kind::Display);
    let (client, requests) = broker(vec![
        ("200 OK", r#"{"desktop":true,"closesIn":90,"grace":900}"#),
        ("502 Bad Gateway", r#"{"error":"it restarts"}"#),
        ("200 OK", r#"{"desktop":true,"noticeIn":1800,"grace":900}"#),
        ("200 OK", r#"{"desktop":true,"closed":true,"grace":900}"#),
    ]);
    rt.state.client = Some(client);
    rt.state.consoles[0].vm.namespace = "lab".into();
    let path = crate::api::idle_path(&rt.state.consoles[0].vm).unwrap();
    let asked = |rt: &mut Runtime<State>, method: &str| {
        let turn = rt.state.consoles[0].idle.turn();
        rt.state.send_idle(77, turn);
        settle(rt);
        let request = requests.try_recv().unwrap();
        assert_eq!(request, format!("{method} {path} HTTP/1.1"));
    };
    asked(&mut rt, "GET");
    let notice = rt.state.consoles[0].idle.notice(std::time::Instant::now());
    assert!(matches!(notice, Some(crate::idle::Notice::Soon { .. })));
    press(&mut rt, Key::Text("a".into()), Mods::default());
    asked(&mut rt, "POST");
    assert!(told(&rt), "the server did not hear it, so the app says it again");
    asked(&mut rt, "POST");
    assert!(!told(&rt));
    rt.state.consoles[0].status = Status::Closed("Connection lost.".into());
    rt.state.idle_ended(77);
    let Status::Closed(why) = &rt.state.consoles[0].status else {
        panic!("the console is closed");
    };
    assert!(why.contains("nobody used the desktop"), "{why}");
}

/// The sizes that the client asked the guest for.
fn asked(rx: &Receiver<Vec<u8>>) -> Vec<(u16, u16)> {
    let be = |b: &[u8]| u16::from_be_bytes([b[0], b[1]]);
    rx.try_iter()
        .filter(|m| m.first() == Some(&251))
        .map(|m| (be(&m[2..]), be(&m[4..])))
        .collect()
}

#[test]
fn with_resize_set_the_guest_follows_the_window() {
    for (setting, follows) in [("resize", true), ("fit", false), ("actual", false)] {
        let (mut rt, _) = with_console(Kind::Display);
        rt.state.config.display = setting.into();
        let vm = rt.state.consoles[0].vm.clone();
        rt.state.consoles.clear();
        rt.state.open_console(vm, Kind::Display, "main".into());
        let (out, rx) = Outgoing::test();
        let c = &mut rt.state.consoles[0];
        (c.out, c.status, c.can_resize) = (Some(out), Status::Open, true);
        settle(&mut rt);
        let first = asked(&rx);
        rt.state.full_screen.insert("main".into());
        settle(&mut rt);
        let then = asked(&rx);
        if follows {
            let (w, h) = rt.state.consoles[0].area;
            assert_eq!(then.last(), Some(&(w as u16, h as u16)), "{first:?} {then:?}");
        } else {
            assert!(
                first.is_empty() && then.is_empty(),
                "{setting}: {first:?} {then:?}"
            );
        }
    }
}

#[test]
fn the_buttons_move_a_picture_between_the_two_clipboards() {
    let (mut rt, _, _) = remote();
    let (out, rx) = Outgoing::test();
    let c = &mut rt.state.consoles[0];
    (c.out, c.status, c.can_paste) = (Some(out), Status::Open, true);
    let board = rune::clipboard::memory();
    rt.use_clipboard(&board);
    let red = rune::ClipboardImage::from_rgba(1, 1, &[255, 0, 0, 255]).unwrap();
    settle(&mut rt);
    assert!(rt.find("guest-copy").is_none(), "the guest has copied nothing");

    board.set_content(rune::ClipboardContent::new("").with_image(red.clone()));
    click(&mut rt, "send-clipboard");
    assert_eq!(sent(&rx), crate::vnc::picture(red.png()));

    rt.state.consoles[0].feed.rfb().copied = Some(crate::vnc::Copied::Picture(red.png().to_vec()));
    rt.state.consoles[0].take_frame();
    settle(&mut rt);
    board.set_text("mine");
    click(&mut rt, "guest-copy");
    assert_eq!(board.read_format("image/png"), Some(red.png().to_vec()));
}

const OFFICE: &str = "vm/lab/office";

/// The Desktops page, and a pool that makes a desktop when none is free.
fn office() -> Runtime<State> {
    let mut rt = client();
    let pool = VdiPool {
        id: OFFICE.into(),
        name: "office".into(),
        scale: Some(VdiScale {
            can_grow: true,
            ..VdiScale::default()
        }),
        ..VdiPool::default()
    };
    rt.state.screen = Screen::Desktops;
    rt.state.lists.vdi_pools = Some(vec![pool]);
    rt.state.taking = Some(Taking {
        ticket: 7,
        pool: OFFICE.into(),
        name: "office".into(),
        says: None,
    });
    settle(&mut rt);
    rt
}

fn made() -> Result<Claim, ApiError> {
    Ok(Claim::Making("Your desktop is being made".into(), Duration::ZERO))
}

#[test]
fn a_person_waits_for_a_desktop_that_the_pool_makes() {
    let (claim, stop) = (
        format!("vdi-claim-{OFFICE}"),
        format!("vdi-stop-waiting-{OFFICE}"),
    );
    let mut rt = office();
    assert!(rt.find(&claim).is_some());
    rt.state.pool_answered(7, made());
    let down = ApiError {
        message: "down".into(),
        status: 0,
    };
    // The server restarts: they still wait.
    rt.state.pool_answered(7, Err(down));
    settle(&mut rt);
    assert!(rt.find(&stop).is_some() && rt.state.notices.is_empty());
    rt.state.pool_answered(7, Ok(Claim::Desktop(Box::default())));
    assert!(rt.state.taking.is_none() && rt.state.notices.len() == 1);

    let mut rt = office();
    rt.state.pool_answered(7, made());
    settle(&mut rt);
    click(&mut rt, &stop);
    assert!(rt.state.taking.is_none());
    // An answer that comes late does not start the wait again.
    rt.state.pool_answered(7, made());
    assert!(rt.state.taking.is_none() && rt.find(&claim).is_some());
}

#[test]
fn a_pool_that_refuses_says_why() {
    let mut rt = office();
    rt.state.taking = None;
    settle(&mut rt);
    // The client of this test reaches no server.
    click(&mut rt, &format!("vdi-claim-{OFFICE}"));
    assert!(rt.state.taking.is_none());
    assert_eq!(rt.state.notices[0].title, "Desktop from office failed");
}

/// An open console of the integrated display, at a server that answers the
/// question about the display with `pods`, one for each time it is asked.
fn displayed(pods: &[&str]) -> (Runtime<State>, u64, Receiver<String>) {
    let mut rt = client();
    let web = key(&rt.state, "web");
    let at = rt.state.fleet.vms.iter().position(|v| v.key() == web).unwrap();
    rt.state.fleet.vms[at].integrated_display = true;
    let answers = pods.iter().map(|pod| {
        let body = format!(r#"{{"open":true,"display":true,"pod":"{pod}"}}"#);
        ("200 OK", &*body.leak())
    });
    let (client, requests) = broker(answers.collect());
    rt.state.client = Some(client);
    let vm = rt.state.fleet.vms[at].clone();
    rt.state.open_console(vm, Kind::Display, "main".into());
    let id = rt.state.consoles[0].id;
    rt.state.remote_open(id);
    (rt, id, requests)
}

#[test]
fn a_display_that_moved_to_another_pod_connects_again() {
    use crate::rdp::End;
    let (mut rt, id, requests) = displayed(&["old", "old", "", "new"]);
    rt.state.full_screen.insert("main".into());
    rt.state.remote_ended(id, End::Closed("Gone.".into()));
    for attempt in 0..3 {
        rt.state.send_moved(id, attempt);
    }
    let c = &rt.state.consoles[0];
    assert_ne!(c.id, id, "it is a new session");
    assert_eq!((c.status.clone(), &*c.window), (Status::Connecting, "main"));
    assert!(rt.state.full_screen.contains("main"));
    let asked = requests.try_iter().collect::<Vec<_>>();
    assert_eq!(asked.len(), 4);
    assert!(
        asked[0].starts_with("GET /api/vms/") && asked[0].contains("/rdp"),
        "{asked:?}"
    );
}

#[test]
fn a_display_in_the_same_pod_stays_closed() {
    use crate::rdp::End;
    // Another viewer can have taken the console.
    let pods = ["old"; 1 + crate::moved::TRIES as usize];
    let (mut rt, id, requests) = displayed(&pods);
    rt.state.remote_ended(id, End::Closed("Gone.".into()));
    for attempt in 0..=crate::moved::TRIES {
        rt.state.send_moved(id, attempt);
    }
    assert_eq!(rt.state.consoles[0].id, id);
    assert_eq!(rt.state.consoles[0].status, Status::Closed("Gone.".into()));
    assert_eq!(requests.try_iter().count(), pods.len());
}

#[test]
fn only_a_session_that_closed_waits_for_the_display_to_move() {
    use crate::rdp::End;
    for end in [End::Refused("No.".into()), End::Certificate("AA".into())] {
        let (mut rt, id, requests) = displayed(&["old", "new"]);
        rt.state.remote_ended(id, end);
        rt.state.send_moved(id, 0);
        assert_eq!(rt.state.consoles[0].id, id);
        assert_eq!(requests.try_iter().count(), 1);
    }
}

#[test]
fn a_console_closed_or_connected_again_while_waiting_is_left_alone() {
    use crate::rdp::End;
    let (mut rt, id, requests) = displayed(&["old", "new"]);
    rt.state.remote_ended(id, End::Closed("Gone.".into()));
    rt.state.consoles.clear();
    rt.state.send_moved(id, 0);
    assert!(rt.state.consoles.is_empty());
    assert_eq!(requests.try_iter().count(), 1);

    let (mut rt, id, requests) = displayed(&["old", "new"]);
    rt.state.remote_ended(id, End::Closed("Gone.".into()));
    rt.state.reconnect(id);
    let second = rt.state.consoles[0].id;
    rt.state.send_moved(id, 0);
    assert_eq!(rt.state.consoles[0].id, second);
    assert_eq!(requests.try_iter().count(), 1);
}

#[test]
fn a_remote_desktop_of_the_guest_does_not_connect_again() {
    use crate::rdp::End;
    let (mut rt, id, _) = remote();
    let (client, requests) = broker(vec![("200 OK", r#"{"open":true,"pod":"new"}"#)]);
    rt.state.client = Some(client);
    sign_in(&mut rt);
    rt.state.remote_open(id);
    rt.state.remote_ended(id, End::Closed("Gone.".into()));
    rt.state.send_moved(id, 0);
    assert_eq!(rt.state.consoles[0].id, id);
    assert!(requests.try_recv().is_err(), "the server is not asked");
}

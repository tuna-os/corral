//! What floats above the page: dialogs, menus, the command palette and
//! messages.

use super::*;
use crate::form::{Form, Input};
use crate::state::Tone;
use rune::TextEdit;
use rune_kit::{
    Dialog, Field, Menu, Select, SelectAppearance, SelectOption, Switch, TextArea, TextInput, Toast,
    ToastRegion,
};

pub fn build(s: &State, k: &Kit, layer: &mut Vec<El>) {
    if let Some((keys, at)) = &s.menu {
        context(s, k, keys, *at, layer);
    }
    if let Some((t, at)) = &s.target {
        super::menus::build(s, k, t, *at, layer);
    }
    if s.shortcuts {
        Dialog::new("shortcuts", "Shortcuts")
            .open(true)
            .width(560.0)
            .fit()
            .body_scrollable(true)
            .on_close(|s: &mut State| s.shortcuts = false)
            .child(
                col()
                    .w_full()
                    .padding(16.0)
                    .child(super::settings::shortcut_list(s, k)),
            )
            .build(k, layer);
    }
    if let Some(f) = &s.form {
        dialog(s, f, k, layer);
    }
    if let Some(q) = &s.palette {
        palette(s, q, k, layer);
    }
    if !s.notices.is_empty() {
        let toasts = s.notices.iter().map(|n| {
            let id = n.id;
            let (icon, color) = match n.tone {
                Tone::Good => (&glyphs::CIRCLE_CHECK, k.c.success.icon),
                Tone::Bad => (&glyphs::WARNING, k.c.danger.icon),
                Tone::Info => (&glyphs::INFO, k.c.info.icon),
            };
            let mut t = Toast::new(format!("notice-{id}"), n.title.clone())
                .lead(rune::icon(icon, 16.0).color(color))
                .closable()
                .on_close(move |s: &mut State| s.notices.retain(|n| n.id != id));
            if !n.detail.is_empty() {
                t = t.description(n.detail.clone());
            }
            t.build(k)
        });
        layer.push(toasts.fold(ToastRegion::new(), ToastRegion::toast).build(k));
    }
}

fn context(s: &State, k: &Kit, keys: &[String], at: rune::PointerPress, layer: &mut Vec<El>) {
    let vms = s.guests(keys);
    let Some(first) = vms.first() else { return };
    let title = if vms.len() == 1 {
        first.name.clone()
    } else {
        format!("{} guests", vms.len())
    };
    let mut menu = Menu::new("guest-menu")
        .at(at.x, at.y)
        .open(true)
        .label(title.clone())
        .on_close(|s: &mut State| s.menu = None)
        .group_label(title);
    if let [one] = keys {
        let key = one.clone();
        let label = if s.selection().contains(one) {
            "Take out of the selection"
        } else {
            "Select"
        };
        menu = menu
            .item(
                rune_kit::MenuItem::new(label)
                    .key("menu-select")
                    .on_select(move |s: &mut State| {
                        s.menu = None;
                        s.toggle_guest(&key);
                    }),
            )
            .separator();
    }
    let mut any = false;
    for act in Act::ALL {
        let fits = vms.iter().any(|v| act.applies(v)) && (vms.len() == 1 || act.is_bulk());
        if !fits {
            continue;
        }
        if act.starts_group() && any {
            menu = menu.separator();
        }
        any = true;
        menu = menu.item(vm::menu_item(s, act, first, keys.to_vec()));
    }
    menu.build_overlay(k, layer);
}

/// The text of one field. The toolkit needs a value even when the dialog has
/// just closed, so there is a spare one.
fn edit(s: &mut State, i: usize) -> &mut TextEdit {
    match s
        .form
        .as_mut()
        .and_then(|f| f.fields.get_mut(i))
        .map(|f| &mut f.input)
    {
        Some(Input::Text(e) | Input::Secret(e) | Input::Area(e)) => e,
        _ => &mut s.scratch,
    }
}

fn dialog(s: &State, f: &Form, k: &Kit, layer: &mut Vec<El>) {
    let submit = |s: &mut State, _: &mut Tx| s.send_form();
    let mut body = col().w_full().px(16.0).pt(4.0).pb(16.0).gap(14.0);
    // The first text field gets the focus. If there is none, Cancel does.
    let first = f
        .fields
        .iter()
        .position(|field| f.shows(field) && matches!(&field.input, Input::Text(_) | Input::Secret(_)));
    let focus = match (first, &f.confirm) {
        (Some(i), _) => Some(format!("field-{}", f.fields[i].key)),
        (None, Some(_)) => Some("confirm-word".to_string()),
        _ => None,
    };
    // The key is new for each dialog, so a dialog that follows another mounts again.
    body = body.key(format!("form-{}", f.id)).on_mount({
        let focus = focus.clone();
        move |_: &mut State, tx: &mut Tx| {
            if let Some(key) = &focus {
                tx.focus_when_shown(key.clone(), false);
            }
        }
    });
    for t in &f.text {
        body = body.child(text(&**t).font(k.ty.small).color(k.c.text_muted).wrap());
    }
    for (i, field) in f.fields.iter().enumerate().filter(|(_, field)| f.shows(field)) {
        let key = format!("field-{}", field.key);
        let control = match &field.input {
            Input::Text(e) => TextInput::new(e)
                .label(field.label.clone())
                .width(None)
                .placeholder(field.hint.clone())
                .on_edit(move |s: &mut State| edit(s, i))
                .on_submit(submit)
                .build(k)
                .key(key),
            Input::Secret(e) => TextInput::new(e)
                .label(field.label.clone())
                .width(None)
                .secure()
                .on_edit(move |s: &mut State| edit(s, i))
                .on_submit(submit)
                .build(k)
                .key(key),
            Input::Area(e) => TextArea::new(e)
                .label(field.label.clone())
                .width(None)
                .placeholder(field.hint.clone())
                .rows(4)
                .on_edit(move |s: &mut State| edit(s, i))
                .build(k)
                .key(key),
            Input::Toggle(on) => {
                body = body.child(
                    Switch::new(*on)
                        .label(field.label.clone())
                        .on_toggle(move |s: &mut State| {
                            if let Some(Input::Toggle(on)) = s
                                .form
                                .as_mut()
                                .and_then(|f| f.fields.get_mut(i))
                                .map(|f| &mut f.input)
                            {
                                *on = !*on;
                            }
                        })
                        .build(k)
                        .key(key),
                );
                continue;
            }
            Input::Choice { options, at } => {
                let name = key.clone();
                Select::options(
                    key.clone(),
                    options
                        .iter()
                        .map(|(id, label)| SelectOption::new(id.clone(), label.clone())),
                )
                .appearance(SelectAppearance::Field)
                .fill()
                .label(field.label.clone())
                .current(Some(at))
                .open(s.open_select.as_deref() == Some(&key))
                .on_toggle(move |s: &mut State| {
                    s.open_select = if s.open_select.as_deref() == Some(&name) {
                        None
                    } else {
                        Some(name.clone())
                    };
                })
                .on_close(|s: &mut State| s.open_select = None)
                .on_choose(move |s: &mut State, v: &str, _: &mut Tx| {
                    s.open_select = None;
                    if let Some(Input::Choice { at, .. }) = s
                        .form
                        .as_mut()
                        .and_then(|f| f.fields.get_mut(i))
                        .map(|f| &mut f.input)
                    {
                        *at = v.to_string();
                    }
                })
                .build(k, layer)
            }
        };
        let control = if first == Some(i) {
            control.autofocus()
        } else {
            control
        };
        body = body.child(Field::new().label(field.label.clone()).control(control).build(k));
    }
    if let Some((word, typed)) = &f.confirm {
        body = body.child(
            Field::new()
                .label(format!("Type {word} to confirm"))
                .control(
                    TextInput::new(typed)
                        .label(format!("Type {word} to confirm"))
                        .width(None)
                        .on_edit(
                            |s: &mut State| match s.form.as_mut().and_then(|f| f.confirm.as_mut()) {
                                Some((_, e)) => e,
                                None => &mut s.scratch,
                            },
                        )
                        .on_submit(submit)
                        .build(k)
                        .key("confirm-word"),
                )
                .build(k),
        );
    }
    if let Some(e) = &f.error {
        body = body.child(
            text(&**e)
                .font(k.ty.small)
                .color(k.c.danger.fg)
                .wrap()
                .key("form-error")
                .role("alert"),
        );
    }
    // P4: Cancel comes first, so the button that destroys something never starts with the focus.
    let cancel = Button::new("Cancel")
        .variant(ButtonVariant::Ghost)
        .on_press(|s: &mut State| s.form = None)
        .build(k)
        .key("form-cancel");
    let footer = row().w_full().gap(8.0).justify_end().child(cancel).child(
        Button::new(if f.busy {
            "Working…".to_string()
        } else {
            f.submit.clone()
        })
        .variant(if f.danger {
            ButtonVariant::Danger
        } else {
            ButtonVariant::Submit
        })
        .disabled(f.busy || !f.confirmed())
        .on_press(submit)
        .build(k)
        .key("form-submit"),
    );
    let dialog = Dialog::new("dialog", f.title.clone())
        .open(true)
        .body_scrollable(true)
        .movable(s.dialog_at, |s: &mut State, at| s.dialog_at = at);
    // A long dialog keeps the size that a person gave it. A question is as large as its text.
    let dialog = match s.config.dialog_size.filter(|_| f.fields.len() > 3) {
        Some(size) => dialog.resizable(size, resize_dialog),
        None if f.fields.len() > 3 => dialog.resizable([520.0, 560.0], resize_dialog),
        None => dialog.width(480.0).fit(),
    };
    dialog
        .on_close(|s: &mut State| s.form = None)
        .child(body)
        .footer(footer)
        .build(k, layer);
}

fn resize_dialog(s: &mut State, [w, h]: [f32; 2]) -> [f32; 2] {
    let size = [w.clamp(360.0, 1100.0), h.clamp(280.0, 1000.0)];
    s.config.dialog_size = Some(size);
    size
}

// ── Command palette ─────────────────────────────────────────────

pub enum Command {
    Go(Screen),
    Guest(String),
    Act(Act, String),
    NewVm,
    NewCt,
    Refresh,
    Tree(&'static str),
    Dock(&'static str),
    Shortcuts,
    Board(usize),
}

/// The kinds that a prefix such as `node:` keeps.
const KINDS: [&str; 7] = ["vm", "ct", "node", "pool", "page", "view", "do"];

fn kind_of(c: &Command) -> &'static str {
    match c {
        Command::Guest(_) => "vm",
        Command::Go(Screen::Ct(_)) => "ct",
        Command::Go(Screen::Node(_)) => "node",
        Command::Go(Screen::Namespace(_)) => "namespace",
        Command::Go(_) => "page",
        Command::Tree(_) | Command::Board(_) => "view",
        _ => "do",
    }
}

/// What the palette offers for some words, best first.
pub fn commands(s: &State, query: &str) -> Vec<(String, String, Command)> {
    let (kind, query) = match query.trim_start().split_once(':') {
        Some((kind, rest)) if KINDS.contains(&kind) => (Some(kind), rest),
        _ => (None, query),
    };
    // Words such as `node=n1` or `status=stopped` choose guests, as in the table's filter.
    let (filter, rest): (Vec<&str>, Vec<&str>) = query.split_whitespace().partition(|w| w.contains('='));
    let (filter, query) = (filter.join(" "), rest.join(" "));
    let query = query.as_str();
    let fits = |vm: &Vm| filter.is_empty() || vm.matches(&filter);
    let mut all: Vec<(String, String, Command)> = Vec::new();
    for vm in s.fleet.vms.iter().filter(|v| fits(v)) {
        all.push((
            vm.name.clone(),
            vm.status_text().to_string(),
            Command::Guest(vm.key()),
        ));
    }
    for ct in &s.fleet.cts {
        all.push((
            ct.name.clone(),
            "Container".into(),
            Command::Go(Screen::Ct(ct.key())),
        ));
    }
    for n in &s.fleet.nodes {
        all.push((
            n.name.clone(),
            "Node".into(),
            Command::Go(Screen::Node(n.name.clone())),
        ));
    }
    for (name, screen) in super::tree::all_pages(s) {
        all.push((name, "Page".into(), Command::Go(screen)));
    }
    let mut spaces: Vec<&str> = s
        .fleet
        .vms
        .iter()
        .map(|v| v.namespace.as_str())
        .filter(|n| !n.is_empty())
        .collect();
    spaces.sort();
    spaces.dedup();
    for n in spaces {
        all.push((
            n.into(),
            "Namespace".into(),
            Command::Go(Screen::Namespace(n.into())),
        ));
    }
    for (id, label) in super::TREE_VIEWS {
        all.push((
            format!("Group the tree {}", label.to_lowercase()),
            "View".into(),
            Command::Tree(id),
        ));
    }
    for (i, b) in s
        .boards()
        .list
        .iter()
        .enumerate()
        .filter(|_| s.screen == Screen::Overview)
    {
        all.push((format!("Dashboard {}", b.name), "View".into(), Command::Board(i)));
    }
    all.push(("Tasks".into(), "Panel".into(), Command::Dock("tasks")));
    all.push(("Events".into(), "Panel".into(), Command::Dock("events")));
    all.push(("Shortcuts".into(), "Help".into(), Command::Shortcuts));
    all.push(("New virtual machine".into(), "Command".into(), Command::NewVm));
    all.push(("New container".into(), "Command".into(), Command::NewCt));
    all.push(("Refresh".into(), "Command".into(), Command::Refresh));
    if !query.trim().is_empty() {
        for vm in s.fleet.vms.iter().filter(|v| fits(v)) {
            for act in Act::ALL
                .into_iter()
                .filter(|a| *a != Act::Open && a.applies(vm) && a.blocked(s, vm).is_none())
            {
                let label = format!("{} {}", act.label().trim_end_matches('…'), vm.name);
                all.push((label, "Action".into(), Command::Act(act, vm.key())));
            }
        }
    }
    if kind == Some("pool") {
        all = s
            .fleet
            .folders
            .iter()
            .map(|f| (f.path.clone(), "Pool".into(), Command::Go(Screen::Pools)))
            .collect();
    } else if let Some(kind) = kind {
        all.retain(|(_, _, c)| kind_of(c) == kind);
    } else if !filter.is_empty() {
        all.retain(|(_, _, c)| matches!(c, Command::Guest(_) | Command::Act(..)));
    }
    let words: Vec<String> = query
        .to_lowercase()
        .split_whitespace()
        .map(str::to_string)
        .collect();
    all.retain(|(label, _, _)| {
        let label = label.to_lowercase();
        words.iter().all(|w| label.contains(w.as_str()))
    });
    // A label that starts with the query comes first. The sort keeps the order of the others.
    let start = query.trim().to_lowercase();
    all.sort_by_key(|(label, _, _)| !label.to_lowercase().starts_with(&start));
    all.truncate(12);
    all
}

pub fn open_palette(s: &mut State, tx: &mut Tx) {
    s.palette = Some(TextEdit::new(""));
    s.palette_at = 0;
    tx.focus_when_shown("palette-input", false);
}

fn run(s: &mut State, i: usize) {
    let query = s.palette.take().map(|q| q.text.to_string()).unwrap_or_default();
    match commands(s, &query).into_iter().nth(i).map(|c| c.2) {
        Some(Command::Go(screen)) => s.go(screen),
        Some(Command::Guest(key)) => s.go(Screen::Vm(key)),
        Some(Command::Act(act, key)) => s.act(act, &[key]),
        Some(Command::NewVm) => s.ask_create_vm(),
        Some(Command::NewCt) => s.ask_create_ct(),
        Some(Command::Refresh) => s.refresh(),
        Some(Command::Tree(view)) => s.set_tree(view),
        Some(Command::Dock(tab)) => s.toggle_dock(tab),
        Some(Command::Shortcuts) => s.shortcuts = true,
        Some(Command::Board(i)) => s.show_board(i),
        None => {}
    }
}

fn palette(s: &State, q: &TextEdit, k: &Kit, layer: &mut Vec<El>) {
    let found = commands(s, &q.text);
    let n = found.len();
    let mut list = col().w_full().px(8.0).pb(8.0).gap(2.0);
    if found.is_empty() {
        list = list.child(muted(k, "Nothing matches.").px(8.0));
    }
    for (i, (label, detail, _)) in found.into_iter().enumerate() {
        let r = row()
            .key(format!("command-{i}"))
            .w_full()
            .px(10.0)
            .py(7.0)
            .gap(8.0)
            .radius(6.0)
            .hover_fill(k.c.hover)
            .label(format!("{label}, {detail}"))
            .on_press(move |s: &mut State| run(s, i))
            .child(
                text(label)
                    .font(k.ty.small)
                    .color(k.c.text_base)
                    .truncate()
                    .grow(1.0)
                    .min_w(0.0),
            )
            .child(text(detail).font(k.ty.small).color(k.c.text_faint));
        list = list.child(if i == s.palette_at { r.fill(k.c.hover) } else { r });
    }
    let input = TextInput::new(q)
        .label("Search and commands")
        .width(None)
        .placeholder("A guest, a page or an action. Also vm: node: do: tag=prod")
        .leading_icon(&glyphs::SEARCH)
        .on_edit(|s: &mut State| match &mut s.palette {
            Some(e) => e,
            None => &mut s.scratch,
        })
        .on_change(|s: &mut State, _: &mut Tx| s.palette_at = 0)
        .on_submit(|s: &mut State, _: &mut Tx| run(s, s.palette_at))
        .build(k)
        .key("palette-input");
    let body = col()
        .w_full()
        .gap(8.0)
        .child(el().w_full().px(16.0).child(input))
        .child(list)
        .on_key(move |s: &mut State, e, _| {
            match e.key {
                rune::Key::Down => s.palette_at = (s.palette_at + 1) % n.max(1),
                rune::Key::Up => s.palette_at = (s.palette_at + n.max(1) - 1) % n.max(1),
                _ => return false,
            }
            true
        });
    Dialog::new("palette", "Search and commands")
        .open(true)
        .width(560.0)
        .fit()
        .on_close(|s: &mut State| s.palette = None)
        .child(body)
        .build(k, layer);
}

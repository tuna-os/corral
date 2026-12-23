//! The panel under the page: what ran on the server, and what happened to the
//! open guest.

use super::*;
use rune_kit::SegmentedControl;
use serde_json::Value;

pub fn view(s: &State, k: &Kit) -> El {
    let events = s.config.dock == "events";
    let tabs = SegmentedControl::new(&["Tasks", "Events"], Some(usize::from(events)))
        .as_tabs()
        .fit()
        .label("What the panel shows")
        .on_pick(|s: &mut State, i, _: &mut Tx| {
            let tab = ["tasks", "events"][i.min(1)];
            if s.config.dock != tab {
                s.toggle_dock(tab);
            }
        })
        .build(k)
        .key("dock-tabs");
    let list = if events { event_list(s, k) } else { task_list(s, k) };
    col()
        .w_full()
        .h(220.0)
        .key("tasks")
        .border_sides([1.0, 0.0, 0.0, 0.0], k.c.border_muted)
        .fill(k.c.layer_01)
        .child(
            row()
                .w_full()
                .px(12.0)
                .pt(8.0)
                .items_center()
                .child(tabs)
                .child(el().grow(1.0))
                .child(
                    rune_kit::IconButton::new(&glyphs::CLOSE)
                        .label("Close the panel")
                        .on_press(|s: &mut State| {
                            let tab = s.config.dock.clone();
                            s.toggle_dock(&tab);
                        })
                        .build(k)
                        .key("dock-close"),
                ),
        )
        .child(scroller("tasks-scroll", col().w_full().padding(12.0).child(list)))
}

fn event_list(s: &State, k: &Kit) -> El {
    let Some(vm) = s.dock_guest() else {
        return muted(k, "Open or select one guest to see its events.");
    };
    if !vm.is_kubevirt() {
        return muted(k, format!("The {} backend keeps no events.", vm.backend));
    }
    let mut list = col()
        .w_full()
        .gap(4.0)
        .child(muted(k, format!("Events of {}", vm.name)));
    for e in &s.dock_events.1 {
        list = list.child(event(k, e));
    }
    if s.dock_events.1.is_empty() {
        list = list.child(muted(k, "Nothing happened lately."));
    }
    list
}

pub fn event(k: &Kit, e: &Value) -> El {
    let get = |f: &str| e.get(f).and_then(Value::as_str).unwrap_or_default();
    let color = if get("type") == "Warning" {
        k.c.warning.fg
    } else {
        k.c.text_muted
    };
    row()
        .w_full()
        .gap(12.0)
        .child(
            text(get("reason"))
                .font(k.ty.small)
                .color(color)
                .truncate()
                .w(160.0),
        )
        .child(
            text(get("message"))
                .font(k.ty.small)
                .color(k.c.text_base)
                .wrap()
                .selectable(true)
                .grow(1.0)
                .min_w(0.0),
        )
}

fn task_list(s: &State, k: &Kit) -> El {
    let mut list = col().w_full().gap(2.0);
    for w in &s.watches {
        let last = w.task.log.trim_end().lines().last().unwrap_or_default();
        let detail = if w.task.error.is_empty() {
            last
        } else {
            &w.task.error
        };
        let all = [w.task.log.trim_end(), &w.task.error].join("\n");
        list = list.child(task(
            s,
            k,
            format!("w-{}", w.id),
            &w.task.status,
            &w.title,
            detail,
            "",
            all.trim(),
            None,
        ));
    }
    for t in s.fleet.tasks.iter().take(60) {
        let title = if t.user.is_empty() {
            format!("{}: {}", t.action, t.target)
        } else {
            format!("{}: {} by {}", t.action, t.target, t.user)
        };
        let vm = s
            .fleet
            .vms
            .iter()
            .find(|v| t.target.rsplit('/').next() == Some(&v.name));
        list = list.child(task(
            s,
            k,
            format!("t-{}", t.id),
            &t.status,
            &title,
            &t.error,
            &t.duration,
            &t.error,
            vm,
        ));
    }
    if s.watches.is_empty() && s.fleet.tasks.is_empty() {
        list = list.child(muted(k, "Nothing has run since the server started."));
    }
    list
}

/// One task. A press shows all that it said.
#[allow(clippy::too_many_arguments)]
fn task(
    s: &State,
    k: &Kit,
    id: String,
    status: &str,
    title: &str,
    detail: &str,
    took: &str,
    all: &str,
    vm: Option<&Vm>,
) -> El {
    let open = s.open_task.as_ref() == Some(&id);
    let key = id.clone();
    let mut line = row().w_full().gap(8.0).items_center().child(
        task_row(k, status, title, if open { "" } else { detail }, took)
            .grow(1.0)
            .min_w(0.0)
            .py(2.0)
            .radius(4.0)
            .hover_fill(k.c.hover)
            .focusable(true)
            .expanded(open)
            .label(title.to_string())
            .on_press(move |s: &mut State| {
                s.open_task = if s.open_task.as_ref() == Some(&key) {
                    None
                } else {
                    Some(key.clone())
                }
            })
            .key(format!("task-{id}")),
    );
    if let Some(vm) = vm {
        let to = vm.key();
        line = line.child(small(k, "Open guest", &format!("task-open-{id}"), move |s, _| {
            s.go(Screen::Vm(to.clone()))
        }));
    }
    let mut out = col().w_full().child(line);
    if open {
        let all = if all.is_empty() {
            "It said nothing more."
        } else {
            all
        };
        out = out.child(
            text(all.to_string())
                .font(k.ty.mono)
                .color(k.c.text_base)
                .wrap()
                .selectable(true)
                .px(12.0)
                .py(6.0),
        );
    }
    out
}

pub fn task_row(k: &Kit, status: &str, title: &str, detail: &str, took: &str) -> El {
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
        .child(text(title).font(k.ty.small).color(k.c.text_base).truncate())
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

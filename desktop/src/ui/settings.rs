//! Settings of this client, and the name and colour of the server.

use super::*;
use crate::config::Config;
use crate::form::{Field, Form, Values};
use crate::input::Release;
use crate::model::Theme;
use crate::state::Tone;
use rune_kit::{SegmentedControl, Slider, Switch};
use serde_json::{Value, json};

/// A choice between a few values. `get` finds it in the settings.
fn choice(
    s: &State,
    k: &Kit,
    key: &'static str,
    label: &str,
    options: &[(&'static str, &str)],
    get: fn(&mut Config) -> &mut String,
) -> El {
    let mut now = s.config.clone();
    let at = options.iter().position(|o| o.0 == get(&mut now));
    let ids: Vec<&'static str> = options.iter().map(|o| o.0).collect();
    let labels: Vec<&str> = options.iter().map(|o| o.1).collect();
    line(
        k,
        label,
        SegmentedControl::new(&labels, at)
            .label(label.to_string())
            .fit()
            .on_pick(move |s: &mut State, i, _: &mut Tx| {
                *get(&mut s.config) = ids[i].into();
                s.set_config();
            })
            .build(k)
            .key(key),
    )
}

fn line(k: &Kit, label: &str, control: El) -> El {
    row()
        .w_full()
        .gap(12.0)
        .items_center()
        .flex_wrap()
        .child(
            text(label.to_string())
                .font(k.ty.small)
                .color(k.c.text_base)
                .w(200.0),
        )
        .child(control)
}

fn switch(k: &Kit, key: &'static str, label: &str, on: bool, get: fn(&mut Config) -> &mut bool) -> El {
    Switch::new(on)
        .label(label.to_string())
        .on_toggle(move |s: &mut State| {
            let v = get(&mut s.config);
            *v = !*v;
            s.set_config();
        })
        .build(k)
        .key(key)
}

fn swatches(s: &State, k: &Kit) -> El {
    let own = |label: &str, colour: &str, key: String| {
        let (on, to) = (s.config.accent == colour, colour.to_string());
        let paint = crate::config::colour(colour).map_or(k.c.layer_02, Color::srgb);
        row()
            .key(key)
            .px(8.0)
            .py(5.0)
            .gap(6.0)
            .radius(6.0)
            .items_center()
            .border(
                if on { 2.0 } else { 1.0 },
                if on { k.c.text_accent } else { k.c.border_muted },
            )
            .hover_fill(k.c.hover)
            .focusable(true)
            .role("radio")
            .checked(on)
            .label(label.to_string())
            .on_press(move |s: &mut State| {
                s.config.accent = to.clone();
                s.set_config();
            })
            .child(el().size(12.0, 12.0).radius(6.0).fill(paint))
            .child(text(label.to_string()).font(k.ty.small).color(k.c.text_base))
    };
    let mut r = row()
        .gap(6.0)
        .flex_wrap()
        .child(own("The server's", "", "accent-server".into()));
    for (name, colour) in accent::PRESETS {
        r = r.child(own(name, colour, format!("accent-{name}")));
    }
    r.child(small(k, "Another colour…", "accent-own", |s, _| s.ask_accent()))
}

pub const SHORTCUTS: &[(&str, &str)] = &[
    ("Ctrl+K", "Search and commands"),
    ("Ctrl+B", "Show or hide the sidebar"),
    ("F5 or Ctrl+R", "Load again"),
    ("/", "Filter the guests"),
    ("s", "Start the guest, or ask to stop it"),
    ("c", "Open the guest's console"),
    ("w", "Open the guest in its own window"),
    ("g then d", "Overview"),
    ("g then t", "Topology"),
    ("v", "Group the tree another way"),
    ("t", "Show or hide the tasks"),
    ("e", "Show or hide the events"),
    ("Delete", "Ask to delete the selected guests"),
    ("Shift+F10", "The menu of the selected guests"),
    ("?", "This list"),
    ("Ctrl+Alt+Enter", "In a console: full screen on or off"),
    ("Ctrl+Alt+End", "In a console: send Ctrl+Alt+Delete"),
];

pub fn shortcut_list(s: &State, k: &Kit) -> El {
    let release = Release::named(&s.config.release);
    let mut list = col().w_full().gap(6.0);
    for (keys, what) in SHORTCUTS {
        let keys = if cfg!(target_os = "macos") {
            keys.replace("Ctrl+K", "⌘K")
                .replace("Ctrl+B", "⌘B")
                .replace("Ctrl+R", "⌘R")
        } else {
            keys.to_string()
        };
        list = list.child(fact(k, &keys, *what));
    }
    list.child(fact(k, release.label(), "In a console: give the keyboard back"))
}

pub fn view(s: &State, k: &Kit) -> El {
    let c = &s.config;
    let looks = card(
        k,
        "Appearance",
        col()
            .w_full()
            .gap(14.0)
            .child(choice(
                s,
                k,
                "appearance",
                "Colours",
                &[
                    ("system", "Same as this computer"),
                    ("light", "Light"),
                    ("dark", "Dark"),
                ],
                |c| &mut c.appearance,
            ))
            .child(line(k, "Accent colour", swatches(s, k)))
            .child(line(
                k,
                "Text size",
                row()
                    .gap(12.0)
                    .items_center()
                    .child(
                        el().w(220.0).child(
                            Slider::new("text-size", c.text_size as f32)
                                .label("Text size")
                                .hide_label()
                                .range(80.0..=160.0)
                                .step(5.0)
                                .on_change(|s: &mut State, v: f32, _| {
                                    s.config.text_size = v.round() as u32;
                                    s.set_config();
                                })
                                .build(k),
                        ),
                    )
                    .child(
                        text(format!("{}%", c.text_size))
                            .font(k.ty.small)
                            .color(k.c.text_muted),
                    ),
            ))
            .child(choice(
                s,
                k,
                "density",
                "Rows of tables",
                &[("compact", "Close"), ("cosy", "Normal"), ("roomy", "Far apart")],
                |c| &mut c.density,
            ))
            .child(choice(
                s,
                k,
                "motion",
                "Animation",
                &[("system", "Same as this computer"), ("on", "On"), ("off", "Off")],
                |c| &mut c.motion,
            )),
    );
    let releases = Release::ALL.map(|(id, r)| (id, r.label()));
    let console = card(
        k,
        "Consoles",
        col()
            .w_full()
            .gap(14.0)
            .child(choice(
                s,
                k,
                "release",
                "Give the keyboard back with",
                &releases,
                |c| &mut c.release,
            ))
            .child(muted(
                k,
                "Press these keys on their own. In full screen, they also work.",
            ))
            .child(choice(
                s,
                k,
                "display",
                "Size of a display",
                &[
                    ("fit", "Fit the window"),
                    ("actual", "Actual size"),
                    ("resize", "Resize the guest"),
                ],
                |c| &mut c.display,
            ))
            .child(choice(
                s,
                k,
                "touch",
                "One finger",
                &[
                    ("auto", "Points"),
                    ("trackpad", "Moves the cursor, as a trackpad"),
                ],
                |c| &mut c.touch,
            ))
            .child(choice(
                s,
                k,
                "key-bar",
                "Bar of keys",
                &[
                    ("auto", "After a touch"),
                    ("always", "Always"),
                    ("never", "Never"),
                ],
                |c| &mut c.key_bar,
            )),
    );
    let keys = card(
        k,
        "Shortcuts",
        col()
            .w_full()
            .gap(12.0)
            .child(switch(
                k,
                "single-keys",
                "Shortcuts of a single key",
                c.single_keys,
                |c| &mut c.single_keys,
            ))
            .child(muted(k, "Shortcuts with Ctrl or Command always work."))
            .child(shortcut_list(s, k)),
    );
    let files = card(
        k,
        "Settings on another computer",
        col()
            .w_full()
            .gap(12.0)
            .child(muted(k, "The file holds these settings and your dashboards. It never holds the server's address or a token."))
            .child(
                row()
                    .gap(8.0)
                    .flex_wrap()
                    .child(small(k, "Save to a file…", "config-export", |s, tx| {
                        let text = s.config.export();
                        s.save_as(tx, "corral-desktop-settings.json", text);
                    }))
                    .child(small(k, "Load from a file…", "config-import", |s, tx| {
                        s.open_text(tx, |s, bytes| match s.config.import(&bytes) {
                            Ok(c) => {
                                s.config = c;
                                s.set_config();
                                s.notify(Tone::Good, "Settings loaded", "");
                            }
                            Err(e) => s.notify(Tone::Bad, "Settings were not loaded", e),
                        })
                    }))
                    .child(small(k, "Usual dialog size", "dialog-reset", |s, _| {
                        s.config.dialog_size = None;
                        s.set_config();
                    }))
                    .child(small(k, "Reset all settings…", "config-reset", |s, _| s.ask_reset())),
            ),
    );
    let mut out = page().child(looks).child(console).child(keys);
    if !s.read_only() {
        out = out.child(server(s, k));
    }
    scroller("settings", out.child(files).child(connection(s, k)))
}

fn server(s: &State, k: &Kit) -> El {
    let t = &s.fleet.theme;
    card(
        k,
        "Name and colour of the server",
        col()
            .w_full()
            .gap(8.0)
            .child(muted(k, "Everyone who uses this server sees these."))
            .child(fact(
                k,
                "Name",
                format!("{} {}", t.brand_emoji, t.brand_title).trim().to_string(),
            ))
            .child(fact(k, "Line under it", &*t.brand_subtitle))
            .child(fact(k, "Accent colour", &*t.accent))
            .child(row().child(small(k, "Change…", "brand", |s, _| s.ask_brand()))),
    )
}

fn connection(s: &State, k: &Kit) -> El {
    let c = s.client.as_ref();
    let who = [&s.who.name, &s.who.login]
        .into_iter()
        .find(|v| !v.is_empty())
        .cloned()
        .unwrap_or("Nobody: the server does not ask who you are".into());
    let mut buttons = row()
        .gap(8.0)
        .child(small(k, "Disconnect", "sign-out", |s, _| s.sign_out()));
    if c.is_some_and(|c| c.token().is_some()) {
        buttons = buttons.child(small(k, "Remove the saved token", "forget", |s, _| {
            s.forget_token()
        }));
    }
    card(
        k,
        "Connection",
        col()
            .w_full()
            .gap(8.0)
            .child(fact(
                k,
                "Server",
                c.map(|c| c.base().to_string()).unwrap_or_default(),
            ))
            .child(fact(k, "Signed in as", who))
            .child(fact(
                k,
                "Access",
                if s.read_only() { "Read only" } else { "Full" },
            ))
            .child(switch(
                k,
                "auto-connect",
                "Connect to this server when the client starts",
                s.config.auto_connect,
                |c| &mut c.auto_connect,
            ))
            .child(buttons),
    )
}

fn check_colour(v: &str) -> Result<(), String> {
    crate::config::colour(v)
        .map(|_| ())
        .ok_or("A colour is # and six digits, for example #3b82f6.".into())
}

/// The server clears a field that is sent empty and keeps one that is not sent.
fn brand_body(t: &Theme, v: &Values) -> Value {
    let mut body = json!({"accent": v["accent"], "brand_title": v["title"]});
    for (key, field) in [("brand_emoji", "emoji"), ("brand_subtitle", "subtitle")] {
        if !v[field].is_empty() {
            body[key] = json!(v[field]);
        }
    }
    if v["accent"] == t.accent {
        // For a new accent, the server keeps the one in its settings or derives it.
        body["accent_2"] = json!(t.accent_2);
    }
    body
}

impl State {
    /// Keeps the settings after a change, and uses them.
    pub fn set_config(&mut self) {
        self.apply_config();
        self.save_config();
    }

    fn ask_accent(&mut self) {
        let now = self.config.accent.clone();
        self.ask(
            Form::new("Accent colour", "Use", |s, v| {
                check_colour(&v["colour"])?;
                s.form = None;
                s.config.accent = v["colour"].clone();
                s.set_config();
                Ok(())
            })
            .text("The client makes it lighter or darker where text needs it.")
            .field(Field::text("colour", "Colour", &now).hint("#3b82f6").required()),
        );
    }

    fn ask_reset(&mut self) {
        self.ask(
            Form::new("Reset all settings?", "Reset", |s, _| {
                s.form = None;
                let mut new = Config::default();
                new.server.clone_from(&s.config.server);
                new.signed_in = s.config.signed_in;
                s.config = new;
                s.set_config();
                Ok(())
            })
            .text("Your dashboards, saved views and settings on this computer are removed. The connection stays.")
            .danger(),
        );
    }

    fn ask_brand(&mut self) {
        let t: Theme = self.fleet.theme.clone();
        self.ask(
            Form::new("Name and colour of the server", "Save", {
                let t = t.clone();
                move |s, v| {
                    check_colour(&v["accent"])?;
                    s.submit(
                        "Name and colour",
                        "PUT",
                        "/api/theme".into(),
                        Some(brand_body(&t, v)),
                    );
                    Ok(())
                }
            })
            .field(Field::text("title", "Name", &t.brand_title).required())
            .field(
                Field::text("emoji", "Sign before the name", &t.brand_emoji).hint("Leave empty to keep it"),
            )
            .field(Field::text("subtitle", "Line under it", &t.brand_subtitle).hint("Leave empty to keep it"))
            .field(Field::text("accent", "Accent colour", &t.accent).required()),
        );
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn an_empty_brand_field_is_not_sent() {
        let t = Theme {
            accent: "#111111".into(),
            accent_2: "#222222".into(),
            custom_css: "a{}".into(),
            ..Theme::default()
        };
        let body = |accent: &str, emoji: &str| {
            let v = [
                ("title", "Lab"),
                ("emoji", emoji),
                ("subtitle", ""),
                ("accent", accent),
            ];
            brand_body(&t, &v.map(|(k, v)| (k, v.to_string())).into())
        };
        assert_eq!(
            body("#111111", ""),
            json!({"accent": "#111111", "accent_2": "#222222", "brand_title": "Lab"})
        );
        assert_eq!(
            body("#333333", "X"),
            json!({"accent": "#333333", "brand_title": "Lab", "brand_emoji": "X"})
        );
    }
}

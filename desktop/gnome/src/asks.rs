//! The dialogs: forms and questions on top of the window.

use crate::hardware::Forward;
use crate::state::{Ask, Corral, HERE, NewMachine, NewServer, READY, Source};
use adw::prelude::*;

/// Changes the open form.
fn edit<T>(a: &mut Corral, pick: fn(&mut Ask) -> Option<&mut T>, f: impl FnOnce(&mut T)) {
    if let Some(form) = a.ask.as_mut().and_then(pick) {
        f(form);
    }
}

fn machine(ask: &mut Ask) -> Option<&mut NewMachine> {
    match ask {
        Ask::Create(n) => Some(n),
        _ => None,
    }
}

fn address(ask: &mut Ask) -> Option<&mut NewServer> {
    match ask {
        Ask::Server(n) => Some(n),
        _ => None,
    }
}

fn port(ask: &mut Ask) -> Option<&mut Forward> {
    match ask {
        Ask::Forward(n) => Some(n),
        _ => None,
    }
}

fn close(a: &mut Corral, _: &mut Event<'_>) {
    a.ask = None;
}

/// A form with Cancel and one other button, which gets the form's values.
fn form(
    title: &str,
    word: &str,
    ready: bool,
    groups: impl IntoIterator<Item = PreferencesGroup<Corral>>,
    done: impl Fn(&mut Corral, Ask) -> Result<(), String> + 'static,
) -> Dialog<Corral> {
    Dialog::preferences(title, groups)
        .size(480.0, 0.0)
        .answers(
            Button::new("cancel", "Cancel").on_press(close),
            Button::new("done", word)
                .style(ButtonStyle::Suggested)
                .enabled(ready)
                .on_press(move |a: &mut Corral, _| {
                    let Some(ask) = a.ask.clone() else { return };
                    match done(a, ask) {
                        Ok(()) => a.ask = None,
                        Err(e) => a.say(e),
                    }
                }),
        )
        .on_close(close)
}

/// A question about something that cannot be taken back.
fn question(
    heading: String,
    body: &str,
    word: &str,
    style: ResponseStyle,
    done: impl Fn(&mut Corral, &mut Event<'_>) + 'static,
) -> AlertDialog<Corral> {
    AlertDialog::new(heading, body)
        .response("cancel", "Cancel", ResponseStyle::Default)
        .response("done", word, style)
        .on_response(move |a: &mut Corral, id, ev| {
            a.ask = None;
            if id == "done" {
                done(a, ev);
            }
        })
}

/// A form that asks for one name.
fn name(
    title: &str,
    word: &str,
    value: &str,
    set: fn(&mut Ask, String),
    done: fn(&mut Corral, String),
) -> Dialog<Corral> {
    let row =
        EntryRow::new("name", "Name")
            .text(value)
            .autofocus()
            .on_change(move |a: &mut Corral, text, _| {
                if let Some(ask) = &mut a.ask {
                    set(ask, text);
                }
            });
    let value = value.trim().to_string();
    let ready = !value.is_empty();
    form(
        title,
        word,
        ready,
        [PreferencesGroup::new().row(row)],
        move |a, _| {
            done(a, value.clone());
            Ok(())
        },
    )
}

impl Corral {
    /// Puts the open question on the window.
    pub fn asks(&self, window: Window<Self>) -> Window<Self> {
        let Some(ask) = &self.ask else { return window };
        match ask {
            Ask::Create(n) => window.dialog(Some(self.create_form(n))),
            Ask::Server(n) => window.dialog(Some(server_form(n))),
            Ask::Clone(of, new) => window.dialog(Some(name(
                &format!("Clone {of}"),
                "Clone",
                new,
                |ask, text| {
                    if let Ask::Clone(_, new) = ask {
                        *new = text;
                    }
                },
                |a, new| {
                    if let Some(vm) = a.vm() {
                        let path = crate::state::local(&vm.name, "/clone");
                        let good = format!("{new} is ready");
                        a.send(
                            HERE,
                            "POST",
                            path,
                            Some(serde_json::json!({"newName": new})),
                            &good,
                        );
                    }
                },
            ))),
            Ask::Rename(of, new) => window.dialog(Some(name(
                &format!("Rename {of}"),
                "Rename",
                new,
                |ask, text| {
                    if let Ask::Rename(_, new) = ask {
                        *new = text;
                    }
                },
                |a, new| a.rename(new.to_string()),
            ))),
            Ask::Snapshot(new) => window.dialog(Some(name(
                "New Snapshot",
                "Take",
                new,
                |ask, text| *ask = Ask::Snapshot(text),
                |a, new| a.snapshot("POST", "", Some(serde_json::json!({"name": new}))),
            ))),
            Ask::Grow(size) => window.dialog(Some(self.grow_form(*size))),
            Ask::Forward(f) => window.dialog(Some(port_form(f))),
            Ask::SignIn(user, password, sound, card) => {
                let offered = self.console.as_ref().map(|c| c.id) == self.card_offered;
                let card = (offered && self.card_offered.is_some()).then_some(*card);
                window.dialog(Some(sign_in_form(user, password, *sound, card)))
            }
            Ask::Shortcuts => window.dialog(Some(shortcuts())),
            Ask::About => window.dialog(Some(
                AboutDialog::new(
                    "Corral",
                    "computer-symbolic",
                    "The Corral developers",
                    env!("CARGO_PKG_VERSION"),
                )
                .comments("Virtual machines on this computer and on your servers")
                .link("Website", "https://github.com/tuna-os/corral")
                .link("Report an Issue", "https://github.com/tuna-os/corral/issues")
                .license("Apache License 2.0")
                .on_close(close),
            )),
            _ => window.alert(self.alert(ask)),
        }
    }

    fn alert(&self, ask: &Ask) -> Option<AlertDialog<Self>> {
        use ResponseStyle::{Destructive, Suggested};
        Some(match ask {
            Ask::Delete(name) => question(
                format!("Delete {name}?"),
                "Its disks and snapshots are deleted too. This cannot be undone.",
                "Delete",
                Destructive,
                |a, _| a.delete(),
            ),
            Ask::ForceOff(name) => question(
                format!("Turn {name} off?"),
                "This is like pulling the plug. What the guest did not save is lost.",
                "Force Off",
                Destructive,
                |a, _| a.power("stop"),
            ),
            Ask::Restore(snapshot) => {
                let name = snapshot.clone();
                question(
                    format!("Go back to {snapshot}?"),
                    "Everything that changed in the machine since then is lost.",
                    "Restore",
                    Destructive,
                    move |a, _| a.snapshot("POST", &format!("/{}/restore", crate::api::escape(&name)), None),
                )
            }
            Ask::DeleteSnapshot(snapshot) => {
                let name = snapshot.clone();
                question(
                    format!("Delete the snapshot {snapshot}?"),
                    "The machine itself does not change.",
                    "Delete",
                    Destructive,
                    move |a, _| a.snapshot("DELETE", &format!("/{}", crate::api::escape(&name)), None),
                )
            }
            Ask::UpdateDesktop(server, id, member) => {
                let vdi = self.server(server).and_then(|s| s.vdi.as_ref());
                let desktop = vdi.and_then(|v| v.desktops.iter().find(|d| d.id == *id).cloned());
                let (server, id, member) = (server.clone(), id.clone(), member.clone());
                question(
                    format!("Update {member}?"),
                    &desktop.unwrap_or_default().update_text(),
                    "Restart and Update",
                    Suggested,
                    move |a, _| a.update_desktop(&server, &id, &member),
                )
            }
            Ask::ReleaseDesktop(server, id, member) => {
                let vdi = self.server(server).and_then(|s| s.vdi.as_ref());
                let desktop = vdi.and_then(|v| v.desktops.iter().find(|d| d.id == *id).cloned());
                let (server, id, member) = (server.clone(), id.clone(), member.clone());
                question(
                    format!("Give back {member}?"),
                    desktop.unwrap_or_default().release_text(),
                    "Give Back",
                    Destructive,
                    move |a, _| a.release_desktop(&server, &id, &member),
                )
            }
            Ask::ForgetServer(url) => {
                let (id, name) = (url.clone(), self.server(url).map_or(url.as_str(), |s| &s.name));
                question(
                    format!("Remove {name}?"),
                    "The app forgets the server and its token. The machines there stay as they are.",
                    "Remove",
                    Destructive,
                    move |a, _| a.forget(&id, true),
                )
            }
            Ask::Quit => {
                let names: Vec<String> = self.running_here().into_iter().map(|v| v.name).collect();
                AlertDialog::new(
                    "Shut Down and Quit?",
                    format!(
                        "Machines on this computer run only while the app is open: {}.",
                        names.join(", ")
                    ),
                )
                .response("cancel", "Cancel", ResponseStyle::Default)
                .response("force", "Force Off", Destructive)
                .response("done", "Shut Down", Suggested)
                .on_response(|a: &mut Self, id, _| {
                    a.ask = None;
                    match id.as_str() {
                        "done" => a.leave(false),
                        "force" => a.leave(true),
                        _ => return,
                    }
                    a.say("Shutting down…");
                })
            }
            _ => return None,
        })
    }

    fn snapshot(&mut self, method: &'static str, suffix: &str, body: Option<serde_json::Value>) {
        if let Some((server, vm)) = self
            .selected
            .as_ref()
            .map(|s| s.0.clone())
            .zip(self.vm().cloned())
        {
            let path = crate::api::vm_path(&vm, &format!("/snapshots{suffix}"));
            self.send(&server, method, path, body, "Done");
        }
    }

    fn create_form(&self, n: &NewMachine) -> Dialog<Self> {
        let here = n.server == HERE;
        let mut place = PreferencesGroup::new();
        if self.servers.len() > 1 {
            let all = self.servers.iter().map(|s| (s.id.as_str(), s.name.as_str()));
            place = place.row(
                ComboRow::new("where", "Location", all)
                    .selected(&n.server)
                    .on_select(|a: &mut Self, id, _| a.ask_create(&id)),
            );
        }
        if !here && n.contexts.len() > 1 {
            let all = n.contexts.iter().map(|(name, _)| (name.as_str(), name.as_str()));
            place = place.row(
                ComboRow::new("target", "Hypervisor", all)
                    .selected(&n.target)
                    .on_select(|a: &mut Self, id, _| edit(a, machine, |n| n.target = id)),
            );
        }
        let size = PreferencesGroup::new()
            .row(
                SpinRow::new("new-cpu", "Processors", 1.0, 256.0)
                    .value(f64::from(n.cpu))
                    .on_change(|a: &mut Self, v, _| edit(a, machine, |n| n.cpu = v as u32)),
            )
            .row(
                SpinRow::new("new-memory", "Memory", 0.5, 1024.0)
                    .subtitle("In GiB")
                    .step(0.5, 1)
                    .value(n.memory)
                    .on_change(|a: &mut Self, v, _| edit(a, machine, |n| n.memory = v)),
            )
            .row(
                SpinRow::new("new-disk", "Disk", 1.0, 16384.0)
                    .subtitle("In GiB. The file grows as the guest uses it")
                    .value(n.disk)
                    .on_change(|a: &mut Self, v, _| edit(a, machine, |n| n.disk = v)),
            )
            .row(
                SwitchRow::new("uefi", "UEFI")
                    .subtitle("Turn off for very old systems")
                    .active(n.uefi)
                    .on_toggle(|a: &mut Self, on, _| edit(a, machine, |n| n.uefi = on)),
            )
            .row(
                SwitchRow::new("secure-boot", "Secure Boot")
                    .subtitle("Needs firmware with enrolled keys")
                    .active(n.secure_boot)
                    .visible(here && n.uefi)
                    .on_toggle(|a: &mut Self, on, _| edit(a, machine, |n| n.secure_boot = on)),
            )
            .row(
                SwitchRow::new("tpm", "TPM 2.0")
                    .subtitle("Windows 11 needs it")
                    .active(n.tpm)
                    .visible(here)
                    .on_toggle(|a: &mut Self, on, _| edit(a, machine, |n| n.tpm = on)),
            );
        let source = PreferencesGroup::new()
            .row(
                EntryRow::new("new-name", "Name")
                    .text(&n.name)
                    .autofocus()
                    .on_change(|a: &mut Self, text, _| edit(a, machine, |n| n.name = text)),
            )
            .row(source_row(n));
        let source = match &n.source {
            Source::File(f) => {
                let name = f.rsplit('/').next().unwrap_or_default();
                source.row(
                    ActionRow::new("file", "File")
                        .subtitle(if name.is_empty() {
                            "A disc or disk image"
                        } else {
                            name
                        })
                        .button(
                            Button::new("choose-file", "Choose…").on_press(|_: &mut Self, ev| {
                                let kinds = [("Disc and Disk Images", &["iso", "qcow2", "img", "raw"][..])];
                                ev.open_file("Choose an Image", &kinds, |a: &mut Self, file, _| {
                                    let file = file.to_string_lossy().into_owned();
                                    edit(a, machine, |n| n.source = Source::File(file));
                                });
                            }),
                        ),
                )
            }
            Source::Url(u) => source.row(
                EntryRow::new("url", "Address of an ISO or disk image")
                    .text(u)
                    .on_change(|a: &mut Self, text, _| edit(a, machine, |n| n.source = Source::Url(text))),
            ),
            _ => source,
        };
        form(
            "New Machine",
            "Create",
            !n.name.trim().is_empty(),
            [source, place, size],
            |a, ask| match ask {
                Ask::Create(n) => a.create(&n),
                _ => Ok(()),
            },
        )
    }

    fn grow_form(&self, size: f64) -> Dialog<Self> {
        let now = self.vm().map_or(0.0, |v| crate::hardware::gib(&v.disk)).max(1.0);
        let row = SpinRow::new("size", "New Size", now, 16384.0)
            .subtitle("In GiB")
            .value(size)
            .on_change(|a: &mut Self, v, _| a.ask = Some(Ask::Grow(v)));
        let group = PreferencesGroup::new()
            .description(
                "A disk can grow but not shrink. Make the partition larger inside the guest afterwards.",
            )
            .row(row);
        form("Enlarge Disk", "Enlarge", size > now, [group], |a, ask| {
            if let (Ask::Grow(size), Some(vm)) = (ask, a.vm()) {
                let path = crate::state::local(&vm.name, "/disk");
                let body = serde_json::json!({"size": format!("{}G", size as u64)});
                a.send(HERE, "POST", path, Some(body), "The disk is larger now");
            }
            Ok(())
        })
    }
}

/// What the machine starts from.
fn source_row(n: &NewMachine) -> ComboRow<Corral> {
    let mut all: Vec<(String, String)> = Vec::new();
    if n.server == HERE {
        all.extend(
            READY
                .iter()
                .enumerate()
                .map(|(i, r)| (format!("ready-{i}"), format!("Download {}", r.0))),
        );
        all.push(("file".into(), "A file of this computer".into()));
    }
    all.extend(n.images.iter().map(|i| {
        (
            format!("image-{}", i.name),
            if i.description.is_empty() {
                i.name.clone()
            } else {
                i.description.clone()
            },
        )
    }));
    all.push(("url".into(), "A web address".into()));
    let now = match &n.source {
        Source::File(_) => "file".to_string(),
        Source::Url(_) => "url".into(),
        Source::Ready(i) => format!("ready-{i}"),
        Source::Catalog(name) => format!("image-{name}"),
    };
    ComboRow::new(
        "source",
        "Start From",
        all.iter().map(|(id, name)| (id.as_str(), name.as_str())),
    )
    .selected(now)
    .on_select(|a: &mut Corral, id, _| {
        edit(a, machine, |n| {
            n.source = match id.split_once('-') {
                Some(("ready", i)) => Source::Ready(i.parse().unwrap_or(0)),
                Some(("image", name)) => Source::Catalog(name.into()),
                _ if id == "file" => Source::File(String::new()),
                _ => Source::Url(String::new()),
            };
        });
    })
}

fn server_form(n: &NewServer) -> Dialog<Corral> {
    let exposed = crate::api::normalize_server(&n.url).is_ok_and(|u| crate::api::is_exposed(&u));
    let mut group = PreferencesGroup::new()
        .description("A computer that runs “corral web”.")
        .row(
            EntryRow::new("server-url", "Address")
                .text(&n.url)
                .autofocus()
                .on_change(|a: &mut Corral, text, _| edit(a, address, |n| n.url = text)),
        )
        .row(
            EntryRow::new("server-name", "Name")
                .text(&n.name)
                .on_change(|a: &mut Corral, text, _| edit(a, address, |n| n.name = text)),
        )
        .row(
            EntryRow::new(
                "server-token",
                if n.old.is_some() { "New Token" } else { "Token" },
            )
            .secret()
            .text(&n.token)
            .on_change(|a: &mut Corral, text, _| edit(a, address, |n| n.token = text)),
        );
    if exposed && !n.token.is_empty() {
        group = group.row(
            ActionRow::new("exposed", "Others Can Read the Token")
                .subtitle(
                    "This address has no encryption. Use https, or a private network such as Tailscale.",
                )
                .icon("dialog-warning-symbolic"),
        );
    }
    let (title, word) = if n.old.is_some() {
        ("Edit Server", "Save")
    } else {
        ("Add Server", "Add")
    };
    form(
        title,
        word,
        !n.url.trim().is_empty(),
        [group],
        |a, ask| match ask {
            Ask::Server(n) => a.add_server(&n),
            _ => Ok(()),
        },
    )
}

fn port_form(f: &Forward) -> Dialog<Corral> {
    let group = PreferencesGroup::new()
        .row(
            ComboRow::new("protocol", "Protocol", [("tcp", "TCP"), ("udp", "UDP")])
                .selected(&f.protocol)
                .on_select(|a: &mut Corral, id, _| edit(a, port, |f| f.protocol = id)),
        )
        .row(
            SpinRow::new("host-port", "Port on This Computer", 1024.0, 65535.0)
                .value(f64::from(f.host))
                .on_change(|a: &mut Corral, v, _| edit(a, port, |f| f.host = v as u16)),
        )
        .row(
            SpinRow::new("guest-port", "Port in the Guest", 1.0, 65535.0)
                .value(f64::from(f.guest))
                .on_change(|a: &mut Corral, v, _| edit(a, port, |f| f.guest = v as u16)),
        );
    form("Forward a Port", "Add", true, [group], |a, ask| {
        if let Ask::Forward(f) = ask {
            let taken = |h: &crate::hardware::Hardware| {
                h.forwards
                    .iter()
                    .any(|o| (&o.protocol, o.host) == (&f.protocol, f.host))
            };
            if a.details.hardware.as_ref().is_some_and(taken) {
                return Err("This port is in the list already.".into());
            }
            a.change(|h| h.forwards.push(f));
        }
        Ok(())
    })
}

/// `card` is the state of the smart card switch, if the server offers a card.
fn sign_in_form(user: &str, password: &str, sound: bool, card: Option<bool>) -> Dialog<Corral> {
    let mut group = PreferencesGroup::new()
        .row(
            EntryRow::new("user", "User")
                .text(user)
                .on_change(|a: &mut Corral, text, _| {
                    if let Some(Ask::SignIn(user, ..)) = &mut a.ask {
                        *user = text;
                    }
                }),
        )
        .row(
            EntryRow::new("password", "Password")
                .secret()
                .text(password)
                .on_change(|a: &mut Corral, text, _| {
                    if let Some(Ask::SignIn(_, password, ..)) = &mut a.ask {
                        *password = text;
                    }
                }),
        )
        .row(
            SwitchRow::new("remote-sound", "Play Sound")
                .active(sound)
                .on_toggle(|a: &mut Corral, on, _| {
                    if let Some(Ask::SignIn(_, _, sound, _)) = &mut a.ask {
                        *sound = on;
                    }
                }),
        );
    if let Some(card) = card {
        group = group.row(
            SwitchRow::new("remote-card", "Connect Smart Card")
                .subtitle("The guest can use the card in this computer until you disconnect it")
                .active(card)
                .on_toggle(|a: &mut Corral, on, _| {
                    if let Some(Ask::SignIn(_, _, _, card)) = &mut a.ask {
                        *card = on;
                    }
                }),
        );
    }
    form(
        "Sign In",
        "Sign In",
        !user.trim().is_empty(),
        [group],
        |a, ask| {
            if let Ask::SignIn(user, password, sound, card) = ask {
                a.sign_in(user.trim().into(), password, sound, card);
            }
            Ok(())
        },
    )
}

fn shortcuts() -> ShortcutsDialog<Corral> {
    ShortcutsDialog::new()
        .section(
            "Console",
            [
                ("Give the keyboard back", "<Control>Alt_L"),
                ("Full screen", "<Control><Alt>f"),
                ("Copy in a terminal", "<Control><Shift>c"),
                ("Paste in a terminal", "<Control><Shift>v"),
            ],
        )
        .section(
            "General",
            [
                ("New machine", "<Control>n"),
                ("Search", "<Control>f"),
                ("Full screen", "F11"),
                ("Keyboard shortcuts", "<Control>question"),
                ("Quit", "<Control>q"),
            ],
        )
        .on_close(close)
}

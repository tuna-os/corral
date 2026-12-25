//! Desktops from a server's VDI broker: get one, connect to it, update it and
//! give it back.

use crate::api;
use crate::console::Kind;
use crate::model::{Capabilities, VdiDesktop, VdiPool, Vm};
use crate::state::{Answer, Ask, Corral, HERE, Tab};
use adw::prelude::*;
use serde_json::Value;

/// What a server's broker says. A server without one has none of this.
#[derive(Default)]
pub struct Vdi {
    pub pools: Vec<VdiPool>,
    pub desktops: Vec<VdiDesktop>,
}

/// The desktop whose console the person asked for. It opens once, and not at
/// all if the person goes to something else first.
pub struct Waiting {
    pub server: String,
    /// Tells a late answer from one that still counts.
    pub ticket: u64,
    /// The desktop's id. A claim says it only in its answer.
    pub desktop: Option<String>,
    /// The broker was asked which console to open.
    asked: bool,
}

/// `/api/vdi/{what}/{kind}/{namespace}/{name}/{action}`. An id has slashes,
/// and each part of it is a part of the path.
fn path(what: &str, id: &str, action: &str) -> String {
    let id: Vec<String> = id.split('/').map(api::escape).collect();
    format!("/api/vdi/{what}/{}/{action}", id.join("/"))
}

/// The desktop in the broker's answer.
fn desktop_in(answer: Value) -> VdiDesktop {
    serde_json::from_value(answer).unwrap_or_default()
}

impl Corral {
    pub fn refresh_vdi(&mut self, id: &str) {
        if id == HERE || self.server(id).is_none_or(|s| s.vdi_busy) {
            return;
        }
        let server = id.to_string();
        let started = self.job(
            id,
            |c| {
                Ok((
                    c.get::<Option<Vec<VdiPool>>>("/api/vdi/pools")?
                        .unwrap_or_default(),
                    c.get::<Option<Vec<VdiDesktop>>>("/api/vdi/desktops")?
                        .unwrap_or_default(),
                ))
            },
            move |app, answer| app.vdi_listed(&server, answer),
        );
        if let Some(s) = self.server_mut(id) {
            s.vdi_busy = started;
        }
    }

    pub fn vdi_listed(&mut self, id: &str, answer: Answer<(Vec<VdiPool>, Vec<VdiDesktop>)>) {
        let Some(s) = self.server_mut(id) else { return };
        s.vdi_busy = false;
        match answer {
            Ok((pools, desktops)) => s.vdi = Some(Vdi { pools, desktops }),
            // The broker is off, or nobody is there to hold a desktop.
            Err(e) if matches!(e.status, 401 | 404) => {
                s.vdi = None;
                if self.desktops_of.as_deref() == Some(id) {
                    self.select(None);
                }
                if self.waiting.as_ref().is_some_and(|w| w.server == id) {
                    self.waiting = None;
                }
            }
            // One lost answer keeps what was there.
            Err(_) => {}
        }
        self.open_ready();
    }

    pub fn show_desktops(&mut self, server: &str) {
        if self.desktops_of.as_deref() == Some(server) && self.container.is_none() {
            return;
        }
        self.select(None);
        self.waiting = None;
        self.desktops_of = Some(server.into());
        self.refresh_vdi(server);
    }

    fn desktop(&self, server: &str, id: &str) -> Option<&VdiDesktop> {
        let vdi = self.server(server)?.vdi.as_ref()?;
        vdi.desktops.iter().find(|d| d.id == id)
    }

    /// Waits for a desktop, instead of any other.
    fn wait_for(&mut self, server: &str, desktop: Option<String>) -> u64 {
        self.ids += 1;
        self.waiting = Some(Waiting {
            server: server.into(),
            ticket: self.ids,
            desktop,
            asked: false,
        });
        self.ids
    }

    /// Sends a request to the broker.
    fn ask_broker(
        &mut self,
        server: &str,
        method: &'static str,
        path: String,
        done: impl FnOnce(&mut Corral, Answer<Value>) + Send + 'static,
    ) {
        #[cfg(test)]
        self.sent.push(format!("{method} {path}"));
        self.job(server, move |c| c.call_slow(method, &path, None), done);
    }

    /// Takes a desktop from a pool, and opens it when it runs.
    pub fn claim_desktop(&mut self, server: &str, pool: &str) {
        let ticket = self.wait_for(server, None);
        let at = server.to_string();
        self.ask_broker(
            server,
            "POST",
            path("pools", pool, "claim"),
            move |app, answer| {
                app.claimed(ticket, answer.map(desktop_in));
                app.refresh_vdi(&at);
                app.refresh(&at);
            },
        );
    }

    /// Starts a desktop, and opens it when it runs.
    pub fn start_desktop(&mut self, server: &str, id: &str) {
        let ticket = self.wait_for(server, Some(id.into()));
        let at = server.to_string();
        self.ask_broker(
            server,
            "POST",
            path("desktops", id, "start"),
            move |app, answer| {
                app.claimed(ticket, answer.map(desktop_in));
                app.refresh_vdi(&at);
                app.refresh(&at);
            },
        );
    }

    /// The broker's answer to a claim or a start: the desktop.
    pub fn claimed(&mut self, ticket: u64, answer: Answer<VdiDesktop>) {
        let ours = self.waiting.as_ref().is_some_and(|w| w.ticket == ticket);
        let failed = match answer {
            Err(e) => e.message,
            Ok(d) if !d.start_error.is_empty() => d.start_error,
            Ok(d) => {
                if let Some(w) = self.waiting.as_mut().filter(|_| ours) {
                    w.desktop = Some(d.id);
                }
                return self.open_ready();
            }
        };
        self.say(failed);
        if ours {
            self.waiting = None;
        }
    }

    /// Opens the console of a desktop, now or as soon as it can.
    pub fn connect_desktop(&mut self, server: &str, id: &str) {
        self.wait_for(server, Some(id.into()));
        self.open_ready();
    }

    /// What the console of a desktop is for, once the desktop runs. A VM is in
    /// the server's list of machines. A container is not, and has a terminal.
    fn console_of(&self, server: &str, id: &str) -> Option<Vm> {
        let d = self.desktop(server, id).filter(|d| d.running)?;
        if d.kind == "ct" {
            return Some(Vm {
                name: d.member.clone(),
                namespace: d.namespace.clone(),
                backend: "ct".into(),
                running: true,
                capabilities: Capabilities {
                    tty: true,
                    ..Capabilities::default()
                },
                ..Vm::default()
            });
        }
        let all = &self.server(server)?.vms;
        let same =
            |v: &&Vm| v.running && v.peer.is_empty() && v.namespace == d.namespace && v.name == d.member;
        // The broker's pools are on the server's own cluster.
        all.iter()
            .filter(same)
            .find(|v| v.context.is_empty())
            .or_else(|| all.iter().find(same))
            .cloned()
    }

    /// Asks the broker for the console of the awaited desktop, if it is ready.
    pub fn open_ready(&mut self) {
        let Some(w) = self.waiting.as_ref().filter(|w| !w.asked) else {
            return;
        };
        // A person with a dialog open is doing something else.
        if self.ask.is_some() {
            self.waiting = None;
            return;
        }
        let (server, ticket) = (w.server.clone(), w.ticket);
        let Some(id) = w.desktop.clone() else { return };
        if self.console_of(&server, &id).is_none() {
            return;
        }
        if let Some(w) = &mut self.waiting {
            w.asked = true;
        }
        self.ask_broker(
            &server,
            "GET",
            path("desktops", &id, "connect"),
            move |app, answer| app.desktop_console(ticket, answer),
        );
    }

    /// Opens the console that the broker chose.
    pub fn desktop_console(&mut self, ticket: u64, answer: Answer<Value>) {
        let Some(w) = self.waiting.take_if(|w| w.ticket == ticket) else {
            return;
        };
        let target = match answer {
            Ok(t) => t,
            Err(e) => return self.say(e.message),
        };
        let id = w.desktop.unwrap_or_default();
        let Some(vm) = self.console_of(&w.server, &id).filter(|_| self.ask.is_none()) else {
            return;
        };
        self.tab = Tab::Console;
        if vm.backend == "ct" {
            self.container = Some(vm);
            return self.keep_console();
        }
        let kind = match target["protocol"].as_str() {
            Some("terminal") => Kind::Terminal,
            Some("rdp") if !vm.integrated_display => Kind::Remote,
            _ => Kind::Display,
        };
        self.select_console(Some((w.server, vm.key())), Some(kind));
    }

    pub fn update_desktop(&mut self, server: &str, id: &str, member: &str) {
        let (at, good) = (
            server.to_string(),
            format!("{member} updates and restarts in a few minutes"),
        );
        self.ask_broker(
            server,
            "POST",
            path("desktops", id, "update"),
            move |app, answer| {
                app.say(answer.map_or_else(|e| e.message, |_| good));
                app.refresh_vdi(&at);
            },
        );
    }

    pub fn release_desktop(&mut self, server: &str, id: &str, member: &str) {
        if self
            .waiting
            .as_ref()
            .is_some_and(|w| w.desktop.as_deref() == Some(id))
        {
            self.waiting = None;
        }
        let (at, good) = (server.to_string(), format!("Giving back {member}…"));
        self.ask_broker(
            server,
            "POST",
            path("desktops", id, "release"),
            move |app, answer| {
                app.say(answer.map_or_else(|e| e.message, |_| good));
                app.refresh_vdi(&at);
            },
        );
    }

    /// The person's desktops on a server, and the pools to get one from.
    pub fn desktops_page(&self, server: &str) -> Page<Self> {
        let name = self.server(server).map_or("", |s| &s.name);
        let Some(vdi) = self.server(server).and_then(|s| s.vdi.as_ref()) else {
            return Page::status("Desktops", StatusPage::new("computer-symbolic", "Loading…"));
        };
        let mine = vdi.desktops.iter().map(|d| self.desktop_row(server, d));
        let mine = PreferencesGroup::new()
            .title("Your Desktops")
            .placeholder("You have no desktops. Get one from a pool")
            .rows(mine);
        let pools = vdi.pools.iter().map(|p| {
            let (at, pool) = (server.to_string(), p.id.clone());
            ActionRow::new(format!("pool-{}", p.id), &p.name)
                .subtitle(p.free_text())
                .button(
                    Button::new(format!("vdi-claim-{}", p.id), "Get")
                        .enabled(p.free > 0)
                        .on_press(move |a: &mut Self, _| a.claim_desktop(&at, &pool)),
                )
        });
        let pools = PreferencesGroup::new()
            .title("Pools")
            .placeholder("There are no desktop pools")
            .rows(pools);
        Page::new("Desktops").subtitle(name).group(mine).group(pools)
    }

    fn desktop_row(&self, server: &str, d: &VdiDesktop) -> ActionRow<Self> {
        let mut words = format!("{} from {}", d.phase, d.pool);
        if d.update_accepted {
            words.push_str(", updating");
        }
        let waits = self
            .waiting
            .as_ref()
            .is_some_and(|w| w.server == server && w.desktop.as_deref() == Some(d.id.as_str()));
        if waits {
            words.push_str(". Opens when it runs");
        }
        if !d.start_error.is_empty() {
            words = format!("{words}. {}", d.start_error);
        }
        let mut row = ActionRow::new(format!("desktop-{}", d.id), &d.member).subtitle(words);
        let (at, id) = (server.to_string(), d.id.clone());
        if !d.running {
            row = row.button(
                Button::new(format!("vdi-start-{}", d.id), "Start")
                    .on_press(move |a: &mut Self, _| a.start_desktop(&at, &id)),
            );
        } else {
            row = row.button(
                Button::new(format!("vdi-open-{}", d.id), "Connect")
                    .style(ButtonStyle::Suggested)
                    .on_press(move |a: &mut Self, _| a.connect_desktop(&at, &id)),
            );
        }
        let (at, id, member) = (server.to_string(), d.id.clone(), d.member.clone());
        if d.asks_to_update() {
            let ask = Ask::UpdateDesktop(at.clone(), id.clone(), member.clone());
            row = row.button(
                Button::new(format!("vdi-update-{}", d.id), "Update…")
                    .on_press(move |a: &mut Self, _| a.ask = Some(ask.clone())),
            );
        }
        let ask = Ask::ReleaseDesktop(at, id, member);
        row.button(
            Button::new(format!("vdi-release-{}", d.id), "Give Back…")
                .on_press(move |a: &mut Self, _| a.ask = Some(ask.clone())),
        )
    }
}

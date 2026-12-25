//! Desktops from the pools of a server: get one, open it, give it back.

use crate::api::{ApiError, vdi_path};
use crate::console::Kind;
use crate::model::{VdiDesktop, VdiPool};
use crate::state::{Ask, Corral, HERE, Server, Tab};
use adw::prelude::*;
use serde::Deserialize;

/// What the VDI broker of a server has for this person.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Vdi {
    pub pools: Vec<VdiPool>,
    pub mine: Vec<VdiDesktop>,
}

/// The console that the broker chose for a desktop.
#[derive(Clone, Debug, Default, Deserialize, PartialEq)]
#[serde(default)]
pub struct VdiTarget {
    /// `rdp`, `vnc` or `terminal`.
    pub protocol: String,
    /// `rdp` is Corral's own display, which asks for no sign-in.
    pub integrated: bool,
    pub desktop: VdiDesktop,
}

/// A desktop and its server.
pub type At = (String, String);

impl Corral {
    /// The servers that give out desktops.
    pub fn vdi_servers(&self) -> impl Iterator<Item = (&Server, &Vdi)> {
        self.servers.iter().filter_map(|s| Some((s, s.vdi.as_ref()?)))
    }

    pub fn vdi_desktop(&self, at: &At) -> Option<&VdiDesktop> {
        let vdi = self.server(&at.0)?.vdi.as_ref()?;
        vdi.mine.iter().find(|d| d.id == at.1)
    }

    pub fn on_desktops(&self) -> bool {
        self.desktops && self.selected.is_none() && self.vdi_servers().next().is_some()
    }

    pub fn show_desktops(&mut self) {
        self.select(None);
        self.desktops = true;
        self.load_desktops();
    }

    pub fn load_desktops(&mut self) {
        let all: Vec<String> = self.servers.iter().map(|s| s.id.clone()).collect();
        for id in all.into_iter().filter(|id| id != HERE) {
            let server = id.clone();
            if self.server(&id).is_none_or(|s| s.vdi_busy) {
                continue;
            }
            let started = self.job(
                &id,
                |c| {
                    Ok(Vdi {
                        pools: c.get::<Option<_>>("/api/vdi/pools")?.unwrap_or_default(),
                        mine: c.get::<Option<_>>("/api/vdi/desktops")?.unwrap_or_default(),
                    })
                },
                move |app, answer| app.desktops_listed(&server, answer),
            );
            if let Some(s) = self.server_mut(&id) {
                s.vdi_busy = started;
            }
        }
    }

    pub fn desktops_listed(&mut self, id: &str, answer: Result<Vdi, ApiError>) {
        let Some(s) = self.server_mut(id) else { return };
        s.vdi_busy = false;
        match answer {
            Ok(vdi) => s.vdi = Some(vdi),
            // No broker, or nobody whom a desktop could belong to.
            Err(e) if matches!(e.status, 401 | 404) => s.vdi = None,
            Err(_) => {}
        }
        if self.opening.as_ref().is_some_and(|at| at.0 == id) {
            self.open_when_it_runs();
        }
    }

    fn open_when_it_runs(&mut self) {
        let Some(at) = self.opening.clone() else { return };
        match self.vdi_desktop(&at) {
            Some(d) if d.running => self.open_desktop(at),
            Some(d) if d.start_error.is_empty() => {}
            Some(d) => {
                let why = d.start_error.clone();
                self.opening = None;
                self.say(why);
            }
            None => self.opening = None,
        }
    }

    /// Asks the broker which console to open. It checks whose desktop it is.
    pub fn open_desktop(&mut self, at: At) {
        self.opening = None;
        let path = vdi_path("desktops", &at.1, "connect");
        self.job(
            &at.0.clone(),
            move |c| c.get::<VdiTarget>(&path),
            move |app, answer| match answer {
                // Somewhere else by now.
                _ if !app.on_desktops() => {}
                Ok(target) => app.show_desktop(at, &target),
                Err(e) => app.say(e.message),
            },
        );
    }

    pub fn show_desktop(&mut self, at: At, target: &VdiTarget) {
        let d = &target.desktop;
        let vms = self.server(&at.0).map_or(&[][..], |s| &s.vms);
        // The pools are on the server's own cluster.
        let found = vms
            .iter()
            .filter(|v| v.peer.is_empty() && v.namespace == d.namespace && v.name == d.member)
            .min_by_key(|v| !v.context.is_empty());
        let Some(vm) = found else {
            // The list of machines comes a little later.
            self.opening = Some(at);
            return;
        };
        let kind = match target.protocol.as_str() {
            "terminal" => Kind::Terminal,
            "rdp" if !target.integrated => Kind::Remote,
            _ => Kind::Display,
        };
        let key = vm.key();
        self.select(Some((at.0, key)));
        self.kind = Some(kind);
        self.show(Tab::Console);
    }

    /// Asks the broker for something. A claim and a start open the desktop as
    /// soon as it runs.
    fn ask_broker(
        &mut self,
        server: &str,
        path: String,
        good: impl Fn(&VdiDesktop) -> String + Send + 'static,
    ) {
        let place = server.to_string();
        let opens = path.ends_with("/claim") || path.ends_with("/start");
        self.job(
            server,
            move |c| c.call_slow("POST", &path, None),
            move |app, answer| {
                match answer {
                    Ok(v) => {
                        let d: VdiDesktop = serde_json::from_value(v).unwrap_or_default();
                        if d.start_error.is_empty() {
                            app.say(good(&d));
                        } else {
                            app.say(d.start_error.clone());
                        }
                        if opens && d.start_error.is_empty() && d.kind != "ct" && app.on_desktops() {
                            app.opening = Some((place.clone(), d.id));
                        }
                    }
                    Err(e) => app.say(e.message),
                }
                app.refresh(&place);
                app.load_desktops();
            },
        );
    }

    pub fn claim_desktop(&mut self, server: &str, pool: &str) {
        self.ask_broker(server, vdi_path("pools", pool, "claim"), |d| {
            format!("{} is yours. It opens when it runs", d.member)
        });
    }

    pub fn start_desktop(&mut self, at: &At) {
        self.ask_broker(&at.0, vdi_path("desktops", &at.1, "start"), |d| {
            format!("{} starts, and then it opens", d.member)
        });
    }

    pub fn update_desktop(&mut self, at: &At) {
        self.ask_broker(&at.0, vdi_path("desktops", &at.1, "update"), |d| {
            format!("{} updates and restarts in a few minutes", d.member)
        });
    }

    pub fn release_desktop(&mut self, at: &At) {
        self.ask_broker(&at.0, vdi_path("desktops", &at.1, "release"), |_| {
            "The desktop goes back".into()
        });
    }

    // ── The page ────────────────────────────────────────────────

    pub fn desktops_page(&self) -> Page<Self> {
        let mut page = Page::new("Desktops");
        let several = self.vdi_servers().count() > 1;
        for (s, vdi) in self.vdi_servers() {
            let of = |title: &str| match several {
                true => format!("{title} on {}", s.name),
                false => title.to_string(),
            };
            let mine = PreferencesGroup::new()
                .title(of("Your Desktops"))
                .placeholder("You have no desktop. Get one below")
                .rows(vdi.mine.iter().map(|d| self.desktop_row(s, d)));
            let pools = PreferencesGroup::new()
                .title(of("Get a Desktop"))
                .placeholder("There are no desktops to get")
                .rows(vdi.pools.iter().map(|p| pool_row(s, p)));
            page = page.group(mine).group(pools);
        }
        page
    }

    fn desktop_row(&self, s: &Server, d: &VdiDesktop) -> ActionRow<Self> {
        let at = (s.id.clone(), d.id.clone());
        let mut words = vec![d.pool.clone()];
        if !d.start_error.is_empty() {
            words.push(d.start_error.clone());
        } else if d.update_accepted {
            words.push("updating, it restarts by itself".into());
        } else if self.opening.as_ref() == Some(&at) {
            words.push("opens when it runs".into());
        } else {
            words.push(d.phase.clone());
        }
        let mut row = ActionRow::new(format!("desktop-{}-{}", s.id, d.id), &d.member);
        let button = |name: &str, label: &str| Button::new(format!("{name}-{}-{}", s.id, d.id), label);
        if d.kind == "ct" {
            // This app has no containers.
            words.push("open it in the dashboard".into());
        } else if d.running {
            let at = at.clone();
            row = row.button(
                button("connect", "Connect")
                    .style(ButtonStyle::Suggested)
                    .on_press(move |a: &mut Self, _| a.open_desktop(at.clone())),
            );
        } else {
            let at = at.clone();
            row = row.button(button("start", "Start").on_press(move |a: &mut Self, _| a.start_desktop(&at)));
        }
        // Two buttons are the most that a narrow window has room for.
        let mut menu = Menu::new();
        if d.asks_to_update() {
            words.push("an update is ready".into());
            let at = at.clone();
            menu = menu.item("Update…", move |a: &mut Self, _| {
                a.ask = Some(Ask::UpdateDesktop(at.clone()));
            });
        }
        menu = menu.item("Give Back…", move |a: &mut Self, _| {
            a.ask = Some(Ask::ReleaseDesktop(at.clone()));
        });
        row.subtitle(words.join(" · ")).suffix(MenuButton::icon(
            format!("more-{}-{}", s.id, d.id),
            "view-more-symbolic",
            "Desktop Menu",
            menu,
        ))
    }
}

fn pool_row(s: &Server, p: &VdiPool) -> ActionRow<Corral> {
    let mut words = vec![p.free_text()];
    words.extend(p.gives());
    let (server, pool) = (s.id.clone(), p.id.clone());
    ActionRow::new(format!("pool-{}-{}", s.id, p.id), &p.name)
        .subtitle(words.join(" · "))
        .button(
            Button::new(format!("claim-{}-{}", s.id, p.id), "Get")
                .enabled(p.free > 0)
                .on_press(move |a: &mut Corral, _| a.claim_desktop(&server, &pool)),
        )
}

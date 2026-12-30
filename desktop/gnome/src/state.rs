//! What the app knows, and what it asks the servers.

use crate::api::{self, Client, console_path, vm_path};
use crate::config::{self, Address, Config, Remote};
use crate::console::{Console, Kind, Status};
use crate::direct::{Direct, Pointer, SECOND_WINDOW, Second};
use crate::engine::Engine;
use crate::hardware::{FolderShare, Hardware, Logs, Stats, Usb, UsbPorts, UsbShare, tag};
use crate::model::{Contexts, Image, Power, Sample, Snapshot, Vm};
use crate::vdi::{Vdi, Waiting};
use crate::{idle, moved, rdp, wire};
use adw::{Event, Shell};
use base64::prelude::{BASE64_STANDARD, Engine as _};
use rune::{AppHandle, Pixels};
use serde_json::{Value, json};
use std::collections::{HashMap, HashSet};
use std::sync::atomic::Ordering;
use std::time::{Duration, Instant};

/// The card service of this computer, for one session.
#[cfg(target_os = "linux")]
const CARD: Option<rdp::Card> =
    Some(|| Box::new(crate::scard::Cards::new(crate::scard_pcsc::PcscLite::new())));
#[cfg(not(target_os = "linux"))]
const CARD: Option<rdp::Card> = None;

/// The window that a console is in. There is one, but the shared console code asks.
pub const MAIN: &str = "main";

/// The server for the machines on this computer.
pub const HERE: &str = "here";

const TICK: Duration = Duration::from_secs(2);
const TOAST: Duration = Duration::from_secs(5);

/// How many measurements a graph shows: two minutes.
pub const HISTORY: usize = 60;

pub struct Server {
    /// [`HERE`], or the address.
    pub id: String,
    pub name: String,
    pub client: Option<Client>,
    pub vms: Vec<Vm>,
    /// It has answered at least once.
    pub loaded: bool,
    pub error: Option<String>,
    busy: bool,
    /// What its VDI broker says, if it has one.
    pub vdi: Option<Vdi>,
    pub vdi_busy: bool,
}

impl Server {
    pub fn new(id: &str, name: &str, client: Option<Client>) -> Self {
        Self {
            id: id.into(),
            name: name.into(),
            client,
            vms: Vec::new(),
            loaded: false,
            error: None,
            busy: false,
            vdi: None,
            vdi_busy: false,
        }
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Tab {
    #[default]
    Console,
    Usage,
    Hardware,
    Snapshots,
    Logs,
}

/// One point of the graphs.
#[derive(Clone, Copy, Debug, Default, PartialEq)]
pub struct Use {
    /// Processor cores in use.
    pub cpu: f64,
    /// Bytes.
    pub memory: f64,
    /// Bytes each second.
    pub read: f64,
    pub write: f64,
}

/// Everything about the machine on screen that the list does not say.
#[derive(Default)]
pub struct Details {
    pub hardware: Option<Hardware>,
    /// The USB devices of this computer.
    pub usb: Vec<Usb>,
    /// What the server of a remote machine says about USB, or why it does not.
    pub usb_ports: Option<Result<UsbPorts, String>>,
    /// The devices of this computer that machines on servers have.
    pub usb_shares: Vec<UsbShare>,
    /// The device that is on its way to a remote machine. A person may have
    /// to answer a question of the desktop first.
    pub usb_waits: Option<Usb>,
    /// The folders of this computer that machines on servers can open.
    pub folder_shares: Vec<FolderShare>,
    /// A folder is on its way.
    pub folder_waits: bool,
    pub snapshots: Option<Vec<Snapshot>>,
    pub logs: Option<Logs>,
    pub history: Vec<Use>,
    last: Option<(Instant, Stats)>,
    /// The settings are on their way. A change in between goes after them.
    saving: bool,
    changed: bool,
    measuring: bool,
}

/// A question or a form on top of the window.
#[derive(Clone, Debug, PartialEq)]
pub enum Ask {
    Create(NewMachine),
    Server(NewServer),
    Delete(String),
    /// Power off without asking the guest.
    ForceOff(String),
    Clone(String, String),
    Rename(String, String),
    Snapshot(String),
    Restore(String),
    DeleteSnapshot(String),
    Grow(f64),
    Forward(crate::hardware::Forward),
    /// The account inside the guest, for Remote Desktop: user, password, sound
    /// and whether to connect the smart card.
    SignIn(String, String, bool, bool),
    ForgetServer(String),
    /// A desktop: its server, its id and its name.
    UpdateDesktop(String, String, String),
    ReleaseDesktop(String, String, String),
    /// Machines here still run, and end with the app.
    Quit,
    Shortcuts,
    About,
}

#[derive(Clone, Debug, PartialEq)]
pub struct NewMachine {
    pub server: String,
    /// The hypervisor behind a remote server.
    pub target: String,
    pub source: Source,
    pub name: String,
    pub cpu: u32,
    pub memory: f64,
    pub disk: f64,
    pub uefi: bool,
    /// Only for a local machine with UEFI.
    pub secure_boot: bool,
    pub tpm: bool,
    pub contexts: Vec<(String, String)>,
    pub images: Vec<Image>,
}

#[derive(Clone, Debug, PartialEq)]
pub enum Source {
    /// A file of this computer.
    File(String),
    /// Something to download.
    Url(String),
    /// A ready image from [`READY`], by its place there.
    Ready(usize),
    /// An image that the server's catalog names.
    Catalog(String),
}

/// Systems with an address that always has the newest version.
pub const READY: [(&str, &str); 4] = [
    (
        "Arch Linux",
        "https://geo.mirror.pkgbuild.com/iso/latest/archlinux-x86_64.iso",
    ),
    (
        "openSUSE Tumbleweed (network installer)",
        "https://download.opensuse.org/tumbleweed/iso/openSUSE-Tumbleweed-NET-x86_64-Current.iso",
    ),
    (
        "NixOS with GNOME",
        "https://channels.nixos.org/nixos-unstable/latest-nixos-graphical-x86_64-linux.iso",
    ),
    (
        "Debian 13 (no installer, root without a password)",
        "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-nocloud-amd64.qcow2",
    ),
];

#[derive(Clone, Debug, Default, PartialEq)]
pub struct NewServer {
    /// The address of the server that this replaces.
    pub old: Option<String>,
    pub name: String,
    pub url: String,
    pub token: String,
}

pub struct Corral {
    /// The console whose server lets a person connect a smart card.
    pub card_offered: Option<u64>,
    /// The console that a person connected the smart card to. It is never saved,
    /// and a new console starts without.
    pub card: Option<u64>,
    pub handle: Option<AppHandle<Shell<Corral>>>,
    engine: Option<Engine>,
    pub config: Config,
    pub servers: Vec<Server>,
    /// The machine on screen: its server and its key there.
    pub selected: Option<(String, String)>,
    /// The server whose Desktops page is on screen.
    pub desktops_of: Option<String>,
    /// The container desktop of that server whose terminal is on screen. It
    /// is not in the server's list of machines.
    pub container: Option<Vm>,
    /// The desktop that opens when it is ready.
    pub waiting: Option<Waiting>,
    /// What was asked of a broker.
    #[cfg(test)]
    pub sent: Vec<String>,
    pub tab: Tab,
    pub details: Details,
    /// Counts the visits to machines, to tell a late answer from a current one.
    pub visit: u64,
    /// The folders that this visit shared. They end with it.
    visit_folders: Vec<u32>,
    pub console: Option<Console>,
    /// Which console the person chose for the machine on screen.
    pub kind: Option<Kind>,
    pub full_screen: bool,
    /// When the pointer last touched the top edge in full screen.
    pub edge: Option<Instant>,
    pub ask: Option<Ask>,
    pub toast: Option<(String, Instant)>,
    /// The last picture of each machine here, for the overview.
    pub pictures: HashMap<String, Pixels>,
    drawing: HashSet<String>,
    turns: u64,
    pub ids: u64,
    pub leaving: bool,
    /// The displays of the machines here, by name.
    pub links: HashMap<String, Direct>,
    pub pointer: Pointer,
    /// The window of the second monitor of the console on screen.
    pub second: Option<Second>,
}

pub type Answer<T> = api::Result<T>;

impl Corral {
    pub fn new(handle: Option<AppHandle<Shell<Corral>>>, config: Config) -> Self {
        let mut servers = vec![Server::new(HERE, "This Computer", None)];
        servers.extend(config.servers.iter().map(|a| Server::new(&a.url, &a.name, None)));
        Self {
            handle,
            engine: None,
            config,
            servers,
            selected: None,
            desktops_of: None,
            container: None,
            waiting: None,
            #[cfg(test)]
            sent: Vec::new(),
            tab: Tab::default(),
            details: Details::default(),
            visit: 0,
            card_offered: None,
            card: None,
            visit_folders: Vec::new(),
            console: None,
            kind: None,
            full_screen: false,
            edge: None,
            ask: None,
            toast: None,
            pictures: HashMap::new(),
            drawing: HashSet::new(),
            turns: 0,
            ids: 0,
            leaving: false,
            links: HashMap::new(),
            pointer: Pointer::default(),
            second: None,
        }
    }

    /// Starts the engine and the clock, off the interface's thread.
    pub fn start(&mut self) {
        let Some(handle) = self.handle.clone() else { return };
        self.start_engine();
        let remote: Vec<String> = self.config.servers.iter().map(|a| a.url.clone()).collect();
        std::thread::spawn(move || {
            // The keyring can ask for a password first.
            for url in remote {
                let client = Client::new(url.clone(), config::token(&url));
                handle.update(move |s, _| s.app.connected(&url, client));
            }
            loop {
                handle.update(|s, _| s.app.tick());
                std::thread::sleep(TICK);
            }
        });
    }

    pub fn start_engine(&mut self) {
        let Some(handle) = self.handle.clone() else { return };
        if let Some(s) = self.server_mut(HERE) {
            s.error = None;
        }
        std::thread::spawn(move || {
            let started = Engine::start();
            handle.update(move |s, _| {
                let app = &mut s.app;
                match started {
                    Ok((engine, client)) => {
                        app.engine = Some(engine);
                        app.connected(HERE, client);
                    }
                    Err(e) => {
                        if let Some(s) = app.server_mut(HERE) {
                            s.error = Some(e);
                        }
                    }
                }
            });
        });
    }

    fn connected(&mut self, id: &str, client: Client) {
        if let Some(s) = self.server_mut(id) {
            s.client = Some(client);
        }
        self.refresh(id);
        self.refresh_vdi(id);
    }

    pub fn say(&mut self, message: impl Into<String>) {
        self.toast = Some((message.into(), Instant::now()));
    }

    // ── Servers and machines ────────────────────────────────────

    pub fn server(&self, id: &str) -> Option<&Server> {
        self.servers.iter().find(|s| s.id == id)
    }

    pub fn server_mut(&mut self, id: &str) -> Option<&mut Server> {
        self.servers.iter_mut().find(|s| s.id == id)
    }

    pub fn vm(&self) -> Option<&Vm> {
        let (server, key) = self.selected.as_ref()?;
        self.server(server)?.vms.iter().find(|v| v.key() == *key)
    }

    /// The machine on screen runs on this computer.
    pub fn is_here(&self) -> bool {
        self.selected.as_ref().is_some_and(|(s, _)| s == HERE)
    }

    pub fn is_paused(&self, vm: &Vm) -> bool {
        vm.is_paused() || (self.is_here() && self.details.hardware.as_ref().is_some_and(|h| h.paused))
    }

    /// The machines here that run now.
    pub fn running_here(&self) -> Vec<Vm> {
        let vms = self.server(HERE).map_or(&[][..], |s| &s.vms);
        vms.iter().filter(|v| v.running).cloned().collect()
    }

    /// Runs `work` on a thread, and `done` with its answer.
    pub fn job<T: Send + 'static>(
        &self,
        server: &str,
        work: impl FnOnce(&Client) -> Answer<T> + Send + 'static,
        done: impl FnOnce(&mut Corral, Answer<T>) + Send + 'static,
    ) -> bool {
        let client = self.server(server).and_then(|s| s.client.clone());
        let Some((client, handle)) = client.zip(self.handle.clone()) else {
            return false;
        };
        std::thread::spawn(move || {
            let answer = work(&client);
            handle.update(move |s, _| done(&mut s.app, answer));
        });
        true
    }

    /// Asks a server for something and says how it went.
    pub fn send(
        &mut self,
        server: &str,
        method: &'static str,
        path: String,
        body: Option<Value>,
        good: &str,
    ) {
        let (id, good) = (server.to_string(), good.to_string());
        self.job(
            server,
            move |c| c.call_slow(method, &path, body),
            move |app, answer| {
                match answer {
                    Ok(_) if good.is_empty() => {}
                    Ok(_) => app.say(good),
                    Err(e) => app.say(e.message),
                }
                app.refresh(&id);
                app.load_details();
            },
        );
    }

    pub fn refresh(&mut self, id: &str) {
        if self.server(id).is_none_or(|s| s.busy) {
            return;
        }
        let server = id.to_string();
        let started = self.job(
            id,
            |c| c.get::<Option<Vec<Vm>>>("/api/vms"),
            move |app, answer| {
                app.listed(&server, answer.map(Option::unwrap_or_default));
            },
        );
        if let Some(s) = self.server_mut(id) {
            s.busy = started;
        }
    }

    pub fn listed(&mut self, id: &str, answer: Answer<Vec<Vm>>) {
        if let Some(s) = self.server_mut(id) {
            s.busy = false;
            s.loaded = true;
            match answer {
                Ok(vms) => {
                    s.vms = vms;
                    s.error = None;
                }
                Err(e) => s.error = Some(e.message),
            }
        }
        self.sort();
        let gone = self.selected.as_ref().is_some_and(|(s, _)| s == id)
            && self.vm().is_none()
            && self.server(id).is_some_and(|s| s.error.is_none());
        if gone {
            self.select(None);
        }
        if id == HERE {
            self.keep_links();
        }
        self.keep_console();
        self.open_ready();
    }

    /// Puts the machines of each server in the order that the person chose.
    pub fn sort(&mut self) {
        let Config {
            recent_first, used, ..
        } = &self.config;
        for s in &mut self.servers {
            let place = |v: &Vm| {
                let last = used.get(&used_key(&s.id, &v.key())).copied().unwrap_or(0);
                let last = if *recent_first { last } else { 0 };
                (std::cmp::Reverse(last), v.name.to_lowercase(), v.key())
            };
            s.vms.sort_by_cached_key(place);
        }
    }

    pub fn recent_first(&mut self, on: bool) {
        self.config.recent_first = on;
        self.save_config();
        self.sort();
    }

    /// Runs every two seconds.
    pub fn tick(&mut self) {
        if self.toast.as_ref().is_some_and(|(_, at)| at.elapsed() >= TOAST) {
            self.toast = None;
        }
        if self.edge.is_some_and(|at| at.elapsed() >= Duration::from_secs(3)) {
            self.edge = None;
        }
        for id in self.servers.iter().map(|s| s.id.clone()).collect::<Vec<_>>() {
            self.refresh(&id);
            // Pools and desktops change less often, unless somebody looks.
            if self.desktops_of.is_some() || self.waiting.is_some() || self.turns.is_multiple_of(3) {
                self.refresh_vdi(&id);
            }
        }
        self.measure();
        if self.selected.is_none() && self.turns.is_multiple_of(3) {
            for vm in self.running_here() {
                self.draw(&vm.name);
            }
        }
        if self.tab == Tab::Hardware && self.is_here() {
            self.load_usb();
        } else if self.tab == Tab::Hardware {
            self.load_remote_usb(self.turns.is_multiple_of(3));
            self.load_folder_shares();
        }
        if self.tab == Tab::Logs {
            self.load_logs();
        }
        self.turns += 1;
    }

    pub fn select(&mut self, machine: Option<(String, String)>) {
        self.select_console(machine, None);
    }

    /// Goes to a machine and opens this console of it, not first another one.
    pub fn select_console(&mut self, machine: Option<(String, String)>, kind: Option<Kind>) {
        // The person goes somewhere: no desktop opens over that.
        self.desktops_of = None;
        self.waiting = None;
        if self.container.take().is_some() {
            self.close_console();
            self.full_screen = false;
        }
        if machine == self.selected {
            return;
        }
        self.close_console();
        self.end_visit();
        // Noted when a person leaves, so the list does not move under the pointer.
        if let Some((s, key)) = &self.selected {
            let now = std::time::UNIX_EPOCH.elapsed().map_or(0, |d| d.as_secs());
            self.config.used.insert(used_key(s, key), now);
            self.save_config();
            if self.config.recent_first {
                self.sort();
            }
        }
        self.selected = machine;
        self.kind = kind;
        self.full_screen = false;
        self.details = Details::default();
        self.load_details();
        self.keep_console();
    }

    /// Ends what was for this visit only. The machine and its server can be
    /// gone already.
    fn end_visit(&mut self) {
        self.visit += 1;
        for id in std::mem::take(&mut self.visit_folders) {
            self.end_folder(id);
        }
    }

    pub fn show(&mut self, tab: Tab) {
        self.tab = tab;
        self.load_details();
        if tab == Tab::Logs {
            self.load_logs();
        }
        self.keep_console();
    }

    // ── What the machine on screen has ──────────────────────────

    /// True if the answer to a question about `at` still has a place to go.
    fn still(&self, at: &(String, String)) -> bool {
        self.selected.as_ref() == Some(at)
    }

    pub fn load_details(&mut self) {
        let Some((at, vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        if at.0 == HERE {
            let (path, place) = (local(&vm.name, "/hardware"), at.clone());
            self.job(
                HERE,
                move |c| c.get::<Hardware>(&path),
                move |app, answer| {
                    // A change that is on its way is newer than this answer.
                    if app.still(&place)
                        && !app.details.saving
                        && let Ok(h) = answer
                    {
                        app.details.hardware = Some(h);
                    }
                },
            );
            self.load_usb();
        } else if vm.is_kubevirt() && self.tab == Tab::Hardware {
            self.load_remote_usb(true);
            self.load_folder_shares();
        }
        if vm.capabilities.snapshots && self.tab == Tab::Snapshots {
            let path = vm_path(&vm, "/snapshots");
            self.job(
                &at.0.clone(),
                move |c| c.get::<Option<Vec<Snapshot>>>(&path),
                move |app, answer| {
                    if app.still(&at) {
                        match answer {
                            Ok(all) => app.details.snapshots = Some(all.unwrap_or_default()),
                            Err(e) => app.say(e.message),
                        }
                    }
                },
            );
        }
    }

    fn load_usb(&mut self) {
        self.job(
            HERE,
            |c| c.get::<Option<Vec<Usb>>>("/api/local/usb"),
            |app, answer| {
                if let Ok(all) = answer {
                    app.details.usb = all.unwrap_or_default();
                }
            },
        );
    }

    /// The devices here and where they are, and with `ports` also what the
    /// server says, which takes it longer.
    fn load_remote_usb(&mut self, ports: bool) {
        let Some((at, vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        if !vm.is_kubevirt() {
            return;
        }
        self.load_usb();
        self.job(
            HERE,
            |c| c.get::<Vec<UsbShare>>("/api/local/usb/remote"),
            |app, answer| {
                if let Ok(all) = answer {
                    app.details.usb_shares = all;
                }
            },
        );
        if !ports {
            return;
        }
        let path = vm_path(&vm, "/usb");
        self.job(
            &at.0.clone(),
            move |c| c.get::<UsbPorts>(&path),
            move |app, answer| {
                if app.still(&at) {
                    app.details.usb_ports = Some(answer.map_err(|e| match e.status {
                        404 | 405 => "This server does not know USB devices. It needs a newer Corral.".into(),
                        _ => e.message,
                    }));
                }
            },
        );
    }

    fn measure(&mut self) {
        let Some((at, vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        if !vm.running || self.details.measuring {
            return;
        }
        let server = at.0.clone();
        self.details.measuring = if at.0 == HERE {
            let path = local(&vm.name, "/stats");
            self.job(
                &server,
                move |c| c.get::<Stats>(&path),
                move |app, answer| {
                    if app.still(&at) {
                        app.details.measuring = false;
                        if let Ok(now) = answer {
                            app.details.measured(now, Instant::now());
                        }
                    }
                },
            )
        } else {
            let path = vm_path(&vm, "/metrics/history");
            self.job(
                &server,
                move |c| c.get::<Option<Vec<Sample>>>(&path),
                move |app, answer| {
                    if app.still(&at) {
                        app.details.measuring = false;
                        let all = answer.ok().flatten().unwrap_or_default();
                        let from = all.len().saturating_sub(HISTORY);
                        app.details.history = all[from..]
                            .iter()
                            .map(|s| Use {
                                cpu: s.cpu / 1000.0,
                                memory: s.mem,
                                ..Use::default()
                            })
                            .collect();
                    }
                },
            )
        };
    }

    fn load_logs(&mut self) {
        let Some((at, vm)) = self.selected.clone().zip(self.vm()) else {
            return;
        };
        if at.0 != HERE {
            return;
        }
        let path = local(&vm.name, "/logs");
        self.job(
            HERE,
            move |c| c.get::<Logs>(&path),
            move |app, answer| {
                if app.still(&at) {
                    match answer {
                        Ok(logs) => app.details.logs = Some(logs),
                        Err(e) => app.say(e.message),
                    }
                }
            },
        );
    }

    /// The machine on screen has an agent that takes files and pictures.
    pub fn has_agent(&self) -> bool {
        self.is_here() && self.details.last.is_some_and(|(_, s)| s.agent)
    }

    /// Files can go into the machine on screen: a local one with an agent, or
    /// one on a server with Corral's display where somebody allowed it.
    pub fn takes_files(&self) -> bool {
        let remote = |vm: &Vm| api::guest_file_path(vm, "").is_some();
        self.has_agent() || (!self.is_here() && self.vm().is_some_and(remote))
    }

    /// Puts files into the guest, one after the other.
    pub fn send_files(&mut self, files: Vec<std::path::PathBuf>) {
        let Some((at, vm)) = self
            .selected
            .clone()
            .zip(self.vm().filter(|_| self.takes_files()))
        else {
            return self.say(match self.is_here() {
                true => "To send files, turn on the clipboard and files in Hardware, and install spice-vdagent in the guest",
                false => "This machine takes no files here",
            });
        };
        let (count, here, place) = (files.len(), at.0 == HERE, vm.name.clone());
        let vm = vm.clone();
        self.say(match &files[..] {
            [] => return,
            [one] => format!("Sending {}…", file_name(one)),
            _ => format!("Sending {count} files…"),
        });
        self.job(
            &at.0,
            move |c| {
                for f in &files {
                    let name = file_name(f);
                    if !f.is_file() {
                        let instead = match here {
                            true => "Share a folder in Hardware instead",
                            false => "Send an archive of it",
                        };
                        return Err(api::ApiError {
                            message: format!("{name} is not a file. {instead}"),
                            status: 0,
                        });
                    }
                    let to = match here {
                        true => format!("{}?name={}", local(&vm.name, "/files"), api::escape(&name)),
                        false => api::guest_file_path(&vm, &name).unwrap_or_default(),
                    };
                    c.upload(&to, f)?;
                }
                Ok(())
            },
            move |app, answer| match answer {
                Ok(()) if count == 1 => app.say(format!("{place} has the file, normally in Downloads")),
                Ok(()) => app.say(format!("{place} has the {count} files, normally in Downloads")),
                Err(e) => app.say(e.message),
            },
        );
    }

    /// Copies what was copied in the guest.
    pub fn copy_from_guest(&mut self) {
        let Some(name) = self.vm().map(|v| v.name.clone()) else {
            return;
        };
        let client = self.server(HERE).and_then(|s| s.client.clone());
        let Some((client, handle)) = client.zip(self.handle.clone()) else {
            return;
        };
        std::thread::spawn(move || {
            let answer = client
                .get::<Clip>(&local(&name, "/clipboard"))
                .and_then(|c| c.content());
            handle.update(move |s, tx| match answer {
                Ok(content) => {
                    tx.copy_rich(content);
                    s.app.say("Copied");
                }
                Err(e) => s.app.say(e.message),
            });
        });
    }

    fn give_to_guest(&mut self, clip: Clip) {
        let Some(path) = self.vm().map(|v| local(&v.name, "/clipboard")) else {
            return;
        };
        self.job(
            HERE,
            move |c| c.call("PUT", &path, serde_json::to_value(&clip).ok()),
            |app, answer| match answer {
                Ok(_) => app.say("The guest has it. Paste it there"),
                Err(e) => app.say(e.message),
            },
        );
    }

    /// Gives the machine on screen another name, and stays on it.
    pub fn rename(&mut self, new: String) {
        let Some(vm) = self.vm() else { return };
        let (old, path) = (vm.key(), local(&vm.name, "/rename"));
        let body = json!({"newName": new});
        self.job(
            HERE,
            move |c| c.call_slow("POST", &path, Some(body)).map(|_| ()),
            move |app, answer| {
                if let Err(e) = answer {
                    return app.say(e.message);
                }
                if let Some(s) = app.server_mut(HERE)
                    && let Some(vm) = s.vms.iter_mut().find(|v| v.key() == old)
                {
                    vm.name = new;
                    let key = vm.key();
                    if app.selected == Some((HERE.into(), old)) {
                        app.selected = Some((HERE.into(), key));
                    }
                }
                app.refresh(HERE);
                app.load_details();
            },
        );
    }

    /// Saves the guest's screen as a file in `dir`.
    pub fn save_screen(&mut self, name: &str, dir: &std::path::Path) {
        let path = local(name, "/screenshot");
        let file = (1..)
            .map(|n| match n {
                1 => dir.join(format!("{name}.png")),
                n => dir.join(format!("{name} {n}.png")),
            })
            .find(|f| !f.exists())
            .unwrap_or_else(|| dir.join(name));
        self.job(
            HERE,
            {
                let file = file.clone();
                move |c| c.download(&path, &file)
            },
            move |app, answer| match answer {
                Ok(_) => app.say(format!(
                    "Saved as {}",
                    file.file_name().unwrap_or_default().to_string_lossy()
                )),
                Err(e) => app.say(e.message),
            },
        );
    }

    /// Takes a small picture of a machine's screen for the overview.
    fn draw(&mut self, name: &str) {
        if !self.drawing.insert(name.to_string()) {
            return;
        }
        let path = local(name, "/screenshot");
        let name = name.to_string();
        let started = self.job(
            HERE,
            move |c| {
                let file = scratch()?;
                let read = c.download(&path, &file).and_then(|_| decode(&file));
                let _ = std::fs::remove_file(&file);
                read
            },
            {
                let name = name.clone();
                move |app, answer| {
                    app.drawing.remove(&name);
                    if let Ok((w, h, rgba)) = answer {
                        app.pictures
                            .entry(name)
                            .or_insert_with(Pixels::new)
                            .set(w, h, rgba);
                    }
                }
            },
        );
        if !started {
            self.drawing.remove(&name);
        }
    }

    // ── Hardware ────────────────────────────────────────────────

    /// Changes the settings of the machine on screen, and sends them.
    pub fn change(&mut self, f: impl FnOnce(&mut Hardware)) {
        let Some(h) = &mut self.details.hardware else {
            return;
        };
        f(h);
        self.details.changed = true;
        self.save_hardware();
    }

    fn save_hardware(&mut self) {
        let Some((at, vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        if self.details.saving || !self.details.changed {
            return;
        }
        let Some(h) = &self.details.hardware else { return };
        let (body, path) = (serde_json::to_value(h).ok(), local(&vm.name, "/hardware"));
        self.details.changed = false;
        self.details.saving = self.job(
            HERE,
            move |c| c.call_slow("PUT", &path, body),
            move |app, answer| {
                if !app.still(&at) {
                    return;
                }
                app.details.saving = false;
                if app.details.changed {
                    return app.save_hardware();
                }
                if let Err(e) = answer {
                    app.say(e.message);
                }
                // The engine's answer is the truth, also after a refusal.
                app.load_details();
            },
        );
    }

    pub fn share(&mut self, folder: &std::path::Path) {
        let path = folder.to_string_lossy().into_owned();
        self.change(|h| {
            let tag = tag(&path, &h.shares);
            h.shares.push(crate::hardware::Share {
                path,
                tag,
                read_only: true,
            });
        });
    }

    /// Gives a USB device to the machine on screen, or takes it back.
    pub fn plug(&mut self, device: Usb, on: bool) {
        let Some(vm) = self.vm().cloned() else { return };
        if let Some(h) = &mut self.details.hardware {
            h.usb.retain(|u| !u.same(&device));
            if on {
                h.usb.push(device.clone());
            }
        }
        let path = local(&vm.name, "/usb");
        if on {
            let good = format!("{} is now in {}", device.name, vm.name);
            self.send(HERE, "POST", path, serde_json::to_value(&device).ok(), &good);
        } else {
            self.send(HERE, "DELETE", format!("{path}/{}", device.id()), None, "");
        }
    }

    /// Gives the remote machine on screen ports for USB devices.
    pub fn usb_ports(&mut self, on: bool) {
        let Some(((server, _), vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        if let Some(Ok(p)) = &mut self.details.usb_ports {
            p.enabled = on;
        }
        let body = serde_json::json!({ "enabled": on });
        self.send(&server, "PUT", vm_path(&vm, "/usb"), Some(body), "");
    }

    /// The device of this computer that the machine on screen has or had.
    pub fn usb_share(&self, device: &Usb) -> Option<&UsbShare> {
        self.details.usb_shares.iter().find(|s| s.device.same(device))
    }

    /// True if a share is with the machine on screen.
    pub fn shared_with(&self, s: &UsbShare, vm: &Vm) -> bool {
        let server = self.selected.as_ref().map_or("", |(server, _)| server);
        (s.server.as_str(), &s.namespace, &s.name, &s.context)
            == (server, &vm.namespace, &vm.name, &vm.context)
    }

    /// Gives a USB device of this computer to the remote machine on screen, or
    /// takes it back. The app's own server does it, because it has the device.
    pub fn share_usb(&mut self, device: Usb, on: bool) {
        let Some(((server, _), vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        if self.details.usb_waits.is_some() {
            return;
        }
        if !on {
            if let Some(id) = self.usb_share(&device).map(|s| s.id) {
                self.details.usb_shares.retain(|s| s.id != id);
                self.send(HERE, "DELETE", format!("/api/local/usb/remote/{id}"), None, "");
            }
            return;
        }
        let Some(client) = self.server(&server).and_then(|s| s.client.clone()) else {
            return;
        };
        let body = serde_json::json!({
            "server": server, "token": client.token().unwrap_or_default(),
            "namespace": vm.namespace, "name": vm.name, "context": vm.context, "device": device,
        });
        self.details.usb_waits = Some(device);
        let started = self.job(
            HERE,
            move |c| c.call_slow("POST", "/api/local/usb/remote", Some(body)),
            |app, answer| {
                app.details.usb_waits = None;
                if let Err(e) = answer {
                    app.say(e.message);
                }
                app.load_remote_usb(true);
            },
        );
        if !started {
            self.details.usb_waits = None;
        }
    }

    fn load_folder_shares(&mut self) {
        self.job(
            HERE,
            |c| c.get::<Vec<FolderShare>>("/api/local/folders/remote"),
            |app, answer| {
                if let Ok(all) = answer {
                    app.details.folder_shares = all;
                }
            },
        );
    }

    /// The folder that the remote machine on screen can open, or could.
    pub fn folder_share(&self) -> Option<&FolderShare> {
        let ((server, _), vm) = self.selected.as_ref().zip(self.vm())?;
        self.details.folder_shares.iter().rev().find(|s| {
            (&s.server, &s.namespace, &s.name, &s.context) == (server, &vm.namespace, &vm.name, &vm.context)
        })
    }

    /// Gives the remote machine on screen a folder of this computer, in the place of
    /// the one that it has. The app's own server does it, as with USB devices.
    pub fn share_folder(&mut self, folder: String, write: bool) {
        let Some(((server, _), vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        let Some(client) = self.server(&server).and_then(|s| s.client.clone()) else {
            return;
        };
        if self.details.folder_waits {
            return;
        }
        let old = self.folder_share().map(|s| s.id);
        let visit = self.visit;
        #[cfg(test)]
        self.sent.push("POST /api/local/folders/remote".into());
        let body = json!({
            "server": server, "token": client.token().unwrap_or_default(), "namespace": vm.namespace,
            "name": vm.name, "context": vm.context, "folder": folder, "write": write,
        });
        self.details.folder_waits = self.job(
            HERE,
            move |c| {
                if let Some(id) = old {
                    c.call_slow("DELETE", &format!("/api/local/folders/remote/{id}"), None)?;
                }
                c.call_slow("POST", "/api/local/folders/remote", Some(body))
            },
            move |app, answer| app.folder_shared(visit, answer),
        );
    }

    /// The folder that the person chose in the dialog of visit `visit`.
    pub fn folder_chosen(&mut self, visit: u64, folder: String) {
        // Not for the machine that is on screen now, if the person left since.
        if visit == self.visit {
            self.share_folder(folder, false);
        }
    }

    /// The answer to the folder that visit `visit` asked for.
    pub fn folder_shared(&mut self, visit: u64, answer: Answer<Value>) {
        let id = answer.as_ref().ok().and_then(|share| share["id"].as_u64());
        let id = id.and_then(|id| u32::try_from(id).ok());
        if visit != self.visit {
            // The person left while it connected.
            if let Some(id) = id {
                self.end_folder(id);
            }
            return;
        }
        self.visit_folders.extend(id);
        self.details.folder_waits = false;
        if let Err(e) = answer {
            self.say(e.message);
        }
        self.load_folder_shares();
    }

    /// Takes back a folder, which may have gone already.
    fn end_folder(&mut self, id: u32) {
        let path = format!("/api/local/folders/remote/{id}");
        #[cfg(test)]
        self.sent.push(format!("DELETE {path}"));
        self.job(
            HERE,
            move |c| c.call_slow("DELETE", &path, None),
            |app, answer| {
                if let Err(e) = answer
                    && e.status != 404
                {
                    app.say(e.message);
                }
            },
        );
    }

    pub fn unshare_folder(&mut self) {
        if let Some(id) = self.folder_share().map(|s| s.id) {
            self.details.folder_shares.retain(|s| s.id != id);
            self.send(
                HERE,
                "DELETE",
                format!("/api/local/folders/remote/{id}"),
                None,
                "",
            );
        }
    }

    // ── Power ───────────────────────────────────────────────────

    /// start, shutdown, stop, restart, pause, resume or reset.
    pub fn power(&mut self, action: &'static str) {
        let Some(((server, _), vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        let here = server == HERE;
        let (path, good) = match action {
            "shutdown" if here => (
                local(&vm.name, "/power/shutdown"),
                "The guest was asked to shut down",
            ),
            "pause" | "resume" | "reset" if here => (local(&vm.name, &format!("/power/{action}")), ""),
            // A server asks the guest first and has no separate word for it.
            "shutdown" => (vm_path(&vm, "/stop"), ""),
            "resume" => (vm_path(&vm, "/unpause"), ""),
            _ => (vm_path(&vm, &format!("/{action}")), ""),
        };
        self.send(&server, "POST", path, None, good);
    }

    pub fn delete(&mut self) {
        let Some(((server, _), vm)) = self.selected.clone().zip(self.vm().cloned()) else {
            return;
        };
        let mut path = vm_path(&vm, "");
        if vm.backend == "libvirt" {
            path = api::join_query(&path, &["destroyStorage=true".into()]);
        }
        self.pictures.remove(&vm.name);
        self.send(&server, "DELETE", path, None, &format!("{} was deleted", vm.name));
        self.select(None);
    }

    /// Shuts the machines here down and then closes the window.
    pub fn leave(&mut self, force: bool) {
        self.leaving = true;
        let (vms, handle) = (self.running_here(), self.handle.clone());
        let client = self.server(HERE).and_then(|s| s.client.clone());
        let Some((client, handle)) = client.zip(handle) else {
            return;
        };
        std::thread::spawn(move || {
            for vm in &vms {
                let path = if force {
                    vm_path(vm, "/stop")
                } else {
                    local(&vm.name, "/power/shutdown")
                };
                let _ = client.call_slow("POST", &path, None);
            }
            // A guest that ignores the power button keeps the app open.
            for _ in 0..90 {
                let left = client.get::<Option<Vec<Vm>>>("/api/vms");
                if left.is_ok_and(|v| !v.unwrap_or_default().iter().any(|v| v.running)) {
                    handle.update(|_, tx| tx.close_window());
                    return;
                }
                std::thread::sleep(Duration::from_secs(1));
            }
            handle.update(|s, _| {
                s.app.leaving = false;
                s.app.say("Some machines did not shut down");
            });
        });
    }

    // ── New machines and servers ────────────────────────────────

    pub fn ask_create(&mut self, server: &str) {
        let new = NewMachine {
            server: server.into(),
            target: String::new(),
            source: if server == HERE {
                Source::Ready(0)
            } else {
                Source::Catalog(String::new())
            },
            name: String::new(),
            cpu: 2,
            memory: 4.0,
            disk: 30.0,
            uefi: true,
            secure_boot: false,
            tpm: false,
            contexts: Vec::new(),
            images: Vec::new(),
        };
        self.ask = Some(Ask::Create(new));
        if server != HERE {
            let place = server.to_string();
            self.job(
                server,
                |c| {
                    Ok((
                        c.get::<Contexts>("/api/contexts")?,
                        c.get::<Vec<Image>>("/api/images")?,
                    ))
                },
                move |app, answer| match answer {
                    Ok((contexts, images)) => {
                        let Some(Ask::Create(n)) = &mut app.ask else {
                            return;
                        };
                        if n.server != place {
                            return;
                        }
                        n.target = contexts.default;
                        n.contexts = contexts
                            .contexts
                            .into_iter()
                            .map(|c| (c.name, c.backend))
                            .collect();
                        n.source =
                            Source::Catalog(images.first().map(|i| i.name.clone()).unwrap_or_default());
                        n.images = images;
                    }
                    Err(e) => app.say(e.message),
                },
            );
        }
    }

    pub fn create(&mut self, n: &NewMachine) -> Result<(), String> {
        let body = n.body()?;
        self.send(
            &n.server,
            "POST",
            "/api/vms".into(),
            Some(body),
            &format!("{} is being made", n.name),
        );
        Ok(())
    }

    pub fn add_server(&mut self, n: &NewServer) -> Result<(), String> {
        let url = api::normalize_server(&n.url)?;
        let clash = self
            .servers
            .iter()
            .any(|s| s.id == url && n.old.as_ref() != Some(&url));
        if clash {
            return Err("This server is in the list already.".into());
        }
        let name = match n.name.trim() {
            "" => url.split("://").last().unwrap_or(&url).to_string(),
            name => name.to_string(),
        };
        // An empty field keeps the token of a server that is there already.
        let token = Some(n.token.trim().to_string()).filter(|t| !t.is_empty());
        if let Some(t) = &token {
            config::set_token(&url, Some(t))?;
        }
        if let Some(old) = &n.old {
            self.forget(old, *old != url);
        }
        let address = Address {
            name: name.clone(),
            url: url.clone(),
        };
        self.config.servers.push(address);
        self.servers.push(Server::new(&url, &name, None));
        self.save_config();
        if let Some(handle) = self.handle.clone() {
            std::thread::spawn(move || {
                let client = Client::new(url.clone(), token.or_else(|| config::token(&url)));
                handle.update(move |s, _| s.app.connected(&url, client));
            });
        }
        Ok(())
    }

    pub fn forget(&mut self, url: &str, with_token: bool) {
        if self.selected.as_ref().is_some_and(|(s, _)| s == url) {
            self.select(None);
        }
        if self.desktops_of.as_deref() == Some(url) {
            self.select(None);
        }
        if self.waiting.as_ref().is_some_and(|w| w.server == url) {
            self.waiting = None;
        }
        self.servers.retain(|s| s.id != url);
        self.config.servers.retain(|a| a.url != url);
        self.save_config();
        if with_token && let Err(e) = config::set_token(url, None) {
            self.say(e);
        }
    }

    pub fn save_config(&mut self) {
        // Tests and pictures must not change a person's settings.
        if self.handle.is_some()
            && let Err(e) = config::save(&self.config)
        {
            self.say(e);
        }
    }

    // ── The console ─────────────────────────────────────────────

    /// The console to show: what the person chose, or the best that there is.
    pub fn wanted(&self) -> Option<Kind> {
        if self.container.is_some() {
            return Some(Kind::Terminal);
        }
        let vm = self.vm().filter(|v| v.running)?;
        let offered = |k: &Kind| self.offers(*k, vm);
        self.kind.filter(offered).or_else(|| {
            [Kind::Display, Kind::Terminal, Kind::Remote]
                .into_iter()
                .find(offered)
        })
    }

    /// Opens or closes the console so that it fits what is on screen.
    pub fn keep_console(&mut self) {
        let wanted = self
            .wanted()
            .filter(|_| self.tab == Tab::Console || self.full_screen);
        let has = self.console.as_ref().map(|c| c.kind);
        // One that ended stays, with its last picture and the reason.
        if has == wanted {
            return;
        }
        self.close_console();
        let Some((kind, vm)) = wanted.zip(self.container.as_ref().or(self.vm()).cloned()) else {
            return;
        };
        self.ids += 1;
        let mut c = Console::new(self.ids, vm, kind);
        if kind == Kind::Remote {
            // Nothing connects before a person gives a name and a password.
            c.status = Status::SignIn(None);
        }
        let integrated = kind.integrated(&c.vm);
        if integrated {
            c.login = Some(rdp::Login {
                sound: true,
                ..Default::default()
            });
        }
        self.console = Some(c);
        if integrated {
            self.start_remote();
        } else if kind != Kind::Remote {
            self.connect();
        }
        // The machines of this computer have no broker.
        if !self.is_here() {
            self.ask_idle(self.ids, Duration::ZERO);
        }
    }

    pub fn close_console(&mut self) {
        self.close_second_monitor();
        self.card = None;
        if let Some(mut c) = self.console.take() {
            c.release();
        }
    }

    pub fn reconnect(&mut self) {
        self.close_console();
        self.retry_link();
        self.keep_console();
    }

    pub fn on_console(&mut self, id: u64, f: impl FnOnce(&mut Console)) {
        let second = self.second.as_mut().map(|s| &mut s.console);
        let mut all = self.console.as_mut().into_iter().chain(second);
        if let Some(c) = all.find(|c| c.id == id) {
            f(c);
        }
    }

    /// The server of the machine or the container desktop on screen.
    fn console_server(&self) -> Option<String> {
        let server = self.selected.as_ref().map(|(s, _)| s);
        server.or(self.desktops_of.as_ref()).cloned()
    }

    /// Asks a guest that follows the window for its size, once that has settled.
    pub fn follow_later(&mut self, id: u64, change: u64) {
        match self.handle.clone() {
            Some(handle) => crate::console::after_settle(move || {
                handle.update(move |s, _| s.app.on_console(id, |c| c.settled(change)));
            }),
            None => self.on_console(id, |c| c.settled(change)),
        }
    }

    pub fn connect(&mut self) {
        if self.show_link() {
            return;
        }
        let client = self
            .console_server()
            .and_then(|s| self.server(&s)?.client.clone());
        let (Some(c), Some(client), Some(handle)) = (&mut self.console, client, self.handle.clone()) else {
            return;
        };
        let (id, kind, feed) = (c.id, c.kind, c.feed.clone());
        let url = client.ws_url(&console_path(kind.path(), &c.vm));
        let token = client.token().map(str::to_string);
        c.out = Some(wire::connect(url, token, move |event| {
            let mut reply = Vec::new();
            let on =
                |f: Box<dyn FnOnce(&mut Console) + Send>| handle.update(move |s, _| s.app.on_console(id, f));
            let closed = match event {
                wire::Event::Open if kind == Kind::Terminal => {
                    on(Box::new(|c| c.status = Status::Open));
                    None
                }
                wire::Event::Open => None,
                wire::Event::Data(bytes) if kind == Kind::Terminal => {
                    on(Box::new(move |c| c.term.feed(&bytes)));
                    None
                }
                wire::Event::Data(bytes) => {
                    let fed = feed.rfb().feed(&bytes);
                    match fed {
                        Ok(r) => {
                            reply = r;
                            // One update can take many pictures. The next one waits for it.
                            if !feed.queued.swap(true, Ordering::AcqRel) {
                                on(Box::new(take_frame));
                            }
                            None
                        }
                        Err(e) => Some(e),
                    }
                }
                wire::Event::Closed(reason) => Some(reason),
            };
            if let Some(reason) = closed {
                on(Box::new(move |c| {
                    // The first reason is the real one.
                    if !matches!(c.status, Status::Closed(_)) {
                        c.status = Status::Closed(reason);
                        c.out = None;
                    }
                    c.focused = false;
                }));
                handle.update(move |s, _| s.app.idle_ended(id));
            }
            reply
        }));
    }

    // ── A desktop that nobody uses ──────────────────────────────

    /// Asks the broker about the console after `wait`. An earlier question ends.
    fn ask_idle(&mut self, id: u64, wait: Duration) {
        let Some(c) = self.console.as_mut().filter(|c| c.id == id) else {
            return;
        };
        let turn = c.idle.turn();
        // Without a window a job runs at once, and would wait here.
        if self.handle.is_none() {
            return;
        }
        self.after(wait, move |s| s.send_idle(id, turn));
    }

    fn send_idle(&mut self, id: u64, turn: u64) {
        let Some(c) = self
            .console
            .as_mut()
            .filter(|c| c.id == id && c.idle.is_turn(turn))
        else {
            return;
        };
        let (method, path) = (c.idle.method(), api::idle_path(&c.vm));
        let Some(path) = path else { return };
        let asked = self.ask_about_console(
            move |c| idle::ask(c, method, &path),
            move |s, answer| {
                let mut next = None;
                s.on_console(id, |c| next = c.idle.answer(turn, method, answer, Instant::now()));
                s.count_down(id);
                if let Some(wait) = next {
                    s.ask_idle(id, wait);
                }
            },
        );
        if !asked {
            self.ask_idle(id, Duration::from_secs(5));
        }
    }

    pub fn after(&mut self, wait: Duration, then: impl FnOnce(&mut Corral) + Send + 'static) {
        if let Some(handle) = self.handle.clone() {
            std::thread::spawn(move || {
                std::thread::sleep(wait);
                handle.update(move |s, _| then(&mut s.app));
            });
        }
    }

    /// A job for the server of the console on screen. False if there is none now.
    fn ask_about_console<T: Send + 'static>(
        &mut self,
        work: impl FnOnce(&Client) -> Answer<T> + Send + 'static,
        done: impl FnOnce(&mut Corral, Answer<T>) + Send + 'static,
    ) -> bool {
        let server = self.console_server();
        server.is_some_and(|s| self.job(&s, work, done))
    }

    /// Draws the notice again each second, while there is one.
    fn count_down(&mut self, id: u64) {
        let Some(c) = self.console.as_mut().filter(|c| c.id == id) else {
            return;
        };
        if c.idle.counting || c.idle.notice(Instant::now()).is_none() || self.handle.is_none() {
            return;
        }
        c.idle.counting = true;
        self.after(Duration::from_secs(1), move |s| {
            s.on_console(id, |c| c.idle.counting = false);
            s.count_down(id);
        });
    }

    /// Somebody is at this console. The broker hears it at once if there is a notice.
    pub fn idle_here(&mut self, id: u64) {
        let mut tell = false;
        self.on_console(id, |c| tell = c.idle.here(Instant::now()));
        if tell {
            self.tell_idle(id);
        }
    }

    pub fn idle_moved(&mut self, id: u64, at: (f32, f32)) {
        let mut tell = false;
        self.on_console(id, |c| tell = c.idle.moved(at, Instant::now()));
        if tell {
            self.tell_idle(id);
        }
    }

    fn tell_idle(&mut self, id: u64) {
        self.count_down(id);
        self.ask_idle(id, Duration::ZERO);
    }

    /// A console closed. If the broker did that, its reason takes the place of the
    /// one of the connection.
    fn idle_ended(&mut self, id: u64) {
        let Some(c) = self.console.as_mut().filter(|c| c.id == id) else {
            return;
        };
        let (known, turn, path) = (c.idle.ended(), c.idle.turn(), api::idle_path(&c.vm));
        let Some(path) = path.filter(|_| known && self.handle.is_some()) else {
            return;
        };
        self.ask_about_console(
            move |c| idle::ask(c, idle::Method::Get, &path),
            move |s, answer| {
                let why = answer.ok().and_then(|a| idle::closed_text(&a));
                s.on_console(id, |c| {
                    let closed = matches!(c.status, Status::Closed(_)) && c.idle.is_turn(turn);
                    if let Some(why) = why.filter(|_| closed) {
                        c.status = Status::Closed(why);
                    }
                });
            },
        );
    }

    // ── Remote Desktop ──────────────────────────────────────────

    /// The machine's place in [`Config::remote`].
    fn remote_key(&self) -> String {
        let (server, key) = self.selected.clone().unwrap_or_default();
        format!("{server}|{key}")
    }

    pub fn remote(&self) -> Remote {
        self.config
            .remote
            .get(&self.remote_key())
            .cloned()
            .unwrap_or_default()
    }

    /// Opens the sign-in form, and asks the server if it may offer a card.
    pub fn ask_sign_in(&mut self) {
        self.ask = Some(Ask::SignIn(self.remote().user, String::new(), true, false));
        self.card_offered = None;
        let Some(c) = self.console.as_ref().filter(|c| !c.kind.integrated(&c.vm)) else {
            return;
        };
        if CARD.is_none() {
            return;
        }
        let (id, vm) = (c.id, c.vm.clone());
        self.ask_rdp(&vm, move |s, answer| {
            // An answer for a console that is gone offers nothing.
            if answer.is_some_and(|v| v["smartcard"] == true) {
                s.card_offered = Some(id);
            }
        });
    }

    /// Ends the use of the card at once: the session goes, and its card device
    /// with it, which resets the card. The next sign-in starts without.
    pub fn end_card(&mut self) {
        self.reconnect();
    }

    pub fn sign_in(&mut self, user: String, password: String, sound: bool, card: bool) {
        if let Some(c) = &mut self.console {
            self.card = (card && self.card_offered == Some(c.id)).then_some(c.id);
            c.login = Some(rdp::Login {
                user,
                password,
                sound,
                folder: None,
                keyboard: String::new(),
            });
        }
        self.start_remote();
    }

    /// Signs in with the name and the password that the console holds.
    fn start_remote(&mut self) {
        let target = self.console.as_ref().and_then(|c| self.rdp_target(c));
        let (Some(c), Some(target), Some(handle)) = (&mut self.console, target, self.handle.clone()) else {
            return;
        };
        connect_rdp(c, target, handle);
    }

    /// Where the session of a console goes. None without a server or a login.
    pub fn rdp_target(&self, c: &Console) -> Option<rdp::Target> {
        let trusted = Some(self.remote().certificate).filter(|c| !c.is_empty());
        let client = self.server(&self.selected.as_ref()?.0)?.client.clone()?;
        let login = c.login.clone()?;
        let mut url = client.ws_url(&console_path(Kind::Remote.path(), &c.vm));
        if c.window == SECOND_WINDOW {
            url.push(if url.contains('?') { '&' } else { '?' });
            url.push_str("monitor=2");
        }
        let size = |v: f32, or: f32, max: f32| if v > 0.0 { v.clamp(200.0, max) } else { or };
        Some(rdp::Target {
            url,
            token: client.token().map(str::to_string),
            guest: c.vm.name.clone(),
            login,
            trusted,
            integrated: c.kind.integrated(&c.vm),
            card: CARD.filter(|_| self.card == Some(c.id) && !c.kind.integrated(&c.vm)),
            // The protocol takes even widths only.
            size: (
                size(c.area.0, 1280.0, 7680.0) as u16 & !1,
                size(c.area.1, 800.0, 4320.0) as u16,
            ),
        })
    }

    /// The guest let the person in, so the password is not needed any more.
    pub fn remote_open(&mut self, id: u64) {
        let Some(c) = self.console.as_mut().filter(|c| c.id == id) else {
            return;
        };
        c.status = Status::Open;
        let user = c.login.take().unwrap_or_default().user;
        if c.kind.integrated(&c.vm) {
            return self.ask_pod(id);
        }
        let key = self.remote_key();
        self.config.remote.entry(key).or_default().user = user;
        self.save_config();
    }

    pub fn remote_ended(&mut self, id: u64, end: rdp::End) {
        // The second monitor's window goes, and says why.
        if self.second.as_ref().is_some_and(|s| s.console.id == id) {
            self.close_second_monitor();
            if let rdp::End::Closed(why) | rdp::End::Refused(why) = end {
                self.say(why);
            }
            return;
        }
        // It does not stay without the first.
        if self.console.as_ref().is_some_and(|c| c.id == id) {
            self.close_second_monitor();
        }
        let changed = !self.remote().certificate.is_empty();
        let mut closed = false;
        // Only the answer about the certificate keeps the sign-in, and its card.
        if self.card == Some(id) && !matches!(end, rdp::End::Certificate(_)) {
            self.card = None;
        }
        self.on_console(id, |c| {
            c.release();
            c.out = None;
            c.focused = false;
            c.status = match end {
                rdp::End::Certificate(print) => Status::Certificate { print, changed },
                rdp::End::Refused(why) => Status::SignIn(Some(why)),
                rdp::End::Closed(why) => Status::Closed(why),
            };
            // The password waits only for the answer about the certificate.
            if !matches!(c.status, Status::Certificate { .. }) {
                c.login = None;
            }
            closed = matches!(c.status, Status::Closed(_));
            c.awaits_move = closed && c.pod.is_some();
        });
        if closed {
            self.idle_ended(id);
            self.ask_moved(id, 0);
        }
    }

    /// Asks the console's server where its integrated display is. Without a
    /// window the answer comes at once.
    fn ask_display(&mut self, vm: &Vm, done: impl FnOnce(&mut Corral, Option<String>) + Send + 'static) {
        self.ask_rdp(vm, |s, answer| done(s, answer.and_then(|v| moved::pod(&v))));
    }

    /// Asks the console's server how this machine opens over Remote Desktop.
    fn ask_rdp(&mut self, vm: &Vm, done: impl FnOnce(&mut Corral, Option<Value>) + Send + 'static) {
        let server = self.console_server();
        let Some(client) = server.and_then(|s| self.server(&s)?.client.clone()) else {
            return;
        };
        let path = api::vm_path(vm, "/rdp");
        let ask = move || client.get::<Value>(&path).ok();
        match self.handle.clone() {
            Some(handle) => {
                std::thread::spawn(move || {
                    let answer = ask();
                    handle.update(move |s, _| done(&mut s.app, answer));
                });
            }
            None => done(self, ask()),
        }
    }

    /// Notes where the integrated display of an open session is.
    fn ask_pod(&mut self, id: u64) {
        let Some(vm) = self.console.as_ref().filter(|c| c.id == id).map(|c| c.vm.clone()) else {
            return;
        };
        self.ask_display(&vm, move |s, pod| {
            // An answer after the end can name the new pod already.
            s.on_console(id, |c| {
                if c.status == Status::Open {
                    c.pod = pod;
                }
            });
        });
    }

    fn ask_moved(&mut self, id: u64, attempt: u32) {
        self.after(moved::delay(attempt), move |s| s.send_moved(id, attempt));
    }

    /// Asks where the display of an ended session is now, and connects again if
    /// it moved. A console that a person closed or connected again is gone.
    pub fn send_moved(&mut self, id: u64, attempt: u32) {
        let waits = |c: &&Console| c.id == id && c.awaits_move;
        let Some(vm) = self.console.as_ref().filter(waits).map(|c| c.vm.clone()) else {
            return;
        };
        self.ask_display(&vm, move |s, now| {
            let Some(c) = s.console.as_mut().filter(|c| c.id == id && c.awaits_move) else {
                return;
            };
            match moved::next(c.pod.as_deref().unwrap_or_default(), now.as_deref(), attempt) {
                // The second monitor stays closed. A person can open it again.
                moved::Next::Reconnect => s.reconnect(),
                moved::Next::Ask(attempt) => s.ask_moved(id, attempt),
                moved::Next::Stop => c.awaits_move = false,
            }
        });
    }

    /// A person accepted the certificate on screen.
    pub fn accept_certificate(&mut self) {
        let Some(Status::Certificate { print, .. }) = self.console.as_ref().map(|c| c.status.clone()) else {
            return;
        };
        let key = self.remote_key();
        self.config.remote.entry(key).or_default().certificate = print;
        self.save_config();
        self.start_remote();
    }
}

pub fn take_frame(c: &mut Console) {
    c.feed.queued.store(false, Ordering::Release);
    c.take_frame();
}

impl Details {
    /// Turns the counters into a rate since the last time.
    pub fn measured(&mut self, now: Stats, at: Instant) {
        if let Some((before, last)) = self.last {
            let seconds = at.duration_since(before).as_secs_f64().max(0.001);
            // The counters start again with the machine.
            let rate = |now: i64, last: i64| (now - last).max(0) as f64 / seconds;
            self.history.push(Use {
                cpu: rate(now.cpu_millis, last.cpu_millis) / 1000.0,
                memory: now.memory_bytes as f64,
                read: rate(now.read_bytes, last.read_bytes),
                write: rate(now.write_bytes, last.write_bytes),
            });
            let extra = self.history.len().saturating_sub(HISTORY);
            self.history.drain(..extra);
        }
        self.last = Some((at, now));
    }
}

impl NewMachine {
    /// The request for the server, or what is missing.
    pub fn body(&self) -> Result<Value, String> {
        let name = self.name.trim();
        let good = |c: char| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '-';
        if name.is_empty() || !name.chars().all(good) || name.starts_with('-') || name.ends_with('-') {
            return Err("A name has small letters, digits and dashes.".into());
        }
        let here = self.server == HERE;
        // GNOME Files writes a size such as 30 GB, and the engine 30G.
        let unit = if here { "G" } else { "Gi" };
        let mut body = json!({
            "name": name,
            "cpu": self.cpu,
            "mem": if here { crate::hardware::memory(self.memory) } else { format!("{}Mi", (self.memory * 1024.0) as u64) },
            "disk": format!("{}{unit}", self.disk as u64),
            "target": if here { "local" } else { &self.target },
            "firmware": if self.uefi { "uefi" } else { "bios" },
        });
        if here && self.uefi && self.secure_boot {
            body["secureBoot"] = json!(true);
        }
        let address = match &self.source {
            Source::File(f) if f.is_empty() => return Err("Choose a file.".into()),
            Source::Url(u) if !u.starts_with("https://") && !u.starts_with("http://") => {
                return Err("The address must start with https://.".into());
            }
            Source::File(a) | Source::Url(a) => a.trim(),
            Source::Ready(i) => READY.get(*i).map_or("", |r| r.1),
            Source::Catalog(image) if image.is_empty() => return Err("Choose an image.".into()),
            Source::Catalog(image) => {
                body["image"] = json!(image);
                return Ok(body);
            }
        };
        let file = address.split(['?', '#']).next().unwrap_or(address);
        let disc = file.to_ascii_lowercase().ends_with(".iso");
        body[if disc { "iso" } else { "import" }] = json!(address);
        if here && self.tpm {
            body["tpm"] = json!(true);
        }
        Ok(body)
    }
}

pub fn local(name: &str, suffix: &str) -> String {
    format!("/api/local/vms/{}{suffix}", api::escape(name))
}

/// A new file name for one picture, in a folder that only this account reads.
fn scratch() -> Answer<std::path::PathBuf> {
    use std::sync::atomic::AtomicU64;
    static NEXT: AtomicU64 = AtomicU64::new(0);
    // Not /tmp: another account could wait there for the name.
    let Some(dir) = std::env::var_os("XDG_RUNTIME_DIR").map(std::path::PathBuf::from) else {
        return Err(api::ApiError {
            message: "This session has no runtime folder.".into(),
            status: 0,
        });
    };
    let n = NEXT.fetch_add(1, Ordering::Relaxed);
    Ok(dir.join(format!("corral-gnome-{}-{n}.png", std::process::id())))
}

fn decode(file: &std::path::Path) -> Answer<(u32, u32, Vec<u8>)> {
    let bad = |e: String| api::ApiError {
        message: e,
        status: 0,
    };
    let file = std::fs::File::open(file).map_err(|e| bad(e.to_string()))?;
    let mut decoder = png::Decoder::new(std::io::BufReader::new(file));
    decoder.set_transformations(png::Transformations::normalize_to_color8() | png::Transformations::ALPHA);
    let mut reader = decoder.read_info().map_err(|e| bad(e.to_string()))?;
    let size = reader
        .output_buffer_size()
        .ok_or_else(|| bad("The picture is too large.".into()))?;
    let mut data = vec![0; size];
    let info = reader.next_frame(&mut data).map_err(|e| bad(e.to_string()))?;
    data.truncate(info.buffer_size());
    match info.color_type {
        png::ColorType::Rgba => Ok((info.width, info.height, data)),
        png::ColorType::GrayscaleAlpha => {
            let rgba = data
                .as_chunks::<2>()
                .0
                .iter()
                .flat_map(|&[l, a]| [l, l, l, a])
                .collect();
            Ok((info.width, info.height, rgba))
        }
        other => Err(bad(format!("The picture has an unknown form: {other:?}."))),
    }
}

fn used_key(server: &str, machine: &str) -> String {
    format!("{server}|{machine}")
}

fn file_name(path: &std::path::Path) -> String {
    path.file_name()
        .unwrap_or_default()
        .to_string_lossy()
        .into_owned()
}

/// A clipboard on its way to or from a guest: a text or a picture.
#[derive(Default, serde::Serialize, serde::Deserialize)]
#[serde(default)]
pub struct Clip {
    #[serde(skip_serializing_if = "String::is_empty")]
    text: String,
    /// In base64.
    #[serde(skip_serializing_if = "String::is_empty")]
    png: String,
}

impl Clip {
    pub fn of(content: &rune::ClipboardContent) -> Option<Self> {
        let text = content.text().to_string();
        match content.image() {
            _ if !text.is_empty() => Some(Self {
                text,
                ..Self::default()
            }),
            Some(p) => Some(Self {
                png: BASE64_STANDARD.encode(p.png()),
                ..Self::default()
            }),
            None => None,
        }
    }

    /// The picture comes from a guest, so its form is checked.
    pub fn content(self) -> Answer<rune::ClipboardContent> {
        if self.png.is_empty() {
            return Ok(rune::ClipboardContent::new(self.text));
        }
        let png = BASE64_STANDARD.decode(self.png).ok();
        let image = png.and_then(rune::ClipboardImage::from_png);
        let image = image.ok_or_else(|| api::ApiError {
            message: "The guest's picture is broken or too large.".into(),
            status: 0,
        })?;
        Ok(rune::ClipboardContent::new("").with_image(image))
    }
}

/// Reads the clipboard into the guest.
pub fn paste(ev: &mut Event<'_>, id: u64) {
    ev.tx.read_clipboard(move |s: &mut Shell<Corral>, content, _| {
        let picture = s
            .app
            .console
            .as_ref()
            .is_some_and(|c| c.id == id && c.kind == Kind::Display);
        if picture && s.app.has_agent() {
            return match Clip::of(content) {
                Some(clip) => s.app.give_to_guest(clip),
                None => s.app.say("The clipboard has no text and no picture"),
            };
        }
        // Only a Remote Desktop guest with a clipboard takes a picture.
        let order = crate::console::for_guest(content);
        let takes = |c: &Console| c.id == id && c.kind != Kind::Terminal && c.can_paste;
        if s.app.console.as_ref().is_some_and(takes) {
            return match order {
                Some(order) => s.app.on_console(id, |c| c.send(order)),
                None => s.app.say("The clipboard has no text and no picture"),
            };
        }
        let text = content.text().to_string();
        if text.is_empty() {
            return s.app.say("The clipboard has no text");
        }
        s.app.on_console(id, |c| match c.kind {
            Kind::Terminal => {
                let bytes = c.term.paste(&text);
                c.type_bytes(bytes);
            }
            _ => c.keys(|_, mut send| crate::input::type_text(&text, &mut send)),
        });
    });
}

/// Opens the session of a console. What happens on it comes back by the
/// console's number.
pub fn connect_rdp(c: &mut Console, target: rdp::Target, handle: AppHandle<Shell<Corral>>) {
    let (id, feed) = (c.id, c.feed.clone());
    c.status = Status::Connecting;
    c.out = Some(rdp::connect(target, move |event| {
        match event {
            rdp::Event::Open => {
                feed.rfb().open_as_picture();
                handle.update(move |s, _| s.app.remote_open(id));
            }
            rdp::Event::CanResize => feed.rfb().can_resize = true,
            rdp::Event::CanPaste => feed.rfb().can_paste = true,
            rdp::Event::Copied(c) => feed.rfb().copied = Some(c),
            rdp::Event::Picture(image, rects) => rdp::copy(&mut feed.rfb().screen, image, rects)?,
            rdp::Event::Ended(end) => {
                handle.update(move |s, _| s.app.remote_ended(id, end));
                return Ok(());
            }
        }
        if !feed.queued.swap(true, Ordering::AcqRel) {
            handle.update(move |s, _| s.app.on_console(id, take_frame));
        }
        Ok(())
    }));
}

/// What a machine does, in a word or two.
pub fn status(vm: &Vm, paused: bool) -> String {
    match vm.state() {
        _ if paused => "Paused".into(),
        Power::On => "Running".into(),
        Power::Off if vm.status_text().is_empty() || vm.status_text() == "Stopped" => "Off".into(),
        _ => vm.status_text().to_string(),
    }
}

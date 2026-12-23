//! Everything the client knows, and how it changes.
//!
//! Requests run on their own thread. Their results come back as an update to
//! [`State`] on the interface's thread, through [`State::job`].

use crate::api::{self, Client, Result as ApiResult};
use crate::config::{self, Config};
use crate::console::{Console, Kind, Status};
use crate::form::Form;
use crate::model::*;
use crate::wire;
use rune::{AppHandle, PointerPress, TextEdit};
use rune_kit::{PaneState, SortDir, TableState};
use serde::de::DeserializeOwned;
use serde_json::Value;
use std::sync::atomic::Ordering;
use std::time::{Duration, Instant};

#[derive(Clone, Debug, PartialEq)]
pub enum Screen {
    Overview,
    Guests,
    Containers,
    Node(String),
    Vm(String),
    Ct(String),
    Storage,
    Pools,
    Hosts,
    Desktops,
    Doctor,
    Extensions,
    Multiview,
    Settings,
}

pub const VM_TABS: [&str; 7] = [
    "Summary",
    "Console",
    "Terminal",
    "Hardware",
    "Options",
    "Snapshots",
    "Definition",
];

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Tone {
    Info,
    Good,
    Bad,
}

pub struct Notice {
    pub id: u64,
    pub tone: Tone,
    pub title: String,
    pub detail: String,
    pub born: Instant,
}

/// A long task that the server runs for us.
pub struct Watch {
    pub id: String,
    pub title: String,
    pub task: Task,
}

#[derive(Default)]
pub struct Connect {
    pub server: TextEdit,
    pub token: TextEdit,
    pub remember: bool,
    pub busy: bool,
    pub error: Option<String>,
}

#[derive(Clone, Debug, Default)]
pub struct Fleet {
    pub vms: Vec<Vm>,
    pub cts: Vec<Ct>,
    pub nodes: Vec<Node>,
    pub hosts: Vec<Host>,
    pub folders: Vec<Folder>,
    pub tasks: Vec<TaskEntry>,
}

/// Facts about the open guest, container or node, each loaded on its own.
#[derive(Default)]
pub struct Detail {
    pub key: String,
    pub spec: Option<Value>,
    pub history: Vec<Sample>,
    pub guest: Option<Value>,
    pub events: Vec<Value>,
    pub snapshots: Option<Vec<Snapshot>>,
    pub snap_schedule: SnapSchedule,
    pub power_schedule: PowerSchedule,
    pub error: Option<String>,
}

/// Lists that belong to one screen.
#[derive(Default)]
pub struct Lists {
    pub history: Vec<Sample>,
    pub top: Vec<TopVm>,
    pub checks: Option<Vec<Check>>,
    pub images: Vec<Image>,
    pub volumes: Vec<DataVolume>,
    pub sources: Vec<Value>,
    pub plugins: Vec<Value>,
    pub plugin_uis: Vec<PluginUi>,
    /// The document that a plugin sent, with its title.
    pub document: Option<(String, Value)>,
    pub vdi_pools: Option<Vec<VdiPool>>,
    pub desktops: Vec<VdiDesktop>,
    pub error: Option<String>,
}

pub struct State {
    pub handle: Option<AppHandle<State>>,
    pub config: Config,
    pub client: Option<Client>,
    /// Goes up at each connect and disconnect, so a late answer is dropped.
    epoch: u64,
    next_id: u64,
    pub connect: Connect,
    pub who: Whoami,
    pub caps: Caps,
    pub contexts: Vec<Context>,
    pub fleet: Fleet,
    pub loaded: bool,
    pub offline: Option<String>,
    refreshing: bool,

    pub screen: Screen,
    pub back: Vec<Screen>,
    pub filter: TextEdit,
    /// The guests that the table shows, filtered and in order.
    pub vm_rows: Vec<Vm>,
    pub vm_table: TableState,
    pub ct_rows: Vec<Ct>,
    pub ct_table: TableState,
    pub sidebar: PaneState,
    pub vm_tab: usize,
    pub detail: Detail,
    pub lists: Lists,

    pub form: Option<Form>,
    pub open_select: Option<String>,
    /// The guests that the open menu is about, and where it opened.
    pub menu: Option<(Vec<String>, PointerPress)>,
    pub more: bool,
    pub palette: Option<TextEdit>,
    pub palette_at: usize,
    pub notices: Vec<Notice>,
    pub watches: Vec<Watch>,
    pub show_tasks: bool,

    pub consoles: Vec<Console>,
    /// The console that gets the keyboard, by its id.
    pub focused_console: Option<u64>,
    pub full_screen: bool,
    /// When the full-screen hint started to show.
    pub hint_since: Option<Instant>,
    pub chart_hover: [Option<usize>; 2],
    /// The menu of keys to send is open.
    pub keys_menu: bool,
    /// Takes edits for a dialog that has just closed.
    pub scratch: TextEdit,
}

impl State {
    pub fn new(handle: Option<AppHandle<State>>, config: Config) -> Self {
        Self {
            handle,
            connect: Connect {
                server: TextEdit::new(&*config.server),
                remember: true,
                ..Connect::default()
            },
            config,
            client: None,
            epoch: 0,
            next_id: 0,
            who: Whoami::default(),
            caps: Caps::default(),
            contexts: Vec::new(),
            fleet: Fleet::default(),
            loaded: false,
            offline: None,
            refreshing: false,
            screen: Screen::Overview,
            back: Vec::new(),
            filter: TextEdit::new(""),
            vm_rows: Vec::new(),
            vm_table: TableState::new().key("guests").multi_select(true),
            ct_rows: Vec::new(),
            ct_table: TableState::new().key("containers").multi_select(true),
            sidebar: PaneState::new(248.0).range(200.0, 420.0),
            vm_tab: 0,
            detail: Detail::default(),
            lists: Lists::default(),
            form: None,
            open_select: None,
            menu: None,
            more: false,
            palette: None,
            palette_at: 0,
            notices: Vec::new(),
            watches: Vec::new(),
            show_tasks: false,
            consoles: Vec::new(),
            focused_console: None,
            full_screen: false,
            hint_since: None,
            chart_hover: [None; 2],
            keys_menu: false,
            scratch: TextEdit::new(""),
        }
    }

    pub fn id(&mut self) -> u64 {
        self.next_id += 1;
        self.next_id
    }

    pub fn dark(&self, system: bool) -> bool {
        match self.config.appearance.as_str() {
            "dark" => true,
            "light" => false,
            _ => system,
        }
    }

    /// People who are not administrators on a shared server can only look.
    pub fn read_only(&self) -> bool {
        self.who.enforced && !self.who.admin
    }

    // ── Requests ────────────────────────────────────────────────

    /// Runs `work` away from the interface, then `done` with its result.
    /// Without a window, as in tests and pictures, both run at once.
    pub fn job<T: Send + 'static>(
        &mut self,
        work: impl FnOnce(&Client) -> T + Send + 'static,
        done: impl FnOnce(&mut State, T) + Send + 'static,
    ) {
        let Some(client) = self.client.clone() else { return };
        self.job_with(client, work, done);
    }

    fn job_with<T: Send + 'static>(
        &mut self,
        client: Client,
        work: impl FnOnce(&Client) -> T + Send + 'static,
        done: impl FnOnce(&mut State, T) + Send + 'static,
    ) {
        let epoch = self.epoch;
        match self.handle.clone() {
            Some(handle) => {
                std::thread::spawn(move || {
                    let result = work(&client);
                    handle.update(move |s, _| {
                        if s.epoch == epoch {
                            done(s, result);
                        }
                    });
                });
            }
            None => {
                let result = work(&client);
                done(self, result);
            }
        }
    }

    pub fn fetch<T: DeserializeOwned + Send + 'static>(
        &mut self,
        path: impl Into<String>,
        done: impl FnOnce(&mut State, ApiResult<T>) + Send + 'static,
    ) {
        let path = path.into();
        self.job(move |c| c.get::<T>(&path), done);
    }

    /// Makes a change and says how it went. `what` completes "… done" or
    /// "… failed", for example "Start web-prod".
    pub fn change(
        &mut self,
        what: impl Into<String>,
        method: &'static str,
        path: String,
        body: Option<Value>,
    ) {
        let what = what.into();
        self.job(
            move |c| c.call(method, &path, body),
            move |s, r| match r {
                Ok(v) => s.changed(&what, &v),
                Err(e) => s.notify(Tone::Bad, format!("{what} failed"), e.message),
            },
        );
    }

    /// Like [`Self::change`] from the open dialog, which stays open on an error.
    pub fn submit(
        &mut self,
        what: impl Into<String>,
        method: &'static str,
        path: String,
        body: Option<Value>,
    ) {
        self.submit_then(what, move |c| c.call(method, &path, body), |_, _| {});
    }

    pub fn submit_then(
        &mut self,
        what: impl Into<String>,
        work: impl FnOnce(&Client) -> ApiResult<Value> + Send + 'static,
        then: impl FnOnce(&mut State, &Value) + Send + 'static,
    ) {
        let what = what.into();
        let form = self.form.as_mut().map(|f| {
            (f.busy, f.error) = (true, None);
            f.id
        });
        self.job(work, move |s, r| {
            let open = s.form.as_mut().filter(|f| Some(f.id) == form);
            match (r, open) {
                (Ok(v), open) => {
                    if open.is_some() {
                        s.form = None;
                    }
                    s.changed(&what, &v);
                    then(s, &v);
                }
                (Err(e), Some(f)) => (f.busy, f.error) = (false, Some(e.message)),
                (Err(e), None) => s.notify(Tone::Bad, format!("{what} failed"), e.message),
            }
        });
    }

    fn changed(&mut self, what: &str, answer: &Value) {
        match answer.get("task").and_then(Value::as_str) {
            Some(task) => self.watch(task.to_string(), what.to_string()),
            None => {
                let notice = answer.get("notice").and_then(Value::as_str).unwrap_or_default();
                self.notify(Tone::Good, format!("{what}: done"), notice);
            }
        }
        self.refresh();
        self.load();
    }

    /// Follows a long task until it ends.
    fn watch(&mut self, id: String, title: String) {
        self.watches.insert(
            0,
            Watch {
                id: id.clone(),
                title,
                task: Task {
                    status: "running".into(),
                    ..Task::default()
                },
            },
        );
        self.watches.truncate(20);
        self.poll_task(id, 0);
    }

    fn poll_task(&mut self, id: String, failures: u32) {
        let path = format!("/api/tasks/{}", api::escape(&id));
        let live = self.handle.is_some();
        self.job(
            move |c| {
                if live {
                    std::thread::sleep(Duration::from_secs(2));
                }
                c.get::<Task>(&path)
            },
            move |s, r| {
                let Some(w) = s.watches.iter_mut().find(|w| w.id == id) else {
                    return;
                };
                let title = w.title.clone();
                match r {
                    Ok(t) => {
                        w.task = t.clone();
                        match t.status.as_str() {
                            "done" => {
                                s.notify(Tone::Good, format!("{title}: done"), "");
                                s.refresh();
                                s.load();
                            }
                            "error" => s.notify(Tone::Bad, format!("{title} failed"), t.error),
                            _ if live => s.poll_task(id, 0),
                            _ => {}
                        }
                    }
                    // A short network fault does not end the task on the server.
                    Err(e) if e.status == 0 && failures < 30 && live => s.poll_task(id, failures + 1),
                    Err(e) => {
                        w.task.status = "error".into();
                        w.task.error = e.message.clone();
                        s.notify(Tone::Bad, format!("Lost track of: {title}"), e.message);
                    }
                }
            },
        );
    }

    // ── Session ─────────────────────────────────────────────────

    pub fn sign_in(&mut self) {
        let base = match api::normalize_server(&self.connect.server.text) {
            Ok(b) => b,
            Err(e) => return self.connect.error = Some(e),
        };
        let typed = self.connect.token.text.trim().to_string();
        let remember = self.connect.remember;
        let live = self.handle.is_some();
        (self.connect.busy, self.connect.error) = (true, None);
        self.epoch += 1;
        self.job_with(
            Client::new(base.clone(), None),
            move |_| {
                // The credential store can ask for a password, so it is read here and not on the interface's thread.
                let token = if !typed.is_empty() {
                    Some(typed.clone())
                } else if live {
                    config::token(&base)
                } else {
                    None
                };
                let client = Client::new(base.clone(), token);
                let who = client.get::<Whoami>("/api/whoami")?;
                let caps = client.get::<Caps>("/api/capabilities")?;
                let contexts = client
                    .get::<Contexts>("/api/contexts")
                    .unwrap_or_default()
                    .contexts;
                let stored = match (live && remember, typed.is_empty()) {
                    (true, false) => config::set_token(&base, Some(&typed)).err(),
                    _ => None,
                };
                Ok((client, who, caps, contexts, stored))
            },
            |s, r: ApiResult<_>| {
                s.connect.busy = false;
                match r {
                    Err(e) => s.connect.error = Some(e.message),
                    Ok((client, who, caps, contexts, stored)) => {
                        s.connect.token = TextEdit::new("");
                        s.config.server = client.base().to_string();
                        s.save_config();
                        if let Some(e) = stored {
                            s.notify(Tone::Bad, "The token was not saved", e);
                        }
                        (s.client, s.who, s.caps, s.contexts) = (Some(client), who, caps, contexts);
                        s.go(Screen::Overview);
                        s.refresh();
                    }
                }
            },
        );
    }

    pub fn sign_out(&mut self) {
        self.epoch += 1;
        self.consoles.clear();
        let (handle, config) = (self.handle.take(), self.config.clone());
        *self = Self {
            epoch: self.epoch,
            next_id: self.next_id,
            ..Self::new(handle, config)
        };
    }

    pub fn forget_token(&mut self) {
        let Some(server) = self.client.as_ref().map(|c| c.base().to_string()) else {
            return;
        };
        self.job(
            move |_| config::set_token(&server, None),
            |s, r| match r {
                Ok(()) => s.notify(Tone::Good, "The saved token was removed", ""),
                Err(e) => s.notify(Tone::Bad, "The token was not removed", e),
            },
        );
    }

    pub fn save_config(&mut self) {
        if self.handle.is_some()
            && let Err(e) = config::save(&self.config)
        {
            self.notify(Tone::Bad, e, "");
        }
    }

    // ── Data ────────────────────────────────────────────────────

    /// Loads the fleet again. The old data stays on screen until then.
    pub fn refresh(&mut self) {
        if self.refreshing {
            return;
        }
        self.refreshing = true;
        self.job(
            |c| {
                std::thread::scope(|t| {
                    let vms = t.spawn(|| c.get::<Vec<Vm>>("/api/vms"));
                    let cts = t.spawn(|| c.get::<Vec<Ct>>("/api/cts"));
                    let nodes = t.spawn(|| c.get::<Vec<Node>>("/api/nodes"));
                    let hosts = t.spawn(|| c.get::<Hosts>("/api/hostpower"));
                    let folders = t.spawn(|| c.get::<Folders>("/api/folders"));
                    let tasks = c.get::<Vec<TaskEntry>>("/api/tasklog");
                    // Only the guests are essential. A server without Kubernetes has no nodes, for example.
                    let vms = vms.join().unwrap_or_else(|_| {
                        Err(api::ApiError {
                            message: "The refresh stopped.".into(),
                            status: 0,
                        })
                    });
                    vms.map(|vms| Fleet {
                        vms,
                        cts: cts.join().ok().and_then(Result::ok).unwrap_or_default(),
                        nodes: nodes.join().ok().and_then(Result::ok).unwrap_or_default(),
                        hosts: hosts.join().ok().and_then(Result::ok).unwrap_or_default().hosts,
                        folders: folders
                            .join()
                            .ok()
                            .and_then(Result::ok)
                            .unwrap_or_default()
                            .folders,
                        tasks: tasks.unwrap_or_default(),
                    })
                })
            },
            |s, r| {
                s.refreshing = false;
                match r {
                    Ok(f) => {
                        (s.fleet, s.loaded, s.offline) = (f, true, None);
                        s.arrange();
                        s.keep_consoles();
                    }
                    Err(e) => s.offline = Some(e.message),
                }
            },
        );
    }

    /// Runs every few seconds.
    pub fn tick(&mut self) {
        self.notices
            .retain(|n| n.tone == Tone::Bad || n.born.elapsed() < Duration::from_secs(6));
        if self.client.is_some() {
            self.refresh();
            self.load();
        }
    }

    /// Filters and sorts the tables again.
    pub fn arrange(&mut self) {
        let filter = self.filter.text.to_string();
        let mut vms: Vec<Vm> = self
            .fleet
            .vms
            .iter()
            .filter(|v| v.matches(&filter))
            .cloned()
            .collect();
        let (col, dir) = self
            .vm_table
            .sort()
            .map(|(c, d)| (c.to_string(), d))
            .unwrap_or(("name".into(), SortDir::Ascending));
        vms.sort_by(|a, b| {
            let by = match col.as_str() {
                "status" => a.status_text().cmp(b.status_text()),
                "node" => a.node.cmp(&b.node),
                "cpu" => a.cpu.cmp(&b.cpu),
                "mem" => quantity(&a.mem).total_cmp(&quantity(&b.mem)),
                "ip" => a.ip.cmp(&b.ip),
                "backend" => a.backend.cmp(&b.backend),
                _ => a.name.cmp(&b.name),
            };
            // Equal guests keep one order, so the table does not jump at each refresh.
            let by = if dir == SortDir::Descending {
                by.reverse()
            } else {
                by
            };
            by.then_with(|| a.key().cmp(&b.key()))
        });
        self.vm_rows = vms;
        let word = filter.to_lowercase();
        self.ct_rows = self
            .fleet
            .cts
            .iter()
            .filter(|c| c.name.to_lowercase().contains(&word))
            .cloned()
            .collect();
        self.ct_rows.sort_by(|a, b| a.name.cmp(&b.name));
        // A guest that is gone must not stay selected: a bulk action would name it.
        let gone: Vec<String> = self
            .vm_table
            .selected()
            .filter(|k| self.vm(k).is_none())
            .map(str::to_string)
            .collect();
        if !gone.is_empty() {
            let keep: Vec<String> = self
                .vm_table
                .selected()
                .filter(|k| !gone.iter().any(|g| g == k))
                .map(str::to_string)
                .collect();
            self.vm_table.reset_selection();
            if let [one] = keep.as_slice() {
                self.vm_table.select(one.clone());
            }
        }
    }

    pub fn vm(&self, key: &str) -> Option<&Vm> {
        self.fleet.vms.iter().find(|v| v.key() == key)
    }

    pub fn ct(&self, key: &str) -> Option<&Ct> {
        self.fleet.cts.iter().find(|c| c.key() == key)
    }

    /// The guest on the open page.
    pub fn open_vm(&self) -> Option<&Vm> {
        match &self.screen {
            Screen::Vm(k) => self.vm(k),
            _ => None,
        }
    }

    pub fn go(&mut self, screen: Screen) {
        if self.screen != screen {
            let old = std::mem::replace(&mut self.screen, screen);
            self.back.push(old);
            if self.back.len() > 50 {
                self.back.remove(0);
            }
            if self.screen != Screen::Multiview {
                self.vm_tab = 0;
            }
        }
        self.show();
    }

    pub fn go_back(&mut self) {
        if let Some(screen) = self.back.pop() {
            self.screen = screen;
            self.vm_tab = 0;
            self.show();
        }
    }

    pub fn open_tab(&mut self, key: &str, tab: usize) {
        self.go(Screen::Vm(key.to_string()));
        self.vm_tab = tab;
        self.show();
    }

    /// Prepares the page that has just opened.
    fn show(&mut self) {
        self.lists.error = None;
        self.lists.document = None;
        self.chart_hover = [None; 2];
        (self.more, self.keys_menu, self.open_select) = (false, false, None);
        self.keep_consoles();
        self.load();
    }

    /// Loads what the open page needs besides the fleet.
    pub fn load(&mut self) {
        let screen = self.screen.clone();
        match screen {
            Screen::Overview => {
                self.fetch("/api/metrics/history", |s, r| {
                    s.lists.history = r.unwrap_or_default()
                });
                self.fetch("/api/metrics/top?by=cpu&limit=8", |s, r| {
                    s.lists.top = r.unwrap_or_default()
                });
                if self.lists.checks.is_none() {
                    self.load_checks();
                }
            }
            Screen::Doctor => self.load_checks(),
            Screen::Node(n) => {
                self.new_detail(format!("node/{n}"));
                let path = format!("/api/nodes/{}/metrics/history", api::escape(&n));
                self.load_detail(path, |d, v| d.history = v);
            }
            Screen::Vm(k) => self.load_vm(&k),
            Screen::Storage => {
                self.list("/api/images", |l, v| l.images = v);
                self.list("/api/datavolumes", |l, v| l.volumes = v);
                self.list("/api/sources", |l, v| l.sources = v);
            }
            Screen::Extensions => {
                self.fetch("/api/plugins", |s, r| s.lists.plugins = r.unwrap_or_default());
                self.fetch::<PluginUis>("/api/plugins/ui", |s, r| {
                    s.lists.plugin_uis = r.unwrap_or_default().plugins
                });
            }
            Screen::Desktops => {
                self.fetch::<Option<Vec<VdiPool>>>("/api/vdi/pools", |s, r| match r {
                    Ok(p) => s.lists.vdi_pools = Some(p.unwrap_or_default()),
                    Err(e) => (s.lists.vdi_pools, s.lists.error) = (None, Some(e.message)),
                });
                self.fetch::<Option<Vec<VdiDesktop>>>("/api/vdi/desktops", |s, r| {
                    s.lists.desktops = r.ok().flatten().unwrap_or_default()
                });
            }
            _ => {}
        }
    }

    pub fn load_checks(&mut self) {
        self.fetch::<Vec<Check>>("/api/doctor", |s, r| match r {
            Ok(c) => s.lists.checks = Some(c),
            Err(e) => s.lists.error = Some(e.message),
        });
    }

    fn list<T: DeserializeOwned + Default + Send + 'static>(
        &mut self,
        path: &'static str,
        put: impl FnOnce(&mut Lists, T) + Send + 'static,
    ) {
        self.fetch::<Option<T>>(path, move |s, r| match r {
            Ok(v) => put(&mut s.lists, v.unwrap_or_default()),
            Err(e) => s.lists.error = Some(e.message),
        });
    }

    fn new_detail(&mut self, key: String) {
        if self.detail.key != key {
            self.detail = Detail {
                key,
                ..Detail::default()
            };
        }
    }

    /// Loads one part of the open detail. An answer for a page that is no
    /// longer open is dropped.
    fn load_detail<T: DeserializeOwned + Default + Send + 'static>(
        &mut self,
        path: String,
        put: impl FnOnce(&mut Detail, T) + Send + 'static,
    ) {
        let key = self.detail.key.clone();
        self.fetch::<Option<T>>(path, move |s, r| {
            if s.detail.key == key {
                match r {
                    Ok(v) => put(&mut s.detail, v.unwrap_or_default()),
                    Err(e) => s.detail.error = Some(e.message),
                }
            }
        });
    }

    fn load_vm(&mut self, key: &str) {
        self.new_detail(format!("vm/{key}"));
        let Some(vm) = self.vm(key).cloned() else { return };
        let path = |suffix: &str| api::vm_path(&vm, suffix);
        self.detail.error = None;
        let kube = vm.is_kubevirt();
        match VM_TABS[self.vm_tab] {
            "Summary" => {
                self.load_detail(path("/metrics/history"), |d, v| d.history = v);
                if kube {
                    self.load_detail(path("/events"), |d, v| d.events = v);
                    if vm.agent_connected {
                        self.load_detail(path("/guestinfo"), |d, v| d.guest = v);
                    }
                }
            }
            "Hardware" | "Options" | "Definition" if kube => {
                self.load_detail(path(""), |d, v| d.spec = v);
                if VM_TABS[self.vm_tab] == "Options" {
                    self.load_detail(path("/powerschedule"), |d, v| d.power_schedule = v);
                }
            }
            "Snapshots" if vm.capabilities.snapshots => {
                self.load_detail(path("/snapshots"), |d, v| d.snapshots = Some(v));
                if kube {
                    self.load_detail(path("/snapschedule"), |d, v| d.snap_schedule = v);
                }
            }
            _ => {}
        }
    }

    // ── Messages ────────────────────────────────────────────────

    pub fn notify(&mut self, tone: Tone, title: impl Into<String>, detail: impl Into<String>) {
        let id = self.id();
        self.notices.push(Notice {
            id,
            tone,
            title: title.into(),
            detail: detail.into(),
            born: Instant::now(),
        });
        if self.notices.len() > 5 {
            self.notices.remove(0);
        }
    }

    pub fn ask(&mut self, mut form: Form) {
        form.id = self.id();
        self.menu = None;
        self.more = false;
        self.open_select = None;
        self.form = Some(form);
    }

    pub fn send_form(&mut self) {
        let Some(f) = &mut self.form else { return };
        if f.busy || !f.confirmed() {
            return;
        }
        if let Some(missing) = f.missing() {
            f.error = Some(format!("Fill in: {missing}."));
            return;
        }
        let (run, values, id) = (f.run.clone(), f.values(), f.id);
        if let Err(e) = run(self, &values)
            && let Some(f) = self.form.as_mut().filter(|f| f.id == id)
        {
            f.error = Some(e);
        }
    }

    // ── Consoles ────────────────────────────────────────────────

    /// The consoles that the open page shows.
    fn wanted_consoles(&self) -> Vec<(Vm, Kind)> {
        match &self.screen {
            Screen::Vm(k) => {
                let kind = match VM_TABS[self.vm_tab] {
                    "Console" => Kind::Display,
                    "Terminal" => Kind::Terminal,
                    _ => return Vec::new(),
                };
                self.vm(k).map(|v| (v.clone(), kind)).into_iter().collect()
            }
            Screen::Ct(k) if self.vm_tab == 1 => self
                .ct(k)
                .map(|c| (c.as_guest(), Kind::Terminal))
                .into_iter()
                .collect(),
            Screen::Multiview => self
                .fleet
                .vms
                .iter()
                .filter(|v| v.running && v.capabilities.vnc && !v.is_paused())
                .take(9)
                .map(|v| (v.clone(), Kind::Display))
                .collect(),
            _ => Vec::new(),
        }
    }

    /// Opens the consoles that the page shows and closes the others.
    fn keep_consoles(&mut self) {
        let wanted = self.wanted_consoles();
        self.consoles.retain(|c| {
            wanted
                .iter()
                .any(|(v, kind)| v.key() == c.vm.key() && *kind == c.kind)
        });
        self.focused_console = self
            .focused_console
            .filter(|id| self.consoles.iter().any(|c| c.id == *id));
        if self.consoles.is_empty() {
            self.full_screen = false;
        }
        for (vm, kind) in wanted {
            let open = self
                .consoles
                .iter()
                .any(|c| c.vm.key() == vm.key() && c.kind == kind);
            let can = if kind == Kind::Display {
                vm.capabilities.vnc
            } else {
                vm.capabilities.tty
            };
            if !open && can && vm.running {
                self.open_console(vm, kind);
            }
        }
    }

    pub fn open_console(&mut self, vm: Vm, kind: Kind) {
        let id = self.id();
        let mut console = Console::new(id, vm, kind);
        if let (Some(handle), Some(client)) = (self.handle.clone(), &self.client) {
            let path = api::console_path(if kind == Kind::Display { "vnc" } else { "tty" }, &console.vm);
            let feed = console.feed.clone();
            let url = client.ws_url(&path);
            let token = client.token().map(str::to_string);
            console.out = Some(wire::connect(url, token, move |event| {
                let mut reply = Vec::new();
                let closed = match event {
                    wire::Event::Open if kind == Kind::Terminal => {
                        handle.update(move |s, _| s.on_console(id, |c| c.status = Status::Open));
                        None
                    }
                    wire::Event::Open => None,
                    wire::Event::Data(bytes) if kind == Kind::Terminal => {
                        handle.update(move |s, _| s.on_console(id, |c| c.term.feed(&bytes)));
                        None
                    }
                    wire::Event::Data(bytes) => {
                        let fed = feed.rfb.lock().unwrap_or_else(|e| e.into_inner()).feed(&bytes);
                        match fed {
                            Ok(r) => {
                                reply = r;
                                // One update can take many pictures. The next one waits for it.
                                if !feed.queued.swap(true, Ordering::AcqRel) {
                                    handle.update(move |s, _| {
                                        s.on_console(id, |c| {
                                            c.feed.queued.store(false, Ordering::Release);
                                            c.take_frame();
                                        })
                                    });
                                }
                                None
                            }
                            Err(e) => Some(e),
                        }
                    }
                    wire::Event::Closed(reason) => Some(reason),
                };
                if let Some(reason) = closed {
                    handle.update(move |s, _| {
                        s.on_console(id, |c| {
                            // The first reason is the real one.
                            if !matches!(c.status, Status::Closed(_)) {
                                c.status = Status::Closed(reason);
                                c.out = None;
                            }
                        });
                        if s.focused_console == Some(id) {
                            s.focused_console = None;
                        }
                    });
                }
                reply
            }));
        }
        self.consoles.push(console);
    }

    pub fn on_console(&mut self, id: u64, f: impl FnOnce(&mut Console)) {
        if let Some(c) = self.consoles.iter_mut().find(|c| c.id == id) {
            f(c);
        }
    }

    pub fn reconnect(&mut self, id: u64) {
        if let Some(i) = self.consoles.iter().position(|c| c.id == id) {
            let old = self.consoles.remove(i);
            let vm = self.vm(&old.vm.key()).cloned().unwrap_or(old.vm);
            self.open_console(vm, old.kind);
        }
    }

    pub fn focused(&mut self) -> Option<&mut Console> {
        let id = self.focused_console?;
        self.consoles.iter_mut().find(|c| c.id == id)
    }

    /// A console got or lost the keyboard.
    pub fn console_focus(&mut self, id: u64, on: bool) {
        if on {
            self.focused_console = Some(id);
        } else if self.focused_console == Some(id) {
            self.on_console(id, Console::release);
            self.focused_console = None;
        }
    }
}

/// A Kubernetes quantity such as `4Gi` in bytes, for sorting.
pub fn quantity(s: &str) -> f64 {
    let split = s
        .find(|c: char| !c.is_ascii_digit() && c != '.')
        .unwrap_or(s.len());
    let n: f64 = s[..split].parse().unwrap_or(0.0);
    let scale = match s[split..].trim() {
        "Ki" => 1024f64,
        "Mi" | "MiB" => 1024f64.powi(2),
        "Gi" | "GiB" => 1024f64.powi(3),
        "Ti" | "TiB" => 1024f64.powi(4),
        "k" | "K" | "KB" => 1e3,
        "M" | "MB" => 1e6,
        "G" | "GB" => 1e9,
        "T" | "TB" => 1e12,
        _ => 1.0,
    };
    n * scale
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn quantities_compare_across_units() {
        assert!(quantity("512Mi") < quantity("4Gi"));
        assert!(quantity("4G") < quantity("4Gi"));
        assert_eq!(quantity(""), 0.0);
    }

    #[test]
    fn a_guest_that_is_gone_leaves_the_selection() {
        let mut s = State::new(None, Config::default());
        let vm = |n: &str| Vm {
            name: n.into(),
            ..Vm::default()
        };
        s.fleet.vms = vec![vm("a"), vm("b")];
        s.vm_table.select(vm("a").key());
        s.arrange();
        assert_eq!(s.vm_table.selected_len(), 1);
        s.fleet.vms.remove(0);
        s.arrange();
        assert_eq!(s.vm_table.selected_len(), 0);
        assert_eq!(s.vm_rows.len(), 1);
    }
}

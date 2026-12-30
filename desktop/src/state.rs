//! Everything the client knows, and how it changes.
//!
//! Requests run on their own thread. Their results come back as an update to
//! [`State`] on the interface's thread, through [`State::job`].

use crate::api::{self, Client, Result as ApiResult};
use crate::config::{self, Config, Remote};
use crate::console::{Console, Kind, Status};
use crate::form::Form;
use crate::idle;
use crate::input::Release;
use crate::model::*;
use crate::moved;
use crate::rdp;
use crate::widgets::{Dash, Data};
use crate::wire;
use rune::{AppHandle, PointerPress, TextEdit};
use rune_kit::{PaneState, SortDir, TableState};
use serde::de::DeserializeOwned;
use serde_json::Value;
use std::collections::{HashMap, HashSet};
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
    Topology,
    Namespace(String),
    /// A page that a plugin declares: the plugin and the item.
    Plugin(String, String),
}

/// What a context menu is about, besides guests.
#[derive(Clone, Debug, PartialEq)]
pub enum Target {
    Ct(String),
    Node(String),
    Namespace(String),
    Pool(String),
    /// Guests that are in no pool.
    NoPool,
    Volume(DataVolume),
    Image(String),
    Host(String),
    Desktop(String),
    VdiPool(String),
}

/// A guest with a window of its own.
#[derive(Clone, Debug, PartialEq)]
pub struct GuestWindow {
    pub key: String,
    pub guest: String,
    pub kind: Kind,
}

/// The first window's key, as the toolkit names it.
pub const MAIN: &str = "main";

pub fn window_of(tx: &rune::Tx) -> String {
    tx.window_key().unwrap_or(MAIN).to_string()
}

pub const VM_TABS: [&str; 8] = [
    "Summary",
    "Console",
    "Terminal",
    "RDP",
    "Hardware",
    "Options",
    "Snapshots",
    "Definition",
];

/// The place of Remote Desktop in [`VM_TABS`]. Only some guests have this page.
pub const REMOTE_TAB: usize = 3;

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
    pub theme: Theme,
}

/// Facts about the open guest, container or node, each loaded on its own.
#[derive(Default)]
pub struct Detail {
    pub key: String,
    pub spec: Option<Value>,
    pub history: Vec<Sample>,
    pub guest: Option<Value>,
    /// The guest answers on its Remote Desktop port.
    pub rdp: Option<bool>,
    pub events: Vec<Value>,
    pub snapshots: Option<Vec<Snapshot>>,
    pub snap_schedule: SnapSchedule,
    pub power_schedule: PowerSchedule,
    pub error: Option<String>,
}

/// Lists that belong to one screen.
#[derive(Default)]
pub struct Lists {
    pub presets: Presets,
    pub checks: Option<Vec<Check>>,
    pub images: Vec<Image>,
    pub volumes: Vec<DataVolume>,
    pub sources: Vec<Value>,
    pub plugins: Vec<Value>,
    pub plugin_uis: Vec<PluginUi>,
    pub vdi_pools: Option<Vec<VdiPool>>,
    pub desktops: Vec<VdiDesktop>,
    pub error: Option<String>,
}

/// A person who asked a pool for a desktop.
pub struct Taking {
    /// Tells a late answer from one that still counts.
    pub ticket: u64,
    pub pool: String,
    pub name: String,
    /// What the pool says while it makes one for them.
    pub says: Option<String>,
}

pub struct State {
    pub handle: Option<AppHandle<State>>,
    pub config: Config,
    pub client: Option<Client>,
    /// Goes up at each connect and disconnect, so a late answer is dropped.
    epoch: u64,
    next_id: u64,
    pub taking: Option<Taking>,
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
    /// The guest table shows templates instead of guests.
    pub templates: bool,
    /// Filters the tree in the sidebar.
    pub tree_filter: TextEdit,
    /// Sections of the tree that a person closed.
    pub closed: HashSet<String>,
    /// The guests that the table shows, filtered and in order.
    pub vm_rows: Vec<Vm>,
    pub vm_table: TableState,
    /// Guests that a person picked in the tree with Ctrl. The table keeps its own.
    pub picked: Vec<String>,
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
    pub target: Option<(Target, PointerPress)>,
    pub more: bool,
    pub palette: Option<TextEdit>,
    pub palette_at: usize,
    pub notices: Vec<Notice>,
    pub watches: Vec<Watch>,
    /// The task whose whole message shows.
    pub open_task: Option<String>,
    /// The events of the guest that the dock shows, and which guest that is.
    pub dock_events: (String, Vec<Value>),
    pub shortcuts: bool,
    /// The last key was `g`, so the next one names a page.
    pub after_g: bool,
    /// The columns or the saved views of the guest table are open.
    pub table_menu: Option<&'static str>,

    /// What the widgets asked for, by path.
    pub data: HashMap<String, Result<Data, String>>,
    pub dash: Dash,

    pub consoles: Vec<Console>,
    pub windows: Vec<GuestWindow>,
    pub window_handles: HashMap<String, rune::WindowHandle>,
    /// The window that a person used last. Dialogs and messages show there.
    pub active: String,
    /// The windows that show a console in full screen.
    pub full_screen: HashSet<String>,
    /// Where and when the full-screen hint started to show.
    pub hint_since: Option<(String, Instant)>,
    /// The chart and the point under the pointer.
    pub chart_hover: Option<(String, usize)>,
    /// The console whose menu of keys to send is open.
    pub keys_menu: Option<u64>,
    /// Where a person moved the open dialog to.
    pub dialog_at: [f32; 2],
    /// Takes edits for a dialog that has just closed.
    pub scratch: TextEdit,
}

impl State {
    pub fn new(handle: Option<AppHandle<State>>, config: Config) -> Self {
        let mut sidebar = PaneState::new(config.sidebar_width).range(200.0, 420.0);
        sidebar.set_open(!config.sidebar_hidden);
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
            taking: None,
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
            templates: false,
            tree_filter: TextEdit::new(""),
            closed: HashSet::new(),
            vm_rows: Vec::new(),
            vm_table: TableState::new().key("guests").multi_select(true),
            picked: Vec::new(),
            ct_rows: Vec::new(),
            ct_table: TableState::new().key("containers").multi_select(true),
            sidebar,
            vm_tab: 0,
            detail: Detail::default(),
            lists: Lists::default(),
            form: None,
            open_select: None,
            menu: None,
            target: None,
            more: false,
            palette: None,
            palette_at: 0,
            notices: Vec::new(),
            watches: Vec::new(),
            open_task: None,
            dock_events: Default::default(),
            shortcuts: false,
            after_g: false,
            table_menu: None,
            data: HashMap::new(),
            dash: Dash::default(),
            consoles: Vec::new(),
            windows: Vec::new(),
            window_handles: HashMap::new(),
            active: MAIN.into(),
            full_screen: HashSet::new(),
            hint_since: None,
            chart_hover: None,
            keys_menu: None,
            dialog_at: [0.0; 2],
            scratch: TextEdit::new(""),
        }
    }

    /// Uses the settings that a widget of the toolkit holds itself.
    pub fn apply_config(&mut self) {
        self.sidebar.set_open(!self.config.sidebar_hidden);
        self.sidebar.set_width(self.config.sidebar_width);
        for (id, _) in crate::ui::COLUMNS {
            let hidden = self.config.hidden_columns.iter().any(|c| c == id);
            self.vm_table.set_column_hidden(*id, hidden);
        }
        let keys = Release::named(&self.config.release);
        for c in &mut self.consoles {
            c.keyboard.release_with(keys);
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
        self.taking = None;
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
                        s.config.signed_in = true;
                        s.save_config();
                        if let Some(e) = stored {
                            s.notify(Tone::Bad, "The token was not saved", e);
                        }
                        (s.client, s.who, s.caps, s.contexts) = (Some(client), who, caps, contexts);
                        s.apply_config();
                        s.fetch::<PluginUis>("/api/plugins/ui", |s, r| {
                            s.lists.plugin_uis = r.unwrap_or_default().plugins;
                            // A dashboard can hold widgets of a plugin.
                            s.load();
                        });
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
        // To disconnect also means: do not connect again at the next start.
        self.config.signed_in = false;
        self.save_config();
        let (handle, config) = (self.handle.take(), self.config.clone());
        let windows = std::mem::take(&mut self.windows);
        *self = Self {
            epoch: self.epoch,
            next_id: self.next_id,
            windows,
            ..Self::new(handle, config)
        };
    }

    /// Connects to the server of the last time, if that is what the settings
    /// say. If it fails, the first page says why.
    pub fn start(&mut self) {
        if self.config.auto_connect && self.config.signed_in {
            self.sign_in();
        }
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
                    let theme = t.spawn(|| c.get::<Theme>("/api/theme"));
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
                        theme: theme.join().ok().and_then(Result::ok).unwrap_or_default(),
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
        self.keep_sidebar();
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
            .filter(|v| v.is_template == self.templates && v.matches(&filter))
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
                "namespace" => a.namespace.cmp(&b.namespace),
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
        let picked = self.selection();
        let keep: Vec<String> = picked.iter().filter(|k| self.vm(k).is_some()).cloned().collect();
        if keep.len() != picked.len() {
            self.clear_selection();
            match keep.as_slice() {
                [one] => self.vm_table.select(one.clone()),
                _ => self.picked = keep,
            }
        }
    }

    /// A menu or a list of choices is open, and the letters are for it.
    pub fn menu_open(&self) -> bool {
        self.open_select.is_some()
            || self.more
            || self.table_menu.is_some()
            || self.keys_menu.is_some()
            || self.dash.menu.is_some()
            || self.dash.gallery.is_some()
    }

    /// The guests that are selected, in the tree or in the table.
    pub fn selection(&self) -> Vec<String> {
        if self.picked.is_empty() {
            self.vm_table.selected().map(str::to_string).collect()
        } else {
            self.picked.clone()
        }
    }

    /// The selection if this guest is in it, or else only this guest.
    pub fn with_selection(&self, key: &str) -> Vec<String> {
        let keys = self.selection();
        if keys.iter().any(|k| k == key) {
            keys
        } else {
            vec![key.into()]
        }
    }

    /// Adds a guest to the selection, or takes it out.
    pub fn toggle_guest(&mut self, key: &str) {
        self.picked = self.selection();
        if self.picked.iter().any(|k| k == key) {
            self.picked.retain(|k| k != key);
        } else {
            self.picked.push(key.into());
        }
        self.vm_table.reset_selection();
    }

    pub fn clear_selection(&mut self) {
        self.picked.clear();
        self.vm_table.reset_selection();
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
            self.dash.leave();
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
            self.dash.leave();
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
        self.chart_hover = None;
        (self.more, self.keys_menu, self.open_select) = (false, None, None);
        (self.table_menu, self.target) = (None, None);
        self.keep_consoles();
        self.load();
    }

    /// Loads what the open page needs besides the fleet.
    pub fn load(&mut self) {
        if self.config.dock == "events" {
            self.load_dock_events();
        }
        if self.config.tree == "storage" && self.screen != Screen::Storage {
            self.load_storage();
        }
        let screen = self.screen.clone();
        match screen {
            Screen::Overview | Screen::Node(_) => {
                for path in self.widget_paths() {
                    self.load_data(path);
                }
            }
            Screen::Plugin(plugin, id) => self.load_data(crate::widgets::plugin_path(&plugin, &id)),
            Screen::Doctor => self.load_checks(),
            Screen::Vm(k) => self.load_vm(&k),
            Screen::Storage => self.load_storage(),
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

    pub fn load_storage(&mut self) {
        self.list("/api/images", |l, v| l.images = v);
        self.list("/api/datavolumes", |l, v| l.volumes = v);
        self.list("/api/sources", |l, v| l.sources = v);
    }

    /// Loads what a widget shows. An error keeps the last good answer.
    pub fn load_data(&mut self, path: String) {
        let at = path.clone();
        self.fetch::<Value>(path, move |s, r| {
            let read = r
                .map_err(|e| e.message)
                .and_then(|v| Data::read(&at, v).ok_or("The server sent something unknown.".into()));
            match (read, s.data.get(&at)) {
                (Err(_), Some(Ok(_))) => {}
                (read, _) => {
                    s.data.insert(at, read);
                }
            }
        });
    }

    /// The guest that the dock's events are about: the one on the page, or the
    /// one that is selected.
    pub fn dock_guest(&self) -> Option<&Vm> {
        self.open_vm().or_else(|| {
            let picked = self.selection();
            picked
                .first()
                .filter(|_| picked.len() == 1)
                .and_then(|k| self.vm(k))
        })
    }

    pub fn load_dock_events(&mut self) {
        let vm = self.dock_guest().filter(|v| v.is_kubevirt()).cloned();
        let key = vm.as_ref().map(Vm::key).unwrap_or_default();
        if self.dock_events.0 != key {
            self.dock_events = (key.clone(), Vec::new());
        }
        if let Some(vm) = vm {
            self.fetch::<Option<Vec<Value>>>(api::vm_path(&vm, "/events"), move |s, r| {
                if s.dock_events.0 == key {
                    s.dock_events.1 = r.ok().flatten().unwrap_or_default();
                }
            });
        }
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
                if vm.capabilities.rdp && vm.running {
                    self.load_detail(path("/rdp"), |d, v: Value| d.rdp = v["open"].as_bool());
                }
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
        self.target = None;
        self.dialog_at = [0.0; 2];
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

    /// The consoles that the open pages show, each with its window.
    fn wanted_consoles(&self) -> Vec<(Vm, Kind, String)> {
        let mut want: Vec<(Vm, Kind, String)> = self
            .windows
            .iter()
            .filter_map(|w| Some((self.vm(&w.guest)?.clone(), w.kind, w.key.clone())))
            .collect();
        let page: Vec<(Vm, Kind)> = match &self.screen {
            Screen::Vm(k) => {
                let kind = match VM_TABS[self.vm_tab] {
                    "Console" => Some(Kind::Display),
                    "Terminal" => Some(Kind::Terminal),
                    "RDP" => Some(Kind::Remote),
                    _ => None,
                };
                kind.zip(self.vm(k))
                    .map(|(kind, v)| (v.clone(), kind))
                    .into_iter()
                    .collect()
            }
            Screen::Ct(k) if self.vm_tab == 1 => self
                .ct(k)
                .map(|c| (c.as_guest(), Kind::Terminal))
                .into_iter()
                .collect(),
            Screen::Multiview => self.wall().into_iter().map(|v| (v, Kind::Display)).collect(),
            _ => Vec::new(),
        };
        // A guest whose console has its own window does not connect twice.
        for (vm, kind) in page {
            if !want.iter().any(|w| w.0.key() == vm.key() && w.1 == kind) {
                want.push((vm, kind, MAIN.into()));
            }
        }
        want
    }

    /// The guests of Multiview, in the order that a person gave them.
    pub fn wall(&self) -> Vec<Vm> {
        let mut vms: Vec<Vm> = self
            .fleet
            .vms
            .iter()
            .filter(|v| v.running && v.capabilities.vnc && !v.is_paused())
            .cloned()
            .collect();
        let order = &self.config.wall_order;
        vms.sort_by_key(|v| {
            let key = v.key();
            order.iter().position(|k| *k == key).unwrap_or(order.len())
        });
        vms.truncate(9);
        vms
    }

    /// Opens the consoles that the pages show and closes the others.
    pub fn keep_consoles(&mut self) {
        let wanted = self.wanted_consoles();
        self.consoles.retain_mut(|c| {
            let place = wanted
                .iter()
                .find(|(v, kind, _)| v.key() == c.vm.key() && *kind == c.kind);
            let Some((_, _, window)) = place else { return false };
            if c.window != *window {
                // The connection stays. Only the place where it shows changes.
                c.release();
                c.focused = false;
                c.window.clone_from(window);
            }
            true
        });
        let shown: HashSet<&String> = self.consoles.iter().map(|c| &c.window).collect();
        self.full_screen.retain(|w| shown.contains(w));
        for (vm, kind, window) in wanted {
            let open = self
                .consoles
                .iter()
                .any(|c| c.vm.key() == vm.key() && c.kind == kind);
            if !open && kind.offered(&vm) && vm.running {
                self.open_console(vm, kind, window);
            }
        }
    }

    pub fn open_console(&mut self, vm: Vm, kind: Kind, window: String) {
        let id = self.id();
        let mut console = Console::new(id, vm, kind);
        console.window = window;
        console
            .keyboard
            .release_with(Release::named(&self.config.release));
        console.actual_size = self.config.display == "actual";
        console.resize_at_start = self.config.display == "resize";
        console.follow = console.resize_at_start;
        if kind == Kind::Remote {
            // Nothing connects before a person gives a name and a password.
            console.status = Status::SignIn(None);
        } else if kind.integrated(&console.vm) {
            console.login = Some(rdp::Login {
                sound: true,
                ..Default::default()
            });
            self.consoles.push(console);
            self.ask_idle(id, Duration::ZERO);
            return self.start_remote(id);
        } else if let (Some(handle), Some(client)) = (self.handle.clone(), &self.client) {
            let path = api::console_path(kind.path(), &console.vm);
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
                            c.focused = false;
                        });
                        s.idle_ended(id);
                    });
                }
                reply
            }));
        }
        self.consoles.push(console);
        self.ask_idle(id, Duration::ZERO);
    }

    // ── Remote Desktop ──────────────────────────────────────────

    /// The guest's place in [`Config::remote`]. Two servers can have guests with one name.
    fn remote_key(&self, vm: &Vm) -> String {
        let server = self.client.as_ref().map_or(&*self.config.server, |c| c.base());
        format!("{server}|{}", vm.key())
    }

    pub fn remote_memory(&self, vm: &Vm) -> Remote {
        self.config
            .remote
            .get(&self.remote_key(vm))
            .cloned()
            .unwrap_or_default()
    }

    /// Signs in with the name and the password that the console holds.
    pub fn start_remote(&mut self, id: u64) {
        let Some(c) = self.consoles.iter().find(|c| c.id == id) else {
            return;
        };
        let Some(login) = c.login.clone() else { return };
        let certificate = self.remote_memory(&c.vm).certificate;
        let connect = self
            .handle
            .clone()
            .zip(self.client.as_ref())
            .map(|(handle, client)| {
                let size = |v: f32, or: f32, max: f32| if v > 0.0 { v.clamp(200.0, max) } else { or };
                let target = rdp::Target {
                    url: client.ws_url(&api::console_path(Kind::Remote.path(), &c.vm)),
                    token: client.token().map(str::to_string),
                    guest: c.vm.name.clone(),
                    login,
                    integrated: c.kind.integrated(&c.vm),
                    card: None,
                    trusted: Some(certificate).filter(|c| !c.is_empty()),
                    // The protocol takes even widths only.
                    size: (
                        size(c.area.0, 1280.0, 7680.0) as u16 & !1,
                        size(c.area.1, 800.0, 4320.0) as u16,
                    ),
                };
                let feed = c.feed.clone();
                rdp::connect(target, move |event| {
                    match event {
                        rdp::Event::Open => {
                            feed.rfb().open_as_picture();
                            handle.update(move |s, _| s.remote_open(id));
                        }
                        rdp::Event::CanResize => feed.rfb().can_resize = true,
                        rdp::Event::CanPaste => feed.rfb().can_paste = true,
                        rdp::Event::Copied(c) => feed.rfb().copied = Some(c),
                        rdp::Event::Picture(image, rects) => rdp::copy(&mut feed.rfb().screen, image, rects)?,
                        rdp::Event::Ended(end) => {
                            handle.update(move |s, _| s.remote_ended(id, end));
                            return Ok(());
                        }
                    }
                    if !feed.queued.swap(true, Ordering::AcqRel) {
                        handle.update(move |s, _| {
                            s.on_console(id, |c| {
                                c.feed.queued.store(false, Ordering::Release);
                                c.take_frame();
                            })
                        });
                    }
                    Ok(())
                })
            });
        self.on_console(id, |c| {
            c.status = Status::Connecting;
            c.out = connect;
        });
    }

    /// Puts files into a guest, one after the other.
    pub fn send_files(&mut self, id: u64, files: Vec<std::path::PathBuf>) {
        let Some(c) = self.consoles.iter().find(|c| c.id == id) else {
            return;
        };
        let vm = c.vm.clone();
        if api::guest_file_path(&vm, "").is_none() {
            // K3: say so, because nothing else shows it.
            return self.notify(
                Tone::Info,
                "This guest does not take files here",
                "To give a guest a disk image, drop it on Storage and images.",
            );
        }
        let name = vm.name.clone();
        let what = match files.len() {
            1 => "a file".into(),
            n => format!("{n} files"),
        };
        self.notify(Tone::Info, format!("Sending {what} to {name}"), "");
        self.job(
            move |c| {
                files.iter().try_for_each(|f| {
                    let name = f.file_name().unwrap_or_default().to_string_lossy();
                    let to = api::guest_file_path(&vm, &name).unwrap_or_default();
                    if !f.is_file() {
                        return Err(format!("{name} is not a file. Send an archive of it."));
                    }
                    let sent = c.upload(&to, f);
                    sent.map(drop).map_err(|e| format!("{name}: {}", e.message))
                })
            },
            move |s, answer| match answer {
                Ok(()) => s.notify(
                    Tone::Good,
                    format!("{name} got {what}"),
                    "Look in Downloads first.",
                ),
                Err(e) => s.notify(Tone::Bad, "A file did not arrive", e),
            },
        );
    }

    /// The guest let the person in, so the password is not needed any more.
    pub fn remote_open(&mut self, id: u64) {
        let Some(c) = self.consoles.iter_mut().find(|c| c.id == id) else {
            return;
        };
        c.status = Status::Open;
        let login = c.login.take().unwrap_or_default();
        if c.kind.integrated(&c.vm) {
            return self.ask_pod(id);
        }
        let vm = c.vm.clone();
        let key = self.remote_key(&vm);
        let r = self.config.remote.entry(key).or_default();
        (r.user, r.silent, r.keyboard) = (login.user, !login.sound, login.keyboard);
        self.save_config();
    }

    pub fn remote_ended(&mut self, id: u64, end: rdp::End) {
        let Some(c) = self.consoles.iter().find(|c| c.id == id) else {
            return;
        };
        let changed = !self.remote_memory(&c.vm).certificate.is_empty();
        let mut closed = false;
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

    /// Notes where the integrated display of an open session is.
    fn ask_pod(&mut self, id: u64) {
        let Some(c) = self.consoles.iter().find(|c| c.id == id) else {
            return;
        };
        let path = api::vm_path(&c.vm, "/rdp");
        self.job(
            move |client| client.get::<Value>(&path),
            move |s, answer| {
                let pod = answer.ok().and_then(|v| moved::pod(&v));
                // An answer after the end can name the new pod already.
                s.on_console(id, |c| {
                    if c.status == Status::Open {
                        c.pod = pod;
                    }
                });
            },
        );
    }

    fn ask_moved(&mut self, id: u64, attempt: u32) {
        // Without a window a job runs at once, and would wait here.
        if self.handle.is_some() {
            self.after(moved::delay(attempt), move |s| s.send_moved(id, attempt));
        }
    }

    /// Asks where the display of an ended session is now, and connects again if
    /// it moved. A console that a person closed or connected again is gone.
    pub fn send_moved(&mut self, id: u64, attempt: u32) {
        let Some(c) = self.consoles.iter().find(|c| c.id == id && c.awaits_move) else {
            return;
        };
        let path = api::vm_path(&c.vm, "/rdp");
        self.job(
            move |client| client.get::<Value>(&path),
            move |s, answer| {
                let Some(c) = s.consoles.iter_mut().find(|c| c.id == id && c.awaits_move) else {
                    return;
                };
                let now = answer.ok().and_then(|v| moved::pod(&v));
                match moved::next(c.pod.as_deref().unwrap_or_default(), now.as_deref(), attempt) {
                    moved::Next::Reconnect => s.reconnect(id),
                    moved::Next::Ask(attempt) => s.ask_moved(id, attempt),
                    moved::Next::Stop => c.awaits_move = false,
                }
            },
        );
    }

    /// A person accepted the certificate on screen.
    pub fn accept_certificate(&mut self, id: u64) {
        let Some(c) = self.consoles.iter().find(|c| c.id == id) else {
            return;
        };
        let Status::Certificate { print, .. } = &c.status else {
            return;
        };
        let (key, print) = (self.remote_key(&c.vm), print.clone());
        self.config.remote.entry(key).or_default().certificate = print;
        self.save_config();
        self.start_remote(id);
    }

    pub fn on_console(&mut self, id: u64, f: impl FnOnce(&mut Console)) {
        if let Some(c) = self.consoles.iter_mut().find(|c| c.id == id) {
            f(c);
        }
    }

    /// Asks a guest that follows the window for its size, once that has settled.
    pub fn follow_later(&mut self, id: u64, change: u64) {
        match self.handle.clone() {
            Some(handle) => crate::console::after_settle(move || {
                handle.update(move |s, _| s.on_console(id, |c| c.settled(change)));
            }),
            None => self.on_console(id, |c| c.settled(change)),
        }
    }

    pub fn reconnect(&mut self, id: u64) {
        if let Some(i) = self.consoles.iter().position(|c| c.id == id) {
            let old = self.consoles.remove(i);
            let vm = self.vm(&old.vm.key()).cloned().unwrap_or(old.vm);
            self.open_console(vm, old.kind, old.window);
        }
    }

    /// The console that has the keyboard in one window.
    pub fn focused(&mut self, window: &str) -> Option<&mut Console> {
        self.consoles.iter_mut().find(|c| c.focused && c.window == window)
    }

    pub fn consoles_in(&self, window: &str) -> Vec<u64> {
        let here = self.consoles.iter().filter(|c| c.window == window);
        here.map(|c| c.id).collect()
    }

    /// A console got or lost the keyboard.
    pub fn console_focus(&mut self, id: u64, on: bool) {
        self.on_console(id, |c| {
            if !on {
                c.release();
            }
            c.focused = on;
        });
    }

    // ── A desktop that nobody uses ──────────────────────────────

    /// Asks the broker about the console after `wait`. An earlier question ends.
    fn ask_idle(&mut self, id: u64, wait: Duration) {
        let Some(c) = self.consoles.iter_mut().find(|c| c.id == id) else {
            return;
        };
        let turn = c.idle.turn();
        // Without a window a job runs at once, and would wait here.
        if self.handle.is_none() {
            return;
        }
        self.after(wait, move |s| s.send_idle(id, turn));
    }

    pub fn send_idle(&mut self, id: u64, turn: u64) {
        let Some(c) = self
            .consoles
            .iter_mut()
            .find(|c| c.id == id)
            .filter(|c| c.idle.is_turn(turn))
        else {
            return;
        };
        let (method, path) = (c.idle.method(), api::idle_path(&c.vm));
        let Some(path) = path else { return };
        self.job(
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
    }

    pub fn after(&mut self, wait: Duration, then: impl FnOnce(&mut State) + Send + 'static) {
        self.job(move |_| std::thread::sleep(wait), move |s, ()| then(s));
    }

    /// Draws the notice again each second, while there is one.
    fn count_down(&mut self, id: u64) {
        let Some(c) = self.consoles.iter_mut().find(|c| c.id == id) else {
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
    pub fn idle_ended(&mut self, id: u64) {
        let Some(c) = self.consoles.iter_mut().find(|c| c.id == id) else {
            return;
        };
        let (known, turn, path) = (c.idle.ended(), c.idle.turn(), api::idle_path(&c.vm));
        let Some(path) = path.filter(|_| known) else {
            return;
        };
        self.job(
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

    // ── Windows ─────────────────────────────────────────────────

    /// The guest's window, if it has one.
    pub fn window_for(&self, guest: &str) -> Option<&GuestWindow> {
        self.windows.iter().find(|w| w.guest == guest)
    }

    /// A window closed. Its console closes with it, or goes back to the page
    /// that shows the same guest.
    pub fn window_closed(&mut self, key: &str) {
        self.windows.retain(|w| w.key != key);
        self.window_handles.remove(key);
        self.full_screen.remove(key);
        if self.active == key {
            self.active = MAIN.into();
        }
        self.keep_consoles();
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

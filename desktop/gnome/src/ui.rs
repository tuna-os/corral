//! The window: the list of machines, and the pages of one machine.

use crate::console::{Console, Kind, Status};
use crate::display;
use crate::graph::graph;
use crate::hardware::{Hardware, bytes, gib, memory};
use crate::input::{ALT, CTRL, DELETE, f_key};
use crate::model::Vm;
use crate::state::{Ask, Corral, HERE, NewServer, Server, Tab, paste, status};
use adw::prelude::*;
use adw::style::COLLAPSE_WIDTH;
use adw::{Build, Raw, Shell};
use rune::{Color, El, SurfaceFit, col, el, row, text};

const ALL: &str = "all";
/// Before a server's id in the list: its Desktops page.
const DESKTOPS: &str = "vdi:";

/// In a window narrower than this, the pages of a machine move to the bottom.
const NARROW: f32 = 1080.0;

fn icon(
    key: &str,
    name: &str,
    label: &str,
    f: impl Fn(&mut Corral, &mut Event<'_>) + 'static,
) -> Button<Corral> {
    Button::icon(key, name, label).on_press(f)
}

fn end_card() -> Button<Corral> {
    Button::new("end-card", "Disconnect Smart Card")
        .style(ButtonStyle::Destructive)
        .on_press(|a: &mut Corral, ev| {
            a.end_card();
            // The sign-in that follows is on the page, not in full screen.
            display::full_screen(a, false, ev.tx);
        })
}

impl App for Corral {
    fn view(&self, cx: &ViewCx) -> Window<Self> {
        let window = match &self.console {
            Some(c) if self.full_screen => Window::custom(FullScreen::new(self, c, cx)),
            _ => {
                let page = match (&self.selected, self.vm()) {
                    (Some((server, _)), Some(vm)) => self.machine(server, vm, cx),
                    _ => match &self.desktops_of {
                        Some(server) => match &self.container {
                            Some(ct) => self.container_page(server, ct, cx),
                            None => self.desktops_page(server),
                        },
                        None => self.overview(cx),
                    },
                };
                // Back in a narrow window leaves the machine, not only hides it.
                let page = if self.selected.is_some() && cx.width < COLLAPSE_WIDTH {
                    page.back(|a: &mut Self, ev| {
                        ev.show_content(false);
                        a.select(None);
                    })
                } else {
                    page
                };
                let page = match &self.toast {
                    Some((words, _)) => page.top_bar(Toast(words.clone())),
                    None => page,
                };
                Window::new(page).sidebar(self.sidebar(cx))
            }
        };
        self.asks(window)
    }

    fn key(&mut self, key: &rune::KeyEvent, ev: &mut Event<'_>) -> bool {
        if self.ask.is_some() {
            return false;
        }
        if key.is_command('n') {
            self.ask_create(HERE);
        } else if key.is_command('?') || (key.mods.ctrl && key.key == rune::Key::Text("?".into())) {
            self.ask = Some(Ask::Shortcuts);
        } else if key.is_command('w') || key.is_command('q') {
            // The same question as for the window's own button.
            if self.may_close() {
                ev.close();
            }
        } else if key.key == rune::Key::Function(11) && self.console.is_some() {
            display::full_screen(self, !self.full_screen, ev.tx);
        } else {
            return false;
        }
        true
    }
}

impl Corral {
    /// False if machines here would end with the window. It asks then.
    pub fn may_close(&mut self) -> bool {
        // Outside a sandbox the machines go on without the app.
        let ends = std::path::Path::new("/.flatpak-info").exists() && !self.running_here().is_empty();
        if ends {
            self.ask = Some(Ask::Quit);
        }
        !ends
    }

    // ── The list ────────────────────────────────────────────────

    fn sidebar(&self, cx: &ViewCx) -> Sidebar<Self> {
        let menu = Menu::new()
            .item("New Machine…", |a: &mut Self, _| a.ask_create(HERE))
            .item("Add Server…", |a: &mut Self, _| {
                a.ask = Some(Ask::Server(NewServer::default()))
            })
            .section()
            .check_item("Last Used First", self.config.recent_first, |a: &mut Self, _| {
                a.recent_first(!a.config.recent_first)
            })
            .section()
            .item("Keyboard Shortcuts", |a: &mut Self, _| {
                a.ask = Some(Ask::Shortcuts)
            })
            .item("About Corral", |a: &mut Self, _| a.ask = Some(Ask::About));
        let wanted = cx.search.to_lowercase();
        let mut sidebar = Sidebar::new("Corral")
            .header_end(MenuButton::icon(
                "main-menu",
                "open-menu-symbolic",
                "Main Menu",
                menu,
            ))
            .searchable()
            .row_height(50.0)
            .section(
                wanted
                    .is_empty()
                    .then(|| SidebarItem::new(ALL, "All Machines").icon("view-grid-symbolic"))
                    .into_iter()
                    .chain(
                        self.servers
                            .iter()
                            .filter(|s| wanted.is_empty() && s.vdi.is_some())
                            .map(|s| {
                                SidebarItem::new(format!("{DESKTOPS}{}", s.id), "Desktops")
                                    .icon("computer-symbolic")
                                    .subtitle(&s.name)
                            }),
                    ),
            );
        for s in &self.servers {
            let shown = s.vms.iter().filter(|v| v.matches(&wanted));
            sidebar = sidebar.section(shown.map(|v| {
                let place = if s.id == HERE { "This Computer" } else { &s.name };
                SidebarItem::new(id_of(s, v), &v.name)
                    .icon(if s.id == HERE {
                        "computer-symbolic"
                    } else {
                        "network-server-symbolic"
                    })
                    .subtitle(format!("{} · {place}", status(v, v.is_paused())))
            }));
        }
        let desktops = self.desktops_of.as_ref().map(|s| format!("{DESKTOPS}{s}"));
        let selected = self.selected.as_ref().map(|(s, k)| format!("{s}\n{k}"));
        let selected = selected.or(desktops);
        sidebar
            .selected(selected.unwrap_or_else(|| ALL.into()))
            .on_select(|a: &mut Self, id, _| match id.strip_prefix(DESKTOPS) {
                Some(server) => a.show_desktops(server),
                None => a.select(id.split_once('\n').map(|(s, k)| (s.into(), k.into()))),
            })
    }

    fn overview(&self, cx: &ViewCx) -> Page<Self> {
        let new = icon("new", "list-add-symbolic", "New Machine", |a, _| {
            a.ask_create(HERE)
        });
        let here = self.server(HERE);
        let empty = self.servers.len() == 1 && here.is_some_and(|s| s.vms.is_empty() && s.error.is_none());
        if empty {
            let page = if here.is_some_and(|s| s.loaded) {
                StatusPage::new("computer-symbolic", "No Machines Yet")
                    .description("Make a virtual machine on this computer. To see those of a Corral server, choose Add Server in the menu.")
                    .button(
                        Button::new("first", "New Machine")
                            .style(ButtonStyle::Suggested)
                            .pill()
                            .on_press(|a: &mut Self, _| a.ask_create(HERE)),
                    )
            } else {
                StatusPage::new("computer-symbolic", "Starting…")
            };
            return Page::status("Machines", page).header_start(new);
        }
        let mut all = vbox(24.0).margin(24.0, 24.0);
        for s in &self.servers {
            all = all.child(self.section(s, cx));
        }
        Page::content("Machines", all).header_start(new)
    }

    /// One server and its machines.
    fn section(&self, s: &Server, cx: &ViewCx) -> impl Widget<Self> + use<> {
        let id = s.id.clone();
        let add = s.id.clone();
        let mut title = hbox(6.0).child(Label::new(&s.name).style(LabelStyle::Title4));
        if s.id == HERE {
            title = title.child(icon(
                "add-here",
                "list-add-symbolic",
                "New Machine Here",
                move |a, _| a.ask_create(&add),
            ));
        } else {
            let menu = Menu::new()
                .item("New Machine…", move |a: &mut Self, _| a.ask_create(&add))
                .item("Edit Server…", {
                    let id = id.clone();
                    move |a: &mut Self, _| {
                        if let Some(s) = a.server(&id) {
                            a.ask = Some(Ask::Server(NewServer {
                                old: Some(id.clone()),
                                name: s.name.clone(),
                                url: id.clone(),
                                token: String::new(),
                            }));
                        }
                    }
                })
                .section()
                .item("Remove Server…", {
                    let id = id.clone();
                    move |a: &mut Self, _| a.ask = Some(Ask::ForgetServer(id.clone()))
                });
            title = title.child(MenuButton::icon(
                format!("server-{id}"),
                "view-more-symbolic",
                format!("Menu of {}", s.name),
                menu,
            ));
        }
        let mut section = vbox(12.0).child(title);
        if let Some(e) = &s.error {
            let retry = Button::new(format!("retry-{id}"), "Try Again").on_press(move |a: &mut Self, _| {
                if id == HERE && a.server(HERE).is_some_and(|s| s.client.is_none()) {
                    a.start_engine();
                } else {
                    a.refresh(&id);
                }
            });
            let warning = hbox(12.0).child(Image::new("dialog-warning-symbolic"));
            return section.child(warning.child(Label::new(e)).child(retry));
        }
        if s.vms.is_empty() {
            let words = if s.loaded { "No machines" } else { "Connecting…" };
            return section.child(Label::new(words).dimmed());
        }
        let cards = s.vms.iter().map(|v| Raw(self.card(s, v, cx)));
        section = section.child(wrap_box(18.0).children(cards));
        section
    }

    /// One machine, with a picture of its screen, as in Boxes.
    fn card(&self, s: &Server, vm: &Vm, cx: &ViewCx) -> El {
        let style = &cx.style;
        let id = id_of(s, vm);
        let picture = self.pictures.get(&vm.name).filter(|_| s.id == HERE && vm.running);
        let mut screen = row().w_full().h(124.0).center();
        screen = screen.fill(if vm.running {
            Color::BLACK
        } else {
            style.tint(0.06)
        });
        screen = match picture {
            Some(p) => screen.child(el().w_full().h_full().pixels_fit(p, SurfaceFit::Fit)),
            None => {
                let ink = if vm.running {
                    Color::WHITE.alpha(0.6)
                } else {
                    style.dimmed()
                };
                let name = if vm.running {
                    "video-display-symbolic"
                } else {
                    "system-shutdown-symbolic"
                };
                screen.child(adw::icon::symbolic(name, 32.0, ink))
            }
        };
        let state = status(vm, vm.is_paused());
        let ink = if vm.running { style.success } else { style.dimmed() };
        let words = col()
            .w_full()
            .px(12.0)
            .py(10.0)
            .gap(3.0)
            .child(
                text(vm.name.clone())
                    .font(style.heading())
                    .color(style.fg)
                    .truncate(),
            )
            .child(text(state.clone()).font(style.smaller()).color(ink).truncate());
        style
            .card(col().w(220.0).clip_rounded(12.0))
            .key(format!("card-{id}"))
            .role("button")
            .label(format!("{}, {state}", vm.name))
            .focusable(true)
            .hover(style.tint(0.04))
            .press(style.tint(0.1))
            .on_press(move |s: &mut Shell<Self>, tx: &mut rune::Tx| {
                let at = id.split_once('\n').map(|(s, k)| (s.to_string(), k.to_string()));
                s.act(tx, |a, _| a.select(at));
            })
            .child(screen)
            .child(words)
    }

    // ── One machine ─────────────────────────────────────────────

    /// The pages that this machine has.
    fn tabs(&self, vm: &Vm) -> Vec<(Tab, &'static str, &'static str, &'static str)> {
        let mut all = vec![
            (Tab::Console, "console", "Console", "video-display-symbolic"),
            (Tab::Usage, "usage", "Usage", "power-profile-performance-symbolic"),
        ];
        if self.is_here() || vm.is_kubevirt() {
            all.push((
                Tab::Hardware,
                "hardware",
                "Hardware",
                "applications-engineering-symbolic",
            ));
        }
        if vm.capabilities.snapshots {
            all.push((
                Tab::Snapshots,
                "snapshots",
                "Snapshots",
                "document-open-recent-symbolic",
            ));
        }
        if self.is_here() {
            all.push((Tab::Logs, "logs", "Logs", "text-x-generic-symbolic"));
        }
        all
    }

    fn machine(&self, server: &str, vm: &Vm, cx: &ViewCx) -> Page<Self> {
        let tabs = self.tabs(vm);
        // Another machine may not have the page that was open.
        let tab = tabs
            .iter()
            .find(|t| t.0 == self.tab)
            .map_or(Tab::Console, |t| t.0);
        let page = match tab {
            Tab::Console => self.console_page(vm, cx),
            Tab::Usage => Page::content(&vm.name, self.usage(vm, cx)),
            Tab::Hardware if self.is_here() => self.hardware(vm),
            Tab::Hardware => self.remote_hardware(vm),
            Tab::Snapshots => self.snapshots(vm),
            Tab::Logs => self.logs(vm),
        };
        let active = tabs.iter().find(|t| t.0 == tab).map_or("", |t| t.1);
        let views = tabs.iter().map(|t| adw::View::new(t.1, t.2).icon(t.3));
        let switcher = ViewSwitcher::new(views, active).on_select(|a: &mut Self, id, _| {
            a.show(match id.as_str() {
                "usage" => Tab::Usage,
                "hardware" => Tab::Hardware,
                "snapshots" => Tab::Snapshots,
                "logs" => Tab::Logs,
                _ => Tab::Console,
            });
        });
        let place = self.server(server).map_or("", |s| &s.name);
        let page = page.title(&vm.name).subtitle(place);
        let page = if cx.width < NARROW {
            page.bottom_bar(switcher.narrow())
        } else {
            page.title_widget(switcher)
        };
        self.power_buttons(vm, page).header_end(self.machine_menu(vm))
    }

    fn power_buttons(&self, vm: &Vm, page: Page<Self>) -> Page<Self> {
        let paused = self.is_paused(vm);
        if paused {
            return page.header_start(icon(
                "resume",
                "media-playback-start-symbolic",
                "Resume",
                |a, _| a.power("resume"),
            ));
        }
        if !vm.running {
            let start = icon("start", "media-playback-start-symbolic", "Start", |a, _| {
                a.power("start")
            });
            return page.header_start(start.enabled(vm.capabilities.start));
        }
        let off = icon("shutdown", "system-shutdown-symbolic", "Shut Down", |a, _| {
            a.power("shutdown")
        });
        let page = page.header_start(off.enabled(vm.capabilities.stop));
        if self.is_here() || vm.is_kubevirt() {
            return page.header_start(icon("pause", "media-playback-pause-symbolic", "Pause", |a, _| {
                a.power("pause")
            }));
        }
        page
    }

    fn machine_menu(&self, vm: &Vm) -> MenuButton<Self> {
        let here = self.is_here();
        let mut menu = Menu::new();
        if vm.running {
            for kind in [Kind::Display, Kind::Terminal, Kind::Remote] {
                if self.offers(kind, vm) {
                    let on = self.wanted() == Some(kind);
                    menu = menu.check_item(kind.label(), on, move |a: &mut Self, _| {
                        a.kind = Some(kind);
                        a.show(Tab::Console);
                    });
                }
            }
            menu = menu.section();
            if self.console.is_some() {
                menu = menu.item("Full Screen", |a: &mut Self, ev| {
                    display::full_screen(a, true, ev.tx)
                });
            }
            if self.offers_second_monitor() {
                menu = menu.item("Second Monitor", |a: &mut Self, ev| a.open_second_monitor(ev.tx));
            }
            if here {
                let name = vm.name.clone();
                menu = menu.item("Save Screenshot…", move |_: &mut Self, ev| {
                    let name = name.clone();
                    ev.open_folder("Save the Screenshot In", move |a: &mut Self, dir, _| {
                        a.save_screen(&name, &dir);
                    });
                });
            }
            if self.takes_files() {
                menu = menu.item("Send Files…", |_: &mut Self, ev| {
                    ev.open_file("Send a File to the Guest", &[], |a: &mut Self, file, _| {
                        a.send_files(vec![file.to_path_buf()]);
                    });
                });
            }
            menu = menu.item("Restart", |a: &mut Self, _| a.power("restart"));
            if here {
                menu = menu.item("Reset", |a: &mut Self, _| a.power("reset"));
            }
            let name = vm.name.clone();
            menu = menu
                .item("Force Off…", move |a: &mut Self, _| {
                    a.ask = Some(Ask::ForceOff(name.clone()))
                })
                .section();
        }
        if here {
            let name = vm.name.clone();
            if !vm.running {
                let name = vm.name.clone();
                menu = menu.item("Rename…", move |a: &mut Self, _| {
                    a.ask = Some(Ask::Rename(name.clone(), name.clone()));
                });
            }
            menu = menu.item("Clone…", move |a: &mut Self, _| {
                a.ask = Some(Ask::Clone(name.clone(), format!("{name}-copy")));
            });
        }
        if vm.capabilities.delete {
            let name = vm.name.clone();
            menu = menu.item("Delete…", move |a: &mut Self, _| {
                a.ask = Some(Ask::Delete(name.clone()))
            });
        }
        MenuButton::icon("machine-menu", "view-more-symbolic", "Machine Menu", menu)
    }

    /// The terminal of a container desktop, and the way back to the desktops.
    fn container_page(&self, server: &str, ct: &Vm, cx: &ViewCx) -> Page<Self> {
        let at = server.to_string();
        let place = self.server(server).map_or("", |s| &s.name);
        let back = icon(
            "desktops-back",
            "go-previous-symbolic",
            "Back to Desktops",
            move |a, _| a.show_desktops(&at),
        );
        self.console_page(ct, cx).subtitle(place).header_start(back)
    }

    fn console_page(&self, vm: &Vm, cx: &ViewCx) -> Page<Self> {
        let Some(c) = &self.console else {
            let state = status(vm, false);
            let page = if vm.running {
                StatusPage::new("video-display-symbolic", "No Console")
                    .description("The server offers no console for this machine.")
            } else {
                StatusPage::new("system-shutdown-symbolic", format!("{} Is {state}", vm.name)).button(
                    Button::new("start-here", "Start")
                        .style(ButtonStyle::Suggested)
                        .pill()
                        .enabled(vm.capabilities.start)
                        .on_press(|a: &mut Self, _| a.power("start")),
                )
            };
            return Page::status(&vm.name, page);
        };
        let page = match &c.status {
            Status::SignIn(wrong) => {
                let why = wrong.as_deref();
                StatusPage::new("dialog-password-symbolic", "Sign In to the Guest")
                    .description(why.unwrap_or("Remote Desktop needs an account inside the guest."))
                    .button(
                        Button::new("sign-in", "Sign In…")
                            .style(ButtonStyle::Suggested)
                            .pill()
                            .on_press(|a: &mut Self, _| a.ask_sign_in()),
                    )
            }
            Status::Certificate { print, changed } => {
                let title = if *changed {
                    "The Certificate Changed"
                } else {
                    "Trust This Guest?"
                };
                let start = if *changed {
                    "Someone can be between you and the guest, or the guest was installed again."
                } else {
                    "Compare this with the certificate inside the guest."
                };
                StatusPage::new("security-medium-symbolic", title)
                    .description(format!("{start}\n{print}"))
                    .button(
                        Button::new("trust", "Trust and Continue")
                            .style(if *changed {
                                ButtonStyle::Destructive
                            } else {
                                ButtonStyle::Suggested
                            })
                            .pill()
                            .on_press(|a: &mut Self, _| a.accept_certificate()),
                    )
            }
            Status::Closed(why) => StatusPage::new("network-offline-symbolic", "Disconnected")
                .description(why.clone())
                .button(
                    Button::new("reconnect", "Connect Again")
                        .pill()
                        .on_press(|a: &mut Self, _| a.reconnect()),
                ),
            Status::Connecting | Status::Open => {
                let page = Page::content(&vm.name, Raw(display::surface(self, c, &cx.style)));
                let page = if self.card == Some(c.id) {
                    page.banner("Smart card connected", Some(end_card()))
                } else {
                    page
                };
                return page.header_end(keys(c, self.has_agent())).header_end(icon(
                    "full-screen",
                    "view-fullscreen-symbolic",
                    "Full Screen",
                    |a, ev| display::full_screen(a, true, ev.tx),
                ));
            }
        };
        Page::status(&vm.name, page)
    }

    fn usage(&self, vm: &Vm, cx: &ViewCx) -> impl Widget<Self> + use<> {
        let all = &self.details.history;
        let of = |f: fn(&crate::state::Use) -> f64| all.iter().map(f).collect::<Vec<_>>();
        let last = all.last().copied().unwrap_or_default();
        let cores = f64::from(vm.cpu.max(1));
        let room = gib(&vm.mem) * 1_073_741_824.0;
        let mut page = vbox(18.0);
        if !vm.running {
            page = page.child(Label::new("The machine is off.").dimmed());
        }
        let share = 100.0 * last.cpu / cores;
        page = page
            .child(graph(
                "Processor",
                format!("{share:.0} % of {} processors", vm.cpu.max(1)),
                of(|u| u.cpu),
                Some(cores),
                cx,
            ))
            .child(graph(
                "Memory",
                format!("{} of {}", bytes(last.memory), bytes(room)),
                of(|u| u.memory),
                Some(room).filter(|r| *r > 0.0),
                cx,
            ));
        if self.is_here() {
            let speed = |v: f64| format!("{}/s", bytes(v));
            page = page
                .child(graph("Disk Read", speed(last.read), of(|u| u.read), None, cx))
                .child(graph("Disk Write", speed(last.write), of(|u| u.write), None, cx));
        }
        let mut facts = PreferencesGroup::new().title("Details");
        for (key, name, value) in [
            ("ip", "Address", &vm.ip),
            ("node", "Node", &vm.node),
            ("disk", "Disk", &vm.disk),
            ("backend", "Hypervisor", &vm.backend),
        ] {
            if !value.is_empty() && value != "—" {
                facts = facts.row(ActionRow::new(format!("fact-{key}"), name).value(value));
            }
        }
        Clamp::new(page.margin(0.0, 24.0).child(facts))
    }

    fn hardware(&self, vm: &Vm) -> Page<Self> {
        let Some(h) = &self.details.hardware else {
            return Page::status(
                &vm.name,
                StatusPage::new("applications-engineering-symbolic", "Loading…"),
            );
        };
        let page = Page::new(&vm.name)
            .group(self.machine_group(vm, h))
            .group(disc_group(h))
            .group(self.usb_group(vm, h))
            .group(sharing_group(h))
            .group(port_group(h));
        if h.pending && vm.running {
            let restart =
                Button::new("restart-now", "Restart").on_press(|a: &mut Self, _| a.power("restart"));
            return page.banner("Some changes take effect at the next start", Some(restart));
        }
        page
    }

    fn machine_group(&self, vm: &Vm, h: &Hardware) -> PreferencesGroup<Self> {
        let most = std::thread::available_parallelism()
            .map_or(64, |n| n.get())
            .max(h.cpu as usize);
        let disk = gib(&vm.disk);
        let space = if h.disk_used > 0.0 {
            let (used, free) = (bytes(h.disk_used), bytes(h.disk_free));
            format!("Takes {used} on this computer, where {free} are free")
        } else {
            String::new()
        };
        PreferencesGroup::new()
            .title("Machine")
            .row(
                SpinRow::new("cpu", "Processors", 1.0, most as f64)
                    .value(f64::from(h.cpu))
                    .on_change(|a: &mut Self, v, _| a.change(|h| h.cpu = v as u32)),
            )
            .row(
                SpinRow::new("memory", "Memory", 0.5, 1024.0)
                    .subtitle("In GiB")
                    .step(0.5, 1)
                    .value(gib(&h.memory))
                    .on_change(|a: &mut Self, v, _| a.change(|h| h.memory = memory(v))),
            )
            .row(
                ActionRow::new("disk", "Disk")
                    .subtitle(space)
                    .value(&vm.disk)
                    .button(
                        Button::new("grow", "Enlarge…")
                            .on_press(move |a: &mut Self, _| a.ask = Some(Ask::Grow(disk + 10.0))),
                    ),
            )
    }

    fn usb_group(&self, vm: &Vm, h: &Hardware) -> PreferencesGroup<Self> {
        let group = PreferencesGroup::new()
            .title("USB Devices")
            .description("A device that is on goes to this machine whenever both are there. This computer cannot use it then.")
            .placeholder("No USB devices are plugged in");
        let away = h
            .usb
            .iter()
            .filter(|u| !self.details.usb.iter().any(|d| d.same(u)));
        let here = self
            .details
            .usb
            .iter()
            .map(|d| (d, true))
            .chain(away.map(|d| (d, false)));
        group.rows(here.enumerate().map(|(i, (d, plugged))| {
            let on = h.usb.iter().any(|u| u.same(d));
            let name = if d.name.is_empty() { d.id() } else { d.name.clone() };
            let words = match (plugged, on) {
                (false, _) => "Not plugged in",
                (true, true) if vm.running => "In use by this machine",
                (true, true) => "Goes to this machine when it starts",
                (true, false) => "",
            };
            let device = d.clone();
            // Two equal devices can be plugged in, so the number is part of the key.
            SwitchRow::new(format!("usb-{}-{i}", d.id()), name)
                .subtitle(words)
                .active(on)
                .on_toggle(move |a: &mut Self, on, _| a.plug(device.clone(), on))
        }))
    }

    /// A machine on a server gets a folder and USB devices of this computer.
    fn remote_hardware(&self, vm: &Vm) -> Page<Self> {
        let usb = matches!(&self.details.usb_ports, Some(Ok(p)) if p.allowed || p.enabled);
        if vm.display_folder && !usb {
            return Page::new(&vm.name).group(self.shared_folder_group(vm));
        }
        let usb = StatusPage::new("applications-engineering-symbolic", "Loading…");
        let ports = match &self.details.usb_ports {
            None => return Page::status(&vm.name, usb),
            Some(Err(why)) => {
                let page =
                    StatusPage::new("dialog-warning-symbolic", "No USB Devices").description(why.clone());
                return Page::status(&vm.name, page);
            }
            Some(Ok(p)) if !p.allowed && !p.enabled => {
                let page = StatusPage::new("dialog-information-symbolic", "USB Devices Are Off")
                    .description("The operator of this server can turn them on with CORRAL_USB=1.");
                return Page::status(&vm.name, page);
            }
            Some(Ok(p)) => *p,
        };
        let setting = PreferencesGroup::new().title("USB").row(
            SwitchRow::new("usb-ports", "Ports for USB Devices")
                .subtitle("The machine gets them when it starts")
                .active(ports.enabled)
                .on_toggle(|a: &mut Self, on, _| a.usb_ports(on)),
        );
        let mut page = Page::new(&vm.name);
        if vm.display_folder {
            page = page.group(self.shared_folder_group(vm));
        }
        page = page.group(setting);
        if ports.ready && ports.allowed {
            page = page.group(self.shared_usb_group(vm));
        }
        if ports.running && ports.enabled != ports.ready {
            let restart =
                Button::new("restart-now", "Restart").on_press(|a: &mut Self, _| a.power("restart"));
            return page.banner("Some changes take effect at the next start", Some(restart));
        }
        page
    }

    fn shared_folder_group(&self, vm: &Vm) -> PreferencesGroup<Self> {
        let group = PreferencesGroup::new()
            .title("Shared Folder")
            .description("Everyone who is signed in to the machine can open the folder, at localhost:9843 there. A Linux guest needs spice-webdavd. It ends when you leave the machine or quit.");
        let share = self.folder_share();
        let Some(s) = share.filter(|s| s.active) else {
            // Why the last one ended.
            let why = share.map(|s| s.error.clone()).unwrap_or_default();
            let words = match self.details.folder_waits {
                true => "Connecting…".to_string(),
                false if !vm.running => "The machine is off".to_string(),
                false => why,
            };
            return group.row(
                ActionRow::new("folder", "No Folder").subtitle(words).button(
                    Button::new("share-folder", "Share…")
                        .enabled(vm.running && !self.details.folder_waits)
                        .on_press(|a: &mut Self, ev| {
                            // A window that gets narrow keeps the machine, not the list.
                            ev.show_content(true);
                            let visit = a.visit;
                            ev.open_folder("Share a Folder", move |a: &mut Self, dir, _| {
                                a.folder_chosen(visit, dir.to_string_lossy().into_owned());
                            })
                        }),
                ),
            );
        };
        let folder = s.folder.clone();
        group.row(
            SwitchRow::new("folder", &s.folder)
                .subtitle("Read only")
                .active(!s.write)
                .on_toggle(move |a: &mut Self, on, _| a.share_folder(folder.clone(), !on))
                .suffix(icon(
                    "unshare-folder",
                    "list-remove-symbolic",
                    "Stop Sharing",
                    |a, _| a.unshare_folder(),
                )),
        )
    }

    fn shared_usb_group(&self, vm: &Vm) -> PreferencesGroup<Self> {
        let group = PreferencesGroup::new()
            .title("USB Devices of This Computer")
            .description("The machine has full control of a device that is on, and this computer cannot use it then. It comes back when you quit.")
            .placeholder("No USB devices are plugged in");
        group.rows(self.details.usb.iter().enumerate().map(|(i, d)| {
            let share = self.usb_share(d);
            let ours = share.is_some_and(|s| self.shared_with(s, vm));
            let waits = self.details.usb_waits.as_ref().is_some_and(|w| w.same(d));
            let words = match share {
                _ if waits => "Connecting…".into(),
                Some(s) if s.active && ours => "In use by this machine".into(),
                Some(s) if s.active => format!("In use by {}", s.name),
                Some(s) if ours => s.error.clone(),
                _ => String::new(),
            };
            let on = waits || (ours && share.is_some_and(|s| s.active));
            let name = if d.name.is_empty() { d.id() } else { d.name.clone() };
            let device = d.clone();
            // Two equal devices can be plugged in, so the number is part of the key.
            SwitchRow::new(format!("share-{}-{i}", d.id()), name)
                .subtitle(words)
                .active(on)
                .on_toggle(move |a: &mut Self, on, _| a.share_usb(device.clone(), on))
        }))
    }

    /// What to read when a machine does not start.
    fn logs(&self, vm: &Vm) -> Page<Self> {
        let Some(logs) = &self.details.logs else {
            return Page::status(&vm.name, StatusPage::new("text-x-generic-symbolic", "Loading…"));
        };
        if logs.qemu.is_empty() && logs.serial.is_empty() {
            return Page::status(
                &vm.name,
                StatusPage::new("text-x-generic-symbolic", "No Logs Yet")
                    .description("What the hypervisor and the guest say while the machine runs comes here."),
            );
        }
        let mut all = vbox(24.0).margin(0.0, 24.0);
        for (key, name, about, words) in [
            ("qemu", "Hypervisor", "What QEMU said", &logs.qemu),
            (
                "serial",
                "Serial Port",
                "What the guest wrote while it started",
                &logs.serial,
            ),
        ] {
            if words.is_empty() {
                continue;
            }
            let copied = words.clone();
            let title = hbox(6.0)
                .child(
                    vbox(3.0)
                        .child(Label::new(name).style(LabelStyle::Heading))
                        .child(Label::new(about).dimmed()),
                )
                .child(icon(
                    &format!("copy-{key}"),
                    "edit-copy-symbolic",
                    &format!("Copy the Log of the {name}"),
                    move |a, ev| {
                        ev.tx.copy(copied.clone());
                        a.say("The log was copied");
                    },
                ));
            let lines = Label::new(last_lines(words, 200)).style(LabelStyle::Monospace);
            all = all.child(vbox(9.0).child(title).child(lines));
        }
        Page::content(&vm.name, Clamp::new(all).max_width(1000.0))
    }

    fn snapshots(&self, vm: &Vm) -> Page<Self> {
        let take = icon("take-snapshot", "list-add-symbolic", "Take Snapshot", |a, _| {
            a.ask = Some(Ask::Snapshot(String::new()));
        });
        let page = match &self.details.snapshots {
            None => Page::status(
                &vm.name,
                StatusPage::new("document-open-recent-symbolic", "Loading…"),
            ),
            Some(all) if all.is_empty() => Page::status(
                &vm.name,
                StatusPage::new("document-open-recent-symbolic", "No Snapshots")
                    .description("A snapshot keeps the machine as it is now, so that you can go back to it.")
                    .button(
                        Button::new("first-snapshot", "Take Snapshot")
                            .style(ButtonStyle::Suggested)
                            .pill()
                            .on_press(|a: &mut Self, _| a.ask = Some(Ask::Snapshot(String::new()))),
                    ),
            ),
            Some(all) => {
                let rows = all.iter().map(|s| {
                    let (back, gone) = (s.name.clone(), s.name.clone());
                    ActionRow::new(format!("snapshot-{}", s.name), &s.name)
                        .subtitle(s.created.replace('T', " ").trim_end_matches('Z').to_string())
                        .button(
                            Button::new(format!("restore-{}", s.name), "Restore…")
                                .enabled(s.ready)
                                .on_press(move |a: &mut Self, _| a.ask = Some(Ask::Restore(back.clone()))),
                        )
                        .button(icon(
                            &format!("drop-{}", s.name),
                            "user-trash-symbolic",
                            "Delete Snapshot",
                            move |a, _| a.ask = Some(Ask::DeleteSnapshot(gone.clone())),
                        ))
                });
                Page::new(&vm.name).group(PreferencesGroup::new().title("Snapshots").rows(rows))
            }
        };
        page.header_start(take)
    }
}

/// The id of a machine in the list: its server and its key there.
fn id_of(s: &Server, vm: &Vm) -> String {
    format!("{}\n{}", s.id, vm.key())
}

/// The end of a log. The newest lines are the ones that matter.
pub fn last_lines(words: &str, most: usize) -> &str {
    let from = words.rmatch_indices('\n').nth(most - 1);
    from.map_or(words, |(i, _)| &words[i + 1..])
}

fn disc_group(h: &Hardware) -> PreferencesGroup<Corral> {
    let name = h.iso.rsplit('/').next().unwrap_or_default();
    let mut disc = ActionRow::new("disc", "CD/DVD")
        .subtitle(if name.is_empty() { "Empty" } else { name })
        .button(
            Button::new("choose-disc", "Choose…").on_press(|_: &mut Corral, ev| {
                ev.open_file(
                    "Choose a Disc Image",
                    &[("Disc Images", &["iso", "img"])],
                    |a: &mut Corral, file, _| {
                        a.change(|h| h.iso = file.to_string_lossy().into_owned());
                    },
                );
            }),
        );
    if !name.is_empty() {
        disc = disc.button(icon("eject", "media-eject-symbolic", "Eject", |a, _| {
            a.change(|h| h.iso.clear())
        }));
    }
    let group = PreferencesGroup::new().title("Disc").row(disc);
    if name.is_empty() {
        return group;
    }
    group.row(
        SwitchRow::new("boot-disc", "Start from the Disc")
            .subtitle("To repair a system or to install another. Turn it off afterwards")
            .active(h.boot_disc)
            .on_toggle(|a: &mut Corral, on, _| a.change(|h| h.boot_disc = on)),
    )
}

fn sharing_group(h: &Hardware) -> PreferencesGroup<Corral> {
    let mut group = PreferencesGroup::new().title("Sharing").row(
        SwitchRow::new("sound", "Sound")
            .subtitle("Play the guest's sound on this computer")
            .active(h.sound)
            .on_toggle(|a: &mut Corral, on, _| a.change(|h| h.sound = on)),
    );
    if h.sound {
        group = group.row(
            SwitchRow::new("microphone", "Microphone")
                .subtitle("Let the guest record whenever it wants to")
                .active(h.microphone)
                .on_toggle(|a: &mut Corral, on, _| a.change(|h| h.microphone = on)),
        );
    }
    let group = group
        .row(
            SwitchRow::new("clipboard", "Clipboard and Files")
                .subtitle("Text, pictures and files that you drop. A Linux guest needs spice-vdagent, Windows the SPICE guest tools")
                .active(h.clipboard)
                .on_toggle(|a: &mut Corral, on, _| a.change(|h| h.clipboard = on)),
        )
        .row(
            SwitchRow::new("printers", "Printers")
                .subtitle("Let the guest print on the printers of this computer. Add one there as ipp://10.0.2.100:631/printers/NAME")
                .active(h.printers)
                .on_toggle(|a: &mut Corral, on, _| a.change(|h| h.printers = on)),
        );
    let folders = h.shares.iter().enumerate().map(|(i, s)| {
        // The command is for a Linux guest. Windows has no driver for 9p.
        let mount = format!("sudo mount -t 9p -o trans=virtio {} /mnt", s.tag);
        let copied = mount.clone();
        SwitchRow::new(format!("share-{}", s.tag), &s.path)
            .subtitle(format!("Read only. In the guest: {mount}"))
            .active(s.read_only)
            .suffix(icon(
                &format!("copy-{}", s.tag),
                "edit-copy-symbolic",
                "Copy Command",
                move |a, ev| {
                    ev.tx.copy(copied.clone());
                    a.say("The command was copied");
                },
            ))
            .suffix(icon(
                &format!("unshare-{}", s.tag),
                "list-remove-symbolic",
                "Stop Sharing",
                {
                    let tag = s.tag.clone();
                    move |a, _| a.change(|h| h.shares.retain(|s| s.tag != tag))
                },
            ))
            .on_toggle(move |a: &mut Corral, on, _| {
                a.change(|h| {
                    if let Some(s) = h.shares.get_mut(i) {
                        s.read_only = on;
                    }
                });
            })
    });
    group
        .rows(folders)
        .row(
            ButtonRow::new("add-folder", "Share a Folder…").on_activated(|_: &mut Corral, ev| {
                ev.open_folder("Share a Folder", |a: &mut Corral, dir, _| a.share(&dir))
            }),
        )
}

fn port_group(h: &Hardware) -> PreferencesGroup<Corral> {
    let ssh = (h.ssh_port > 0).then(|| {
        let command = format!("ssh -p {} USER@localhost", h.ssh_port);
        ActionRow::new("ssh", "SSH")
            .subtitle(format!("{command}. The guest needs an SSH server"))
            .button(icon(
                "copy-ssh",
                "edit-copy-symbolic",
                "Copy Command",
                move |a, ev| {
                    ev.tx.copy(command.clone());
                    a.say("The command was copied. Put your user name of the guest in it");
                },
            ))
    });
    let rows = h.forwards.iter().map(|f| {
        let gone = f.clone();
        ActionRow::new(
            format!("port-{}-{}", f.protocol, f.host),
            format!("localhost:{} → guest:{}", f.host, f.guest),
        )
        .subtitle(f.protocol.to_uppercase())
        .button(icon(
            &format!("close-{}-{}", f.protocol, f.host),
            "list-remove-symbolic",
            "Remove",
            move |a, _| a.change(|h| h.forwards.retain(|f| *f != gone)),
        ))
    });
    let new = crate::hardware::Forward {
        protocol: "tcp".into(),
        host: 8080,
        guest: 80,
    };
    PreferencesGroup::new()
        .title("Ports")
        .description(
            "Reach a service in the guest from this computer. No other computer can use these ports.",
        )
        .rows(ssh)
        .rows(rows)
        .row(
            ButtonRow::new("add-port", "Forward a Port…")
                .on_activated(move |a: &mut Corral, _| a.ask = Some(Ask::Forward(new.clone()))),
        )
}

/// Keys that this computer would take for itself.
fn keys(c: &Console, agent: bool) -> MenuButton<Corral> {
    let id = c.id;
    let mut menu = Menu::new()
        .item("Paste", move |_: &mut Corral, ev| paste(ev, id))
        .section();
    if c.kind.is_picture() {
        let chord = |menu: Menu<Corral>, name: String, keys: Vec<u32>| {
            menu.item(name, move |a: &mut Corral, _| {
                a.on_console(id, |c| display::press(c, &keys))
            })
        };
        menu = chord(menu, "Ctrl+Alt+Delete".into(), vec![CTRL, ALT, DELETE]);
        menu = chord(menu, "Ctrl+Alt+Backspace".into(), vec![CTRL, ALT, 0xff08]);
        menu = chord(menu, "Super".into(), vec![0xffeb]);
        menu = chord(menu, "Print Screen".into(), vec![crate::input::PRINT]).section();
        for n in 1..=6 {
            menu = chord(menu, format!("Ctrl+Alt+F{n}"), vec![CTRL, ALT, f_key(n)]);
        }
        menu = menu
            .section()
            .check_item("Actual Size", c.actual_size, move |a: &mut Corral, _| {
                a.on_console(id, |c| {
                    let on = !c.actual_size;
                    c.reset_view(on);
                });
            });
        if c.can_resize {
            menu = menu.check_item("Match the Window's Size", c.follow, move |a: &mut Corral, _| {
                a.on_console(id, |c| {
                    c.follow = !c.follow;
                    if c.follow {
                        c.ask_for_size();
                    }
                });
            });
        }
        if agent && c.kind == Kind::Display {
            menu = menu.item("Copy the Guest's Clipboard", |a: &mut Corral, _| {
                a.copy_from_guest()
            });
        } else if let Some(content) = c.guest_copy.clone() {
            menu = menu.item("Copy the Guest's Clipboard", move |a: &mut Corral, ev| {
                ev.tx.copy_rich(content.clone());
                a.say("Copied");
            });
        }
    } else {
        for (name, bytes) in [("Ctrl+C", 3u8), ("Ctrl+D", 4), ("Ctrl+Z", 26)] {
            menu = menu.item(name, move |a: &mut Corral, _| {
                a.on_console(id, |c| c.type_bytes(vec![bytes]))
            });
        }
    }
    MenuButton::icon("keys", "input-keyboard-symbolic", "Send Keys", menu)
}

/// The guest on the whole screen, with a bar that comes when the pointer
/// touches the top edge.
struct FullScreen {
    screen: El,
    /// Why there is no picture, in place of the last one.
    closed: Option<String>,
    bar: Option<HeaderBar<Corral>>,
    /// A card is connected, and there is no bar to say so.
    card: bool,
}

impl FullScreen {
    fn new(app: &Corral, c: &Console, cx: &ViewCx) -> Self {
        let bar = app.edge.is_some() || !matches!(c.status, Status::Open);
        let leave = icon(
            "leave-full-screen",
            "view-restore-symbolic",
            "Leave Full Screen",
            |a, ev| display::full_screen(a, false, ev.tx),
        );
        let card = app.card == Some(c.id);
        Self {
            card: card && !bar,
            screen: display::surface(app, c, &cx.style),
            closed: match &c.status {
                Status::Closed(why) => Some(why.clone()),
                _ => None,
            },
            bar: bar.then(|| {
                let bar = HeaderBar::new(&c.vm.name)
                    .end(leave)
                    .end(keys(c, app.has_agent()));
                if card { bar.end(end_card()) } else { bar }
            }),
        }
    }
}

impl Widget<Corral> for FullScreen {
    fn build(self: Box<Self>, b: &mut Build<'_, Corral>) -> El {
        let screen = match self.closed {
            Some(why) => Box::new(
                StatusPage::new("network-offline-symbolic", "Disconnected")
                    .description(why)
                    .button(
                        Button::new("reconnect", "Connect Again")
                            .pill()
                            .on_press(|a: &mut Corral, _| a.reconnect()),
                    ),
            )
            .build(b)
            .fill(b.style.window_bg),
            None => self.screen,
        };
        let root = el().w_full().h_full().child(screen);
        let root = if self.card {
            let button = Box::new(end_card()).build(b).fill(b.style.window_bg);
            let lane = el().key("full-screen-card").pin(None, Some(8.0), Some(8.0), None);
            root.child(lane.child(button))
        } else {
            root
        };
        let Some(bar) = self.bar else { return root };
        let bar = Box::new(bar).build(b).fill(b.style.window_bg);
        let lane = el()
            .key("full-screen-bar")
            .pin(Some(0.0), Some(0.0), Some(0.0), None);
        root.child(lane.child(bar))
    }
}

/// What the app says for a moment. The library's own toasts need its launcher,
/// which gives an app no way to see each key first.
pub struct Toast(pub String);

impl Widget<Corral> for Toast {
    fn build(self: Box<Self>, b: &mut Build<'_, Corral>) -> El {
        let s = b.style;
        let words = text(self.0)
            .font(s.heading())
            .color(Color::WHITE)
            .wrap()
            .max_w(b.width() - 90.0);
        let pill = row().px(18.0).py(10.0).radius(20.0).fill(s.toast_bg).child(words);
        let pill = pill
            .key("toast")
            .role("status")
            .live_region(rune::LiveRegion::Polite);
        let lane = row()
            .pin(Some(0.0), None, Some(0.0), Some(24.0))
            .justify_center()
            .inert();
        b.overlays.push(lane.child(pill));
        el()
    }
}

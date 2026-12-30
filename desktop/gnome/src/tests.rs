use crate::api::Claim;
use crate::console::{Console, Kind, Status};
use crate::direct::{Link, Seen};
use crate::hardware::{Hardware, Share, Stats, UsbPorts, UsbShare, bytes, gib, memory, tag};
use crate::idle::Method;
use crate::model::{VdiDesktop, VdiPool, VdiScale, Vm};
use crate::scenes::{fill, open, vm};
use crate::state::{Ask, Corral, HERE, NewMachine, NewServer, READY, Source, Tab, status};
use crate::{api, config, rdp};
use adw::testing::Tester;
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::{Duration, Instant};

const SIZE: (f32, f32) = (1100.0, 720.0);

fn app() -> Corral {
    Corral::new(None, config::Config::default())
}

fn tester(f: impl FnOnce(&mut Corral)) -> Tester<Corral> {
    let mut a = app();
    f(&mut a);
    Tester::new(a, SIZE)
}

fn here(a: &Corral, i: usize) -> Option<(String, String)> {
    Some((HERE.into(), a.server(HERE)?.vms.get(i)?.key()))
}

#[test]
fn the_overview_opens_a_machine() {
    let mut t = tester(fill);
    let (server, key) = here(t.app(), 0).unwrap();
    t.click(&format!("card-{server}\n{key}"));
    assert_eq!(t.app().selected, Some((server, key)));
    assert!(t.app().console.is_some(), "a machine that runs shows its screen");
    assert!(t.has("console"));
    assert!(t.has("shutdown") && t.has("pause"));
}

#[test]
fn the_first_page_offers_a_new_machine() {
    let mut t = tester(|a| a.server_mut(HERE).unwrap().loaded = true);
    t.click("first");
    assert!(matches!(t.app().ask, Some(Ask::Create(_))));
}

#[test]
fn a_narrow_window_shows_one_pane_at_a_time() {
    let mut a = app();
    fill(&mut a);
    let mut t = Tester::new(a, (420.0, 720.0));
    assert!(t.reads("windows-11") && !t.has("start-here"));
    let (server, key) = here(t.app(), 1).unwrap();
    t.click(&format!("nav-{server}\n{key}"));
    assert!(t.has("start-here"), "a click on a machine opens its page");
}

#[test]
fn a_machine_that_is_off_can_start_and_has_no_console() {
    let mut t = tester(fill);
    let at = here(t.app(), 1);
    t.act(|a, _| a.select(at));
    t.settle();
    assert!(t.app().console.is_none());
    assert!(t.has("start") && t.has("start-here") && !t.has("shutdown"));
}

#[test]
fn most_hardware_is_for_machines_on_this_computer_only() {
    let mut t = tester(|a| open(a, Tab::Hardware));
    assert!(t.has("cpu") && t.has("disc"));
    let remote = t.app().servers[1].vms[0].key();
    t.act(|a, _| a.select(Some(("https://lab.example:8006".into(), remote))));
    t.settle();
    assert!(!t.has("cpu"), "a server's machine has only USB there");
    assert!(t.app().console.is_none(), "the console opens when asked for");
}

#[test]
fn a_remote_machine_gets_usb_devices() {
    let mut t = tester(crate::scenes::open_remote_usb);
    assert!(t.has("usb-ports") && t.has("share-07815583-0"));
    assert!(t.reads("In use by this machine"));
    // Another machine has the same device. It ended there, or it did not.
    t.act(|a, _| a.details.usb_shares[0].name = "database".into());
    t.settle();
    assert!(t.reads("In use by database"));
    t.act(|a, _| {
        a.details.usb_shares[0].name = "build-runner".into();
        a.details.usb_shares[0].active = false;
        a.details.usb_shares[0].error = "the USB device was unplugged".into();
    });
    t.settle();
    assert!(t.reads("the USB device was unplugged"));
    // The ports come with a restart, and only on a server that allows them.
    t.act(|a, _| {
        a.details.usb_ports = Some(Ok(UsbPorts {
            ready: false,
            ..a.details.usb_ports.clone().unwrap().unwrap()
        }))
    });
    t.settle();
    assert!(t.has("restart-now") && !t.has("share-07815583-0"));
    t.act(|a, _| a.details.usb_ports = Some(Ok(UsbPorts::default())));
    t.settle();
    assert!(t.reads("USB Devices Are Off") && !t.has("usb-ports"));
}

#[test]
fn the_engine_says_who_has_a_usb_device() {
    let words = r#"[{"id":3,"server":"https://lab","namespace":"vms","name":"desk",
        "device":{"vendor":1921,"product":21891,"name":"Stick"},"active":false,"error":"gone"}]"#;
    let all: Vec<UsbShare> = serde_json::from_str(words).unwrap();
    assert_eq!((all[0].id, all[0].device.id()), (3, "07815583".into()));
    assert!(!all[0].active && all[0].context.is_empty());
}

#[test]
fn a_console_opens_and_closes_with_its_page() {
    let mut a = app();
    open(&mut a, Tab::Console);
    let first = a.console.as_ref().map(|c| c.id);
    a.keep_console();
    assert_eq!(a.console.as_ref().map(|c| c.id), first, "the same console stays");
    a.show(Tab::Usage);
    assert!(a.console.is_none());
    a.show(Tab::Console);
    // The machine stopped.
    let mut all = a.server(HERE).unwrap().vms.clone();
    (all[0].running, all[0].ready) = (false, false);
    a.listed(HERE, Ok(all.clone()));
    assert!(a.console.is_none());
    // And now it is gone.
    all.remove(0);
    a.listed(HERE, Ok(all));
    assert_eq!(a.selected, None);
}

#[test]
fn a_server_that_does_not_answer_keeps_its_machines() {
    let mut t = tester(|a| open(a, Tab::Usage));
    let down = api::ApiError {
        message: "Cannot reach the server".into(),
        status: 0,
    };
    t.act(|a, _| a.listed(HERE, Err(down)));
    assert!(t.app().vm().is_some(), "one lost answer does not close the page");
    t.act(|a, _| a.select(None));
    t.settle();
    assert!(t.has("retry-here"));
}

#[test]
fn remote_desktop_asks_before_it_connects() {
    let mut t = tester(|a| {
        fill(a);
        let lab = &mut a.servers[1];
        lab.vms[0].capabilities.rdp = true;
        let at = (lab.id.clone(), lab.vms[0].key());
        a.select(Some(at));
        a.kind = Some(Kind::Remote);
        a.keep_console();
    });
    assert!(t.has("sign-in"));
    let id = t.app().console.as_ref().unwrap().id;
    t.act(|a, _| a.remote_ended(id, rdp::End::Certificate("ab:cd".into())));
    t.settle();
    t.click("trust");
    assert_eq!(t.app().remote().certificate, "ab:cd");
}

#[test]
fn corrals_own_display_asks_nothing() {
    let t = tester(|a| {
        fill(a);
        let lab = &mut a.servers[1];
        lab.vms[0].integrated_display = true;
        let at = (lab.id.clone(), lab.vms[0].key());
        a.select(Some(at));
        a.keep_console();
    });
    let c = t.app().console.as_ref().unwrap();
    assert_eq!(c.kind, Kind::Display);
    assert!(c.login.is_some(), "it is ready to connect");
    assert!(!t.has("sign-in"));
}

#[test]
fn a_machine_on_a_server_takes_files_if_somebody_allowed_it() {
    let with = |allowed| {
        let mut a = app();
        fill(&mut a);
        let lab = &mut a.servers[1];
        lab.vms[0].integrated_display = true;
        lab.vms[0].display_files = allowed;
        let at = (lab.id.clone(), lab.vms[0].key());
        a.select(Some(at));
        a.takes_files()
    };
    assert!(with(true));
    assert!(!with(false));
}

#[test]
fn the_machine_used_last_comes_first() {
    let mut a = app();
    fill(&mut a);
    a.sort();
    let names = |a: &Corral| {
        let vms = &a.server(HERE).unwrap().vms;
        vms.iter().map(|v| v.name.clone()).collect::<Vec<_>>()
    };
    let by_name = names(&a);
    assert!(by_name.is_sorted(), "{by_name:?}");
    let last = a.server(HERE).unwrap().vms.last().unwrap().key();
    a.select(Some((HERE.into(), last)));
    a.recent_first(true);
    assert_eq!(names(&a), by_name, "nothing moves while it is on screen");
    a.select(None);
    assert_eq!(names(&a)[0], *by_name.last().unwrap());
    a.recent_first(false);
    assert_eq!(names(&a), by_name);
}

#[test]
fn delete_asks_first() {
    let mut t = tester(|a| open(a, Tab::Console));
    t.act(|a, _| a.ask = Some(Ask::Delete("fedora".into())));
    t.settle();
    assert!(t.reads("Delete fedora?"));
    assert!(t.app().selected.is_some());
}

fn new() -> NewMachine {
    let mut a = app();
    a.ask_create(HERE);
    let Some(Ask::Create(mut n)) = a.ask else {
        panic!("no form")
    };
    n.name = "test".into();
    n
}

#[test]
fn secure_boot_is_asked_only_for_a_local_uefi_machine() {
    let mut n = new();
    assert!(n.body().unwrap().get("secureBoot").is_none());
    n.secure_boot = true;
    assert_eq!(n.body().unwrap()["secureBoot"], true);
    n.uefi = false;
    assert!(n.body().unwrap().get("secureBoot").is_none());
    n.uefi = true;
    n.server = "https://lab.example:8006".into();
    assert!(n.body().unwrap().get("secureBoot").is_none());
}

#[test]
fn a_new_machine_becomes_a_request() {
    let mut n = new();
    n.source = Source::File("/run/user/1000/doc/ab/Some System.ISO".into());
    n.tpm = true;
    let body = n.body().unwrap();
    assert_eq!(body["iso"], "/run/user/1000/doc/ab/Some System.ISO");
    assert_eq!((&body["mem"], &body["disk"]), (&"4096M".into(), &"30G".into()));
    assert_eq!(
        (&body["target"], &body["firmware"], &body["tpm"]),
        (&"local".into(), &"uefi".into(), &true.into())
    );
    n.source = Source::Url("https://example.com/disk.qcow2?mirror=x.iso".into());
    assert_eq!(
        n.body().unwrap()["import"],
        "https://example.com/disk.qcow2?mirror=x.iso"
    );
    for i in 0..READY.len() {
        n.source = Source::Ready(i);
        let body = n.body().unwrap();
        assert!(body["iso"].is_string() || body["import"].is_string());
    }
    n.server = "https://lab.example:8006".into();
    n.target = "prod".into();
    n.source = Source::Catalog("fedora".into());
    let body = n.body().unwrap();
    assert_eq!(
        (&body["image"], &body["mem"], &body["target"]),
        (&"fedora".into(), &"4096Mi".into(), &"prod".into())
    );
}

#[test]
fn a_new_machine_that_cannot_work_is_not_sent() {
    let bad = |f: fn(&mut NewMachine)| {
        let mut n = new();
        f(&mut n);
        n.body().is_err()
    };
    assert!(bad(|n| n.name = String::new()));
    assert!(bad(|n| n.name = "My Machine".into()));
    assert!(bad(|n| n.name = "-a".into()));
    assert!(bad(|n| n.source = Source::File(String::new())));
    assert!(bad(|n| n.source = Source::Url("file:///etc/passwd".into())));
    assert!(bad(|n| n.source = Source::Catalog(String::new())));
}

#[test]
fn servers_come_and_go() {
    let mut a = app();
    let new = |url: &str, name: &str| NewServer {
        url: url.into(),
        name: name.into(),
        ..NewServer::default()
    };
    a.add_server(&new("lab:8006", "")).unwrap();
    assert_eq!(
        (&*a.servers[1].id, &*a.servers[1].name),
        ("http://lab:8006", "lab:8006")
    );
    assert!(a.add_server(&new("http://lab:8006/", "again")).is_err());
    assert!(a.add_server(&new("", "")).is_err());
    let edited = NewServer {
        old: Some("http://lab:8006".into()),
        ..new("lab:8006", "Lab")
    };
    a.add_server(&edited).unwrap();
    assert_eq!((a.servers.len(), &*a.servers[1].name), (2, "Lab"));
    a.forget("http://lab:8006", false);
    assert_eq!((a.servers.len(), a.config.servers.len()), (1, 0));
}

#[test]
fn counters_become_rates() {
    let mut a = app();
    let start = Instant::now();
    let at = |s: u64| start + Duration::from_secs(s);
    let d = &mut a.details;
    let stats = |cpu: i64, read: i64| Stats {
        cpu_millis: cpu,
        read_bytes: read,
        ..Stats::default()
    };
    d.measured(stats(1000, 0), at(0));
    assert!(d.history.is_empty(), "one reading is not a rate");
    d.measured(stats(4000, 2048), at(2));
    assert_eq!((d.history[0].cpu, d.history[0].read), (1.5, 1024.0));
    d.measured(stats(10, 0), at(4));
    assert_eq!(d.history[1].cpu, 0.0, "a restart is not negative use");
    for i in 0..100 {
        d.measured(stats(10, 0), at(6 + i));
    }
    assert_eq!(d.history.len(), crate::state::HISTORY);
}

#[test]
fn sizes_and_names() {
    assert_eq!(
        (gib("4G"), gib("512M"), gib("4Gi"), gib("1.5T"), gib("")),
        (4.0, 0.5, 4.0, 1536.0, 0.0)
    );
    assert_eq!(memory(1.5), "1536M");
    assert_eq!(
        (bytes(512.0), bytes(1536.0), bytes(5e9)),
        ("512 B".into(), "1.5 KiB".into(), "4.7 GiB".into())
    );
    let taken = [Share {
        tag: "my-files".into(),
        ..Share::default()
    }];
    assert_eq!(tag("/home/me/My Files/", &taken), "my-files2");
    assert_eq!(tag("/", &[]), "share");
    assert_eq!(status(&vm("a", false, "qemu"), false), "Off");
    assert_eq!(status(&vm("a", true, "qemu"), true), "Paused");
}

#[test]
fn the_engine_does_not_get_its_own_answers_back() {
    let h: Hardware =
        serde_json::from_str(r#"{"cpu":2,"memory":"2G","usb":null,"shares":null,"pending":true}"#).unwrap();
    assert!(h.pending && h.usb.is_empty());
    let sent = serde_json::to_value(&h).unwrap();
    assert!(sent.get("pending").is_none() && sent.get("running").is_none());
}

#[test]
fn a_log_shows_its_newest_lines() {
    assert_eq!(crate::ui::last_lines("a\nb\nc", 2), "b\nc");
    assert_eq!(crate::ui::last_lines("a\nb", 2), "a\nb");
    assert_eq!(crate::ui::last_lines("", 2), "");
}

#[test]
fn a_clipboard_goes_both_ways() {
    use crate::state::Clip;
    let red = rune::ClipboardImage::from_rgba(1, 1, &[255, 0, 0, 255]).unwrap();
    let picture = rune::ClipboardContent::new("").with_image(red);
    for content in [rune::ClipboardContent::new("Grüße"), picture] {
        let clip = Clip::of(&content).unwrap();
        let sent = serde_json::to_string(&clip).unwrap();
        let back: Clip = serde_json::from_str(&sent).unwrap();
        assert!(back.content().unwrap() == content, "{sent}");
    }
    assert!(Clip::of(&rune::ClipboardContent::new("")).is_none());
    let broken: Clip = serde_json::from_str(r#"{"png":"AAAA"}"#).unwrap();
    assert!(broken.content().is_err());
}

/// The app's own server and a real machine. `CORRAL_BIN` names the server; CI
/// builds it first.
#[test]
fn the_engine_runs_a_machine() {
    if std::env::var_os("CORRAL_BIN").is_none() {
        assert!(std::env::var_os("CI").is_none(), "CI must set CORRAL_BIN");
        eprintln!("CORRAL_BIN is not set, so there is no engine to try");
        return;
    }
    let (_engine, client) = crate::engine::Engine::start().unwrap();
    let stranger = api::Client::new(client.base().into(), None);
    assert_eq!(stranger.get::<Vec<Vm>>("/api/vms").unwrap_err().status, 401);

    let name = format!("app-test-{}", std::process::id());
    let disc = std::env::temp_dir().join(format!("{name}.iso"));
    std::fs::write(&disc, vec![0u8; 1 << 20]).unwrap();
    let mut n = new();
    (n.name, n.cpu, n.memory, n.disk, n.uefi) = (format!("{name}-first"), 1, 0.25, 1.0, false);
    n.source = Source::File(disc.to_string_lossy().into_owned());
    client
        .call_slow("POST", "/api/vms", Some(n.body().unwrap()))
        .unwrap();
    let find = || {
        client
            .get::<Vec<Vm>>("/api/vms")
            .unwrap()
            .into_iter()
            .find(|v| v.name == name)
    };
    // It starts under another name, and gets the right one while it is off.
    let first = format!("{name}-first");
    let post = |path: String| client.call_slow("POST", &path, None);
    client
        .call_slow(
            "POST",
            &crate::state::local(&first, "/rename"),
            Some(serde_json::json!({"newName": name})),
        )
        .unwrap();
    let made = find().unwrap();
    let result = (|| {
        post(api::vm_path(&made, "/start"))?;
        let path = crate::state::local(&name, "/hardware");
        let mut h: Hardware = client.get(&path)?;
        assert!(h.disk_used > 0.0 && h.disk_free > 0.0, "{h:?}");
        (h.cpu, h.iso, h.boot_disc) = (2, String::new(), true);
        client.call_slow("PUT", &path, serde_json::to_value(&h).ok())?;
        post(crate::state::local(&name, "/power/pause"))?;
        let h: Hardware = client.get(&path)?;
        let stats: Stats = client.get(&crate::state::local(&name, "/stats"))?;
        let _: crate::hardware::Logs = client.get(&crate::state::local(&name, "/logs"))?;
        let console = crate::wire::open(&client.ws_url(&api::console_path("vnc", &made)), client.token());
        Ok::<_, api::ApiError>((h, stats, console.map(|_| ())))
    })();
    let _ = client.call_slow("DELETE", &api::vm_path(&made, ""), None);
    let _ = std::fs::remove_file(&disc);
    let (h, stats, console) = result.unwrap();
    assert!(h.paused && h.pending && h.running && h.boot_disc, "{h:?}");
    assert!(stats.memory_bytes > 0, "{stats:?}");
    console.unwrap();
    assert!(find().is_none());
}

/// A machine that a test starts, with its engine. It goes when the test ends.
struct Machine {
    client: api::Client,
    vm: Vm,
    _engine: crate::engine::Engine,
}

impl Machine {
    /// Starts one from a disc. `None` without an engine, which CI must have.
    fn start(name: &str, disc: std::path::PathBuf) -> Option<Self> {
        Self::start_with(name, disc, 1.0, &[])
    }

    /// The same, with this much memory in GiB and more in the engine's environment.
    fn start_with(name: &str, disc: std::path::PathBuf, memory: f64, env: &[(&str, &str)]) -> Option<Self> {
        if std::env::var_os("CORRAL_BIN").is_none() {
            assert!(std::env::var_os("CI").is_none(), "CI must set CORRAL_BIN");
            eprintln!("CORRAL_BIN is not set, so there is no engine to try");
            return None;
        }
        // A machine's ports come from its name, and another program can have them.
        (0..5)
            .find_map(|i| {
                let name = format!("app-{name}-{}-{i}", std::process::id());
                Self::try_start(&name, &disc, memory, env)
            })
            .expect("no machine started")
            .into()
    }

    fn try_start(name: &str, disc: &std::path::Path, memory: f64, env: &[(&str, &str)]) -> Option<Self> {
        let (engine, client) = crate::engine::Engine::start_with(env).unwrap();
        let mut n = new();
        (n.name, n.cpu, n.memory, n.disk, n.uefi) = (name.into(), 1, memory, 1.0, false);
        n.source = Source::File(disc.to_string_lossy().into_owned());
        client
            .call_slow("POST", "/api/vms", Some(n.body().unwrap()))
            .unwrap();
        let vms = client.get::<Vec<Vm>>("/api/vms").unwrap();
        let vm = vms.into_iter().find(|v| v.name == name).unwrap();
        let m = Self {
            client,
            vm,
            _engine: engine,
        };
        let path = crate::state::local(name, "/hardware");
        let mut h: Hardware = m.client.get(&path).unwrap();
        h.sound = true;
        let h = serde_json::to_value(&h).ok();
        m.client.call_slow("PUT", &path, h).unwrap();
        let started = m.client.call_slow("POST", &api::vm_path(&m.vm, "/start"), None);
        started.is_ok().then_some(m)
    }

    /// Its own display. `None` if this QEMU has only VNC.
    fn link(&self) -> Option<Link> {
        let path = crate::state::local(&self.vm.name, "/display");
        let socket = within(20, || match self.client.get::<serde_json::Value>(&path) {
            Ok(v) => Some(v["socket"].as_str().map(std::path::PathBuf::from)),
            Err(e) => (e.status == 404).then_some(None),
        });
        socket.map(|s| Link::open(&s).unwrap())
    }

    /// A console over the link, or over VNC. The number counts its pictures.
    fn console(&self, link: Option<&Link>) -> (Console, Arc<AtomicUsize>) {
        let mut c = Console::new(1, self.vm.clone(), Kind::Display);
        let count = Arc::new(AtomicUsize::new(0));
        let (feed, shown, pictures) = (c.feed.clone(), c.feed.clone(), count.clone());
        c.out = Some(match link {
            Some(link) => link.show(0, feed, move |seen| match seen {
                Seen::Failed(e) => panic!("{e}"),
                _ => {
                    shown.queued.store(false, Ordering::Release);
                    pictures.fetch_add(1, Ordering::Release);
                }
            }),
            None => {
                let url = self.client.ws_url(&api::console_path("vnc", &self.vm));
                let token = self.client.token().map(str::to_string);
                crate::wire::connect(url, token, move |e| match e {
                    crate::wire::Event::Data(b) => {
                        let reply = feed.rfb().feed(&b).unwrap();
                        pictures.fetch_add(1, Ordering::Release);
                        reply
                    }

                    _ => Vec::new(),
                })
            }
        });
        within(10, || {
            c.take_frame();
            (c.status == Status::Open && c.screen.0 > 0.0).then_some(())
        });
        (c, count)
    }
}

impl Drop for Machine {
    fn drop(&mut self) {
        let _ = self.client.call_slow("DELETE", &api::vm_path(&self.vm, ""), None);
    }
}

/// Waits for something, and fails after some seconds.
#[track_caller]
fn within<T>(seconds: u64, mut f: impl FnMut() -> Option<T>) -> T {
    let end = Instant::now() + Duration::from_secs(seconds);
    loop {
        if let Some(v) = f() {
            return v;
        }
        assert!(Instant::now() < end, "it did not happen in {seconds} seconds");
        std::thread::sleep(Duration::from_millis(20));
    }
}

/// A disc with a program that clears the screen and shows what is typed.
fn typing_disc() -> Vec<u8> {
    const PROGRAM: [u8; 18] = [
        0xb8, 0x03, 0x00, 0xcd, 0x10, // the text mode, which clears the screen
        0x30, 0xe4, 0xcd, 0x16, // wait for a key
        0xb4, 0x0e, 0xbb, 0x07, 0x00, 0xcd, 0x10, // show it
        0xeb, 0xf3, // again
    ];
    let mut d = vec![0u8; 21 * 2048];
    let mut put = |sector: usize, at: usize, b: &[u8]| d[sector * 2048 + at..][..b.len()].copy_from_slice(b);
    put(16, 0, b"\x01CD001\x01");
    // El Torito: where the catalog is, and in it where the program is.
    put(17, 0, b"\0CD001\x01EL TORITO SPECIFICATION");
    put(17, 0x47, &[19]);
    put(18, 0, b"\xffCD001\x01");
    put(19, 0, &[1]);
    put(19, 0x1c, &[0xaa, 0x55, 0x55, 0xaa]);
    put(19, 0x20, &[0x88, 0, 0, 0, 0, 0, 4, 0, 20]);
    put(20, 0, &PROGRAM);
    d
}

/// How many pixels are not black.
fn lit(c: &Console) -> usize {
    let rfb = c.feed.rfb();
    let (pixels, _) = rfb.screen.rgba.as_chunks::<4>();
    pixels.iter().filter(|p| p[..3] != [0; 3]).count()
}

/// How many pixels changed since the last call. It looks only where the display
/// said so, because the time that this takes is measured too.
fn changes(c: &Console, shown: &mut [u8]) -> usize {
    let mut rfb = c.feed.rfb();
    let (width, mut n) = (rfb.screen.w, 0);
    for [x, y, w, h] in std::mem::take(&mut rfb.screen.dirty) {
        for row in y..y + h {
            let at = (row as usize * width + x as usize) * 4..;
            let (new, old) = (&rfb.screen.rgba[at.clone()], &mut shown[at]);
            let w = w as usize * 4;
            let pixels = new[..w]
                .as_chunks::<4>()
                .0
                .iter()
                .zip(old[..w].as_chunks::<4>().0);
            n += pixels.filter(|(a, b)| a != b).count();
            old[..w].copy_from_slice(&new[..w]);
        }
    }
    n
}

fn type_key(c: &mut Console, sym: u32) {
    c.keys(|_, send| {
        send(sym, true);
        send(sym, false);
    });
}

#[test]
fn a_machine_here_takes_keys_over_its_own_display() {
    let disc = std::env::temp_dir().join(format!("app-typing-{}.iso", std::process::id()));
    std::fs::write(&disc, typing_disc()).unwrap();
    let m = Machine::start("typing", disc.clone());
    // QEMU has it open.
    std::fs::remove_file(&disc).unwrap();
    let Some(m) = m else { return };
    let link = m.link();
    if link.is_none() {
        let help = std::process::Command::new("qemu-system-x86_64")
            .args(["-display", "help"])
            .output()
            .unwrap();
        let has = String::from_utf8_lossy(&help.stdout).lines().any(|l| l == "dbus");
        assert!(!has, "this QEMU has the display, but the machine does not");
        eprintln!("this QEMU has VNC only");
    }
    // Whichever way the first console goes. The firmware writes whole lines, so one
    // letter on an empty screen is the program's answer.
    let (mut c, _) = m.console(link.as_ref());
    let one = |n: usize| (30..200).contains(&n);
    within(60, || {
        let empty = lit(&c) < 30;
        if empty {
            type_key(&mut c, u32::from('W'));
            std::thread::sleep(Duration::from_millis(500));
        }
        (empty && one(lit(&c))).then_some(())
    });
    // The other way still works at the same time: other programs use VNC.
    let (mut vnc, _) = m.console(None);
    type_key(&mut vnc, u32::from('M'));
    let both = |c: &Console| (75..300).contains(&lit(c));
    within(10, || (both(&vnc) && both(&c)).then_some(()));
    if link.is_some() {
        // A console that ends leaves the machine's display to the next one.
        drop(c);
        let (c, _) = m.console(link.as_ref());
        assert!(both(&c));
    }
}

/// From a key to the changed picture, through the app's own code, for QEMU's
/// display and for VNC. Drawing the window comes after both and is not in it.
/// The disc must show what is typed:
/// `CORRAL_BIN=… CORRAL_GUEST_ISO=… cargo test key_to_picture -- --ignored --nocapture`
#[test]
#[ignore = "a measurement that needs a guest"]
fn key_to_picture() {
    let disc = std::env::var_os("CORRAL_GUEST_ISO")
        .expect("CORRAL_GUEST_ISO")
        .into();
    let m = Machine::start("speed", disc).unwrap();
    let link = m.link().expect("this QEMU has no D-Bus display");
    let wait = std::env::var("CORRAL_GUEST_SECONDS").map_or(60, |s| s.parse().unwrap());
    std::thread::sleep(Duration::from_secs(wait));
    // In turns, so a machine that gets slower or faster does so for both.
    let mut times = [Vec::new(), Vec::new()];
    for round in 0..6 {
        let direct = round % 2 == 0;
        let (mut c, count) = m.console(direct.then_some(&link));
        std::thread::sleep(Duration::from_secs(1));
        let mut shown = c.feed.rfb().screen.rgba.clone();
        for i in 0..30u32 {
            let sym = if i % 2 == 0 { u32::from('W') } else { 0xff08 };
            changes(&c, &mut shown);
            let mut seen = count.load(Ordering::Acquire);
            let start = Instant::now();
            type_key(&mut c, sym);
            let took = loop {
                let now = count.load(Ordering::Acquire);
                // The cursor blinks too, and has fewer pixels than a letter.
                if now != seen && changes(&c, &mut shown) > 24 {
                    break Some(start.elapsed());
                }
                seen = now;
                if start.elapsed() > Duration::from_secs(2) {
                    break None;
                }
                std::thread::sleep(Duration::from_micros(100));
            };
            times[usize::from(!direct)].extend(took);
            // Not a multiple of any clock in QEMU.
            std::thread::sleep(Duration::from_millis(203 + u64::from(i * 37 % 61)));
        }
    }
    for (name, mut t) in ["D-Bus", "VNC"].into_iter().zip(times) {
        t.sort();
        assert!(!t.is_empty(), "the guest shows nothing over {name}");
        let ms = |i: usize| t[i.min(t.len() - 1)].as_secs_f64() * 1000.0;
        println!(
            "{name}: {} of 90 keys, median {:.1} ms, 9 of 10 under {:.1} ms, worst {:.1} ms",
            t.len(),
            ms(t.len() / 2),
            ms(t.len() * 9 / 10),
            ms(t.len())
        );
    }
}

/// What the guest of `display/e2e/guest/iso.sh` said on its serial port.
fn serial(m: &Machine) -> String {
    let path = crate::state::local(&m.vm.name, "/logs");
    m.client.get::<crate::hardware::Logs>(&path).unwrap().serial
}

/// Waits until the last that the guest said of an output starts like this.
#[track_caller]
fn guest_has(m: &Machine, output: &str, state: &str) {
    let of = format!("GUEST-MONITOR {output} ");
    within(60, || {
        let log = serial(m);
        let last = log.lines().rev().find_map(|l| l.strip_prefix(&of))?;
        last.starts_with(state).then_some(())
    });
}

/// Takes the pictures of a console until it has this size and shows something.
#[track_caller]
fn takes(c: &mut Console, size: (u16, u16)) {
    takes_lit(c, size, 31);
}

/// The same, with at least this many pixels that are not black.
#[track_caller]
fn takes_lit(c: &mut Console, size: (u16, u16), least: usize) {
    let end = Instant::now() + Duration::from_secs(60);
    loop {
        // As the window does after it has drawn one.
        c.feed.queued.store(false, Ordering::Release);
        c.take_frame();
        if c.screen == (f32::from(size.0), f32::from(size.1)) && lit(c) >= least {
            return;
        }
        assert!(
            Instant::now() < end,
            "the picture is {:?} with {} pixels lit, not {size:?}",
            c.screen,
            lit(c)
        );
        std::thread::sleep(Duration::from_millis(20));
    }
}

/// Types a line on the first console until the guest says that it got it.
#[track_caller]
fn types(m: &Machine, c: &mut Console, word: &str) {
    let said = format!("GUEST-KEYS {word}");
    within(60, || {
        word.chars().for_each(|k| type_key(c, u32::from(k)));
        type_key(c, 0xff0d);
        std::thread::sleep(Duration::from_secs(1));
        serial(m).contains(&said).then_some(())
    });
}

/// Writes the guest's serial log to `CORRAL_MONITOR_SERIAL` when it is dropped.
/// The log goes with the machine, so a copy stays, also after a failure.
struct Keep<'a>(&'a Machine);

impl Drop for Keep<'_> {
    fn drop(&mut self) {
        if let Some(to) = std::env::var_os("CORRAL_MONITOR_SERIAL") {
            let _ = std::fs::write(to, serial(self.0));
        }
    }
}

/// The second monitor (#921) with a real Linux guest and its virtio-gpu driver.
/// The window is not drawn. CI makes the disc:
/// `CORRAL_BIN=… CORRAL_MONITOR_ISO=… cargo test two_monitors -- --ignored`
#[test]
#[ignore = "needs a Linux guest"]
fn a_linux_guest_has_two_monitors() {
    let disc = std::env::var_os("CORRAL_MONITOR_ISO").expect("CORRAL_MONITOR_ISO");
    let env = [("CORRAL_QEMU_MONITORS", "2")];
    let m = Machine::start_with("monitors", disc.into(), 1.0, &env).expect("CORRAL_BIN");
    let _keep = Keep(&m);
    let link = m.link().expect("this QEMU has no D-Bus display");
    assert!(link.has_second());
    within(120, || serial(&m).contains("GUEST-READY").then_some(()));
    guest_has(&m, "Virtual-2", "disconnected");

    // Not larger than the first size of the guest: the console of its kernel
    // keeps the memory that it started with.
    let (mut first, _) = m.console(Some(&link));
    first.always_follow = true;
    first.area = (1024.0, 768.0);
    first.ask_for_size();
    takes(&mut first, (1024, 768));

    // As the second window does: its size turns the monitor on.
    let mut second = Console::new(2, m.vm.clone(), Kind::Display);
    (second.resize_at_start, second.always_follow) = (true, true);
    second.area = (800.0, 600.0);
    let shown = second.feed.clone();
    second.out = Some(link.show(1, second.feed.clone(), move |seen| match seen {
        Seen::Failed(e) => panic!("{e}"),
        _ => shown.queued.store(false, Ordering::Release),
    }));
    takes(&mut second, (800, 600));
    guest_has(&m, "Virtual-2", "connected 800x600");
    takes(&mut first, (1024, 768));
    types(&m, &mut first, "both");

    // As closing the second window does.
    second.out = None;
    guest_has(&m, "Virtual-2", "disconnected");
    guest_has(&m, "Virtual-1", "connected");
    types(&m, &mut first, "one");
}

/// Waits until the last report of the guest's compositor has these monitors,
/// each as `connector=mode`, and these logical monitors, each as `connector*scale`.
/// See `display/e2e/desktop/report.jq`.
#[track_caller]
fn mutter_has(m: &Machine, monitors: &[&str], logical: &[&str]) {
    let end = Instant::now() + Duration::from_secs(60);
    loop {
        let log = serial(m);
        let last = log.lines().rev().find_map(|l| l.strip_prefix("GUEST-MUTTER "));
        let (mut areas, mut outputs): (Vec<_>, Vec<_>) = last
            .unwrap_or_default()
            .split_whitespace()
            .partition(|t| t.starts_with("logical="));
        outputs.sort_unstable();
        // Where the compositor puts each one is its own choice.
        areas.sort_unstable();
        let areas = areas
            .iter()
            .filter_map(|t| t.strip_prefix("logical=")?.split('@').next());
        if outputs == monitors && areas.eq(logical.iter().copied()) {
            return;
        }
        assert!(
            Instant::now() < end,
            "the compositor says {last:?}, not {monitors:?} and {logical:?}"
        );
        std::thread::sleep(Duration::from_millis(200));
    }
}

/// The same under GNOME's compositor (#921): mutter takes the sizes that the
/// windows ask for. It draws no windows of its own here, so its screens are
/// black and only their sizes count. CI makes the disc:
/// `CORRAL_BIN=… CORRAL_DESKTOP_ISO=… cargo test under_a_compositor -- --ignored`
#[test]
#[ignore = "needs a Linux guest with mutter"]
fn a_linux_desktop_has_two_monitors_under_a_compositor() {
    let disc = std::env::var_os("CORRAL_DESKTOP_ISO").expect("CORRAL_DESKTOP_ISO");
    let env = [("CORRAL_QEMU_MONITORS", "2")];
    let m = Machine::start_with("desktop", disc.into(), 3.0, &env).expect("CORRAL_BIN");
    let _keep = Keep(&m);
    let link = m.link().expect("this QEMU has no D-Bus display");
    assert!(link.has_second());
    // The whole system comes from the disc into memory first.
    within(300, || serial(&m).contains("GUEST-MUTTER ").then_some(()));

    let (mut first, _) = m.console(Some(&link));
    first.always_follow = true;
    // Smaller, then larger than the guest's first size, which is 1280x800.
    for (w, h) in [(1024, 768), (1600, 1000)] {
        first.area = (f32::from(w), f32::from(h));
        first.ask_for_size();
        takes_lit(&mut first, (w, h), 0);
        mutter_has(&m, &[&format!("Virtual-1={w}x{h}")], &["Virtual-1*1"]);
    }

    let mut second = Console::new(2, m.vm.clone(), Kind::Display);
    (second.resize_at_start, second.always_follow) = (true, true);
    second.area = (800.0, 600.0);
    let shown = second.feed.clone();
    second.out = Some(link.show(1, second.feed.clone(), move |seen| match seen {
        Seen::Failed(e) => panic!("{e}"),
        _ => shown.queued.store(false, Ordering::Release),
    }));
    takes_lit(&mut second, (800, 600), 0);
    mutter_has(
        &m,
        &["Virtual-1=1600x1000", "Virtual-2=800x600"],
        &["Virtual-1*1", "Virtual-2*1"],
    );
    takes_lit(&mut first, (1600, 1000), 0);

    second.out = None;
    mutter_has(&m, &["Virtual-1=1600x1000"], &["Virtual-1*1"]);
}

const LAB: &str = "https://lab.example:8006";
const DESK: &str = "vm/default/desk-1";
const OFFICE: &str = "vm/default/office";

fn broker_off(status: u16) -> api::ApiError {
    api::ApiError {
        message: "no".into(),
        status,
    }
}

fn desktop(running: bool) -> VdiDesktop {
    VdiDesktop {
        id: DESK.into(),
        member: "build-runner".into(),
        namespace: "default".into(),
        kind: "vm".into(),
        running,
        ..VdiDesktop::default()
    }
}

/// The Desktops page of the lab, with one desktop.
fn desktops(d: VdiDesktop) -> Tester<Corral> {
    tester(|a| {
        fill(a);
        let pool = VdiPool {
            id: "vm/default/office".into(),
            free: 1,
            members: 2,
            ..VdiPool::default()
        };
        a.vdi_listed(LAB, Ok((vec![pool], vec![d])));
        a.show_desktops(LAB);
    })
}

#[test]
fn a_server_without_a_broker_has_no_desktops_page() {
    let mut t = desktops(desktop(false));
    let nav = format!("nav-vdi:{LAB}");
    assert!(t.has(&nav) && t.has("vdi-claim-vm/default/office"));
    // One lost answer does not take the page away.
    t.act(|a, _| a.vdi_listed(LAB, Err(broker_off(0))));
    t.settle();
    assert!(t.has(&nav));
    for status in [404, 401] {
        t.act(|a, _| a.vdi_listed(LAB, Ok((Vec::new(), Vec::new()))));
        t.act(|a, _| a.show_desktops(LAB));
        t.act(move |a, _| a.vdi_listed(LAB, Err(broker_off(status))));
        t.settle();
        assert!(!t.has(&nav) && t.app().desktops_of.is_none(), "{status}");
    }
}

#[test]
fn each_desktop_action_asks_the_broker() {
    let mut t = desktops(VdiDesktop {
        update_ready: "v2".into(),
        ..desktop(false)
    });
    t.click("vdi-claim-vm/default/office");
    t.click(&format!("vdi-start-{DESK}"));
    for (button, asks) in [
        ("update", "Update build-runner?"),
        ("release", "Give back build-runner?"),
    ] {
        let before = t.app().sent.len();
        t.click(&format!("vdi-{button}-{DESK}"));
        assert!(t.reads(asks), "{asks}");
        assert_eq!(t.app().sent.len(), before, "it asks first");
        t.click("response-done");
    }
    t.act(|a, _| a.vdi_listed(LAB, Ok((Vec::new(), vec![desktop(true)]))));
    t.settle();
    t.click(&format!("vdi-open-{DESK}"));
    assert_eq!(
        t.app().sent,
        [
            "POST /api/vdi/pools/vm/default/office/claim",
            "POST /api/vdi/desktops/vm/default/desk-1/start",
            "POST /api/vdi/desktops/vm/default/desk-1/update",
            "POST /api/vdi/desktops/vm/default/desk-1/release",
            "GET /api/vdi/desktops/vm/default/desk-1/connect",
        ]
    );
}

#[test]
fn a_person_knows_what_happens_to_their_files() {
    for (home, says) in [
        (true, "Your home folder stays"),
        (false, "The desktop goes back to its pool"),
    ] {
        let mut t = desktops(VdiDesktop {
            home,
            ..desktop(false)
        });
        t.click(&format!("vdi-release-{DESK}"));
        assert!(t.reads(says), "{says}");
    }
}

#[test]
fn a_desktop_opens_once_as_soon_as_it_runs() {
    let mut t = desktops(desktop(false));
    t.click("vdi-claim-vm/default/office");
    let ticket = t.app().waiting.as_ref().unwrap().ticket;
    t.act(move |a, _| a.claimed(ticket, Ok(desktop(false))));
    assert!(t.app().sent.iter().all(|s| !s.ends_with("/connect")));
    // It runs, but the server's list does not have it yet.
    let all = t.app().server(LAB).unwrap().vms.clone();
    t.act(|a, _| a.listed(LAB, Ok(Vec::new())));
    t.act(|a, _| a.vdi_listed(LAB, Ok((Vec::new(), vec![desktop(true)]))));
    assert!(t.app().sent.iter().all(|s| !s.ends_with("/connect")));
    let again = all.clone();
    t.act(move |a, _| a.listed(LAB, Ok(again)));
    t.act(move |a, _| a.listed(LAB, Ok(all)));
    let asked = t.app().sent.iter().filter(|s| s.ends_with("/connect")).count();
    assert_eq!(asked, 1);
    t.act(move |a, _| a.desktop_console(ticket, Ok(serde_json::json!({"protocol": "vnc"}))));
    t.settle();
    assert_eq!(t.app().vm().map(|v| &*v.name), Some("build-runner"));
    assert!(t.app().console.is_some() && t.app().waiting.is_none());
    // Back on the page, it stays there.
    t.act(|a, _| a.show_desktops(LAB));
    t.act(|a, _| a.vdi_listed(LAB, Ok((Vec::new(), vec![desktop(true)]))));
    assert!(t.app().selected.is_none());
}

#[test]
fn a_desktop_does_not_open_over_something_else() {
    let moves: [fn(&mut Corral); 3] = [
        |a| a.select(None),
        |a| {
            let other = (LAB.into(), a.server(LAB).unwrap().vms[1].key());
            a.select(Some(other));
        },
        |a| a.ask = Some(Ask::Shortcuts),
    ];
    for go in moves {
        let mut t = desktops(desktop(false));
        t.click(&format!("vdi-start-{DESK}"));
        t.act(move |a, _| go(a));
        let at = t.app().selected.clone();
        t.act(|a, _| a.vdi_listed(LAB, Ok((Vec::new(), vec![desktop(true)]))));
        assert!(t.app().selected == at && t.app().waiting.is_none());
        assert!(t.app().sent.iter().all(|s| !s.ends_with("/connect")));
    }
    // The person moved on while the broker chose the console.
    let mut t = desktops(desktop(true));
    t.click(&format!("vdi-open-{DESK}"));
    let ticket = t.app().waiting.as_ref().unwrap().ticket;
    t.act(|a, _| a.select(None));
    t.act(move |a, _| a.desktop_console(ticket, Ok(serde_json::json!({"protocol": "vnc"}))));
    assert!(t.app().selected.is_none());
}

/// The pool without a free desktop, which makes one for the person.
fn making() -> Tester<Corral> {
    let mut t = desktops(desktop(false));
    t.act(|a, _| {
        let pool = VdiPool {
            id: OFFICE.into(),
            scale: Some(VdiScale {
                can_grow: true,
                ..VdiScale::default()
            }),
            ..VdiPool::default()
        };
        a.vdi_listed(LAB, Ok((vec![pool], Vec::new())));
    });
    t.settle();
    t.click(&format!("vdi-claim-{OFFICE}"));
    pool_says(
        &mut t,
        Ok(Claim::Making("Your desktop is being made".into(), Duration::ZERO)),
    );
    t
}

fn pool_says(t: &mut Tester<Corral>, answer: Result<Claim, api::ApiError>) {
    let ticket = t.app().waiting.as_ref().unwrap().ticket;
    t.act(move |a, _| a.pool_answered(ticket, LAB, OFFICE, answer));
    t.settle();
}

fn claims(t: &Tester<Corral>) -> usize {
    t.app().sent.iter().filter(|s| s.ends_with("/claim")).count()
}

#[test]
fn a_person_waits_for_a_desktop_that_the_pool_makes() {
    let mut t = making();
    assert!(t.reads("Your desktop is being made") && t.app().toast.is_none());
    let ticket = t.app().waiting.as_ref().unwrap().ticket;
    t.act(move |a, _| a.ask_again(ticket, LAB, OFFICE));
    assert_eq!(claims(&t), 2);
    // The server restarts: they still wait.
    pool_says(&mut t, Err(broker_off(0)));
    assert!(t.reads("Your desktop is being made") && t.app().toast.is_none());
    pool_says(&mut t, Ok(Claim::Desktop(Box::new(desktop(false)))));
    let w = t.app().waiting.as_ref().unwrap();
    assert!(w.desktop.as_deref() == Some(DESK) && w.making.is_none());
    t.act(|a, _| a.vdi_listed(LAB, Ok((Vec::new(), vec![desktop(true)]))));
    assert!(t.app().sent.iter().any(|s| s.ends_with("/connect")));
}

#[test]
fn nobody_asks_for_a_person_who_stopped_waiting() {
    let mut t = making();
    let ticket = t.app().waiting.as_ref().unwrap().ticket;
    t.click(&format!("vdi-stop-waiting-{OFFICE}"));
    assert!(t.has(&format!("vdi-claim-{OFFICE}")));
    t.act(move |a, _| a.ask_again(ticket, LAB, OFFICE));
    assert_eq!(claims(&t), 1);
    // A pool that refuses says why, and the wait ends.
    let mut t = making();
    pool_says(&mut t, Err(broker_off(403)));
    assert!(t.app().waiting.is_none() && t.app().toast.is_some());
}

#[test]
fn a_desktop_that_updates_cannot_be_opened() {
    for running in [true, false] {
        let mut t = desktops(VdiDesktop {
            updating: true,
            ..desktop(running)
        });
        assert!(t.reads("updating while nobody uses it"));
        for button in ["open", "start", "update"] {
            assert!(!t.has(&format!("vdi-{button}-{DESK}")), "{button}");
        }
        assert!(t.has(&format!("vdi-release-{DESK}")));
    }
}

fn container(running: bool) -> VdiDesktop {
    VdiDesktop {
        id: "ct/default/shell-1".into(),
        member: "shell-1".into(),
        kind: "ct".into(),
        ..desktop(running)
    }
}

fn answers(t: &mut Tester<Corral>, protocol: &'static str) {
    let ticket = t.app().waiting.as_ref().unwrap().ticket;
    t.act(move |a, _| a.desktop_console(ticket, Ok(serde_json::json!({"protocol": protocol}))));
    t.settle();
}

/// The terminal of shell-1 is on screen.
fn has_terminal(t: &mut Tester<Corral>) -> bool {
    let c = t.app().console.as_ref();
    c.is_some_and(|c| c.kind == Kind::Terminal && c.vm.name == "shell-1") && t.has("console")
}

#[test]
fn a_container_desktop_opens_its_terminal_as_soon_as_it_runs() {
    for claim in [true, false] {
        let mut t = desktops(container(false));
        if claim {
            t.click("vdi-claim-vm/default/office");
            let ticket = t.app().waiting.as_ref().unwrap().ticket;
            t.act(move |a, _| a.claimed(ticket, Ok(container(false))));
        } else {
            t.click("vdi-start-ct/default/shell-1");
        }
        assert!(t.reads("Opens when it runs"));
        // A container is not in the server's list of machines.
        t.act(|a, _| a.vdi_listed(LAB, Ok((Vec::new(), vec![container(true)]))));
        t.act(|a, _| a.vdi_listed(LAB, Ok((Vec::new(), vec![container(true)]))));
        let asked = t.app().sent.iter().filter(|s| s.ends_with("/connect")).count();
        assert_eq!(asked, 1, "claim: {claim}");
        answers(&mut t, "terminal");
        assert!(has_terminal(&mut t) && t.app().waiting.is_none());
    }
}

#[test]
fn a_container_terminal_closes_when_the_person_leaves_it() {
    let leaves: [fn(&mut Tester<Corral>); 4] = [
        |t| t.click("desktops-back"),
        |t| t.act(|a, _| a.show_desktops(LAB)),
        |t| t.act(|a, _| a.select(None)),
        |t| t.act(|a, _| a.vdi_listed(LAB, Err(broker_off(404)))),
    ];
    for (n, leave) in leaves.into_iter().enumerate() {
        let mut t = desktops(container(true));
        t.click("vdi-open-ct/default/shell-1");
        answers(&mut t, "terminal");
        assert!(has_terminal(&mut t));
        // A list of machines does not close it.
        t.act(|a, _| a.listed(LAB, Ok(Vec::new())));
        t.settle();
        assert!(has_terminal(&mut t));
        leave(&mut t);
        t.settle();
        assert!(t.app().console.is_none() && !t.has("console"), "{n}");
    }
}

#[test]
fn a_desktop_opens_only_the_console_that_the_broker_chose() {
    for (protocol, kind) in [("terminal", Kind::Terminal), ("rdp", Kind::Remote)] {
        let mut t = desktops(desktop(true));
        t.act(|a, _| {
            let vms = &mut a.server_mut(LAB).unwrap().vms;
            let vm = vms.iter_mut().find(|v| v.name == "build-runner").unwrap();
            vm.capabilities.vnc = true;
            vm.capabilities.tty = true;
            vm.capabilities.rdp = true;
        });
        t.click(&format!("vdi-open-{DESK}"));
        let before = t.app().ids;
        answers(&mut t, protocol);
        assert_eq!(t.app().console.as_ref().map(|c| c.kind), Some(kind));
        assert_eq!(t.app().ids, before + 1, "{protocol}: another console came first");
    }
}

#[test]
fn a_machine_on_a_server_opens_a_folder_of_this_computer() {
    let mut t = tester(crate::scenes::open_remote_folder);
    assert!(t.reads("/home/me/Report") && t.reads("USB Devices of This Computer"));
    t.click("unshare-folder");
    assert!(t.has("share-folder") && t.app().details.folder_shares.is_empty());
    // One that ended says why, and that of another machine is not shown.
    t.act(|a, _| {
        crate::scenes::open_remote_folder(a);
        a.details.usb_ports = None;
        let s = &mut a.details.folder_shares[0];
        (s.active, s.error) = (false, "the VM closed the connection".into());
    });
    t.settle();
    assert!(t.reads("the VM closed the connection") && t.has("share-folder"));
    t.act(|a, _| a.details.folder_shares[0].name = "database".into());
    t.settle();
    assert!(!t.reads("the VM closed the connection"));
    // Nobody allowed it.
    t.act(|a, _| a.servers[1].vms[0].display_folder = false);
    t.settle();
    assert!(!t.reads("Shared Folder"));
}

type Use = fn(&mut Tester<Corral>);

#[test]
fn any_input_cancels_the_notice_of_an_unused_desktop() {
    let told = |t: &Tester<Corral>| t.app().console.as_ref().unwrap().idle.method() == Method::Post;
    let uses: [(&str, Use); 5] = [
        ("a key", |t| {
            // `main` sends each key there first.
            t.runtime().update(|s, tx| {
                let key = rune::Key::Escape;
                let mods = Default::default();
                crate::display::capture(s, &rune::KeyEvent { key, mods }, tx);
            });
        }),
        ("the mouse", |t| {
            let (x, y) = t.runtime().find("idle-lane").unwrap();
            t.runtime().pointer_move(x, y);
            t.runtime().pointer_move(x + 3.0, y);
        }),
        ("a click", |t| t.click("idle-lane")),
        ("the button", |t| t.click("idle-stay")),
        ("full screen", |t| {
            t.act(|a, _| a.full_screen = true);
            t.settle();
            t.click("idle-lane");
        }),
    ];
    for kind in [Kind::Display, Kind::Terminal] {
        for (what, use_it) in uses {
            let mut t = tester(|a| {
                fill(a);
                let key = a.servers[1].vms[0].key();
                a.tab = Tab::Console;
                a.select_console(Some((LAB.into(), key)), Some(kind));
                let c = a.console.as_mut().unwrap();
                c.status = Status::Open;
                c.idle.nobody();
            });
            assert!(t.has("idle-stay") && !told(&t));
            use_it(&mut t);
            t.settle();
            assert!(told(&t) && !t.has("idle-stay"), "{what} on {kind:?}");
            assert!(t.reads("You stay connected"), "{what}");
        }
    }
}

#[test]
fn a_shared_folder_ends_when_the_person_leaves_the_machine() {
    let mut a = app();
    let arrives = |a: &mut Corral, visit, id| a.folder_shared(visit, Ok(serde_json::json!({ "id": id })));
    let ends = |id| format!("DELETE /api/local/folders/remote/{id}");
    crate::scenes::open_remote_folder(&mut a);
    let (machine, visit) = (a.selected.clone(), a.visit);
    arrives(&mut a, visit, 1);
    // The other pages of the machine and full screen are the same visit.
    for tab in [Tab::Console, Tab::Usage, Tab::Hardware] {
        a.show(tab);
    }
    a.full_screen = true;
    a.keep_console();
    a.select(machine.clone());
    assert!(a.sent.is_empty(), "{:?}", a.sent);
    // Another machine.
    a.select(here(&a, 0));
    assert_eq!(a.sent, [ends(1)]);
    // Back to the list, also after the person left before the folder was there.
    a.select(machine.clone());
    let visit = a.visit;
    arrives(&mut a, visit, 2);
    a.select(None);
    assert_eq!(a.sent, [ends(1), ends(2)]);
    arrives(&mut a, visit, 3);
    assert_eq!(a.sent, [ends(1), ends(2), ends(3)]);
    // The same machine again is a new visit.
    a.select(machine.clone());
    arrives(&mut a, visit, 4);
    assert_eq!(a.sent.last(), Some(&ends(4)));
    // The machine goes away, and then its server.
    let server = machine.clone().unwrap().0;
    let visit = a.visit;
    arrives(&mut a, visit, 5);
    a.listed(&server, Ok(Vec::new()));
    assert_eq!(a.sent.last(), Some(&ends(5)));
    let mut a = app();
    crate::scenes::open_remote_folder(&mut a);
    let visit = a.visit;
    arrives(&mut a, visit, 6);
    let server = a.selected.clone().unwrap().0;
    a.forget(&server, false);
    assert_eq!(a.sent, [ends(6)]);
}

#[test]
fn back_in_a_narrow_window_ends_the_shared_folder() {
    let mut a = app();
    crate::scenes::open_remote_folder(&mut a);
    let (server, key) = a.selected.clone().unwrap();
    a.select(None);
    let row = format!("nav-{server}\n{key}");
    let mut t = Tester::new(a, (420.0, 720.0));
    t.click(&row);
    t.act(|a, _| a.folder_shared(a.visit, Ok(serde_json::json!({ "id": 1 }))));
    t.click("back");
    assert_eq!(t.app().sent, ["DELETE /api/local/folders/remote/1"]);
    assert_eq!(t.app().selected, None);
    assert!(t.has(&row), "the list is on screen");
    t.click(&row);
    assert!(t.has("back"), "the machine opens again");
    // A wide window has the list beside the machine.
    t.runtime().set_viewport(SIZE, 1.0);
    t.settle();
    assert!(!t.has("back"));
}

#[test]
fn a_machine_with_a_shared_folder_stays_on_screen_in_a_narrowed_window() {
    let mut t = tester(crate::scenes::open_remote_folder);
    // The share of the scene is off, so the page offers one.
    t.act(|a, _| a.details.folder_shares.clear());
    t.click("share-folder");
    t.runtime().set_viewport((420.0, 720.0), 1.0);
    t.settle();
    assert!(t.has("back") && t.has("share-folder"), "not the list");
}

#[test]
fn a_folder_chosen_after_the_person_left_is_not_shared() {
    let mut a = app();
    crate::scenes::open_remote_folder(&mut a);
    let machine = a.selected.clone();
    let server = machine.clone().unwrap().0;
    a.server_mut(&server).unwrap().client = Some(api::Client::new(server.clone(), None));
    let visit = a.visit;
    a.folder_chosen(visit, "/home/me/Report".into());
    assert_eq!(a.sent, ["POST /api/local/folders/remote"]);
    // Another machine, and then the same one again.
    for next in [here(&a, 0), machine] {
        a.select(next);
        a.folder_chosen(visit, "/home/me/Report".into());
    }
    assert_eq!(a.sent.len(), 1, "{:?}", a.sent);
}

#[test]
fn full_screen_says_why_the_picture_ended() {
    let t = tester(|a| {
        fill(a);
        a.tab = Tab::Console;
        a.select(here(a, 0));
        a.full_screen = true;
        a.console.as_mut().unwrap().status = Status::Closed("No picture.".into());
    });
    assert!(t.has("reconnect"));
}

#[test]
fn match_the_windows_size_stays_on_until_it_is_unchecked() {
    let mut t = tester(|a| open(a, Tab::Console));
    let (out, rx) = crate::wire::Outgoing::test();
    t.act(|a, _| {
        let c = a.console.as_mut().unwrap();
        (c.out, c.status, c.can_resize) = (Some(out), Status::Open, true);
    });
    t.settle();
    let asked = || rx.try_iter().filter(|m| m.first() == Some(&251)).count();
    let full_screen = |t: &mut Tester<Corral>, on| {
        t.act(move |a, _| a.full_screen = on);
        t.settle();
    };
    full_screen(&mut t, true);
    assert_eq!(asked(), 0, "it is off by default");
    full_screen(&mut t, false);
    let item = "keys-Match the Window's Size";
    t.click("keys");
    t.click(item);
    t.settle();
    assert_eq!(asked(), 1, "it asks at once");
    full_screen(&mut t, true);
    assert_eq!(asked(), 1, "and again when the area changes");
    full_screen(&mut t, false);
    asked();
    t.click("keys");
    t.click(item);
    t.settle();
    full_screen(&mut t, true);
    assert_eq!(asked(), 0, "unchecked");
}

#[test]
fn paste_gives_a_picture_only_to_a_guest_that_takes_one() {
    let red = rune::ClipboardImage::from_rgba(1, 1, &[255, 0, 0, 255]).unwrap();
    let picture = rune::ClipboardContent::new("").with_image(red.clone());
    let text = rune::ClipboardContent::new("a");
    let typed: Vec<u8> = [crate::vnc::key(0x61, true), crate::vnc::key(0x61, false)].concat();
    for (kind, can_paste, content, wanted) in [
        (Kind::Remote, true, &picture, crate::vnc::picture(red.png())),
        (Kind::Remote, true, &text, crate::vnc::clipboard("a")),
        (Kind::Display, false, &picture, Vec::new()),
        (Kind::Display, false, &text, typed),
        (Kind::Terminal, true, &picture, Vec::new()),
    ] {
        let (mut t, rx) = open_console(kind, can_paste);
        let board = rune::clipboard::memory();
        t.runtime().use_clipboard(&board);
        board.set_content(content.clone());
        t.click("keys");
        t.click("keys-Paste");
        t.settle();
        let got: Vec<u8> = rx.try_iter().flatten().collect();
        assert_eq!(got, wanted, "{kind:?} {can_paste}");
    }
}

#[test]
fn a_person_copies_the_picture_of_the_guest() {
    let red = rune::ClipboardImage::from_rgba(1, 1, &[255, 0, 0, 255]).unwrap();
    let (mut t, _rx) = open_console(Kind::Remote, true);
    let board = rune::clipboard::memory();
    t.runtime().use_clipboard(&board);
    let png = red.png().to_vec();
    t.act(move |a, _| {
        let c = a.console.as_mut().unwrap();
        c.feed.rfb().copied = Some(crate::vnc::Copied::Picture(png));
        c.take_frame();
    });
    t.settle();
    assert_eq!(board.read_format("image/png"), None, "not before the person asks");
    t.click("keys");
    t.click("keys-Copy the Guest's Clipboard");
    t.settle();
    assert_eq!(board.read_format("image/png"), Some(red.png().to_vec()));
}

fn open_console(kind: Kind, can_paste: bool) -> (Tester<Corral>, std::sync::mpsc::Receiver<Vec<u8>>) {
    let mut t = tester(|a| open(a, Tab::Console));
    let (out, rx) = crate::wire::Outgoing::test();
    t.act(move |a, _| {
        let c = a.console.as_mut().unwrap();
        (c.kind, c.out, c.status, c.can_paste) = (kind, Some(out), Status::Open, can_paste);
    });
    t.settle();
    rx.try_iter().for_each(drop);
    (t, rx)
}

/// An open console of the integrated display, at a server that answers the
/// question about the display with `pods`, one for each time it is asked.
fn displayed(pods: &[&str]) -> (Tester<Corral>, u64, std::sync::mpsc::Receiver<String>) {
    let answers = pods
        .iter()
        .map(|pod| format!(r#"{{"open":true,"display":true,"pod":"{pod}"}}"#))
        .collect();
    let (client, requests) = fake_server(answers);
    let mut t = tester(|a| {
        fill(a);
        let lab = &mut a.servers[1];
        lab.vms[0].integrated_display = true;
        lab.client = Some(client);
        let at = (lab.id.clone(), lab.vms[0].key());
        a.select(Some(at));
        a.keep_console();
    });
    let id = t.app().console.as_ref().unwrap().id;
    t.act(|a, _| a.remote_open(id));
    (t, id, requests)
}

/// A server that gives each request the next of `answers`, and says what came.
fn fake_server(answers: Vec<String>) -> (api::Client, std::sync::mpsc::Receiver<String>) {
    use std::io::{BufRead, BufReader, Write};
    let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let url = format!("http://{}", listener.local_addr().unwrap());
    let (tx, rx) = std::sync::mpsc::channel();
    std::thread::spawn(move || {
        for body in answers {
            let (mut stream, _) = listener.accept().unwrap();
            let mut lines = BufReader::new(&stream).lines().map(Result::unwrap);
            let request = lines.next().unwrap();
            for _ in lines.by_ref().take_while(|l| !l.is_empty()) {}
            drop(lines);
            tx.send(request).unwrap();
            let length = body.len();
            write!(
                stream,
                "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {length}\r\nConnection: close\r\n\r\n{body}"
            )
            .unwrap();
        }
    });
    (api::Client::new(url, None), rx)
}

/// An open session of a server's display with a second monitor, and that
/// monitor in its window.
fn with_two_monitors() -> (Tester<Corral>, u64, u64) {
    let (mut t, first, _requests) = displayed(&["pod", "pod"]);
    t.act(|a, ev| {
        a.console.as_mut().unwrap().vm.display_monitor = true;
        a.open_second_monitor(ev.tx);
    });
    let second = t.app().second.as_ref().expect("a second window").console.id;
    (t, first, second)
}

#[test]
fn the_second_monitor_of_a_server_vm_opens_beside_the_first() {
    let (mut t, first, second) = with_two_monitors();
    assert_ne!(first, second);
    // The first dropped its login when it opened. It is the same kind.
    t.act(|a, _| a.console.as_mut().unwrap().login = Some(Default::default()));
    let app = t.app();
    let target = |c| app.rdp_target(c).expect("a way to the display");
    let one = target(app.console.as_ref().unwrap());
    let two = target(&app.second.as_ref().unwrap().console);
    assert!(
        two.url.starts_with("ws://") && two.url.contains("/api/rdp/"),
        "{}",
        two.url
    );
    assert!(two.url.ends_with("monitor=2"), "{}", two.url);
    assert!(!one.url.contains("monitor="), "{}", one.url);
    assert!(two.integrated && !two.login.sound, "sound comes with the first");
    // Its session ends by itself: the window goes, and the first one stays.
    t.act(move |a, _| a.remote_ended(second, rdp::End::Closed("No monitor.".into())));
    let app = t.app();
    assert!(app.second.is_none());
    assert_eq!(app.console.as_ref().unwrap().status, Status::Open);
    assert!(t.reads("No monitor."));
}

#[test]
fn the_second_monitor_of_a_server_vm_ends_with_the_first_session() {
    let (mut t, first, _) = with_two_monitors();
    t.act(move |a, _| a.remote_ended(first, rdp::End::Closed("Gone.".into())));
    assert!(t.app().second.is_none());
}

#[test]
fn a_display_that_moved_to_another_pod_connects_again() {
    let (mut t, id, requests) = displayed(&["old", "old", "", "new"]);
    t.act(|a, _| {
        a.full_screen = true;
        a.remote_ended(id, rdp::End::Closed("Gone.".into()));
        for attempt in 0..3 {
            a.send_moved(id, attempt);
        }
    });
    let c = t.app().console.as_ref().unwrap();
    assert_ne!(c.id, id, "it is a new session");
    assert_eq!(c.kind, Kind::Display);
    assert!(t.app().full_screen);
    let asked = requests.try_iter().collect::<Vec<_>>();
    assert_eq!(asked.len(), 4);
    assert!(
        asked[0].starts_with("GET /api/vms/") && asked[0].contains("/rdp"),
        "{asked:?}"
    );
}

#[test]
fn a_display_in_the_same_pod_stays_closed() {
    // Another viewer can have taken the console.
    let (mut t, id, requests) = displayed(&["old"; 9]);
    t.act(|a, _| {
        a.remote_ended(id, rdp::End::Closed("Gone.".into()));
        for attempt in 0..=8 {
            a.send_moved(id, attempt);
        }
    });
    let c = t.app().console.as_ref().unwrap();
    assert_eq!((c.id, &c.status), (id, &Status::Closed("Gone.".into())));
    assert_eq!(requests.try_iter().count(), 9);
}

#[test]
fn a_console_closed_or_refused_is_left_alone() {
    let (mut t, id, requests) = displayed(&["old", "new"]);
    t.act(|a, _| {
        a.remote_ended(id, rdp::End::Closed("Gone.".into()));
        a.close_console();
        a.send_moved(id, 0);
    });
    assert!(t.app().console.is_none());
    assert_eq!(requests.try_iter().count(), 1);

    let (mut t, id, requests) = displayed(&["old", "new"]);
    t.act(|a, _| {
        a.remote_ended(id, rdp::End::Refused("No.".into()));
        a.send_moved(id, 0);
    });
    assert_eq!(t.app().console.as_ref().unwrap().id, id);
    assert_eq!(requests.try_iter().count(), 1);
}

#[test]
fn a_remote_desktop_of_the_guest_does_not_connect_again() {
    let (client, requests) = fake_server(vec![r#"{"open":true,"pod":"new"}"#.into()]);
    let mut t = tester(|a| {
        fill(a);
        let lab = &mut a.servers[1];
        lab.vms[0].capabilities.rdp = true;
        lab.client = Some(client);
        let at = (lab.id.clone(), lab.vms[0].key());
        a.select(Some(at));
        a.kind = Some(Kind::Remote);
        a.keep_console();
    });
    let id = t.app().console.as_ref().unwrap().id;
    t.act(|a, _| {
        a.remote_open(id);
        a.remote_ended(id, rdp::End::Closed("Gone.".into()));
        a.send_moved(id, 0);
    });
    assert_eq!(t.app().console.as_ref().unwrap().id, id);
    assert!(requests.try_recv().is_err(), "the server is not asked");
}

/// The sign-in of a guest's own Remote Desktop, on a server that answers
/// `answer` when asked about it.
fn signing_in(answer: &str) -> (Tester<Corral>, u64, std::sync::mpsc::Receiver<String>) {
    let (client, requests) = fake_server(vec![answer.into(); 2]);
    let mut t = tester(|a| {
        fill(a);
        let lab = &mut a.servers[1];
        lab.vms[0].capabilities.rdp = true;
        lab.client = Some(client);
        let at = (lab.id.clone(), lab.vms[0].key());
        a.select(Some(at));
        a.kind = Some(Kind::Remote);
        a.keep_console();
    });
    t.click("sign-in");
    let id = t.app().console.as_ref().unwrap().id;
    (t, id, requests)
}

fn has_card(a: &Corral) -> bool {
    let c = a.console.as_ref().expect("a console");
    let mut c2 = Console::new(c.id, c.vm.clone(), c.kind);
    c2.login = Some(Default::default());
    a.rdp_target(&c2).expect("a way to the guest").card.is_some()
}

#[test]
fn a_card_is_offered_only_if_the_server_says_so() {
    let (t, ..) = signing_in(r#"{"open":true}"#);
    assert!(t.has("remote-sound") && !t.has("remote-card"));
    let (mut t, _, requests) = signing_in(r#"{"open":true,"smartcard":true}"#);
    assert!(requests.try_recv().unwrap().contains("/rdp"));
    assert!(t.has("remote-card"));
    assert!(
        matches!(t.app().ask, Some(Ask::SignIn(_, _, _, false))),
        "off until a person turns it on"
    );
    t.click("remote-card");
    assert!(matches!(t.app().ask, Some(Ask::SignIn(_, _, _, true))));
}

#[test]
fn a_card_that_the_server_did_not_offer_is_not_connected() {
    let (mut t, ..) = signing_in(r#"{"open":true}"#);
    t.act(|a, _| a.sign_in("me".into(), "secret".into(), true, true));
    assert!(!has_card(t.app()));
}

#[test]
fn a_person_connects_a_card_sees_it_and_ends_it() {
    let (mut t, id, _requests) = signing_in(r#"{"open":true,"smartcard":true}"#);
    t.act(|a, _| {
        a.ask = None;
        a.sign_in("me".into(), "secret".into(), true, true);
    });
    assert!(has_card(t.app()));
    // The same sign-in goes on after a person trusts the certificate.
    t.act(|a, _| a.remote_ended(id, rdp::End::Certificate("ab:cd".into())));
    t.settle();
    t.click("trust");
    assert!(has_card(t.app()));
    t.act(|a, _| a.remote_open(id));
    t.settle();
    assert!(t.reads("Smart card connected") && t.has("end-card"));
    // Full screen shows it too.
    t.act(|a, _| a.full_screen = true);
    t.settle();
    assert!(t.has("end-card"));
    t.click("end-card");
    t.settle();
    // The person lands on the sign-in, out of full screen.
    assert!(t.has("sign-in"));
    assert!(!t.app().full_screen);
    let c = t.app().console.as_ref().unwrap();
    assert!(c.id != id && matches!(c.status, Status::SignIn(None)));
    assert!(!has_card(t.app()) && !t.has("end-card"));
}

#[test]
fn a_card_does_not_come_back_by_itself() {
    for again in [false, true] {
        let (mut t, id, _requests) = signing_in(r#"{"open":true,"smartcard":true}"#);
        t.act(|a, _| {
            a.ask = None;
            a.sign_in("me".into(), "secret".into(), true, true);
        });
        t.act(|a, _| match again {
            true => a.reconnect(),
            false => a.remote_ended(id, rdp::End::Closed("Gone.".into())),
        });
        assert!(!has_card(t.app()), "reconnect: {again}");
    }
}

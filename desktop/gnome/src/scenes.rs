//! Pictures of the app with made-up machines, for the documentation and for
//! looking at a change: `cargo run -- --snap out.png --scene hardware`.

use crate::console::Status;
use crate::hardware::{FolderShare, Forward, Hardware, Logs, Share, Usb, UsbPorts, UsbShare};
use crate::model::{Capabilities, Snapshot, VdiDesktop, VdiPool, Vm};
use crate::state::{Ask, Corral, HERE, Server, Tab, Use};
use adw::Shell;

pub fn vm(name: &str, on: bool, backend: &str) -> Vm {
    Vm {
        name: name.into(),
        namespace: if backend == "qemu" { "local" } else { "default" }.into(),
        backend: backend.into(),
        status: if on { "● Running" } else { "○ Stopped" }.into(),
        ready: on,
        running: on,
        cpu: 4,
        mem: "8G".into(),
        disk: "40G".into(),
        capabilities: Capabilities {
            start: true,
            stop: true,
            delete: true,
            tty: backend != "qemu",
            vnc: true,
            metrics: true,
            snapshots: true,
            ..Capabilities::default()
        },
        ..Vm::default()
    }
}

/// Two servers with a few machines.
pub fn fill(a: &mut Corral) {
    let mut lab = Server::new("https://lab.example:8006", "Lab", None);
    lab.vms = vec![
        vm("build-runner", true, "kubevirt"),
        vm("database", true, "kubevirt"),
        vm("old-website", false, "kubevirt"),
    ];
    lab.loaded = true;
    a.servers.push(lab);
    if let Some(here) = a.server_mut(HERE) {
        here.loaded = true;
        here.vms = vec![
            vm("fedora", true, "qemu"),
            vm("windows-11", false, "qemu"),
            vm("debian-test", false, "qemu"),
        ];
    }
}

pub fn open(a: &mut Corral, tab: Tab) {
    fill(a);
    let key = a.server(HERE).map(|s| s.vms[0].key()).unwrap_or_default();
    a.tab = tab;
    a.select(Some((HERE.into(), key)));
    let stick = Usb {
        vendor: 0x781,
        product: 0x5583,
        name: "SanDisk Ultra Fit".into(),
    };
    let key = Usb {
        vendor: 0x1050,
        product: 0x407,
        name: "Yubico YubiKey OTP+FIDO+CCID".into(),
    };
    a.details.usb = vec![stick.clone(), key];
    a.details.hardware = Some(Hardware {
        cpu: 4,
        memory: "8192M".into(),
        iso: "/home/me/Fedora-Workstation-Live.iso".into(),
        sound: true,
        clipboard: true,
        forwards: vec![Forward {
            protocol: "tcp".into(),
            host: 8080,
            guest: 80,
        }],
        shares: vec![Share {
            path: "/home/me/Projects".into(),
            tag: "projects".into(),
            read_only: true,
        }],
        usb: vec![stick],
        pending: true,
        disk_used: 13.4e9,
        disk_free: 212e9,
        ssh_port: 2207,
        running: true,
        ..Hardware::default()
    });
    a.details.snapshots = Some(vec![Snapshot {
        name: "before-upgrade".into(),
        ready: true,
        created: "2026-12-20T18:04:11Z".into(),
        ..Snapshot::default()
    }]);
    a.details.logs = Some(Logs {
        qemu: "2026-12-24T09:12:03+0000 desk qemu: warning: host doesn't support requested feature: CPUID.07H:EDX.md-clear".into(),
        serial: "[    0.000000] Linux version 6.18.4-200.fc43.x86_64\n[    1.204417] virtio_gpu virtio0: [drm] features: +virgl +edid\n[  OK  ] Started gdm.service - GNOME Display Manager.\n\nfedora login:".into(),
    });
    a.details.history = (0..48)
        .map(|i| {
            let wave = (f64::from(i) / 6.0).sin() + 1.2;
            Use {
                cpu: wave * 1.3,
                memory: 3.1e9 + 4e7 * f64::from(i),
                read: if i % 9 < 3 { 4e7 * wave } else { 2e5 },
                write: 9e6 * wave,
            }
        })
        .collect();
    if let Some(c) = &mut a.console {
        let (w, h) = (640u32, 400u32);
        let shade = |x: u32, y: u32| [(40 + x / 8) as u8, (60 + y / 6) as u8, 140, 255];
        c.pixels.set(
            w,
            h,
            (0..h)
                .flat_map(|y| (0..w).flat_map(move |x| shade(x, y)))
                .collect(),
        );
        c.screen = (w as f32, h as f32);
        c.status = Status::Open;
    }
}

/// A machine on a server that has a USB device of this computer.
pub fn open_remote_usb(a: &mut Corral) {
    open(a, Tab::Hardware);
    let vm = a.servers[1].vms[0].clone();
    let (usb, server) = (std::mem::take(&mut a.details.usb), a.servers[1].id.clone());
    a.select(Some((server.clone(), vm.key())));
    a.details.usb_shares = vec![UsbShare {
        id: 1,
        server,
        namespace: vm.namespace,
        name: vm.name,
        device: usb[1].clone(),
        active: true,
        ..UsbShare::default()
    }];
    a.details.usb = usb;
    a.details.usb_ports = Some(Ok(UsbPorts {
        enabled: true,
        ready: true,
        running: true,
        allowed: true,
    }));
}

/// The Desktops page of a server, with an update that waits.
pub fn open_desktops(a: &mut Corral) {
    fill(a);
    let server = a.servers[1].id.clone();
    let pool = |name: &str, free| VdiPool {
        id: format!("vm/default/{name}"),
        name: name.into(),
        namespace: "default".into(),
        kind: "vm".into(),
        mode: "persistent".into(),
        free,
        members: 5,
        home: if name == "office" {
            "20Gi".into()
        } else {
            String::new()
        },
        ..VdiPool::default()
    };
    let desktop = VdiDesktop {
        id: "vm/default/build-runner".into(),
        member: "build-runner".into(),
        pool: "office".into(),
        namespace: "default".into(),
        kind: "vm".into(),
        phase: "Running".into(),
        running: true,
        update_ready: "2".into(),
        ..VdiDesktop::default()
    };
    a.vdi_listed(
        &server,
        Ok((vec![pool("office", 3), pool("lab", 0)], vec![desktop])),
    );
    a.show_desktops(&server);
}

/// The same, with a folder.
pub fn open_remote_folder(a: &mut Corral) {
    open_remote_usb(a);
    let vm = &mut a.servers[1].vms[0];
    vm.display_folder = true;
    let (namespace, name) = (vm.namespace.clone(), vm.name.clone());
    a.details.folder_shares = vec![FolderShare {
        id: 1,
        server: a.servers[1].id.clone(),
        namespace,
        name,
        folder: "/home/me/Report".into(),
        active: true,
        ..FolderShare::default()
    }];
}

type Scene = fn(&mut Shell<Corral>);

pub const ALL: &[(&str, Scene)] = &[
    ("machines", |s| fill(&mut s.app)),
    ("remote-folder", |s| open_remote_folder(&mut s.app)),
    ("empty", |s| {
        if let Some(here) = s.app.server_mut(HERE) {
            here.loaded = true;
        }
    }),
    ("console", |s| open(&mut s.app, Tab::Console)),
    ("idle-notice", |s| {
        open(&mut s.app, Tab::Console);
        if let Some(c) = &mut s.app.console {
            c.idle.nobody();
        }
    }),
    ("smart-card", |s| {
        open(&mut s.app, Tab::Console);
        s.app.card = s.app.console.as_ref().map(|c| c.id);
    }),
    ("usage", |s| open(&mut s.app, Tab::Usage)),
    ("hardware", |s| open(&mut s.app, Tab::Hardware)),
    ("remote-usb", |s| open_remote_usb(&mut s.app)),
    ("desktops", |s| open_desktops(&mut s.app)),
    ("snapshots", |s| open(&mut s.app, Tab::Snapshots)),
    ("logs", |s| open(&mut s.app, Tab::Logs)),
    ("create", |s| {
        fill(&mut s.app);
        s.app.ask_create(HERE);
    }),
    ("delete", |s| {
        fill(&mut s.app);
        s.app.ask = Some(Ask::Delete("fedora".into()));
    }),
];

//! The change to the VM that KubeVirt is about to start.

use anyhow::{Context, Result, bail};
use quick_xml::events::{BytesStart, Event};
use quick_xml::{Reader, Writer};

/// Where the VM finds the D-Bus of this container. KubeVirt shares this folder
/// between the two. It takes each file right in the folder for a hook, so the
/// bus is one folder deeper.
pub const BUS: &str = "unix:path=/var/run/kubevirt-hooks/hook-sidecar-0/display/bus";

/// Where QEMU finds the folder for its D-Bus cookies. See `peer`.
pub const KEYS: &str = "/var/run/kubevirt-hooks/hook-sidecar-0/display/keys";

/// GLib in QEMU reads the folder from here.
const KEYS_ENV: &str = "G_DBUS_COOKIE_SHA1_KEYRING_DIR";

/// Where QEMU opens the port of the guest agent for this container.
pub const PORT: &str = "/var/run/kubevirt-hooks/hook-sidecar-0/display/agent.sock";

/// The port that the guest agent opens.
const AGENT: &str = "com.redhat.spice.0";

/// The port of a folder or a printer that a person shares. In the guest, spice-webdavd opens it.
const FOLDER: &str = "org.spice-space.webdav.0";
const FOLDER_PORT: &str = "/var/run/kubevirt-hooks/hook-sidecar-0/display/folder.sock";

/// Where Corral wrote what a viewer may do.
const ALLOWS: &str = "/metadata/annotations/corral.dev~1display-allows";

/// Puts a D-Bus display in the place of the VNC one, adds the port of the
/// guest agent, a sound card and the way for the sound, and tells QEMU where its cookies go.
///
/// KubeVirt calls the hook more than once for a start, also with what the hook
/// gave before. So a second time adds nothing.
///
/// KubeVirt's own VNC console does not work for this VM then: QEMU can have
/// both, but KubeVirt's libvirt takes one kind of display only for now.
///
/// `vmi` is what the VM asks for, as JSON. If somebody allowed a shared folder
/// or a printer there, the VM gets a port for it. If it does not name a graphics card,
/// it gets virtio: the only one that tells a guest the size of the viewer's
/// window. It has two outputs if somebody allowed a second monitor. Without a driver for it, a guest sees a normal VGA card.
pub fn with_dbus_display(xml: &str, vmi: &str, bus: &str, keys: &str) -> Result<String> {
    let vmi: serde_json::Value = serde_json::from_str(vmi).context("the VMI is not valid JSON")?;
    let chosen = vmi.pointer("/spec/domain/devices/video/type");
    let any_card = chosen.is_none_or(|t| t.as_str().unwrap_or_default().is_empty());
    let allowed = vmi.pointer(ALLOWS).and_then(|a| a.as_str());
    let allows = |word| allowed.is_some_and(|a| a.split(',').any(|w| w == word));
    let mut folder = allows("folder") || allows("printer");
    let heads = if allows("monitor") { "2" } else { "1" };
    let mut video = false;
    let mut reader = Reader::from_str(xml);
    let mut writer = Writer::new(Vec::new());
    let mut skip = 0usize;
    let mut done = false;
    let mut agent = false;
    let mut sound = false;
    let mut pc = false;
    let mut env = xml.contains(KEYS_ENV);
    loop {
        let event = reader.read_event().context("the VM's XML is not valid")?;
        match &event {
            Event::Eof => break,
            Event::Start(e) if e.name().as_ref() == b"video" => video = true,
            Event::End(e) if e.name().as_ref() == b"video" => video = false,
            Event::Start(e) | Event::Empty(e) if any_card && video && plain_vga(e)? => {
                let mut card = BytesStart::new("model");
                card.push_attribute(("type", "virtio"));
                card.push_attribute(("heads", heads));
                writer.write_event(match event {
                    Event::Start(_) => Event::Start(card),
                    _ => Event::Empty(card),
                })?;
                continue;
            }
            Event::Start(e) if skip > 0 || ours(e) => {
                skip += 1;
                continue;
            }
            Event::End(_) if skip > 0 => {
                skip -= 1;
                continue;
            }
            Event::Empty(e) if ours(e) => continue,
            _ if skip > 0 => continue,
            Event::Start(e) | Event::Empty(e) if e.name().as_ref() == b"sound" => sound = true,
            Event::Start(e) if e.name().as_ref() == b"type" => {
                let arch = e.try_get_attribute("arch")?;
                pc |= arch.is_some_and(|a| a.value.as_ref() == b"x86_64");
            }
            Event::Start(e) | Event::Empty(e) if e.name().as_ref() == b"target" => {
                // QEMU takes one port with this name.
                let name = e.try_get_attribute("name")?;
                let is = |port: &str| {
                    name.as_ref()
                        .is_some_and(|n| n.value.as_ref() == port.as_bytes())
                };
                agent |= is(AGENT);
                folder &= !is(FOLDER);
            }
            // Two of these are one too many for KubeVirt.
            Event::Empty(e) if !env && e.name().as_ref() == COMMANDLINE.as_bytes() => {
                env = true;
                writer.write_event(Event::Start(e.borrow()))?;
                variable(&mut writer, keys)?;
                writer.write_event(Event::End(e.to_end()))?;
                continue;
            }
            Event::Start(e) if !env && e.name().as_ref() == COMMANDLINE.as_bytes() => {
                env = true;
                writer.write_event(event.borrow())?;
                variable(&mut writer, keys)?;
                continue;
            }
            Event::End(e) if !env && e.name().as_ref() == b"domain" => {
                writer
                    .create_element(COMMANDLINE)
                    .with_attribute(("xmlns:qemu", "http://libvirt.org/schemas/domain/qemu/1.0"))
                    .write_inner_content(|w| variable(w, keys))?;
            }
            Event::End(e) if e.name().as_ref() == b"devices" => {
                display(&mut writer, bus)?;
                if !agent {
                    port(&mut writer, AGENT, PORT)?;
                }
                if folder {
                    port(&mut writer, FOLDER, FOLDER_PORT)?;
                }
                if pc && !sound {
                    writer
                        .create_element("sound")
                        .with_attribute(("model", "ich9"))
                        .write_empty()?;
                }
                done = true;
            }
            _ => {}
        }
        writer.write_event(event)?;
    }
    if !done {
        bail!("the VM's XML has no <devices>");
    }
    Ok(String::from_utf8(writer.into_inner())?)
}

/// What this program writes anew. A sound card without a way for the sound
/// keeps the VM from starting.
fn ours(e: &BytesStart) -> bool {
    matches!(e.name().as_ref(), b"graphics" | b"audio")
}

/// A card that KubeVirt gives to each VM of a PC.
fn plain_vga(e: &BytesStart) -> Result<bool> {
    let kind = e.try_get_attribute("type")?;
    Ok(e.name().as_ref() == b"model"
        && kind.is_some_and(|t| matches!(t.value.as_ref(), b"vga" | b"bochs")))
}

const COMMANDLINE: &str = "qemu:commandline";

fn variable(w: &mut Writer<Vec<u8>>, keys: &str) -> std::io::Result<()> {
    w.create_element("qemu:env")
        .with_attributes([("name", KEYS_ENV), ("value", keys)])
        .write_empty()?;
    Ok(())
}

fn display(w: &mut Writer<Vec<u8>>, bus: &str) -> Result<()> {
    w.create_element("graphics")
        .with_attributes([("type", "dbus"), ("address", bus)])
        .write_inner_content(|w| {
            w.create_element("audio")
                .with_attribute(("id", "1"))
                .write_empty()?;
            Ok(())
        })?;
    w.create_element("audio")
        .with_attributes([("id", "1"), ("type", "dbus")])
        .write_inner_content(|w| {
            w.create_element("output")
                .with_attributes([("mixingEngine", "yes"), ("fixedSettings", "yes")])
                .write_inner_content(|w| {
                    // The one rate of Opus. QEMU's own choice is 44100.
                    w.create_element("settings")
                        .with_attributes([
                            ("frequency", "48000"),
                            ("channels", "2"),
                            ("format", "s16"),
                        ])
                        .write_empty()?;
                    Ok(())
                })?;
            Ok(())
        })?;
    Ok(())
}

fn port(w: &mut Writer<Vec<u8>>, name: &str, socket: &str) -> Result<()> {
    w.create_element("channel")
        .with_attribute(("type", "unix"))
        .write_inner_content(|w| {
            w.create_element("source")
                .with_attributes([("mode", "bind"), ("path", socket)])
                .write_empty()?;
            w.create_element("target")
                .with_attributes([("type", "virtio"), ("name", name)])
                .write_empty()?;
            Ok(())
        })?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    const VM: &str = r#"<domain type="kvm" xmlns:qemu="http://libvirt.org/schemas/domain/qemu/1.0"><name>a &amp; b</name><os><type arch="x86_64" machine="q35">hvm</type></os><devices><graphics type="vnc"><listen type="socket" socket="/x"></listen></graphics><video><model type="vga"/></video></devices><qemu:commandline/></domain>"#;

    #[test]
    fn the_dbus_display_takes_the_place_of_vnc() {
        let out = with_dbus_display(VM, "{}", "unix:path=/b", "/k").unwrap();
        assert!(
            out.contains(
                r#"<graphics type="dbus" address="unix:path=/b"><audio id="1"/></graphics>"#
            ),
            "{out}"
        );
        assert!(!out.contains("vnc") && !out.contains("listen"), "{out}");
        assert!(out.contains(r#"name="com.redhat.spice.0""#), "{out}");
    }

    #[test]
    fn a_vm_has_one_sound_card() {
        let card = r#"<sound model="ac97"/>"#;
        let has = VM.replace(
            "<video>",
            &format!(r#"{card}<audio id="1" type="none"/><video>"#),
        );
        let out = with_dbus_display(&has, "{}", "b", "k").unwrap();
        assert!(out.contains(card), "{out}");
        assert_eq!(out.matches("<sound").count(), 1, "{out}");
        assert!(!out.contains(r#"type="none""#), "{out}");
        // Other computers have no such card.
        let arm = with_dbus_display(&VM.replace("x86_64", "aarch64"), "{}", "b", "k").unwrap();
        assert!(!arm.contains("<sound"), "{arm}");
    }

    #[test]
    fn qemu_knows_where_its_cookies_go() {
        let env = r#"<qemu:env name="G_DBUS_COOKIE_SHA1_KEYRING_DIR" value="/k"/>"#;
        let arg = r#"<qemu:arg value="-x"/>"#;
        for (has, want) in [
            (
                "",
                format!(
                    r#"<qemu:commandline xmlns:qemu="http://libvirt.org/schemas/domain/qemu/1.0">{env}</qemu:commandline>"#
                ),
            ),
            (
                "<qemu:commandline/>",
                format!("<qemu:commandline>{env}</qemu:commandline>"),
            ),
            (
                &format!("<qemu:commandline>{arg}</qemu:commandline>"),
                format!("<qemu:commandline>{env}{arg}</qemu:commandline>"),
            ),
        ] {
            let vm = VM.replace("<qemu:commandline/>", has);
            let out = with_dbus_display(&vm, "{}", "b", "/k").unwrap();
            assert!(out.contains(&want), "{has}: {out}");
        }
    }

    #[test]
    fn a_second_time_adds_nothing() {
        let once = with_dbus_display(VM, "{}", "unix:path=/b", "/k").unwrap();
        let twice = with_dbus_display(&once, "{}", "unix:path=/b", "/k").unwrap();
        assert_eq!(twice.len(), once.len(), "{twice}");
        for part in [
            AGENT,
            "<graphics",
            "<sound",
            "<audio id=\"1\" type",
            KEYS_ENV,
        ] {
            assert_eq!(twice.matches(part).count(), 1, "{twice}");
        }
    }

    #[test]
    fn everything_else_stays_as_it_was() {
        let out = with_dbus_display(VM, "{}", "b", "k").unwrap();
        for part in ["<name>a &amp; b</name>", "xmlns:qemu="] {
            assert!(out.contains(part), "{part} is missing in {out}");
        }
    }

    #[test]
    fn the_guest_can_follow_the_window() {
        let virtio = r#"<video><model type="virtio" heads="1"/></video>"#;
        for card in ["vga", "bochs"] {
            let vm = VM.replace(r#"type="vga""#, &format!(r#"type="{card}" vram="16384""#));
            let out = with_dbus_display(&vm, "{}", "b", "k").unwrap();
            assert!(out.contains(virtio), "{out}");
            // The VM asked for this one, or it is something else.
            let vmi = r#"{"spec":{"domain":{"devices":{"video":{"type":"vga"}}}}}"#;
            let out = with_dbus_display(&vm, vmi, "b", "k").unwrap();
            assert!(out.contains(card) && !out.contains(virtio), "{out}");
        }
        let vm = VM.replace(r#"type="vga""#, r#"type="ramfb""#);
        let out = with_dbus_display(&vm, "{}", "b", "k").unwrap();
        assert!(out.contains("ramfb"), "{out}");
        assert!(with_dbus_display(VM, "no", "b", "k").is_err());
    }

    #[test]
    fn a_second_monitor_needs_somebody_who_allowed_it() {
        let vmi = |list: &str| {
            format!(r#"{{"metadata":{{"annotations":{{"corral.dev/display-allows":"{list}"}}}}}}"#)
        };
        for (list, heads) in [
            ("", 1),
            ("folder", 1),
            ("monitors", 1),
            ("monitor", 2),
            ("files,monitor", 2),
        ] {
            let card = format!(r#"<video><model type="virtio" heads="{heads}"/></video>"#);
            let out = with_dbus_display(VM, &vmi(list), "b", "k").unwrap();
            assert!(out.contains(&card), "{list}: {out}");
            let twice = with_dbus_display(&out, &vmi(list), "b", "k").unwrap();
            assert!(twice.contains(&card), "{list}: {twice}");
        }
        // The VM's own card stays as it is.
        let own = r#"{"metadata":{"annotations":{"corral.dev/display-allows":"monitor"}},"spec":{"domain":{"devices":{"video":{"type":"vga"}}}}}"#;
        let out = with_dbus_display(VM, own, "b", "k").unwrap();
        assert!(out.contains(r#"<model type="vga"/>"#), "{out}");
    }

    #[test]
    fn a_folder_needs_somebody_who_allowed_it() {
        let vmi = |list: &str| {
            format!(r#"{{"metadata":{{"annotations":{{"corral.dev/display-allows":"{list}"}}}}}}"#)
        };
        for (list, ports) in [
            ("", 0),
            ("files", 0),
            ("folders", 0),
            ("files,folder", 1),
            ("printer", 1),
            ("folder,printer", 1),
        ] {
            let out = with_dbus_display(VM, &vmi(list), "b", "k").unwrap();
            assert_eq!(out.matches(FOLDER).count(), ports, "{list}: {out}");
            let twice = with_dbus_display(&out, &vmi(list), "b", "k").unwrap();
            assert_eq!(twice.matches(FOLDER).count(), ports, "{list}: {twice}");
        }
    }

    #[test]
    fn a_vm_without_devices_is_an_error() {
        assert!(with_dbus_display("<domain/>", "{}", "b", "k").is_err());
        assert!(with_dbus_display("<domain><devices>", "{}", "b", "k").is_err());
    }
}

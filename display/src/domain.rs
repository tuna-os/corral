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

/// The port that the guest agent opens.
const AGENT: &str = "com.redhat.spice.0";

/// Puts a D-Bus display in the place of the VNC one, adds the port of the
/// guest agent for the clipboard, and tells QEMU where its cookies go.
///
/// KubeVirt calls the hook more than once for a start, also with what the hook
/// gave before. So a second time adds nothing.
///
/// KubeVirt's own VNC console does not work for this VM then: QEMU can have
/// both, but KubeVirt's libvirt takes one kind of display only for now.
pub fn with_dbus_display(xml: &str, bus: &str, keys: &str) -> Result<String> {
    let mut reader = Reader::from_str(xml);
    let mut writer = Writer::new(Vec::new());
    let mut skip = 0usize;
    let mut done = false;
    let mut agent = false;
    let mut env = xml.contains(KEYS_ENV);
    loop {
        let event = reader.read_event().context("the VM's XML is not valid")?;
        match &event {
            Event::Eof => break,
            Event::Start(e) if skip > 0 || e.name().as_ref() == b"graphics" => {
                skip += 1;
                continue;
            }
            Event::End(_) if skip > 0 => {
                skip -= 1;
                continue;
            }
            Event::Empty(e) if e.name().as_ref() == b"graphics" => continue,
            _ if skip > 0 => continue,
            Event::Start(e) | Event::Empty(e) if e.name().as_ref() == b"target" => {
                // QEMU takes one port with this name.
                let name = e.try_get_attribute("name")?;
                agent |= name.is_some_and(|n| n.value.as_ref() == AGENT.as_bytes());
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
                    agent_port(&mut writer)?;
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

const COMMANDLINE: &str = "qemu:commandline";

fn variable(w: &mut Writer<Vec<u8>>, keys: &str) -> std::io::Result<()> {
    w.create_element("qemu:env")
        .with_attributes([("name", KEYS_ENV), ("value", keys)])
        .write_empty()?;
    Ok(())
}

fn display(w: &mut Writer<Vec<u8>>, bus: &str) -> Result<()> {
    w.write_event(Event::Empty(
        BytesStart::new("graphics").with_attributes([("type", "dbus"), ("address", bus)]),
    ))?;
    Ok(())
}

fn agent_port(w: &mut Writer<Vec<u8>>) -> Result<()> {
    w.create_element("channel")
        .with_attribute(("type", "qemu-vdagent"))
        .write_inner_content(|w| {
            w.create_element("source").write_inner_content(|w| {
                w.create_element("clipboard")
                    .with_attribute(("copypaste", "yes"))
                    .write_empty()?;
                w.create_element("mouse")
                    .with_attribute(("mode", "client"))
                    .write_empty()?;
                Ok(())
            })?;
            w.create_element("target")
                .with_attributes([("type", "virtio"), ("name", AGENT)])
                .write_empty()?;
            Ok(())
        })?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    const VM: &str = r#"<domain type="kvm" xmlns:qemu="http://libvirt.org/schemas/domain/qemu/1.0"><name>a &amp; b</name><devices><graphics type="vnc"><listen type="socket" socket="/x"></listen></graphics><video><model type="vga"/></video></devices><qemu:commandline/></domain>"#;

    #[test]
    fn the_dbus_display_takes_the_place_of_vnc() {
        let out = with_dbus_display(VM, "unix:path=/b", "/k").unwrap();
        assert!(
            out.contains(r#"<graphics type="dbus" address="unix:path=/b"/>"#),
            "{out}"
        );
        assert!(!out.contains("vnc") && !out.contains("listen"), "{out}");
        assert!(out.contains(r#"name="com.redhat.spice.0""#), "{out}");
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
            let out = with_dbus_display(&vm, "b", "/k").unwrap();
            assert!(out.contains(&want), "{has}: {out}");
        }
    }

    #[test]
    fn a_second_time_adds_nothing() {
        let once = with_dbus_display(VM, "unix:path=/b", "/k").unwrap();
        let twice = with_dbus_display(&once, "unix:path=/b", "/k").unwrap();
        assert_eq!(twice.len(), once.len(), "{twice}");
        for part in [AGENT, "<graphics", KEYS_ENV] {
            assert_eq!(twice.matches(part).count(), 1, "{twice}");
        }
    }

    #[test]
    fn everything_else_stays_as_it_was() {
        let out = with_dbus_display(VM, "b", "k").unwrap();
        for part in [
            "<name>a &amp; b</name>",
            r#"<video><model type="vga"/></video>"#,
            "xmlns:qemu=",
        ] {
            assert!(out.contains(part), "{part} is missing in {out}");
        }
    }

    #[test]
    fn a_vm_without_devices_is_an_error() {
        assert!(with_dbus_display("<domain/>", "b", "k").is_err());
        assert!(with_dbus_display("<domain><devices>", "b", "k").is_err());
    }
}

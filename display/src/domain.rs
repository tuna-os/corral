//! The change to the VM that KubeVirt is about to start.

use anyhow::{Context, Result, bail};
use quick_xml::events::{BytesStart, Event};
use quick_xml::{Reader, Writer};

/// Where the VM finds the D-Bus of this container. KubeVirt shares this folder
/// between the two. It takes each file right in the folder for a hook, so the
/// bus is one folder deeper.
pub const BUS: &str = "unix:path=/var/run/kubevirt-hooks/hook-sidecar-0/display/bus";

/// Puts a D-Bus display in the place of the VNC one, and adds the port of the
/// guest agent for the clipboard.
///
/// KubeVirt's own VNC console does not work for this VM then: QEMU can have
/// both, but KubeVirt's libvirt takes one kind of display only for now.
pub fn with_dbus_display(xml: &str, bus: &str) -> Result<String> {
    let mut reader = Reader::from_str(xml);
    let mut writer = Writer::new(Vec::new());
    let mut skip = 0usize;
    let mut done = false;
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
            Event::End(e) if e.name().as_ref() == b"devices" => {
                display(&mut writer, bus)?;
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

fn display(w: &mut Writer<Vec<u8>>, bus: &str) -> Result<()> {
    w.write_event(Event::Empty(
        BytesStart::new("graphics").with_attributes([("type", "dbus"), ("address", bus)]),
    ))?;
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
                .with_attributes([("type", "virtio"), ("name", "com.redhat.spice.0")])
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
        let out = with_dbus_display(VM, "unix:path=/b").unwrap();
        assert!(
            out.contains(r#"<graphics type="dbus" address="unix:path=/b"/>"#),
            "{out}"
        );
        assert!(!out.contains("vnc") && !out.contains("listen"), "{out}");
        assert!(out.contains(r#"name="com.redhat.spice.0""#), "{out}");
    }

    #[test]
    fn everything_else_stays_as_it_was() {
        let out = with_dbus_display(VM, "b").unwrap();
        for part in [
            "<name>a &amp; b</name>",
            r#"<video><model type="vga"/></video>"#,
            "<qemu:commandline/>",
            "xmlns:qemu=",
        ] {
            assert!(out.contains(part), "{part} is missing in {out}");
        }
    }

    #[test]
    fn a_vm_without_devices_is_an_error() {
        assert!(with_dbus_display("<domain/>", "b").is_err());
        assert!(with_dbus_display("<domain><devices>", "b").is_err());
    }
}

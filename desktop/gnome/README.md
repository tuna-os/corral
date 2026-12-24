# Corral for GNOME

Virtual machines on this computer, and those on your servers, in one GNOME
app. It is drawn with [rune-adwaita](https://github.com/hanthor/rune-adwaita).
The overview follows GNOME Boxes and the usage page follows Resources.

It is new and has no support yet. [#884](https://github.com/tuna-os/corral/issues/884)
has the plan for desktop clients.

## What it does

- **This computer**: makes machines from a disc image, a disk image or a
  download, and runs them with QEMU and KVM. UEFI and TPM 2.0 are there for
  Windows 11.
- **USB devices**: turn on a device on the Hardware page and the machine gets
  it, also while it runs. It gets it again at each start.
- **Hardware**: processors, memory, disk size, CD/DVD, sound, shared folders and
  forwarded ports.
- **Clipboard and files**: copy text and pictures both ways, and drop files on
  the console. The guest needs `spice-vdagent`, or the SPICE guest tools on
  Windows. The guest gets the clipboard only when you paste. A KubeVirt VM with
  Corral's [display](../../display/README.md) copies text only.
- **Console**: in the window or full screen, with every key sent to the guest.
- **Usage**: graphs of processor, memory and disk.
- **Snapshots**, copies, new names, pause, reset and shut down.
- **Logs** of the hypervisor and of the guest's serial port, and screenshots.
- **Servers**: add any `corral web` server. Its machines are in the same list,
  with their console (VNC, terminal or RDP), power and snapshots.
- **USB devices for servers**: a KubeVirt machine on a server can use a USB
  device of this computer. The server must allow it, see
  [USB devices](../../docs/usb.md).

The other hardware settings are for machines on this computer only.

## Install

A release has a file for x86_64:

```sh
flatpak install --user ./corral-x86_64.flatpak
flatpak run io.github.tuna_os.Corral
```

QEMU, the UEFI firmware and the TPM are inside. You need KVM, which most
computers have on. Machines run slowly without it.

### In the Flatpak

- Machines are in `~/.var/app/io.github.tuna_os.Corral`. They are not those of
  the `corral` command.
- **Machines stop when you quit.** The app asks, and shuts them down first.
- The first time that a machine gets a USB device, GNOME asks for permission.
  This needs Flatpak 1.16 and a desktop with the USB portal.

### Outside a Flatpak

USB devices need write access to `/dev/bus/usb`, which is usually for root
only. A udev rule can give it to you. Machines keep running after you quit.

## Run it from the source

```sh
go build -o /tmp/corral .          # in the main folder
cd desktop/gnome
CORRAL_BIN=/tmp/corral cargo run
```

You need QEMU, and `swtpm` for TPM 2.0. The app starts its own `corral web` on
a free local port with a random token, and ends it when you quit.

Build the Flatpak with `flatpak/build.sh`.

## Work on it

```sh
CORRAL_BIN=/tmp/corral cargo test   # without CORRAL_BIN, no real machine is made
cargo clippy --all-targets
cargo fmt
cargo run -- --snap hardware.png --settle --scene hardware   # a picture of a page
```

| File | Contents |
|------|----------|
| `state.rs` | What the app knows, and every action |
| `engine.rs` | The app's own `corral web` |
| `ui.rs`, `asks.rs`, `graph.rs` | Pages, dialogs and graphs |
| `display.rs` | The console, its keys and full screen |
| `hardware.rs` | Types of the [local hardware API](../../docs/api.md) |
| `scenes.rs` | Pages with made-up machines, for pictures and tests |

The API client and the VNC, RDP and terminal code are those of
[`desktop/src`](../src). Both apps must build when they change.

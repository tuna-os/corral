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
- **Printers**: off by default. The guest prints on the printers of this
  computer. See [printers of this computer](../../docs/user-guide.md#printers-of-this-computer-local-vms).
- **Clipboard and files**: copy text and pictures both ways, and drop files on
  the console. The guest needs `spice-vdagent`, or the SPICE guest tools on
  Windows. The guest gets the clipboard only when you paste. A KubeVirt VM with
  Corral's [display](../../display/README.md) copies text and pictures; the
  pictures there have unit tests only so far.
- **Console**: in the window or full screen, with every key sent to the guest.
  For machines on this computer it is [QEMU's own display](#the-console-of-a-local-machine).
- **Usage**: graphs of processor, memory and disk.
- **Snapshots**, copies, new names, pause, reset and shut down.
- **Logs** of the hypervisor and of the guest's serial port, and screenshots.
- **Servers**: add any `corral web` server. Its machines are in the same list,
  with their console (VNC, terminal or RDP), power and snapshots.
- **Desktops**: a server with a [VDI broker](../../docs/vdi.md#self-service-broker) has a Desktops
  page. Get a desktop from a pool, start it, connect to it, update it and give it
  back. After Get or Start, its console opens as soon as it runs, unless you went
  to something else. A container desktop opens its terminal. If nobody uses it, the
  console shows a [notice](../../docs/vdi.md#idle-time) before it closes.
- **A shared folder for servers**: a KubeVirt machine with Corral's display can open
  a folder of this computer, if somebody allowed it. It ends when you leave the
  machine or quit. See
  [a shared folder](../../display/README.md#a-shared-folder).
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

The **Secure Boot** switch of a new machine needs firmware with enrolled keys.
The x86_64 Flatpak has it (from Debian's `ovmf`, with Microsoft's keys).
Without the Flatpak, install it on the host (`edk2-ovmf` on Fedora, `ovmf` on
Debian and Ubuntu).

### In the Flatpak

- Machines are in `~/.var/app/io.github.tuna_os.Corral`. They are not those of
  the `corral` command.
- **Machines stop when you quit.** The app asks, and shuts them down first.
- The first time that a machine gets a USB device, GNOME asks for permission.
  This needs Flatpak 1.16 and a desktop with the USB portal.

- Video from a server's integrated display uses the H.264 decoder of the
  runtime, if there is one. The app has none inside, and gets exact pictures
  without it. See [H.264](../../display/README.md#h264).

### Outside a Flatpak

USB devices need write access to `/dev/bus/usb`, which is usually for root
only. A udev rule can give it to you. Machines keep running after you quit.

## The serial port of a local machine

A new machine has **Terminal** in its menu, on its serial port. The log of the
serial port stays as it is. Machines that you made before do not change.

- The guest needs a login on the port. On Linux, the kernel argument
  `console=ttyS0` gives one.
- One terminal at a time gets the port.
- A machine whose folder has a very long path gets the log only, and no
  **Terminal**: the path of a Unix socket has a limit. A shorter name helps. In
  the Flatpak the folder's path is long already.
- To make a machine with the log only, start the app with
  `CORRAL_QEMU_SERIAL=0` (in the Flatpak:
  `flatpak run --env=CORRAL_QEMU_SERIAL=0 io.github.tuna_os.Corral`).

## The console of a local machine

The app talks to QEMU's D-Bus display. There is no bus and no network: the app
gives QEMU one end of a socket through the machine's QMP socket. QEMU 11.1
shares the memory of the picture; QEMU 8.2 sends a copy.

- The guest gets the size of the window. A Linux guest with `virtio` graphics
  follows it.
- Other consoles do the same while *Match the Window's Size* is checked in the
  **Send Keys** menu. It is off when a console opens. This display follows the
  window whether it is checked or not.
- Some guests have no tablet and need a mouse that moves. Click the console and
  the guest has the mouse. Left Ctrl and left Alt give it back.
- A machine that the app starts sends its sound to the app. It can record from
  your microphone only if you turn that on for the machine: without it, the
  guest's sound card has no input. **It is silent while the app is closed.** A
  machine that the `corral` command starts uses PipeWire or PulseAudio.
- QEMU has one place for such an app. A second one takes it from the first.

### A second monitor

For a KubeVirt VM of a server, turn it on with
`corral display on <vm> --second-monitor` and restart the VM. **Second Monitor**
is then in its menu while its Display console is open, and opens it in a window
of its own, as a second session with Corral's display
([details](../../display/README.md#a-second-monitor)). Unit tests cover this,
not yet a run against a cluster.

For a machine on this computer it is a prototype, off by default.
[Two tests](../../.github/workflows/gnome-monitors.yml) run it with real Linux
guests of QEMU and `virtio` graphics. On a text console, both monitors take
their sizes, keys reach the guest, and it turns the second one off again. Under
`mutter` 46, the compositor of GNOME, the first monitor follows to a smaller and
a larger size, a second logical monitor of the asked size comes beside it, and
it goes again, as `mutter` itself reports. That guest has no GNOME Shell and no
applications, and the test checks no pointer or keys there. Neither test draws
the GTK window. Windows is not tested.
Start the app with `CORRAL_QEMU_MONITORS=2` (in the Flatpak:
`flatpak run --env=CORRAL_QEMU_MONITORS=2 io.github.tuna_os.Corral`). A machine
that you make then has a graphics card with two outputs, and **Second Monitor**
in its menu while its Display console is open. It opens a second window, and the
guest turns the monitor on at that window's size. When you close the window, or
the first console, the guest turns it off.

- Machines that you made before do not change. Machines with 3D graphics and
  consoles over VNC have one monitor.
- A guest that takes positions of the pointer (it has a USB tablet) can put the
  pointer in the wrong place on the second monitor.
- When you quit the app while the window is open, the guest can keep the monitor
  on.

VNC stays on beside it, for the dashboard and `corral vnc`. The app uses VNC
itself when QEMU has no D-Bus display, and for a machine that was started
before Corral had it. On Debian and Ubuntu, the display is in the package
`qemu-system-modules-opengl`.

A machine with 3D graphics (`CORRAL_QEMU_GPU=1`) has no VNC. Its console works
only over this display. It draws the guest's buffer on the GPU as it is, so
the picture can tear. When the window cannot import the buffer, the console says
why: use SSH or the serial terminal then. Not tried on a real QEMU or GPU.

### How fast it is

Time from a key press to the new letter in the app's copy of the screen, in a
Linux text console of 1280×800. It leaves out the drawing of the window, which
is the same for both.

| QEMU | | Median | 90 % are under |
|---|---|---|---|
| 11.1.4 | D-Bus | 12.6 to 15.8 ms | 18.5 to 22.8 ms |
| | VNC | 24.0 to 30.3 ms | 37.9 to 44.1 ms |
| 8.2.2 | D-Bus | 20.3 ms | 29.6 to 33.6 ms |
| | VNC | 27.7 to 29.5 ms | 43.1 to 43.3 ms |

That is the range of three runs with 11.1.4 and two with 8.2.2, with 90 keys
for each display in a run. There was no KVM, and the computer had other work.
To measure yours, with a disc that starts and echoes what you type:

```sh
CORRAL_BIN=/tmp/corral CORRAL_GUEST_ISO=/tmp/guest.iso CORRAL_GUEST_SECONDS=20 \
  CARGO_PROFILE_DEV_OPT_LEVEL=2 cargo test key_to_picture -- --ignored --nocapture
```

`CORRAL_GUEST_SECONDS` is how long the guest needs to start. Without the
optimisation, the app's own work hides the difference.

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
| `vdi.rs` | Desktops from a server's VDI broker |
| `direct.rs`, `direct/` | QEMU's D-Bus display: picture, input, sound and the second monitor |
| `hardware.rs` | Types of the [local hardware API](../../docs/api.md) |
| `scenes.rs` | Pages with made-up machines, for pictures and tests |

The API client and the VNC, RDP and terminal code are those of
[`desktop/src`](../src). Both apps must build when they change.

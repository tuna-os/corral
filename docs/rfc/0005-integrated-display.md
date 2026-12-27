# RFC-0005: A display that is better than SPICE

**Status:** In work. Built: the picture, input and sound of local VMs in the GNOME app, and for KubeVirt the picture, input, sound, clipboard, files and USB devices. The part for KubeVirt is in [`display/`](../../display/README.md). The rest is not built, except where it says so.
**Date:** 2026-12-24
**Tracks:** [#884](https://github.com/tuna-os/corral/issues/884)

## Summary

Use a VM as if it were an app on your own computer: a sharp and fast picture,
sound, a clipboard with images, files that you drop on the window, your USB
devices and your printer. The same for a VM on this computer and one on
KubeVirt.

Do not bring back the SPICE server. Take the three parts that are good today:

1. **QEMU's D-Bus display** for picture, input and sound. It is part of QEMU.
2. **The SPICE guest agent** for what happens inside the guest. Most Linux
   distributions have it, and Windows has it in the SPICE guest tools. It does
   not need SPICE. It is a small protocol on a serial port, and Corral can
   speak it.
3. **RDP** between computers. Corral has a client for it already.

## What we found

- The proposal for KubeVirt is the same. In
  [VDI and KubeVirt](https://video.fosdem.org/2026/h2213/CFCCDQ-vdi-and-kubevirt.vtt)
  (FOSDEM 2026), Victor Toso shows QEMU's D-Bus display with a VNC and an RDP
  server in a container next to it. The talk says that KubeVirt's own VNC is
  "for troubleshooting": all of its data goes through the Kubernetes API, and
  a new protocol needs changes everywhere. With D-Bus, a third party can
  "provide your own container for VDI". Corral can be that third party.
- SPICE cannot return to KubeVirt as it was. CentOS Stream 9 has no SPICE
  server, and KubeVirt builds on it
  ([kubevirt-dev, 2025](https://groups.google.com/g/kubevirt-dev/c/6BuGiCBVrJU)).
- That thread also says that QEMU will remove SPICE. The source of QEMU 11.1.4
  does not list it as deprecated or removed. So SPICE is not dead in QEMU, but
  it has few developers and is not where to build.
- [`qemu-display`](https://gitlab.com/marcandre.lureau/qemu-display) is a Rust
  library for the D-Bus display, with the MIT licence and active development.
  Its `qemu-rdp` server has text clipboard, sound, resizing and USB code. Its
  clipboard is QEMU's own, which carries text only, so ours uses the guest agent.
- **D-Bus is faster than VNC, also without a GPU.** From a key press to the
  first change of the picture, 60 presses each, on the same VM (QEMU 11.1.4,
  virtio-gpu, UEFI shell, no KVM):

  | | Median | 90 % are under |
  |---|---|---|
  | VNC | 30.1 ms | 41.2 ms |
  | D-Bus | 16.6 ms | 20.7 ms |

  The time of the guest is in both. VNC looks for changes with a timer of
  30 ms; D-Bus sends a change when the guest makes it.

  In the GNOME app, from a key press to its copy of the screen, with a Linux text
  console of 1280×800 and 90 presses in each run (no KVM, app built with
  `opt-level=2`, computer busy with other work):

  | QEMU | | Median | 90 % are under |
  |---|---|---|---|
  | 11.1.4, 3 runs | D-Bus | 12.6–15.8 ms | 18.5–22.8 ms |
  | | VNC | 24.0–30.3 ms | 37.9–44.1 ms |
  | 8.2.2, 2 runs | D-Bus | 20.3 ms | 29.6–33.6 ms |
  | | VNC | 27.7–29.5 ms | 43.1–43.3 ms |

  An app that is built without optimisation was slower with D-Bus than with VNC.

## Who works on this already

Several projects use QEMU's D-Bus display. None that we found joins all of it for KubeVirt.

| Project | What it has | State (December 2026) | Licence |
|---|---|---|---|
| [QSM Direct](https://github.com/rdmitry0911/qsm-rd) | For Proxmox, in the browser over WebRTC: H.264 and HEVC on the GPU, sound, microphone, text clipboard, files both ways | Releases in active development; the guest part is for Linux only | GPL-3.0 |
| [Kyber and RDP consoles](https://lore.proxmox.com/pve-devel/20260826074347.1256659-6-alexandre.derumier@groupe-cyllene.com/T/) | For Proxmox: [Kyber](https://gitlab.com/kyber/kyber), the low-latency streaming from VLC developers, and RDP with IronRDP | Patches for discussion, second version of August | Kyber: AGPL-3.0 or commercial |
| [libmks](https://gitlab.gnome.org/GNOME/libmks) and [the new Boxes](https://feborg.es/) | A GTK 4 widget for local VMs with sound, clipboard and GPU buffers; Boxes is moving to it | Beta in August; the newest Boxes tag is 50.2 | LGPL |
| [qemu-display](https://gitlab.com/marcandre.lureau/qemu-display) | Rust library, with a VNC and an RDP server | Active | MIT |
| [VDI and KubeVirt](https://video.fosdem.org/2026/h2213/CFCCDQ-vdi-and-kubevirt.vtt) | The idea and a demo for KubeVirt | We found no KubeVirt proposal or code to use | — |

So we should **not** write a streaming server. We build on `qemu-display`, and
Corral adds what is missing: KubeVirt, the same experience for all backends,
the guest agent, printers, and the sign-in and roles that exist. Before phase 4
we compare QSM's and Kyber's streaming with RDP on a real GPU. Both run as
their own process, so their licences need a decision by a maintainer before we
ship either one.

## The best way for each guest

One protocol is not the best for every guest. Corral chooses, and the person
can choose another one. The first that works wins.

| Guest | On this computer | Over the network |
|---|---|---|
| **Linux** | 1. QEMU's D-Bus display: no video codec at all 2. One window for each app, see [Wayland](#linux-apps-in-their-own-windows) | 1. The integrated display 2. The guest's own RDP server, such as GNOME's 3. VNC |
| **Windows** | 1. D-Bus for the desktop 2. RDP RemoteApp for one window for each app | 1. The guest's own RDP, which knows windows and text and not only pixels 2. The integrated display, for setup, sign-in problems and a guest with no network 3. VNC |
| **macOS** | Only on a Mac, with Apple's Virtualization framework. Corral has no backend for it yet | Apple's Screen Sharing (VNC) |
| **Any, for games** | GPU passthrough, with Looking Glass for Windows | Sunshine in the guest, or Kyber beside it |

- **Windows.** [WinApps and WinBoat](https://www.theregister.com/2026/02/14/winapps_and_winboat/)
  show that RemoteApp works well from Linux. IronRDP has the protocol part
  (`ironrdp-rail`), so our own client can learn it.
- **macOS.** Apple allows macOS guests on Apple hardware only. The fast mode of
  Screen Sharing needs
  [an Apple silicon Mac on both sides](https://support.apple.com/guide/remote-desktop/apdf8e09f5a9/mac),
  says Apple. The Mac that shows its screen does need it, but others have found
  out how the viewer's side works:

  | Project | Licence | What it says |
  |---|---|---|
  | [noVNC-ARD](https://github.com/peetinc/noVNC-ARD) | MPL-2.0 | Works with macOS 27 since October 2026, and is experimental |
  | [iShareScreen](https://github.com/renegadelink/iShareScreen) | AGPL-3.0 | Python, for Windows, Linux and macOS |

  Both describe the same thing: the session starts over VNC on TCP 5900, and
  then HEVC with full colour comes over encrypted UDP on 5900 and 5901, with
  AAC-ELD sound. We can write our own client in Rust from such facts. We do not
  copy code from the AGPL project. Open points: neither says whether a macOS
  *guest* offers this mode, UDP does not go through `kubectl exec` or an SSH
  tunnel, and lost packets leave a damaged picture. So the order is: Apple's own
  sign-in and codec over TCP first, which also helps in a tunnel, and the UDP
  mode after a test with a real Mac. Until then our client uses plain VNC.

## The stream: what is fast

The D-Bus side stays the same whatever we send. So we measured what to send.
1920×1080, on a CPU with 4 cores, no GPU; time to encode, and size of one
picture:

| | Typing | Scrolling | Moving picture |
|---|---|---|---|
| Lossless tiles (QOI with zstd) | **3 ms, 0.1 KiB** | 11 ms, **3 KiB** | 55 ms, 785 KiB |
| RemoteFX, what `qemu-rdp` sends | 4 ms, 1.3 KiB | 17 ms, 80 KiB | 16 ms, 106 KiB |
| H.264 with x264, fastest preset | 5 ms, 0.6 KiB | **6 ms**, 6 KiB | **9 ms, 17 KiB** |
| AV1 with SVT-AV1, preset 12 | 15 ms, 0.2 KiB | 16 ms, 3 KiB | 27 ms, 10 KiB |
| H.264 with OpenH264, tuned for a screen | — | — | 16 ms, 12 KiB |

The pictures are made by a program: a screenshot of Corral that scrolls, and a
soft moving pattern. Real video is harder for every codec. The time for H.264
and AV1 leaves out the change from RGB, except for OpenH264. The quality of
x264 and AV1 was above 46 dB. This is the encoder alone, not the time from key
to screen.

**Decision:** exact tiles for the desktop, and H.264 only for the part that
moves. Neither is good at the other's work. QSM Direct came to the same
answer. RDP can carry both in one session (its graphics pipeline), and
Windows and FreeRDP speak it. IronRDP has it too. So **RDP stays, but not with the codec that `qemu-rdp` uses
today.** What RDP does not have is a transport that is made for games; there we
use Sunshine or Kyber.

**What we built.** We found no ready server that does this for a QEMU display
and that we may ship, so `display/` has its own. It compares the screen with
what the viewer has, in squares of 64 pixels, and decides for each change:

- A part that scrolled is a copy of the viewer's own picture.
- A part that changed goes exactly.
- A part that keeps changing goes as H.264, and exactly once it rests.

Measured at 1920×1080 on the same CPU, from a new picture of the VM to messages
that are ready to send. The pictures are simpler than those in the table above,
so compare the times and not the sizes:

| | Time | Size | At the viewer |
|---|---|---|---|
| Typing | 2 ms | under 1 KiB | exact |
| Scrolling a full screen of text | 10 ms | 1 KiB | exact |
| A film of 1280×720 in the middle | 14 ms | 4 KiB | off by 1 of 255 on average, then exact |

So 60 pictures a second fit on a CPU without a GPU, for one viewer. The tests
use IronRDP's own client. FreeRDP was tested only without H.264, because the
package here is built without it. Windows was not tested.

OpenH264 is fast enough when it is set up for a screen, so we need no GPL
encoder.

**Decision (2026-12-24):** the published image of the display contains an H.264
encoder: Cisco's OpenH264, built from its source, under the BSD licence. H.264 is
covered by patents. Cisco says that it pays for them for the files that it
publishes itself, and a build from source is not one of those files.
`--no-default-features` builds the display without H.264, and then every picture
is exact.

The apps contain no codec. On Linux they decode with FFmpeg's libavcodec if the
computer has one that can, and they tell the server so only after a test picture
decodes. Without it, on macOS and on Windows, they get exact pictures. If a
picture does not decode, the app connects again without H.264.

A film also becomes video when exact pictures arrive slowly. The limit between
two changes is 120 ms and twice the time that the last picture took to the
viewer, 500 ms at most. On a busy machine with 4 cores and no KVM, 1280×720 of
moving bent lines gave 202 pictures in 7.6 s with H.264 and 44 with exact
pictures, with a third of the data. Decoding took 3 ms in the middle case.

## Linux apps in their own windows

Can the windows of a Linux guest go straight to the host's Wayland? Yes, in two
ways. Each app gets a real window on the host, as with WSLg on Windows.

1. **[Waypipe](https://gitlab.freedesktop.org/mstoeckl/waypipe)** passes the
   Wayland messages of an app to the host. It works over `vsock` for a VM on
   this computer and over SSH for a remote one. It handles GPU buffers and can
   send video. Its README names one weakness: large, animated changes give
   delays. Both sides need the program. It is GPL-3.0 and runs as its own
   process.

   ```
   host>  waypipe --vsock -s 1234 client
   guest> waypipe --vsock -s 1234 server gnome-text-editor
   ```

2. **virtio-gpu "cross-domain"** gives the guest a channel to the host's
   Wayland and shares the GPU's memory, so nothing is copied or compressed.
   QEMU has it through
   [rutabaga](https://www.qemu.org/docs/master/system/devices/virtio-gpu.html).
   It is the fastest way, for this computer only. The guest needs a proxy, and
   QEMU must be built with rutabaga. The distributions' packages often are not.

**Decision:** Waypipe first. It works with today's packages and for remote VMs
too. Cross-domain comes later for local VMs with a GPU, behind the same button.

The whole desktop is another matter. The guest's compositor can give its screen
to a server in the guest (PipeWire), and that is what GNOME's RDP and Sunshine
do. It needs a guest that runs, has a network and is set up. The D-Bus display
sees the VM from the first line of its firmware.

**Security.** An app on the host's Wayland can read the clipboard while its
window has focus, and it can draw a window that looks like one of the host's.
So this is off until a person turns it on for a VM, and each window shows the
VM's name.

## Each feature

| Feature | On this computer | On KubeVirt | Part that does it |
|---|---|---|---|
| Picture | Built: shared memory. Not built: the GPU's own buffer | Built: RDP | D-Bus `Listener` |
| Keyboard, mouse, touch | Built, without touch | Built, without touch | D-Bus |
| Sound and microphone | Built. The microphone is off until you turn it on for a VM | Sound is built. The apps and FreeRDP play it, the dashboard does not | D-Bus `Audio` |
| Clipboard: text and images | Built | Built, off by default for each VM. Pictures in our apps have unit tests only | Guest agent |
| Drop files on the window | Built | Built, off by default for each VM, up to 4 GiB | Guest agent, file transfer |
| Copy files out of the guest | Shared folder | Shared folder | See below |
| Shared folder | Built (9p) | WebDAV | `spice-webdavd`, port `org.spice-space.webdav.0` |
| Window size and more monitors | Window size is built. A second monitor is a prototype in the GNOME app, behind `CORRAL_QEMU_MONITORS=2` | Window size is built. A second monitor is opt-in (`corral display on --second-monitor`), as a second RDP connection (`corral display listen --monitor 2`), tested on a cluster with a Linux text console, not a desktop or Windows. The GNOME app has a button (unit tests only). No dashboard or desktop app button yet | D-Bus `SetUIInfo`, guest agent |
| USB devices | Built (USB portal) | Built: `corral usb` and the GNOME app, tested with emulated devices only | `clientPassthrough`, and our own usbredir client |
| Printer | Yes | Yes | IPP, see below |
| Smartcard, security key | As a USB device | As a USB device | — |
| 3D graphics | virtio-gpu | A GPU for the VM | QEMU, KubeVirt |

- QEMU has its own part for the clipboard, and it carries text only. For images
  and files Corral must hold the agent's port itself. Only one of them can.
  On KubeVirt the container beside the VM holds it. It does the clipboard, and
  passes messages about files to Corral over a second `kubectl exec`.
- USB on KubeVirt does not need the integrated display. `corral web` passes it on
  only with `CORRAL_USB=1`.
- The guest agent takes files in. It does not give files out. Dragging out of
  the window needs our own small agent, so it is not in the first phases.
- **Printer.** The SPICE manual has no printing. We can offer the printers of
  the client to the guest with IPP, the standard that needs no drivers. The
  guest sees a network printer. Printing works without a new protocol.

## Fast enough for games?

| Where | How | Guest | Needs |
|---|---|---|---|
| Local, Linux guest | virtio-gpu with Venus (Vulkan) or a DRM native context, and the GPU's buffer over D-Bus | Linux | Linux 6.13 or later on the host |
| Local, Windows guest | GPU passthrough and [Looking Glass](https://looking-glass.io/docs/B7/requirements/) | Windows | Two GPUs |
| Over the network | GPU passthrough, and [Sunshine](https://github.com/LizardByte/Sunshine) in the guest with Moonlight | Both | A GPU for the VM, and a network in the guest |

VNC and RDP are for desktops. For games over a network, start with Sunshine: it
encodes on the GPU in the guest, where the picture already is. Corral can
install it, pair it and open it with one click. Kyber and QSM do the same from
outside the guest, so they need nothing in it. We do not write our own video
protocol.

A fast picture is half of it. Games also need relative mouse movement, a
frame rate that follows the monitor, CPU pinning and huge pages.

## D-Bus or varlink?

Between Corral and QEMU there is no choice: QEMU offers this display over D-Bus
only. The usual worries about D-Bus do not apply. With `-display dbus,p2p=yes`
there is **no bus and no daemon**. It is one socket between two programs, as
with varlink. The picture does not travel in messages; D-Bus hands over the
memory or the GPU buffer once.

Between our own programs we can choose. Varlink is JSON, easy to read and to
debug, and good for "start", "attach this device" and "which printers". It is
wrong for frames. Corral has an HTTP API for those commands already, with
sign-in and roles, and remote servers need that one. A second API next to it
brings nothing today. If systemd's VM tools become a backend, they speak
varlink, and we use it there.

## KubeVirt

KubeVirt 1.9 has [Plugins](https://kubevirt.io/user-guide/cluster_admin/plugins/)
(alpha, behind a feature gate). They replace the hook sidecars of the talk,
which are deprecated. An optional `corral-display` plugin would:

1. change the VM's definition to use the D-Bus display and add the agent's port;
2. run a container beside the VM that turns D-Bus into RDP;
3. let `corral web` reach that container directly, so that no picture goes
   through the Kubernetes API.

It must be possible to turn it on for each VM. VMs without it keep the VNC
console of today.

**Security.** The container can see the screen and type. It must listen only
inside the cluster, accept only Corral, and use a new secret for each session.
The roles of `corral web` decide who may open it. File, USB and printer access
are separate switches, off for servers that other people share. This needs a
review by a maintainer before it is on by default.

What is built: the clipboard and files have a switch each for every VM, and both
are off by default. The container enforces them, and Corral checks files again.
Who may open the console may send files. USB is one switch for the server, off by
default, for who may open the console.

libvirt refuses a VM with a sound card and a D-Bus display unless the definition
has an `<audio>` element. The hook writes it.

## Phases

1. **Local picture, input and sound** over D-Bus in the
   [GNOME client](../../desktop/gnome/README.md). VNC stays for older QEMU.
   *Done when* a key press is on the screen faster than with VNC, and sound
   needs no PulseAudio socket in QEMU. **Built**, and VNC stays on beside it. Not
   tested with KVM or in the Flatpak.
2. **Guest agent**: images on the clipboard, dropped files, window size. In
   Rust, for local VMs first. *Done when* a file dropped on the window is in
   the guest's Downloads folder, on Linux and on Windows.
3. **3D graphics**: virtio-gpu with Venus, and the GPU's buffer straight to the
   window. *Done when* `vkcube` runs at the rate of the monitor. **First part
   built:** a local VM made with `CORRAL_QEMU_GPU=1` has virtio-gpu with Venus
   and OpenGL on its D-Bus display. It has no VNC, because QEMU does not start
   with VNC beside that display, so the dashboard and `corral vnc` show nothing.
   **Second part built:** the GNOME app offers the Display console of such a VM
   on the same computer, over the direct display, with no VNC to fall back on.
   **Third part built:** when the guest draws on the GPU, the window imports its
   buffer (DMABUF) and samples it, with no copy for the usual formats. Nothing
   waits until a frame is read, so the picture can tear. A buffer that the window
   cannot import closes the console with the reason, and SSH and the serial
   terminal are the ways in. Not tried on a real QEMU or GPU: it is not known if
   the pictures of the firmware and the boot loader arrive with OpenGL on. Next:
   measure `vkcube` on a computer with a GPU. Venus needs Linux 6.13 or later
   and virglrenderer 1.0 on the host, and Mesa 24.2 or later in the guest.
   The **GPU probe** workflow (`scripts/gpu-probe.sh`, run by hand) reports
   which of these the GPU runners have, and whether QEMU starts there.
4. **KubeVirt**: the `corral-display` plugin with RDP, clipboard and files.
   **Built** as a hook sidecar. Open: a Windows guest, automatic reconnect of the
   desktop and GNOME apps after a live migration, a try of the clipboard pictures
   of our apps, sound in the dashboard, a real USB device.
5. **Printers and folders**, for both.
6. **Games over the network**: Sunshine set up by Corral.

## Open questions

- Phase 4 depends on an alpha feature. We should tell the KubeVirt developers
  early that we want to build on it.
- KubeVirt's image has QEMU without its D-Bus modules, although CentOS builds
  them (`qemu-kvm-ui-dbus`). The prototype adds them. We should ask KubeVirt to
  include the package. That request, with the question about Plugins, was
  sent on 2026-12-27 as
  [kubevirt/kubevirt#20629](https://github.com/kubevirt/kubevirt/issues/20629);
  [the text sent](0005-kubevirt-proposal.md) is kept here.

# RFC-0005: A display that is better than SPICE

**Status:** Proposed. Nothing here is built, except where it says so.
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
  Its `qemu-rdp` server has text clipboard, sound, resizing and USB code.
- **D-Bus is faster than VNC, also without a GPU.** From a key press to the
  first change of the picture, 60 presses each, on the same VM (QEMU 11.1.4,
  virtio-gpu, UEFI shell, no KVM):

  | | Median | 90 % are under |
  |---|---|---|
  | VNC | 30.1 ms | 41.2 ms |
  | D-Bus | 16.6 ms | 20.7 ms |

  The time of the guest is in both. VNC looks for changes with a timer of
  30 ms; D-Bus sends a change when the guest makes it.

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

## Each feature

| Feature | On this computer | On KubeVirt | Part that does it |
|---|---|---|---|
| Picture | Shared memory, or the GPU's own buffer | RDP | D-Bus `Listener` |
| Keyboard, mouse, touch | Yes | Yes | D-Bus |
| Sound and microphone | Yes | Sound | D-Bus `Audio` |
| Clipboard: text and images | Yes | Yes | Guest agent |
| Drop files on the window | Yes | Yes | Guest agent, file transfer |
| Copy files out of the guest | Shared folder | Shared folder | See below |
| Shared folder | Built (9p) | WebDAV | `spice-webdavd`, port `org.spice-space.webdav.0` |
| Window size and more monitors | Yes | Yes | D-Bus `SetUIInfo`, guest agent |
| USB devices | Built (USB portal) | KubeVirt's `usbredir` | `clientPassthrough` |
| Printer | Yes | Yes | IPP, see below |
| Smartcard, security key | As a USB device | As a USB device | — |
| 3D graphics | virtio-gpu | A GPU for the VM | QEMU, KubeVirt |

- QEMU has its own part for the clipboard, and it carries text only. For images
  and files Corral must hold the agent's port itself. Only one of them can.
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

## Phases

1. **Local picture, input and sound** over D-Bus in the
   [GNOME client](../../desktop/gnome/README.md). VNC stays for older QEMU.
   *Done when* a key press is on the screen faster than with VNC, and sound
   needs no PulseAudio socket in QEMU.
2. **Guest agent**: images on the clipboard, dropped files, window size. In
   Rust, for local VMs first. *Done when* a file dropped on the window is in
   the guest's Downloads folder, on Linux and on Windows.
3. **3D graphics**: virtio-gpu with Venus, and the GPU's buffer straight to the
   window. *Done when* `vkcube` runs at the rate of the monitor.
4. **KubeVirt**: the `corral-display` plugin with RDP, clipboard and files.
5. **Printers and folders**, for both.
6. **Games over the network**: Sunshine set up by Corral.

## Open questions

- Phase 4 depends on an alpha feature. We should tell the KubeVirt developers
  early that we want to build on it.
- Is QEMU's D-Bus display on in KubeVirt's images? The talk's demo suggests it.
  Check it on a cluster first.
- Can `qemu-rdp` send video with H.264? Its README names only RemoteFX.

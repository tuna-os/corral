# corral-display

Shows the screen of a KubeVirt VM over RDP, from outside the guest. The guest
needs no network and no RDP server, and the firmware and the installer are
visible too. This is the prototype of phase 4 in
[RFC-0005](../docs/rfc/0005-integrated-display.md).

> **Experiment.** Do not use it for VMs that matter.

```
 pod of the VM
┌───────────────────────────────────────────┐
│ compute: QEMU ──D-Bus──▶ hook-sidecar:    │   kubectl exec   ┌────────┐
│                          corral-display ◀─┼──────────────────│ Corral │
└───────────────────────────────────────────┘    RDP inside    └────────┘
```

Nothing listens on the network. RDP is on a Unix socket in the pod, and Corral
reaches it with `kubectl exec`. So the right to use `pods/exec` in the
namespace is the right to see and control the screen.

QEMU cannot see processes of another container, so D-Bus's usual proof of who
asks does not work between the two. A cookie in a folder that only they share
takes its place.

## Try it

You need a test cluster with KubeVirt v1.8.2 and x86 nodes. Corral publishes two
images for exactly that version:

| Image | What it is |
|---|---|
| `ghcr.io/tuna-os/corral-display:v1.8.2-0.5.0` | The container beside the VM |
| `ghcr.io/tuna-os/corral-virt-launcher:v1.8.2-0.5.0` | KubeVirt's own launcher with the D-Bus modules that CentOS builds for the same QEMU |

The tag is the version of KubeVirt and the version in `Cargo.toml`. For another
KubeVirt, see [Build the images](#build-the-images).

1. Tell KubeVirt to use the launcher and to allow sidecars. This changes every
   VM that starts afterwards:

   ```sh
   kubectl -n kubevirt set env deployment/virt-operator VIRT_LAUNCHER_IMAGE=ghcr.io/tuna-os/corral-virt-launcher:v1.8.2-0.5.0
   kubectl -n kubevirt patch kubevirt kubevirt --type merge \
     -p '{"spec":{"configuration":{"developerConfiguration":{"featureGates":["Sidecar"]}}}}'
   ```

   The patch replaces your list of feature gates. Add the ones you have.

2. Turn it on for a VM, and restart the VM:

   ```sh
   corral display on desk
   corral restart desk
   corral display status desk
   ```

   Corral refuses if the cluster has KubeVirt's own launcher, because the VM would
   not start, or if the images are for another KubeVirt.

Before you update KubeVirt, remove `VIRT_LAUNCHER_IMAGE` again or set it to the
launcher for the new version. The variable stays through an update, and an old
launcher with a new KubeVirt is not tested.

Now the console of the VM is this display, in the dashboard and in both apps.
Nobody signs in to it. For another RDP client:

```sh
corral display listen desk     # then connect to 127.0.0.1:3390, any user name
```

## KubeVirt versions

No KubeVirt release has a launcher that works with the display as it is.
`qemu-kvm-ui-dbus` is not in the package list of KubeVirt's launcher
([`hack/rpm-deps.sh`](https://github.com/kubevirt/kubevirt/blob/v1.10.0/hack/rpm-deps.sh))
in v1.8.2, v1.9.1, v1.10.0 or `main`, looked at on 2026-12-25.

| KubeVirt | Launcher | State |
|---|---|---|
| v1.8.2 | Corral's, or one that you build, with the `Sidecar` feature gate | Tested, see [What works](#what-works) |
| v1.8.2 | KubeVirt's own | Does not work: the VM would not start, and Corral refuses |
| Any other | Any | Not tested. Corral publishes no images for it |

The [proposal to KubeVirt](../docs/rfc/0005-kubevirt-proposal.md) asks for the
package. It was sent on 2026-12-27 as
[kubevirt/kubevirt#20629](https://github.com/kubevirt/kubevirt/issues/20629).
Until a KubeVirt release ships the modules, use Corral's launcher image
above.

## Clipboard, files and sound

The clipboard, files and a [shared folder](#a-shared-folder) reach further into the
guest than the screen does. Each has its own switch for each VM, and is off without it:

```sh
corral display on desk --clipboard --files
corral restart desk
```

Running the command again replaces all switches. The container keeps to them
itself, whoever connects.

For the clipboard and files, the guest needs the SPICE agent: `spice-vdagent` on Linux, the SPICE guest
tools on Windows. The container adds its port, and a sound card on x86 if the
VM has none.

- **Clipboard**: text and pictures, both ways, for who has the console open.
- **Files**: drop them on the console in the dashboard or an app, choose **Send
  files…**, or use `corral display send desk FILE...`. The agent puts them in
  the guest's Downloads folder. Who may open the console may send. A file can
  have 4 GiB. Folders do not go, nor files out of the guest.
- **Sound**: always on, out of the guest only. There is no microphone.

The size of the guest's screen follows the window of the viewer. That needs a
virtio graphics card. KubeVirt gives a PC a VGA card, so the container changes it.
A guest without a driver for virtio sees a normal VGA card and keeps its size. To
keep the card that you want, name it in `spec.domain.devices.video.type` of the VM.

Only one program can hold the port of the agent. The container holds it, does
the clipboard, and passes on what is about files between the guest and Corral.
Corral reaches that through a second `kubectl exec`.

## A second monitor

A VM can have two monitors. Each is an RDP connection of its own:

```sh
corral display on desk --second-monitor    # once, then restart the VM
corral display listen desk                                   # the first, on 127.0.0.1:3390
corral display listen desk --monitor 2 --addr 127.0.0.1:3391 # the second
```

The guest has the second monitor while somebody views it, at the size of that
viewer's window. Each monitor takes one viewer at a time, and the viewer of one
does not end the viewer of the other. Sound, the clipboard and files stay with
the first. The second needs a virtio graphics card with two outputs. If the VM
names its own card in `spec.domain.devices.video.type`, there is no second
monitor, unless that card has two outputs. It needs images from 0.5.0.

**The pointer.** A USB tablet, which the VMs that Corral creates have, knows no
monitors: a desktop spreads it over both, and a click lands in the wrong place.
So while somebody views the second monitor, the guest agent (`spice-vdagent`)
places the pointer on both. A guest without the agent keeps the tablet, and its
pointer can be wrong on either monitor then. Also, if a guest restarts into a
system without the agent, the pointer may not move until the second viewer
leaves.

If the guest does not take the size of the viewer's window within 5 seconds,
the viewer gets the size that the guest has.

In the GNOME app, **Second Monitor** in the menu of a VM opens it in a window of
its own, while the Display console of the VM is open. Only a running VM that was
turned on with `--second-monitor` has the item. Not for a VM that another Corral
relays. The window closes with the first console.

Clients of Corral's server find such a VM by `displayMonitor` in `/api/vms`, and
open the monitor on `/api/rdp/{ns}/{name}?monitor=2`, with the same access rules
as the first.

The dashboard and the desktop app have no button for the second monitor yet. The
test in a cluster has a Linux text console as its guest: not a desktop, and not
Windows. The GNOME app and the server route have unit tests only.

## When somebody last used the VM

A [VDI pool](../docs/vdi.md#idle-time) can have an idle time. What a client sends is
encrypted up to the container, so Corral asks the container. It answers on a second
socket, `idle.sock`, with one line: `idle` and the whole seconds since a client
last pressed a key or a button, scrolled, touched, or moved the pointer to another
place. It says never which key. All clients count together, whichever way they
came. What a client sends by itself does not count, such as the state of Caps Lock.

The socket is in the container only. The guest cannot read it or change its answer,
and Corral needs the same right as for the screen: `pods/exec`. Images before 0.4.0
do not have it. Corral then cannot measure the use, and such a desktop is never idle.

## A shared folder

The guest can open a folder of your own computer while you want it to. The folder
stays where it is, and the guest reads it over the connection of the console:

```sh
corral display on desk --folder        # once, then restart the VM
corral display share desk ~/report     # until you press Ctrl+C
```

The guest needs `spice-webdavd`: the package `spice-webdavd` on Fedora,
Debian and Ubuntu, or the
[Windows installer](https://www.spice-space.org/download.html). Its service needs
`avahi-daemon` on Linux. In the guest, the folder is at:

- `dav://localhost:9843` in Files of GNOME, under *Other Locations*
- `webdav://localhost:9843` in Dolphin of KDE
- `net use * http://localhost:9843/` on Windows

**Who can see it.** Everyone who is signed in to the guest can open the folder, and
so can each program there. Share a folder that you made for this, not your home.
The guest reads only, unless you add `--write`. Then it can also delete what is
in the folder. It never gets out of the folder: links that lead elsewhere are not
there for it.

The GNOME app shares a folder on the Hardware page of the machine. It ends when
you select another machine or go back to the list, when the machine or its server
goes away, and when you quit. The other pages of the machine and full screen keep
it.

Who may open the console may share a folder. A VM takes one at a time. Through a
[peer](../docs/user-guide.md#backends-contexts-and-peers) it is
`corral display share lab/desk ~/report`.

It is WebDAV over a port of the VM (`org.spice-space.webdav.0`), the same as in
`virt-viewer`. The code is in `pkg/davshare`.

A desktop that `corral bootc create --session-disk` builds from an image without
`spice-webdavd` gets a small program of Corral's own in its place
(`pkg/bootc/sharedfolder.py`, the service `corral-shared-folder`). It needs
`python3` in the image, and no `avahi-daemon`. It is tested in an AlmaLinux 10
server guest, not yet in a real AlmaLinux desktop (see [What works](#what-works)).

## A printer

The guest can print on a printer of your own computer, without a driver:

```sh
corral display on desk --printer                                  # once, then restart the VM
corral display printer desk ipp://localhost/printers/office       # until you press Ctrl+C
```

A Linux desktop that `corral bootc create --session-disk` builds adds the printer
by itself, as the queue `corral`, and removes it some seconds after you press
Ctrl+C. While the queue has a job that is not done, it keeps the queue for up to
an hour after the printer last answered, because a printer may not answer while
it prints. If you share another printer in its place, it makes the queue again
for that one. It does not make it the default printer, and it leaves a queue of that
name alone if it is for another device. This needs `python3` and CUPS (`lpadmin`,
`lpstat`) in the image; the build says when one is missing. The program is
`pkg/bootc/printer.py`, the service `corral-printer`. It has not been tried in a
real desktop VM.

A Windows guest of a local QEMU VM adds this computer's default printer after
you copy [`corral-printer.ps1`](../pkg/ippshare/windows/corral-printer.ps1)
into the guest and run it as administrator with `-Local`:

```powershell
powershell -ExecutionPolicy Bypass -File corral-printer.ps1 -Local
```

Use the by-address `Add-Printer` command in the user guide for a named queue.

In another Linux guest with `spice-webdavd` and CUPS, add it once:

```sh
lpadmin -p corral -E -v ipp://localhost:9843/ipp/print -m everywhere
```

A Windows guest with `spice-webdavd` adds the printer by itself after one step.
Copy [`corral-printer.ps1`](../pkg/ippshare/windows/corral-printer.ps1) into the
guest, and run it once in PowerShell as administrator:

```powershell
powershell -ExecutionPolicy Bypass -File corral-printer.ps1
```

It installs a task that runs as `SYSTEM` at each start of Windows. The task adds
a printer while you share one and removes it afterwards. Windows names it after
the shared printer, not `corral`, and it is not made the default. A job that is
not done keeps the printer for up to an hour, also when you share another printer
in its place; then the task makes it again for that one.

The task changes and removes only the printer that it added, and adds none while
another printer is named `corral`. It takes a new printer as the one that it added
only if its name is one that the shared printer reports: its name, description, or
make and model. If Windows gives it another name, it stays, also after
`-Uninstall`. You can rename the printer later. What the task did is in
`C:\Program Files\Corral\corral-printer.log`. To remove the task and the printer,
run the same command with `-Uninstall`. Corral does not put the script in a
Windows guest itself. `.github/workflows/windows-folder.yml` tests it with Windows
Server 2022 in plain QEMU.

To add the printer by hand instead:

```powershell
Add-Printer -Name corral -IppURL http://localhost:9843/ipp/print
```

Windows wants the `-Name`, but Windows Server 2022 gives the printer the name of
the shared one instead. `Get-Printer` shows it.

The guest reaches this one printer. It cannot see your other printers, or the jobs
of other people in the same queue, and it can cancel only its own. The jobs come
from `corral-guest`. Everyone who is signed in to the guest can print.

It uses the port of the shared folder, so a VM takes a folder or a printer at a time.
The switches say what Corral sends through the port. They are not a wall between the
two for somebody who writes a client of their own: allow neither if nothing may
leave the VM. The code is in `pkg/ippshare`.

## Build the images

```sh
docker build -t REGISTRY/corral-display:dev -f display/Containerfile display
docker build -t REGISTRY/virt-launcher:dbus -f display/Containerfile.launcher display
corral display on desk --image REGISTRY/corral-display:dev
```

To support another KubeVirt, change the two `Containerfile`s,
`launcher-modules.sh`, which has the checksums of QEMU's modules, and the constants
in `pkg/kubevirt/display.go`. To publish a change of the display, raise the version
in `Cargo.toml` and in that file. A tag that is published does not change.

## What works

| | State |
|---|---|
| Picture, keyboard, mouse | Tested by hand with QEMU and FreeRDP, the dashboard and the apps |
| Copies for scrolling | Tested with the apps |
| H.264 for what moves | See [H.264](#h264). Tested with the client of the apps and QEMU. Not yet with an H.264 build of FreeRDP, nor with Windows |
| In a cluster | Tested by `.github/workflows/kubevirt-display.yml` |
| Text and picture clipboard, files | Tested with QEMU and `spice-vdagent` 0.22: FreeRDP, the dashboard, `corral display send`. Text also with our apps. Pictures in our apps have unit tests only, not yet a try with a guest. Not tested with a Windows guest |
| Size of the window | Tested with QEMU, FreeRDP and a Linux text console. With this display, not yet with GNOME (the GNOME app tests `mutter` over QEMU's own display, see [its README](../desktop/gnome/README.md#a-second-monitor)), nor with a Windows guest |
| A shared folder | `display/e2e/folder.sh`, with QEMU and `spice-webdavd` 3.0 on Linux: reading, writing with `--write`, a second one is refused, and it goes away with the command. Also the file client of GNOME (gvfs). The GNOME app has it on the Hardware page, and tests cover that it ends when you leave the machine. `display/e2e/folder.sh` also runs on a cluster in `.github/workflows/kubevirt-display.yml`. `.github/workflows/alma-folder.yml` tests Corral's own program for a desktop without `spice-webdavd` in an AlmaLinux 10 GenericCloud guest of plain QEMU, with SELinux enforcing and the program, udev rule and service as a built desktop gets them: the udev rule starts the service, reading, a write refused when read-only, writing when allowed, and the folder is gone when the computer's side closes it. The requests are `curl`'s: not tested with the file client of GNOME or KDE, in a desktop image, or with such a guest in a cluster. `.github/workflows/windows-folder.yml` tests it with a Windows Server 2022 evaluation guest of plain QEMU and `spice-webdavd` 2.4: reading, a write refused when read-only, writing when allowed, and the folder is gone when the computer's side closes it. Not tested with Windows 10 or 11, or with a Windows guest in a cluster. Not yet with the dashboard and the other app |
| A printer | `e2e/printer.sh`: a Linux guest prints through `spice-webdavd` on a queue of CUPS 2.4, sees only its own job, and cannot cancel the job of somebody else. It runs on a cluster in the same workflow. The program that adds the printer by itself in a desktop of `corral bootc` is tested with a real CUPS and a stand-in printer, not in a desktop VM. `.github/workflows/windows-printer.yml` tests a Windows Server 2025 guest in plain QEMU: `corral-printer.ps1 -Local` adds the default printer, the guest prints, and the task removes it when CUPS stops; `-Uninstall` removes the task. The guest also adds a named queue with the documented by-address `Add-Printer` command and prints through it. `.github/workflows/windows-folder.yml` tests Windows Server 2022 with `spice-webdavd` 2.4: the script adds and removes the printer, the guest prints, and `-Uninstall` removes the task. Not tested with Windows 10 or 11, a Windows guest in a cluster, a physical printer, or restarting a Windows guest with the script installed (for either `-Local` or `spice-webdavd`) |
| Sound | Tested with QEMU 8.2 and 11.1: FreeRDP and the client of our apps. `e2e/agent.sh` checks in a cluster that the tone of a guest reaches FreeRDP, and that the client of our apps plays it through ALSA. The dashboard plays none |
| Clipboard text, files, sound and size of the window in a cluster | `e2e/agent.sh` in the same workflow |
| A second monitor | `e2e/monitors.sh` on a cluster, with two FreeRDP clients and a Linux text console: the second gets the size that it asks for, keys and a new size, and the first keeps its own. Where the pointer lands, and a guest that keeps another size, have unit tests only. Not yet with a desktop on KubeVirt, nor with Windows. The GNOME app has a button: unit tests cover when it shows, the address that it opens and when its window closes, and the server's `?monitor=2`, not a session in a cluster. No button in the dashboard or the desktop app |
| VNC of the same VM | Off: QEMU shows the VM in one place |
| Live migration | The `migration` job of the same workflow moves a VM with the display on to the other worker of a kind cluster with two workers, in software emulation. It uses the published images and `corral display on` without `--image`. The dashboard console connects again by itself, and typing works. The desktop and GNOME apps connect again by themselves too. Only unit tests with a fake server cover the apps, not the cluster `migration` job. The GNOME app's second monitor stays closed |

## H.264

An area that keeps moving, such as a film, can go as H.264. It is sent again
exactly when it rests. This needs a server that encodes and a client that
decodes. If one of them cannot, every picture is exact, and nothing else
changes.

**The server** encodes with Cisco's [OpenH264](https://github.com/cisco/openh264)
2.7.0. The build compiles it from its source, which has the BSD license in
[`NOTICE`](NOTICE), and links it into `corral-display`. The image does not have
the file that Cisco publishes. H.264 is covered by patents. Cisco says that it
pays for them for the files that it publishes itself. A build from source, such
as this one, is not one of those files.

To build without H.264:

```sh
cargo build --release --locked --no-default-features     # in display/
docker build --build-arg BUILD_FLAGS=--no-default-features -t REGISTRY/corral-display:exact -f display/Containerfile display
```

**Both apps** have no codec inside. On Linux they use FFmpeg's libavcodec if
the computer has one that can decode H.264, version 4 to 8. If a picture does
not decode, the app connects again without H.264. On macOS and Windows the
apps get exact pictures.

| Where the app runs | What gives it H.264 |
|---|---|
| Ubuntu 24.04 | `libavcodec60`, with FFmpeg's own decoder. Tested |
| Other distributions | Their libavcodec. Fedora's uses Cisco's OpenH264, which is a package of its own. Not tested |
| Flatpak | The runtime's extension `org.freedesktop.Platform.codecs-extra`. Not tested |

`e2e/film.sh` starts QEMU with a guest that shows a film, and compares what
the client shows with the exact picture. `e2e/film.sh exact` does the same with
a server that has no H.264. One run on a busy machine with 4 cores and no KVM, 500
pictures of 1280x720 with bent lines:

| | Pictures that arrived | Data |
|---|---|---|
| Exact pictures only | 48 in 13.6 s | 13.4 MiB |
| H.264 | 287 in 13.9 s | 5.3 MiB |

A picture took 7 ms to decode in the middle case. The last H.264 picture was
1.0 of 255 away from the exact one on average, and 35 at most. The colours are
BT.709 with the full range, as the specification of RDP's graphics says.

The decoder reads what the server sends, and it runs inside the app. The app
limits a picture to 8192x4320 pixels and 32 MiB. A mistake in FFmpeg itself is
a risk that these limits do not remove, so keep FFmpeg up to date.

The D-Bus and RDP parts come from
[`qemu-display`](https://gitlab.com/marcandre.lureau/qemu-display). See
[`NOTICE`](NOTICE).

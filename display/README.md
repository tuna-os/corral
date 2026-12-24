# corral-display

Shows the screen of a KubeVirt VM over RDP, from outside the guest. The guest
needs no network and no RDP server, and the firmware and the installer are
visible too. This is the prototype of phase 4 in
[RFC-0005](../docs/rfc/0005-integrated-display.md).

> **Experiment.** Corral does not publish these images. Do not use it for VMs
> that matter.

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

You need a test cluster with KubeVirt 1.8, and a registry it can pull from.

1. Build the two images. The second one is KubeVirt's own launcher with the
   D-Bus modules that CentOS builds for the same QEMU:

   ```sh
   docker build -t REGISTRY/corral-display:dev -f display/Containerfile display
   docker build -t REGISTRY/virt-launcher:dbus -f display/Containerfile.launcher display
   ```

2. Tell KubeVirt to use the launcher and to allow sidecars. This changes every
   VM that starts afterwards:

   ```sh
   kubectl -n kubevirt set env deployment/virt-operator VIRT_LAUNCHER_IMAGE=REGISTRY/virt-launcher:dbus
   kubectl -n kubevirt patch kubevirt kubevirt --type merge \
     -p '{"spec":{"configuration":{"developerConfiguration":{"featureGates":["Sidecar"]}}}}'
   ```

   The patch replaces your list of feature gates. Add the ones you have.

3. Turn it on for a VM, and restart the VM:

   ```sh
   corral display on desk --image REGISTRY/corral-display:dev
   corral restart desk
   corral display status desk
   ```

Now the console of the VM is this display, in the dashboard and in both apps.
Nobody signs in to it. For another RDP client:

```sh
corral display listen desk     # then connect to 127.0.0.1:3390, any user name
```

## Clipboard, files and sound

The clipboard and files reach further into the guest than the screen does. Each
has its own switch for each VM, and both are off without it:

```sh
corral display on desk --image REGISTRY/corral-display:dev --clipboard --files
corral restart desk
```

Running the command again replaces both switches. The container keeps to them
itself, whoever connects.

The guest needs the SPICE agent: `spice-vdagent` on Linux, the SPICE guest
tools on Windows. The container adds its port, and a sound card on x86 if the
VM has none.

- **Clipboard**: text and pictures, both ways, for who has the console open.
- **Files**: drop them on the console in the dashboard or an app, choose **Send
  files…**, or use `corral display send desk FILE...`. The agent puts them in
  the guest's Downloads folder. Who may open the console may send. A file can
  have 4 GiB. Folders do not go, nor files out of the guest.
- **Sound**: always on, out of the guest only. There is no microphone.

Only one program can hold the port of the agent. The container holds it, does
the clipboard, and passes on what is about files between the guest and Corral.
Corral reaches that through a second `kubectl exec`.

## What works

| | State |
|---|---|
| Picture, keyboard, mouse | Tested by hand with QEMU and FreeRDP, the dashboard and the apps |
| Copies for scrolling, H.264 for what moves | The apps take the copies, but no H.264 yet: they get exact pictures. H.264 is tested with IronRDP's client. Not yet with an H.264 build of FreeRDP, nor with Windows |
| In a cluster | Tested by `.github/workflows/kubevirt-display.yml` |
| Text and picture clipboard, files | Tested with QEMU and `spice-vdagent` 0.22: FreeRDP, the dashboard, `corral display send`. Text also with our apps, which take no pictures yet. Not tested with a Windows guest |
| Sound | Tested with QEMU 8.2 and 11.1: FreeRDP and the client of our apps. The dashboard plays none |
| All of that in a cluster | `e2e/agent.sh` in the same workflow. Not run in a cluster yet |
| VNC of the same VM | Off: QEMU shows the VM in one place |
| Live migration | Not tested |

The D-Bus and RDP parts come from
[`qemu-display`](https://gitlab.com/marcandre.lureau/qemu-display). See
[`NOTICE`](NOTICE).

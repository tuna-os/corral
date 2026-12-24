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

## What works

| | State |
|---|---|
| Picture, keyboard, mouse | Tested by hand with QEMU and FreeRDP, the dashboard and the apps |
| Copies for scrolling, H.264 for what moves | The apps take the copies, but no H.264 yet: they get exact pictures. H.264 is tested with IronRDP's client. Not yet with an H.264 build of FreeRDP, nor with Windows |
| In a cluster | Tested by `.github/workflows/kubevirt-display.yml` |
| Sound, text clipboard | From `qemu-rdp`; not tested here yet |
| VNC of the same VM | Off: QEMU shows the VM in one place |
| Live migration | Not tested |

The D-Bus and RDP parts come from
[`qemu-display`](https://gitlab.com/marcandre.lureau/qemu-display). See
[`NOTICE`](NOTICE).

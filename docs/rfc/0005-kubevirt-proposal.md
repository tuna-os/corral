# Draft: proposal to KubeVirt for QEMU's D-Bus display

**State:** draft, not sent. It belongs to [RFC-0005](0005-integrated-display.md)
and [#917](https://github.com/tuna-os/corral/issues/917). The maintainer sends it,
as an issue in `kubevirt/kubevirt` or to the kubevirt-dev list. The text below
the line is ready to copy.

---

**Title:** Ship QEMU's D-Bus display modules in virt-launcher

## Request

Please add these CentOS Stream packages to the virt-launcher image, from the
same build as `qemu-kvm-core`:

- `qemu-kvm-ui-dbus`: the D-Bus display
- `qemu-kvm-ui-opengl`: the D-Bus display module loads it
- `qemu-kvm-audio-dbus`: sound over that display

Nothing changes for a VM that does not ask for `<graphics type="dbus">`.

## Why

With QEMU's D-Bus display, a container beside the VM can provide the console:
RDP, sound, a clipboard or another protocol, without a change in KubeVirt for
each of them. The talk
[VDI and KubeVirt](https://video.fosdem.org/2026/h2213/CFCCDQ-vdi-and-kubevirt.vtt)
(FOSDEM 2026) describes this idea.

[Corral](https://github.com/tuna-os/corral/tree/main/display) has a prototype on
KubeVirt v1.8.2: a hook sidecar takes the screen from QEMU over D-Bus and serves
RDP on a Unix socket in the pod. A client reaches it with `kubectl exec`. A test
runs it on a cluster.

The only change to KubeVirt's launcher is these modules and the libraries that
they need. Without them, a cluster administrator has to replace
`VIRT_LAUNCHER_IMAGE` for every VM and build a new image for each KubeVirt
release. Few will do that.

## Cost

The three modules are small: less than 1 MB installed, together, in
`10.1.0-10.el9` for x86_64. Their dependencies are the larger part. The launcher
has no Mesa or libepoxy today, and `qemu-kvm-ui-opengl` requires
`mesa-dri-drivers`, `mesa-libEGL`, `mesa-libGL`, `libgbm` and `libepoxy`. We have
not measured how much the image grows with all of them.

Corral's image copies only the modules and the shared libraries that they link
to, without the Mesa drivers. It works without a GPU.

## Questions

1. Would you accept the packages in virt-launcher? If the size of Mesa is the
   problem, what would be acceptable: another image, or a build option?
2. Hook sidecars are deprecated, so we want to move to
   [Plugins](https://kubevirt.io/user-guide/cluster_admin/plugins/). Today our
   sidecar changes the domain, runs beside QEMU, and shares with it a folder for
   the D-Bus socket and the sockets of the guest's ports. Our reading is that a
   `GuestDefinition` hook changes the domain, a `MutatingAdmissionPolicy` adds
   the container, and `kubevirt-plugin-sockets` is the shared folder. Is that a
   use of Plugins that you intend to support, also for sockets that are not hook
   sockets?
3. In which release do you expect Plugins to leave alpha?

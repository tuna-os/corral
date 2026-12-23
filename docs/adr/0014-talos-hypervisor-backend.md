# ADR-0014: Talos Hypervisor as a backend

**Status:** proposed
**Date:** 2026-12-23

## Context

Talos Linux 1.15 can run virtual machines without Kubernetes. A VM is a
`VirtualMachineConfig` document in the machine configuration of one host. The
`libvirtd` system extension runs it, and `talosctl` drives it.

Sidero sells a second product, **Talos Director**. It adds clusters, high
availability, snapshots and live migration. Director has its own API and its
own host agent. It does not use the Talos Hypervisor API, so this backend does
not reach it. Director is follow-up work.

## Decision

**In-tree, through `talosctl`.** ADR-0007 puts compute backends in core.
`pkg/talos` runs `talosctl` through `shell.Runner`, as `pkg/libvirt` runs
`virsh`. Corral gets no gRPC or Talos dependency.

**One context is one host.** The context value is a node address. Most
`talosctl hypervisor` commands accept exactly one node, and a VM belongs to one
machine configuration. A fleet of hosts is a list of contexts.

**No secrets in Corral.** The client certificate stays in the talosconfig file.

**A change never reboots the host.** Each patch uses `--mode=no-reboot`. Talos
refuses a patch that needs a reboot, and Corral shows that refusal.

**Create refuses leftover disks.** Talos names a volume `VM__DISK.FORMAT` and
adopts a volume that already has that name. A new VM would then boot the disk
of an old VM with the same name.

**Delete keeps the disks.** Talos keeps them, and Corral does the same. This is
different from the other backends, so Corral prints the volumes that stay and
the commands that delete them.

**Delete stops the VM by force first.** A `talosctl hypervisor start` request
stays in effect after the VM's document is gone, until the host reboots. Without
the stop, the next VM with that name would start at once. The stop request
stays in effect in the same way: a VM that another tool declares under that
name later stays off until someone starts it or the host reboots.

**Scale needs a stopped VM.** Talos applies a hardware change to a running
guest by a hard power cycle.

## Not possible in Talos 1.15

- **Suspend.** `powerState: suspended` passes the validation of the document.
  The controller then fails the VM with `unsupported power state`.
- **Snapshots, live migration, clone and export.** There is no API for them.

## Not done yet

- **SSH** to the guest. The address is in the inventory.
- **Disk add and grow.** A patch can do both, but it cannot remove a disk, and
  the `Storer` contract needs all three.
- **CI against a real host.** The tests use recorded shapes of `talosctl`
  output.
- **A native gRPC client**, if `talosctl` is too slow for a large fleet.

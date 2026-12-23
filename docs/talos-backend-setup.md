# Talos Hypervisor backend setup

> Related: [libvirt setup](libvirt-backend-setup.md),
> [backend support matrix](backend-support.md),
> [ADR-0014](adr/0014-talos-hypervisor-backend.md), [user guide](user-guide.md)

Corral uses the `talosctl` command to manage the VMs of Talos Hypervisor
hosts. Each Talos context in Corral is **one host**.

This backend is a **Preview**. It does not support Talos Director, which is a
separate product with its own API.

## What you get

| Capability | Talos support in Corral |
|---|---|
| Inventory in `corral list`, the TUI and the web UI | yes, including VMs that Corral did not create |
| Start, stop, restart | yes. Stop and restart send an ACPI request to the guest |
| Create | yes, from an ISO or a raw or qcow2 disk image |
| Delete | yes, but the disks stay in the storage pool. See [Delete a VM](#delete-a-vm) |
| CPU and memory change | yes, only while the VM is stopped |
| Console | serial and VNC in the web UI, `corral viewer`, `corral screenshot` |
| Logs | `corral logs` shows the serial output that the host keeps |
| SSH | no. `corral list` shows the address. Use `ssh` directly |
| Pause, snapshots, migration, clone, export | no. Talos Hypervisor 1.15 cannot do these |

## 1. Prerequisites

On the host:

- Talos Linux 1.15 or later.
- The `libvirtd` system extension in the image.
- A `StoragePoolConfig` document, for the disks of the VMs.
- A `ContentLibraryConfig` document, for ISO files and disk images.

On the machine that runs Corral:

- `talosctl` 1.15 or later.
- A talosconfig with the `os:admin` role. Only this role can read VM
  definitions and open consoles.
- Linux or macOS. Corral sends documents to `talosctl` through `/dev/stdin`, so
  create, scale and delete do not work from Windows.

Make sure that this works before you add the host to Corral:

```bash
talosctl --nodes 10.0.0.5 get virtualmachinespecs
```

## 2. Add a Corral context

```bash
corral context add hv1 --backend talos --context 10.0.0.5
```

Then add the settings for new VMs to `~/.config/corral/config.yaml`:

```yaml
contexts:
  - name: hv1
    backend: talos
    context: 10.0.0.5
    talos:
      link: eth0
      pool: vms
      library: images
```

| Key | Meaning |
|---|---|
| `link` | The host link for the network of a new VM, or `none`. Create needs this key |
| `attachment` | `macvtap` (the Talos default) or `bridge` |
| `pool` | The storage pool. Optional if the host has only one |
| `library` | The content library. Optional if the host has only one |
| `talosconfig` | The path of the talosconfig. The default is the search order of `talosctl` |
| `talosContext` | The context in the talosconfig. The default is its current context |

The file holds no secret.

## 3. Verify

```bash
corral doctor --context hv1
corral list
```

| Check | If it fails |
|---|---|
| `talosctl CLI` | Install `talosctl` 1.15 or later |
| `Talos hypervisor reachable` | Look at the node address, the talosconfig, its role, and the Talos version of the host |
| `Talos libvirtd extension` | Add the `libvirtd` system extension to the image of the host |
| `Talos storage pool` (warning) | Declare a `StoragePoolConfig`, or set `talos.pool` |
| `Talos content library` (warning) | Declare a `ContentLibraryConfig`, or set `talos.library` |
| `Talos guest network` (warning) | Set `talos.link` |

## 4. Create a VM

```bash
corral create db --context hv1 --iso ./debian-13.iso --cpu 2 --mem 4G --disk 40G --firmware uefi
corral create app --context hv1 --qcow ./app.qcow2 --disk 40G --start
```

- Corral uploads a local file to the content library. If the library already
  has the same file under that name, Corral uses it.
- To use a file that is already in the library, give its name.
- Corral does not download a URL from the CLI. The web UI does. The web UI
  refuses a path on its host.
- A disk image must be uncompressed raw or qcow2 without a backing file.
  `--disk` must be at least its virtual size.
- The default firmware is BIOS. Use `--firmware uefi` on an arm64 host, because
  BIOS does not work there.
- `--cloud-init` gives extra cloud-init user-data. Corral ignores
  `--cloud-init-password` on this backend.
- The guest shows its address only if it runs `qemu-guest-agent`.

The new VM is stopped. Its document says `powerState: stopped`.

**After a reboot of the host, a VM returns to the `powerState` of its
document.** `corral start` and `corral stop` do not change the document. To
start a VM with the host, set `powerState: running` in its
`VirtualMachineConfig`.

## Delete a VM

`corral delete` powers the VM off, removes its document and prints the disks
that stay:

```
Deleted db
The disks of db stay in the storage pool. To delete them for good:
  talosctl --nodes 10.0.0.5 hypervisor storage-pool delete vms db__system.qcow2
```

Corral refuses to create a new VM with that name while those disks exist.
Talos would boot the new VM from the old disk.

If another tool declares a VM with the same name before the host reboots, that
VM stays off until you start it. See
[ADR-0014](adr/0014-talos-hypervisor-backend.md).

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `the context names no host link` | Set `talos.link` |
| `pool ... still holds ... from an earlier VM` | Use another name, or delete the disks with the printed commands |
| `already has a different FILE; rename the file` | The content library never overwrites a name |
| `is not stopped, and Talos applies a hardware change ...` | Run `corral stop NAME` and wait until the guest is off |
| A VM keeps running after `corral stop` | The guest ignores ACPI. Run `talosctl hypervisor stop NAME --graceful=false` |
| A VM shows `Error` | Run `corral info NAME` and read `status.error` |
| No console in the web UI | The document of the VM does not enable `console.serial` or `console.vnc` |

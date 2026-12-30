# USB devices for KubeVirt VMs

Give a USB device of your own computer to a KubeVirt VM: a security key, a
memory stick, a serial adapter or a headset. The VM can be anywhere. The device
does not need to be on the cluster or on the Corral server, and the guest needs
no software for it.

For VMs on your own computer, use the Hardware page of the
[GNOME app](../desktop/gnome/README.md).

## With the command

```bash
corral usb on desk                  # once: give the VM ports for USB devices
corral restart desk                 # it gets them when it starts

corral usb list                     # the devices of this computer
corral usb attach desk 1050:0407    # until you press Ctrl+C
```

`corral usb status desk` says whether the VM can take a device now. `corral usb
off desk` takes the ports out again.

`corral usb attach` needs Linux, and write access to the device. If Corral says
that your account may not use it, it prints a udev rule that allows it. It works
through a [peer](user-guide.md#backends-contexts-and-peers) too:
`corral usb attach lab/desk 1050:0407`. The peer must allow it, see below.

A VM has 4 ports, so it can have 4 devices at once.

### On macOS and Windows

`corral usb listen` opens a port of this computer that leads to the VM. The
program `usbredirect` from the [usbredir](https://gitlab.freedesktop.org/spice/usbredir)
project connects a device to it. We tested this on Linux only.

```bash
corral usb listen desk
usbredirect --device 1050:0407 --to 127.0.0.1:4000
```

For a [VDI desktop](vdi.md), `corral vdi usb redir <member>` is an alias of
`corral usb attach` that first checks that the desktop is assigned (with
`--user`, to that person) and runs, and asks you to confirm.

### Barcode scanners

Most scanners type their code as a keyboard. Such a code needs no USB device in the VM: it
goes through the open console like all keys. The browser's VNC console sends fast keys no
quicker than QEMU takes them, so a code of 300 digits takes about 7 seconds and arrives
whole. The other consoles were not tested with long codes.

A scanner in serial mode can be passed as a USB device. Then its codes do not go through
the console, and have no such limit.

## With the GNOME app

Open a KubeVirt VM of a server, and then its Hardware page. Turn on **Ports for
USB Devices** and restart the VM. Then turn on a device. The app takes the
device back when you quit.

In the Flatpak, the desktop asks you for each device. No udev rule is needed.

## On the server

`corral web` passes USB devices on only when you turn it on:

1. Set `CORRAL_USB=1` for `corral web`.
2. In a cluster, give its role the right `virtualmachineinstances/usbredir`. The
   line is in [`deploy/corral-web.yaml`](../deploy/corral-web.yaml), as a
   comment.

Then everybody who may open the console of a VM may give it a device. With
`CORRAL_ADMINS` these are the admins, and the holder of a
[VDI desktop](vdi.md). Only an admin can add the ports to a VM. The task log
shows who gave a device to which VM. It does not show which device it was.

`corral usb` without a peer does not go through `corral web`. It uses your own
rights on the cluster.

## Smart card readers

A card reader goes to the VM as any USB device does, with two limits:

- **It needs a near network.** The reader driver in the guest waits a fixed time
  for the reader. What a Linux guest with `pcscd` did when it started the reader:

  | Delay each way | Result |
  |---|---|
  | 0, 20 and 35 ms | `pcscd` reads the ATR of the card |
  | 50 ms | `ReadUSB() read failed: LIBUSB_ERROR_TIMEOUT`, then `init failed`. The desktop has no reader |

  Measured on 2026-12-29 with the software card reader of QEMU and a program in
  place of `virtctl`. There was no real reader and no KubeVirt cluster. Only the
  start of the reader was tested, not a sign-in or a signature.
- **The reader has one owner.** While the VM has it, your computer cannot use
  it, for example to sign you in.

To pass only the card, and keep the reader, see below.
[RFC-0008](rfc/0008-smart-cards.md) compares the ways to do that.

### A card over Remote Desktop

The GNOME app on Linux can give a Windows guest the smart card of your computer
over the guest's own Remote Desktop. The reader and its driver stay on your
computer, and your computer can still use them. Corral's integrated display and
VNC have no card.

**An admin turns it on.** Set `CORRAL_SMARTCARDS=1` for `corral web`. It is off
when unset or with any other value. A desktop of a pool with any
[rule](vdi.md#rules-for-the-clipboard-files-and-devices) gets no card, and
neither does one whose rules nobody can read.

This setting only tells the Corral app whether to offer the card. The session is
encrypted up to the guest, so the server cannot stop the smart card option of
another RDP client.

**A person connects it.** Your computer needs a running `pcscd` and the driver of
your reader.

1. Open the Remote Desktop console of the guest and select **Sign In…**.
2. Turn on **Connect Smart Card**. The switch is off each time, and only there
   when the server allows the card.
3. Sign in. **Smart card connected** shows above the screen.

**To end it,** select **Disconnect Smart Card**. The session closes, the card is
reset so that it forgets the PIN, and you can sign in again without it. A command
that the card is working on finishes first. A new connection never takes the
card by itself.

The app does not log or store what goes to or comes from the card. The label
says that the guest may use your card service. It does not say that a reader or
a card is there: without `pcscd`, the guest gets "no service".

**Not tested:** a real `pcscd`, a real card and reader, a real Windows sign-in or
any other real guest, and the Flatpak. It is also not confirmed that the
Flatpak's runtime has `libpcsclite.so.1`; without it the guest gets no card.
The tests use a fake card service.

## Security

- **For you:** the guest has full control of the device. It can read and write a
  whole memory stick, and it can change the firmware of some devices. This
  computer cannot use the device at the same time.
- **For the operator:** a USB device can carry files past other rules, and it
  can be a keyboard. That is why the switch is off at first.

## How it works

Corral takes the device from the drivers of your computer and speaks the
[usbredir protocol](https://gitlab.freedesktop.org/spice/usbredir/-/blob/main/docs/usb-redirection-protocol.md),
which QEMU knows. The way to the VM is KubeVirt's subresource `usbredir`, which
Corral reaches with `virtctl`. The code is in `pkg/usbredir`.

## What we tested

There was no real USB device for these tests. The devices were those that QEMU
makes, in a VM that played the person's computer, with the USB drivers of Linux
6.8 and 7.0.

The workflow `KubeVirt USB` runs the command path against a real KubeVirt
cluster: kind, with software emulation, and a memory stick that QEMU makes. It
runs `corral usb on`, `corral restart`, `corral usb status` and `corral usb
attach`. It passes only if the guest reads the stick with the right checksum and
writes to it, and the computer gets it back with that data.
`scripts/e2e-usb.py --cluster` is that test.

`scripts/e2e-usb-portal.py` tests the Flatpak, in the job `usb-portal` of the
workflow `Flatpak`. The real Flatpak runs in Ubuntu 26.04 with the real
xdg-desktop-portal, and a memory stick that QEMU makes. A test program answers in
place of the desktop's dialog, and a second QEMU takes the place of the KubeVirt
VM. It passes only if "no" gives the VM nothing, and after "yes" the VM reads
the stick with the right checksum and writes to it. Then the app takes the stick
back, and the stick has that data.

Each row says where it was tested. "Second QEMU" means that a second QEMU played
the KubeVirt VM, and a small program played `virtctl`. `scripts/e2e-usb.py`
repeats the tests of the stick, the keyboard and unplugging there.

| Device, made by QEMU | Where | What worked |
|---|---|---|
| Memory stick | `corral usb`, real KubeVirt cluster (kind, software emulation) | Reading with the right checksum, writing, giving it back |
| Memory stick | The Flatpak through the USB portal, second QEMU | "No" gives the VM nothing. After "yes": reading with the right checksum, writing, giving it back |
| Memory stick (USB 3) | Second QEMU | Reading 64 MiB with the right checksum, writing, giving it back |
| Keyboard | Second QEMU | Keys arrive in the guest |
| Serial adapter (FTDI) | Second QEMU | Data both ways |
| Speaker | Second QEMU | A tone, with one short gap in 3 seconds |
| Unplugging | Second QEMU | The guest loses the device and Corral says why |

Not tested: real devices, a cluster with hardware virtualisation, the permission
dialog of GNOME itself, the switch in the app's window, a microphone or a camera,
and devices that need USB 3 bulk streams. Corral does not offer streams, and a
device then normally works without them. A device that restarts with a new
identity, as in a firmware update, leaves the VM.

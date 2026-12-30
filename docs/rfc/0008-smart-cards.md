# RFC-0008: Smart cards without the USB reader

**Status:** Accepted in part (decided for the maintainer on 2026-12-29). The
first slice of way B is built for
[#1067](https://github.com/tuna-os/corral/issues/1067): the GNOME app on Linux
can [give a guest a card](../usb.md#a-card-over-remote-desktop) over the guest's
own RDP, when an admin turns it on. It has not been run with a real `pcscd`,
card or guest. Nothing else is built ([decisions](#decisions)).
**Date:** 2026-12-29
**Tracks:** [#1061](https://github.com/tuna-os/corral/issues/1061)

## Problem

A card reaches a desktop only with its whole [USB reader](../usb.md#smart-card-readers).
That fails at 50 ms of delay each way, and your computer loses the reader.

The better way is to leave the reader and its driver on your computer, and to
pass only the card's commands (APDUs). Your computer reads the card through
PC/SC, which can share a card between programs.

## What we found

From source code and documentation, read on 2026-12-29. None of it was run.

- **RDP has a smart card channel** (part of RDPDR). It reaches the RDP server
  *in the guest*, so not the console that
  [`corral-display`](../../display/README.md) or VNC shows from outside it.
  Windows offers the card [in the remote session](https://learn.microsoft.com/en-us/windows/security/identity-protection/smart-cards/smart-card-and-remote-desktop-services),
  including for sign-in to it.
- **IronRDP**, which our apps use, decodes the channel (`ironrdp-rdpdr` 0.10).
  The part that talks to PC/SC (`ironrdp-rdpdr-native`) has code for Windows
  clients. On Linux and macOS it does nothing with a card call.
- **[vpcd](https://frankmorgner.github.io/vsmartcard/virtualsmartcard/README.html)**
  (vsmartcard, GPL-3.0) is a reader in software in the guest. It listens on TCP
  port 35963 on all addresses, and
  [its code](https://github.com/frankmorgner/vsmartcard/blob/master/virtualsmartcard/src/vpcd/vpcd.c)
  has no authentication or encryption. It has a Windows driver, but installing
  it needs trust in a test certificate.
- **QEMU has a virtual [card reader](https://www.qemu.org/docs/master/system/devices/ccid.html)**
  (`usb-ccid` with `ccid-card-passthru`). The guest sees a local USB reader, and
  the APDUs go through a socket outside the guest. But CentOS Stream builds QEMU
  with [`--disable-smartcard`](https://gitlab.com/redhat/centos-stream/rpms/qemu-kvm/-/blob/c9s/qemu-kvm.spec),
  and KubeVirt builds on it. We found no smart card field in KubeVirt either.
- **A web page has no PC/SC.** Chrome's
  [Web Smart Card API](https://github.com/WICG/web-smart-card/blob/main/HOWTO.md)
  is for Isolated Web Apps only, which the dashboard is not.

## Ways

| | A. USB reader (today) | B. RDP channel | C. vpcd in the guest | D. QEMU's reader |
|---|---|---|---|---|
| Slow network | fails | only APDUs travel | only APDUs travel | only APDUs travel |
| Computer keeps the reader | no | yes | yes | yes |
| Linux guest | yes | if its RDP server has the channel (not checked) | `pcscd` and vpcd | the usual USB reader driver |
| Windows guest | yes, not tested | built in | the test certificate driver | the usual USB reader driver (not tested) |
| Sign-in screen of the console | yes | no | yes on Linux | yes |
| Software in the guest | the reader's driver | an RDP server | vpcd | none |
| What Corral must build | done | a PC/SC part in our apps for Linux and macOS | a relay, and vpcd in each image | a relay, a sidecar, and QEMU modules in the launcher image |

**B** is the standard way for Windows, and the least new code there: our apps on
Windows may only need to turn it on. FreeRDP has the channel on Linux already
(`/smartcard`). It does nothing for a console.

**C** needs no change to KubeVirt. But each image needs vpcd, the guest needs a
network that Corral reaches, and somebody must firewall a port that lets any
caller be the card. It does not suit Windows.

**D** works like a channel of its own: no software and no network in the guest.
The cost is in the cluster. KubeVirt's launcher needs QEMU modules that CentOS
does not build, so Corral would build them and `libcacard` itself, and keep them
in step with each QEMU update. A sidecar adds the reader to the VM, as for
`corral display`, with the `Sidecar` feature gate.

Open risk for C and D: the guest still waits a limited time for the answer to
one command. QEMU's reader never asks the guest for more time
(`dev-smartcard-reader.c`, QEMU 10.1). For D with a Linux guest, the
[test](#the-test-of-d) found no time-out up to 3000 ms each way. C was not
tested.

## The person's computer, and the browser

A browser alone cannot pass a card with any of B, C or D. With **C** and **D**, a
command such as `corral card attach desk` runs beside the browser, as
`corral usb attach` does today, and the console can stay in the browser. With
**B**, the person must view the desktop in an app or in another RDP client.

## Sign-in and rules

- The guest can send the card any command while it is connected. After the
  person typed the PIN, it can sign with the card. So the person connects the
  card on purpose, sees that it is connected, and can end it at once.
- With C and D, the PIN can pass through `corral web` in an APDU. Corral must
  never log or store APDUs, only who connected a card to which VM, and when.
- It is off until an admin turns it on. A VDI pool that
  [forbids devices](../vdi.md#rules-for-the-clipboard-files-and-devices) must
  forbid cards too. B goes through `corral web` to a server in the guest, which
  is already closed while the pool has any rule.
- A card does not sign anybody in to Corral, and does not change who may have a
  desktop. The guest or its domain checks the card.

## Recommendation

1. **Build B for Windows guests reached over their own RDP.** Smallest step,
   standard, and no change to the cluster. It is off until an admin turns it on,
   and a VDI pool that forbids devices forbids cards too. The GNOME app runs on
   Linux, so B from it needs a PC/SC part for Linux. Only a client on Windows may
   get away with turning it on, and that is not tested.
2. **Only test D, for consoles and Linux guests.** The test is in plain QEMU
   with a software card: a sign-in and a signature, in a Linux and a Windows
   guest, with 0 to 500 ms of delay each way. If commands time out near the
   delay where A fails, D is not worth its cost. No sidecar, launcher or QEMU
   module work starts until a new decision has reviewed the results.
3. **Not C.** It is not approved. It is the one to reconsider, in a new decision,
   if D fails the test and Linux guests matter enough to put vpcd in their
   images.

## The test of D

Run on 2026-12-30 with
[`scripts/e2e-smartcard.py`](../../scripts/e2e-smartcard.py):

    scripts/e2e-smartcard.py 0 20 35 50 100 200 500
    scripts/e2e-smartcard.py 1000 2000 3000

Plain QEMU 10.2.2 with `usb-ccid` and `ccid-card-passthru`, emulated without
KVM. The guest was Linux 7.3.11 (Fedora 44) with `pcsc-lite-ccid` 1.7.1 and
OpenSC 0.27.1. The card was software in the script: a PIV card with an RSA 2048
key, which answers at once. The delay was on the reader's socket, each way. In
each boot `pkcs11-tool` logged in with the PIN and signed, and the script
verified the signature. One boot per delay.

| Delay each way | Sign-in and signature | `pkcs11-tool` took |
|---|---|---|
| 0 ms | verified | 0.2 s |
| 20 ms | verified | 1.3 s |
| 35 ms | verified | 2.1 s |
| 50 ms | verified | 2.9 s |
| 100 ms | verified | 5.6 s |
| 200 ms | verified | 11.0 s |
| 500 ms | verified | 27.2 s |
| 1000 ms | verified | 54.3 s |
| 2000 ms | verified | 108.4 s |
| 3000 ms | verified | 162.3 s |

**Commands do not time out near 50 ms**, where the USB reader fails. No command
timed out at any delay tested, up to 3000 ms each way (6 s for one command and
its answer). The longest delay that works was not found.

The cost of delay is time. The command makes about 27 round trips one after
another, so each 100 ms each way adds about 5.4 s to one sign-in and signature.

Not tested:

- A Windows guest. No Windows test VM was available.
- A real card or a real reader on the person's computer, and the time a card
  takes to sign.
- KubeVirt, a relay, `corral web`, and a real network: loss, jitter and little
  bandwidth. The delay was fixed.
- A sign-in to the desktop or a domain (PAM, Kerberos). The sign-in here is the
  PIN login of PKCS#11. Such a sign-in may have its own time limit.
- Other software in the guest (`p11-kit`, a browser), other keys (ECC, RSA 3072)
  and the T=1 protocol. QEMU's reader has T=0 only.

The decision whether to build D is still open.

## Decisions

Decided for the maintainer on 2026-12-29.

1. **Which of B, C and D may be built?** B, for Windows guests reached over their
   own RDP. It is off until an admin turns it on, and a VDI pool that forbids
   devices forbids cards too. D is approved only for the plain-QEMU test in the
   [Recommendation](#recommendation): no sidecar, launcher or QEMU module work
   until a new decision has reviewed the results. C is not approved.
2. **Does Corral build and maintain more QEMU modules for D?** Not yet. Corral
   does not take on building or maintaining extra QEMU modules or `libcacard`.
   The results of the D test decide this.
3. **May `corral web` see a PIN in transit?** With B it does not. The GNOME app
   and other RDP clients use the raw mode of the RDP bridge, where `corral web`
   only passes on the bytes and TLS runs from the client to the guest. (The
   dashboard's RDP tab is different: there `corral web` does the TLS, so B does
   not go that way.) For a later D build, a PIN in transit through `corral web`
   is acceptable only if the connection to it uses TLS, APDUs are never logged or
   stored, and the feature is off until an admin turns it on. This approves no C
   or D build.
4. **Is a command on their computer enough for browser users?** Yes, a local
   command beside the browser is enough for a D build. B needs an app or another
   RDP client.

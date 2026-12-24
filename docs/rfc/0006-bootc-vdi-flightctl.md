# RFC-0006: Virtual desktops from bootc images, with Flight Control

**Status:** Proposed. Step 2 is built, and not yet tested on a cluster. The rest is not built.
**Date:** 2026-12-24
**Builds on:** [RFC-0001](0001-vdi-plugin.md) (desktop pools),
[RFC-0005](0005-integrated-display.md) (the display)

## Summary

A company describes its desktop as one bootc image. Each person gets a VM with
it on KubeVirt, opens it in a browser or an app, and it stays up to date by
itself. An update that fails goes back by itself.

Three projects do one job each:

| Project | Job |
|---|---|
| KubeVirt | Runs the VMs |
| [Flight Control](https://github.com/flightctl/flightctl) | Decides which image and settings each desktop has, updates them in steps, and reports their health |
| Corral | Pools, who has which desktop, the screen, and when a desktop is free |

Corral does not get its own update system. Flight Control does not learn about
users and sessions.

## What each side has today

Corral has pools, claims, a self-service page, one-click connect, and reclaim
on KubeVirt ([docs/vdi.md](../vdi.md)). It builds a VM disk from a bootc image
in the cluster. It has no link to Flight Control.

Flight Control has the following, from its
[documentation](https://github.com/flightctl/flightctl/tree/main/docs/user)
as read on 2026-12-24 (release 1.4.2, Apache-2.0):

- An agent in the image. The device asks to join, and a person or an
  [approval policy](https://github.com/flightctl/flightctl/blob/main/docs/user/using/enrollment-approval-policies.md)
  lets it in.
- [Fleets](https://github.com/flightctl/flightctl/blob/main/docs/user/using/managing-fleets.md):
  devices with a label get the same image, in batches, and a batch must do well
  before the next one starts.
- Return to the last good system, with
  [greenboot](https://github.com/flightctl/flightctl/blob/main/docs/user/installing/configuring-device-greenboot.md).
- For KubeVirt, the way in is
  [cloud-init](https://github.com/flightctl/flightctl/blob/main/docs/user/using/provisioning-devices.md):
  the image has no credential, and the VM gets it at its first start.

It says nothing about pools, clones, people, or sessions. Those are the gaps
that this RFC fills.

## Four problems to solve

### 1. Clones must not share an identity

The agent makes its private key at its first start, and that key is the device.
Today `corral vdi pool create` clones a golden VM that has already run. If its
agent ran too, all clones would be the same device. The same is true of the
machine ID and the SSH host keys, which Corral does not reset today.

So a pool for Flight Control starts from a **disk that never ran**: Corral
builds it from the bootc image and clones that. There is no golden VM to change
by hand. What people would change there goes in the Containerfile.

For a golden VM of the old kind, Corral refuses to join the clones to Flight
Control.

### 2. Nobody approves a hundred desktops by hand

Corral makes one enrollment credential for each pool and an approval policy
that takes only that credential. The policy sets the labels:

```yaml
apiVersion: flightctl.io/v1beta1
kind: EnrollmentApprovalPolicy
metadata:
  name: corral-devpool
spec:
  enabled: true
  certificateName: corral-devpool
  matchExpression: "true"      # the credential is what counts
  approvalLimit: 25            # the pool's size, and some for new members
  deviceLabels:
    corral.dev/pool: devpool
```

The labels come from the policy and not from the VM, so a VM cannot move itself
to another fleet. The credential is in a Secret in the pool's namespace, only
for its VMs. A person who is root on a desktop can read it, and could then join
one more device. The limit and an end date keep that small. Flight Control can
demand a TPM, but its documentation lists makers of real chips only. Whether it
can trust KubeVirt's virtual TPM is open.

### 3. An update must not restart a desktop that someone uses

This is the largest gap. A fleet restarts its devices when their batch comes.
Flight Control can wait for a time of day, but does not know about people.

Its agent runs hooks. `beforeRebooting` holds the restart until the hook ends,
and there is a time limit. If the hook fails, the agent goes back to the old
version. So a hook that only waits for the person is wrong: a long session would
look like a broken update.

Use `beforeUpdating` instead. If it fails, the update does not start, and the
desktop has not changed. The hook asks the guest: is anyone signed in? Corral
ships it as a small package for the image, and a rule for the fleet:

- **A free desktop** updates when its batch comes.
- **A desktop in use** waits. Corral shows "An update is ready" with a button
  to restart now. When the person leaves, it goes on.
- **After some days** (an admin decides) it no longer waits.

Two things to find out with a real fleet first: how soon the agent tries again
after this hook said no, and whether such a desktop holds up its batch or counts
as failed.

### 4. A desktop that is made new each time

Some pools give a fresh desktop for each session. Such a VM lives for hours. If
each joined Flight Control, the list would fill with devices that are gone, and
each would update itself for nobody.

These do not join. Corral makes them from the image that the fleet has now. When
the fleet's image changes, Corral builds the new disk first, and the next
session starts from it. An update then takes no time that anyone sees.

| | Own desktop | Fresh desktop |
|---|---|---|
| Joins Flight Control | Yes, each VM | No, Corral reads the fleet's image |
| Update | In the VM, when it is free | The next session |
| Files of the person | On the VM's own disk | On a home disk of the person |
| Good for | Developers, office work | Classes, call centres, guests |

A home disk that moves with the person does not exist in Corral yet. Fresh
desktops need it to be useful for more than guests.

## How it looks for an admin

```sh
corral vdi pool create office --image registry.example.com/desktop:stable \
  --size 25 --flightctl
```

Corral then builds the disk, makes the credential, the policy and the fleet, and
starts the VMs. After that, the admin changes the image in the fleet, best from
Git, as Flight Control intends. Corral does not write to the fleet again.

**Desktops** in the dashboard shows for each one, beside its user: the image, up
to date or not, healthy or not. An admin sees one list and not two.

## The computers on the desks

The computer that shows the desktop can also be a bootc image in a fleet: it
starts, a person signs in, and their desktop is there. Corral's GNOME app is most
of such an image. Then one system keeps both ends up to date. This comes last,
because any browser works today.

## Steps

1. **Try it by hand.** One image with the agent, two VMs from a disk that never
   ran, one fleet, one update. Answer the two questions of problem 3, and check
   that the devices are two. This needs a cluster with a Flight Control service.
2. **Pools from an image.** `pool create --image`, without Flight Control. Built.
   Also good on its own: no golden VM, and each clone has its own identity.
3. **Join.** The credential, the policy, and the state in the dashboard.
4. **Updates that wait for people.** The hook and the button.
5. **Fresh desktops** from the fleet's image, then home disks.
6. **The computers on the desks.**

The screen matters for all of them. Corral's
[integrated display](../../display/README.md) is a prototype. One-click connect
opens it without a second sign-in.

## Not in this RFC

- Windows desktops. bootc and Flight Control's agent are for Linux. Windows
  pools stay as they are.
- A copy of Flight Control's pages in Corral. Corral shows the state and links
  to them.
- To install Flight Control. It has a
  [Helm chart](https://github.com/flightctl/flightctl/blob/main/docs/user/installing/installing-service-on-kubernetes.md).
  Its page asks for Kubernetes 1.35 or newer.

## Open questions

- Does Corral need an account in Flight Control that can make policies, or does
  an admin make them once for each pool? The second is safer and more work.
- Who may restart a desktop to update it: the person only, or also an admin?
- Is one Flight Control for many clusters the normal case? Then Corral needs its
  address for each cluster.

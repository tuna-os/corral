# ADR-0015: A VDI desktop creates its holder's account and signs them in

**Status:** proposed. Nothing here is built yet.
**Date:** 2026-12-25

## Context

Corral knows who holds a desktop (the Lease of #226), but the guest does not.
Everybody uses the account of the golden image (#926).

The maintainer decided on 2026-12-24 (#926):

- A desktop may sign its person in by itself, without a password. Corral's
  access check is the door.
- Only in ephemeral pools, and off by default.
- Accepted risk: whoever has Kubernetes rights to the VM's screen lands in the
  person's open session.

These were not decided, so the safer choice applies: the account has no admin
rights, and a server without `CORRAL_ADMINS` refuses the feature.

## Decision

### Opt-in and refusal

`corral vdi pool create --ephemeral --autologin` marks the members
(`corral.dev/vdi-autologin`). `--autologin` without `--ephemeral` is an error.
A release keeps the mark on the recreated member, also when a failed recycle
is retried.

A claim on a marked pool fails, and takes no member, when `CORRAL_ADMINS` is
unset: in that mode every caller may open every console. `corral vdi assign`
refuses marked pools, because only the broker sets up the account.

### Delivery: cloud-init, per claim

After the claim and before the start, the broker writes a cloud-config to a
Secret owned by the VM, and points the member's `cloudInitNoCloud.secretRef`
at it. This replaces the golden VM's cloud-init volume and any password in it.
A member that runs is restarted.

| Way | Why not, or why |
|---|---|
| cloud-init (chosen) | `corral web` already may patch VMs and create Secrets. The config holds no password. |
| Guest agent `guest-exec` | Needs `pods/exec` in the VM namespaces, which `corral web` does not have. Some distributions block `guest-exec`. |
| SSH | Needs a key in every image, `sshd`, and a network path to the guest. |

### The account

- The name is the part of the login before `@`, reduced to `[a-z0-9-]`, plus
  `-` and 8 hex digits of SHA-256 of the whole login. It starts with a letter
  and has at most 32 characters. The hash separates `alice@a.example` from
  `alice@b.example`. The UID also comes from the hash, so that the home disk
  of #925 has the same owner on every member. The implementation must refuse
  a UID that another account already has.
- The login comes from the trusted identity contract (ADR-0003, ADR-0006),
  never from a request body. The config is built with a YAML encoder.
- The account has no password, no `sudo` rule and no admin group. The config
  also locks the passwords of root and of the image's other accounts.
- It turns on the display manager's automatic sign-in and turns off the screen
  lock, which would ask for a password that does not exist.
- The name and login are only in the Secret and the guest, not in a label, a
  log or a command line.

### Connect

Connect offers VNC or the integrated display for a marked desktop. It does not
offer guest RDP, which asks for a guest password.

### Leaving

A release recreates the member from the golden VM, so the account and its
session are gone. There is nothing to lock. A failed release keeps the claim,
so nobody else gets the member.

Before the first start, the broker records the holder's hash on the VM
(`corral.dev/vdi-provisioned-for`). If a member without a claim, or claimed by
another person, has this record (someone deleted the Lease by hand), the
broker does not hand it out. It recreates it first.

### Failure

If the Secret or the patch fails, the broker does not start the desktop. It
reports `startError` and keeps the claim, and `start` tries the whole setup
again. A guest without cloud-init or a supported display manager shows its
sign-in screen: nobody gets in by mistake.

### Scope

The first version supports Linux VM pools with GDM. Windows, CT pools and
persistent pools are not covered. The home disk is #925.

## Who can reach the session

- The holder.
- Every `CORRAL_ADMINS` login, and a Corral peer with the peer token: the
  console gate lets them open any desktop.
- Whoever has Kubernetes rights to the VM's screen, or to change the VM or its
  Secret.

This relies on the single-ingress guarantee of ADR-0003. A caller who can
forge the identity headers gets the session without a password.

## Rollout

1. Account name and cloud-config, as code with unit tests.
2. The pool mark, the refusals and the broker setup, with tests on the fake
   cluster.
3. An end-to-end check on a cluster, and `docs/vdi.md`. It must show that
   cloud-init runs the config on a clone of a golden VM that had booted
   before. If it does not, marked pools need a golden VM that never ran
   (`pool create --image`).

To turn it off, delete the marked pool and create it without `--autologin`.
No data moves, and other pools do not change.

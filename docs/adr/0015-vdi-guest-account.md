# ADR-0015: A VDI desktop creates its holder's account and signs them in

**Status:** superseded by [RFC-0006](../rfc/0006-desktop-accounts.md). The
cloud-init design below was not built.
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

`corral vdi pool create --ephemeral --autologin` labels the members
`corral.dev/vdi-autologin`. These are the **marked desktops**. `--autologin`
without `--ephemeral`, or for a CT pool, is an error. So is a pool in a
namespace named `local`, `libvirt`, `incus` or `talos`, or starting with
`peer-`, which console routes read as another backend. A release keeps the label
on the recreated member, also when a failed recycle is retried.

A claim on a marked pool fails, and takes no member, when `CORRAL_ADMINS` is
unset: in that mode every caller may open every console. `corral vdi assign`
refuses marked pools, because only the broker sets up the account.

### The gate on marked desktops

A desktop can outlive the settings it was claimed under. So the refusal is
also checked on every access: Connect and the VNC, terminal, RDP, USB and file
routes. They refuse a marked desktop, for the holder and for admins, when:

- `CORRAL_ADMINS` is unset;
- the caller is a Corral peer with the peer token. The peer may have no
  `CORRAL_ADMINS`, and this server cannot tell;
- setup has not succeeded for the current claim (see below), or there is no
  claim.

After that, only the holder and admins pass. The check does not depend on
`CORRAL_VDI_BROKER` or `CORRAL_VDI_NAMESPACES`; `vdiConsoleGate` today passes
everything when the broker is off.

The label check applies only to KubeVirt targets. It reads the label from the VM
in the cluster that the request names (`context`):

- A CT, or any other name with no VM, counts as unmarked. So does every name in
  a cluster that has no VirtualMachine resource type.
- The namespaces `local`, `libvirt`, `incus`, `talos` and `peer-…` skip the
  check. No marked pool can be in them.
- Any other error from the lookup makes the route refuse.

A peer console is gated by the peer's own server, if that server has the gate.
The VNC and RDP relay can instead dial the guest's address directly. That reaches
a server inside the guest, not the VM's screen, and no Corral gate covers it.

### Delivery: cloud-init, once per claim

The claim does not start a marked desktop. The broker sets it up first:

1. Stop the member if it runs, and wait until its VMI is gone. A clone is
   usually running, and has booted with the golden VM's config.
2. Write the Secret `<member>-vdi-account`, owned by the VM (create, or patch
   the data and the owner). Its keys are `userdata` (the cloud-config),
   `holder` (the holder's hash) and `account` (the account name).
3. In one patch:
   - point `cloudInitNoCloud.secretRef` at the Secret. This replaces the golden
     VM's cloud-init volume and any password in it;
   - set `spec.template.spec.domain.firmware.uuid` to a new random UUID;
   - record on the VM the holder's hash (`corral.dev/vdi-provisioned-for`).
     The account name is not written to the VM object.
4. Check that no VMI from before step 3 exists (something else may have
   started the member), then record on the claim's Lease that setup succeeded
   (`corral.dev/vdi-setup-done`).
5. Start the member.

The new UUID is what makes cloud-init run again on a member that has booted.
KubeVirt uses the firmware UUID as the NoCloud `instance-id`, and by default
derives it from the VM name, so it stays the same across boots. cloud-init skips
`users-groups` and `runcmd` for an instance that it knows, also when the
`secretRef` changed. Every setup, including a retry, sets a new UUID. A later
restart keeps it, so the setup does not run again.

**Set up** means that the Lease has the mark of step 4 and the VM has the
holder's hash of step 3. Both survive a restart of `corral web`.

- A repeated claim of a desktop that is set up changes nothing: no new config
  and no restart. It starts a stopped member, as today.
- A renewal of an expired claim by the same holder keeps the Lease mark.
  `acquireLease` and the Lease writes of `Reconcile` must carry it over.
- A new claim has a new Lease, without the mark.
- A recreated member has no hash on the VM, so a release that fails halfway
  leaves it not set up.

Setup and release of one member do not run at the same time, and setup checks
before each step that the claim is still the same.

| Way | Why not, or why |
|---|---|
| cloud-init (chosen) | `corral web` already may patch VMs and create Secrets. The config holds no password. |
| Guest agent `guest-exec` | Needs `pods/exec` in the VM namespaces, which `corral web` does not have. Some distributions block `guest-exec`. |
| SSH | Needs a key in every image, `sshd`, and a network path to the guest. |

### The account

- The name is a readable part, `-`, and 8 hex digits of SHA-256 of the whole
  login. The hash separates `alice@a.example` from `alice@b.example`.
- The readable part is reduced to `[a-z0-9-]` and starts with a letter. Only
  this part is cut, to 23 characters, so the name has at most 32. The hash is
  never cut. If nothing is left, the readable part is `user`.
- For a Tailscale login, the readable part is the part before `@`. A
  `corral-auth` login has a `|` (`issuer|subject`, `basic|alice`,
  `passkey|id`), and its parts do not name the person. There the source is, in
  order: the verified email before `@` (`gatewayEmail`), then
  `Tailscale-User-Name` if it is not the login itself, then `user`.
- The UID and the home directory (`/home/u-<hash>`) come from the hash alone.
  A new email or display name changes the account name of a later desktop, but
  not the owner or the path of the home disk of #925. A retry on the same member
  keeps the name, because the account may already exist: it takes the `account`
  key of the Secret if the Secret's `holder` matches. If the Secret is there but
  cannot be read, setup fails. If another account of the guest uses the UID, the
  account is not created.
- The login comes from the trusted identity contract (ADR-0003, ADR-0006),
  and so do the email and name headers. Nothing comes from a request body. The
  config is built with a YAML encoder.
- The account has no password, no `sudo` rule and no admin group. The config
  also locks the passwords of root and of the image's other accounts.
- It turns on the display manager's automatic sign-in and turns off the screen
  lock, which would ask for a password that does not exist.

### Passwords and names

The account has no password, so there is none to put in a label, a log or a
command line. The cloud-config goes to `kubectl` on standard input, never as an
argument, and is not logged.

The login is **not** secret in Corral today. A claim puts it in the VM label and
annotation `corral.dev/vdi-assigned-to` (on the `kubectl label` and
`kubectl annotate` command lines), in the Lease `holderIdentity`, and in the
task log. This design does not change that. The hash on the VM is not
anonymous either.

The account name is new, and it can hold what the login does not: the email
address or display name of a `corral-auth` login. So Corral does not publish
it:

- It is in no label or annotation. `GET /api/vms/{ns}/{name}` returns both to
  every caller, and only strips cloud-init data. The name is in the Secret,
  which no route returns.
- No task log entry or server log line has the name or the cloud-config, also
  not in an error. Every caller can read the task log.
- The guest agent reports the name in several places: `users`, `os.userList`,
  and mount points such as `/run/media/<name>`. So for a marked desktop,
  `GET /api/vms/{ns}/{name}/guestinfo` returns only an allowlist, `os.os` and
  `os.guestAgentVersion`: no `users`, no `filesystems`, no other `os` field.

Only the holder and `CORRAL_ADMINS` logins get the whole `guestinfo`. A peer
with the peer token gets the allowlist, because it may relay the answer to
anybody. So does every caller when `CORRAL_ADMINS` is unset, and a caller whose
claim cannot be checked. If the label cannot be read, the answer is the
allowlist too, except in the cases that the gate counts as unmarked.

### Connect

Connect offers VNC or the integrated display for a marked desktop. It does not
offer guest RDP or the serial terminal, which ask for a password.

### Leaving

A release recreates the member from the golden VM, so the account and its
session are gone. There is nothing to lock. A failed release keeps the claim,
so nobody else gets the member.

If a member without a claim, or claimed by another person, has a holder's hash
(someone deleted the Lease by hand), the broker does not hand it out. It
recreates it first.

### Failure

If one of steps 1 to 4 fails, the broker does not start the member. It reports
`startError` and keeps the claim. The gate stays closed. The holder's next
claim or `start` does the whole setup again. `start` therefore checks whether
the desktop is set up, not only whether it runs. If only step 5 fails, the
desktop is set up, and `start` just starts it. An admin's `start` of another
person's desktop that is not set up is refused, because the account name comes
from the holder's own request.

Corral cannot see inside the guest. A successful setup means that the VM has
the config, not that the guest applied it. So the golden image must not sign
anybody in by itself: if cloud-init does not run, the guest then shows its
sign-in screen. A golden image must also not run a server that shows the
signed-in session over the network without asking for a credential.

### Scope

The first version supports Linux VM pools with GDM. Windows, CT pools and
persistent pools are not covered. The home disk is #925.

## Who can reach the session

- The holder.
- Every `CORRAL_ADMINS` login: the gate lets them open any desktop that is set
  up.
- Whoever has Kubernetes rights to the VM's screen, or to change the VM, its
  Lease or its Secret. This includes the CLI, which uses those rights.

This relies on the single-ingress guarantee of ADR-0003. A caller who can
forge the identity headers gets the session without a password.

The gate covers the screen, terminal, USB and file routes. A server without
`CORRAL_ADMINS` still gives every caller full control of the VMs, for example
a disk export with the person's files. A version of Corral from before this
design has no gate.

## Rollout

1. Account name and cloud-config, as code with unit tests.
2. The gate, with tests for each route and refusal. They also show that these
   consoles still open: a CT, a cluster without KubeVirt, `local`, libvirt,
   Incus, Talos and a peer.
3. The `guestinfo` allowlist, the pool label, the claim refusals and the broker
   setup, with tests on the fake cluster. Nothing can mark a pool before the
   gate and the allowlist exist. One test gives the guest agent the account
   name in every field that can hold it. It shows that the name appears nowhere
   in the answer to another user or a peer, directly or relayed. Another shows
   that the name is not in the answer of `GET /api/vms/{ns}/{name}` or in the
   task log, also after a failed setup, and that a retry keeps the name.
4. An end-to-end check on a cluster, and `docs/vdi.md`. It must show that
   cloud-init runs the new config on a member that has booted since it was
   cloned: a new clone, a recycled member, and a retry after the member ran with
   an earlier config. An image that keeps cloud-init's cache across instances
   (`manual_cache_clean`) is not supported. If the config runs after the display
   manager has started, it must restart the display manager.

To turn it off, delete the marked pool and create it without `--autologin`. Do
this before a downgrade of Corral. No data moves, and other pools do not
change.

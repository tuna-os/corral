# VDI plugin — desktop pools

`corral-vdi` is Phase 1 of [RFC-0001](rfc/0001-vdi-plugin.md). It
gives static desktop pools with admin (CLI-driven) assignment, and it builds
each pool from clones of an already-built VM. `corral web` adds the Phase 2
[self-service broker](#self-service-broker): an authenticated user claims,
starts, and connects to their own desktop without an admin. The
broker takes back an ephemeral desktop that its user left, with care.
[Issue #69](https://github.com/tuna-os/corral/issues/69) tracked the VDI epic
until it closed on 2026-10-15 (see also [VDI Epic Status](vdi-epic-status.md)). What's here is real and cluster-tested:
create a pool, hand a member to a user, connect, release it, delete the pool.

**Stability level** (see the [criteria](enterprise-readiness.md#stability-levels)):

| Surface | Backend | Level | Evidence |
|---|---|---|---|
| The [self-service broker](#self-service-broker) on persistent VM pools (members by the `corral.dev/vdi-pool` label): claim, ownership, connect, release, reclaim | KubeVirt | Stable | `scripts/e2e-vdi.sh` in the `e2e-kind` job of [ci.yml](../.github/workflows/ci.yml); the [upgrade test](#upgrade-from-v060); [troubleshooting](troubleshooting.md#vdi-desktops) |
| The `corral vdi` CLI (`pool create` clones, `assign`, `unassign`, `connect`), ephemeral VM pools (`--ephemeral`), [`pool show` and `pool set`](#settings-of-a-pool), [who may use a pool](#who-may-use-a-pool), [`pool scale`](#the-size-of-a-pool), [pools that follow the demand](#a-pool-that-follows-the-demand), [`pool update`](#a-new-image-for-a-pool), [home disks](#home-disks), [CT-backed pools](vdi-ct-pools.md), [USB redirection](#native-usb-redirection), [device capacity checks](#gpu--host-device-capacity-validation) | KubeVirt | Preview | Unit tests. `scripts/e2e-vdi.sh` has checks for home disks, settings, access, `pool scale` and a pool that follows the demand. CI has no end-to-end test of the others yet. |

This page is about pools of VMs. For pools of ephemeral Linux desktops that
Corral builds from a container image, see [CT-backed pools](vdi-ct-pools.md).
For a cluster that adds and removes nodes, and for desktops that wait for a
machine, see [Desktop pools and nodes](vdi-nodes.md).

## Install

```bash
corral plugin install vdi
```

Or build from source (same repo, no separate checkout):

```bash
go build -o ~/.local/share/corral/plugins/corral-vdi ./cmd/corral-vdi
```

## Mental model

A pool is **not** a new kind of object. It is a set of VMs with a
`corral.dev/vdi-pool=<name>` label. There is no pool CRD, no controller that
watches anything, and no reconciliation loop. `corral vdi pool create` clones
N VMs and labels them; `corral vdi pool list` reads the labels back;
`corral vdi pool delete` deletes the labeled VMs. If you are ever unsure
what a command did, `kubectl get vm -n <ns> -l corral.dev/vdi-pool` shows you
the truth directly. What an admin wants of a pool is in a ConfigMap beside the
VMs: see [Settings of a pool](#settings-of-a-pool).

A Kubernetes `coordination.k8s.io/v1` Lease named `corral-vdi-<member>` holds
the assignment ownership. Lease creation is first-writer-wins. Corral replaces
a stale Lease with its `resourceVersion`, so concurrent claimants cannot select
the same member.

The Lease records the pool/member in labels,
the identity, acquisition/renewal time, and a one-hour expiry. The VM keeps
presentation state. The `corral.dev/vdi-assigned-to` annotation holds the
exact identity. The label of the same name holds a label-safe copy
(`alice@example.com` becomes `alice_example.com`).
`corral.dev/vdi-claimed-at` holds the claim time.

Existing Phase 1 pools have
no Lease and remain visible; their first atomic claim creates one. A legacy
`unassign` can clear label-only members, but only its owner can release an
active Lease.

## Which pool to make

| | A new desktop each time | A desktop to keep |
|---|---|---|
| Make it with | `--ephemeral --accounts --home-size 20Gi` | nothing, or `--home-size` |
| The person has | their account and their files, on any desktop of the pool | one desktop, with all that they installed |
| A new image comes | by itself, when the desktop is made again | only with a program that [updates desktops in place](#updates-that-wait-for-people) |
| When they are away | it is made again after 8 hours | it runs on until somebody stops it |
| Somebody leaves | the desktop is free, and the home disk waits for an admin | an admin takes the desktop back, which deletes its files |

**Begin with the first one.** It is what most people mean by VDI: every desktop is the
same, and nobody repairs one. It needs a GNOME image that was made for
[accounts](#accounts), which are a Preview. Without a word, `pool create` makes the
second one, as it always did.

## Prerequisites

- A **golden VM**: an already-built VM that works, which you want to copy.
  Build it the normal way:
  - Desktop Linux: `corral bootc create mydesktop --image ghcr.io/ublue-os/bluefin:latest`
  - Windows, with a finished disk from your registry:
    `corral windows create mydesktop --import docker://IMAGE`
  - Windows: `corral windows create mydesktop --iso <url>` (see the create
    dialog's ISO presets in the web UI, or `docs/api.md`'s note on
    `POST /api/vms` with `windows: true`)
  - Anything else: `corral create mydesktop --kubevirt ...`
- The golden VM's clone needs whatever the source needs — same
  StorageClass availability, same node placement constraints. `corral
  doctor` catches most of this before you find out the hard way.
- Or no golden VM: `corral vdi pool create devpool --image bluefin --size 3 --everybody`
  builds one from a bootc image, with the name `devpool-golden`, and clones it
  before it ever runs. Each member then has its own machine ID and SSH host
  keys. Clones of a VM that has run share them. You need the bootc plugin.
- **KubeVirt's clone feature** needs a `VolumeSnapshotClass` for
  persistent-disk VMs (the same requirement `corral clone`/snapshot
  already has — `corral doctor` flags a missing one).

## Walkthrough

```bash
# 1. Build (or reuse) a golden VM. This one's a normal corral bootc VM.
corral bootc create golden-desktop --image ghcr.io/ublue-os/bluefin:latest
corral start golden-desktop
# ...customize it however you like (install packages, configure things)...
corral stop golden-desktop   # clone from a stopped VM for a clean disk state

# 2. Create a pool of 3 clones. Say who may use it: --allow, or --everybody.
corral vdi pool create devpool --from golden-desktop --size 3 --allow group:design
#   pool "devpool" created: 3 members
#     devpool-1
#     devpool-2
#     devpool-3

# 3. See what's in it.
corral vdi pool list
#   devpool  (ns/corral-vms, 3 members)
#     devpool-1                free                     stopped
#     devpool-2                free                     stopped
#     devpool-3                free                     stopped

# 4. Hand one to a user. This also starts it if it was stopped.
corral vdi assign devpool alice
#   assigned devpool-1 → alice
#   connect:  corral vdi connect devpool-1

# 5. Connect. Picks the best console the guest offers (see "Connect" below).
corral vdi connect devpool-1
#   desktop vm/corral-vms/devpool-1 (held by alice)
#   connect: VNC: virtctl vnc devpool-1 -n corral-vms
#   fallback: terminal
#   skipped: rdp: TCP 3389 did not answer at 10.244.1.17:3389 from this machine

# 6. Native USB Redirection (smartcards, security keys, YubiKeys).
#    The desktop needs USB ports once, and a restart to get them:
corral usb on devpool-1 && corral restart devpool-1
#    List the USB devices of this computer:
corral usb list
#    Attach one to the running desktop (requires virtctl):
corral usb attach devpool-1 1050:0407
#    `corral vdi usb` is an alias that first checks the assignment:
corral vdi usb redir devpool-1 --device 1050:0407 --user alice

# 7. When alice leaves, take it back. --wipe deletes what is on it, and makes it
#    again from golden-desktop. Without --wipe, the next person gets her files.
corral vdi unassign devpool-1 --wipe

# 8. Tear the whole pool down when you're finished with it. Home disks stay.
corral vdi pool delete devpool
```

## Self-service broker

`corral web` serves an optional self-service API on `/api/vdi/`
([ADR-0013](adr/0013-vdi-broker-placement.md)). An authenticated user
claims a desktop from a pool, starts it, inspects it, and gives an ephemeral one back. Admins
still create pools with `corral vdi pool create` or `corral vdi ct-pool apply`.
The broker serves pools of VMs and [CT-backed pools](vdi-ct-pools.md).

People who only want their desktop open `/desk`, for example
`https://corral.example.com/desk`. That page has their desktops and the pools where
they can get one, and nothing of the rest of Corral. Somebody with one
desktop sees its screen at once, unless there is something to read or to choose first.
**Open** starts a desktop that is off, and shows its screen when it runs. The page hides the rest and does not forbid it:
who may do what is the same at every address. Use it for the start page of a browser or
of a PC that only shows desktops, and send people links to it.

A person with exactly one desktop does not have to select **Open**: `/desk` opens it
once when the page loads, and starts it first when it is off. It does not when they
come back from the desktop or reload the page, when an update runs, is accepted or is past
its deadline, or when they may not open it. With no desktop it claims none. No setting turns
this off; a link to `/desk#sel=desktops` shows the page and opens nothing.

### Configuration

| Variable | Meaning |
|---|---|
| `CORRAL_VDI_BROKER=1` | Turns the broker on. When it is off, every `/api/vdi/` route answers 404. |
| `CORRAL_VDI_NAMESPACES` | Comma-separated namespaces whose pools the broker serves. Default: Corral's default namespace. The broker ignores pool labels in any other namespace. |
| `CORRAL_ADMINS` | The admin allowlist of [ADR-0003](adr/0003-identity-source.md). Admins may inspect, open, start, and take back any user's desktop. The person [sees it](#an-admin-on-the-desktop-of-a-person) when an admin opened theirs. Pools with [accounts](#accounts) and pools that are [not for everybody](#who-may-use-a-pool) need it. |
| `CORRAL_AUTH_REQUIRED=1` | Recommended. Refuses every anonymous call to `/api`, `/api2` and `/metrics`, not only the broker's. `/api2` accepts `CORRAL_PROXMOX_TOKEN` instead, and `/metrics` accepts `CORRAL_METRICS_TOKEN`. |
| `CORRAL_VDI_DISCONNECT_GRACE` | How long a desktop runs on after its last console closes, in a pool without a [grace time](#grace-time-of-a-pool) of its own; `0`: until somebody stops it. If it is not set, an ephemeral desktop runs on for 8 hours, and a persistent one until somebody stops it. See [Sessions and reclaim](#sessions-and-reclaim). |
| `CORRAL_VDI_MAX_SESSION` | The longest session, such as `8h`, from the claim or the last start. Default `0`: no maximum. |

### Permissions

The service account of `corral web` needs these permissions in each served
namespace. `deploy/corral-web.yaml` grants the VM and Lease rules.

- `coordination.k8s.io` `leases`: `get`, `list`, `create`, `update`,
  `delete`. One Lease per member is the claim.
- `kubevirt.io` `virtualmachines`: `get`, `list`, `patch`, and the `start`
  and `stop` subresources, for VM pools.
- For the [rules](#rules-for-the-clipboard-files-and-devices) of VM pools:
  `configmaps` `get`, `list`, and `virtualmachineinstances` `get`.
- For VM pools with [home disks](#home-disks): `persistentvolumeclaims`
  `get`, `create`, `patch`, and `virtualmachineinstances` `get`, `list`.
- For VM pools with [accounts](#accounts): `secrets` `get`, `create`, `delete`.
  It needs no `list`.
- For ephemeral VM pools: `create`, `delete`, `get` and `list` of
  `clone.kubevirt.io` `virtualmachineclones`, and `delete` of the VM and of
  what belongs to it.
- To [build an image](#a-new-image-for-a-pool) in the dashboard: `create` of
  `virtualmachines`, `persistentvolumeclaims`, `secrets` and `pods`, `get` of `pods/log`.
- For VM pools: `get` of `snapshot.kubevirt.io` `virtualmachinesnapshots` and
  `virtualmachinerestores`, so that a clone that cannot finish ends the wait.
  Without it, the wait ends only at its timeout.
- `configmaps` `get`/`list`, for the [settings](#settings-of-a-pool) of VM pools and
  for CT pools. Without it, only admins get desktops. To change the settings in the
  dashboard, `create` and `patch` too.
- For CT pools: the `pods`, `services`, and
  `persistentvolumeclaims` permissions that `corral vdi ct-pool reconcile`
  uses, because a CT release destroys and recreates the member.

### API

A desktop has three stable identifiers. The pool ID is `kind/namespace/pool`,
where `kind` is `vm` or `ct`. The desktop ID is `kind/namespace/member`, and
it stays the same across claims. The session ID changes with every claim of
the member.

| Route | Who | Result |
|---|---|---|
| `GET /api/vdi/pools` | any user | The pools that the caller [may use](#who-may-use-a-pool), with member, claimed, and free counts. |
| `GET`, `PUT /api/vdi/pools/{kind}/{ns}/{pool}/settings` | admin | Reads or changes the [settings](#settings-of-a-pool) of a VM pool. 412 when somebody else changed them meanwhile. |
| `GET`, `PUT /api/vdi/pools/{kind}/{ns}/{pool}/size` | admin | Reads or changes whether a VM pool [follows the demand](#a-pool-that-follows-the-demand), in the same way. |
| `GET`, `POST /api/vdi/pools/{kind}/{ns}/{pool}/image` | admin | Reads what an ephemeral VM pool is made from, or gives it a [new image](#a-new-image-for-a-pool). 202 with a task ID. |
| `POST /api/vdi/pools/{kind}/{ns}/{pool}/claim` | any user | Claims a member for the caller and starts it. A retry returns the desktop the caller already holds. 409 when the pool has no free member. 404 when the caller may not use the pool. |
| `GET /api/vdi/desktops` | any user | The caller's desktops. `?all=1` lists every user's desktops (admin only). |
| `GET /api/vdi/desktops/{kind}/{ns}/{member}` | holder or admin | One desktop. |
| `POST /api/vdi/desktops/{kind}/{ns}/{member}/start` | holder or admin | Starts the desktop; a running desktop is left alone. |
| `POST /api/vdi/desktops/{kind}/{ns}/{member}/update` | holder or admin | Says yes to the [update that waits](#updates-that-wait-for-people). 409 when there is none. |
| `POST /api/vdi/desktops/{kind}/{ns}/{member}/release` | holder or admin | 202 with a task ID (`GET /api/tasks/{id}`). The member is made again, from its golden VM or its image. A persistent desktop has the files of its person: they get 403, and an admin has to add `?files=delete`. |

A claim whose member fails to start still succeeds. The response carries
`startError`, the caller keeps the desktop, and a `start` retries. A
release that fails keeps the claim, so the holder can retry it. The task
log (`GET /api/tasklog`) records every claim, start, and release as
`vdi claim`, `vdi start`, `vdi release`, or `vdi force-release` (an admin
released another user's desktop). `vdi wipe` is an admin who took a persistent
desktop back, and `vdi visit` one who opened the desktop of somebody else.

### Threat boundaries

- **Identity comes only from the request pipeline.** The broker takes the
  login from Tailscale or from the `corral-auth` gateway
  ([ADR-0006](adr/0006-optional-auth-gateway-plugin.md)). A request body or
  query never names the user, so nobody can claim or release as someone
  else. The headers are trustworthy only if every path to `corral web` goes
  through that proxy; [ADR-0003](adr/0003-identity-source.md) describes the
  guarantee.
- **Anonymous callers and Corral peers cannot use the broker.** A request
  without an identity gets 401. A request with the
  [peer token](user-guide.md#backends-contexts-and-peers) is a service identity,
  not a user, and gets 403 from the broker. In the rest of `corral web`, the
  token gives a peer the same access as an admin. This includes the consoles
  of claimed desktops, but not of desktops with [accounts](#accounts) or of pools
  that are [not for everybody](#who-may-use-a-pool).
- **Ownership is the Lease holder.** Only the holder or an admin may
  inspect, start, or release a desktop. A release names the holder that the
  broker checked. The pool's release primitive refuses a claim that changed
  in between.
- **Open mode has no ownership.** Without `CORRAL_ADMINS`, every caller is
  an admin and may release any desktop. Set an allowlist before you offer
  the broker to more than one person.
- **A pool can be for some people only.** See
  [Who may use a pool](#who-may-use-a-pool).
- **Private consoles.** Only the holder and the admins can open the noVNC,
  terminal, and RDP websockets of a claimed desktop. The
  consoles of other VMs keep their rules: any user who can read the web UI
  can open them.
- **The [rules](#rules-for-the-clipboard-files-and-devices) of a pool hold for
  everybody** who comes through `corral web`: the holder, the admins and other
  Corral servers.

### Sessions and reclaim

The broker keeps the console sessions separate from the ownership. It counts the open
noVNC, terminal, and browser RDP consoles of each desktop. It records the
start and end of each connected period on the desktop's Lease, in the
`corral.dev/vdi-connected-at` and `corral.dev/vdi-disconnected-at`
annotations. Every 30 seconds it applies this policy:

1. **Explicit release** ends the claim at once.
2. **Grace time.** When the last console of a desktop closes, the
   [grace time of its pool](#grace-time-of-a-pool) starts. A reconnect within it
   cancels this. The next disconnect starts a new one. At its end,
   the session ends.
3. **Maximum duration.** When you set `CORRAL_VDI_MAX_SESSION`, a session
   that old ends, also when the user has a console open.

Without a time from the pool or the server, an ephemeral desktop runs on for 8 hours,
and a persistent one until somebody stops it: a lunch or a lost connection must not end
the work of a person. Set a time where memory is short.

What happens at the end of a session depends on the pool:

| Pool | At the end of a session | At a release |
|---|---|---|
| Persistent VM pool | The desktop **stops**. It stays with its person, with all its disks. | Only an admin can. The broker destroys the desktop with all files on it, and creates it again from its golden VM. A [home disk](#home-disks) stays. |
| Ephemeral VM pool (`corral vdi pool create --ephemeral`), CT pool | As at a release. | The broker destroys the member and creates it again from its source: a VM from its golden VM, a CT from its image. |

**Unsaved work is lost when a desktop stops.** The files on its disks are not.

The person starts a stopped desktop again with **Start**, or with a new claim,
which returns the same desktop. The policy then counts from that start. The
broker writes the times on the Lease, in `corral.dev/vdi-stopped-at` and
`corral.dev/vdi-started-at`. It stops a desktop once, and keeps the Lease renewed
while the desktop is stopped.

A stopped desktop still takes a place in its pool. Only a release gives it to
somebody else. The person can release an ephemeral desktop. For a persistent one, the
admin selects **Take back** in the dashboard, or runs `corral vdi unassign --wipe`. Corral
must know the golden VM for that. If it does not, it deletes nothing and says so:
`corral vdi pool scale POOL --size N --from VM` tells it. **`corral vdi unassign` without
`--wipe` keeps the files, and the next person gets them.** An admin sees the desktops of all people on the Desktops
page, and `corral vdi pool list` shows who has each member and whether it runs.

If the stop or the recreate fails, the user keeps the desktop, the task log
records the failure, and the next pass tries again. If the cluster does not say
whether a desktop is ephemeral, the broker stops it and does not release it.
Before the recreate starts, the broker writes the golden VM on the claim. Thus
the next pass also recreates the member when the failed recreate left a clone
without the ephemeral mark.

**Many at once.** A release can take minutes, because it waits for the
VM to stop and for a clone. The broker does stops and releases beside its
30-second pass, at most 4 at the same time. The others wait for their turn, also
a release that a person asked for. A slow or failed one does not delay the
renewal of claims, and does not delay others while fewer than 4 run. When a
person opens a console before the turn of a disconnect stop or reclaim, it does
not happen. A stop also does not happen when the person claims or starts the
desktop again before its turn. A new session then begins.

A desktop has one stop or release at a time. While it runs, a claim, a start, or
an update of this desktop answers 409. For a release that a person asked for, this
is so from the moment they ask. A second release waits for the first one, and a
release that is asked for during a stop comes after the stop. The broker marks the
claim for this, in the `corral.dev/vdi-release` annotation of the Lease. The mark
says which broker process does it, whether it is a stop or a release, and until
when no other process may touch the desktop. After a stop the mark goes, and the
claim stays.

A desktop response shows the session: `connected`, `disconnectedAt`, and
`reclaimAt` with `reclaimReason` (`disconnect-grace` or `max-duration`) and
`reclaimAction` (`stop` or `release`). A desktop that the policy stopped has
`stoppedAt`.

The broker does not do these things:

- **It does not stop a desktop that somebody only looks at**, unless its pool
  has an [idle time](#idle-time). The broker never treats the age of a
  connection as idleness.
- **No grace time without a console.** A user can use a native client, which
  the broker cannot see. Only an explicit release or the maximum duration
  ends such a session. This also holds after a start: until the first console
  opens, the desktop runs on.

**Renewal.** While the broker runs, it renews the Lease of every claim in
its namespaces. A claim then ends only by a release, or by this policy for an
ephemeral desktop.
Without a broker, a Lease expires if nobody renews it for an hour, as
before.

An expired claim still protects the desktop. Corral does not give the member
to a second user, because nothing stopped or recreated it. The VM can still
run the session of the holder. The holder claims the pool again to renew
the claim. To give the member to a different user, take it back first, with
`corral vdi unassign --wipe`.

**Restarts.** After a restart, the broker reads the session marks from the
Leases. A desktop that was connected when the old process stopped gets
its full grace time from the restart, because the restart closed its
consoles. A desktop that was already disconnected keeps its recorded time.
A restart therefore never stops a desktop at once only because the
broker restarted.

The restart also ends the stops and releases that run. Their marks stay on the
Leases, and the new broker takes them up: a stop as a stop, a release as a
release. It waits until 15 minutes after the work began (10 minutes for the
release of a CT), because the old process could still be at work. A release that waited for its turn is taken up at once. If a
mark does not say what it was, the broker releases an ephemeral desktop, and only
stops each other one. To free a desktop earlier, use `corral vdi unassign`, but
only when no other `corral web` runs.

Run one replica of `corral web` with the broker. Each
process counts only its own consoles.

**Admin release and audit.** An admin can release any desktop, also one
with an open console; its consoles close when the member stops. The task log
(`GET /api/tasklog`) records these events:

| Task log action | User | When |
|---|---|---|
| `vdi claim` | the caller | a claim, or a failed claim |
| `vdi start` | the caller | a start through the API |
| `vdi release` | the holder | the holder released the desktop |
| `vdi force-release` | the admin | an admin released another user's desktop; the target names the holder |
| `vdi disconnect (idle)` | `corral-vdi/broker` | nobody used the desktop for the [idle time](#idle-time), and the broker closed its consoles |
| `vdi stop (disconnect-grace)`, `vdi stop (max-duration)` | `corral-vdi/broker` | the policy stopped a desktop of a persistent pool, which stays with its person; an error status means that the next pass retries |
| `vdi stop (unfinished-stop)` | `corral-vdi/broker` | the broker took up a stop that did not end |
| `vdi reclaim (disconnect-grace)`, `vdi reclaim (max-duration)` | `corral-vdi/broker` | the policy released an ephemeral desktop; an error status means that the next pass retries |
| `vdi reclaim (unfinished-release)` | `corral-vdi/broker` | the broker took up a release that did not end |

| `vdi wipe` | the admin | an admin took a persistent desktop back and deleted its files; the target names the holder |
| `vdi visit` | the admin | an admin opened the desktop of somebody else |

### An admin on the desktop of a person

An admin can open the console of every desktop, also while its person works. The person
does not have to agree. But they can see it: their Desktops page and `/desk` say who
opened the desktop last, and when. The broker writes this on the Lease before it opens the
console, in `corral.dev/vdi-visit`, and refuses the console if it cannot. It is gone with
the claim. The task log keeps it as `vdi visit`.

Somebody with rights on the cluster can open a console without `corral web`. Nobody sees
that here.

### When a desktop was last used

An admin sees on the Desktops page when each desktop was last open, for example `last used
40 days ago`. This is how to find persistent desktops that nobody needs.

`corral web` reads along with what a console sends to the guest, and notes when
a key or the mouse was last used. It does not change, delay or keep the data. A
desktop response has the time in `lastInputAt`, while a console is open. The
start is when the console opened. With several consoles, the latest use counts.

Only keys and the mouse count: a key, a button, the wheel, and a movement to
another place. What a client sends by itself does not count, such as the request
for the next picture, the state of Caps Lock, or the answer of a terminal to a
program that asks where the cursor is. (A terminal sends the same bytes for
Shift+F3 and for "the cursor is in row 1, column 2". Those count.)

| Console | Measured |
|---|---|
| VNC in the browser, and the console page | yes |
| RDP in the browser, also to Corral's integrated display | yes |
| Terminal | yes |
| Raw RDP to Corral's integrated display, as in both apps | the display says it, when Corral asks |
| The same, with a display image before 0.4.0 | no |
| Raw RDP to the guest's own server | no: the client and the guest encrypt it |
| A console that a Corral peer relays | no |
| A console that Corral does not understand, for example a damaged one | no, until it closes |
| A native client that does not go through `corral web` | the broker does not see it |

A desktop with an open console that cannot be measured has `inputUnknown: true`
in place of a time. It counts as used.

Corral does not ask a display all the time, but only when the desktop may have
passed its [idle time](#idle-time). So a desktop that is open in an app normally has
`inputUnknown: true`, although Corral can measure it. The display answers with the
seconds since the last use and nothing else: see
[its README](../display/README.md#when-somebody-last-used-the-vm).

### Grace time of a pool

How long a desktop runs on after its last console closed can differ between VM
pools:

```bash
corral vdi pool set office --grace 4h     # run through a long meeting
corral vdi pool set kiosk --grace 1m      # end almost at once
corral vdi pool set lab --grace 0         # a disconnect ends no session
corral vdi pool set office --grace ""     # take it away
```

It is `0`, or from `1m` to `168h`, and `corral web` uses a new one within 30
seconds, also for desktops that are disconnected then. A pool without one, and a
CT pool, has `CORRAL_VDI_DISCONNECT_GRACE`. The maximum duration still holds.

Without that too, it is 8 hours for ephemeral desktops, and persistent ones run on until
somebody stops them. A desktop that runs holds memory, CPU and maybe a GPU, so set a
time for persistent pools where those are short.

If `corral web` cannot read the settings of a pool, the last grace time that it
read stays. If it never read one, for example after a restart, no disconnect
ends a session in that pool, and the log says why.

### Idle time

A VM pool can have an idle time. No pool has one unless an admin sets it:

```bash
corral vdi pool set devpool --idle 30m
corral vdi pool set devpool --idle ""     # take it away
```

It is from `1m` to `168h`, and `corral web` uses a new one within 30 seconds.
When nobody used a key or the mouse in any console of a desktop
for that long:

1. Every console of the desktop in the browser and in both apps shows a notice for
   two minutes. A key, a movement of the mouse, a touch or **Stay connected**
   cancels it, in any of them.
2. Without that, the broker closes the consoles.
3. The time to come back starts, as after any disconnect
   ([grace time of the pool](#grace-time-of-a-pool)). Then the session ends: a
   persistent desktop stops and stays with its person, and an ephemeral one is
   released. With a grace time of `0` the desktop runs on.

**Unsaved work is lost when the desktop stops.** Corral does not look into the
guest. **A long job without input, such as a build or a film, counts as idle.**
Give a pool for such work no idle time, or a long one.

A desktop with a console that cannot be measured is never idle: the
[table](#when-a-desktop-was-last-used) says which ones those are. So one raw RDP
connection to a guest's own server keeps a desktop on.

For a console on Corral's integrated display:

- Corral asks when the idle time may be over, during the notice, and before it
  closes the console. No answer within 10 seconds, a strange one, or a display
  image before 0.4.0 means that the desktop is in use.
- The display counts the input of all its clients. One that connects again, or is
  only open, is not a use of the display, but Corral counts a new console as one.
- When `corral web` starts again, the consoles close, and a desktop has its whole
  idle time from the next one.

**A connection with no Corral server in between** is one that the broker does not
see: `corral display listen`, a native client that goes straight to the guest, or
the machines of this computer in the GNOME app. It gets no notice, and the broker
does not close it. A desktop with only such a connection counts as one with no
console open, so it stops after the grace time if its person had one
open through the server before. If its person also has a console open through the
server and does not use that, the desktop can be idle. Only input on Corral's
integrated display counts then too, and only while one of the consoles that the
broker sees is an app on that display.

A page or an app asks `GET /api/vdi/desktops/{kind}/{ns}/{member}/idle` when the notice
comes, and says with `POST` that somebody is there. The
[console page](api.md) does not connect again by itself after this; it waits for a
key or a click. A program that keeps a console open without input should send a
key or that `POST`.

### Example

```bash
# Through the Tailscale ingress, curl carries the caller's tailnet identity.
curl -X POST https://corral.example.ts.net/api/vdi/pools/vm/corral-vms/devpool/claim
#   {"id":"vm/corral-vms/devpool-1","sessionId":"5f0c…","poolId":"vm/corral-vms/devpool",
#    "owner":"alice@example.com","phase":"Running","running":true,…}
# An admin takes it back. This deletes the files on it.
curl -X POST 'https://corral.example.ts.net/api/vdi/desktops/vm/corral-vms/devpool-1/release?files=delete'
#   {"desktop":"vm/corral-vms/devpool-1","task":"vdi-release-corral-vms-devpool-1-…"}
```

### Updates that wait for people

Corral does not update what is in a desktop. Another program can, and this
contract keeps it from restarting a desktop under a person. The
[bootc-vdi](https://github.com/tuna-os/bootc-vdi) plugin uses it for bootc
images and Flight Control; `corral marketplace add tuna-os` makes it available
to `corral plugin install`. All of it is on the Lease `corral-vdi-<member>`:

- **A free desktop.** The program creates the Lease with its own holder name
  and the label `corral.dev/vdi-reserved=<member>`, without
  `corral.dev/vdi-member`. While the Lease exists, nobody can claim the desktop,
  and Corral shows it as updating and not as free. The program deletes the Lease
  when the desktop is ready and stopped.
- **A desktop in use.** The program sets the annotation
  `corral.dev/vdi-update-ready` on the holder's Lease to the version that waits.
  Corral then shows **Update** beside the desktop. When the holder agrees,
  Corral sets `corral.dev/vdi-update-now` to the same value, and the program may
  restart the desktop. A yes to an older version does not count.
- **A last day.** The program can also set `corral.dev/vdi-update-by` to a time in
  RFC 3339. From then on, it may restart the desktop without a yes. Corral shows the
  time beside the desktop. An open console in the browser and in both apps says it
  an hour, ten minutes and a minute before. A program must not bring a time
  forward that a person may have seen. Corral 0.10 and older do not show it.

- **A desktop whose person is away.** After Corral [stopped it](#sessions-and-reclaim),
  the holder's Lease has `corral.dev/vdi-stopped-at`. The program can then borrow the
  desktop: it sets `corral.dev/vdi-release` to `<until> <program> update`. The time is
  RFC 3339, and the name of the program has no space. Until that time, the holder
  cannot start, open or release the desktop, and Corral shows that it is updating.
  The program updates the desktop, stops it, and removes the annotation. If it does
  not come to that, Corral stops the desktop after `<until>` and removes the
  annotation. A start that began before the mark can still finish after it, so the
  program must look again before it starts the desktop, and remove the mark if
  the desktop runs.

The annotations end with the claim, so a yes never passes to the next person.
A program must change a holder's Lease with a `resourceVersion`, because Corral
writes to it too.

## Settings of a pool

```bash
corral vdi pool set devpool --description "Desktops of the design team"
corral vdi pool show devpool        # --json for programs
```

**In the dashboard**, an admin selects **Settings** beside the pool on the Desktops
page. The form has the description, who may use the pool, the rules, the idle time and
the grace time. It asks once more before it opens a pool to everybody. When somebody
else changed the settings meanwhile, it saves nothing and shows the new ones. The
image and the home disks are for the command line, and [the size](#the-size-of-a-pool)
has a form of its own. A server without `CORRAL_ADMINS` cannot keep a pool to some people, so there the form refuses a list.

`pool create` writes a ConfigMap for the pool, `corral-vdi-pool-<pool>`, in its
namespace. It has the label `corral.dev/vdi-pool=<pool>` and two keys:

| Key | Who writes it | What it holds |
|---|---|---|
| `spec` | an admin, with `pool create`, `pool update`, `pool scale` and `pool set` | The version of the format, the description, the rules, `scale` for a pool that [follows the demand](#a-pool-that-follows-the-demand), and `source`: the template VM, the mode, the home disks, and whether the pool has accounts |
| `status` | Corral, after it changed the pool | What it did (`create`, `update` or `scale`), when, the count of the desktops at that moment, and the errors. `scaling` says why a pool that follows the demand could not make a desktop |

`pool set` accepts only settings that something acts on, or that are for people,
such as the description. `--allow` says [who may use the pool](#who-may-use-a-pool),
`--idle` is the [idle time](#idle-time), and `--grace` the
[grace time](#grace-time-of-a-pool). Later versions add more.

- **The marks on the VMs win.** A claim and a release go by them, and `pool show`
  prints what they say. `source` is for what they do not say, for example the
  template of a persistent pool.
- **A pool that an older Corral made has no ConfigMap** and works as before. The
  first `pool set` makes it, and marks the VMs of the pool with
  `corral.dev/vdi-settings`.
- **A pool with that mark and without its ConfigMap** has lost its settings. That is
  an error too. `pool set` with `--allow` or `--everybody` makes new settings.
- **Settings that Corral cannot read are an error** that names the pool, and never
  "no limits". This is so for a field that Corral does not know, too: a newer
  Corral wrote it, or it is a typing error. `pool set` and `pool update` then
  change nothing. `pool delete` works.
- A `pool create` that stopped half way can run again. It keeps the settings. It
  refuses a name that has settings for another kind of desktop.
- A CT pool with the same name has a ConfigMap of its own.

An admin needs `get`, `list`, `create`, `patch` and `delete` of `configmaps` in the
namespace. `corral web` with the broker reads them to find the pools that follow
the demand, and writes the `status` of those. It needs `list`, `get` and `patch`,
which [`deploy/corral-web.yaml`](../deploy/corral-web.yaml) gives it.
If it cannot read the settings of a pool, no desktop of that pool counts as idle, and
its log says why.

## Rules for the clipboard, files and devices

```bash
corral vdi pool set devpool --rule clipboard=off --rule usb=off
corral vdi pool set devpool --rule usb=on      # takes this rule away
corral vdi pool set devpool --rule ""          # takes all rules away
```

A rule turns something off for all desktops of a VM pool. The names are
`clipboard`, `files`, `folders`, `usb` and `printers`. A pool without rules works
as before.

- **A rule is an upper limit.** The switches of a VM (`corral display on`,
  `corral usb on`) can turn a thing off that the pool allows, and never on
  against the pool. When you take the rule away, the VM has its own switches
  again.
- **The rules hold for admins too**, because they are about data that leaves the
  desktop. An admin who needs the thing takes the rule away, and that is in the
  settings of the pool.
- **A rule for files, folders, USB devices and printers holds at once** for each
  new connection. A connection that is open stays open. **The clipboard changes
  when the desktop starts next.** `pool set` names the desktops that run with the
  old rule, and the dashboard says so beside them. A new claim never gets such a
  desktop: Corral stops it and starts it again first.
- **When Corral cannot read the settings of the pool, everything that a rule can
  turn off is off.** This is also so when the ConfigMap of a pool with rules is
  gone: the annotation `corral.dev/vdi-rules` on the desktops keeps that. To
  repair it, run `pool set` with `--allow` or `--everybody`. It makes the settings
  again, with the rules of the annotation.
- `pool set` writes the rules on the desktops. If you change the ConfigMap with
  another program, the routes obey at once, and the display when Corral starts
  the desktop next. To write them now, run `pool set` with one of the rules.
- A server whose account may not read ConfigMaps still serves pools that never
  had rules, and says so in its log. Apply the current `deploy/corral-web.yaml`.

What keeps each rule:

| Way to the desktop | What keeps the rules |
|---|---|
| Corral's integrated display (`/api/rdp`, `corral display listen`) | The display beside the VM. Corral writes the rules into its definition. It passes no drives, printers or USB devices over RDP. |
| VNC (`/api/vnc`, `/console/…`) | `corral web` takes the clipboard out of what the client sends. QEMU then shares none. |
| RDP to a server in the guest (`/api/rdp`) | **Closed while the pool has any rule.** The session is encrypted up to the guest and carries the clipboard, drives, printers and USB devices, so Corral cannot see them. |
| Files (`/api/files`) | `corral web`, and the display |
| Folder and printer (`/api/folder`, `/api/printer`) | `corral web`, and the display |
| USB devices (`/api/usb`) | `corral web` |
| Another Corral server | The server that has the desktop. A server never connects to the guest directly when the desktop has rules. |

What the rules do **not** keep:

- **Typing, reading and pictures of the screen.** The terminal is text, so
  somebody can select it there, and paste text as if it was typed.
- **A way over the network.** Who can reach the address of the guest can use SSH, or
  RDP with their own program. Use a NetworkPolicy, and turn the servers in the
  template off. The guest can also send data to the internet.
- **Somebody with their own rights in the cluster.** `virtctl vnc`, `virtctl
  usbredir` and `virtctl port-forward` do not ask Corral. The commands of
  `corral` do, but on such an account that is a help and not a limit.
- **The disk.** An admin can export or clone it.

A pool with any rule also gets no [smart card over Remote
Desktop](usb.md#a-card-over-remote-desktop).

CT pools have no rules: they have only a terminal.

## Who may use a pool

A new pool is open to everybody who signs in. The dashboard says so. To open it to
some people only, update each `corral web` that serves the pool, and then:

```bash
corral vdi pool set devpool --allow group:design --allow bob@example.com
corral vdi pool show devpool
corral vdi pool set devpool --everybody    # open it again
```

An admin can do the same in the dashboard: **Settings**, beside the pool.

Each `--allow` is one login or one group. The new list takes the place of the old
one. This is for VM pools. CT pools are open to everybody who signs in.

| | On the list | Not on the list | Was on it, has a desktop |
|---|---|---|---|
| See the pool | Yes | No | No |
| Claim a desktop | Yes | No, also by its address | No |
| Open screen | Yes | – | Stays open |
| Start, update, connect | Yes | – | No |
| Release | Yes | – | Yes |
| Home disk | Yes | – | Stays, for an admin to delete |

Admins may use each pool, and see who may use it.

**Logins.** A login is what `GET /api/whoami` shows, or the verified email of an OIDC
sign-in. Upper and lower case are the same, as in `CORRAL_ADMINS`. For a password it
is `basic|NAME`, and for a passkey `passkey|ID`.

**Groups** start with `group:`. Their names must match exactly, with the same upper
and lower case. They come from two places:

- **The OIDC sign-in.** [`corral-auth`](deployment-modes.md#groups) must pass them on.
- **A list in Corral.** It works with each kind of sign-in, also with Tailscale,
  passkeys and passwords:

```bash
corral vdi group add design alice@example.com bob@example.com
corral vdi group remove design bob@example.com
corral vdi group list
```

If a group is on the list of Corral, only the people on the list are in it. A group of
the sign-in with the same name does not count then. So nobody gets into a group of
Corral through the identity provider. `group delete` refuses a group that a pool uses,
because the name would then mean the group of the sign-in. A group without people is
a group that nobody is in.

The list is the ConfigMap `corral-vdi-groups` in the namespace of the pool. It has one
key, `spec`: `{"version":1,"groups":{"design":["alice@example.com"]}}`.

**A change of groups is slow for the sign-in.** Its groups are from the moment when
the person signed in, at most 8 hours ago. A change on the list of Corral counts at
the next click. A person who left a group keeps the claim until they release it, or the
grace time is over, or an admin takes it. For a persistent desktop, that is an admin. To close an open screen, release the
desktop as an admin.

**When something cannot be read, only admins get in.** This is so for the settings of
the pool and for the list of groups: Kubernetes does not answer, the ConfigMap is gone,
or an entry is wrong. The admins see the reason in the dashboard, and the log of
`corral web` has it.

**`CORRAL_ADMINS` must be set.** Without it, everybody is an admin, and `corral web`
answers 409 to a claim, a start and a connect in such a pool.

**What this covers.** Each route of `corral web` that reaches into a desktop asks the
pool: the screen (VNC, RDP, the display of Corral), the terminal, files, folders and
USB devices. Another Corral server with the
[peer token](user-guide.md#backends-contexts-and-peers) gets none of them, because it
may let everybody in.

**What it does not cover:**

- Somebody with rights of their own in the cluster. `corral vdi assign` and
  `corral vdi connect` without `--broker` use your kubeconfig and do not ask the pool.
- **Names.** A person who may not use a pool does not see it on the Desktops screen, and
  a claim answers as if it did not exist. The task log shows its events only to admins
  and to the person who made them. But everybody who can sign in to `corral web` sees
  the names of all VMs, also those of the pool: in the list of VMs, in their events and
  numbers, in tasks such as "share folder", and in `/metrics`. Give a pool a name that
  is no secret.

## The size of a pool

```bash
corral vdi pool scale devpool --size 8
```

A pool grows by clones of its template. It shrinks by free desktops: first the
ones that nobody ever had, and of those the highest number.

- **A desktop that somebody has is never deleted**, also when the claim comes at
  the same moment. Before Corral deletes a desktop, it reserves it with the Lease
  that a claim needs too. If too few desktops are free, the pool gets as small as
  it can. The command then fails and names the ones that stay.
- **Home disks stay.**
- **A free desktop of a persistent pool can have files** of the person who had it.
  Corral deletes only desktops that nobody ever had. `--delete-used` deletes the
  others too, with their disks. The mark for "nobody" is the annotation
  `corral.dev/vdi-claimed-at=never`, which Corral writes when it makes the desktop.
  Each claim, also by an older Corral, writes over it. Desktops from before this
  mark count as used. The mark knows nothing of an admin who worked in a free
  desktop.
- **Graphics cards.** A pool does not grow past the devices that are free. See
  [the capacity check](#gpu--host-device-capacity-validation). A desktop that is
  off counts too: it needs its card to start.
- **The template** of an ephemeral pool is on its desktops. Of a persistent pool,
  it is in the [settings](#settings-of-a-pool). A pool that an older Corral made
  does not have it there: name it once with `--from`.

If this stops half way, a desktop can stay reserved. `corral vdi unassign
<member>` frees it. Then run the command again.

Two admins can do this at the same time. The pool never gets smaller than the
smaller of the two sizes, and may need one more run to get to the last one.

### A pool that follows the demand

```bash
corral vdi pool scale devpool --min 5 --max 40 --ready 3
corral vdi pool scale devpool --max 60             # changes one number
corral vdi pool scale devpool --fixed --size 10    # back to a fixed size
```

An admin can also do this in the dashboard: **Size**, beside the pool on the Desktops
page. That form cannot give a pool another fixed size: `--size` does.

The [broker](#self-service-broker) in `corral web` then keeps the size. Without
it, nothing happens. The size is **the desktops that people have, and `--ready`
more; at least `--min`, at most `--max`**. In the example, 10 people have a
desktop and the pool has 13.

- **A pool needs a `--max`** for this. `--min` and `--ready` are 1 if you do not
  say them. `--min` cannot be 0, because the desktops carry the marks of the pool.
- **`--size` is for a pool with a fixed size.** For one that follows the demand it
  is refused, so that nobody ends that by accident. `--fixed` ends it, and the pool
  keeps the desktops that it has.
- **A desktop counts as in use as long as it belongs to a person**, also when it is
  off. One that an update has reserved is not ready, but counts for the maximum.
- **It grows at once**, after the claim that took a ready desktop. A new desktop is
  off until somebody claims it.
- **It shrinks after 10 minutes** with too many desktops, and only by as many as
  were too many all that time. It takes the free ones that nobody had.
- **Nobody is free, but the pool can grow:** the person sees "Your desktop is being
  made". The page asks again every 5 seconds and gets the desktop when it is there.
  Each person who waits gets a desktop of their own. Somebody who does not ask for 3
  minutes, for example after closing the page, does not count any more. `corral vdi
  assign` goes past the broker and does not wait.
- **A clone fails:** Corral takes away what is left of it and tries again after 30
  seconds, then 1, 2, 4, 8, 16 and 30 minutes. The dashboard shows that and the next
  try. Admins also see the reason, and `corral vdi pool show` has it. A restart of
  `corral web` keeps the count and starts the wait again.
- **Graphics cards:** the pool does not grow past the devices that are free. That is
  no failure. The status says it, and Corral looks again each minute.
- **Settings that are gone or that Corral cannot read:** it makes nothing and deletes
  nothing. The same if the API server does not answer.
- **Clones use at most half of the jobs of the broker**, 2 of 4 at a time, for all
  pools together. The others are for releases, so a slow storage does not keep people
  from giving back a desktop. A clone waits for its turn like a release, so many
  releases do not stop it either.

**Busy hours.** A pool can have its desktops ready before the people come:

```bash
corral vdi pool scale devpool --busy "mon-fri 07:00-10:00 Europe/Berlin" --busy-min 30
corral vdi pool scale devpool --busy none          # ends that
```

- In these hours the pool has at least 30 desktops. After them it shrinks as always.
- `--ready` stays as it is. So the pool does not make another desktop for each person
  who comes, as long as the 30 last.
- **Start them early enough.** The broker makes two desktops at a time, and storage
  that copies whole disks needs minutes for each.
- The desktops are made, but off: a claim starts one, so the first screen takes as long
  as a boot. The home disk and the account belong to one person, and a VM gets both only
  when it starts. A spare that already runs could have neither.
- Days are `mon` to `sun`, as a list or a range, or `daily`. Hours such as
  `22:00-06:00` go into the next day. The time zone has to be there, and the hours
  follow its clock, also when that changes for the summer.
- An older Corral does not know this setting. It stops at the pool and says so, so
  update all of them first.

**A persistent pool shrinks little.** A free desktop that somebody had can have their
files. It is ready for the next person, but the broker never deletes it. And a person
who does not come back keeps the desktop: it counts as in use, and the pool makes
another one for the next person, up to the maximum. When the pool is full, new people
get no desktop. An admin has to look at who still needs theirs:

```bash
corral vdi unassign devpool-7 --wipe      # the person does not need it any more
corral vdi pool scale devpool --delete-used    # deletes the free ones that are too many
```

An ephemeral pool does not have this problem: the broker can release a desktop by
itself (see [Sessions and reclaim](#sessions-and-reclaim)), and deletes any free one.

More than one `corral web` can serve the same pools. Each reserves a desktop before it
makes or deletes it, and then counts again, so they never pass the maximum. When one
stops in the middle, another goes on with its work after 3 minutes. People who wait
are known only to the server that they asked.

## A new image for a pool

```bash
corral vdi pool update devpool --image bluefin
```

This is for ephemeral pools. Corral builds a new template VM beside the one in
use, for example `devpool-golden-2`, with the size of the old one. Then:

- It makes each free desktop again from the new template, one after the other.
  Nobody can claim a desktop while that happens.
- A desktop that somebody uses is left alone. It gets the new image when its
  claim ends.
- If the build fails, the pool does not change.

An image can build and then not start. `--try 10m` finds that before anybody gets
it:

```bash
corral vdi pool update devpool --image bluefin --try 10m
```

Corral then starts one VM from the new template, which is in no pool. If the QEMU
guest agent in it answers for half a minute, the update goes on. If it does not do so
within the time, the pool stays as it is, and the command fails. The VM is deleted in
each case. The image needs `qemu-guest-agent`, and the cluster needs room for one more
desktop. A guest that starts and has no working desktop session passes.

`--from VM` takes a template that you made. Use it too when an update stopped
half way: `corral vdi pool update devpool --from devpool-golden-2` goes on, and
skips the desktops that have the new image. If a desktop stays "updating",
`corral vdi unassign <member>` makes it again and frees it.

An admin can also do this in the dashboard: **New image**, beside the pool on the
Desktops page. It asks for an image or a template, and tries it for 10 minutes unless
you turn that off. The row of the pool says how far it is, and why it stopped. To build
from an image there, `corral web` needs the bootc plugin (the `corral:bootc` image). The
work ends when `corral web` stops: free desktops can then stay reserved. Do it again
with the name of the new template, if that VM is there, or else with the image.

A desktop of a pool cannot be a template: each new desktop would have the files that are
on it.

Corral does not delete the old template. To go back, run the update with
`--from` and its name. Delete it with `corral delete` when you do not need it.

A persistent pool cannot be updated: its desktops keep their disks, so nobody
would get the new image. For those, see
[Updates that wait for people](#updates-that-wait-for-people).

## Home disks

With `--home-size`, each person has a disk of their own in the pool. It holds
the home folders, and it is on whichever desktop the person gets:

```bash
corral vdi pool create devpool --image bluefin --size 5 --ephemeral --everybody \
  --home-size 20Gi --home-storage-class ceph-block
corral vdi home list
```

The disk is a PVC with the name `corral-home-<hash>`. The hash hides who it
belongs to in object names; the annotation `corral.dev/vdi-home-owner` has the
identity, for admins.

**Storage.** Use a storage class that all nodes can reach. With a class that
is local to a node, a person can only get desktops on the node with the disk.
Take one with snapshots too, if your backups need them. Corral does not move a
home disk to another class later. Without `--home-storage-class`, home disks
use the class of `--storage-class`, and without both, the default class of the
cluster.
`--home-access-mode ReadWriteOncePod` makes the storage refuse a second VM too,
if its CSI driver can do that. This stops live migration, which
`ReadWriteOnce` stops as well.

**A claim** puts the disk into the VM while the VM is off, and starts it. If a
free desktop runs, Corral stops it first. If the disk cannot come along, the
claim fails and the desktop goes back to the pool, so nobody works on a
desktop that forgets.

**A release** stops the VM, waits until it is gone, and takes the disk out. If
the VM does not stop within 3 minutes, for example because its node is gone,
the claim and the disk stay where they are. The release can be sent again.

**One desktop at a time.** The PVC says which desktop has it, in
`corral.dev/vdi-home-member`. Corral changes this mark only if nobody else did
in between, and looks for any other VM with the disk before each new use. A
person who has a desktop in the pool gets that one again, not a second one. A
claim answers 409 when the disk is on another desktop, and says which. If a
crash left it there and nobody uses that desktop, `corral vdi unassign
<member>` frees it.

This protects against Corral itself and against VMs that you made with the
disk. It does not protect against somebody who adds the disk to a VM by hand
during a claim. `ReadWriteOncePod` does.

**Nothing deletes a home disk** but this command, which wants the name of the
disk and refuses one in use:

```bash
corral vdi home delete corral-home-1090e6414a63a1a768429e7a
```

A release, `corral vdi pool delete`, `corral delete` and `corral gc` leave
home disks. A new pool with the old name gives them back to their people. If
you delete the whole namespace, they are gone.

**In the guest.** `--image` prepares the image: it passes `--home-disk` to
`corral bootc create`. The guest then finds the disk by its serial,
`corral-home`, and mounts it as the home folders before anybody can sign in.

- A new disk gets an ext4 file system. Corral never formats a disk that has
  something on it.
- Home folders that the image has, such as the one of `--user`, are copied to
  the disk the first time.
- A free desktop has no home disk and starts without one, for example for an
  update.
- If the disk is there but does not mount, nobody but root can sign in. The
  reason is in `journalctl -u corral-home`.

A golden VM for `--from` needs the same. Build it with
`corral bootc create --home-disk`, or mount the disk with the serial
`corral-home` yourself. Corral has no such part for Windows.

**Things to know:**

- The home folders belong to a user ID, not to a name. Give an account the same
  user ID in each image of the pool.
- Anyone who can sign in to the desktop of a person can read the disk that is
  in it. Without [accounts](#accounts), the account in the image is the same for
  all.
- A snapshot of a desktop in use has the home disk in it. Release the desktop
  before you restore one, or the files go back in time too.
- You cannot add home disks to a pool that exists. Make a new pool.

## Accounts

> **Preview.** The tests sign people in to real GNOME desktops, in QEMU and in a
> pool on a cluster with one node. The images are `silverblue-main` (Fedora 45) and
> `yellowfin-gnome` (AlmaLinux Kitten 10) from [Bootables](https://bootables.org).
> Not tested: several nodes, shared storage, and a template that `--image` builds in
> the cluster. Try it with test people first.

With `--accounts`, each person has an account of their own in the desktop. The
desktop signs it in by itself, without a password:

```bash
corral vdi pool create devpool --image bluefin --size 5 --ephemeral --accounts --everybody
```

Add `--home-size` for [home disks](#home-disks). It works without them too; then
the files go away with the desktop.

**Who may open the console is all that protects the desktop.** It shows the open
session of the person, not a sign-in screen.

- In `corral web`, only the holder and the admins can open it. Another Corral
  server with the [peer token](user-guide.md#backends-contexts-and-peers) cannot,
  because that server may let everybody in.
- An admin can open a person's signed-in desktop at any time, and this gate does
  not ask or tell the person, so tell your users.
- Only the holder and the admins see the whole guest info. Everybody else gets the
  OS and the version of the guest agent, without the name of the account.
- The broker needs `CORRAL_ADMINS`. Without it, everybody may open every console.
  A claim then answers 409, and so do the start and the console of a desktop
  that somebody got before.
- A `corral web` with the broker off, or with a broker that does not serve the
  namespace, does not know who has a desktop. It opens these consoles for nobody.
  `corral vdi assign` works without `CORRAL_ADMINS`.
- **The gate is for the consoles.** Admins of `corral web` can still export the
  disk of a desktop, and without `CORRAL_ADMINS` everybody is an admin.
- **Kubernetes users with rights to `virtualmachineinstances/vnc` land in the
  open session of a person.** The same is true for the serial console if the
  image signs in there. Keep these rights for admins.

**The account.** The login is the part of the identity before the `@`, with
`a-z`, `0-9`, `_` and `-` only: `Alice.B@example.com` becomes `alice-b`. A name
that systems use, such as `root`, gets `u-` in front. The account always has the
user ID 1000 and the home folder `/home/person`, so a home disk fits in each
desktop and each new image. It has no password and is in no other group. The
person cannot use `sudo`.

**How it works.** A claim makes a Secret with a version and the login, and no
password, and puts it into the VM as a small read-only disk with the serial
`corral-session`. A unit in the guest reads it before anybody can sign in. The
release waits until the VM is gone, deletes the Secret, and makes the desktop
again. A free desktop has no such disk and signs nobody in.

**Nobody is signed in when something is wrong:** the disk does not mount, has an
unknown version or a login that is not allowed; the system has an account with
the login; somebody else has the ID 1000; the home disk does not mount; or the
home folder belongs to somebody else. The reason is in
`journalctl -u corral-session`.

**Shared folders and printers.** To open a
[shared folder](../display/README.md#a-shared-folder) or a printer, the desktop
needs `spice-webdavd`. Fedora Silverblue has it. AlmaLinux 10 has no package for
it, also not in EPEL. For an image without it, the build adds a small program of
Corral's own, which needs `python3` in the image, and no `avahi-daemon` or
download. The build says when the image has neither. The program is tested against
Corral's side of the port over a Unix socket. It has not been tried in a real
AlmaLinux desktop.

Such a desktop also [adds a shared printer](../display/README.md#a-printer) by
itself and removes it afterwards, if the image has `python3` and CUPS (`lpadmin`,
`lpstat`). Other guests add it once by hand. This has not been tried in a real
desktop VM.

**The image.** `--image` passes `--session-disk` to `corral bootc create`. A VM for
`--from` must be built with that flag. The image must have GDM, and no account and
no group with the ID 1000. The build refuses others, and `--user` with
`--session-disk`. It also turns off the screen lock, the sign-out and the change of
users in GNOME, because nobody could come back without a password.

**Things to know:**

- Only ephemeral pools can have accounts. In a persistent one, the next person
  would have the user ID of the one before, and could read what they left.
- You cannot add accounts to a pool that exists. Make a new pool.
- A clone or a snapshot of a desktop in use has the files of its person. While
  that person has the desktop, a clone signs in as them too.
- The keyring is open, so online accounts and saved passwords are there on the
  next desktop too. Its key is on the home disk, where only root reads it. Whoever
  can read that disk can read the keyring, like all other files on it.
- `corral vdi pool delete` waits until the desktops are gone, because their
  claims keep other people out while they stop.

The design is in [RFC-0006](rfc/0006-desktop-accounts.md).

## Native USB Redirection

[`corral usb attach`](usb.md) gives a USB device of your computer to a KubeVirt VM, with the native USB redirection of KubeVirt, not legacy SPICE. For assigned desktops, `corral vdi usb redir <member>` is an alias of it that first checks the assignment. `corral vdi usb list` is the same as `corral usb list`.

- **Use cases**: Hardware security keys (YubiKey / FIDO2), smartcards (CAC/PIV), USB tokens, and external peripheral passthrough.
- **Prerequisites & constraints**:
  - Needs Linux and the `virtctl` client binary on the local machine. The program `usbredirect` is not needed.
  - `--device` takes `vendor:product`, such as `1050:0407`.
  - The desktop member must be **assigned**, and it must **run** in KubeVirt.
  - An ownership authorization check (`--user`) ensures that a user can redirect local devices only to their own desktop.
  - KubeVirt VMs support USB redirection; CT and non-KubeVirt backends report actionable unsupported errors.
  - The VM needs USB ports: `corral usb on <member>`, and then a restart.
  - Before it attaches a device, the command displays the security implications (host device exclusivity, migration blockage, guest trust boundaries).


## Connect

Connect turns a claimed desktop into one console (#229). It uses the
console transports that Corral already has and adds no display protocol.
The rules are the same everywhere:

1. A CT member offers only its terminal (xterm.js in the browser).
2. A VM with Corral's [integrated display](../display/README.md) offers that,
   as RDP without a sign-in to the display. It has no VNC.
3. Another VM offers RDP when TCP 3389 answers on the guest. The browser
   runs it with IronRDP through the RDCleanPath proxy
   ([ADR-0002](adr/0002-browser-rdp-via-ironrdp.md)).
4. If RDP does not answer, the VM offers VNC (noVNC in the browser) when it
   has a graphics device. Its serial console comes last.
5. A desktop with [accounts](#accounts) offers only its screen: the display of
   Corral, or VNC. RDP in the guest and the terminal ask for a password, and
   its account has none.

The first protocol on the list is the target. The others are the fallbacks,
in order. The answer also says why it skipped a protocol, for example
`rdp: TCP 3389 did not answer at 10.244.1.17:3389`. The broker probes again
for each request, so a guest whose RDP service starts or stops gets the
correct protocol at its next connect.

Only the holder of the desktop or an admin gets a target. A claim that
ended gives 404. An expired claim and a stopped desktop give 409, with the
action to take first: claim the pool again, or start the desktop.

**In the web UI**, the broker adds **Desktops** to the sidebar. The screen
lists your desktops and the pools. **Get a desktop** claims a member,
**Connect** opens the console tab that the broker chose, and **Release**
gives an ephemeral desktop back. For a persistent one, an admin has **Take back**. Only the holder and the admins can open the
console websockets of a claimed desktop. Other VMs keep the access rules
they had before.

**In the apps**, the Desktops page does the same. If the pool has to make a
desktop first, the app asks again until it is there, and opens it (the GNOME
app) or says so (the Rune app). A desktop that is being updated, or that waits
for a machine, says that and cannot be opened.

**On the command line**, `corral vdi connect <member>` prints the target.
`--open` opens it.

| Mode | What `connect` uses | `--open` starts |
|---|---|---|
| `--broker https://corral.example.ts.net` (or `CORRAL_VDI_BROKER_URL`) | The broker's answer, with your tailnet identity | The browser on the Desktops screen, which connects to the desktop |
| Without `--broker` | Your kubeconfig credentials; `--user <login>` requires that this user holds the desktop | `xfreerdp` for RDP, `virtctl vnc`, `virtctl console`, or a shell in the CT |

Without `--broker`, the RDP probe runs from your machine. The command
offers RDP only if your machine can reach the guest address. Use `--kind ct`
for a CT member. The `corral-auth` gateway signs in with a browser, so
`--broker` works through the Tailscale ingress only.

## Troubleshooting

- **`golden VM "X" not found`** — the `--from` VM doesn't exist in the
  target namespace. `corral vdi pool create` does not search other
  namespaces. Pass `-n` to match the namespace where the golden VM lives.
- **`timed out ... waiting for the clone to produce VM`** — the clone
  controller of KubeVirt did not produce the target VM within 2 minutes. Check
  `kubectl get virtualmachineclone -n <ns>` for the phase of the clone object.
  A stuck clone almost always has one of two causes. The first is a
  StorageClass/VolumeSnapshotClass issue (see Prerequisites above). The second
  is a PVC on the source VM that is not snapshottable. This is a real failure
  mode that we found live. The RFC's commit history shows the bug that
  motivated the wait/timeout logic.
- **`pool has no free members`** — every member already has a user, or
  another claimant won its Lease race. Either `corral vdi unassign` one, or
  make the pool bigger with [`corral vdi pool scale`](#the-size-of-a-pool). A pool
  that follows the demand is at its maximum then, or cannot make a desktop now:
  `corral vdi pool show` says why.
- **A claim is stuck after a partial failure** — inspect
  `kubectl get lease -n <ns> corral-vdi-<member> -o yaml`. Corral
  intentionally keeps the Lease if the label update or the VM startup fails.
  This way, a second user does not get a half-configured desktop. The owner can retry
  `corral vdi assign`; after the one-hour expiry an administrator can retry
  and recover the member.
- **A person does not see a pool, or gets `pool not found`** — the pool is not for
  them. `corral vdi pool show <pool>` prints who may use it, and `GET /api/whoami` shows
  the login and the groups of the person. If the settings cannot be read, an admin sees
  the reason on the Desktops screen. See [Who may use a pool](#who-may-use-a-pool).
- **`the home disk is in use`** — another desktop has it. The message names
  that desktop. See [Home disks](#home-disks).
- **`insufficient device capacity for "X"` or `device admission failed`** —
  The golden VM asks for host devices (PCI passthrough, mediated vGPU, SR-IOV).
  But the capacity of the cluster cannot satisfy `size * per_vm_devices` across
  the nodes. `corral vdi pool create` and `pool scale` validate the allocatable devices, minus
  the active VMI allocations. They refuse up front, before any partial clones
  exist.
- **Assigned member won't start** — `corral vdi assign` shows the
  `virtctl start` error directly. Typical causes are a lack of cluster
  capacity, or a feature-gate that the golden VM's spec needs. The claim
  stays on the member when the start fails, so a second user does not get
  it. Retry the start after you fix the cause (the broker's `start` route,
  or `corral start <member>`), or run `corral vdi unassign` to back out.
- **A release fails** — the member stops before its claim ends. If the stop
  fails, the holder keeps the claim and can send the release again.
  An ephemeral member is made again first, and a release waits two minutes for
  that. Storage that copies the whole disk can need longer. The next release
  goes on with the same copy.

## Upgrade from v0.6.0

v0.6.0 kept an assignment only on the VM: the `corral.dev/vdi-assigned-to`
label and the `corral.dev/vdi-claimed-at` annotation. It had no Lease. The
current release keeps that state and does not migrate it:

- `corral vdi pool list` and the broker show the member as assigned. The broker
  does not count it as free, and a claim from a different user does not get it.
- A claim from the identity in the label adopts the member: Corral creates
  its Lease and keeps the desktop. A v0.6.0 label value cannot hold `@`.
  Thus adoption works only when the broker identity is the same string, for
  example `alice` and not `alice@example.com`.
- Any other assignment stays until an administrator runs
  `corral vdi unassign <member>`. That stops the member and frees it.

`pkg/vdi/upgrade_test.go` reads the v0.6.0 state from
`pkg/vdi/testdata/v0.6.0/`. `scripts/e2e-vdi.sh` builds `corral-vdi` from the
v0.6.0 tag and assigns a member with it on the kind cluster. Then it checks
the rules above against the current broker.

## GPU & Host-Device Capacity Validation

When a golden VM asks for host devices or GPUs (via `gpus` or `hostDevices` in its spec), `corral vdi pool create` and `corral vdi pool scale` do pre-flight capacity admission:
1. **Device type classification**: Inspects the KubeVirt configuration. It distinguishes between exclusive PCI passthrough (`pciHostDevices`), mediated vGPU devices (`mediatedDevices`), and external device providers (vGPU/SR-IOV).
2. **Allocatable vs. Allocated totals**: Queries the allocatable resources per node, and the active VMIs, to compute the actual remaining capacity.
3. **Concurrency & Topology constraints**: Ensures that the total device count is enough. Also ensures that node placement can satisfy multi-device requirements per VM.
4. **Actionable failure reports**: Refuses impossible pools before any mutation and reports resource shortages with per-node availability breakdowns.

### Hardware Limitations
- **Single-VM Full Passthrough**: Some physical GPUs attach via full PCI passthrough (e.g., consumer GPUs without SR-IOV/vGPU support). Each such GPU is strictly 1:1 exclusive to a single VM instance that runs. A pool of size $N$ needs $N$ distinct physical GPUs that are allocatable across the cluster nodes.
- **Mediated / vGPU Shared Use**: Mediated devices (NVIDIA GRID/vGPU, Intel GVT-g) allow multiple pool members per physical card. The configured profile limit sets the maximum.

## Current limitations (by design, not bugs)

- **Only the demand of now counts.** A pool that
  [follows the demand](#a-pool-that-follows-the-demand) knows no time of the day,
  and CT pools have a fixed size.
- **No update of persistent pools.** `pool update` is for ephemeral ones.
- **Home disks and accounts are for VM pools on KubeVirt.** CT pools do not have
  them.
- **Accounts are for GNOME with GDM.** There is no part for other desktops or for
  Windows.
- **CT-backed pools are a separate command.** `corral vdi ct-pool` manages
  ephemeral pools of Containers (CT) with a declared size and a reconciler.
  See [CT-backed pools](vdi-ct-pools.md).

None of this is a secret. See [RFC-0001](rfc/0001-vdi-plugin.md) for the
full phased plan, and [docs/vdi-epic-status.md](vdi-epic-status.md) for the
hardware gating and dependency chain. The level table at the top of this
page names the surfaces that stay Preview.

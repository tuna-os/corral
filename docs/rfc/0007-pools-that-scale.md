# RFC-0007: Desktop pools that scale with demand, and who may use them

**Status:** Proposed. The five [decisions](#decisions) were made on 2026-12-24.
The [open questions](#open-questions) wait for the maintainer.
**Date:** 2026-12-25
**Tracks:** [#951](https://github.com/tuna-os/corral/issues/951), for #952 to #962

## Summary

A pool of VMs has a fixed size and no settings. An admin guesses how many desktops
people need, an open tab that nobody uses keeps a desktop running, and anybody who
can sign in can take a desktop from any pool.

Proposal: each pool gets a small set of settings. With them, the broker

- makes desktops before people need them, and removes unused ones,
- stops a desktop that nobody uses, and
- gives a desktop only to the people who may have one.

All of it is off until an admin turns it on. A pool without settings works as today.

## Decisions

The maintainer decided on 2026-12-24:

1. **An idle desktop of a persistent pool stops and stays with its person.** One of
   an ephemeral pool is released, as today.
2. **A pool with no groups set is open** to everybody who signs in, as today.
3. **A person who leaves a group keeps the screen that is open**, and cannot
   connect again after that.
4. **Groups come from the OIDC sign-in and from a list in Corral**, because
   Tailscale sends no groups.
5. **The settings of a VM pool live in a ConfigMap**, as those of a CT pool do.
   There is no new CRD.

## What changes in the model

[docs/vdi.md](../vdi.md#mental-model) says that a pool is a set of labelled VMs, that
nothing watches it, that no loop repairs it, and that there is no other state. That
stays true for a pool without settings. For one with settings:

| Today | With settings |
|---|---|
| The labels of the VMs are the whole pool | A ConfigMap has what the admin wants. The labels still say what exists |
| Nothing makes or deletes a member by itself | The broker does, between a minimum and a maximum |
| The broker does not detect idle input | It does, where it can see keys and the mouse |
| A desktop that a person left is released | An idle desktop of a persistent pool stops, and the claim stays |
| Any user can claim from any pool | Only those whom the pool allows |

The Lease still says who has a desktop, and it is the only thing that does. The
settings never decide that.

## Settings

A ConfigMap for each pool has two parts: `spec`, which only an admin writes, and
`status`, which only the broker writes.

| Setting | Meaning | Not set |
|---|---|---|
| `min`, `max`, `ready` | The [size](#size) | Fixed size |
| `idle` | The [idle time](#idle-desktops) | Never idle |
| `allow` | [Who may use the pool](#who-may-use-a-pool) | Everybody who signs in |
| `rules` | Clipboard, files, folders, USB, printers (#961) | The switches of each VM |

**When the settings cannot be read**, each part takes the side that loses nothing.
"Cannot be read" also means a field that this version does not know.

- Size: make nothing and delete nothing.
- Idle time: nobody is idle.
- Access: only admins may use the pool.
- Rules: everything that has a rule is off.

A pool *without* a ConfigMap is not such a case. It is a pool as today. So a ConfigMap
that somebody deletes opens the pool again, and rights to delete it are rights to
open it. The marks on the members keep the fact that the pool once had settings: then
a missing ConfigMap counts as one that cannot be read.

## Size

    wanted = claimed + ready, but at least min and at most max

*Claimed* is each desktop that belongs to somebody, also a stopped one. *Ready* is
free, made and switched off. One that is being made counts as ready, so that the
broker does not order it twice. One that failed, or that an update holds, does not.

- **A pool that scales must have a maximum.** Without it, a mistake fills the cluster.
- **Growing** happens at once: a claim takes a ready desktop, and the broker makes the
  next one.
- **Shrinking** waits until there were too many for 10 minutes without a break. Then
  the broker reserves a free desktop with the same Lease as a claim, looks again, and
  deletes it. Nobody can get a desktop that is about to go.
- **A claimed desktop is never deleted.** If `max` drops below the number of claimed
  desktops, the pool shrinks as people give theirs back.
- **A failed clone** is tried again after 30 seconds, then after twice as long each
  time, up to 30 minutes. The dashboard says why.
- **No free desktop:** if the pool may grow, the person waits and sees that their
  desktop is being made. At the maximum, they see that the pool is full.

**Persistent pools grow and hardly shrink.** A desktop stays with its person when it
stops, so the pool follows the number of *people*, not the number at work. Its
maximum is the number of people who may have one. A free desktop of such a pool can
have the files of somebody on it. The broker deletes only desktops that nobody ever
had, and an admin decides about the others (#954).

**Ready desktops are switched off.** With accounts or home disks, Corral starts the
desktop anew at each claim anyway, so one that runs would save nothing. For other
pools it would save the time of a start. That is a later step.

### Machines

Corral adds and removes no machines, and gets no code for clouds. When a desktop does
not fit, its pod waits, and Cluster Autoscaler or Karpenter adds a node for it. Two
marks on the pod of a running desktop keep both from emptying its node (#956).

Ready desktops are off, so they do not hold a place on a node. With few nodes, the
first person in the morning waits for a machine.

## Idle desktops

A desktop is idle when no key was pressed and the mouse was not used for the time in
`idle`, in any of its open consoles.

| Console | How the last input is known |
|---|---|
| VNC and RDP in the browser | `corral web` passes the stream on and can read it |
| The apps, over Corral's display | The display keeps the time and tells it when asked (#958). It never says which key |
| A native client, a peer, an older display | **Not known.** Such a desktop is never idle |

Then:

1. A notice is on the screen for two minutes. Any key or movement cancels it.
2. The console closes, and the time to come back starts, as if the person had closed
   it (`CORRAL_VDI_DISCONNECT_GRACE`).
3. After that, an ephemeral desktop is released. A persistent one stops, and the claim
   stays. The person gets the same desktop when they come back.

**Step 3 differs from today for persistent pools.** Today the broker *releases* the
desktop when the time to come back is over. It keeps its disks, but the claim ends, and
the next person can get that desktop. With an idle time set, it stays with its person,
also after they close the tab themselves. Without one, nothing changes. See
[question 1](#open-questions).

### What a person loses

When a desktop stops, all that was only in memory is gone: documents that were not
saved, open windows, and programs that ran. A long job without input counts as idle, and
so does a film. The guest is asked to shut down first, but a program that asks "Save?"
gets no answer.

- Persistent: all files stay.
- Ephemeral: only the home disk stays, if the pool has one.

The docs and the notice must say so. A pool for long jobs should have no idle time.

## Who may use a pool

`allow` is a list of logins and groups, for example `group:design` or
`alice@example.com`.

- **Groups of the sign-in** come from the ID token. `corral-auth` passes them on in a
  header, and only those that the admin listed (#959). `corral web` believes that
  header only next to a login that comes from OIDC, because Tailscale would pass on
  what a client sends.
- **Groups of Corral** are in a ConfigMap, with the logins in each. They work with each
  kind of sign-in. A group with the same name in both places has the people of both.
- **Admins** may use each pool.

| | On the list | Not on the list | Was on it, has a desktop |
|---|---|---|---|
| See the pool | Yes | No | No |
| Claim | Yes | No, also by its address | No |
| Open screen | Yes | – | Stays open |
| Start, connect | Yes | – | No |
| Release | Yes | – | Yes |
| Home disk | Yes | – | Stays, for an admin to delete |

A person who left a group keeps their claim until they release it, or the time to come
back is over, or an admin takes it. In a persistent pool with an idle time it stays
until an admin takes it.

**A change of groups is slow.** The groups are from the moment of the sign-in, and a
session lasts up to 8 hours. To shut somebody out at once, an admin takes them off
Corral's list or releases the desktop. `allow` keeps people from Corral's routes. It
does not keep out somebody who has their own rights in the cluster.

A server without `CORRAL_ADMINS` treats everybody as an admin. It refuses to give out
desktops of a pool with `allow`, as it does for pools with accounts.

## What can go wrong

| What | What happens |
|---|---|
| `corral web` stops while it makes a desktop | After the start, the broker finds the member that is half made by its marks, and finishes or deletes it |
| It stops while it deletes one | The reservation is still there. The broker takes it up again |
| Two `corral web` run | Leases keep a desktop from two people or two jobs. The size can pass its goal for a moment, but not the maximum: a member's name has a number up to `max`, and only one VM can have it. Idle times are wrong, because each process sees only its own consoles. Run one, as today |
| The clock of the server jumps | Times to wait are counted from what the process saw itself. After a restart they start again |
| The golden VM is gone | No new desktops, and the dashboard says so. Those that exist work |
| Storage is full, or a quota ends | Clones fail and are tried again more and more slowly. Ready desktops stay |
| A person claims while the pool shrinks | One of them gets the Lease. If it is the person, the desktop stays |
| The API server does not answer | The broker does nothing. It never takes "no answer" for "no desktops" |

## Limits

- **Fixed hardware.** Without an autoscaler, the cluster is the limit. A maximum above it
  gives desktops that wait.
- **Graphics cards** are given out whole. A pool with one card for each desktop cannot
  run more desktops than cards.
- **Time.** A new machine takes minutes, and a clone takes as long as the storage needs.
  bootc-vdi #13 measures that. `ready` hides it only for as many people as it says.
- **Storage that one node reaches** ties a desktop and a home disk to that node. New
  nodes do not help then.
- **Nodes that cannot run VMs.** Many cloud machines have no KVM. An autoscaler must add
  a kind that has it.

## Options that were not taken

- **KubeVirt's `VirtualMachinePool`** with the autoscaler of Kubernetes. It scales by
  load and does not know who has a desktop, so it could delete one that is in use.
- **A CRD and an operator.** Cleaner to watch, but it needs cluster rights to install,
  and Corral has none of its own today.
- **Settings in the marks of the members.** A pool without members would have none, and
  the members could differ from each other.
- **An agent in the guest for idle time.** It works for each client, but each image would
  need it, and the person can stop it.
- **Load of the CPU as a sign of use.** An update looks like work, and reading looks
  like nothing.

## Steps

Each is useful alone, and each is off until somebody turns it on.

1. #953: several jobs at a time. #959: groups of the sign-in.
2. #952: the settings. #954: resize by hand.
3. #955: the size by itself. #957: idle in the browser. #960: who may use a pool.
4. #956: marks for autoscalers. #958: idle in the apps. #961: rules.
5. #962 keeps ideas for later: set hours, room held in advance, machines that wake up, and
   the same for CT pools.

## Open questions

1. **Should a persistent desktop always stay with its person?** Today it is released when
   the time to come back is over, also without an idle time, and the next person can get
   it with the files of the one before. This RFC changes that only for pools with an idle
   time. Recommended: change it for all persistent pools, in an own release note.
2. **Is a missing ConfigMap of a pool that once had settings an error?** This RFC says yes,
   so that a deleted one does not open the pool.
3. **Is 10 minutes the right wait before a pool shrinks?** It is a guess. A clone that takes
   longer than that speaks for more.

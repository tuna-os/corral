# RFC-0006: An account for each person in a desktop pool

**Status:** Accepted on 2026-12-24, and built as option 6. It signs
people in to real desktops, in QEMU and in a cluster. See [Decisions](#decisions).
**Date:** 2026-12-24
**Tracks:** [#926](https://github.com/tuna-os/corral/issues/926)

## Summary

Corral knows who has a desktop, but the desktop does not. Everybody uses the
account that is in the image.

Proposal: when a person gets a desktop, Corral gives the VM a small read-only
**session disk** that has the name of the person. A part in the image reads it
before anybody can sign in, makes one account with that name, and signs it in
on the console. There is no password, so none can leak. The first version is
for ephemeral pools only, where the whole disk of the desktop goes when the
person leaves.

This works because Corral already checked who the person is, and lets only the
holder and the admins open the console of a claimed desktop.

## Decisions

The maintainer decided on 2026-12-24:

- **A desktop may sign its person in by itself**, without a password. Corral's
  console rules are the only door. This is for ephemeral pools only, and off by
  default (`corral vdi pool create --accounts`). Kubernetes users who may open
  the VNC of a VM land in the open session of a person. That is accepted.

The other questions have no answer yet. The code does the safer thing, and an
answer can change it:

- **No list of admins, no accounts.** A broker without `CORRAL_ADMINS` refuses to
  give out a desktop of such a pool, before a claim exists.
- **The person is no admin** in the desktop, and there is no option for it.
- **Home disks stay `nodev`** without `nosuid`, as they were.

The access of admins was reviewed and confirmed on 2026-12-25, on the
maintainer's behalf ([#947](https://github.com/tuna-os/corral/issues/947)). Every
`CORRAL_ADMINS` login may open a signed-in desktop, with no separate notice to
the holder and no consent from them. Another Corral server that uses the peer
token is refused.

## What must be true

1. A new person is in their own account, with no password that others know.
2. The next person cannot sign in as the one before, or read what they left.
3. No password is in a label, a log, a command line or the VM definition.
4. The home disk ([docs/vdi.md](../vdi.md#home-disks)) belongs to the account in
   each desktop and after each new image.
5. A free desktop starts without any account of a person, for example for an
   update.
6. When something is missing, nobody gets in. Nobody gets the account of
   somebody else.

## What we found

- **Every claim is a new boot.** Corral puts the home disk into the VM while it
  is off. So the account can come the same way, before the first sign-in, and
  Corral needs no channel into a guest that runs.
- **Files belong to a number.** The home disk stores user IDs, not names. If two
  desktops give a person different IDs, the person cannot read their own files.
- **KubeVirt 1.8 can turn a Secret into a disk.** A `secret` volume becomes an ISO
  image, and a disk can have a serial, which the guest finds in
  `/dev/disk/by-id`. The home disk uses such a serial already.
- **KubeVirt 1.8 has no field for SMBIOS type 11 strings.** systemd in a guest
  [can read credentials from there](https://man7.org/linux/man-pages/man7/systemd.system-credentials.7.html),
  but a VM definition cannot set them. It takes a hook sidecar, which is a
  feature gate and changes the domain XML.

The last two are from the KubeVirt source, not from a test on a cluster.

## Options

### 1. cloud-init at each claim

Corral writes a Secret with user data and puts it into the VM as a
`cloudInitNoCloud` volume.

- **Image needs:** cloud-init. Many desktop images do not have it.
- **For:** it is known, and Corral uses it for other VMs.
- **Against:** cloud-init can do anything as root, so the Secret is much more
  power than a name. It makes an account "once per instance", and decides that
  by the instance ID. KubeVirt takes that from the firmware UUID, so a persistent
  desktop looks the same to it for each person, and it would skip the new one.
  It never locks an old account.

### 2. QEMU guest agent

Corral runs commands in the guest at claim and release.

- **Image needs:** the guest agent, with commands allowed. Fedora and its
  relatives have blocked `guest-exec` by default; check it for each image.
- **For:** it also works without a new boot.
- **Against:** it runs after the desktop is up. A person can be at the sign-in
  before the account is there. Locking at release depends on a guest that
  answers, and the person may be its admin. It gives Corral a root shell in each
  desktop.

### 3. KubeVirt `accessCredentials`

KubeVirt sets a password or SSH keys from a Secret.

- **Image needs:** the guest agent, and an account that exists already.
- **For:** no code in the guest.
- **Against:** it sets a password and does not make accounts. It then takes a
  password that somebody has to carry to the person, which is what we want to
  avoid. SSH keys do not sign anybody in to a graphical desktop.

### 4. systemd credentials

`userdb.user.*` or `passwd.hashed-password.*`, read by systemd at boot.

- **Image needs:** a new systemd, and nothing else.
- **For:** the best fit in the guest. No code of ours.
- **Against:** KubeVirt cannot pass them (see above). A hook sidecar for each VM
  is a feature gate that a cluster admin must turn on. If KubeVirt gets a
  field for this, the session disk below can go away.

### 5. SSSD or OIDC against the identity provider

The guest asks the company's provider. SSSD 2.11 can
[read users from Keycloak and Entra ID](https://sssd.io/release-notes/sssd-2.11.0.html)
and sign them in with a device code.

- **Image needs:** SSSD 2.11 or later with its settings, and network access to
  the provider at sign-in.
- **For:** the real identity, with groups, a second factor, and a lock when an
  account ends. User IDs are the same everywhere. It is right for persistent
  pools and for Windows (through its domain).
- **Against:** a second sign-in after Corral's. The settings have a client
  secret, which would be in each desktop. It supports two products. Tailscale,
  which many Corral servers use for identity, is not one of them. It does not
  stop another person of the same company from signing in to a desktop that is
  not theirs, unless Corral also tells the guest who has it.

### 6. A session disk

Corral makes a Secret for the claim and puts it into the VM as a disk with the
serial `corral-session`, before the VM starts. It has two files, each with one
short value and no line end:

| File | Value |
|---|---|
| `version` | `1` |
| `login` | `alice` |

A unit in the image, like the one for the home disk, reads it. The first draft
had one JSON file. Two plain files need no JSON tool in the image, and there is
less to get wrong as root.

- **Image needs:** the unit. `corral bootc create` can add it.
- **For:** it is there before the sign-in. It needs no agent, no network and no
  cloud-init. A free desktop has no such disk, so it has no account. The file has
  a name and no secret.
- **Against:** it is a small format of our own. The image has to be prepared.
  Without a password, screen locks and `sudo` need an answer (see below).

## Comparison

| | Before the sign-in | No password | Image needs | Locks when the person leaves |
|---|---|---|---|---|
| 1. cloud-init | yes | possible | cloud-init | no |
| 2. guest agent | no | possible | agent with `guest-exec` | only if the guest answers |
| 3. `accessCredentials` | no | no | agent and an account | no |
| 4. systemd credentials | yes | yes | new systemd, a KubeVirt sidecar | yes, at the next boot |
| 5. SSSD | yes | yes | SSSD 2.11, network | by the provider |
| 6. session disk | yes | yes | one unit | yes, the desktop is made again |

## Recommendation

**Option 6, for ephemeral pools with a prepared image, off by default.** Option 5
stays possible later: the session disk can also tell SSSD which one person may
sign in.

### In the guest

The unit runs before `systemd-user-sessions.service`, as the home disk does.

1. No session disk: make no account, sign nobody in. This is a free desktop.
2. The file is not as expected: stop. Nobody but root can sign in.
3. Make the account with a locked password (`!` in `/etc/shadow`), and no
   groups that give admin rights.
4. Always give it the **same user ID, 1000**. A desktop has one person, so
   there is no clash, and the home disk fits in every desktop and image. An
   image for this must have no other account with that ID; the build checks it.
5. Make the home folder `/home/person`, on the home disk if there is one.
6. Tell GDM to sign in this account. The unit takes the setting out first and
   puts it back last, at each boot. Whatever fails in between, nobody is signed
   in. Other display managers are not supported; the build refuses an image
   without GDM.

If an account, a group or the ID 1000 is there already and the unit did not make
it for the same person, it refuses.

`login` is made by Corral from the identity: the part before the `@`, in lower
case, with `[a-z0-9_-]` only, at most 32 characters, and with a prefix when it
would be the name of a system account. Two people can get the same login. That
is no problem, because they are never on the same desktop and their home disks
have different names. The guest checks the login again and never puts it into a
shell command as text.

The home folder must not depend on the login: if the identity of a person
changes its spelling, the login may too. So the folder is `person` for all.

### In the cluster

- Each claim has a Secret of its own, `corral-session-<hash>`. The hash is from
  the UID of the claim's Lease, which no other claim ever has. The draft had
  one name per member; a VM with an old definition could then have started with
  the Secret of the next person. Now that Secret is gone, and the VM does not
  start.
- Corral makes it after the claim has its Lease and before the VM starts.
- A release deletes it when the VM is gone, before the desktop is made again. A
  failed release keeps the claim, as today. If Corral crashes, Kubernetes
  deletes the Secret with the Lease that owns it.
- The VM must not start with the disk of somebody else. The unit cannot see
  that. A start therefore looks at the claim again after it changed the VM, and
  a release marks the claim before it does anything.
- It is a switch of the pool, `--accounts`, with `--ephemeral` only.

### Why only ephemeral pools

In a persistent pool, the next person gets the disk of the one before. With one
user ID for all, they could read everything that is left outside the home
folder: `/var/tmp`, crontabs, containers, caches. A lock does not help, because
the files are open to the ID. Persistent pools need an ID per person that is
never used twice, and option 5 has that.

## Threats

| Threat | Answer |
|---|---|
| Somebody else opens the console of a desktop that signs in by itself | Corral lets only the holder and admins in, and closes the consoles at release. Kubernetes users who may open `virtualmachineinstances/vnc` get in too. **They get the open session of a person, not a sign-in screen as today.** Keep that right for admins. |
| `corral web` without `CORRAL_ADMINS` | Everybody is an admin there and can open each console. The broker refuses these pools, and the consoles of desktops that were claimed before. |
| `corral web` with the broker off, or another Corral server with the peer token | Neither can tell who may see the desktop. The consoles stay closed. |
| The name of the account shows in the guest info | Only the holder and the admins get the users, the mount points and the host name. |
| An admin opens the desktop of a person | They can, without a question. The person sees who did it and when, and the task log has it. |
| The person disconnects and the desktop stays open | It is claimed until the disconnect time ends, and nobody else gets the console. Then the desktop goes away. |
| A person becomes root in the guest | They can read their own disks only. The desktop is made again. The home disk stays theirs, so a bad program on it comes back with them, and only to them. |
| A person changes files on the home disk to attack the next boot | The unit runs as root and touches that disk. It runs nothing from it and does not follow links: the folder of the person is in one that only root can write to, and the unit touches nothing in it after it made it. The disk is `nodev`. |
| A strange identity, such as `root` or `$(reboot)@example.com` | The login has a small set of characters and a list of forbidden names. Both sides check it. |
| Somebody who may change the VM changes the session disk | They could change the whole VM before. Nothing new. |
| The Secret leaks | It has a login. The Lease has the whole identity. |
| Remote sign-in over SSH or RDP in the guest | The password is locked, so passwords do not work. RDP servers in the guest cannot sign the person in either; Corral's own display ([RFC-0005](0005-integrated-display.md)) does not need them to. |

## What does not work without a password

- **Screen lock.** The person could not open it. The build turns off the lock,
  the sign-out and the change of users in GNOME. Corral's own access is the
  lock. An image can let the person set a password,
  but that would be on the desktop and gone with it.
- **`sudo`.** Not possible, and in a pool that is a feature.

**Keyrings** work ([#937](https://github.com/tuna-os/corral/issues/937)). GNOME opens
one with the password of the sign-in. GDM can also take the password of an encrypted
disk for that, from the key `cryptsetup` in the kernel keyring of root. The unit makes
a random key for each home disk, keeps it there for root only, and gives it to GDM at
each boot. It does not protect the keyring from somebody who can read the home disk.
A key in a Secret would, also for a backup of the disk, but a lost Secret would then
lose the keyring.

## Steps

1. Done: the maintainer decided.
2. Done: the unit, with tests on a real file system: strange logins, no disk, a bad
   file, two boots with two people, a home disk from another image.
3. Done: the Secret in the claim and the release, with the failure tests that the home
   disk has. The rule to check: a desktop never runs with the session disk of a
   person who does not hold it.
4. Done: `corral vdi pool create --accounts`, off by default.
5. Done: `scripts/e2e-desktop.sh` in QEMU and `scripts/e2e-desktop/cluster.sh` in
   kind with KubeVirt, with an image of Fedora and one of AlmaLinux. They check the
   sign-in, the ISO that KubeVirt makes, SELinux, the GNOME settings, and the home
   disk. Not tested: several nodes, and a template that Corral builds in the cluster.
6. Later: persistent pools with option 5.

## Questions that are open

1. May the person be an admin in an ephemeral desktop, as a choice of the pool?
2. `nosuid` on the home disk: safer, but `sudo` inside containers of the home
   folder stops working. The home disk has only `nodev` now.
3. Is it right to refuse `--accounts` when `CORRAL_ADMINS` is empty?

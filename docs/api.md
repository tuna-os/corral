# Corral API Reference

> Full project docs: [README.md](../README.md), [SPEC.md](../SPEC.md),
> [architecture](architecture.md), [setup guide](kubevirt-proxmox-setup.md)

The web UI of Corral serves a REST API at port 8006 (`corral web`), plus
WebSocket bridges for VNC and serial consoles. All responses are JSON unless
noted otherwise.

The same API is available from the on-cluster deployment at
`https://corral.<tailnet>.ts.net`.

## Errors

Every error response has shape `{"error": "<message>"}` with a 4xx or 5xx
status code. `5xx` means the server couldn't reach the cluster (kubectl failed);
`4xx` means invalid input.

## Request IDs

Each response has an `X-Request-ID` header. When the request has an
`X-Request-ID` header of 1 to 64 characters from `A-Z`, `a-z`, `0-9`, `.`,
`_` and `-`, Corral uses that value. If not, Corral makes a new ID.

Corral writes the ID in each log record of the request. These records
include the backend commands, the Proxmox API calls, the requests to peers,
and the tasks that the request starts. Corral also sends the ID to its
peers. Give the ID in a bug report. See
[Collect evidence](troubleshooting.md#collect-evidence).

---

## VM lifecycle

### `GET /api/vms`

List all VMs across all namespaces. Merges live VMI data (IP, node) for
VMs that run.

**Response** (array):

```json
[
  {
    "name": "web",
    "namespace": "corral-vms",
    "status": "Running",
    "ready": true,
    "running": true,
    "cpu": 2,
    "mem": "4Gi",
    "disk": "20Gi",
    "ip": "10.42.0.15",
    "node": "bihar"
  }
]
```

### `POST /api/vms`

Create a VM.

**Request** fields:

| Field | Type | Required | Notes |
|---|---|---|---|
| `name` | string | yes | `[a-z0-9][a-z0-9-]*` |
| `namespace` | string | no | defaults to `corral-vms` (`CORRAL_NAMESPACE`) |
| `cpu` | int | no | default 2 |
| `mem` | string | no | e.g. `4G`, default `4G` (KubeVirt: `4Gi`) |
| `disk` | string | no | e.g. `20G`, default `20G` (KubeVirt: `20Gi`) |
| `containerDisk` | string | source | OCI containerdisk URI |
| `image` | string | source | catalog entry name (see `/api/images`) |
| `import` | string | source | qcow2/raw URL (CDI import) |
| `iso` | string | source | ISO URL (CDI import) |
| `bootc` | string | source | bootc image URI or bootc catalog name (needs bootc plugin) |
| `pvc` | string | source | existing PVC name |
| `sshKey` | string | bootc only | SSH public key baked into the disk |
| `node` | string | no | schedule on a specific node |
| `cloudInit` | string | no | cloud-init user-data YAML |
| `instancetype` | string | no | cluster instancetype name |
| `preference` | string | no | cluster preference name |

Exactly one *source* field must be set.

**Response** (201 Created):

```json
{"name": "web", "namespace": "corral-vms"}
```

**Bootc response** (202 Accepted, build is async):

```json
{"task": "bootc-web-1712345678"}
```

Poll the task ID at `GET /api/tasks/{id}`.

### `GET /api/vms/{ns}/{name}`

Get the raw JSON of the VM manifest (the kubevirt VirtualMachine object).

### `POST /api/vms/{ns}/{name}/{action}`

Execute an action on a VM. Valid actions:

| Action | Meaning |
|---|---|
| `start` | Power on |
| `stop` | Graceful shutdown |
| `restart` | Restart |
| `pause` | Freeze (kubevirt only) |
| `unpause` | Resume (kubevirt only) |
| `migrate` | Live-migrate (kubevirt only) — prefer the dedicated endpoint below |

**Response**: `{"status": "ok"}`

### `POST /api/vms/{ns}/{name}/migrate`

Live-migrate as a tracked background task with progress in the activity panel.
The trigger runs synchronously (so "not migratable / cross-vendor" errors come
back immediately); then the server watches the migration to completion.

**Body**: `{"targetNode": "bihar"}` (optional — empty lets the scheduler choose,
from among same-CPU-vendor nodes).

**Response**: `202 {"task": "migrate-…"}` — poll `GET /api/tasks/{id}`.

### `POST /api/vms/{ns}/{name}/tags`

Add or remove a tag, persisted as a `corral.dev/tag.<name>` VM label (so tags
survive round-trips and are `kubectl get vm -l`-selectable). `GET /api/vms`
shows the tags on every VM.

**Body**: `{"tag": "prod", "on": true}`

**Response**: `{"tag": "prod", "on": true}`

### `DELETE /api/vms/{ns}/{name}`

Delete a VM, its PVCs, DataVolumes, hotplug disks, snapshots, proxy
resources, and registry entry.

**Response**: `{"status": "deleted"}`

---

## Containers (CT)

Proxmox-style pet pods — plain Kubernetes pods, not KubeVirt VMs. See
`docs/adr/0005-containers-as-pet-pods.md` for the design.

### `GET /api/cts`

List all Containers across every namespace.

**Response**: `200`
```json
[{"name": "devbox", "namespace": "corral-vms", "node": "karnataka",
  "phase": "Running", "ready": true, "image": "debian:bookworm",
  "cpu": 2, "mem": "2Gi", "privileged": true}]
```

`phase` is the pod phase, or `"Stopped"` when no pod exists (the CT's
durable identity is its data PVC, which survives Stop). `node` is empty
when stopped/unscheduled.

### `POST /api/cts`

Create a Container.

**Body**:
```json
{"name": "devbox", "namespace": "corral-vms", "image": "docker.io/library/debian:bookworm",
 "cpu": 2, "mem": "2Gi", "disk": "10Gi", "storageClass": "", "privileged": true}
```

`privileged: true` seeds a persistent, mutable root filesystem onto the
data volume and `chroot`s into it (distrobox-style — package installs and
dotfiles survive Stop/Start). `false` (default) mounts the volume at
`/data` only.

**Response**: `201 {"name": "devbox", "namespace": "corral-vms"}`

### `POST /api/cts/{ns}/{name}/{action}`

`action` is `start` or `stop`. Stop deletes the pod but keeps the data
volume; Start recreates the pod from the spec recorded on the volume's
annotation.

**Response**: `{"status": "ok"}`

### `DELETE /api/cts/{ns}/{name}`

Delete a Container: its pod, Service (if it has a tailnet proxy), and
data volume.

**Response**: `{"status": "deleted"}`

---

## Hardware operations

### `POST /api/vms/{ns}/{name}/scale`

Change CPU count and/or memory. Body: `{"cpu": 4, "mem": "8G"}`. Live-hotplugs
when the VM is live-migratable; otherwise does a stop→patch→start.

**Response**: `{"status": "ok"}`

### `POST /api/vms/{ns}/{name}/volumes`

Hotplug a new disk. Body: `{"size": "10Gi"}`.

**Response**: `{"pvc": "web-disk-2"}`

### `DELETE /api/vms/{ns}/{name}/volumes/{vol}`

Detach a hotplugged disk. `{vol}` is the PVC name.

**Response**: `{"status": "removed"}`

### `POST /api/vms/{ns}/{name}/expand`

Expand an existing PVC. Body: `{"pvc": "web-disk-1", "size": "40Gi"}`. Needs a
StorageClass with `allowVolumeExpansion: true`.

**Response**: `{"status": "ok"}`

### `POST /api/vms/{ns}/{name}/nics`

Add a secondary NIC. Body: `{"nad": "lan", "iface": "eth1"}`. Needs Multus + a
NetworkAttachmentDefinition in the VM's namespace.

**Response**: `{"status": "ok"}`

---

## Hardware of local VMs

For a desktop app that starts its own `corral web`. The app sets
`CORRAL_DESKTOP=1`; every other server answers 404. All of these routes need
an admin, because they give the computer's folders and USB devices to a guest.
With `CORRAL_DESKTOP=1` the server also ends when its standard input closes.

| Route | Does |
|-------|------|
| `GET /api/local/usb` | The USB devices of this computer: `vendor`, `product`, `name`. |
| `GET /api/local/vms/{name}/hardware` | Processors, memory, disc, sound, microphone (off by default), clipboard, printers (off by default), shared folders, ports and USB devices, with `running`, `paused`, and `pending` when a change waits for the next start. |
| `PUT /api/local/vms/{name}/hardware` | Changes them. Send what GET gave. |
| `POST /api/local/vms/{name}/usb` | Gives a device to the VM, now and at each start: `{"vendor": 1921, "product": 21891, "name": "Stick"}`. |
| `DELETE /api/local/vms/{name}/usb/{id}` | Takes it back. `id` is vendor and product, 8 hexadecimal digits. |
| `POST /api/local/vms/{name}/disk` | Enlarges the disk: `{"size": "40G"}`. |
| `POST /api/local/vms/{name}/power/{action}` | `pause`, `resume`, `shutdown` (asks the guest) or `reset`. |
| `POST /api/local/vms/{name}/clone` | Copies a VM that is off: `{"newName": "copy"}`. |
| `GET /api/local/vms/{name}/stats` | Counters of the QEMU process: `cpuMillis`, `memoryBytes`, `readBytes`, `writeBytes`. `agent` is true when the guest's agent answers. |
| `GET /api/local/vms/{name}/display` | `{"socket": "…/qmp.sock"}`: where a program on this computer gets [QEMU's D-Bus display](https://www.qemu.org/docs/master/interop/dbus-display.html) of a running VM, with `add_client` and the protocol `@dbus-display`. 404 if its QEMU has only VNC. |
| `GET /api/local/vms/{name}/screenshot` | The display, as a PNG. |
| `POST /api/local/vms/{name}/rename` | Gives a VM that is off another name: `{"newName": "desk"}`. |
| `GET /api/local/vms/{name}/clipboard` | What was copied in the guest: `{"text": "…"}` or `{"png": "base64"}`. Needs the clipboard setting and `spice-vdagent` in the guest. |
| `PUT /api/local/vms/{name}/clipboard` | Puts the same into the guest. |
| `POST /api/local/vms/{name}/files?name=a.txt` | Puts the body into the guest as a file, normally in Downloads. |
| `GET /api/local/vms/{name}/logs` | The ends of the logs: `qemu` and `serial`. |

---

## USB devices for KubeVirt VMs

See [USB devices](usb.md). The device is on the client's computer.

### `GET /api/vms/{ns}/{name}/usb`

**Response**: `{"enabled": true, "ready": true, "running": true, "allowed": true}`.
`enabled` is the setting of the VM, `ready` says that the running VM has the
ports, and `allowed` says that this server has `CORRAL_USB=1`.

### `PUT /api/vms/{ns}/{name}/usb`

Gives the VM ports for USB devices at its next start, or takes them away. Body:
`{"enabled": true}`. Answers 403 without `CORRAL_USB=1`.

### `GET /api/usb/{ns}/{name}` (WebSocket)

Passes one USB device on. It needs `CORRAL_USB=1` and the right to open the
VM's console. The server first sends one line of JSON, `{}` or
`{"error": "…"}`. After that line, both sides speak the usbredir protocol in
binary messages.

### On the desktop app's own server

These routes exist with `CORRAL_DESKTOP=1` only, as in
[Hardware of local VMs](#hardware-of-local-vms).

| Route | Does |
|-------|------|
| `POST /api/local/usb/remote` | Gives a device of this computer to a VM on another Corral server: `{"server": "https://lab", "token": "…", "namespace": "vms", "name": "desk", "context": "", "device": {"vendor": 1921, "product": 21891, "name": "Stick"}}`. |
| `GET /api/local/usb/remote` | The devices that VMs elsewhere have: `id`, the same fields without the token, `active`, and `error` if it ended by itself. |
| `DELETE /api/local/usb/remote/{id}` | Takes one back. |

---

## Snapshots

### `GET /api/vms/{ns}/{name}/snapshots`

List snapshots for a VM. Needs the `Snapshot` feature gate.

**Response**: array of `{name, phase, creationTime}`

### `POST /api/vms/{ns}/{name}/snapshots`

Create a snapshot. Body: `{"name": "before-upgrade"}` (optional; auto-named).

**Response**: `{"name": "before-upgrade"}`

### `POST /api/vms/{ns}/{name}/snapshots/{snap}/restore`

Restore a VM to a snapshot. The VM is shut down during restore.

**Response**: `{"status": "restoring"}`

### `DELETE /api/vms/{ns}/{name}/snapshots/{snap}`

Delete a snapshot.

**Response**: `{"status": "deleted"}`

---

## Clone & template

### `POST /api/vms/{ns}/{name}/clone`

Clone a VM (definition and disks). Stop the VM first. Body:
`{"target": "web-clone"}`. Needs the `Snapshot` feature gate + a
`VolumeSnapshotClass`.

**Response**: `{"target": "web-clone"}`

### `POST /api/vms/{ns}/{name}/template`

Mark or unmark a VM as a template. Body: `{"on": true}`.

**Response**: `{"isTemplate": true}`

---

## Image library & catalog

### `GET /api/images`

The built-in catalog of OS images — curated, ready-to-boot containerdisks.

**Response** (array):

```json
[
  {
    "name": "fedora",
    "description": "Fedora 42 cloud",
    "containerDisk": "quay.io/containerdisks/fedora:42",
    "defaultUser": "fedora"
  }
]
```

The response then adds the user-defined custom sources, each with the flag `"custom": true`.

`GET /api/images?type=bootc` gives the bootc catalog instead: the base images of
Fedora and CentOS, then the images of [bootables.org](https://bootables.org).
A field that says nothing is left out, such as `desktop` for a server image.

```json
[
  {
    "name": "projectbluefin-dakota-nvidia",
    "description": "Bluefin (NVIDIA) — …",
    "image": "ghcr.io/projectbluefin/dakota-nvidia:stable",
    "source": "github.com/projectbluefin/dakota",
    "publisher": "Project Bluefin",
    "logo": "gnome",
    "desktop": "GNOME",
    "base": "GNOME OS",
    "architectures": ["amd64"],
    "page": "https://bootables.org/image.html?id=dakota-nvidia",
    "signer": {"issuer": "https://token.actions.githubusercontent.com", "identity": "^https://github\\.com/…$"},
    "experimental": true,
    "madeFor": "NVIDIA GPUs"
  }
]
```

- `madeFor`: hardware that a VM does not have. `stale` (`true`): no build for months.
- `signer` has `issuer` and `identity` (a regular expression), or `key` (a URL)
  and `keySha256`. It is information only: Corral does not check the signature
  of an image.
- Images that suit a VM less come last.

### `GET /api/sources`

The user-defined custom sources only (for management UI). Same entry shape as
`/api/images`, all `"custom": true`. Persisted in the `corral-sources`
ConfigMap so they survive web-pod restarts.

### `POST /api/sources`

Add or replace a custom source (idempotent by name).

```json
{"name": "my-image", "kind": "containerDisk", "uri": "ghcr.io/me/img:tag", "description": "optional"}
```

`kind` is one of `containerDisk` (boots directly), `url` (qcow2/raw, CDI
import), or `iso` (installer ISO). **Response**: `{"status": "ok", "name": "my-image"}`.

### `DELETE /api/sources/{name}`

Remove a custom source. **Response**: `{"status": "removed"}`.

### `GET /api/datavolumes`

List imported images (CDI DataVolumes). These are ISO/qcow2/raw images
imported from URLs.

**Response**: array of `{name, namespace, size, phase, progress, source}`

### `POST /api/datavolumes`

Start a CDI import. Body:

```json
{"name": "jammy", "namespace": "corral-vms", "url": "https://.../jammy.qcow2", "size": "10Gi"}
```

`url` can also be `docker://registry.example.com/jammy@sha256:...`: the disk in a
container image, as KubeVirt's container disks have it in `/disk`. The node pulls it like
any other image, with its own mirrors, sign-ins and certificates.

**Response**: `{"name": "jammy"}`

### `DELETE /api/datavolumes/{ns}/{name}`

Delete an imported image (DataVolume).

**Response**: `{"status": "deleted"}`

---

## Bootc builds

### `GET /api/tasks/{id}`

Poll a bootc build task. Returns live build log.

**Response**:

```json
{"status": "running", "log": "Pulling image...\nInstalling...", "error": ""}
```

Statuses: `"running"` → `"done"` (success) or `"error"` (failure).

---

## VDI self-service

These routes exist only when `CORRAL_VDI_BROKER=1`; otherwise they answer
404. Any authenticated user may call them, also a user outside
`CORRAL_ADMINS`. The broker checks that the caller holds the desktop, and it
takes the caller only from the identity headers. See
[docs/vdi.md](vdi.md#self-service-broker) and
[ADR-0013](adr/0013-vdi-broker-placement.md).

| Route | Result |
|---|---|
| `GET /api/vdi/pools` | The pools that the caller [may use](vdi.md#who-may-use-a-pool): `id`, `kind`, `namespace`, `name`, `mode`, `members`, `claimed`, `free`, and `home`: the size of the [home disk](vdi.md#home-disks) that each person gets, if the pool has them. `accounts` is true if its desktops [sign their person in](vdi.md#accounts). `open` is true if everybody who signs in may use the pool. Admins see all pools, with `allow`, the logins and groups of the pool, and `accessError`, if the settings cannot be read. A pool that [follows the demand](vdi.md#a-pool-that-follows-the-demand) has `scale`: `min`, `max`, `ready` (how many it keeps free), the counts `inUse`, `free` and `making`, and `canGrow`. If the last try to make a desktop failed, `failing` is true and `nextTry` is the time of the next. `reason` is for admins only. |
| `GET /api/vdi/pools/{kind}/{ns}/{pool}/settings` | For admins: `version`, `description`, `everybody`, `allow`, `rulesOff`, `idle` and `disconnectGrace` of a VM pool. See [settings of a pool](vdi.md#settings-of-a-pool). |
| `PUT /api/vdi/pools/{kind}/{ns}/{pool}/settings` | For admins. The body is what `GET` answered, with your changes, and it replaces all of these settings. `version` must be the one that you read: 412 when the settings changed meanwhile. 400 for a value or a field that Corral does not know, and when neither or both of `everybody` and `allow` say who may use the pool. The answer has the new values. `later` names desktops that get the rule for the clipboard when they start next, and `warning` says what to save again. |
| `GET /api/vdi/pools/{kind}/{ns}/{pool}/size` | For admins: `version`, `fixed`, `min`, `max`, `ready`, `busy` and `busyMin` of a VM pool. See [a pool that follows the demand](vdi.md#a-pool-that-follows-the-demand). |
| `PUT /api/vdi/pools/{kind}/{ns}/{pool}/size` | For admins. The body is what `GET` answered, with your changes. With `fixed`, the pool keeps the desktops that it has and the other values do not count. 412 and 400 are as for the settings. The answer comes before the pool has its new size. |
| `GET /api/vdi/pools/{kind}/{ns}/{pool}/image` | For admins: `template`, `image` and `canBuild` of an ephemeral VM pool. `canBuild` is false on a server without the bootc plugin. 409 for a persistent pool. |
| `POST /api/vdi/pools/{kind}/{ns}/{pool}/image` | For admins. Gives the pool a [new image](vdi.md#a-new-image-for-a-pool). The body has `image` (to build) or `from` (a template VM), and `try`. 202 with a `task`. 409 while the pool gets another one. `newImage` in `GET /api/vdi/pools` has the `step` (`building`, `trying`, `giving`), the `template`, and the `error` if it stopped. |
| `POST /api/vdi/pools/{kind}/{ns}/{pool}/claim` | The caller's desktop (below). 409 when no member is free, when the caller's home disk is on another desktop, or when the pool has accounts or `allow` and the server has no `CORRAL_ADMINS`. 404 for a pool that the caller may not use, as for one that does not exist. While the pool makes a desktop for the caller, the 409 has `"making": true`: claim again after `retryAfter` seconds (also in `Retry-After`) until it answers 200. |
| `GET /api/vdi/desktops[?all=1]` | The caller's desktops; `all=1` lists every user's (admin only). |
| `GET /api/vdi/desktops/{kind}/{ns}/{member}` | One desktop (holder or admin). |
| `POST /api/vdi/desktops/{kind}/{ns}/{member}/start` | Starts it (holder or admin). |
| `POST /api/vdi/desktops/{kind}/{ns}/{member}/update` | The owner agrees that the update in `updateReady` restarts the desktop now (holder or admin). 409 when no update waits. If the update does not wait forever, the desktop has `updateBy`, and `updateIn` in seconds: from then on it restarts without a yes. |
| `POST /api/vdi/desktops/{kind}/{ns}/{member}/release` | 202 `{"task": "...", "desktop": "..."}`; poll `GET /api/tasks/{id}`. A persistent desktop has the files of its owner: 403 for them, and 409 for an admin without `?files=delete`, which deletes the desktop and makes it again. |
| `GET /api/vdi/desktops/{kind}/{ns}/{member}/idle` | When the consoles close because nobody uses the desktop: `after` (the idle time of the pool), `noticeIn`, `closesIn` during the notice, `closed` after it, `grace` and `released`. `updateIn` is there if the desktop restarts for an update after that time. Times are seconds. The browser and both apps ask it. `{"desktop": false, …}` for a guest that is no claimed desktop. |
| `POST /api/vdi/desktops/{kind}/{ns}/{member}/idle` | Somebody is there: cancels the notice (holder or admin). |
| `GET /api/vdi/desktops/{kind}/{ns}/{member}/connect` | The console to open (holder or admin), below. 409 for a stopped desktop or an expired claim. |

A desktop:

```json
{"id": "vm/corral-vms/devpool-1", "sessionId": "5f0c2a9e41b7d388",
 "poolId": "vm/corral-vms/devpool", "kind": "vm", "namespace": "corral-vms",
 "pool": "devpool", "member": "devpool-1", "owner": "alice@example.com",
 "claimedAt": "2026-10-15T09:00:00Z", "phase": "Running", "running": true}
```

`startError` is set when the claim succeeded and the start failed.
`waiting` is true when the desktop was started and fits on no node
([docs/vdi-nodes.md](vdi-nodes.md)). Then the two routes that read desktops also give an
admin the scheduler's message in `waitReason`.
`claimExpired` is set when the Lease expired. `home` is true when the owner's
files are on a home disk, which the next desktop has too. `accessError` is set when the
pool does not let the owner in any more: they can only give the desktop back. `release` says what the caller can do: `yes`, `no`, or
`wipe` for an admin and a persistent desktop. `visitor` and `visitedAt` name the admin who
opened it last. For an admin, `lastUsedAt` is when a console was last open. The session fields come from
the reclaim policy (#228): `connected` (the user has a console open), `disconnectedAt`,
and `reclaimAt` with `reclaimReason` (`disconnect-grace` or `max-duration`) and
`reclaimAction`: `stop` for a desktop that keeps its files and stays with its
owner, `release` for an ephemeral one. `stoppedAt` is there after such a stop,
until the desktop starts again. `updating` is true while
[another program updates it](vdi.md#updates-that-wait-for-people); a start and a console then answer 409. While a console is open, `lastInputAt` is when a
key or the mouse was last used, or `inputUnknown` is true. The latter is normal for
a desktop that is open in an app over RDP (see [idle time](vdi.md#idle-time)). Status codes: 401 without an
identity, 403 for another user's desktop, a peer service identity, or a desktop whose
pool does not let its holder in any more, 404 for an unknown or unclaimed desktop.

A connect target names the protocol (`rdp`, `vnc`, or `terminal`) and the
console route to open. `direct` is the guest address that answered the RDP
probe. `integrated` says that `rdp` is Corral's own display, which asks for no
sign-in and takes the place of VNC. `fallbacks` are the other protocols in order, and `skipped` says why a
protocol is missing:

```json
{"protocol": "rdp", "path": "/api/rdp/corral-vms/devpool-1?rdcleanpath=1",
 "direct": "10.244.1.17:3389",
 "fallbacks": [{"protocol": "vnc", "path": "/api/vnc/corral-vms/devpool-1"},
               {"protocol": "terminal", "path": "/api/tty/corral-vms/devpool-1"}],
 "desktop": {"id": "vm/corral-vms/devpool-1", "owner": "alice@example.com", "...": "..."}}
```

When the broker is on, the console websockets (`/api/vnc`, `/api/tty`,
`/api/rdp`) and the routes for files, folders and USB devices of a claimed desktop
accept only its holder and admins, and the holder only while the pool lets them in.

---

## Guest info

### `GET /api/vms/{ns}/{name}/guestinfo`

Guest-agent info (OS, hostname, users, filesystems). Returns `503` if the
agent isn't reachable. For a VDI desktop with [accounts](vdi.md#accounts), only its
holder and the admins get all of it. Others get `os.os` and `os.guestAgentVersion`.

### `GET /api/vms/{ns}/{name}/events`

Recent K8s events for the VM (Proxmox-style task log).

### `GET /api/vms/{ns}/{name}/metrics`

Live CPU/memory/disk metrics. Returns null values if the metrics-server isn't
available.

### `GET /api/vms/{ns}/{name}/metrics/history`

Retained usage samples for the Summary-panel charts. The server samples every
live VM every ~15s into a bounded in-memory ring buffer (~1h). Returns
`[{"t": <epoch-ms>, "cpu": <millicores>, "mem": <bytes>}, …]` — an empty array
when metrics-server is absent. The `mem` field is absent when metrics-server
gives no memory value.

### `GET /api/metrics/history`

The same samples, added up over all VMs that run now. The Datacenter dashboard
charts show them.

### `GET /api/nodes/{name}/metrics/history`

The same samples, added up over the VMs that run now on one node. The node
dashboard charts show them.

### `GET /api/metrics/top`

The newest sample of each VM that runs now, busiest first. The "top VMs" dashboard
widgets use it.

**Query**: `by=cpu` (default) or `by=mem` sets the sort order. `node=<name>`
keeps only the VMs on that node. `limit=<n>` keeps the first `n` rows.

**Response** (array):

```json
[{"namespace": "corral-vms", "name": "db-prod", "node": "corral-2", "cpu": 900, "mem": 4294967296}]
```

---

## Infrastructure

### `GET /api/whoami`

The caller's tailnet identity and privilege, for the UI to show the logged-in
user and switch to read-only for non-admins. Identity comes from the Tailscale
ingress headers; `CORRAL_ADMINS` controls admin (see
[ADR-0003](adr/0003-identity-source.md)).

**Response**: `{"login": "alice@github", "name": "Alice", "admin": true, "enforced": false}`

`groups` lists the groups of an OIDC sign-in. It is there only if the caller has
some (see [Groups](deployment-modes.md#groups)).

When an allowlist exists, the server rejects requests that change state
(non-GET) from non-admins with `403`.

### `GET /api/nodes`

List cluster nodes with readiness, roles, kubelet version, and architecture.

**Response** (array):

```json
[{"name": "bihar", "ready": true, "roles": "control-plane,master", "kubelet": "v1.36.1", "arch": "amd64"}]
```

### `GET /api/capabilities`

Cluster capability flags — the UI gates controls on these.

**Response**:

```json
{
  "storageClass": "longhorn",
  "canExpand": true,
  "canSnapshot": true,
  "bootc": false
}
```

| Field | Meaning |
|---|---|
| `storageClass` | Default StorageClass for new VM disks |
| `canExpand` | Whether `allowVolumeExpansion: true` exists |
| `canSnapshot` | Whether a VolumeSnapshotClass is available |
| `bootc` | Whether the bootc plugin is compiled in |

### `GET /api/instancetypes`

Cluster instancetypes and preferences for the create wizard.

**Response**:

```json
{"instancetypes": ["u1.medium", "u1.large"], "preferences": ["fedora", "ubuntu"]}
```

### `GET /api/nads`

Multus NetworkAttachmentDefinitions available for secondary NICs.

### `GET /api/doctor`

Run all Corral cluster diagnostics. Returns a list of checks (name, status,
message).

### `POST /api/doctor/fix`

Run the fixable diagnostics (e.g. create missing namespaces).

**Response**: `{"fixed": ["created namespace tailvm"]}`

---

## Extensions (plugins)

### `GET /api/plugins`

Marketplace entries merged with locally-installed state.

**Response** (array):

```json
[{"name": "bootc", "description": "...", "version": "0.1.0", "installed": false, "inStore": true}]
```

### `POST /api/plugins/{name}/install`

Install a plugin from the marketplace.

**Response**: `{"installed": "bootc"}`

### `DELETE /api/plugins/{name}`

Remove an installed plugin.

**Response**: `{"status": "removed"}`

### `GET /api/plugins/ui`

The widgets and screens that installed plugins add to the web UI. The response
does not include commands. `errors` names each plugin with a declaration that
corral refused.

**Response**:

```json
{"plugins": [{"name": "aws-cost",
  "widgets": [{"id": "spend", "title": "AWS spend", "refresh_ms": 60000}],
  "sections": [{"id": "hosts", "title": "AWS hosts", "icon": "server"}]}],
 "errors": {"broken": "ui widget id \"Bad\" must be lower case letters, digits and dashes"}}
```

### `GET /api/plugins/{plugin}/ui/{id}`

Runs the item's command and returns the checked document. All callers share
the document for 15 seconds.

**Response**: `{"document": {"kind": "rows", "rows": [...]}}`

**Errors**:

- `404`: no plugin declares the item.
- `502`: the plugin failed, or its document breaks the contract.
- `504`: the plugin did not answer within 10 seconds.

---

## Console & export (WebSocket)

### `GET /api/vnc/{ns}/{name}` (WebSocket)

Upgrade to WebSocket → bridges `virtctl vnc --proxy-only`. Use with noVNC in
the browser.

### `GET /api/tty/{ns}/{name}` (WebSocket)

Upgrade to WebSocket → bridges `virtctl console`. Use with xterm.js in the
browser.

### `GET /api/folder/{ns}/{name}` (WebSocket)

The way for a folder of the client's computer into a running KubeVirt VM with
Corral's [integrated display](../display/README.md#a-shared-folder). The client is
the file server. The checks are those of the consoles, somebody must have allowed
it for the VM (`corral display on --folder`), and no
[rule](vdi.md#rules-for-the-clipboard-files-and-devices) of its desktop pool may turn it off (`403`). `?context=<name>` selects the cluster.

The server first sends one line: `{}` when it reached the VM, or `{"error": "…"}`.
After that line, both sides speak the protocol of `spice-webdavd` in binary messages:
the number of a connection (8 bytes), a length (2 bytes), both little-endian, and
that many bytes of HTTP.

A VM that takes a folder has `"displayFolder": true` in `/api/vms`.

### `GET /api/printer/{ns}/{name}` (WebSocket)

The same for a printer, with a permission of its own (`corral display on --printer`).
The HTTP is IPP, and the client answers as the printer. The guest's port is the same as
for a folder, so a VM takes one of them at a time.

The desktop app asks its own server to share, because the folder is there. These
routes exist only for the app:

| Route | |
|---|---|
| `POST /api/local/folders/remote` | Shares a folder of this computer with a VM on another Corral server: `{"server": "https://lab", "token": "…", "namespace": "vms", "name": "desk", "context": "", "folder": "/home/me/report", "write": false}`. |
| `GET /api/local/folders/remote` | The folders that VMs elsewhere can open: `id`, the same fields without the token, `active`, and `error` if it ended by itself. |
| `DELETE /api/local/folders/remote/{id}` | Ends one. |

### `GET /api/vms/{ns}/{name}/rules`

What the [rules](vdi.md#rules-for-the-clipboard-files-and-devices) of the VM's
desktop pool turn off: `{"off": ["clipboard", "usb"]}`. The list is empty for a VM
without rules. `/api/vms` has the same list as `rulesOff`, and leaves out what is
off: `displayFiles`, `displayFolder`, and `capabilities.rdp` for a VM without the
integrated display.

### `POST /api/files/{ns}/{name}?name=<file>`

Puts a file into the guest of a running KubeVirt VM that has Corral's
[integrated display](../display/README.md). The body is the file. The guest
agent saves it, normally in the Downloads folder. `?context=<name>` selects the
cluster. A VM that takes files has `"displayFiles": true` in `/api/vms`.

The checks are those of the consoles: an admin, or the holder of a claimed
desktop.

**Response**: `{"status": "ok"}`, after the guest has the whole file.

- `400`: there is no name, or the VM is on another Corral.
- `403`: the caller may not open the console, or nobody allowed files for the
  VM (`corral display on --files`), or a rule of its pool turns them off.
- `409`: the VM runs without the display, or the guest has no agent.
- `411`: the request does not say how large the file is.
- `413`: the file is larger than 4 GiB.
- `502`: the file did not arrive. The message says why.

### `GET /console/{ns}/{name}`

An HTML page that shows only the VNC console of one VM. Scripts and browser automation use it. The page connects through `/api/vnc/{ns}/{name}`, so the same origin, identity, and VDI checks apply.

| Query | Effect |
|---|---|
| *(default)* | Shows the screen at 1:1 scale. |
| `?scale=fit` | Scales the screen to the window. |
| `?context=<name>` | Sends the backend context to the websocket. |

The page sets these hooks:

- `<body data-connected>` has the value `true` while the console has a connection, and `false` at other times. `#vnc-screen` has the same attribute.
- `<body>` has `data-vm`, `data-namespace`, and `data-scale`.
- `#vnc-canvas` is the noVNC canvas. It gets keyboard focus at each connect.

After a disconnect, the page connects again. The wait starts at 1 second and increases to 5 seconds.

- `400`: the `scale` value is not `one` or `fit`.
- `404`: the namespace or the name is not 1–253 letters, digits, `.`, `_`, or `-` that start with a letter or a digit.

### `GET /api/vms/{ns}/{name}/export`

Download a VM disk backup. Stop the VM first (the RWO disk is busy while
the VM runs). Triggers `virtctl vmexport` and streams the result.

| Query | Format | Content-Type |
|---|---|---|
| *(default)* | gzipped raw (`name.img.gz`) | `application/gzip` |
| `?format=qcow2` | compressed qcow2 (`name.qcow2`) | `application/octet-stream` |

qcow2 needs `qemu-img` on the server (it converts the raw export); if absent the
request returns `501` and the default raw.gz still works.

---

## Pools and cross-backend move

Pools are the user-defined folders of ADR-0008. Paths travel in the body or the
query string, never in the route, because a nested path contains slashes.

| Method | Route | Notes |
|---|---|---|
| `GET` | `/api/folders` | Tree with members resolved against the live fleet, plus `unfoldered` |
| `POST` | `/api/folders` | `{path}` — nesting with `/`, max depth 8 |
| `DELETE` | `/api/folders?path=…` | Members are unfoldered, never deleted |
| `POST` | `/api/folders/move` | `{from, to}` — re-parent a pool |
| `POST` | `/api/folders/members` | `{path, ref}` — what a drag-and-drop lands on |
| `DELETE` | `/api/folders/members?ref=…` | |
| `POST` | `/api/folders/action` | `{path, action}` — fans out with per-member results |

Moving an instance between backends (ADR-0010) is two endpoints, because the
decision and the doing are separate. **A move stops the guest** — it is not a
live migration, and `corral migrate` remains the live, same-backend operation.

| Method | Route | Notes |
|---|---|---|
| `GET` | `/api/move/destinations` | Which backends can receive, and why the others cannot |
| `POST` | `/api/move/preflight` | Returns the plan. Touches nothing — safe to call on every drag |
| `POST` | `/api/move` | Commits, after re-running the preflight server-side |

Body for both: `{ref, toBackend, toContext?, toNamespace?, name?, scratch?, deleteSource?}`.

A refused preflight is a **200** — the refusals are the answer. An error
status would make a UI show "request failed" where it should show three reasons.
A refused commit is a **409** with the same list. The move stops the source and
keeps it unless `deleteSource` is set.

---

## Health and readiness

| Method | Route | Notes |
|---|---|---|
| `GET` | `/healthz` | Liveness probe endpoint. Returns `200 OK` (`ok\n`) when HTTP server is responding |
| `GET` | `/readyz` | Readiness probe endpoint. Returns `200 OK` (`{"status":"ready"}`) if the registry store is initialized; returns `503 Service Unavailable` if unready |

---

## Metrics

| Method | Route | Notes |
|---|---|---|
| `GET` | `/metrics` | Prometheus text exposition. Requires `corral web --metrics` |

With `CORRAL_AUTH_REQUIRED=1` the endpoint needs a login. Set
`CORRAL_METRICS_TOKEN` and let the scraper send it as `Authorization: Bearer`.
The token opens `/metrics` only.

Served from a cached snapshot refreshed on a background timer, so a scrape never
fans out to the backends. Corral publishes `corral_collection_age_seconds` for that
reason: without it, a frozen collector is indistinguishable from a stable fleet.
The `context` label is the configured context's name, so the instance series
and `corral_backend_up` join. The `pool` label is the one that spans backends —
`sum by (pool) (corral_instance_running)` answers "is my application stack up"
across a KubeVirt cluster and a Proxmox host at once. See ADR-0011 for the full
series list and label rationale.

Without `--metrics` the endpoint still answers 200 with
`corral_collection_success 0`. A scraper that receives a 503 records nothing,
and "up but no collection" is the state that deserves an alert.

The endpoint always includes `corral_last_activity_timestamp_seconds`. This
gauge is the Unix time of the last request from a user or a peer Corral. Use it
to find an idle host and stop it. Probes, `/healthz`, `/readyz`, `/metrics`, and
the timed polls of a peer's `--metrics` collector do not count. Requests that the
auth gate rejects do not count. At process start, the gauge shows the start time.

---

## Static assets

The server serves the embedded SPA at the root:

| Route | File |
|---|---|
| `/` | `index.html` |
| `/style.css` | `style.css` |
| `/app.js` | `app.js` (the entry module) |
| `/<module>.js` | the other ES modules, such as `state.js`, `api.js` and `tree.js` |
| `/content/*.js`, `/ui/*.js` | the screen modules and the UI primitives |
| `/icons.js` | `icons.js` |

All other paths fall through to the Go 1.22 `http.ServeMux` 404.

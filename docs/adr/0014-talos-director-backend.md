# ADR-0014: Talos Director as a backend

**Status:** proposed
**Date:** 2026-12-23

This ADR changes no code. The implementation is blocked until the gate below is
open. The credential design needs human review before any code uses it.

Issue #883 also uses the number 0014 for a Talos Hypervisor ADR, on a branch
that is not merged. The change that merges second must take the next number.

## Context

Talos Director is Sidero's commercial control plane for VMs on Talos Linux
hosts. Corral cannot list or control the VMs that it runs.

A Talos Hypervisor backend does not close this gap. Director runs VMs
[through its own host agent][works], not through the Talos Hypervisor APIs. The
two products need two backends.

The [Director documentation][api] says that every console action is a call to a
REST API, and that an OpenAPI specification describes that API. We read
`public/director` in `siderolabs/docs` at commit `ff66c32` (2026-12-23):

- It has no copy of the specification and no link to one.
- It does not say how a script authenticates: no token type, header, or login
  call.
- It says that the API uses the same role-based access control as the console.
- It says that the **Create Virtual Machine** form shows an equivalent API
  request. That is one request on a live instance, not a contract.
- Director is in Limited Availability. General availability is planned for
  January 2027, and the console "is changing quickly until then".

## The gate

No client code starts until both of these exist:

1. A public OpenAPI specification. Record its URL, version, and retrieval date
   in this ADR.
2. A Director instance, or API responses recorded from one, to test against.

Without them, the endpoints, the authentication, and the fixtures are guesses.
Tests against guessed fixtures would pass and prove nothing.

## Decision

### Core adapter, named `director`

Director is a compute backend, so ADR-0007 puts it in core: an adapter and a
doctor probe, not a plugin. The backend name is `director` and the package is
`pkg/director`. The name `talos` stays free for the Talos Hypervisor.

### Identity

| Corral | Director | Notes |
|---|---|---|
| Context | one control plane endpoint | Director has one control plane per data center |
| Node | host | Reported per instance; the target of a migration |
| Namespace | *unused* → `""` | See the open question on projects |
| Name | the VM name | An API identifier, if there is one, is resolved at the edges, as `vmid` is in ADR-0009 |

Kubernetes nodes that Director creates are also VMs in its inventory. Corral
must not offer to delete them as ordinary VMs if the API marks them. The
specification must show whether it does.

### Transport: a small hand-written client

Use a hand-written HTTP client with an `http.RoundTripper` seam, a timeout for
fleet lists, and `httptest` fixtures. This is the shape of `pkg/proxmoxbe` and
`pkg/nutanix`. We recommend it over a generated client because:

- Corral needs a small part of an API that also covers hosts, storage, security
  policies, conversion jobs, and Kubernetes clusters.
- A generated client adds a generator to pin and a large diff for each
  specification update. The API can still change before general availability.
- The adapter still needs hand-written code for name resolution, error mapping,
  and typed refusals.

The specification is still useful: check the recorded fixtures against it, so a
new version shows drift in a test. Reconsider a generated client if the
specification shows that Corral needs many operations or complex shared types.

### Credential: `CORRAL_DIRECTOR_TOKEN` from the environment first

- Read `CORRAL_DIRECTOR_TOKEN_<CONTEXT>` first, then `CORRAL_DIRECTOR_TOKEN`.
  This is the precedence of the other HTTP backends.
- The first version has no token field in the config file. vSphere, Xen, and
  Nutanix also keep the secret out of the file.
- The context block holds a certificate fingerprint and an explicit `insecure`
  flag. It never skips TLS verification silently.
- Never write the token to a log, an error message, or a recorded fixture.

This assumes that Director issues a long-lived, revocable token. The
documentation does not confirm it. If Director has only user login or short-lived
tokens, this section must be decided again.

### Least role

Corral must work without the **Administrator** role. The setup guide must name
the smallest set of permissions, with these limits:

- Inventory and doctor work with read-only permissions.
- Lifecycle adds only VM power, create, and delete permissions, scoped to a
  project where Director allows it.
- Snapshots add `vms:snapshot`. This is the only permission that Corral needs
  whose name the documentation gives. Do not guess the others.
- Corral needs no permission for host, storage, network, backup, or security
  administration. If create must read storage pools and networks, read access is
  enough.

The doctor probe reports an unreachable endpoint, an untrusted certificate, a
rejected token, and a missing permission as separate failures.

### Scope of each version

1. Inventory, start, stop, restart, create, delete, and the doctor probe.
2. Snapshots through `pkg/snapshot`, and live migration through `Mover`.

The [snapshot documentation][snap] already sets rules for the adapter:

- Director refuses to revert a running or suspended VM. The adapter refuses too;
  it does not stop the VM itself.
- Director refuses to delete a snapshot that has a legal hold or an unexpired
  retention date. Report the refusal, and never release a hold to prune.
- A VM has a maximum number of snapshots (the documentation shows 16).
- Report a live snapshot as `crash` consistent until the specification or a test
  proves that Director freezes the guest filesystem.

Out of scope: Director administration, Kubernetes clusters, conversion jobs,
backups, and high-availability settings.

## The RFC-0003 checklist

RFC-0003 lists the shared work for each backend. For Director:

| # | Item | Plan | Needs the gate |
|---|---|---|---|
| 1 | Client package | `pkg/director`: `New(cfg)` validates offline, `SetClient` for tests | Yes |
| 2 | Context and environment | A `director` block; `CORRAL_DIRECTOR_TOKEN[_<CONTEXT>]` | Yes, and human review |
| 3 | Adapter | `backend.Register`; only the families that work, no stubs | Yes |
| 4 | Matrix | A `director` column with a cell and note for every operation; regenerate `docs/backend-parity.md` | Yes: ship it with the adapter |
| 5 | Registries | Snapshot in version 2; typed `Unsupported` refusals for device, export, and move | Yes |
| 6 | Doctor and fleet | The probe above; fleet list with a timeout | Yes |
| 7 | Manual pass | A Director section in `docs/runbooks/enterprise-backends-manual-pass.md`, with a recorded run | Yes: a real instance |
| 8 | Fixtures | Recorded JSON through `httptest`, with secrets and site names removed | Yes: recorded responses |

Nothing in the checklist conflicts with the design. Every item waits for the
gate, so no part of the code can usefully start early.

## Open questions

The specification or a maintainer must answer these before this ADR is accepted:

1. How does a script authenticate, and can a token have its own role?
2. Are VM names unique in one control plane, or only in one project? If only in
   a project, the project must become the namespace.
3. Do power, create, and migrate calls return a task to poll?
4. How stable is the API, and how does a client detect the version?

## Consequences

- The decisions that do not depend on the specification are ready for review.
- Corral has no Director support until Sidero publishes the specification.
- CI cannot run Director. Fixtures and a recorded manual pass are the evidence,
  as for Proxmox.

## Alternatives considered

**Start now from the console's equivalent API requests.** Rejected. They need a
live instance, show only some calls, and carry no compatibility promise.

**Use libvirt on the Director hosts.** The hosts run libvirt, and Corral has a
libvirt backend. Rejected: the hosts have no SSH and no inbound management port,
and changes there would bypass Director's scheduler and high availability.

**Extend the Talos Hypervisor backend.** Rejected. Director does not use that
API, so the two would share only a vendor name.

**Write a plugin.** Rejected by ADR-0007: a compute backend belongs in core.

[api]: https://github.com/siderolabs/docs/blob/ff66c32e9053e71847c85696a6baf89d4d91b855/public/director/overview/api-and-automation.mdx
[works]: https://github.com/siderolabs/docs/blob/ff66c32e9053e71847c85696a6baf89d4d91b855/public/director/overview/how-talos-director-works.mdx
[snap]: https://github.com/siderolabs/docs/blob/ff66c32e9053e71847c85696a6baf89d4d91b855/public/director/compute/manage-virtual-machine-snapshots.mdx

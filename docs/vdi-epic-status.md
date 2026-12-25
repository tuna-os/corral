# VDI Epic Status & Dependency Chain (#69)

This document records the dependency chain, current implementation state, and hardware/media gating status for the VDI epic ([issue #69](https://github.com/tuna-os/corral/issues/69)).

## Status Summary

Issue #69 closed on 2026-10-15. PR #593 made the self-service broker on persistent VM pools on KubeVirt Stable. The other VDI surfaces stay Preview until each has its own end-to-end test. [vdi.md](vdi.md) gives the level of each surface and its evidence.

Issues #129 and #132 are also closed. The hardware and media limits below still apply. CI has no device for passthrough tests and no Windows media. This page keeps the dependency chain as a record.

## Hardware & Media Blockers

1. **GPU / Device Passthrough (`#129`)**:
   - Software-rendered desktops are a demonstration, not high-performance VDI.
   - Blocked on hosts with spare passthrough-capable devices. If you bind a GPU to `vfio-pci` on a workstation, the workstation loses its physical display.
   - The CI environment has no dedicated devices for GPU passthrough.

2. **Windows Guests (`#132`)**:
   - Blocked on non-redistributable Windows ISOs and `virtio-win` drivers (we cannot host them in public CI repositories).
   - Each verification pass needs a long unattended install (30–60 minutes).

3. **Lifecycle at Pool Scale (`#133`)**:
   - Partially unblocked. `pkg/lifecycle` handles power operations on the canonical `InstanceRef`, and `pkg/schedule` manages windowed start/stop execution across contexts.

## Landed Primitives & Adapters

- **Phase 1 VDI Plugin (`pkg/vdi`, `cmd/corral-vdi`)**: Static pools, golden VM clones via `kubevirt.Client.Clone`, label-based assignment (`corral.dev/vdi-pool`, `corral.dev/vdi-assigned-to`), and CLI lifecycle (`pool create/list/delete`, `assign`, `unassign`, `connect`).
- **Atomic claims (`#226`)**: One `coordination.k8s.io` Lease for each pool member. The first writer wins. The holder renews its own expired claim with a `resourceVersion` compare-and-swap. An expired claim of a different identity still protects the member until a release. A release deletes the Lease only with a `resourceVersion` precondition (fixed in #530).
- **CT-backed ephemeral pools (`#230`)**: `corral vdi ct-pool` and `pkg/vdi/ctpool.go`. A ConfigMap holds the pool definition and the recorded status. A reconciler creates, starts, replaces, and scales down CT members, and never destroys a claimed member. Claims use the `#226` Lease. A release destroys the member and creates it again from the image. A pool in persistent mode gives an explicit error. Guide: [docs/vdi-ct-pools.md](vdi-ct-pools.md).
- **Self-service broker (`#227`)**: Opt-in `/api/vdi/` routes in `corral web` ([ADR-0013](adr/0013-vdi-broker-placement.md)). An authenticated user claims, starts, inspects, and releases their own desktop from a VM or CT pool. The caller comes from the trusted identity headers, and the holder of the member's Lease is the owner. Admins in `CORRAL_ADMINS` may act on any desktop. Guide: [docs/vdi.md](vdi.md#self-service-broker).
- **Session records and reclaim (`#228`)**: The broker counts the open consoles of each desktop and records them on its Lease. A session ends at an optional maximum duration, or at the end of a disconnect grace period, which a reconnect cancels. A persistent VM member then stops and stays with its person until a release. The broker releases ephemeral VM members (`pool create --ephemeral`) and CT members, and creates them again. A restart keeps the recorded times. The broker records when a key or the mouse was last used in a console.
- **One-click connect (`#229`)**: The broker resolves a desktop to RDP in the browser, VNC, or the terminal. It also gives the fallbacks and why it skipped a protocol. The web Desktops screen and `corral vdi connect` use the same answer. Only the holder and the admins can open the consoles of a claimed desktop.
- **In-Browser RDP Proxy**: RDCleanPath proxy that supports IronRDP (ADR-0002 Phase 2).
- **Disk Snapshot Adapters (`#134`)**: Multi-backend snapshot/restore/retention in `pkg/snapshot`.
- **Export Adapters (`#131`)**: Per-backend export of disk images in `pkg/export`.
- **Peer Diagnostics (`#135`)**: Diagnostics for multi-site reachability and console routes in `pkg/doctor`.

## Phase 2 Children

| Issue | Scope | State |
|---|---|---|
| `#226` | Atomic claim and release | Done |
| `#227` | Authenticated self-service broker API | Done; [ADR-0013](adr/0013-vdi-broker-placement.md) |
| `#228` | Session tracking and reclaim | Done; [docs/vdi.md](vdi.md#sessions-and-reclaim) |
| `#229` | Protocol-aware one-click connect | Done; [docs/vdi.md](vdi.md#connect) |
| `#230` | CT-backed ephemeral pools | Done (#520, #528, #530, #544, #557) |

## Epic Closure

PR #593 closed issue #69. To promote a Preview surface to Stable, give it its own end-to-end test (see [vdi.md](vdi.md)). `pkg/vdi` stays active for static pool creation and manual assignment.

# Security notice: `corral web`, the peer relay and local VMs

**Upgrade to v0.10.0 or later.** Every problem on this page is fixed there. If
only you can reach your `corral web`, the risk is low. If other people can, please
upgrade soon.

We found these in our own review of the project on 2026-12-24. We do not know of
anybody who used them.

| # | Problem | Who could use it | Result | Severity | Fixed in |
|---|---|---|---|---|---|
| 1 | `corral web` gave admin rights by the `Tailscale-User-Email` header. Tailscale does not set that header and passes on what the client sent. | A person on the tailnet who knows an email address in `CORRAL_ADMINS`, when Tailscale is directly in front of `corral web`. Not behind `corral-auth`, which removes the header. | Admin rights | Critical | v0.10.0 (v0.9.1 in part) |
| 2 | The peer relay checked the path of a request before it was cleaned. | A read-only user, for a peer that was added with a token | Reads the cloud-init passwords and the disk of a guest on that peer | High | v0.9.1 |
| 3 | `CORRAL_AUTH_REQUIRED=1` did not cover `/api2` (without `CORRAL_PROXMOX_TOKEN`) and `/metrics`. | Anybody who can reach the server | Reads the list of VMs. Without `CORRAL_ADMINS`, also creates, stops and deletes VMs. | High | v0.9.1 |
| 4 | The ISO path and the memory size of a local VM went into its systemd unit without quotes. | An admin, or anybody when there is no `CORRAL_ADMINS` | Runs commands as the user of `corral web` | High without `CORRAL_ADMINS` | v0.9.1 |
| 5 | `corral move` used the new name as a directory name without a check. | A person who chooses the name | Writes files outside the VM directory | Medium | v0.9.1 |
| 6 | Two local VMs could get the same SSH and VNC ports. | A local VM | `corral ssh` connects to the wrong VM | Low | v0.9.1 |
| 7 | The dashboard put names into URLs, and the branding into the page, without escaping them. | A person who names a guest; an admin, for the branding | A request reaches the wrong guest, or a script runs in the page | Low | v0.9.1 |

For problem 1, v0.9.1 trusted the header next to any login with a `|` in it. A
Tailscale login can have one too. v0.10.0 trusts it only next to a login that
`corral-auth` wrote for an OIDC sign-in.

## After the upgrade

- With `CORRAL_AUTH_REQUIRED=1`, Prometheus needs `CORRAL_METRICS_TOKEN`, and
  Proxmox API clients need `CORRAL_PROXMOX_TOKEN`.
- Local VMs that share a port keep it until you create them again.
- If people you do not trust could reach an older version, change the cloud-init
  passwords of the guests and the tokens of the peers.

## If you cannot upgrade now

- Put `corral-auth` in front of `corral web`, or remove the
  `Tailscale-User-Email` header in your own proxy.
- Set `CORRAL_ADMINS` and `CORRAL_PROXMOX_TOKEN`, and keep `/metrics` away from
  networks that you do not trust.
- Remove the tokens of peers whose guests a read-only user must not read.

The fixes are in #895 and #973. What we know about Tailscale is from its source
code; we did not try problem 1 with a running Tailscale proxy.

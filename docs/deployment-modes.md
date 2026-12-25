# Corral deployment modes

`corral web` serves the dashboard. It has no login of its own. This page shows four ways to deploy it.

Pick one mode per install. Each section gives the shape, the commands, the risks, and where to look when it breaks.

| Mode | Reach | Login path |
|---|---|---|
| Public behind a login | Internet | `corral-auth` gateway or front proxy with OIDC |
| Local PC | Loopback only | None (your user account is the boundary) |
| Homelab over VPN | Tailnet only | Tailscale headers plus `CORRAL_ADMINS` |
| 24/7 vs on-demand | Either | Same as the mode it extends |

## 1. Public web access behind a login

Never bind `corral web` to a public address. It accepts each request that reaches it.

### Shape

```text
browser -> TLS -> edge proxy -> 127.0.0.1:8443 -> corral-auth -> 127.0.0.1:8006 -> corral web
```

The edge proxy faces the net. `corral web` hears loopback traffic only. The gateway proves who calls. It strips fake headers from clients.

### Commands

Use the `corral-auth` plugin as the gateway. It supports OIDC, htpasswd basic auth, and passkeys.

```bash
go build -o corral-auth ./cmd/corral-auth
export CORRAL_AUTH_COOKIE_SECRET="$(openssl rand -base64 32)"

# Upstream hears loopback only.
corral web --addr 127.0.0.1:8006 &

# Basic auth example. Swap in OIDC flags for SSO.
# Loopback only. A TLS proxy faces the net (see below).
corral-auth --addr 127.0.0.1:8443 \
  --upstream http://127.0.0.1:8006 \
  --basic-htpasswd /etc/corral/users.htpasswd
```

| Flag | Use |
|---|---|
| `--upstream` | URL of `corral web` (keep the loopback default) |
| `--cookie-secret` | 32+ byte session key (the gateway refuses short ones) |
| `--basic-htpasswd` | Apache htpasswd file for simple logins |
| `--issuer`, `--client-id`, `--client-secret`, `--redirect-url` | OIDC provider settings |
| `--groups-claim`, `--groups`, `--groups-scope` | Groups of an OIDC sign-in. See [Groups](#groups) |
| `--passkey-store`, `--passkey-rp-id`, `--passkey-origin` | Passkey settings |
| `--revocation-store` | File that keeps logged-out sessions revoked across gateway restarts (`CORRAL_AUTH_REVOCATION_STORE`). Defaults to `<passkey-store>.revoked` when a passkey store is set. Unset otherwise, so revocations live in memory and a cookie copied before logout works again after a restart until its 8-hour cap. Set it on OIDC and Basic-auth gateways |
| `--passkey-enroll-token` | Bootstrap token for the first passkey of a new user (16+ characters) |
| `--peer-token` | Service token that another Corral sends with `corral peer add --token` (`CORRAL_PEER_TOKEN`). Give `corral web` the same value in `CORRAL_PEER_TOKEN`. A request with this token is an admin |

### Sign-in rules

The gateway applies these rules to each sign-in method:

- A session lasts 8 hours. The server refuses an older cookie. Logout ends the session on the server too.
- OIDC sends the `email` claim to Corral only when the provider sets `email_verified`. Without it, put the `issuer|subject` login in `CORRAL_ADMINS`.
- A passkey that you add from an OIDC or Basic session goes to that login. The display name does not choose the account.
- The bootstrap token adds the first passkey of a new user only. To add more passkeys, sign in as that user. The token must have 16 or more characters.
- To give a new passkey to a user who lost all passkeys, remove that user from the passkey store first.
- After 10 wrong Basic passwords for one user in 5 minutes, the gateway refuses that user until the window ends. The same limit applies to wrong bootstrap tokens.
- The gateway refuses state changes from other sites.

Add `CORRAL_ADMINS` as a second lock. It names the tailnet logins that may change state. All others get read-only access. Read-only access includes no consoles and no disk export.

```bash
CORRAL_ADMINS="alice@github,bob@github" corral web --addr 127.0.0.1:8006
```

Check the result at `GET /api/whoami`. It shows login, name, admin state, and whether the allowlist applies.

### Groups

The gateway can pass on the groups of a person who signs in through OIDC. This is off by default. A desktop pool can name the groups that [may use it](vdi.md#who-may-use-a-pool).

```bash
corral-auth --issuer https://idp.example.com ... \
  --groups-claim groups --groups "design,ops"
```

| Flag | Variable | Use |
|---|---|---|
| `--groups-claim` | `CORRAL_OIDC_GROUPS_CLAIM` | Claim of the ID token that lists the groups. Its value is a list of names, or one name |
| `--groups` | `CORRAL_OIDC_GROUPS` | Names of the groups to keep, separated by commas or line breaks. Required. Put a name with a comma in double quotes |
| `--groups-scope` | `CORRAL_OIDC_GROUPS_SCOPE` | Extra scopes to ask for, if the provider needs one for the claim |

- The gateway keeps only the groups in `--groups`. Names must match exactly, with the same upper and lower case. Entra sends object IDs by default, and Keycloak can send full paths such as `/design`.
- **A change of groups can take 8 hours, the length of a session.** The gateway reads the groups at the sign-in only. The change applies sooner if the person signs out and in again. A group that you remove from `--groups` is gone for everybody after a restart of the gateway.
- The session is in a cookie of at most 4096 bytes. If the kept groups do not fit, the sign-in stops with an error. List fewer groups then.
- A person without any of the groups can still sign in. The log of the gateway says why the person has none.
- Entra leaves the list out for a person in more than 200 groups. The person then has no groups, and the log says so. Let Entra send only the groups that are assigned to the application.
- Passkey, Basic and Tailscale logins have no groups. This includes a passkey that a person added from an OIDC session. For them there is a [list of groups in Corral](vdi.md#who-may-use-a-pool).

`GET /api/whoami` shows the groups that arrive. The gateway sends them in the header `Corral-User-Groups`, and removes that header from each request of a client. Tailscale does not know the header and passes it on, so `corral web` believes it only next to an OIDC login (`https://issuer|subject`). If you use a front proxy of your own in place of `corral-auth`, it must remove the header too.

### In the cluster

`deploy/corral-auth.yaml` is an opt-in layer over `deploy/corral-web.yaml`. It uses the same image, which also carries `/usr/local/bin/corral-auth`.

```text
browser -> TLS edge -> corral-auth Service -> gateway pod -> corral-web Service -> pod
```

The manifest ships:

- A `corral-auth` Deployment and Service. The command of the image is overridden.
- A PersistentVolumeClaim for the `--revocation-store` file, so logouts survive restarts.
- A NetworkPolicy that replaces `corral-web-only-from-proxy`. It admits only pods with the label `app: corral-auth` in the `corral` namespace to corral-web. It needs a CNI that enforces NetworkPolicy; Flannel does not.

It ships no Secret and no TLS edge.

1. Register a client at your OIDC provider. The redirect URL is `https://<your-host>/auth/callback`.
2. In `deploy/corral-auth.yaml`, set `CORRAL_OIDC_ISSUER`, `CORRAL_OIDC_CLIENT_ID` and `CORRAL_OIDC_REDIRECT_URL`.
3. Put the client secret in a file outside the repository, with no trailing newline. Then apply in this order:

```bash
kubectl apply -f deploy/corral-web.yaml

# Secrets come from files, never from argv or git.
umask 077
openssl rand -base64 32 | tr -d '\n' > /path/to/cookie-secret
kubectl -n corral create secret generic corral-auth \
  --from-file=CORRAL_OIDC_CLIENT_SECRET=/path/to/client-secret \
  --from-file=CORRAL_AUTH_COOKIE_SECRET=/path/to/cookie-secret

# Refuse anonymous API calls, and name who may change state.
kubectl -n corral set env deploy/corral-web \
  CORRAL_AUTH_REQUIRED=true CORRAL_ADMINS="alice@example.com"

# Drop the Tailscale path, then add the gateway.
kubectl -n corral delete ingress corral-web
kubectl apply -f deploy/corral-auth.yaml
kubectl -n corral rollout status deploy/corral-auth
```

If you run the proxy from [Without the operator](#without-the-operator), delete it too: `kubectl delete -f deploy/corral-web-tailscale-proxy.yaml`. Delete the file that holds the client secret after you create the Secret.

4. Point your TLS Ingress or load balancer at Service `corral-auth`, port 80. Never expose it without TLS.

`CORRAL_ADMINS` takes the OIDC email if the provider sets `email_verified`. If not, use the `issuer|subject` login that `GET /api/whoami` shows.

`kubectl apply -f deploy/corral-web.yaml` brings back the Tailscale Ingress and the old NetworkPolicy. After each such apply, delete the Ingress and apply `deploy/corral-auth.yaml` again. Anyone who can create pods in the `corral` namespace can use the gateway label to reach corral-web.

### TLS edge

`corral-auth` speaks plain HTTP. It must sit behind a TLS proxy on a public box. Basic-auth must never ride plaintext.

Caddy ends TLS and passes traffic to the loopback gateway. Caddy fetches and renews the certificate. The gateway still drops client headers behind the proxy.

```caddy
# /etc/caddy/Caddyfile
corral.example.com {
	reverse_proxy 127.0.0.1:8443
}
```

```bash
caddy fmt --overwrite /etc/caddy/Caddyfile
caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
systemctl reload caddy
```

### Risks

| Threat | Guard |
|---|---|
| Direct hits on port 8006 skip the login | Bind `--addr` to loopback and filter the port |
| Basic-auth over plain HTTP leaks passwords | End TLS at the edge proxy first |
| Fake `Tailscale-User-Login` or `Corral-User-Groups` headers | The gateway drops client headers and sets its own |
| Stolen session cookie | 32+ byte secret, HTTPS at the edge, 8h sessions |
| Open mutations for each visitor | Set `CORRAL_ADMINS` so guests stay read-only |

Background: [ADR-0003](adr/0003-identity-source.md) sets the header trust rules. [ADR-0006](adr/0006-optional-auth-gateway-plugin.md) defines the gateway split.

### When it breaks

- 401 at the edge means bad or missing credentials. Test `curl -u user:pass` against [the gateway health endpoint](https://host:8443/healthz).
- 403 from `/api/*` means the caller has no admin rights. Check `/api/whoami` and `CORRAL_ADMINS`.
- The gateway refuses to start with no provider. Set one of OIDC, `--basic-htpasswd`, or `--passkey-store`.
- For dead pods and bad probes see [corral-web-health](runbooks/corral-web-health.md).

## 2. Local PC

Run the dashboard on your own box for daily use. Keep it on loopback.

### Bare binary

```bash
corral web
# Dashboard at http://127.0.0.1:8006
```

Add `--demo` to tour the UI with fake data. Add `--metrics` to expose `/metrics` for a local scraper.

### Container

Build and smoke-test the image with the checked-in script. It needs `podman` or `docker`.

```bash
./scripts/smoke-web-image.sh
```

Run it for daily use with plain `podman` or `docker` commands.

```bash
podman run -d --name corral-web -p 127.0.0.1:8006:8006 ghcr.io/tuna-os/corral:latest
docker run -d --name corral-web -p 127.0.0.1:8006:8006 ghcr.io/tuna-os/corral:latest
```

Both publish loopback only. Both answer `/healthz` and `/readyz` on port 8006.

### Quadlet unit

For an always-on local dashboard use the Quadlet unit in `containers/corral-web.container`. It pins the image, the loopback port, and a named volume for the registry.

```bash
mkdir -p ~/.config/containers/systemd
cp containers/corral-web.container ~/.config/containers/systemd/
systemctl --user daemon-reload
systemctl --user enable --now corral-web.service
journalctl --user -u corral-web.service
```

CI checks the unit file on each push. The test runs the real generator where it can.

### When it breaks

- Port clash on 8006 means an old copy still holds it. Stop the old one first.
- A fresh container loses its registry unless the volume exists. Keep the `Volume=` line.
- `quadlet --dryrun` flags bad keys before you install. Run it after each edit.

## 3. Homelab server over VPN

Serve the dashboard from your homelab and reach it through Tailscale only. No public ports open at all.

### Shape

```text
your device -> tailnet (WireGuard) -> Tailscale Ingress -> corral-web Service -> pod
```

`deploy/corral-web.yaml` ships this shape. One `Ingress` with class `tailscale` fronts the `corral-web` Service. TLS ends at the operator. The manifest holds a single ingress on purpose.

The manifest also ships the NetworkPolicy `corral-web-only-from-proxy`. It admits two sources to corral-web:

- Every pod in the `tailscale` namespace, not only the operator's proxy pods.
- Pods in the `corral` namespace with the label `app: corral-web-tailscale`. The proxy from [Without the operator](#without-the-operator) has this label.

corral-web trusts the `Tailscale-User-Login` header from any pod that the policy admits. Run only trusted workloads in the `tailscale` namespace, and limit who can create pods in both namespaces.

**The policy needs a CNI that enforces NetworkPolicy. Flannel does not.** Without enforcement, any pod or guest on the cluster network can reach the Service and forge the `Tailscale-User-Login` header. `CORRAL_ADMINS` does not stop a forged header. [ADR-0003](adr/0003-identity-source.md) sets the trust rules.

### Commands

```bash
kubectl apply -f deploy/corral-web.yaml
kubectl -n corral rollout status deploy/corral-web
kubectl -n corral get ingress corral-web
```

Open [the MagicDNS address](https://corral.<tailnet>.ts.net) with `<tailnet>` swapped for your tailnet name. Tailscale MagicDNS resolves it. No DNS records to add by hand.

Lock mutations down to your own logins.

```bash
kubectl -n corral set env deploy/corral-web CORRAL_ADMINS="alice@github"
```

The pod reads `Tailscale-User-Login` from the proxy and grants admin rights to listed logins only. Unlisted tailnet users see a read-only UI.

### Without the operator

The operator needs a Tailscale OAuth client. If you have none, run the proxy that `deploy/corral-web-tailscale-proxy.yaml` ships. It is one `tailscale/tailscale` pod named `corral`. It serves HTTPS on :443 with its own `ts.net` certificate and proxies to the `corral-web` Service. WebSockets pass through, so noVNC works. `tailscale serve` sets the same `Tailscale-User-Login` header the operator does.

```bash
# Optional: a reusable, tagged auth key, read from a file (never argv).
kubectl -n corral create secret generic corral-web-tailscale-auth \
  --from-file=TS_AUTHKEY=/path/to/authkey-file
kubectl apply -f deploy/corral-web.yaml -f deploy/corral-web-tailscale-proxy.yaml
# No key? Open the login URL once:
kubectl -n corral logs deploy/corral-web-tailscale | grep -m1 login.tailscale.com
```

Without a key, the pod waits up to 24 hours (`TS_BOOT_TIMEOUT`) for you to open the login URL. Then it restarts and logs a new URL.

The node state lives in the Secret `corral-web-tailscale-state`, so the name and certificate survive pod and node restarts. The Ingress in `corral-web.yaml` does nothing without the operator. Run one or the other, not both: both want the name `corral`.

A name already held by an old offline device gives you `corral-1`. Delete the old device in the admin console before the first login.

### Updating

The Deployment runs `ghcr.io/tuna-os/corral:latest` with `imagePullPolicy: Always`. Main publishes that tag. Pull the newest build with a restart:

```bash
kubectl -n corral rollout restart deploy/corral-web
kubectl -n corral rollout status deploy/corral-web
kubectl -n corral get pod -l app=corral-web -o jsonpath='{.items[0].status.containerStatuses[0].imageID}'
```

Pin or roll back with `kubectl -n corral set image deploy/corral-web corral-web=ghcr.io/tuna-os/corral@sha256:<digest>`. The next `kubectl apply -f deploy/corral-web.yaml` returns it to `:latest`.

### Preflight without live infra

`TestTailscaleIngressManifest` guards the trust base in CI. It asserts one `Ingress`, class `tailscale`, one ingress `NetworkPolicy` for `app: corral-web` with two rules (it does not check their selectors), live `/healthz` and `/readyz` probes, and the no-second-path note. `TestTailscaleProxyManifest` pins the operator-less proxy: no `Ingress` or `Service` of its own, one `Recreate` pod, state in a Secret, and HTTPS proxied to `corral-web`.

```bash
go test ./cmd/ -run 'TestTailscale(Ingress|Proxy)Manifest' -count=1
```

Manual gate: the steps above need a live tailnet and a cluster. The test pins the manifest. A person still must apply it and open the MagicDNS URL.

### When it breaks

- 404 from the tailnet name means the operator has no `Ingress`. Check `tailscale status` on the cluster egress node.
- Empty identity at `/api/whoami` means traffic skipped the proxy. Check for a second route to the pod.
- 503 on `/readyz` means a bad state dir. See [corral-web-health](runbooks/corral-web-health.md).
- `corral_backend_up == 0` means the pod lost the cluster API. Check kubeconfig context and node links.

## 4. 24/7 vs on-demand web operation

Run the dashboard around the clock or start it when you need it. Both use the same binary and the same probes.

### Always on

Use the container from mode 2 or the cluster `Deployment` from mode 3. Both restart on crash and both expose `/healthz` plus `/readyz` to their supervisor.

Resource shape from the manifest: 50m CPU and 64Mi RAM asked, 256Mi RAM max. The UI idles near the floor. Add `--metrics` when a scraper watches it. The flag takes one fleet pass at boot, so `/readyz` lags on slow links.

```bash
corral web --addr 127.0.0.1:8006 --metrics &
curl -s http://127.0.0.1:8006/metrics | grep corral_collection_age_seconds
```

### On demand

Use `corral web service` for a user unit that starts at login. It needs no root.

```bash
corral web service print --addr 127.0.0.1:8006
corral web service install --addr 127.0.0.1:8006
corral web service status
```

The unit uses `Restart=on-failure` with a 2s delay. `TestGeneratedWebUnitVerifies` runs `systemd-analyze verify` on its output in CI.

Poll for boot with the checked-in helper. It waits on `/healthz`, then asserts `/readyz` reports ready.

```bash
./scripts/check-web-probes.sh http://127.0.0.1:8006 30
```

`TestSupervisorProbeContract` pins the same deal in Go: 200 plus `ok` on `/healthz`, 200 plus `{"status":"ready"}` on `/readyz`, and 503 with an error field before the store exists.

Note: `corral web` has no socket activation. The code never reads `LISTEN_FDS`. On demand means start at login or by hand, not start on first TCP byte.

### When it breaks

- Slow first paint after boot is normal. Wait for `/readyz` before you judge.
- Crash loops point at a bad `--addr` or a lost state dir. Read `journalctl --user -u corral-web` or pod logs.
- Stale metrics mean `--metrics` never passed. The endpoint then always reports failure.
- Full probe and metrics triage lives in [corral-web-health](runbooks/corral-web-health.md).

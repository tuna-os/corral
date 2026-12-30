#!/usr/bin/env bash
# VDI broker end-to-end test (#227–#229) against a real Kubernetes API server
# with KubeVirt: the kind cluster of the e2e-kind job in .github/workflows/ci.yml.
#
# It starts its own `corral web` with the broker on, an admin allowlist, and a
# short maximum session, so it does not change the instance the Playwright
# suite drives. Then it checks, over HTTP with Tailscale identity headers:
#
#   claim       the Lease is created for the caller; a retry returns the same desktop
#   ownership   another user cannot inspect, connect to, or release the desktop
#   connect     the broker resolves a protocol, or says to start the desktop first
#   release     the explicit release ends the claim and stops the VM
#   stop        a desktop stops at the maximum session duration and stays with its
#               person, the task log says so once, and a new start counts anew
#   nodes       the pod of a desktop has the marks that keep autoscalers from its
#               node, and one that fits on no node says that it waits, and why
#   upgrade     an assignment that the previous release's `corral vdi assign`
#               wrote stays with its user: another claim does not take it, and
#               the user's claim adopts it as a Lease
#   settings    a pool of the previous release has no ConfigMap and works; `corral
#               vdi pool set` makes one, and settings that cannot be read are an
#               error with the name of the pool
#   rules       `pool set --rule` marks the desktops, `corral web` refuses what is off,
#               and settings that are gone turn everything off
#   home        a person gets the same home disk in another desktop, two people
#               never share one, a release keeps it, and only the admin command
#               deletes it, not while a desktop has it
#   access      alice may use one pool and bob another: each sees and claims only
#               their own; bob leaves the group, keeps the claim and the home disk,
#               and can only release; a pool whose settings are gone is for admins
#   update      `corral vdi pool update` makes a free desktop again from the new
#               template at once, and one in use when its claim ends
#   scale       `corral vdi pool scale` goes from 1 to 3 to 1 while alice has a
#               desktop: hers stays as it is, one that nobody had goes, one that
#               bob had goes only with --delete-used, and his home disk stays
#   demand      a pool with min 1, max 2 and ready 1 makes the second desktop
#               after a claim, bob waits for it and gets it, and it makes no third
#   accounts    a desktop has a session disk of its claim, and only while that
#               lasts; a server without CORRAL_ADMINS refuses the pool
#
# The cirros guest does not read the session disk, so nothing here tests that a
# desktop signs a person in. That needs a GNOME image with GDM, without an
# account with the ID 1000, built with `corral bootc create --session-disk`:
# scripts/e2e-desktop.sh does it in QEMU, and scripts/e2e-desktop/cluster.sh in a
# cluster.
#
# The update clones VMs, which needs the Snapshot feature gate of KubeVirt. The
# templates have no PVC, so it needs no VolumeSnapshotClass.
#
# Usage: scripts/e2e-vdi.sh [path/to/corral]   (default ./corral)
# VDI_E2E_OLD_REF is the previous release tag (default v0.6.0). The script
# builds its corral-vdi from a git worktree of that tag.
set -euo pipefail

CORRAL=${1:-./corral}
NS=${CORRAL_NS:-corral-vms}
IMAGE=${E2E_CONTAINERDISK:-quay.io/kubevirt/cirros-container-disk-demo:latest}
PORT=${VDI_E2E_PORT:-8007}
BASE=http://127.0.0.1:$PORT
POOL=e2edesk
MAX_SESSION=150
ALICE=alice@e2e
BOB=bob@e2e
BODY=$(mktemp)
LOG=${VDI_E2E_LOG:-corral-vdi-web.log}
PID=
OLD_REF=${VDI_E2E_OLD_REF:-v0.6.0}
OLD=$(mktemp -d)
LEGACY=legacy
HOMEPOOL=e2ehome
WAITPOOL=e2ewait
UPPOOL=e2eupdate
SCALEPOOL=e2escale
AUTOPOOL=e2edemand

cleanup() {
  [ -n "$PID" ] && kill "$PID" 2>/dev/null || true
  # Wait for the VMs to go: the workflow then checks that nothing is left.
  kubectl delete vm -n "$NS" -l "corral.dev/vdi-pool=$POOL" --ignore-not-found --timeout=180s >/dev/null || true
  kubectl delete lease -n "$NS" -l "corral.dev/vdi-pool=$POOL" --ignore-not-found >/dev/null || true
  kubectl delete vm -n "$NS" -l "corral.dev/vdi-pool=$HOMEPOOL" --ignore-not-found --timeout=180s >/dev/null || true
  kubectl delete lease -n "$NS" -l "corral.dev/vdi-pool=$HOMEPOOL" --ignore-not-found >/dev/null || true
  kubectl delete pvc -n "$NS" -l "corral.dev/vdi-home-pool=$HOMEPOOL" --ignore-not-found --timeout=60s >/dev/null || true
  kubectl delete vm -n "$NS" -l "corral.dev/vdi-pool=$WAITPOOL" --ignore-not-found --timeout=60s >/dev/null || true
  kubectl delete lease -n "$NS" -l "corral.dev/vdi-pool=$WAITPOOL" --ignore-not-found >/dev/null || true
  kubectl delete vm -n "$NS" -l "corral.dev/vdi-pool=$UPPOOL" --ignore-not-found --timeout=180s >/dev/null || true
  # A member that an update was just making has no pool label.
  kubectl delete vm "$UPPOOL-1" "$UPPOOL-2" "$UPPOOL-old" "$UPPOOL-new" -n "$NS" --ignore-not-found --timeout=180s >/dev/null || true
  kubectl delete lease -n "$NS" -l "corral.dev/vdi-pool=$UPPOOL" --ignore-not-found >/dev/null || true
  kubectl delete vm -n "$NS" -l "corral.dev/vdi-pool=$SCALEPOOL" --ignore-not-found --timeout=180s >/dev/null || true
  # A member that a scale was just making has no pool label.
  kubectl delete vm "$SCALEPOOL-1" "$SCALEPOOL-2" "$SCALEPOOL-3" -n "$NS" --ignore-not-found --timeout=180s >/dev/null || true
  kubectl delete lease -n "$NS" -l "corral.dev/vdi-pool=$SCALEPOOL" --ignore-not-found >/dev/null || true
  kubectl delete pvc -n "$NS" -l "corral.dev/vdi-home-pool=$SCALEPOOL" --ignore-not-found --timeout=60s >/dev/null || true
  # The settings first, so that nothing makes a desktop again.
  kubectl delete configmap "corral-vdi-pool-$AUTOPOOL" -n "$NS" --ignore-not-found >/dev/null || true
  kubectl delete vm "$AUTOPOOL-1" "$AUTOPOOL-2" -n "$NS" --ignore-not-found --timeout=180s >/dev/null || true
  kubectl delete lease -n "$NS" -l "corral.dev/vdi-pool=$AUTOPOOL" --ignore-not-found >/dev/null || true
  kubectl delete configmap "corral-vdi-pool-$POOL" "corral-vdi-pool-$HOMEPOOL" "corral-vdi-pool-$UPPOOL" "corral-vdi-pool-$SCALEPOOL" corral-vdi-groups -n "$NS" --ignore-not-found >/dev/null || true
  git worktree remove --force "$OLD/src" 2>/dev/null || true
  rm -rf "$BODY" "$OLD"
}
trap cleanup EXIT

fail() {
  echo "FAIL - $*"
  echo "--- response body"; cat "$BODY" || true
  echo "--- corral web log"; tail -50 "$LOG" || true
  exit 1
}
ok() { echo "ok - $*"; }

# call WHO METHOD PATH: sends the request as WHO ("" = no identity) and
# prints the HTTP status; the body goes to $BODY.
call() {
  local who=$1 method=$2 path=$3
  local id=()
  [ -n "$who" ] && id=(-H "Tailscale-User-Login: $who")
  curl -sS -o "$BODY" -w '%{http_code}' -X "$method" "${id[@]}" "$BASE$path"
}
expect() { # expect WANT GOT MESSAGE
  [ "$2" = "$1" ] || fail "$3: HTTP $2, want $1"
  ok "$3"
}
holder() {
  kubectl get lease "corral-vdi-$1" -n "$NS" --ignore-not-found -o jsonpath='{.spec.holderIdentity}'
}

# The previous release's plugin, which wrote assignments as VM labels only.
git fetch -q --no-tags --depth 1 origin "refs/tags/$OLD_REF:refs/tags/$OLD_REF"
git worktree add -q --detach "$OLD/src" "$OLD_REF"
(cd "$OLD/src" && go build -o "$OLD/corral-vdi" ./cmd/corral-vdi)
ok "built corral-vdi $OLD_REF"
go build -o "$OLD/new-vdi" ./cmd/corral-vdi

for i in 1 2; do
  kubectl apply -f - >/dev/null <<EOF
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: $POOL-$i
  namespace: $NS
  labels: {corral.dev/vdi-pool: $POOL}
spec:
  runStrategy: Halted
  template:
    spec:
      domain:
        devices:
          disks: [{name: root, disk: {bus: virtio}}]
        resources: {requests: {memory: 128Mi}}
      volumes: [{name: root, containerDisk: {image: $IMAGE}}]
EOF
done

# start_web ADMINS MAX_SESSION: (re)starts corral web with the broker.
start_web() {
  if [ -n "$PID" ]; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
  fi
  CORRAL_VDI_BROKER=1 CORRAL_VDI_NAMESPACES="$NS" CORRAL_ADMINS=$1 \
    CORRAL_VDI_MAX_SESSION=$2 CORRAL_DEFAULT_BACKEND=kubevirt \
    "$CORRAL" web --addr "127.0.0.1:$PORT" >>"$LOG" 2>&1 &
  PID=$!
  for _ in $(seq 1 30); do
    curl -fsS "$BASE/api/capabilities" >/dev/null 2>&1 && return
    sleep 1
  done
  fail "corral web does not answer"
}
: >"$LOG"
start_web root@e2e "${MAX_SESSION}s"

expect 401 "$(call "" GET /api/vdi/pools)" "an anonymous caller is refused"
expect 200 "$(call "$ALICE" GET /api/vdi/pools)" "alice lists the pools"
free=$(jq -r --arg id "vm/$NS/$POOL" '.[] | select(.id == $id) | .free' "$BODY")
[ "$free" = 2 ] || fail "pool $POOL has $free free members, want 2"
ok "the labeled VMs form a pool with 2 free members"

# ── claim ────────────────────────────────────────────────────────
start=$(date +%s)
expect 200 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "alice claims a desktop"
desk=$(jq -r .id "$BODY")
member=$(jq -r .member "$BODY")
[ "$(jq -r .owner "$BODY")" = "$ALICE" ] || fail "the desktop's owner is not alice"
[ "$(holder "$member")" = "$ALICE" ] || fail "Lease corral-vdi-$member is not held by alice"
ok "Lease corral-vdi-$member is held by alice"
expect 200 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "alice claims again"
[ "$(jq -r .id "$BODY")" = "$desk" ] || fail "a retried claim returned $(jq -r .id "$BODY"), not $desk"
ok "a retried claim returns the same desktop"
[ "$(kubectl get vm "$member" -n "$NS" -o jsonpath='{.spec.runStrategy}')" != Halted ] || fail "the claim did not start $member"
ok "the claim started $member"

expect 200 "$(call "$BOB" POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "bob claims a desktop"
bobdesk=$(jq -r .id "$BODY")
bobmember=$(jq -r .member "$BODY")
[ "$bobdesk" != "$desk" ] || fail "bob got alice's desktop"
ok "bob gets the other member"
expect 409 "$(call carol@e2e POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "an exhausted pool refuses a third user"

# ── ownership ────────────────────────────────────────────────────
expect 403 "$(call "$BOB" GET "/api/vdi/desktops/$desk")" "bob cannot inspect alice's desktop"
expect 403 "$(call "$BOB" GET "/api/vdi/desktops/$desk/connect")" "bob cannot connect to alice's desktop"
expect 403 "$(call "$BOB" POST "/api/vdi/desktops/$desk/release")" "bob cannot release alice's desktop"
[ "$(holder "$member")" = "$ALICE" ] || fail "alice lost her claim to bob"
expect 200 "$(call root@e2e GET "/api/vdi/desktops?all=1")" "the admin lists every desktop"
[ "$(jq length "$BODY")" = 2 ] || fail "the admin sees $(jq length "$BODY") desktops, want 2"

# ── connect ──────────────────────────────────────────────────────
# Under software emulation the guest may not reach Running (#77). The broker
# must then say to start it; once it runs, it must pick a console. corral web
# runs outside the pod network, so the RDP probe cannot answer here.
for _ in $(seq 1 12); do
  code=$(call "$ALICE" GET "/api/vdi/desktops/$desk/connect")
  [ "$code" = 200 ] && break
  sleep 5
done
case "$code" in
  200)
    proto=$(jq -r .protocol "$BODY")
    [ "$proto" = vnc ] || [ "$proto" = terminal ] || fail "connect chose $proto"
    jq -e '.skipped | any(startswith("rdp:"))' "$BODY" >/dev/null || fail "connect does not say why it skipped RDP"
    ok "connect resolves $proto at $(jq -r .path "$BODY"), and says why RDP was skipped"
    ;;
  409)
    grep -q "start it" "$BODY" || fail "a desktop that is not running gave no action"
    ok "connect to a desktop that has not booted says to start it"
    ;;
  *) fail "connect: HTTP $code" ;;
esac

# ── marks for autoscalers (#956) ─────────────────────────────────
# The VM was applied above without them, like a member of an older release.
marks=$(kubectl get pods -n "$NS" -l "vm.kubevirt.io/name=$member" \
  -o jsonpath='{range .items[*]}{.metadata.annotations.cluster-autoscaler\.kubernetes\.io/safe-to-evict}/{.metadata.annotations.karpenter\.sh/do-not-disrupt}{"\n"}{end}')
[ "$marks" = false/true ] || fail "the pod of $member has the marks '$marks', want false/true"
ok "KubeVirt copied both marks for autoscalers to the pod of $member"

# ── explicit release ─────────────────────────────────────────────
# The pool is persistent: the files of alice are on the desktop, so it cannot go to
# the next person. Nobody knows its template, so it cannot be made again either.
expect 403 "$(call "$ALICE" POST "/api/vdi/desktops/$desk/release")" "alice cannot give a persistent desktop to the next person"
expect 409 "$(call root@e2e POST "/api/vdi/desktops/$desk/release")" "an admin must say that the files are deleted"
expect 409 "$(call root@e2e POST "/api/vdi/desktops/$desk/release?files=delete")" "a desktop without a known template is not deleted"
[ "$(holder "$member")" = "$ALICE" ] || fail "a refused release took the claim of alice"
"$OLD/new-vdi" -n "$NS" unassign "$member" || fail "unassign $member"
[ -z "$(holder "$member")" ] || fail "the release left Lease corral-vdi-$member"
[ "$(kubectl get vm "$member" -n "$NS" -o jsonpath='{.spec.runStrategy}')" = Halted ] || fail "the release did not stop $member"
ok "the release ended the claim and stopped $member"
expect 404 "$(call "$ALICE" GET "/api/vdi/desktops/$desk/connect")" "a released desktop cannot be connected to"

# ── the end of the maximum session duration ──────────────────────
# The pool is persistent: the desktop stops, and bob keeps it.
strategy_of() { kubectl get vm "$1" -n "$NS" -o jsonpath='{.spec.runStrategy}'; }
stopped_at() { kubectl get lease "corral-vdi-$1" -n "$NS" -o jsonpath='{.metadata.annotations.corral\.dev/vdi-stopped-at}'; }
deadline=$((start + MAX_SESSION + 120))
while [ -z "$(stopped_at "$bobmember")" ]; do
  [ "$(date +%s)" -lt "$deadline" ] || fail "bob's desktop did not stop after ${MAX_SESSION}s"
  sleep 5
done
[ "$(strategy_of "$bobmember")" = Halted ] || fail "the broker did not stop $bobmember"
ok "the broker stopped $bobmember at the maximum session duration"
[ "$(holder "$bobmember")" = "$BOB" ] || fail "$bobmember is no longer bob's"
[ "$(kubectl get vm "$bobmember" -n "$NS" -o jsonpath='{.metadata.annotations.corral\.dev/vdi-assigned-to}')" = "$BOB" ] || fail "$bobmember lost the name of bob"
ok "bob keeps his stopped desktop"
expect 200 "$(call root@e2e GET "/api/vdi/desktops?all=1")" "the admin lists the desktops"
jq -e --arg t "$bobdesk" 'any(.[]; .id == $t and .stoppedAt != null and .reclaimAt == null)' "$BODY" >/dev/null || fail "the admin does not see that $bobdesk is stopped"
sleep 65 # two passes of the policy
expect 200 "$(call root@e2e GET /api/tasklog)" "the admin reads the task log"
[ "$(jq --arg t "$bobdesk" '[.[] | select(.action == "vdi stop (max-duration)" and .user == "corral-vdi/broker" and (.target | startswith($t)) and .status == "ok")] | length' "$BODY")" = 1 ] ||
  fail "the task log does not have one successful max-duration stop of $bobdesk"
ok "the task log records the stop, once"

expect 200 "$(call "$BOB" POST "/api/vdi/desktops/$bobdesk/start")" "bob starts his desktop again"
sleep 35 # a pass of the policy: the claim is older than the maximum
[ "$(holder "$bobmember")" = "$BOB" ] && [ "$(strategy_of "$bobmember")" != Halted ] || fail "bob's desktop did not stay on after its new start"
[ -z "$(stopped_at "$bobmember")" ] || fail "the Lease still says that $bobmember is stopped"
ok "the maximum counts from the new start"
"$OLD/new-vdi" -n "$NS" unassign "$bobmember" || fail "unassign $bobmember"
[ -z "$(holder "$bobmember")" ] || fail "the release left Lease corral-vdi-$bobmember"
[ "$(strategy_of "$bobmember")" = Halted ] || fail "the release did not stop $bobmember"
ok "only the release frees the desktop"

# ── upgrade from the previous release ────────────────────────────
# Both members are free again. The previous release assigns one to $LEGACY
# with labels and an annotation, and without a Lease.
"$OLD/corral-vdi" -n "$NS" assign "$POOL" "$LEGACY" || fail "corral-vdi $OLD_REF assign"
legacymember=$(kubectl get vm -n "$NS" -l "corral.dev/vdi-pool=$POOL,corral.dev/vdi-assigned-to=$LEGACY" -o jsonpath='{.items[0].metadata.name}')
[ -n "$legacymember" ] || fail "corral-vdi $OLD_REF assign wrote no corral.dev/vdi-assigned-to=$LEGACY label"
[ -z "$(holder "$legacymember")" ] || fail "corral-vdi $OLD_REF assign wrote a Lease"
ok "corral-vdi $OLD_REF assigned $legacymember to $LEGACY with labels only"

expect 200 "$(call "$ALICE" GET /api/vdi/pools)" "alice lists the pools after the upgrade"
free=$(jq -r --arg id "vm/$NS/$POOL" '.[] | select(.id == $id) | .free' "$BODY")
[ "$free" = 1 ] || fail "pool $POOL has $free free members after the $OLD_REF assignment, want 1"
ok "the broker does not count the $OLD_REF assignment as free"

expect 200 "$(call carol@e2e POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "carol claims a desktop"
carolmember=$(jq -r .member "$BODY")
[ "$carolmember" != "$legacymember" ] || fail "carol got $legacymember, which $OLD_REF assigned to $LEGACY"
expect 409 "$(call dave@e2e POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "the $OLD_REF assignment is not free for a new user"
[ "$(kubectl get vm "$legacymember" -n "$NS" -o jsonpath='{.metadata.labels.corral\.dev/vdi-assigned-to}')" = "$LEGACY" ] ||
  fail "a new claim changed the $OLD_REF assignment of $legacymember"
ok "new claims do not take $legacymember from $LEGACY"

expect 200 "$(call "$LEGACY" POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "$LEGACY claims a desktop"
legacydesk=$(jq -r .id "$BODY")
[ "$(jq -r .member "$BODY")" = "$legacymember" ] || fail "$LEGACY got $(jq -r .member "$BODY"), not the $OLD_REF desktop $legacymember"
[ "$(holder "$legacymember")" = "$LEGACY" ] || fail "Lease corral-vdi-$legacymember is not held by $LEGACY"
ok "the claim of $LEGACY adopts $legacymember as a Lease"

"$OLD/new-vdi" -n "$NS" unassign "$legacymember" || fail "unassign $legacymember"
[ -z "$(holder "$legacymember")" ] || fail "the release left Lease corral-vdi-$legacymember"
[ -z "$(kubectl get vm "$legacymember" -n "$NS" -o jsonpath='{.metadata.labels.corral\.dev/vdi-assigned-to}')" ] ||
  fail "the release left the $OLD_REF assignment label on $legacymember"
ok "the release ends the adopted claim and clears the $OLD_REF label"

# ── settings of a pool that the previous release used ────────────
config=corral-vdi-pool-$POOL
spec_of() { kubectl get configmap "$1" -n "$NS" --ignore-not-found -o jsonpath='{.data.spec}'; }
[ -z "$(spec_of "$config")" ] || fail "$POOL has settings that nobody made"
"$OLD/new-vdi" -n "$NS" pool show "$POOL" >"$BODY" || fail "pool show of a pool without settings"
grep -q "An older Corral" "$BODY" || fail "pool show does not say that $POOL has no settings"
[ -z "$(spec_of "$config")" ] || fail "pool show made settings"
"$OLD/new-vdi" -n "$NS" pool set "$POOL" --description "made by $OLD_REF" || fail "pool set on a pool without settings"
[ "$(spec_of "$config" | jq -r .description)" = "made by $OLD_REF" ] || fail "pool set wrote '$(spec_of "$config")'"
[ "$(spec_of "$config" | jq -r .source.mode)" = persistent ] || fail "the settings do not say what $POOL is: '$(spec_of "$config")'"
ok "pool show and pool set work on a pool of $OLD_REF"

# ── rules of the pool ────────────────────────────────────────────
rules_of() { expect 200 "$(call root@e2e GET "/api/vms/$NS/$legacymember/rules")" "read the rules of $legacymember" >&2; jq -c .off "$BODY"; }
"$OLD/new-vdi" -n "$NS" pool set "$POOL" --rule usb=off || fail "pool set --rule"
[ "$(kubectl get vm -n "$NS" -l "corral.dev/vdi-pool=$POOL" -o jsonpath='{.items[*].metadata.annotations.corral\.dev/vdi-rules}' | tr ' ' '\n' | sort -u)" = usb ] ||
  fail "not every desktop of $POOL has the mark of the rule"
[ "$(rules_of)" = '["usb"]' ] || fail "the rules are $(cat "$BODY")"
expect 403 "$(call root@e2e GET "/api/usb/$NS/$legacymember")" "a USB device is refused"
kubectl delete configmap "$config" -n "$NS" >/dev/null
[ "$(rules_of | jq length)" = 5 ] || fail "without its settings the pool turns off only $(cat "$BODY")"
if "$OLD/new-vdi" -n "$NS" pool set "$POOL" --rule "" >"$BODY" 2>&1; then fail "pool set makes lost settings again without saying who may use the pool"; fi
"$OLD/new-vdi" -n "$NS" pool set "$POOL" --everybody || fail "pool set --everybody does not repair the settings"
[ "$(rules_of)" = '["usb"]' ] || fail "the settings came back without the rule: $(cat "$BODY")"
"$OLD/new-vdi" -n "$NS" pool set "$POOL" --rule "" || fail "pool set takes no rule away"
[ "$(rules_of)" = '[]' ] || fail "the rules stay: $(cat "$BODY")"
ok "the rules of a pool hold, and lost settings turn everything off"

kubectl patch configmap "$config" -n "$NS" --type merge -p '{"data":{"spec":"{\"version\":1,\"limit\":5}"}}' >/dev/null
if "$OLD/new-vdi" -n "$NS" pool show "$POOL" >"$BODY" 2>&1; then fail "pool show ignores a setting that it does not know"; fi
grep -q "\"$POOL\"" "$BODY" || fail "the error does not name the pool"
if "$OLD/new-vdi" -n "$NS" pool set "$POOL" --description x >"$BODY" 2>&1; then fail "pool set writes over a setting that it does not know"; fi
[ "$(spec_of "$config" | jq -r .limit)" = 5 ] || fail "pool set lost a setting that it does not know"
ok "settings that Corral does not know are an error that names the pool"
kubectl delete configmap "$config" -n "$NS" >/dev/null
expect 404 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "a pool whose settings are gone is not open"
"$OLD/new-vdi" -n "$NS" pool set "$POOL" --everybody || fail "pool set --everybody on a pool whose settings are gone"

if "$OLD/new-vdi" -n "$NS" pool scale "$POOL" --size 1 >"$BODY" 2>&1; then fail "pool scale deleted a desktop of $OLD_REF without --delete-used"; fi
grep -q -- --delete-used "$BODY" || fail "pool scale does not say how to delete desktops that somebody may have had"
[ "$(kubectl get vm -n "$NS" -l "corral.dev/vdi-pool=$POOL" -o name | wc -l)" = 2 ] || fail "$POOL lost a desktop"
ok "a pool of $OLD_REF does not shrink by desktops that somebody may have had"

# ── home disks ───────────────────────────────────────────────────
for i in 1 2; do
  kubectl apply -f - >/dev/null <<EOF
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: $HOMEPOOL-$i
  namespace: $NS
  labels: {corral.dev/vdi-pool: $HOMEPOOL}
  annotations: {corral.dev/vdi-home: '{"size":"64Mi"}'}
spec:
  runStrategy: Halted
  template:
    spec:
      terminationGracePeriodSeconds: 0 # well before MAX_SESSION
      domain:
        devices:
          disks: [{name: root, disk: {bus: virtio}}]
        resources: {requests: {memory: 128Mi}}
      volumes: [{name: root, containerDisk: {image: $IMAGE}}]
EOF
done

# home_of vm|vmi MEMBER: the PVC that it has as its home disk.
home_of() {
  local path='{.spec.template.spec.volumes[?(@.name=="corral-home")].persistentVolumeClaim.claimName}'
  [ "$1" = vm ] || path='{.spec.volumes[?(@.name=="corral-home")].persistentVolumeClaim.claimName}'
  kubectl get "$1" "$2" -n "$NS" --ignore-not-found -o jsonpath="$path"
}
# claim_home WHO [POOL]: claims a desktop of a pool with home disks; sets $member
# and $pvc.
claim_home() {
  expect 200 "$(call "$1" POST "/api/vdi/pools/vm/$NS/${2:-$HOMEPOOL}/claim")" "$1 claims a desktop with a home disk"
  member=$(jq -r .member "$BODY")
  pvc=$(home_of vm "$member")
  [ -n "$pvc" ] || fail "$member has no home disk"
  [ "$(kubectl get pvc "$pvc" -n "$NS" -o jsonpath='{.metadata.annotations.corral\.dev/vdi-home-owner}')" = "$1" ] || fail "$pvc is not the home disk of $1"
  for _ in $(seq 1 30); do
    [ -n "$(kubectl get vmi "$member" -n "$NS" --ignore-not-found -o name)" ] && break
    sleep 2
  done
  [ "$(home_of vmi "$member")" = "$pvc" ] || fail "$member does not run with $pvc"
}
# release_home WHO MEMBER PVC: an admin takes the desktop back, with its files on it.
release_home() {
  "$OLD/new-vdi" -n "$NS" unassign "$2" || fail "unassign $2, which $1 has"
  [ -z "$(kubectl get vmi "$2" -n "$NS" --ignore-not-found -o name)" ] || fail "$2 still runs after its release"
  [ -z "$(home_of vm "$2")" ] || fail "$2 kept the home disk of $1"
  kubectl get pvc "$3" -n "$NS" >/dev/null || fail "the release deleted home disk $3"
}

claim_home "$ALICE"
first=$member alicepvc=$pvc
uid=$(kubectl get pvc "$alicepvc" -n "$NS" -o jsonpath='{.metadata.uid}')
ok "$first runs with the home disk of alice"
release_home "$ALICE" "$first" "$alicepvc"
ok "the release took the home disk from $first and kept it"

claim_home "$BOB"
[ "$member" = "$first" ] || fail "bob got $member, want $first, so that alice gets another desktop"
[ "$pvc" != "$alicepvc" ] || fail "bob got the home disk of alice"
bobpvc=$pvc
claim_home "$ALICE"
second=$member
[ "$second" != "$first" ] && [ "$pvc" = "$alicepvc" ] || fail "alice got $second with $pvc, want another desktop with $alicepvc"
[ "$(kubectl get pvc "$pvc" -n "$NS" -o jsonpath='{.metadata.uid}')" = "$uid" ] || fail "alice got a new disk"
ok "alice has her home disk in another desktop, and bob has his own"

if "$OLD/new-vdi" -n "$NS" home delete "$alicepvc" -y; then fail "a home disk in use was deleted"; fi
ok "a home disk in use cannot be deleted"
release_home "$ALICE" "$second" "$alicepvc"
release_home "$BOB" "$first" "$bobpvc"
"$OLD/new-vdi" -n "$NS" home delete "$alicepvc" -y || fail "home delete"
kubectl wait --for=delete "pvc/$alicepvc" -n "$NS" --timeout=60s >/dev/null 2>&1 || true
[ -z "$(kubectl get pvc "$alicepvc" -n "$NS" --ignore-not-found -o name)" ] || fail "$alicepvc is still there"
kubectl get pvc "$bobpvc" -n "$NS" >/dev/null || fail "the delete took the home disk of bob too"
ok "the admin deleted the home disk of alice, and only that"

# ── who may use a pool ───────────────────────────────────────────
"$OLD/new-vdi" -n "$NS" group add e2e-staff "$BOB" || fail "group add"
"$OLD/new-vdi" -n "$NS" pool set "$POOL" --allow "$ALICE" || fail "pool set --allow"
"$OLD/new-vdi" -n "$NS" pool set "$HOMEPOOL" --allow group:e2e-staff || fail "pool set --allow group"
# pools_of WHO: which of the two pools WHO sees.
pools_of() {
  call "$1" GET /api/vdi/pools >/dev/null
  jq -r --arg a "$POOL" --arg b "$HOMEPOOL" '[.[].name | select(. == $a or . == $b)] | sort | join(" ")' "$BODY"
}
[ "$(pools_of "$ALICE")" = "$POOL" ] || fail "alice does not see only $POOL"
[ "$(pools_of "$BOB")" = "$HOMEPOOL" ] || fail "bob does not see only $HOMEPOOL"
[ "$(pools_of root@e2e)" = "$POOL $HOMEPOOL" ] || fail "the admin does not see both pools"
ok "each person sees only the pool that they may use"
expect 404 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$HOMEPOOL/claim")" "alice cannot claim from the pool of bob"
expect 404 "$(call "$BOB" POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "bob cannot claim from the pool of alice"

claim_home "$BOB"
"$OLD/new-vdi" -n "$NS" group remove e2e-staff "$BOB" || fail "group remove"
expect 403 "$(call "$BOB" GET "/api/vdi/desktops/vm/$NS/$member/connect")" "bob left the group and cannot connect"
expect 403 "$(call "$BOB" GET "/api/vnc/$NS/$member")" "bob left the group and cannot open the console"
[ "$(holder "$member")" = "$BOB" ] || fail "bob lost his claim"
release_home "$BOB" "$member" "$pvc"
ok "an admin took the desktop back, and the home disk of bob is still there"
"$OLD/new-vdi" -n "$NS" pool set "$HOMEPOOL" --everybody || fail "pool set --everybody"
[ "$(pools_of "$BOB")" = "$HOMEPOOL" ] || fail "an open pool is not open to bob"
ok "an admin opened the pool again"

# ── a desktop that fits on no node (#956) ────────────────────────
kubectl apply -f - >/dev/null <<EOF
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata:
  name: $WAITPOOL-1
  namespace: $NS
  labels: {corral.dev/vdi-pool: $WAITPOOL}
spec:
  runStrategy: Halted
  template:
    spec:
      terminationGracePeriodSeconds: 0
      domain:
        devices:
          disks: [{name: root, disk: {bus: virtio}}]
        resources: {requests: {memory: 1Ti}}
      volumes: [{name: root, containerDisk: {image: $IMAGE}}]
EOF
waitdesk=vm/$NS/$WAITPOOL-1
expect 200 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$WAITPOOL/claim")" "alice claims a desktop that fits on no node"
for _ in $(seq 1 30); do
  call root@e2e GET "/api/vdi/desktops/$waitdesk" >/dev/null
  jq -e .waiting "$BODY" >/dev/null && break
  sleep 1
done
jq -e '.waiting and (.running | not) and (.waitReason | test("memory"))' "$BODY" >/dev/null ||
  fail "the admin does not see that $waitdesk waits, and why"
expect 200 "$(call "$ALICE" GET "/api/vdi/desktops/$waitdesk")" "alice inspects the desktop that waits"
jq -e '.waiting and (has("waitReason") | not)' "$BODY" >/dev/null || fail "alice should see that it waits, and not why"
ok "a desktop that fits on no node says that it waits, and an admin sees why"
kubectl delete vm "$WAITPOOL-1" -n "$NS" --timeout=60s >/dev/null || fail "delete $WAITPOOL-1"

# ── a new image for a pool, and accounts ─────────────────────────
# From here on, no maximum session: it would end claims during the update.
for t in old new; do
  kubectl apply -f - >/dev/null <<EOF
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: $UPPOOL-$t, namespace: $NS}
spec:
  runStrategy: Halted
  template:
    metadata: {labels: {e2e-template: $t}}
    spec:
      terminationGracePeriodSeconds: 0
      domain:
        devices:
          disks: [{name: root, disk: {bus: virtio}}]
        resources: {requests: {memory: 128Mi}}
      volumes: [{name: root, containerDisk: {image: $IMAGE}}]
EOF
done
template_of() { kubectl get vm "$1" -n "$NS" -o jsonpath='{.spec.template.metadata.labels.e2e-template}'; }
uid_of() { kubectl get vm "$1" -n "$NS" -o jsonpath='{.metadata.uid}'; }
# session_of vm|vmi MEMBER: the Secret that it has as its session disk.
session_of() {
  local path='{.spec.template.spec.volumes[?(@.name=="corral-session")].secret.secretName}'
  [ "$1" = vm ] || path='{.spec.volumes[?(@.name=="corral-session")].secret.secretName}'
  kubectl get "$1" "$2" -n "$NS" --ignore-not-found -o jsonpath="$path"
}

"$OLD/new-vdi" -n "$NS" pool create "$UPPOOL" --from "$UPPOOL-old" --size 2 --ephemeral --accounts --everybody || fail "pool create --accounts"
ok "a pool with accounts is cloned from a template"
[ "$(spec_of "corral-vdi-pool-$UPPOOL" | jq -r '.source | .from + " " + .mode')" = "$UPPOOL-old ephemeral" ] ||
  fail "pool create wrote '$(spec_of "corral-vdi-pool-$UPPOOL")'"
ok "pool create wrote the settings"

start_web "" 0
expect 409 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$UPPOOL/claim")" "a server without CORRAL_ADMINS refuses a pool with accounts"
grep -q CORRAL_ADMINS "$BODY" || fail "the refusal does not say what to do"
expect 409 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$POOL/claim")" "it also refuses a pool that is not for everybody"
[ -z "$(holder "$UPPOOL-1")$(holder "$UPPOOL-2")" ] || fail "the refused claim left a Lease"
start_web root@e2e 0

expect 200 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$UPPOOL/claim")" "alice claims a desktop with an account"
used=$(jq -r .member "$BODY")
unused=$UPPOOL-1
[ "$used" != "$unused" ] || unused=$UPPOOL-2
secret=$(session_of vm "$used")
[ -n "$secret" ] || fail "$used has no session disk"
[ "$(kubectl get secret "$secret" -n "$NS" -o jsonpath='{.data.login}' | base64 -d)" = alice ] || fail "$secret is not for alice"
[ "$(kubectl get secret "$secret" -n "$NS" -o jsonpath='{.metadata.ownerReferences[0].uid}')" = "$(kubectl get lease "corral-vdi-$used" -n "$NS" -o jsonpath='{.metadata.uid}')" ] ||
  fail "$secret does not belong to the claim of $used"
for _ in $(seq 1 30); do
  [ -n "$(kubectl get vmi "$used" -n "$NS" --ignore-not-found -o name)" ] && break
  sleep 2
done
[ "$(session_of vmi "$used")" = "$secret" ] || fail "$used does not run with $secret"
[ -z "$(session_of vm "$unused")" ] || fail "the free desktop $unused has a session disk"
ok "$used runs with the session disk of alice, and the free desktop has none"

useduid=$(uid_of "$used") unuseduid=$(uid_of "$unused")
# This guest has no guest agent, so a try of it fails.
if tried=$("$OLD/new-vdi" -n "$NS" pool update "$UPPOOL" --from "$UPPOOL-new" --try 2m 2>&1); then fail "a template that does not answer was used"; fi
grep -q "guest agent did not answer" <<<"$tried" || fail "the try failed for another reason: $tried"
[ "$(uid_of "$unused")" = "$unuseduid" ] || fail "the try changed the free desktop $unused"
[ -z "$(kubectl get vm "$UPPOOL-new-try" -n "$NS" --ignore-not-found -o name)" ] || fail "the VM of the try is left"
ok "a new template whose guest does not answer reaches nobody"
"$OLD/new-vdi" -n "$NS" pool update "$UPPOOL" --from "$UPPOOL-new" || fail "pool update"
[ "$(template_of "$unused")" = new ] && [ "$(uid_of "$unused")" != "$unuseduid" ] || fail "the update did not make the free desktop $unused again"
[ -z "$(holder "$unused")" ] || fail "$unused is still reserved after the update"
ok "the update made the free desktop $unused again from the new template"
[ "$(uid_of "$used")" = "$useduid" ] && [ "$(holder "$used")" = "$ALICE" ] && [ "$(session_of vmi "$used")" = "$secret" ] ||
  fail "the update touched $used, which alice has"
ok "the update left the desktop of alice alone"
[ "$(spec_of "corral-vdi-pool-$UPPOOL" | jq -r .source.from)" = "$UPPOOL-new" ] || fail "the settings name the old template"

expect 202 "$(call "$ALICE" POST "/api/vdi/desktops/vm/$NS/$used/release")" "alice releases $used"
task=$(jq -r .task "$BODY")
for _ in $(seq 1 150); do
  call "$ALICE" GET "/api/tasks/$task" >/dev/null
  status=$(jq -r .status "$BODY")
  [ "$status" != running ] && break
  sleep 2
done
[ "$status" = "done" ] || fail "the release task ended $status: $(jq -r .error "$BODY")"
[ "$(template_of "$used")" = new ] || fail "the release made $used again from the old template"
ok "$used has the new template after its release"
[ -z "$(session_of vm "$used")" ] || fail "$used still has a session disk"
[ -z "$(kubectl get secret "$secret" -n "$NS" --ignore-not-found -o name)" ] || fail "$secret is still there after the release"
ok "the session disk and its Secret are gone after the release"

expect 200 "$(call "$BOB" POST "/api/vdi/pools/vm/$NS/$UPPOOL/claim")" "bob claims a desktop of the updated pool"
bobmember=$(jq -r .member "$BODY")
[ "$(template_of "$bobmember")" = new ] || fail "bob got the old template"
bobsecret=$(session_of vm "$bobmember")
[ -n "$bobsecret" ] && [ "$bobsecret" != "$secret" ] || fail "bob's session disk is '$bobsecret'"
"$OLD/new-vdi" -n "$NS" pool delete "$UPPOOL" || fail "pool delete"
[ -z "$(spec_of "corral-vdi-pool-$UPPOOL")" ] || fail "the deleted pool left its settings"
for _ in $(seq 1 60); do # Kubernetes deletes it, because the claim is gone
  [ -z "$(kubectl get secret "$bobsecret" -n "$NS" --ignore-not-found -o name)" ] && break
  sleep 2
done
[ -z "$(kubectl get secret "$bobsecret" -n "$NS" --ignore-not-found -o name)" ] || fail "the deleted pool left $bobsecret"
ok "deleting the pool also ends the session of bob"

# ── another size for a pool ──────────────────────────────────────
members_of() { kubectl get vm -n "$NS" -l "corral.dev/vdi-pool=$1" -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}' | sort | xargs; }
"$OLD/new-vdi" -n "$NS" pool create "$SCALEPOOL" --from "$UPPOOL-new" --size 1 --home-size 64Mi --everybody || fail "pool create"
claim_home "$ALICE" "$SCALEPOOL"
hers=$member
vmuid=$(uid_of "$hers")
vmiuid=$(kubectl get vmi "$hers" -n "$NS" -o jsonpath='{.metadata.uid}')
# still_hers WHEN: alice has the same desktop, and it was not restarted.
still_hers() {
  [ "$(uid_of "$hers")" = "$vmuid" ] && [ "$(holder "$hers")" = "$ALICE" ] &&
    [ "$(kubectl get vmi "$hers" -n "$NS" -o jsonpath='{.metadata.uid}')" = "$vmiuid" ] || fail "$1 touched $hers, which alice has"
}

"$OLD/new-vdi" -n "$NS" pool scale "$SCALEPOOL" --size 3 || fail "pool scale to 3"
[ "$(members_of "$SCALEPOOL")" = "$SCALEPOOL-1 $SCALEPOOL-2 $SCALEPOOL-3" ] || fail "after the scale to 3: $(members_of "$SCALEPOOL")"
still_hers "the scale to 3"
ok "the pool grew from 1 to 3 while alice has $hers"

claim_home "$BOB" "$SCALEPOOL"
his=$member bobpvc=$pvc
release_home "$BOB" "$his" "$bobpvc"
if "$OLD/new-vdi" -n "$NS" pool scale "$SCALEPOOL" --size 1 >"$BODY" 2>&1; then fail "pool scale deleted $his, which bob had, without --delete-used"; fi
[ "$(members_of "$SCALEPOOL")" = "$(printf '%s\n' "$hers" "$his" | sort | xargs)" ] || fail "want $hers and $his, got: $(members_of "$SCALEPOOL")"
still_hers "the scale to 1"
ok "the pool shrank by the desktop that nobody had, and kept the one that bob had"

"$OLD/new-vdi" -n "$NS" pool scale "$SCALEPOOL" --size 1 --delete-used || fail "pool scale to 1 with --delete-used"
[ "$(members_of "$SCALEPOOL")" = "$hers" ] || fail "after the scale to 1: $(members_of "$SCALEPOOL")"
still_hers "the scale to 1 with --delete-used"
kubectl get pvc "$bobpvc" -n "$NS" >/dev/null || fail "the scale deleted the home disk of bob"
[ -z "$(kubectl get lease -n "$NS" -l "corral.dev/vdi-pool=$SCALEPOOL,corral.dev/vdi-reserved" -o name)" ] || fail "the scale left a reservation"
ok "the pool is back at 1, alice has $hers, and the home disk of bob is still there"

# An admin takes the persistent desktop of alice back, with all that is on it.
expect 202 "$(call root@e2e POST "/api/vdi/desktops/vm/$NS/$hers/release?files=delete")" "the admin takes $hers back"
task=$(jq -r .task "$BODY")
for _ in $(seq 1 150); do
  call root@e2e GET "/api/tasks/$task" >/dev/null
  status=$(jq -r .status "$BODY")
  [ "$status" != running ] && break
  sleep 2
done
[ "$status" = "done" ] || fail "the task ended $status: $(jq -r .error "$BODY")"
[ "$(uid_of "$hers")" != "$vmuid" ] && [ -z "$(holder "$hers")" ] || fail "$hers is the same desktop, or alice still has it"
kubectl get pvc "$pvc" -n "$NS" >/dev/null || fail "the disk $pvc is gone"
ok "$hers is made again without the files of alice, and her home disk is still there"
"$OLD/new-vdi" -n "$NS" pool delete "$SCALEPOOL" || fail "pool delete"

# ── a pool that follows the demand ───────────────────────────────
"$OLD/new-vdi" -n "$NS" pool create "$AUTOPOOL" --from "$UPPOOL-new" --size 1 --everybody || fail "pool create"
if "$OLD/new-vdi" -n "$NS" pool scale "$AUTOPOOL" --min 1 --ready 1 >"$BODY" 2>&1; then fail "a pool scales without a maximum"; fi
"$OLD/new-vdi" -n "$NS" pool scale "$AUTOPOOL" --min 1 --max 2 --ready 1 || fail "pool scale --min --max --ready"
scale_of() { # scale_of FIELD: what the dashboard says about the pool
  call root@e2e GET /api/vdi/pools >/dev/null
  jq -r --arg id "vm/$NS/$AUTOPOOL" ".[] | select(.id == \$id) | .scale.$1" "$BODY"
}
for _ in $(seq 1 45); do # the broker looks each 30 seconds
  [ "$(scale_of max)" = 2 ] && break
  sleep 2
done
[ "$(scale_of max)" = 2 ] || fail "the broker does not scale $AUTOPOOL"
[ "$(members_of "$AUTOPOOL")" = "$AUTOPOOL-1" ] || fail "nobody has a desktop, and there are: $(members_of "$AUTOPOOL")"
expect 200 "$(call "$ALICE" POST "/api/vdi/pools/vm/$NS/$AUTOPOOL/claim")" "alice claims the ready desktop"
code=$(call "$BOB" POST "/api/vdi/pools/vm/$NS/$AUTOPOOL/claim")
for _ in $(seq 1 60); do # what the page does
  [ "$code" = 200 ] && break
  [ "$code" = 409 ] && [ "$(jq -r .making "$BODY")" = true ] || fail "bob waits for a desktop: HTTP $code"
  sleep 3
  code=$(call "$BOB" POST "/api/vdi/pools/vm/$NS/$AUTOPOOL/claim")
done
expect 200 "$code" "bob gets the desktop that was made after the claim of alice"
[ "$(jq -r .member "$BODY")" = "$AUTOPOOL-2" ] || fail "bob got $(jq -r .member "$BODY")"
expect 409 "$(call carol@e2e POST "/api/vdi/pools/vm/$NS/$AUTOPOOL/claim")" "the pool at its maximum refuses a third user"
[ "$(jq -r .making "$BODY")" = null ] || fail "carol is told to wait for a third desktop"
[ "$(members_of "$AUTOPOOL")" = "$AUTOPOOL-1 $AUTOPOOL-2" ] || fail "past the maximum: $(members_of "$AUTOPOOL")"
"$OLD/new-vdi" -n "$NS" pool delete "$AUTOPOOL" || fail "pool delete"
ok "the pool grew with the demand, and not past its maximum"

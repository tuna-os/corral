#!/usr/bin/env bash
# Tests a VDI pool with accounts and home disks on a cluster (docs/vdi.md): real
# KubeVirt, and the disk of a real GNOME image that scripts/e2e-desktop.sh made.
#
# The pool has one desktop, so each claim gets it again from the template:
#   cluster-first    Alice claims it, and is in a GNOME session
#   cluster-again    she has her file after a release and a new claim
#   cluster-other    Bob has his account, and nothing of Alice
#   cluster-newer    the pool has a newer image, and Alice still has her file
#
# Usage: scripts/e2e-desktop/cluster.sh ID     (after scripts/e2e-desktop.sh ID)
#
# It needs kind, kubectl, virtctl and docker, and makes a cluster of its own.
# KUBEVIRT_VERSION and CDI_VERSION say what goes into it.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
die() { echo "e2e-desktop cluster: $*" >&2; exit 1; }
ID=${1:?usage: $0 ID}
WORK=${DESKTOP_E2E_DIR:?the folder that scripts/e2e-desktop.sh used}
OUT=${DESKTOP_E2E_OUT:-desktop-out}/$ID
CLUSTER=corral-desktop
NS=corral-vms
STEP=cluster
mkdir -p "$OUT"
# shellcheck source=scripts/e2e-desktop/checks.sh
. "$HERE/checks.sh"

# ── the cluster ──────────────────────────────────────────────────
# KubeVirt puts a layer of its own on this disk for each start of a VM.
for vm in desktop newer; do
  base=$WORK/home/.local/share/corral/vms/$vm/disk.qcow2
  [ -f "$base" ] || die "$base is not there"
  mkdir -p "$WORK/cluster/$vm"
  qemu-img convert -O raw "$base" "$WORK/cluster/$vm/disk.img"
  chmod 0755 "$WORK/cluster" "$WORK/cluster/$vm"
  chmod 0644 "$WORK/cluster/$vm/disk.img"
done
kind create cluster --name "$CLUSTER" --wait 120s --config - <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraMounts: [{hostPath: $WORK/cluster, containerPath: /corral-disk}]
EOF
kubectl config use-context "kind-$CLUSTER"
from=https://github.com/kubevirt/kubevirt/releases/download/$KUBEVIRT_VERSION
kubectl create -f "$from/kubevirt-operator.yaml"
kubectl create -f "$from/kubevirt-cr.yaml"
# With the KVM of the runner. A clone needs Snapshot.
kubectl -n kubevirt patch kubevirt kubevirt --type merge \
  -p '{"spec":{"configuration":{"developerConfiguration":{"featureGates":["Snapshot"]}}}}'
from=https://github.com/kubevirt/containerized-data-importer/releases/download/$CDI_VERSION
kubectl create -f "$from/cdi-operator.yaml"
kubectl create -f "$from/cdi-cr.yaml"
kubectl -n kubevirt wait kv/kubevirt --for condition=Available --timeout=10m
kubectl wait cdi cdi --for=condition=Available --timeout=10m

# ── the templates ────────────────────────────────────────────────
kubectl create namespace "$NS"
kubectl create configmap desktop-probe -n "$NS" --from-file="$HERE/probe.sh"
for vm in desktop newer; do
  kubectl apply -f - <<EOF
apiVersion: v1
kind: PersistentVolume
metadata: {name: $vm-disk}
spec:
  capacity: {storage: 40Gi}
  accessModes: [ReadWriteOnce]
  storageClassName: ""
  claimRef: {namespace: $NS, name: $vm-disk}
  hostPath: {path: /corral-disk/$vm}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: $vm-disk, namespace: $NS}
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: ""
  volumeName: $vm-disk
  resources: {requests: {storage: 40Gi}}
---
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: $vm, namespace: $NS}
spec:
  runStrategy: Halted
  template:
    spec:
      terminationGracePeriodSeconds: 60
      domain:
        cpu: {cores: 3, model: host-passthrough}
        memory: {guest: 6Gi}
        firmware: {bootloader: {efi: {secureBoot: false}}}
        devices:
          logSerialConsole: true
          disks:
            - {name: root, bootOrder: 1, disk: {bus: virtio}}
            - {name: probe, serial: corral-probe, disk: {bus: virtio}}
          interfaces: [{name: default, masquerade: {}}]
      networks: [{name: default, pod: {}}]
      volumes:
        - {name: root, ephemeral: {persistentVolumeClaim: {claimName: $vm-disk}}}
        - {name: probe, configMap: {name: desktop-probe}}
EOF
done

(cd "$HERE/../.." && go build -tags bootc -o "$WORK/corral-vdi" ./cmd/corral-vdi)
vdi() { CORRAL_DEFAULT_BACKEND=kubevirt "$WORK/corral-vdi" -n "$NS" "$@"; }
vdi pool create desks --from desktop --size 1 --ephemeral --accounts --home-size 2Gi --everybody
DESK=desks-1

# ── the claims ───────────────────────────────────────────────────
serial() {
  kubectl logs -n "$NS" -l "vm.kubevirt.io/name=$DESK" -c guest-console-log --tail=-1 2>/dev/null | tr -d '\r'
}
explain() {
  kubectl get vm,vmi,pvc,pods -n "$NS" -o wide || true
  kubectl describe vmi,pods -n "$NS" | tail -n 120 || true
  kubectl logs -n "$NS" -l "vm.kubevirt.io/name=$DESK" -c compute --tail=80 || true
}
# claim STEP IDENTITY: until the desktop has answered.
claim() {
  local end=$((SECONDS + 720))
  STEP=$1
  echo "::group::$STEP"
  vdi assign desks "$2"
  until serial | grep -q 'corral| CORRAL-END'; do
    if [ $SECONDS -gt $end ]; then
      fail "the desktop did not answer"
      explain
      break
    fi
    sleep 5
  done
  serial >"$OUT/$STEP.serial.log" || true
  sed -n 's/.*corral| //p' "$OUT/$STEP.serial.log" >"$OUT/$STEP.txt"
  virtctl vnc screenshot "$DESK" -n "$NS" -f "$OUT/$STEP.png" || true
  cat "$OUT/$STEP.txt"
  echo "::endgroup::"
}
release() { vdi unassign "$DESK" || fail "the release"; }

claim cluster-first alicetest@example.com
person alicetest
has '^session-disk .*TYPE=iso9660' "KubeVirt gave the desktop its session disk"
has '^note $' "the home disk is new"
has '^image-version 1$' "the desktop has the first image"
key=$(answers | grep -E '^keyring-key [0-9a-f]{16}$' || echo "no key")
release

claim cluster-again alicetest@example.com
person alicetest
has '^note the desktop of alicetest$' "alicetest has her file in a fresh desktop"
has "^$key\$" "a fresh desktop opens the same keyring"
release

claim cluster-other bob@example.com
person bob
has '^note $' "bob does not get the file of alicetest"
hasnt "^$key\$" "bob has another keyring"
hasnt '^person alicetest$|^found ' "nothing in the desktop of bob is about alicetest"
release

vdi pool update desks --from newer || fail "the pool did not get the newer image"
claim cluster-newer alicetest@example.com
person alicetest
has '^image-version 2$' "the desktop has the newer image"
has '^note the desktop of alicetest$' "alicetest has her file with the newer image"
has "^$key\$" "the newer image opens the same keyring"
release

STEP=cluster
left=$(kubectl get secret,vmi -n "$NS" -o name | grep -v 'service-account' || true)
if [ -z "$left" ]; then ok "no session is left after the releases"; else fail "this is left: $left"; fi

[ "$failed" = 0 ] || die "something failed; see the lines with FAIL, and $OUT"
echo "ok - all, in a cluster"

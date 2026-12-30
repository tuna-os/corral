#!/usr/bin/env bash
# The disk in a container image becomes the disk of a VM, on a real cluster with CDI.
# Usage: scripts/e2e-registry-disk.sh [CORRAL]
set -euo pipefail
corral=${1:-./corral}
ns=${CORRAL_NS:-corral-vms}
image=${E2E_CONTAINERDISK:-quay.io/kubevirt/cirros-container-disk-demo:latest}
vm=e2eregistry
fail() {
  echo "FAIL - $*" >&2
  kubectl get datavolume,pvc,pod -n "$ns" -o wide >&2 || true
  kubectl describe datavolume "$vm-disk" -n "$ns" >&2 || true
  kubectl get vmi "$vm" -n "$ns" -o yaml >&2 || true
  kubectl logs -l "kubevirt.io=virt-launcher" -n "$ns" -c compute --tail=40 >&2 || true
  exit 1
}
trap 'kubectl delete vm "$vm" -n "$ns" --ignore-not-found --timeout=120s; kubectl delete datavolume "$vm-disk" -n "$ns" --ignore-not-found --timeout=120s' EXIT

"$corral" import "$vm" --source "docker://$image" --disk 1Gi --mem 256M -n "$ns"
kubectl wait "datavolume/$vm-disk" -n "$ns" --for=jsonpath='{.status.phase}'=Succeeded --timeout=5m || fail "the import"
echo "ok - the node pulled the image, and its disk is on a volume"
# This cluster emulates the CPU, so it has no host CPU to pass on (#77).
kubectl patch vm "$vm" -n "$ns" --type json -p '[{"op": "remove", "path": "/spec/template/spec/domain/cpu/model"}]'
"$corral" start "$vm" --backend kubevirt || fail "the start"
kubectl wait "vmi/$vm" -n "$ns" --for=jsonpath='{.status.phase}'=Running --timeout=5m || fail "the VM does not run"
used=$(kubectl get vmi "$vm" -n "$ns" -o jsonpath='{.spec.volumes[*].containerDisk.image}')
[ -z "$used" ] || fail "the VM still runs from the image $used"
echo "ok - a VM runs from it, and does not need the image any more"

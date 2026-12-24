#!/usr/bin/env bash
# flightctl-kind: Flight Control and KubeVirt together in one kind cluster, to
# try docs/rfc/0006 (desktops from bootc images) on one machine.
#
#   scripts/flightctl-kind.sh up      # cluster, KubeVirt, Flight Control, a registry
#   scripts/flightctl-kind.sh image   # a bootc image with the agent, and its disk
#   scripts/flightctl-kind.sh test    # two VMs from that disk join, then update
#   scripts/flightctl-kind.sh down    # delete the cluster and the registry
#
# Needs Linux, docker, kubectl, kind, helm, jq, openssl, qemu-img, and podman
# through sudo (bootc install partitions a disk, so it must be root). `up` adds
# one line to /etc/hosts for the API's name. About 12 GB of memory.
# This is for tests only: the registry has no TLS and no sign-in.
set -euo pipefail

CLUSTER=${CLUSTER:-corral-fc}
KUBEVIRT_VERSION=${KUBEVIRT_VERSION:-v1.8.2}
FLIGHTCTL_VERSION=${FLIGHTCTL_VERSION:-1.4.2}
BASE_IMAGE=${BASE_IMAGE:-quay.io/centos-bootc/centos-bootc:stream9}
WORK=${WORK:-${XDG_CACHE_HOME:-$HOME/.cache}/corral-flightctl-kind}
DOMAIN=fc.test
API=https://api.$DOMAIN:30443
REGISTRY=$CLUSTER-registry
NS=desks
POOL=desk
FLEET=corral-$POOL

export KUBECONFIG=$WORK/kubeconfig
export XDG_CONFIG_HOME=$WORK/config # keeps this sign-in apart from your own
PATH=$WORK/bin:$PATH
mkdir -p "$WORK/bin" "$XDG_CONFIG_HOME"

say() { printf '\n== %s (%ss)\n' "$*" "$SECONDS"; }
ok() { echo "ok - $*"; }
fail() { echo "FAIL - $*" >&2; exit 1; }

# until_ok SECONDS WHAT COMMAND...: runs COMMAND until it succeeds.
until_ok() {
  local end=$((SECONDS + $1)) what=$2
  shift 2
  until "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$end" ] || fail "$what did not happen in time"
    sleep 5
  done
  ok "$what"
}

ip_of() { docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$1"; }
node_ip() { ip_of "$CLUSTER-control-plane"; }
registry() { echo "$(ip_of "$REGISTRY"):5000"; }

kubevirt() {
  local from=https://github.com/kubevirt/kubevirt/releases/download/$KUBEVIRT_VERSION
  kubectl apply -f "$from/kubevirt-operator.yaml" >/dev/null
  kubectl apply -f "$from/kubevirt-cr.yaml"
  # With this set, KubeVirt does not use /dev/kvm even where there is one.
  [ -e /dev/kvm ] || kubectl -n kubevirt patch kubevirt kubevirt --type merge \
    -p '{"spec":{"configuration":{"developerConfiguration":{"useEmulation":true}}}}'
}

flight_control() {
  # The chart's own NodePort mode: no gateway and no certificate manager.
  cat >"$WORK/values.yaml" <<YAML
global:
  baseDomain: $DOMAIN
  auth: {type: k8s}
ui: {enabled: false}
cliArtifacts: {enabled: false}
imageBuilderApi: {enabled: false}
imageBuilderWorker: {enabled: false}
alertmanager: {enabled: false}
alertmanagerProxy: {enabled: false}
alertExporter: {enabled: false}
remoteAccess: {enabled: false}
dev:
  exposeServicesMethod: nodePort
  nodePorts: {api: 30443, agent: 30444, ui: 30445, cliArtifacts: 30446, imagebuilderApi: 30447}
YAML
  helm upgrade --install flightctl oci://quay.io/flightctl/charts/flightctl \
    --version "$FLIGHTCTL_VERSION" -n flightctl --create-namespace \
    -f "$WORK/values.yaml" --wait --timeout 12m >/dev/null
}

get_cli() {
  [ -x "$WORK/bin/flightctl" ] && return
  local from=https://github.com/flightctl/flightctl/releases/download/v$FLIGHTCTL_VERSION
  curl -fsSL -o "$WORK/bin/flightctl.new" "$from/flightctl-linux-amd64"
  curl -fsSL -o "$WORK/flightctl.sha256" "$from/flightctl-linux-amd64-sha256.txt"
  echo "$(grep -oE '[0-9a-f]{64}' "$WORK/flightctl.sha256" | head -1)  $WORK/bin/flightctl.new" | sha256sum -c -
  chmod +x "$WORK/bin/flightctl.new"
  mv "$WORK/bin/flightctl.new" "$WORK/bin/flightctl"
}

sign_in() {
  local token org
  kubectl -n flightctl get secret flightctl-ca-bundle -o jsonpath='{.data.ca-bundle\.crt}' | base64 -d >"$WORK/ca.crt"
  token=$(kubectl -n flightctl create token flightctl-admin --duration=8h)
  flightctl login "$API" --certificate-authority "$WORK/ca.crt" --token "$token"
  org=$(flightctl get organizations -o json | jq -r '.items[0].metadata.name')
  flightctl config set-organization "$org"
}

up() {
  say "Cluster and registry"
  grep -qx "$CLUSTER" <<<"$(kind get clusters 2>/dev/null)" || kind create cluster --name "$CLUSTER" --wait 120s
  docker inspect "$REGISTRY" >/dev/null 2>&1 ||
    docker run -d --name "$REGISTRY" --network kind docker.io/library/registry:2 >/dev/null
  sudo sed -i "/ api\.$DOMAIN$/d" /etc/hosts
  echo "$(node_ip) api.$DOMAIN" | sudo tee -a /etc/hosts
  say "KubeVirt and Flight Control"
  kubevirt
  flight_control
  kubectl -n kubevirt wait kv/kubevirt --for condition=Available --timeout=10m
  get_cli
  until_ok 120 "sign-in to Flight Control" sign_in
}

image() {
  local reg dir
  reg=$(registry)
  dir=$(mktemp -d "$WORK/image.XXXX")
  say "Image with the agent"
  cat >"$dir/registry.conf" <<CONF
[[registry]]
location = "$reg"
insecure = true
CONF
  # Refuses for two minutes after a fleet delivers /etc/corral-refuse. See
  # refusing_hook below.
  cat >"$dir/refuse" <<'SH'
#!/bin/sh
[ -e /etc/corral-refuse ] || exit 0
age=$(($(date +%s) - $(stat -c %Y /etc/corral-refuse)))
[ "$age" -gt 120 ]
SH
  echo '- run: /usr/libexec/corral-refuse' >"$dir/refuse.yaml"
  # The agent must have the service's version. Their repository has release
  # candidates too, and a 1.4 service refuses a 1.5 agent.
  cat >"$dir/Containerfile" <<FILE
FROM $BASE_IMAGE
RUN dnf -y config-manager --add-repo https://rpm.flightctl.io/flightctl-epel.repo && \\
    dnf -y install flightctl-agent-$FLIGHTCTL_VERSION flightctl-greenboot-$FLIGHTCTL_VERSION cloud-init && dnf -y clean all && \\
    systemctl enable flightctl-agent.service && \\
    ln -s ../cloud-init.target /usr/lib/systemd/system/default.target.wants
COPY registry.conf /etc/containers/registries.conf.d/50-corral-test.conf
COPY --chmod=755 refuse /usr/libexec/corral-refuse
COPY refuse.yaml /usr/lib/flightctl/hooks.d/beforeupdating/10-corral.yaml
FILE
  sudo podman build -q -t "$reg/desk:v1" "$dir"
  printf 'FROM %s/desk:v1\nRUN echo 2 >/usr/share/corral-version\n' "$reg" |
    sudo podman build -q -t "$reg/desk:v2" --pull=never -
  sudo podman push -q --tls-verify=false "$reg/desk:v1"
  sudo podman push -q --tls-verify=false "$reg/desk:v2"

  say "Disk that never runs before it is copied"
  truncate -s 12G "$dir/disk.raw"
  sudo podman run --rm --privileged --pid=host --security-opt label=type:unconfined_t \
    -v /var/lib/containers:/var/lib/containers -v /dev:/dev -v "$dir:/out" "$reg/desk:v1" \
    bootc install to-disk --generic-image --via-loopback --filesystem xfs --wipe \
    --target-imgref "$reg/desk:v1" --karg console=tty0 --karg console=ttyS0 \
    --karg systemd.journald.forward_to_console=1 /out/disk.raw
  qemu-img convert -O qcow2 "$dir/disk.raw" "$dir/disk.qcow2"
  rm "$dir/disk.raw"
  # KubeVirt runs QEMU as user 107.
  printf 'FROM scratch\nCOPY --chown=107:107 disk.qcow2 /disk/\n' >"$dir/Dockerfile.disk"
  docker build -q -t localhost/corral-desk-disk:test -f "$dir/Dockerfile.disk" "$dir"
  kind load docker-image localhost/corral-desk-disk:test --name "$CLUSTER"
  rm -r "$dir"
}

# desk NAME: a VM on its own copy of the disk. All of them get one enrollment
# credential, from a Secret.
desk() {
  kubectl apply -f - <<YAML
apiVersion: kubevirt.io/v1
kind: VirtualMachine
metadata: {name: $1, namespace: $NS}
spec:
  runStrategy: Always
  template:
    metadata: {labels: {corral.dev/vdi-pool: $POOL}}
    spec:
      domain:
        cpu: {cores: 2}
        memory: {guest: 2Gi}
        devices:
          disks:
            - {name: root, disk: {bus: virtio}}
            - {name: join, disk: {bus: virtio}}
          interfaces: [{name: default, masquerade: {}}]
          rng: {}
      networks: [{name: default, pod: {}}]
      volumes:
        - name: root
          containerDisk: {image: localhost/corral-desk-disk:test, imagePullPolicy: Never}
        - name: join
          cloudInitNoCloud: {secretRef: {name: $POOL-join}}
YAML
}

join_secret() {
  flightctl certificate request --expiration=1d --output-dir "$WORK" >"$WORK/agent.yaml"
  printf 'spec-fetch-interval: 0m5s\nstatus-update-interval: 0m5s\n' >>"$WORK/agent.yaml"
  cat >"$WORK/userdata" <<YAML
#cloud-config
write_files:
  - path: /etc/hosts
    append: true
    content: "$(node_ip) agent-api.$DOMAIN\n"
  - path: /etc/flightctl/config.yaml
    permissions: "0600"
    encoding: b64
    content: $(base64 -w0 "$WORK/agent.yaml")
YAML
  kubectl -n "$NS" create secret generic "$POOL-join" --from-file=userdata="$WORK/userdata"
  rm -f "$WORK/agent.yaml" "$WORK/userdata" "$WORK"/*.key
}

# fleet IMAGE [FILE]: every desktop with corral.dev/updates=on gets IMAGE, and
# the files in the list.
fleet() {
  jq -n --arg name "$FLEET" --arg pool "$POOL" --arg image "$1" --argjson files "${2:-[]}" '{
    apiVersion: "flightctl.io/v1beta1", kind: "Fleet", metadata: {name: $name},
    spec: {
      selector: {matchLabels: {"corral.dev/pool": $pool, "corral.dev/updates": "on"}},
      template: {spec: ({os: {image: $image}} +
        if $files == [] then {} else {config: [{name: "files", inline: $files}]} end)}}}' |
    flightctl apply -f -
}

requests() { flightctl get enrollmentrequests -o json; }
two_requests() { [ "$(requests | jq '.items | length')" -ge 2 ]; }
uuid_of_vm() { kubectl -n "$NS" get vmi "$1" -o jsonpath='{.spec.domain.firmware.uuid}'; }
# The device whose board has VM $1's UUID. KubeVirt sets that UUID, so it says
# which VM asks to join.
device_of() {
  local uuid
  uuid=$(uuid_of_vm "$1")
  requests | jq -er --arg u "$uuid" '.items[]
    | select((.spec.deviceStatus.systemInfo.productUuid // "" | ascii_downcase) == ($u | ascii_downcase))
    | .metadata.name'
}
device() { flightctl get "device/$1" -o json; }
runs_image() { device "$1" | jq -e --arg i "$2" '.status.os.image == $i and .status.updated.status == "UpToDate"'; }
boot_of() { device "$1" | jq -r .status.systemInfo.bootID; }
version_of() { device "$1" | jq -r .status.config.renderedVersion; }
newer_than() { [ "$(version_of "$1")" -gt "$2" ]; }
owned() { [ "$(device "$1" | jq -r '.metadata.owner // ""')" = "$2" ]; }
# updates DEVICE on|off: Corral would turn this off while a person uses it.
updates() {
  device "$1" | jq --arg v "$2" '.metadata.labels["corral.dev/updates"] = $v
    | del(.status, .metadata.resourceVersion)' | flightctl apply -f -
}
summary() {
  flightctl get devices -o json | jq -r '.items[] | [.metadata.alias // .metadata.name[0:12], .metadata.owner // "-",
    .status.os.image, .status.config.renderedVersion, .status.updated.status, .status.summary.status,
    (.status.updated.info // .status.summary.info // "")] | @tsv'
}

test_all() {
  local reg a b boot was
  reg=$(registry)
  kubectl create namespace "$NS" --dry-run=client -o yaml | kubectl apply -f -
  fleet "$reg/desk:v1"
  join_secret

  say "Two VMs from one disk"
  desk one
  desk two
  until_ok 300 "both ask to join" two_requests
  a=$(device_of one) || fail "no request has the UUID of VM one"
  b=$(device_of two) || fail "no request has the UUID of VM two"
  [ "$a" != "$b" ] || fail "both VMs have the same identity"
  ok "each VM has its own identity, and Corral can tell which VM asks"
  for d in "$a" "$b"; do
    flightctl approve -l "corral.dev/pool=$POOL" -l corral.dev/updates=on --replace-labels "enrollmentrequest/$d"
  done
  until_ok 300 "one runs the fleet's image" runs_image "$a" "$reg/desk:v1"
  until_ok 300 "two runs the fleet's image" runs_image "$b" "$reg/desk:v1"
  summary

  say "A new image, while a person uses desktop two"
  updates "$b" off
  until_ok 60 "two is out of the fleet" owned "$b" ""
  boot=$(boot_of "$b")
  fleet "$reg/desk:v2"
  until_ok 480 "one runs the new image" runs_image "$a" "$reg/desk:v2"
  sleep 20
  runs_image "$b" "$reg/desk:v1" >/dev/null || { summary; fail "two changed while in use"; }
  [ "$(boot_of "$b")" = "$boot" ] || fail "two restarted while in use"
  ok "two kept its image and did not restart"
  updates "$b" on
  until_ok 480 "two runs the new image after the person left" runs_image "$b" "$reg/desk:v2"
  [ "$(boot_of "$b")" != "$boot" ] || fail "two did not restart into the new image"
  summary

  say "A beforeUpdating hook that says no"
  # The hook refuses for two minutes. Whether the agent asks again after that
  # decides if a hook can hold an update back for a person.
  was=$(version_of "$a")
  fleet "$reg/desk:v2" '[{"path":"/etc/corral-refuse","content":"1"}]'
  until_ok 100 "one has the refusing hook" newer_than "$a" "$was"
  was=$(version_of "$a")
  fleet "$reg/desk:v2" '[{"path":"/etc/corral-refuse","content":"1"},{"path":"/etc/corral-later","content":"1"}]'
  sleep 200
  summary
  if newer_than "$a" "$was"; then
    fail "the agent tried again after the hook's no: RFC-0006 says it does not"
  fi
  ok "the agent does not try again after a hook's no, as RFC-0006 says"
}

down() {
  kind delete cluster --name "$CLUSTER"
  docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
  sudo sed -i "/ api\.$DOMAIN$/d" /etc/hosts
}

case ${1:-} in
  up) up ;;
  image) image ;;
  test) test_all ;;
  down) down ;;
  *) sed -n '2,14s/^# \{0,1\}//p' "$0"; exit 2 ;;
esac

#!/usr/bin/env bash
# Tests the account and the home disk of a VDI desktop (docs/vdi.md, "Accounts")
# with a real GNOME image: corral bootc create makes the disk, and QEMU boots it.
#
# What each boot must show:
#   free     without a session disk nobody is signed in, and GNOME asks for no
#            first setup
#   first    with the session disk of Alice and a new home disk, she is in a GNOME
#            session: user ID 1000, locked password, no other groups, no sudo, no
#            SELinux denial from Corral's parts, no screen lock
#   again    a fresh copy of the desktop with her home disk has her file and the
#            account that she added in Online Accounts, with its password
#   other    a fresh copy for Bob has his account, and nothing of Alice
#   bad      with a session disk that the desktop does not know, nobody is signed in
#
# Usage: scripts/e2e-desktop.sh ID          (an ID from https://bootables.org)
#        scripts/e2e-desktop.sh iso OUT VERSION LOGIN    (only a session disk)
#
# It needs /dev/kvm, podman with sudo, qemu, OVMF, xorriso, jq, and about 70 GB
# of disk in DESKTOP_E2E_DIR. The pictures and the answers of the guests go to
# DESKTOP_E2E_OUT.
#
# KubeVirt is not in this test. The session disk is made as KubeVirt 1.8 makes it.
# scripts/e2e-desktop/cluster.sh tests the same disk in a cluster after this, and
# there gives the pool a newer image, which this script makes too.
set -euo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
# GitHub Pages serves the same files as https://bootables.org, without its bot check.
CATALOG=${DESKTOP_E2E_CATALOG:-https://tuna-os.github.io/bootables/v1}
COSIGN=ghcr.io/sigstore/cosign/cosign:v3.1.6@sha256:7d08ec40d6f6fd9ced81a498c367ee6d4dd90d73218f58a791f78661bdbef769
ISSUER=https://token.actions.githubusercontent.com

die() { echo "e2e-desktop: $*" >&2; exit 1; }

# session_iso OUT VERSION LOGIN: the disk that KubeVirt makes from the Secret of a
# claim. The folder looks as a Secret in a pod does: each file is a link into a
# folder with a date. The options are those of defaultCreateIsoImage in KubeVirt
# (pkg/config/config.go in v1.8.2, Apache-2.0), which gives xorrisofs every entry
# of that folder, "..data" too.
session_iso() {
  local out=$1 dir date=..2026_01_01_00_00_00.000000001 entry entries=()
  dir=$(mktemp -d)
  mkdir "$dir/$date"
  printf '%s' "$2" >"$dir/$date/version"
  printf '%s' "$3" >"$dir/$date/login"
  ln -s "$date" "$dir/..data"
  ln -s ..data/version "$dir/version"
  ln -s ..data/login "$dir/login"
  for entry in "$date" ..data login version; do entries+=("$entry=$dir/$entry"); done
  xorrisofs -quiet -output "$out" -follow-links -volid cfgdata -joliet -rock -graft-points \
    -partition_cyl_align on "${entries[@]}"
  rm -rf "$dir"
}
if [ "${1:-}" = iso ]; then
  [ $# = 4 ] || die "usage: $0 iso OUT VERSION LOGIN"
  session_iso "$2" "$3" "$4"
  exit
fi

ID=${1:?usage: $0 ID}
WORK=${DESKTOP_E2E_DIR:-$(mktemp -d)}
OUT=${DESKTOP_E2E_OUT:-desktop-out}/$ID
mkdir -p "$WORK" "$OUT"
[ -w /dev/kvm ] || die "/dev/kvm is not there or not writable"

# ── the image, and its signature ─────────────────────────────────
cosign() { podman run --rm --network host -v "$WORK/verify:/verify:ro" "$COSIGN" "$@"; }
mkdir -p "$WORK/verify"
for file in catalog.json catalog.json.sigstore.json; do
  curl -fsSL --retry 3 -o "$WORK/verify/$file" "$CATALOG/$file"
done
cosign verify-blob --bundle /verify/catalog.json.sigstore.json --certificate-oidc-issuer "$ISSUER" \
  --certificate-identity https://github.com/tuna-os/bootables/.github/workflows/publish.yml@refs/heads/main \
  /verify/catalog.json || die "the catalog has no good signature"
entry=$(jq -e --arg id "$ID" '.entries[] | select(.id == $id)' "$WORK/verify/catalog.json") || die "$ID is not in the catalog"
of() { jq -r "$1 // empty" <<<"$entry"; }
[ "$(of .check.ok)" = true ] || die "the last check of $ID in the catalog failed: $(jq -c .check.problems <<<"$entry")"
[ "$(of .desktop)" = gnome ] || die "$ID has no GNOME"
REF=$(of .image)@$(of .check.digest)
[[ $REF =~ ^[a-z0-9./_-]+@sha256:[0-9a-f]{64}$ ]] || die "strange reference in the catalog: $REF"

how=()
if [ -n "$(of .signature.key)" ]; then
  curl -fsSL --retry 3 -o "$WORK/verify/cosign.pub" "$(of .signature.key)"
  echo "$(of .escapeHatch.signer.keySha256)  $WORK/verify/cosign.pub" | sha256sum --check --status ||
    die "the key of $ID is not the one that the catalog names"
  how=(--key /verify/cosign.pub)
  if [ "$(jq .signature.transparencyLog <<<"$entry")" = false ]; then how+=(--insecure-ignore-tlog=true); fi
elif [ -n "$(of .signature.keyless.identityRegexp)" ]; then
  how=(--certificate-oidc-issuer "$ISSUER" --certificate-identity-regexp "$(of .signature.keyless.identityRegexp)")
else
  die "the catalog does not say how $ID is signed"
fi
# As the check of Bootables does it (scripts/bootables.py, cosign_verify): the new
# format first, then the old one. An attestation is no signature of the image.
signed() {
  local format
  for format in true false; do
    if cosign verify "${how[@]}" --new-bundle-format="$format" "$REF" >"$WORK/signature.json" &&
      jq -e 'any(.[]; .critical.type == "https://sigstore.dev/cosign/sign/v1" or .critical.type == "cosign container image signature")' "$WORK/signature.json" >/dev/null; then
      return 0
    fi
  done
  return 1
}
signed || die "$REF has no good signature"
echo "$REF" | tee "$OUT/image.txt"
echo "ok - the signature of $REF is good"

# ── the disk, as Corral makes it for a pool ──────────────────────
(cd "$HERE/.." && go build -tags bootc -o "$WORK/corral-bootc" ./cmd/corral-bootc)
# The home folder is where Corral keeps local VMs. The serial console is only for
# the log; the screen stays the main one. The other arguments are the way in for the
# test in a cluster: a unit that runs only if the VM has a disk with the test on it.
unit='[Unit]
After=corral-session.service
ConditionPathExists=/dev/disk/by-id/virtio-corral-probe
[Service]
ExecStart=/bin/sh -c "mkdir -p /run/corral-probe && mount -o ro /dev/disk/by-id/virtio-corral-probe /run/corral-probe && exec sh /run/corral-probe/probe.sh console"
'
credential() { echo "systemd.set_credential_binary=$1:$(printf '%s' "$2" | base64 -w0)"; }
mkdir -p "$WORK/home"
disk_of() { echo "$WORK/home/.local/share/corral/vms/$1/disk.qcow2"; }
# make_disk VM IMAGE
make_disk() {
  HOME=$WORK/home CORRAL_DEFAULT_BACKEND=qemu "$WORK/corral-bootc" create "$1" --image "$2" \
    --session-disk --home-disk --disk 40G --sudo --karg console=ttyS0,115200 --karg console=tty0 \
    --karg "$(credential systemd.extra-unit.corral-cluster-probe.service "$unit")" \
    --karg "$(credential systemd.unit-dropin.graphical.target "$(printf '[Unit]\nWants=corral-cluster-probe.service\n')")"
  [ -f "$(disk_of "$1")" ] || die "corral bootc create made no disk"
}
make_disk desktop "$REF"
BASE=$(disk_of desktop)
# The next version of the image, as a company makes one. It has a new system group,
# because another image can give other numbers to users and groups.
NEWER=localhost/corral-e2e-newer:2
mkdir -p "$WORK/context"
sudo podman build -t "$NEWER" -f - "$WORK/context" <<EOF
FROM $REF
RUN groupadd --system corral-e2e-newer && echo 2 >/usr/share/corral-e2e-version
EOF
make_disk newer "$NEWER"
sudo podman rmi -f "$NEWER" "$REF" >/dev/null || true # their space is for the VMs
df -h "$WORK"

session_iso "$WORK/alicetest.iso" 1 alicetest
session_iso "$WORK/bob.iso" 1 bob
session_iso "$WORK/bad.iso" 2 alicetest
truncate -s 5G "$WORK/alicetest-home.raw" "$WORK/bob-home.raw"

# ── the boots ────────────────────────────────────────────────────
# shellcheck source=scripts/e2e-desktop/checks.sh
. "$HERE/e2e-desktop/checks.sh"
# boot STEP [--session ISO] [--home RAW] COMMAND...
boot() {
  STEP=$1
  shift
  echo "::group::$STEP"
  python3 "$HERE/e2e-desktop/vm.py" --disk "$BASE" --out "$OUT" --name "$STEP" --work "$WORK/vm" "$@" ||
    fail "the desktop did not start, answer or stop"
  cat "$OUT/$STEP.txt" 2>/dev/null || true
  echo "::endgroup::"
}

boot free "wait nobody" report
nobody
has '^unit corral-session active success$' "the unit found no session disk and is content"
has '^session gdm[^ ]* greeter ' "GDM shows its sign-in"
hasnt '^session gnome-initial-setup |^first-setup yes' "GDM shows no first setup"
hasnt '^person ' "there is no account of a person"

boot first --session "$WORK/alicetest.iso" --home "$WORK/alicetest-home.raw" \
  "wait user" report lock "write the first desktop of alicetest" read "add account" "read account"
person alicetest
has '^session-disk .*TYPE=iso9660' "the session disk is an ISO, as in KubeVirt"
for key in disable-lock-screen disable-log-out disable-user-switching; do
  has "^$key true false$" "the person cannot change $key"
done
has '^locked \(false,\)$' "the screen does not lock when it is told to"
has '^note the first desktop of alicetest$' "alicetest can write to her home"
has "^online \('corral-mail-password',\)\$" "alicetest can add an account in Online Accounts"

boot again --session "$WORK/alicetest.iso" --home "$WORK/alicetest-home.raw" "wait user" report read "read account"
person alicetest
has '^note the first desktop of alicetest$' "alicetest has her file in a fresh desktop"
has "^online \('corral-mail-password',\)\$" "her account in Online Accounts works in a fresh desktop"

boot other --session "$WORK/bob.iso" --home "$WORK/bob-home.raw" "wait user" report read "read account" "search alicetest"
person bob
has '^note $' "bob does not get the file of alicetest"
hasnt 'corral-mail-password' "bob does not get the account of alicetest"
hasnt '^person alicetest$|^found ' "nothing in the desktop of bob is about alicetest"

boot bad --session "$WORK/bad.iso" "wait nobody" report
nobody
has '^unit corral-session failed ' "the unit refuses the session disk"
has '^nologin yes$' "nobody but root can sign in"
hasnt '^person ' "there is no account of a person"

[ "$failed" = 0 ] || die "something failed; see the lines with FAIL, and $OUT"
echo "ok - all"

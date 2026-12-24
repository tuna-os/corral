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
#   again    a fresh copy of the desktop with her home disk has her file
#   other    a fresh copy for Bob has his account, and nothing of Alice
#   bad      with a session disk that the desktop does not know, nobody is signed in
#
# Usage: scripts/e2e-desktop.sh ID          (an ID from https://bootables.org)
#        scripts/e2e-desktop.sh iso OUT VERSION LOGIN    (only a session disk)
#
# It needs /dev/kvm, podman with sudo, qemu, OVMF, xorriso, jq, and about 45 GB
# of disk in DESKTOP_E2E_DIR. The pictures and the answers of the guests go to
# DESKTOP_E2E_OUT.
#
# KubeVirt is not in this test. The session disk is made as KubeVirt 1.8 makes it.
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
# the log; the screen stays the main one.
mkdir -p "$WORK/home"
HOME=$WORK/home CORRAL_DEFAULT_BACKEND=qemu "$WORK/corral-bootc" create desktop --image "$REF" \
  --session-disk --home-disk --disk 40G --sudo --karg console=ttyS0,115200 --karg console=tty0
BASE=$WORK/home/.local/share/corral/vms/desktop/disk.qcow2
[ -f "$BASE" ] || die "corral bootc create made no disk"
sudo podman rmi -f "$REF" >/dev/null || true # its space is for the VMs
df -h "$WORK"

session_iso "$WORK/alice.iso" 1 alice
session_iso "$WORK/bob.iso" 1 bob
session_iso "$WORK/bad.iso" 2 alice
truncate -s 5G "$WORK/alice-home.raw" "$WORK/bob-home.raw"

# ── the boots ────────────────────────────────────────────────────
failed=0
fail() { echo "FAIL - $STEP: $*"; failed=1; }
ok() { echo "ok - $STEP: $*"; }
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
# has REGEX MESSAGE and hasnt REGEX MESSAGE look at the answers of the guest.
answers() { sed '/^# journal$/,$d' "$OUT/$STEP.txt" 2>/dev/null; }
has() { if grep -Eq -- "$1" <<<"$(answers)"; then ok "$2"; else fail "$2 (no line $1)"; fi; }
hasnt() {
  if [ -z "$(answers)" ]; then
    fail "$2 (no answer)"
  elif grep -E -- "$1" <<<"$(answers)"; then
    fail "$2"
  else
    ok "$2"
  fi
}

# Domains and names of what Corral's units do. Others are not about Corral; the
# report has them.
DENIED='^avc .*(corral|session-login|name="(person|custom\.conf)"|tcontext=[^ ]*:unlabeled_t|scontext=[^ ]*:(useradd|groupadd|setfiles|mount|fsadm|initrc|unconfined_service)_t)'
# Each useradd on Fedora 45 gets this one: libnss_systemd looks for a socket of
# systemd, and the policy of Fedora does not let it. The account is made anyway.
KNOWN='^avc .* \{ read \} .*comm="(useradd|groupadd)" name="io\.systemd\.NamespaceResource" .*tcontext=[^ ]*:systemd_nsresourced_runtime_t:'
allowed() {
  local found
  found=$(answers | grep -E -- "$DENIED" | grep -Ev -- "$KNOWN" || true)
  if [ -z "$(answers)" ]; then
    fail "SELinux denies nothing of Corral (no answer)"
  elif [ -n "$found" ]; then
    echo "$found"
    fail "SELinux denies nothing of Corral"
  else
    ok "SELinux denies nothing of Corral"
  fi
}
nobody() {
  hasnt '^session [^ ]+ user ' "nobody has a session"
  has '^shell no$' "GNOME runs for no person"
  has '^gdm-login $' "GDM signs nobody in"
  allowed
}
person() { # LOGIN
  has "^session $1 user (wayland|x11) yes " "$1 is signed in"
  has '^shell yes$' "GNOME runs for $1"
  has "^account $1:1000:1000:/home/person$|^account $1:1000:1000:/var/home/person$" "$1 has the user ID 1000"
  has '^shadow !$' "$1 has no password"
  has '^groups 1000$' "$1 is in no other group"
  has '^sudo no$' "$1 cannot use sudo"
  has '^home 1000:1000 700 .*:user_home_dir_t:' "the home folder is private and has its SELinux label"
  has '^home-mount /dev/.* ext4 .*nodev' "the home folder is on the home disk"
  has '^first-setup no$' "GNOME asks for no first setup"
  has '^selinux Enforcing$' "SELinux is on"
  allowed
}

boot free "wait nobody" report
nobody
has '^unit corral-session active success$' "the unit found no session disk and is content"
has '^session gdm[^ ]* greeter ' "GDM shows its sign-in"
hasnt '^session gnome-initial-setup |^first-setup yes' "GDM shows no first setup"
hasnt '^person ' "there is no account of a person"

boot first --session "$WORK/alice.iso" --home "$WORK/alice-home.raw" \
  "wait user" report lock "write the first desktop of alice" read
person alice
has '^session-disk .*TYPE=iso9660' "the session disk is an ISO, as in KubeVirt"
for key in disable-lock-screen disable-log-out disable-user-switching; do
  has "^$key true false$" "the person cannot change $key"
done
has '^locked \(false,\)$' "the screen does not lock when it is told to"
has '^note the first desktop of alice$' "alice can write to her home"

boot again --session "$WORK/alice.iso" --home "$WORK/alice-home.raw" "wait user" report read
person alice
has '^note the first desktop of alice$' "alice has her file in a fresh desktop"

boot other --session "$WORK/bob.iso" --home "$WORK/bob-home.raw" "wait user" report read "search alice"
person bob
has '^note $' "bob does not get the file of alice"
hasnt '^person alice$|^found ' "nothing in the desktop of bob is about alice"

boot bad --session "$WORK/bad.iso" "wait nobody" report
nobody
has '^unit corral-session failed ' "the unit refuses the session disk"
has '^nologin yes$' "nobody but root can sign in"
hasnt '^person ' "there is no account of a person"

[ "$failed" = 0 ] || die "something failed; see the lines with FAIL, and $OUT"
echo "ok - all"

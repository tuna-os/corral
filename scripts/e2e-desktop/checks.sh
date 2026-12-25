# shellcheck shell=bash
# What a VDI desktop must answer. scripts/e2e-desktop.sh and
# scripts/e2e-desktop/cluster.sh read this file. They set OUT, a folder, and STEP;
# the answers of the guest (probe.sh) are in OUT/STEP.txt.
failed=0
fail() { echo "FAIL - $STEP: $*"; failed=1; }
ok() { echo "ok - $STEP: $*"; }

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
  has '^keyring b false$' "the keyring of $1 is open"
  has '^home 1000:1000 700 .*:user_home_dir_t:' "the home folder is private and has its SELinux label"
  has '^home-mount /dev/.* ext4 .*nodev' "the home folder is on the home disk"
  has '^first-setup no$' "GNOME asks for no first setup"
  has '^selinux Enforcing$' "SELinux is on"
  allowed
}

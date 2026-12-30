package bootc

import "strings"

// SessionDiskSerial is the serial of the disk that tells a desktop of a VDI
// pool who has it (docs/rfc/0006-desktop-accounts.md). Corral puts it into the
// VM only while that person has the desktop.
const SessionDiskSerial = "corral-session"

// The files on the session disk. They have no secret in them.
const (
	SessionFileVersion = "version"
	SessionFileLogin   = "login"
	SessionVersion     = "1"
)

// SessionDiskProvisionScript makes an installed bootc system read the session
// disk at each boot, make the account of the person, and sign it in on the
// console. It runs in the installed root, as AccountProvisionScript does, and
// writes only to /etc.
//
// It is for images with GDM and without an account of their own: the person
// always gets the user ID 1000, so that a home disk fits in each desktop.
func SessionDiskProvisionScript() string {
	return strings.NewReplacer("@SCRIPT@", sessionDiskScript, "@UNIT@", sessionDiskUnit).Replace(sessionDiskProvision) + sharedFolderSetup + printerSetup
}

// DesktopProvisionScript is what the image of a pool gets: the home disk of its person,
// and the account that comes with the desktop. Empty if it needs neither.
func DesktopProvisionScript(home, accounts bool) string {
	var parts []string
	if home {
		parts = append(parts, HomeDiskProvisionScript())
	}
	if accounts {
		parts = append(parts, SessionDiskProvisionScript())
	}
	return strings.Join(parts, "\n")
}

const sessionDiskProvision = `#!/usr/bin/env bash
set -euo pipefail

for tool in useradd getent awk mount udevadm systemctl; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "corral: this image has no $tool; it cannot make accounts for people" >&2
    exit 1
  fi
done
if [ ! -d /etc/gdm ] && [ ! -d /etc/gdm3 ]; then
  echo "corral: this image has no GDM, and Corral signs a person in only with that" >&2
  exit 1
fi
if getent passwd 1000 >/dev/null || getent group 1000 >/dev/null; then
  echo "corral: this image has an account or a group with the ID 1000, which the person gets" >&2
  exit 1
fi
mkdir -p /etc/corral /etc/systemd/system/systemd-user-sessions.service.requires
cat >/etc/corral/session-disk.sh <<'CORRAL_EOF'
@SCRIPT@CORRAL_EOF
chmod 0755 /etc/corral/session-disk.sh
# Without a disk, this only turns off a sign-in that the image does by itself.
sh /etc/corral/session-disk.sh /nonexistent
cat >/etc/systemd/system/corral-session.service <<'CORRAL_EOF'
@UNIT@CORRAL_EOF
ln -sfn ../corral-session.service /etc/systemd/system/systemd-user-sessions.service.requires/corral-session.service

# The account has no password, so a locked screen could never be opened, and
# after a sign-out nobody could get in again.
if command -v dconf >/dev/null 2>&1; then
  mkdir -p /etc/dconf/db/local.d/locks
  cat >/etc/dconf/db/local.d/90-corral-session <<'CORRAL_EOF'
[org/gnome/desktop/lockdown]
disable-lock-screen=true
disable-log-out=true
disable-user-switching=true

[org/gnome/desktop/screensaver]
lock-enabled=false
CORRAL_EOF
  cat >/etc/dconf/db/local.d/locks/90-corral-session <<'CORRAL_EOF'
/org/gnome/desktop/lockdown/disable-lock-screen
/org/gnome/desktop/lockdown/disable-log-out
/org/gnome/desktop/lockdown/disable-user-switching
/org/gnome/desktop/screensaver/lock-enabled
CORRAL_EOF
  # GNOME reads these settings only if its profile names them. Fedora and its
  # relatives have that; others have no profile, or one without them.
  profile=/etc/dconf/profile/user
  if [ ! -f "$profile" ]; then
    mkdir -p /etc/dconf/profile
    if [ -f /usr/share/dconf/profile/user ]; then
      cp /usr/share/dconf/profile/user "$profile"
    else
      echo user-db:user >"$profile"
    fi
  fi
  if ! grep -q '^[[:space:]]*system-db:local[[:space:]]*$' "$profile"; then
    printf '\nsystem-db:local\n' >>"$profile"
  fi
  dconf update
else
  echo "corral: this image has no dconf, so the screen can lock, and nobody can open it again" >&2
fi
`

const sessionDiskUnit = `[Unit]
Description=Make the account of the person who has this desktop
Documentation=https://github.com/tuna-os/corral/blob/main/docs/vdi.md
After=local-fs.target systemd-udevd.service systemd-tmpfiles-setup.service systemd-sysusers.service cloud-init.service corral-home.service
Before=systemd-user-sessions.service accounts-daemon.service display-manager.service

[Service]
Type=oneshot
RemainAfterExit=yes
# GDM has the same, so it finds the key that the script puts there.
KeyringMode=shared
ExecStart=/bin/sh /etc/corral/session-disk.sh
`

// sessionDiskScript is POSIX sh. Its argument is for tests: the disk.
//
// It turns the automatic sign-in off first and on last. So whatever fails in
// between, nobody is signed in. The login comes from outside the guest: it is
// checked before its first use, and is only ever a quoted argument, a line that
// printf writes, or a variable in the environment of awk.
//
// The folder of the person is in a folder that only root can write to, so the
// person cannot put a link in its place. Nothing below it is touched, except
// when the script makes it.
const sessionDiskScript = `# Makes the account of the person who has this desktop.
# Written by corral bootc --session-disk.
set -eu
LC_ALL=C
export LC_ALL
umask 022
disk=${1:-/dev/disk/by-id/virtio-` + SessionDiskSerial + `}
uid=1000
mark=/etc/corral/session-login
say() { echo "corral-session: $*" >&2; }
refuse() { say "$*; nobody is signed in"; exit 1; }

gdm=/etc/gdm
[ -d "$gdm" ] || gdm=/etc/gdm3
[ -d "$gdm" ] || refuse "this desktop has no GDM"

# signin LOGIN writes who GDM signs in by itself; "" is nobody. GDM must not
# offer to make a first account either.
signin() {
  conf=$gdm/custom.conf
  [ -f "$conf" ] || : >"$conf"
  new=$(mktemp "$gdm/.corral.XXXXXX")
  LOGIN=$1 awk '
    function ours() {
      print "[daemon]"
      print "InitialSetupEnable=False"
      if (ENVIRON["LOGIN"] != "") {
        print "AutomaticLoginEnable=True"
        print "AutomaticLogin=" ENVIRON["LOGIN"]
      }
      done = 1
    }
    /^[ \t]*\[/ {
      if (!done && $0 ~ /^[ \t]*\[daemon\]/) { ours(); next }
    }
    /^[ \t]*(AutomaticLogin|AutomaticLoginEnable|TimedLogin|TimedLoginEnable|TimedLoginDelay|InitialSetupEnable)[ \t]*=/ { next }
    { print }
    END { if (!done) ours() }
  ' "$conf" >"$new"
  chmod 0644 "$new"
  mv -f "$new" "$conf"
  if command -v restorecon >/dev/null 2>&1; then restorecon "$conf" || true; fi
}
signin ""

if [ $# -eq 0 ]; then udevadm settle --timeout=30 || true; fi
if [ ! -e "$disk" ]; then
  say "nobody has this desktop now"
  exit 0
fi

# Without the home disk, the work of the person would go to a disk that is
# deleted with the desktop.
if systemctl is-failed --quiet corral-home.service 2>/dev/null; then
  refuse "the home disk does not mount"
fi

tmp=$(mktemp -d /run/corral-session.XXXXXX)
trap 'umount "$tmp" 2>/dev/null || true; rmdir "$tmp" 2>/dev/null || true' EXIT
mount -o ro,nosuid,nodev,noexec "$disk" "$tmp" || refuse "the session disk does not mount"

# value NAME prints a file of the disk, if it is short and has no line end and
# no zero byte in it.
value() {
  [ -f "$tmp/$1" ] && [ ! -L "$tmp/$1" ] || return 1
  size=$(wc -c <"$tmp/$1") || return 1
  [ "$size" -ge 1 ] && [ "$size" -le 32 ] || return 1
  text=$(tr -d '\0\n' <"$tmp/$1") || return 1
  [ "${#text}" -eq "$size" ] || return 1
  printf '%s' "$text"
}
version=$(value ` + SessionFileVersion + `) || refuse "the session disk has no version"
[ "$version" = ` + SessionVersion + ` ] || refuse "this desktop does not know the version of its session disk"
login=$(value ` + SessionFileLogin + `) || refuse "the session disk has no login"
case $login in
  [!a-z]* | *[!a-z0-9_-]*) refuse "the login on the session disk is not allowed" ;;
esac

# The mark says that this script made the account, at an earlier boot of the
# same person. Only root can write it.
if [ -e "$mark" ]; then
  [ "$(cat "$mark")" = "$login" ] || refuse "this desktop was made for somebody else"
else
  if getent passwd "$login" >/dev/null || getent group "$login" >/dev/null; then
    refuse "the system has an account or a group with this login"
  fi
  if getent passwd "$uid" >/dev/null || getent group "$uid" >/dev/null; then
    refuse "somebody else has the user ID $uid"
  fi
  printf '%s\n' "$login" >"$mark.new"
  mv -f "$mark.new" "$mark"
fi

root=$(readlink -f /home)
mkdir -p "$root"
[ "$(stat -c %u "$root")" = 0 ] || refuse "$root does not belong to root"
home=$root/person
if ! getent passwd "$login" >/dev/null; then
  if getent group "$login" >/dev/null; then groupdel "$login"; fi
  useradd --uid "$uid" --user-group --groups '' --no-create-home --home-dir "$home" --shell /bin/bash --comment '' "$login"
fi
[ "$(id -u "$login")" = "$uid" ] && [ "$(id -G "$login")" = "$uid" ] || refuse "the account is not as it should be"
case $(LOGIN=$login awk -F: '$1 == ENVIRON["LOGIN"] { print $2 }' /etc/shadow) in
  '!'* | '*'*) ;;
  *) refuse "the account has a password" ;;
esac

if [ -L "$home" ] || { [ -e "$home" ] && [ ! -d "$home" ]; }; then
  refuse "$home is not a folder"
elif [ -d "$home" ]; then
  [ "$(stat -c %u "$home")" = "$uid" ] || refuse "$home belongs to somebody else"
else
  # Under another name first: after a crash, there is no half a home folder.
  fresh=$root/.corral-person
  rm -rf "$fresh"
  if [ -d /etc/skel ]; then cp -a /etc/skel "$fresh"; else mkdir "$fresh"; fi
  # GNOME would ask a new person for a language and online accounts first.
  if [ ! -L "$fresh/.config" ]; then
    mkdir -p "$fresh/.config"
    [ -e "$fresh/.config/gnome-initial-setup-done" ] || echo yes >"$fresh/.config/gnome-initial-setup-done"
  fi
  chown -hR "$uid:$uid" "$fresh"
  chmod 0700 "$fresh"
  sync
  mv -T "$fresh" "$home"
  if command -v restorecon >/dev/null 2>&1; then restorecon -R "$home" || true; fi
fi

# GNOME opens the keyring of the person with the password of the sign-in, and
# there is none. GDM also takes the password that opened an encrypted disk, from
# the key "cryptsetup" of root. So each home disk has a key of its own for that.
# It is beside the folder of the person, who cannot read it. Without it the person
# is signed in all the same, and the keyring asks for a password.
open_keyring() {
  key=$root/.corral-keyring
  command -v keyctl >/dev/null 2>&1 || { say "this image has no keyctl"; return 1; }
  if [ ! -e "$key" ] && [ ! -L "$key" ]; then
    rm -f "$key.new"
    (umask 077 && head -c 32 /dev/urandom | od -An -v -tx1 | tr -d ' \n' >"$key.new") || return 1
    [ "$(wc -c <"$key.new")" -eq 64 ] || return 1
    sync
    mv -T "$key.new" "$key" || return 1
  fi
  [ ! -L "$key" ] && [ "$(stat -c '%F %u %a %s' "$key")" = "regular file 0 600 64" ] || { say "$key is not as it should be"; return 1; }
  keyctl padd user cryptsetup @u <"$key" >/dev/null
}
open_keyring || say "programs will ask for a password for the keyring"

signin "$login"
say "this desktop is ready for $login"
`

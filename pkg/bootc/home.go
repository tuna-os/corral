package bootc

import "strings"

// HomeDiskSerial is the serial of the disk with the home folders of a VDI pool.
// Corral puts the disk into a VM only while a person has the desktop.
const HomeDiskSerial = "corral-home"

// HomeDiskProvisionScript makes an installed bootc system mount the disk with
// the serial HomeDiskSerial as its home folders. It runs in the installed root,
// as AccountProvisionScript does, and writes only to /etc.
//
// The guest does this with a unit and not with a line in /etc/fstab. A free
// desktop has no such disk and must start all the same, for example for an
// update. With `nofail`, fstab does not say that the mount comes before the
// login, so a person could sign in to an empty home. The unit is required by
// systemd-user-sessions.service, which is what lets people sign in: when the
// disk is there and cannot be mounted, only root gets in.
func HomeDiskProvisionScript() string {
	return strings.NewReplacer("@SCRIPT@", homeDiskScript, "@UNIT@", homeDiskUnit).Replace(homeDiskProvision)
}

const homeDiskProvision = `#!/usr/bin/env bash
set -euo pipefail

for tool in blkid mkfs.ext4 e2fsck udevadm; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "corral: this image has no $tool; it cannot use a home disk" >&2
    exit 1
  fi
done
mkdir -p /etc/corral /etc/systemd/system/systemd-user-sessions.service.requires
cat >/etc/corral/home-disk.sh <<'CORRAL_EOF'
@SCRIPT@CORRAL_EOF
chmod 0755 /etc/corral/home-disk.sh
cat >/etc/systemd/system/corral-home.service <<'CORRAL_EOF'
@UNIT@CORRAL_EOF
ln -sfn ../corral-home.service /etc/systemd/system/systemd-user-sessions.service.requires/corral-home.service
`

const homeDiskUnit = `[Unit]
Description=Mount the home disk of this desktop
Documentation=https://github.com/tuna-os/corral/blob/main/docs/vdi.md
After=local-fs.target systemd-udevd.service systemd-tmpfiles-setup.service cloud-init.service
Before=systemd-user-sessions.service display-manager.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh /etc/corral/home-disk.sh
`

// homeDiskScript is POSIX sh. The two arguments are for tests: the disk and the
// folder to mount it on.
//
// Only a disk that has nothing but zeros at its start becomes a new file
// system. A disk that the script does not understand stays as it is.
const homeDiskScript = `# Mounts the home disk of this desktop. Written by corral bootc --home-disk.
set -eu
disk=${1:-/dev/disk/by-id/virtio-` + HomeDiskSerial + `}
home=${2:-$(readlink -f /home)}
say() { echo "corral-home: $*" >&2; }

if [ $# -eq 0 ]; then udevadm settle --timeout=30 || true; fi
if [ ! -e "$disk" ]; then
  say "this desktop has no home disk now"
  exit 0
fi

if type=$(blkid -p -s TYPE -o value "$disk"); then
  if [ "$type" = ext4 ]; then
    e2fsck -p "$disk" || [ $? -le 1 ] || { say "$disk needs a repair by hand: e2fsck $disk"; exit 1; }
  fi
else
  start=$(mktemp)
  head -c 16777216 "$disk" >"$start"
  if [ ! -s "$start" ] || [ "$(tr -d '\0' <"$start" | wc -c)" -ne 0 ]; then
    rm -f "$start"
    say "$disk is not empty and has no file system that this desktop knows; it stays as it is"
    exit 1
  fi
  rm -f "$start"
  say "$disk is new, making a file system"
  mkfs.ext4 -q -L ` + HomeDiskSerial + ` "$disk"
  new=1
fi

# The folders that the image has, such as the one of an account made with
# --user, go to the disk the first time that a person has this image.
tmp=$(mktemp -d /run/corral-home.XXXXXX)
trap 'umount "$tmp" 2>/dev/null || true; rmdir "$tmp" 2>/dev/null || true' EXIT
mount -o nodev "$disk" "$tmp"
mkdir -p "$home"
if [ -n "${new:-}" ]; then
  chown --reference="$home" "$tmp"
  chmod --reference="$home" "$tmp"
fi
for from in "$home"/*; do
  name=${from##*/}
  if [ ! -d "$from" ] || [ -L "$from" ] || [ -e "$tmp/$name" ] || [ -L "$tmp/$name" ]; then continue; fi
  rm -rf "$tmp/.corral-copy"
  cp -a "$from" "$tmp/.corral-copy"
  sync
  mv "$tmp/.corral-copy" "$tmp/$name"
done
umount "$tmp"

mount -o nodev "$disk" "$home"
if command -v restorecon >/dev/null 2>&1; then restorecon "$home" || true; fi
say "$home is on the home disk"
`

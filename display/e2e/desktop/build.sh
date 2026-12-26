#!/bin/sh
# Makes OUT/vmlinuz and OUT/initrd.gz from this whole system, which is that of
# the Containerfile. The initramfs is packed with zstd, whatever its name says.
set -eu
out=$1
src=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$out"
out=$(cd "$out" && pwd)
kernel=$(ls /lib/modules)
cp "/boot/vmlinuz-$kernel" "$out/vmlinuz"
chmod 644 "$out/vmlinuz"
# Drivers for hardware that QEMU's guest does not have.
for d in net media infiniband staging; do rm -rf "/usr/lib/modules/$kernel/kernel/drivers/$d"; done
depmod "$kernel"

install -m 755 "$src/init" /init
install -m 755 "$src/session" /usr/local/bin/corral-session
install -m 644 "$src/report.jq" /usr/local/share/corral-report.jq
install -m 644 "$src/mutter.service" /etc/systemd/system/corral-mutter.service
systemctl enable corral-mutter.service
systemctl set-default multi-user.target
# The serial port is for the reports only, and nobody logs in.
systemctl mask serial-getty@ttyS0.service getty@tty1.service
mkdir -p /etc/systemd/system.conf.d
printf '[Manager]\nShowStatus=no\n' >/etc/systemd/system.conf.d/quiet.conf
echo virtio-gpu >/etc/modules-load.d/corral.conf
echo 0123456789abcdef0123456789abcdef >/etc/machine-id
: >/etc/fstab

rm -rf /var/cache/apt /var/lib/apt/lists /usr/share/doc /usr/share/man /usr/share/locale
mkdir -p /new
cd /
# Without what docker mounts, and without what is made here.
find . -xdev \( -path ./boot -o -path "./${out#/}" -o -path ./src \) -prune -o -print |
	cpio -o -H newc | zstd -T0 -6 >"$out/initrd.gz"

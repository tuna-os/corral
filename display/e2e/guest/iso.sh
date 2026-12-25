#!/bin/sh
# Makes the disc OUT from the kernel and initramfs of build.sh, for the guest of
# a local VM. It needs grub-mkrescue with GRUB's i386-pc modules, and xorriso.
# "iso.sh KERNEL INITRD OUT"
set -eu
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/boot/grub"
cp "$1" "$work/boot/vmlinuz"
cp "$2" "$work/boot/initrd.gz"
# The last console is that of init: the serial port.
cat >"$work/boot/grub/grub.cfg" <<'CFG'
set timeout=0
menuentry guest {
	linux /boot/vmlinuz console=tty0 console=ttyS0 quiet corral.monitors
	initrd /boot/initrd.gz
}
CFG
grub-mkrescue -o "$3" "$work"

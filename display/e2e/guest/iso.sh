#!/bin/sh
# Makes the disc OUT from the kernel and initramfs of build.sh, for the guest of
# a local VM, which starts by BIOS. It needs grub-mkrescue, GRUB's i386-pc
# modules in /usr/lib/grub, and xorriso.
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
# Only for BIOS: else it makes an image for each platform of GRUB that the host
# has, and the one for EFI needs mtools.
grub-mkrescue -d /usr/lib/grub/i386-pc -o "$3" "$work"

#!/bin/sh
# Puts QEMU's D-Bus modules, and the libraries that virt-launcher does not
# have, in /out.
set -eu
build=$(strings -a /launcher/usr/libexec/qemu-kvm 2>/dev/null | grep -m1 -oE 'qemu-kvm-[0-9][0-9.]*-[0-9.]+\.el9[_0-9]*' ||
	grep -a -m1 -oE 'qemu-kvm-[0-9][0-9.]*-[0-9.]+\.el9[_0-9]*' /launcher/usr/libexec/qemu-kvm | head -1)
echo "QEMU build: $build"
rest=${build#qemu-kvm-}
version=${rest%%-*}
release=${rest#*-}
arch=$(uname -m)
from=https://kojihub.stream.centos.org/kojifiles/packages/qemu-kvm/$version/$release/$arch
mkdir -p /rpms /tree /out
dnf install -y cpio libepoxy mesa-libgbm mesa-libEGL
for p in ui-dbus ui-opengl audio-dbus; do
	curl -fsSLo "/rpms/$p.rpm" "$from/qemu-kvm-$p-$version-$release.$arch.rpm"
	rpm -K --nosignature "/rpms/$p.rpm"
	(cd /tree && rpm2cpio "/rpms/$p.rpm" | cpio -idm)
done
# To pin them, before Corral publishes this image (#918).
sha256sum /rpms/*.rpm
mkdir -p /out/usr/lib64/qemu-kvm
cp /tree/usr/lib64/qemu-kvm/*.so /out/usr/lib64/qemu-kvm/
# ldd also names what the libraries themselves need.
ldd /out/usr/lib64/qemu-kvm/*.so | awk '$3 ~ /^\// { print $3 }' | sort -u | while read -r lib; do
	name=$(basename "$lib")
	[ -e "/launcher/usr/lib64/$name" ] || cp -L "$lib" "/out/usr/lib64/$name"
done
find /out -type f

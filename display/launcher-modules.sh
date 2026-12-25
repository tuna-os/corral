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
# The packages as they were when the test in a cluster passed. A new KubeVirt can
# have a new QEMU: run this once, and add the lines after that test.
case "$build.$arch" in
qemu-kvm-10.1.0-10.el9.x86_64) sums='
5bf95eb066b5841589ac6d6b3018513617dd9641a7d1626bf079aad6a630bda9  /rpms/ui-dbus.rpm
7bead35489220336650ac554cff582c661186e7628280c0d13c5af3845e9381b  /rpms/ui-opengl.rpm
0e75659f11006f3be475a5120557a82c7cf5893dccf2ccbb3e425444f59e7acb  /rpms/audio-dbus.rpm' ;;
*) sums= ;;
esac
mkdir -p /rpms /tree /out
dnf install -y cpio libepoxy mesa-libgbm mesa-libEGL
for p in ui-dbus ui-opengl audio-dbus; do
	curl -fsSLo "/rpms/$p.rpm" "$from/qemu-kvm-$p-$version-$release.$arch.rpm"
done
if [ -z "$sums" ]; then
	sha256sum /rpms/*.rpm
	echo "Nobody has checked the packages of $build for $arch. See launcher-modules.sh." >&2
	exit 1
fi
echo "$sums" | sed '/^$/d' | sha256sum -c -
for p in ui-dbus ui-opengl audio-dbus; do
	(cd /tree && rpm2cpio "/rpms/$p.rpm" | cpio -idm)
done
mkdir -p /out/usr/lib64/qemu-kvm
cp /tree/usr/lib64/qemu-kvm/*.so /out/usr/lib64/qemu-kvm/
# ldd also names what the libraries themselves need.
ldd /out/usr/lib64/qemu-kvm/*.so | awk '$3 ~ /^\// { print $3 }' | sort -u | while read -r lib; do
	name=$(basename "$lib")
	[ -e "/launcher/usr/lib64/$name" ] || cp -L "$lib" "/out/usr/lib64/$name"
done
find /out -type f

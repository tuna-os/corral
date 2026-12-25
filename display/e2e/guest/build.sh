#!/bin/sh
# Makes OUT/vmlinuz and OUT/initrd.gz from the programs of this system, which
# is Ubuntu 24.04 with the packages in the Containerfile.
set -eu
out=$1
src=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The kernel is unpacked only: to install one starts a lot.
cd "$work"
kernel=$(apt-cache depends linux-image-virtual | sed -n 's/.*Depends: linux-image-\([0-9].*\)/\1/p')
apt-get download "linux-image-$kernel" "linux-modules-$kernel" "linux-modules-extra-$kernel"
for deb in ./*.deb; do dpkg -x "$deb" kernel; done
cp "kernel/boot/vmlinuz-$kernel" "$out/vmlinuz"
chmod 644 "$out/vmlinuz"
[ -e kernel/lib ] || ln -s usr/lib kernel/lib
depmod -b kernel "$kernel"

r=$work/root
mkdir -p "$r/proc" "$r/sys" "$r/dev" "$r/tmp" "$r/run" "$r/root" "$r/etc" "$r/mods" "$r/netmods" \
	"$r/usr/bin" "$r/usr/sbin" "$r/usr/lib/x86_64-linux-gnu" "$r/usr/lib64" "$r/usr/share/X11"
for d in bin sbin lib lib64; do ln -s "usr/$d" "$r/$d"; done
for f in busybox Xvfb xkbcomp dbus-daemon dbus-run-session xclip aplay amixer spice-vdagentd spice-vdagent spice-webdavd avahi-daemon ipptool bash; do
	path=$(command -v $f) || { echo "$f is missing" >&2; exit 1; }
	cp -L "$path" "$r/usr/bin/"
	ldd "$path" 2>/dev/null | grep -o '/[^ ]*' | while read -r lib; do
		case $lib in
		/lib64/*) cp -L "$lib" "$r/usr/lib64/" ;;
		*) cp -L "$lib" "$r/usr/lib/x86_64-linux-gnu/" ;;
		esac
	done
done
cp -r /usr/share/X11/xkb "$r/usr/share/X11/"
cp -r /usr/share/alsa /usr/share/dbus-1 "$r/usr/share/"
cp -r /etc/avahi "$r/etc/"
printf 'root:x:0:0::/root:/bin/bash\nmessagebus:x:100:100::/:/bin/false\navahi:x:101:101::/:/bin/false\n' >"$r/etc/passwd"
printf 'root:x:0:\nmessagebus:x:100:\navahi:x:101:\nnetdev:x:102:\n' >"$r/etc/group"
echo '127.0.0.1 localhost' >"$r/etc/hosts"
echo 0123456789abcdef0123456789abcdef >"$r/etc/machine-id"

# modules DIR NAME... puts the modules there, in the order in which they load.
modules() {
	dir=$1
	shift
	n=100
	for m in "$@"; do
		modprobe -S "$kernel" -d "$work/kernel" --show-depends "$m" | sed -n 's/^insmod \([^ ]*\).*/\1/p'
	done | awk '!seen[$0]++' | while read -r ko; do
		n=$((n + 1))
		case $ko in
		*.zst) zstd -dqf "$ko" -o "$dir/$n.ko" ;;
		*) cp "$ko" "$dir/$n.ko" ;;
		esac
	done
}
modules "$r/mods" virtio_console virtio-gpu psmouse snd_hda_codec_generic snd_hda_intel
# Only for the guest of a local VM, which has a network card. See init.
modules "$r/netmods" virtio_net
install -m 755 "$src/init" "$r/init"
mkdir "$r/ipp"
cp "$src"/*.test "$r/ipp/"
(cd "$r" && find . | cpio -o -H newc) | gzip -6 >"$out/initrd.gz"

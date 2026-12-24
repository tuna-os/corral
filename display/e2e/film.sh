#!/bin/sh
# A film in QEMU, through corral-display, seen by the client of the desktop
# apps. Compares the picture with the exact one, and prints the times.
#
#   display/e2e/film.sh          with H.264, as Corral publishes it
#   display/e2e/film.sh exact    a server that is built without H.264
#
# Needs QEMU with its D-Bus display, dbus-daemon, gcc with -m32, and what the
# two programs need to build. For H.264, this computer needs FFmpeg's libavcodec.
set -eu
cd "$(dirname "$0")/../.."
dir=$(mktemp -d)
bus= qemu= display=
stop() {
	for p in $display $qemu $bus; do kill "$p" 2>/dev/null || true; done
	rm -rf "$dir"
}
trap stop EXIT
gcc -m32 -O2 -ffreestanding -fno-pie -no-pie -nostdlib -static -fno-stack-protector \
	-Wl,--build-id=none -T display/e2e/film/film.ld -o "$dir/film" display/e2e/film/film.c
# A build that nobody measures with would spend its time on the conversion.
export CARGO_PROFILE_DEV_OPT_LEVEL="${OPT_LEVEL:-1}"
flags= h264=1
[ "${1:-}" != exact ] || { flags=--no-default-features h264=0; }
(cd display && cargo build --locked $flags)
sed "s|/var/run/kubevirt-hooks/display|$dir|" display/bus.conf >"$dir/bus.conf"
dbus-daemon --config-file="$dir/bus.conf" --nofork &
bus=$!
until [ -S "$dir/bus" ]; do sleep 0.1; done
DBUS_SESSION_BUS_ADDRESS="unix:path=$dir/bus" qemu-system-x86_64 -M q35 -m 64 -vga std -net none \
	-display "dbus,addr=unix:path=$dir/bus" -kernel "$dir/film" &
qemu=$!
display/target/debug/corral-display serve --bus "unix:path=$dir/bus" --socket "$dir/rdp.sock" &
display=$!
until [ -S "$dir/rdp.sock" ]; do
	kill -0 "$display"
	sleep 0.1
done
cd desktop
DISPLAY_SOCKET=$dir/rdp.sock DISPLAY_H264=$h264 cargo test --locked real_film -- --ignored --nocapture

#!/bin/sh
# Starts the D-Bus before the hook. KubeVirt starts QEMU after the hook has
# answered, so the bus is there when QEMU looks for it.
set -eu
dir=/var/run/kubevirt-hooks/display
mkdir -p "$dir"
# QEMU's cookies. GLib takes a folder that no one else can read only.
[ -d "$dir/keys" ] || mkdir -m 700 "$dir/keys"
rm -f "$dir/bus" "$dir/rdp.sock"
dbus-daemon --config-file=/etc/corral-display/bus.conf --nofork &
while [ ! -S "$dir/bus" ]; do sleep 0.1; done
# It ends with QEMU. A restart in the guest keeps QEMU, but a new one can come.
while true; do
	corral-display serve --bus "unix:path=$dir/bus" --socket "$dir/rdp.sock" --keys "$dir/keys" || true
	sleep 1
done &
exec /sidecar-shim --version v1alpha2

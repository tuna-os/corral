#!/bin/sh
# Starts the D-Bus before the hook. KubeVirt starts QEMU after the hook has
# answered, so the bus is there when QEMU looks for it.
set -eu
dir=/var/run/kubevirt-hooks/display
mkdir -p "$dir"
rm -f "$dir"/*
dbus-daemon --config-file=/etc/corral-display/bus.conf --nofork &
while [ ! -S "$dir/bus" ]; do sleep 0.1; done
# It ends with QEMU. A restart in the guest keeps QEMU, but a new one can come.
while true; do
	corral-display serve --bus "unix:path=$dir/bus" --socket "$dir/rdp.sock" || true
	sleep 1
done &
exec /sidecar-shim --version v1alpha2

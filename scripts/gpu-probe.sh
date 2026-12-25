#!/usr/bin/env bash
# gpu-probe.sh [report.md]: can this computer run 3D graphics for a local VM
# (#922)? It only reports: something missing never fails it.
#
# GPU_PROBE_INSTALL=1 lets it install missing packages with apt-get.
set -euo pipefail

report=${1:-gpu-probe.md}
qemu=${GPU_PROBE_QEMU:-qemu-system-x86_64}
dri=${GPU_PROBE_DRI:-/dev/dri}
seconds=${GPU_PROBE_SECONDS:-5}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
PATH=$PATH:/home/linuxbrew/.linuxbrew/bin

row() {
    local detail=${3:-}
    printf '| %s | %s | %s |\n' "$1" "$2" "${detail//|//}" >>"$work/rows"
}
have() { command -v "$1" >/dev/null 2>&1; }
atleast() { [ "$(printf '%s\n%s\n' "$1" "$2" | sort -V | head -n1)" = "$1" ]; }

install_note="not asked for"
if [ "${GPU_PROBE_INSTALL:-0}" = 1 ]; then
    as_root=()
    [ "$(id -u)" = 0 ] || as_root=(sudo -n)
    if ! have apt-get; then
        install_note="not possible: no apt-get"
    elif ! "${as_root[@]}" true >/dev/null 2>&1; then
        install_note="not possible: not root, and no sudo without a password"
    elif "${as_root[@]}" apt-get update -qq >&2 &&
        "${as_root[@]}" apt-get install -y -qq qemu-system-x86 qemu-system-modules-opengl \
            vulkan-tools mesa-vulkan-drivers >&2; then
        install_note="installed with apt-get"
    else
        install_note="apt-get failed; see the job log"
    fi
fi

kernel=$(uname -r)
if atleast 6.13 "${kernel%%-*}"; then row "Kernel 6.13 or later" present "$kernel"; else row "Kernel 6.13 or later" missing "$kernel"; fi

accel=tcg
if [ -r /dev/kvm ] && [ -w /dev/kvm ]; then
    accel=kvm
    row "/dev/kvm" present "usable"
elif [ -e /dev/kvm ]; then
    row "/dev/kvm" missing "it exists, but this user cannot open it"
else
    row "/dev/kvm" missing "no such device"
fi

node=
for n in "$dri"/renderD*; do
    [ -e "$n" ] || continue
    driver=$(readlink -f "/sys/class/drm/${n##*/}/device/driver" || true)
    [ -e "$driver" ] && driver=${driver##*/} || driver=unknown
    if [ -r "$n" ] && [ -w "$n" ]; then
        node=$n
        row "Render node" present "${n##*/}, driver $driver"
    else
        row "Render node" missing "${n##*/}, driver $driver: this user cannot open it"
    fi
done
[ -n "$node" ] || grep -q '^| Render node ' "$work/rows" || row "Render node" missing "none"

if ! have vulkaninfo; then
    row "Hardware Vulkan device" unknown "no vulkaninfo"
elif ! vulkaninfo --summary >"$work/vulkan" 2>/dev/null; then
    row "Hardware Vulkan device" unknown "vulkaninfo failed"
else
    # One line for each device that is not a CPU renderer.
    devices=$(awk -F'= ' '/deviceType/ { hw = /(DISCRETE|INTEGRATED)_GPU/ }
        hw && /deviceName/ { name = $2 }
        hw && /driverInfo/ { printf "%s (%s); ", name, $2 }' "$work/vulkan")
    if [ -n "$devices" ]; then
        row "Hardware Vulkan device" present "${devices%; }"
    else
        row "Hardware Vulkan device" missing "no discrete or integrated GPU"
    fi
fi

version=
if have dpkg-query; then
    version=$(dpkg-query -W -f '${Version}' libvirglrenderer1 2>/dev/null || true)
fi
if [ -z "$version" ] && have rpm; then
    version=$(rpm -q --qf '%{VERSION}' virglrenderer 2>/dev/null) || version=
fi
if [ -z "$version" ] && have pkg-config; then
    version=$(pkg-config --modversion virglrenderer 2>/dev/null || true)
fi
version=${version#*:}
if [ -z "$version" ]; then
    row "virglrenderer 1.0 or later" unknown "no package or pkg-config entry names a version"
elif atleast 1.0 "$version"; then
    row "virglrenderer 1.0 or later" present "$version"
else
    row "virglrenderer 1.0 or later" missing "$version"
fi

ready=
if have "$qemu"; then
    row "QEMU" present "$("$qemu" --version | head -n1)"
    ready=1
    if "$qemu" -display help 2>/dev/null | grep -w dbus >/dev/null; then
        row "QEMU D-Bus display" present
    else
        row "QEMU D-Bus display" missing
    fi
    if "$qemu" -device virtio-vga-gl,help 2>&1 | grep '^ *venus=' >/dev/null; then
        row "venus on virtio-vga-gl" present
    else
        row "venus on virtio-vga-gl" missing
    fi
else
    row "QEMU" missing "$qemu is not installed"
    row "QEMU D-Bus display" unknown "no QEMU"
    row "venus on virtio-vga-gl" unknown "no QEMU"
fi

: >"$work/err"
if [ -z "$ready" ] || [ -z "$node" ]; then
    row "QEMU start with the GPU" unknown "not tried: it needs QEMU and a usable render node"
else
    cpu=max
    [ "$accel" = kvm ] && cpu=host
    mem=1G
    # The GPU options are those of pkg/qemu; its test compares them. There is no
    # disk, so the guest stays in the firmware until the monitor quits it.
    status=0
    timeout -k 5 $((seconds + 30)) "$qemu" \
        -cpu "$cpu" -smp 1 -machine "q35,accel=$accel,memory-backend=mem" \
        -m "$mem" -object "memory-backend-memfd,id=mem,size=$mem,share=on" \
        -vga none -device virtio-vga-gl,blob=true,hostmem=4G,venus=true \
        -display dbus,p2p=yes,gl=on -nic none -qmp stdio \
        >"$work/qmp" 2>"$work/err" < <(
            echo '{"execute":"qmp_capabilities"}'
            sleep "$seconds"
            echo '{"execute":"quit"}'
        ) || status=$?
    detail="accel=$accel, guest memory $mem, exit status $status"
    if [ "$status" = 0 ] && grep -q host-qmp-quit "$work/qmp"; then
        row "QEMU start with the GPU" present "$detail"
    else
        row "QEMU start with the GPU" missing "$detail"
    fi
fi

{
    echo "## GPU probe for local 3D VMs"
    echo
    echo "Package install: $install_note."
    echo
    echo "| Prerequisite | State | Detail |"
    echo "|---|---|---|"
    cat "$work/rows"
    if [ -s "$work/err" ]; then
        printf '\n### QEMU error output\n\n```\n'
        tail -n 50 "$work/err"
        printf '```\n'
    fi
} >"$report"
cat "$report"

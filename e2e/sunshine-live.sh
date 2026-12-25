#!/bin/bash
# Real Sunshine and real Moonlight, in a throwaway Fedora container
# (.github/workflows/sunshine-live.yml). Run as root. It expects:
#
#   /live/corral-sunshine  the plugin
#   /live/sunshine.test    pkg/sunshine's tests, built with `go test -c`
#   /logs                  an empty folder for the logs of both programs
#
# The test is TestLive in pkg/sunshine/live_test.go.
set -euo pipefail

MOONLIGHT_VERSION=6.2.0
MOONLIGHT_SHA256=787b0dcbd42ae90620e76fb8d77d7c441ba6473a91c2d7fc3a0fc2466f992437

# The logs are for the runner's user too.
trap 'chmod -R a+rX /logs' EXIT

# Sunshine from the COPR that `corral sunshine setup` uses; dnf checks the
# signature. The rest is a virtual display and what Moonlight's AppImage takes
# from the system.
dnf -y install dnf5-plugins
dnf -y copr enable lizardbyte/stable
dnf -y install Sunshine xorg-x11-server-Xvfb util-linux \
	libX11 libX11-xcb libxcb libICE libSM libdrm libglvnd-egl libglvnd-glx libglvnd-opengl \
	mesa-libEGL mesa-libGL mesa-dri-drivers libva fontconfig freetype harfbuzz libxml2 libuuid
rpm -q Sunshine

mkdir /opt/moonlight
cd /opt/moonlight
curl -fsSL --retry 3 -o moonlight.AppImage \
	"https://github.com/moonlight-stream/moonlight-qt/releases/download/v${MOONLIGHT_VERSION}/Moonlight-${MOONLIGHT_VERSION}-x86_64.AppImage"
echo "${MOONLIGHT_SHA256}  moonlight.AppImage" | sha256sum -c -
chmod +x moonlight.AppImage
# A container has no FUSE to mount it with.
./moonlight.AppImage --appimage-extract >/dev/null
chmod -R a+rX /opt/moonlight
# Say which library is missing: Moonlight's own error would look like "not paired".
if LD_LIBRARY_PATH=squashfs-root/usr/lib ldd squashfs-root/usr/bin/moonlight \
	squashfs-root/usr/plugins/platforms/libqxcb.so | grep "not found"; then
	exit 1
fi

# `setup` refuses root, and root could write a read-only file.
useradd --create-home tester
chown tester /logs
install -d -m 1777 /tmp/.X11-unix
status=0
# shellcheck disable=SC2016 # the user's shell expands these
runuser -u tester -- env HOME=/home/tester XDG_CONFIG_HOME=/home/tester/.config DISPLAY=:99 \
	CORRAL_SUNSHINE_LIVE=/live/corral-sunshine \
	CORRAL_SUNSHINE_LIVE_MOONLIGHT=/opt/moonlight/squashfs-root/AppRun \
	CORRAL_SUNSHINE_LIVE_LOGS=/logs \
	sh -c '
		mkdir -p "$XDG_CONFIG_HOME"
		cd "$HOME"
		Xvfb "$DISPLAY" -screen 0 1280x720x24 >/logs/xvfb.log 2>&1 &
		for _ in $(seq 30); do [ -S /tmp/.X11-unix/X99 ] && break; sleep 1; done
		/live/sunshine.test -test.v -test.timeout 10m -test.run "^TestLive\$"
	' || status=$?

if [ "$status" != 0 ]; then
	rpm -q Sunshine
	# The password is in neither log.
	for log in /logs/*.log; do
		echo "::group::$log"
		tail -n 150 "$log" | cut -c1-300
		echo "::endgroup::"
	done
fi
exit "$status"

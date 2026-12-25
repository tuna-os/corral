#!/bin/bash
# Unpacks a pinned Moonlight into /opt/moonlight, with what it takes from the
# system, in a throwaway Fedora container. Run as root. The program is
# /opt/moonlight/squashfs-root/AppRun. sunshine-live.sh and sunshine-vm.sh use it.
set -euo pipefail

MOONLIGHT_VERSION=6.2.0
MOONLIGHT_SHA256=787b0dcbd42ae90620e76fb8d77d7c441ba6473a91c2d7fc3a0fc2466f992437

# A virtual display, and what the AppImage does not bring.
dnf -y install xorg-x11-server-Xvfb \
	libX11 libX11-xcb libxcb libICE libSM libdrm libglvnd-egl libglvnd-glx libglvnd-opengl \
	mesa-libEGL mesa-libGL mesa-dri-drivers libva fontconfig freetype harfbuzz libxml2 libuuid libgpg-error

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

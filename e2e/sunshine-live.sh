#!/bin/bash
# Real Sunshine and real Moonlight, in a throwaway Fedora container
# (.github/workflows/sunshine-live.yml). Run as root. It expects:
#
#   /live/corral-sunshine  the plugin
#   /live/sunshine.test    pkg/sunshine's tests, built with `go test -c`
#   /logs                  an empty folder for the logs of both programs
#   /sunshine-moonlight.sh the installer of Moonlight
#
# The test is TestLive in pkg/sunshine/live_test.go.
#
# CORRAL_SUNSHINE_LIVE_ENCODER, when set, is Sunshine's encoder instead of
# software (.github/workflows/sunshine-gpu.yml, with --device /dev/dri). For
# vaapi the script also installs VA-API, with the H.264 driver of RPM Fusion.
set -euo pipefail

# The logs are for the runner's user too.
trap 'chmod -R a+rX /logs' EXIT

# Sunshine from the COPR that `corral sunshine setup` uses; dnf checks the
# signature.
dnf -y install dnf5-plugins
dnf -y copr enable lizardbyte/stable
dnf -y install Sunshine util-linux
rpm -q Sunshine
bash /sunshine-moonlight.sh

encoder=${CORRAL_SUNSHINE_LIVE_ENCODER:-}
live_env=()
if [ -n "$encoder" ]; then
	live_env+=("CORRAL_SUNSHINE_LIVE_ENCODER=$encoder")
fi
if [ "$encoder" = vaapi ]; then
	# Fedora's mesa-va-drivers has no H.264 encoder (patents). The build that
	# has it is mesa-va-drivers-freeworld in RPM Fusion free. The key comes
	# from Fedora's distribution-gpg-keys package and is imported first. dnf
	# does not check a package given as a URL unless localpkg_gpgcheck is on
	# (its default is off), so the release package is installed with it on.
	# The repository files in that package then name keys that were checked.
	fedora=$(rpm -E %fedora)
	dnf -y install libva libva-utils distribution-gpg-keys
	rpmkeys --import "/usr/share/distribution-gpg-keys/rpmfusion/RPM-GPG-KEY-rpmfusion-free-fedora-$fedora"
	dnf -y install --setopt=localpkg_gpgcheck=1 "https://mirrors.rpmfusion.org/free/fedora/rpmfusion-free-release-$fedora.noarch.rpm"
	dnf -y install --allowerasing mesa-va-drivers-freeworld
	if ! rpm -q mesa-va-drivers-freeworld; then
		echo "::error::mesa-va-drivers-freeworld is not installed, so VA-API has no H.264 encoder"
		exit 1
	fi
fi

# `setup` refuses root, and root could write a read-only file.
useradd --create-home tester
chown tester /logs
# A GPU that the container has: tester needs the group of its render nodes.
for node in /dev/dri/renderD*; do
	[ -c "$node" ] || continue
	gid=$(stat -c %g "$node")
	group=$(getent group "$gid" | cut -d: -f1 || true)
	if [ -z "$group" ]; then
		group=gpu$gid
		groupadd -g "$gid" "$group"
	fi
	usermod -aG "$group" tester
done
install -d -m 1777 /tmp/.X11-unix
status=0
# shellcheck disable=SC2016 # the user's shell expands these
runuser -u tester -- env HOME=/home/tester XDG_CONFIG_HOME=/home/tester/.config DISPLAY=:99 \
	CORRAL_SUNSHINE_LIVE=/live/corral-sunshine \
	CORRAL_SUNSHINE_LIVE_MOONLIGHT=/opt/moonlight/squashfs-root/AppRun \
	CORRAL_SUNSHINE_LIVE_LOGS=/logs "${live_env[@]}" \
	sh -c '
		mkdir -p "$XDG_CONFIG_HOME"
		cd "$HOME"
		# What VA-API offers each render node, as tester, for the log; the
		# test says whether Sunshine used it. Only a diagnostic: it never fails.
		if [ "$CORRAL_SUNSHINE_LIVE_ENCODER" = vaapi ]; then
			for node in /dev/dri/renderD*; do
				[ -c "$node" ] || continue
				echo "== vainfo --display drm --device $node"
				vainfo --display drm --device "$node" || echo "vainfo exited with status $?"
			done >/logs/vainfo.log 2>&1
		fi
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

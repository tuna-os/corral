#!/usr/bin/env bash
# Builds the Flatpak, and a file to install it from:
#
#   desktop/gnome/flatpak/build.sh [version]
#   flatpak install --user desktop/gnome/flatpak/corral.flatpak
#
# Needs flatpak-builder, Go, rustup and the Flathub remote.
set -euo pipefail

cd "$(dirname "$0")"
here=$PWD
root=$(git rev-parse --show-toplevel)
version=${1:-dev}
id=io.github.tuna_os.Corral

# The build has no network, so everything that it needs goes in stage/.
rm -rf stage
mkdir stage
git -C "$root" ls-files -z --cached --others --exclude-standard -- desktop LICENSE |
  tar -C "$root" --null --files-from=- -cf - | tar -C stage -xf -
(cd "$root" && CGO_ENABLED=0 go build -trimpath \
  -ldflags="-s -w -X github.com/tuna-os/corral/cmd.version=$version" -o "$here/stage/corral" .)
mkdir -p stage/.cargo
# Run where rust-toolchain.toml applies. The paths that it prints are relative
# to stage/, because the build is at another place.
(cd "$root/desktop/gnome" && cargo vendor --locked --versioned-dirs "$here/stage/vendor") |
  sed "s#$here/stage/vendor#vendor#" >stage/.cargo/config.toml

flatpak-builder --user --install-deps-from=flathub --force-clean --ccache \
  --default-branch=stable --repo=repo build "$id.yml"
flatpak build-bundle repo corral.flatpak "$id" stable \
  --runtime-repo=https://dl.flathub.org/repo/flathub.flatpakrepo

package bootc

import (
	_ "embed" // for the guest's program

	"github.com/tuna-os/corral/pkg/davshare"
)

// sharedFolderScript is the guest's end of pkg/davshare, in Python 3 with its
// standard library only. It takes the place of spice-webdavd.
//
//go:embed sharedfolder.py
var sharedFolderScript string

// sharedFolderSetup is sh for a desktop that is built. Without spice-webdavd the
// guest cannot open what Corral shares with it, and not every distribution has
// the package: AlmaLinux 10 does not, nor EPEL 10. Such a desktop gets Corral's
// own program, which starts when the VM has the port.
var sharedFolderSetup = `if ! PATH="$PATH:/usr/sbin" command -v spice-webdavd >/dev/null 2>&1; then
  if command -v python3 >/dev/null 2>&1; then
    mkdir -p /etc/corral /etc/systemd/system /etc/udev/rules.d
    cat >/etc/corral/shared-folder.py <<'CORRAL_EOF'
` + sharedFolderScript + `CORRAL_EOF
    cat >/etc/systemd/system/corral-shared-folder.service <<'CORRAL_EOF'
` + sharedFolderUnit + `CORRAL_EOF
    cat >/etc/udev/rules.d/90-corral-shared-folder.rules <<'CORRAL_EOF'
SUBSYSTEM=="virtio-ports", ATTR{name}=="` + davshare.Port + `", TAG+="systemd", ENV{SYSTEMD_WANTS}="corral-shared-folder.service"
CORRAL_EOF
  else
    echo "` + buildNote + `this image has no spice-webdavd and no python3, so a shared folder and a printer do not work in this desktop"
  fi
fi
`

const sharedFolderUnit = `[Unit]
Description=Open the shared folder or printer of the person's computer
Documentation=https://github.com/tuna-os/corral/blob/main/docs/vdi.md

[Service]
ExecStart=/usr/bin/env python3 -I /etc/corral/shared-folder.py
Restart=on-failure
RestartSec=2
CapabilityBoundingSet=
NoNewPrivileges=yes
ProtectHome=yes
ProtectSystem=strict
PrivateTmp=yes
RestrictAddressFamilies=AF_INET AF_UNIX
`

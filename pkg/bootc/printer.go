package bootc

import (
	_ "embed" // for the guest's program

	"github.com/tuna-os/corral/pkg/davshare"
)

// printerScript adds the printer of pkg/ippshare to the CUPS of the guest, in
// Python 3 with its standard library only.
//
//go:embed printer.py
var printerScript string

// printerSetup is sh for a desktop that is built. It gets the program that adds
// a shared printer, whether spice-webdavd or Corral's own program carries it.
// The rule comes after the one of the shared folder, which sets what the port
// wants, and adds to it.
var printerSetup = `if command -v python3 >/dev/null 2>&1 && PATH="$PATH:/usr/sbin" command -v lpadmin >/dev/null 2>&1 &&
  PATH="$PATH:/usr/sbin" command -v lpstat >/dev/null 2>&1; then
  mkdir -p /etc/corral /etc/systemd/system /etc/udev/rules.d
  cat >/etc/corral/printer.py <<'CORRAL_EOF'
` + printerScript + `CORRAL_EOF
  cat >/etc/systemd/system/corral-printer.service <<'CORRAL_EOF'
` + printerUnit + `CORRAL_EOF
  cat >/etc/systemd/system/corral-printer-local.service <<'CORRAL_EOF'
` + localPrinterUnit + `CORRAL_EOF
  mkdir -p /etc/systemd/system/multi-user.target.wants
  ln -sfn ../corral-printer-local.service /etc/systemd/system/multi-user.target.wants/corral-printer-local.service
  cat >/etc/udev/rules.d/91-corral-printer.rules <<'CORRAL_EOF'
SUBSYSTEM=="virtio-ports", ATTR{name}=="` + davshare.Port + `", TAG+="systemd", ENV{SYSTEMD_WANTS}+="corral-printer.service"
CORRAL_EOF
else
  echo "` + buildNote + `this image has no python3 or no CUPS (lpadmin, lpstat), so this desktop does not add a shared printer by itself"
fi
`

// After cups, so that the queue can still be removed when the guest stops.
const printerUnit = `[Unit]
Description=Add the printer of the person's computer
Documentation=https://github.com/tuna-os/corral/blob/main/docs/vdi.md
After=cups.socket cups.service

[Service]
ExecStart=/usr/bin/env python3 -I /etc/corral/printer.py
Restart=on-failure
RestartSec=5
KillMode=mixed
CapabilityBoundingSet=
NoNewPrivileges=yes
ProtectHome=yes
ProtectSystem=strict
PrivateTmp=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
`

const localPrinterUnit = `[Unit]
Description=Add the default printer of the person's computer
Documentation=https://github.com/tuna-os/corral/blob/main/docs/vdi.md
Wants=network-online.target
After=network-online.target cups.socket cups.service

[Service]
ExecStart=/usr/bin/env python3 -I /etc/corral/printer.py --local
Restart=on-failure
RestartSec=5
KillMode=mixed
CapabilityBoundingSet=
NoNewPrivileges=yes
ProtectHome=yes
ProtectSystem=strict
PrivateTmp=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK

[Install]
WantedBy=multi-user.target
`

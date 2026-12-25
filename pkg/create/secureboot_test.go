package create

import (
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/lima"
	"github.com/tuna-os/corral/pkg/types"
)

func TestCreateSecureBootReachesQEMU(t *testing.T) {
	isolateConfig(t)
	service := NewService(nil, nil)
	var got types.CreateOpts
	service.QEMUCreate = func(opts types.CreateOpts) error { got = opts; return nil }
	if err := service.Execute("guest", Options{Firmware: "uefi", SecureBoot: true}); err != nil {
		t.Fatal(err)
	}
	if !got.SecureBoot || !got.UEFI {
		t.Fatalf("QEMU options = %+v", got)
	}
}

func TestCreateSecureBootRefusedElsewhere(t *testing.T) {
	for name, opts := range map[string]Options{
		"kubevirt": {Kubevirt: true, KubevirtExplicit: true},
		"incus":    {Incus: true},
		"libvirt":  {Backend: "libvirt"},
		"proxmox":  {Backend: "proxmox"},
		"bootc":    {Values: lima.Values{Bootc: "image"}},
	} {
		t.Run(name, func(t *testing.T) {
			isolateConfig(t)
			opts.SecureBoot, opts.Firmware = true, "uefi"
			err := NewService(nil, nil).Execute("guest", opts)
			if err == nil || !strings.Contains(err.Error(), "--secure-boot") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

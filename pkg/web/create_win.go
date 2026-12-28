package web

import (
	"fmt"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/types"
)

// createWindowsInContext runs the Windows guided-install flow synchronously:
// UEFI+TPM+Hyper-V tuned VM with the installer ISO + virtio-win drivers.
// Setup runs unattended by default (injected autounattend.xml, see
// pkg/kubevirt/autounattend.go) — no interactive install clicks needed;
// the generated Administrator password is saved to the registry the same
// way cloud-init VM passwords already are. The request can turn that off
// with "unattended": false, and can name an existing PVC that holds the
// installer ISO ("isoPvc") instead of a URL to import.
func createWindowsInContext(req createRequest, ns, context string) error {
	switch {
	case req.ISO != "" && req.ISOPVC != "":
		return badRequest(fmt.Errorf("iso and isoPvc are mutually exclusive"))
	case req.ISO == "" && req.ISOPVC == "":
		return badRequest(fmt.Errorf("a Windows installer ISO URL or an existing ISO PVC is required"))
	}
	unattended := req.Unattended == nil || *req.Unattended
	if err := refuseExistingVM(req, ns, context); err != nil {
		return err
	}
	done := taskBegin(req.user, "create windows", ns+"/"+req.Name)
	var password string
	var err error
	if req.ISOPVC != "" {
		password, err = kubevirt.CreateWindowsVMFromPVCInContext(req.Name, ns, req.ISOPVC, req.Disk, req.Mem, req.CPU, unattended, context)
	} else {
		password, err = kubevirt.CreateWindowsVMInContext(req.Name, ns, req.ISO, req.Disk, req.Mem, req.CPU, unattended, context)
	}
	if err == nil && password != "" {
		err = saveCreated(req.Name, ns, context, types.RegistryEntry{Username: "Administrator", Password: password})
	}
	done(err)
	return err
}

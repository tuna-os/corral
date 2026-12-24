package web

import (
	"fmt"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/types"
)

// createWindowsInContext runs the Windows guided-install flow synchronously:
// UEFI+TPM+Hyper-V tuned VM with the installer ISO + virtio-win drivers.
// Setup runs unattended (injected autounattend.xml, see
// pkg/kubevirt/autounattend.go) — no interactive install clicks needed;
// the generated Administrator password is saved to the registry the same
// way cloud-init VM passwords already are.
func createWindowsInContext(req createRequest, ns, context string) error {
	if req.ISO == "" {
		return badRequest(fmt.Errorf("a Windows installer ISO URL is required"))
	}
	if err := refuseExistingVM(req, ns, context); err != nil {
		return err
	}
	done := taskBegin(req.user, "create windows", ns+"/"+req.Name)
	password, err := kubevirt.CreateWindowsVMInContext(req.Name, ns, req.ISO, req.Disk, req.Mem, req.CPU, true, context)
	if err == nil {
		err = saveCreated(req.Name, ns, context, types.RegistryEntry{Username: "Administrator", Password: password})
	}
	done(err)
	return err
}

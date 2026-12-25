package move

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

// A move stops the source and exports its disk before the destination makes
// the VM. So the refusal of 3D graphics is part of the plan.
func TestPreflight_Refuses3DWithoutTheDBusDisplay(t *testing.T) {
	newStub(t)
	gpuWithoutDBus(t)
	src := Source{VM: types.VM{Name: "vm", Backend: "libvirt"}}
	for backend, refused := range map[string]bool{"qemu": true, "kubevirt": false} {
		plan := Preflight(src, Target{Backend: backend})
		got := false
		for _, r := range plan.Refusals {
			got = got || strings.Contains(r.Reason, "D-Bus")
		}
		if got != refused {
			t.Errorf("to %s: refusals %v", backend, plan.Refusals)
		}
	}
}

// gpuWithoutDBus asks for 3D graphics on a computer whose QEMU has no D-Bus
// display, and whose tools do nothing.
func gpuWithoutDBus(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	for _, name := range []string{"qemu-system-x86_64", "qemu-system-aarch64", "qemu-img"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CORRAL_QEMU_GPU", "1")
}

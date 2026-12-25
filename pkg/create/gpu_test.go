package create

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/qemu"
)

// A bootc build writes the disk long before qemu.Create runs, and removes the
// VM's folder when it fails. So the refusal of 3D graphics comes first.
func TestBootcLocal_Refuses3DBeforeItBuilds(t *testing.T) {
	bin := t.TempDir()
	// Nothing here may reach this computer's QEMU, sudo or podman.
	for _, name := range []string{"qemu-system-x86_64", "qemu-system-aarch64", "qemu-img", "truncate", "sudo"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("CORRAL_QEMU_GPU", "1")
	qemu.SetStateDirs(t.TempDir(), t.TempDir())
	t.Cleanup(func() { qemu.SetStateDirs("", "") })
	disk := filepath.Join(qemu.VMHome(), "vm", "disk.qcow2")
	if err := os.MkdirAll(filepath.Dir(disk), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disk, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := request{Options: Options{Force: true}, Service: &Service{}}.runLocalBootcCreate("vm")
	if err == nil || !strings.Contains(err.Error(), "D-Bus") {
		t.Errorf("err = %v, want the missing D-Bus display", err)
	}
	if got, readErr := os.ReadFile(disk); readErr != nil || string(got) != "old" {
		t.Errorf("the VM that was there is gone: %q, %v", got, readErr)
	}
}

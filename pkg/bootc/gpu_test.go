package bootc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

// The conversion of the disk takes long, so the refusal of 3D graphics comes
// first. A move to this computer uses the same import.
func TestQEMUImport_Refuses3DBeforeItConverts(t *testing.T) {
	gpuWithoutDBus(t)
	disk := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(disk, []byte("disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The fake qemu-img fails, so a conversion shows in the error.
	err := QEMUTarget{}.Import(types.InstanceRef{Backend: "qemu", Name: "vm"}, disk, CreateOpts{})
	if err == nil || !strings.Contains(err.Error(), "D-Bus") {
		t.Errorf("err = %v, want the missing D-Bus display", err)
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

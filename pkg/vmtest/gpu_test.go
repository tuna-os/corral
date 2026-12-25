package vmtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A run builds an image, and replaces the VM of its name, before it makes the
// new one. So the refusal of 3D graphics comes before all of that.
func TestPreflight_Refuses3DWithoutTheDBusDisplay(t *testing.T) {
	gpuWithoutDBus(t)
	if _, err := Preflight(&Spec{Name: "vm"}); err == nil || !strings.Contains(err.Error(), "D-Bus") {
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

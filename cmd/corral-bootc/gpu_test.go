//go:build bootc

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
)

// The build takes long, and the import deletes what it made when the VM is
// refused. So the refusal of 3D graphics comes first.
func TestBuildAndImport_Refuses3DBeforeItBuilds(t *testing.T) {
	gpuWithoutDBus(t)
	fb, ft := &fakeBuilder{}, &fakeTarget{}
	_, err := runBuildAndImport(t, fb, ft, false, config.ContextConfig{Name: "local", Backend: "qemu", Context: "local"},
		"quay.io/fedora/fedora-bootc:41", "ssh-ed25519 AAAAtest", "20G", nil, false)
	if err == nil || !strings.Contains(err.Error(), "D-Bus") {
		t.Errorf("err = %v, want the missing D-Bus display", err)
	}
	if fb.reqSeen.Image != "" {
		t.Error("the build ran")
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

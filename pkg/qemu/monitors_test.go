package qemu

import (
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

func TestASecondMonitorIsOnlyForAVMThatAskedForIt(t *testing.T) {
	for _, c := range []struct {
		arch     types.GuestArch
		gpu      bool
		one, two string
	}{
		{types.ArchAMD64, false, "-vga virtio", "-vga none -device virtio-vga,max_outputs=2"},
		{types.ArchARM64, false, "-device virtio-gpu-pci", "-device virtio-gpu-pci,max_outputs=2"},
		// A 3D VM stays as it is.
		{types.ArchAMD64, true, "-device virtio-vga-gl,", "-device virtio-vga-gl,"},
	} {
		opts := generateUnitOpts{Name: "vm", Arch: c.arch, Acceleration: "tcg", Mem: "2G", CPU: 1, GPU: c.gpu}
		plain := qemuArgs(opts)
		if got := strings.Join(plain, " "); !strings.Contains(got, c.one) || strings.Contains(got, "max_outputs") {
			t.Errorf("%s: one monitor: %s", c.arch, got)
		}
		opts.TwoMonitors = true
		two := qemuArgs(opts)
		if got := strings.Join(two, " "); !strings.Contains(got, c.two) || strings.Contains(got, "max_outputs") == c.gpu {
			t.Errorf("%s: two monitors: %s", c.arch, got)
		}
		if c.gpu && !slices.Equal(plain, two) {
			t.Errorf("%s: the 3D VM changed: %v", c.arch, two)
		}
		// The settings of a VM keep the card as it is.
		composed := strings.Join(composeArgs("/vm", launchCommand{Args: two}, Hardware{CPU: 1, Memory: "4G"}), " ")
		if !strings.Contains(composed, c.two) {
			t.Errorf("%s: composed: %s", c.arch, composed)
		}
	}
}

func TestTwoMonitorsComeFromTheEnvironment(t *testing.T) {
	for value, want := range map[string]bool{"": false, "1": false, "2": true, "3": false} {
		t.Setenv("CORRAL_QEMU_MONITORS", value)
		if got := twoMonitors(); got != want {
			t.Errorf("CORRAL_QEMU_MONITORS=%q: %v", value, got)
		}
	}
}

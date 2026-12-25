package qemu

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/tuna-os/corral/pkg/types"
)

// gpuEnabled reports whether a new VM gets 3D graphics: virtio-gpu with Venus,
// which is Vulkan on this computer's GPU (#922). It is a prototype: set
// CORRAL_QEMU_GPU=1 to have it.
//
// Such a VM has no VNC: QEMU does not start with it beside a display that uses
// OpenGL. So the dashboard and `corral vnc` have no graphical console for it.
// The GNOME app shows its Display console over the D-Bus display, on the same
// computer, and the guest's buffer on the GPU where its window can import it
// (not tried on a real GPU). SSH always works, and so does the serial terminal
// of a VM that has one (see serialConsoleEnabled).
func gpuEnabled() bool { return os.Getenv("CORRAL_QEMU_GPU") == "1" }

// CheckGPU says why a new VM cannot have the 3D graphics that were asked for,
// for a caller that does slow or destructive work before it calls Create.
func CheckGPU(arch types.GuestArch) error {
	if !gpuEnabled() {
		return nil
	}
	qemuPath, _, err := findQEMU(arch)
	if err != nil {
		return err
	}
	return checkGPUSupport(qemuPath)
}

// checkGPUSupport reports whether a QEMU has the D-Bus display, the only way
// for 3D graphics to reach a window.
func checkGPUSupport(qemuPath string) error {
	if !qemuOffers(qemuPath, "-display", "dbus") {
		return fmt.Errorf("3D graphics need a QEMU with the D-Bus display, and %s has none", qemuPath)
	}
	return nil
}

const (
	gpuVGA = "virtio-vga-gl"
	// The arm64 machine has no VGA.
	gpuPCI     = "virtio-gpu-gl-pci"
	gpuOptions = ",blob=true,hostmem=4G,venus=true"

	// The guest's memory as a file that the GPU's side can map.
	sharedMemory = "memory-backend-memfd,id=mem,size="
)

func sharedMemoryObject(size string) string { return sharedMemory + size + ",share=on" }

// hasGPU reports whether a command has the 3D card, so its display needs OpenGL.
func hasGPU(args []string) bool {
	return slices.ContainsFunc(args, func(a string) bool {
		return strings.HasPrefix(a, gpuVGA+",") || strings.HasPrefix(a, gpuPCI+",")
	})
}

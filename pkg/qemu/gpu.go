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
// Such a VM has no graphical console at all, in any client: not for the
// firmware, the boot loader or an installer either. QEMU does not start with
// VNC beside a display that uses OpenGL, and our apps offer a local VM's
// Display console only where it has VNC. SSH and the serial terminal
// (CORRAL_QEMU_SERIAL) are the ways in.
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

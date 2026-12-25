package qemu

import (
	"os"
	"slices"
	"strings"
)

// gpuEnabled reports whether a new VM gets 3D graphics: virtio-gpu with Venus,
// which is Vulkan on this computer's GPU (#922). It is a prototype: set
// CORRAL_QEMU_GPU=1 to have it. Such a VM has no VNC, because QEMU does not
// start with VNC beside a display that uses OpenGL.
func gpuEnabled() bool { return os.Getenv("CORRAL_QEMU_GPU") == "1" }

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

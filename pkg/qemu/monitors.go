package qemu

import "os"

// twoMonitors reports whether a new VM gets a second monitor (#921). It is a
// prototype: set CORRAL_QEMU_MONITORS=2 to have it. The GNOME app shows it in a
// window of its own. A 3D VM (see gpuEnabled) has one monitor.
func twoMonitors() bool { return os.Getenv("CORRAL_QEMU_MONITORS") == "2" }

// secondOutput is the property of a virtio card with two monitors.
const secondOutput = ",max_outputs=2"

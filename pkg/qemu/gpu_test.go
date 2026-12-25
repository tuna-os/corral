package qemu

import (
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

func TestA3DVMHasVenusAndAGLDisplay(t *testing.T) {
	stubSandbox(t, false)
	stubAudio(t, "pipewire")
	for arch, device := range map[types.GuestArch]string{types.ArchAMD64: "virtio-vga-gl", types.ArchARM64: "virtio-gpu-gl-pci"} {
		stubOffers(t, "-display dbus")
		base := qemuArgs(generateUnitOpts{Name: "vm", Arch: arch, Acceleration: "tcg", Mem: "2", CPU: 1, GPU: true})
		args := composeArgs("/vm", launchCommand{Args: base}, Hardware{CPU: 1, Memory: "4G"})
		got := strings.Join(args, " ") + " "
		for _, want := range []string{
			"-device " + device + ",blob=true,hostmem=4G,venus=true ",
			"-display dbus,p2p=yes,gl=on ",
			// The GPU reads the guest's memory, so it is shared, and all of it.
			"-m 4G ", "-object memory-backend-memfd,id=mem,size=4G,share=on ", ",memory-backend=mem ",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q is not in\n%s", arch, want, got)
			}
		}
		// QEMU does not start with VNC beside a display with OpenGL.
		for _, no := range []string{"-vnc", "-vga virtio", "-device virtio-gpu-pci"} {
			if strings.Contains(got, no) {
				t.Errorf("%s: %q is in\n%s", arch, no, got)
			}
		}
		// A VM with no settings of its own keeps OpenGL at the next start.
		if again := strings.Join(withDisplay(args, outletsFor("q")), " "); !strings.Contains(again, "-display dbus,p2p=yes,gl=on ") {
			t.Errorf("%s: the next start lost OpenGL: %s", arch, again)
		}
	}
}

func TestA3DVMHasNoVNCAddress(t *testing.T) {
	recordedVM(t, "vm")
	if err := updateMetadata("vm", map[string]any{"vnc_port": 5901, "gpu": true}); err != nil {
		t.Fatal(err)
	}
	if addr, err := VNCAddr("vm"); err == nil {
		t.Errorf("a VM without VNC has the address %s", addr)
	}
}

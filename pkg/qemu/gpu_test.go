package qemu

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

func TestA3DVMHasNoVNC(t *testing.T) {
	recordedVM(t, "vm")
	if err := updateMetadata("vm", map[string]any{"vnc_port": 5901, "gpu": true}); err != nil {
		t.Fatal(err)
	}
	if addr, err := VNCAddr("vm"); err == nil {
		t.Errorf("a VM without VNC has the address %s", addr)
	}
	if err := Viewer("vm"); err == nil {
		t.Error("a viewer opened for a VM without VNC")
	}
	vms, err := List()
	if err != nil || len(vms) != 1 {
		t.Fatalf("List: %v, %v", vms, err)
	}
	if vms[0].VNC != "" || vms[0].Capabilities.VNC {
		t.Errorf("the list offers VNC %q, %v", vms[0].VNC, vms[0].Capabilities.VNC)
	}
}

func TestStart_PrintsNoVNCAddressForA3DVM(t *testing.T) {
	for gpu, want := range map[bool]bool{false: true, true: false} {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr := os.Stderr
		os.Stderr = write
		err = startWithUnit(t, "active", func(string) {
			meta := `{"name":"vm","vnc_port":5901,"tailscale_ip":"127.0.0.1","gpu":` + strconv.FormatBool(gpu) + `}`
			if err := os.WriteFile(filepath.Join(VMHome(), "vm", "metadata.json"), []byte(meta), 0o600); err != nil {
				t.Error(err)
			}
		})
		os.Stderr = stderr
		if err := errors.Join(err, write.Close()); err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(read)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(out), "vnc://"); got != want {
			t.Errorf("gpu=%v: %s", gpu, out)
		}
	}
}

// fakeHost is a computer whose QEMU does nothing and whose qemu-img writes
// "new" over the disk that it is told to make.
func fakeHost(t *testing.T) {
	t.Helper()
	bin, home := t.TempDir(), t.TempDir()
	for name, script := range map[string]string{
		"qemu-system-x86_64": "",
		"qemu-img": `case $1 in
info) echo '{"format":"qcow2"}' ;;
create) echo new > "$4" ;;
convert) echo new > "$7" ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	SetSystemctl(func(...string) ([]byte, error) { return nil, nil })
	t.Cleanup(func() { SetSystemctl(nil) })
}

func TestClone_KeepsTheSourcesGraphics(t *testing.T) {
	for _, gpu := range []bool{true, false} {
		fakeHost(t)
		stubOffers(t, "-display dbus")
		t.Setenv("CORRAL_QEMU_GPU", map[bool]string{true: "1"}[gpu])
		if err := Create(types.CreateOpts{Name: "source", Arch: types.ArchAMD64}); err != nil {
			t.Fatal(err)
		}
		// The process that clones can have the other setting.
		t.Setenv("CORRAL_QEMU_GPU", map[bool]string{false: "1"}[gpu])
		if err := Clone("source", "copy"); err != nil {
			t.Fatal(err)
		}
		meta, err := readMetadata("copy")
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := readLaunchCommand("copy")
		if err != nil {
			t.Fatal(err)
		}
		if meta.GPU != gpu || hasGPU(cmd.Args) != gpu || slices.Contains(cmd.Args, "-vnc") == gpu {
			t.Errorf("source gpu=%v, the clone has gpu=%v: %v", gpu, meta.GPU, cmd.Args)
		}
	}
}

func TestCreate_Refuses3DBeforeItWrites(t *testing.T) {
	fakeHost(t)
	stubOffers(t)
	t.Setenv("CORRAL_QEMU_GPU", "1")
	opts := types.CreateOpts{Name: "vm", Arch: types.ArchAMD64}
	if err := Create(opts); err == nil {
		t.Fatal("made a 3D VM without the D-Bus display")
	}
	if Exists("vm") {
		t.Error("half a VM keeps the name")
	}

	dir := filepath.Join(VMHome(), "vm")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(dir, "disk.qcow2")
	if err := os.WriteFile(disk, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts.Force = true
	if err := Create(opts); err == nil {
		t.Fatal("made a 3D VM without the D-Bus display")
	}
	if got, err := os.ReadFile(disk); err != nil || string(got) != "old" {
		t.Errorf("the disk was written: %q, %v", got, err)
	}
}

// A VM whose settings were changed once starts from the base in hardware.json.
// create --force must not leave the old command there.
func TestCreateForce_ReplacesTheBaseOfTheSettings(t *testing.T) {
	for _, gpu := range []bool{true, false} {
		fakeHost(t)
		stubOffers(t, "-display dbus")
		t.Setenv("CORRAL_QEMU_GPU", map[bool]string{false: "1"}[gpu])
		opts := types.CreateOpts{Name: "vm", Arch: types.ArchAMD64}
		if err := Create(opts); err != nil {
			t.Fatal(err)
		}
		hw, _, err := GetHardware("vm")
		if err != nil {
			t.Fatal(err)
		}
		hw.Forwards = []Forward{{Protocol: "tcp", Host: 18080, Guest: 80}}
		if err := SetHardware("vm", hw); err != nil {
			t.Fatal(err)
		}

		t.Setenv("CORRAL_QEMU_GPU", map[bool]string{true: "1"}[gpu])
		opts.Force, opts.CPU, opts.Mem = true, 3, "8G"
		if err := Create(opts); err != nil {
			t.Fatal(err)
		}
		if err := applyHardware("vm"); err != nil {
			t.Fatal(err)
		}
		meta, err := readMetadata("vm")
		if err != nil {
			t.Fatal(err)
		}
		cmd, err := readLaunchCommand("vm")
		if err != nil {
			t.Fatal(err)
		}
		if meta.GPU != gpu || hasGPU(cmd.Args) != gpu || slices.Contains(cmd.Args, "-vnc") == gpu {
			t.Errorf("recreated with gpu=%v: metadata says %v, and it runs %v", gpu, meta.GPU, cmd.Args)
		}
		got := strings.Join(cmd.Args, " ")
		if meta.CPU != 3 || meta.Memory != "8G" || !strings.Contains(got, "-smp 3 ") || !strings.Contains(got, "-m 8G ") {
			t.Errorf("gpu=%v: the new size is lost: %d, %s, %s", gpu, meta.CPU, meta.Memory, got)
		}
		if !strings.Contains(got, "hostfwd=tcp:127.0.0.1:18080-:80") {
			t.Errorf("gpu=%v: the port forward is lost: %s", gpu, got)
		}
	}
}

func TestList_SaysWhichVMHasOnlyTheDirectDisplay(t *testing.T) {
	for _, gpu := range []bool{true, false} {
		fakeHost(t)
		stubOffers(t, "-display dbus")
		t.Setenv("CORRAL_QEMU_GPU", map[bool]string{true: "1"}[gpu])
		if err := Create(types.CreateOpts{Name: "vm", Arch: types.ArchAMD64}); err != nil {
			t.Fatal(err)
		}
		vms, err := List()
		if err != nil || len(vms) != 1 {
			t.Fatal(vms, err)
		}
		vm := vms[0]
		if vm.DirectDisplay != gpu || vm.Capabilities.VNC == gpu || (vm.VNC == "") != gpu {
			t.Errorf("gpu=%v: direct display %v, VNC %v %q", gpu, vm.DirectDisplay, vm.Capabilities.VNC, vm.VNC)
		}
	}
}

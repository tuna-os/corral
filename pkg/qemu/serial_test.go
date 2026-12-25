package qemu

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

func TestQEMUArgsSerialSocketKeepsTheLog(t *testing.T) {
	args := strings.Join(qemuArgs(generateUnitOpts{
		Name: "vm", Mem: "1G", SerialLog: "/v/serial.log", SerialSocket: "/v/serial.sock",
	}), " ")
	want := "-chardev socket,id=serial0,path=/v/serial.sock,server=on,wait=off,logfile=/v/serial.log,logappend=on -serial chardev:serial0"
	if !strings.Contains(args, want) {
		t.Errorf("args = %s\nwant %s", args, want)
	}
}

func TestQEMUArgsSerialWithoutASocketIsOnlyALog(t *testing.T) {
	args := strings.Join(qemuArgs(generateUnitOpts{Name: "vm", Mem: "1G", SerialLog: "/v/serial.log"}), " ")
	if !strings.Contains(args, "-chardev file,id=serial0,path=/v/serial.log,append=on") {
		t.Errorf("args = %s", args)
	}
}

// shortHome points the backend at a folder with a short path: a Unix socket
// path has a limit, and t.TempDir() can be past it.
func shortHome(t *testing.T) {
	t.Helper()
	fakeHost(t)
	home, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
}

// checkSerial says whether the VM has a serial port that can be typed into, or
// only a log of it, in both its command and its metadata.
func checkSerial(t *testing.T, name string, console bool) {
	t.Helper()
	cmd, err := readLaunchCommand(name)
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(VMHome(), name, "serial.log")
	want := "file,id=serial0,path=" + log + ",append=on"
	if console {
		want = "socket,id=serial0,path=" + serialSocketPath(name) + ",server=on,wait=off,logfile=" + log + ",logappend=on"
	}
	if !slices.Contains(cmd.Args, want) {
		t.Errorf("%s: args = %q, want %q", name, cmd.Args, want)
	}
	meta, err := readMetadata(name)
	if err != nil {
		t.Fatal(err)
	}
	if meta.SerialConsole != console {
		t.Errorf("%s: serial_console = %v, want %v", name, meta.SerialConsole, console)
	}
}

func TestCreateSerialConsole(t *testing.T) {
	for env, console := range map[string]bool{"": true, "1": true, "0": false} {
		t.Run("CORRAL_QEMU_SERIAL="+env, func(t *testing.T) {
			shortHome(t)
			t.Setenv("CORRAL_QEMU_SERIAL", env)
			if err := Create(types.CreateOpts{Name: "vm", Arch: types.ArchAMD64}); err != nil {
				t.Fatal(err)
			}
			checkSerial(t, "vm", console)
		})
	}
}

// longName is a VM name with which serial.sock has a path of n bytes.
func longName(n int) string {
	return strings.Repeat("v", n-len(serialSocketPath("x"))+1)
}

// A VM whose socket path is too long for a Unix socket has only the log, and
// still starts.
func TestCreateSerialConsoleSocketPathLimit(t *testing.T) {
	for length, console := range map[int]bool{maxSocketPath - 1: true, maxSocketPath: false} {
		shortHome(t)
		t.Setenv("CORRAL_QEMU_SERIAL", "")
		name := longName(length)
		if err := Create(types.CreateOpts{Name: name, Arch: types.ArchAMD64}); err != nil {
			t.Fatal(err)
		}
		checkSerial(t, name, console)
	}
}

func TestRenameToALongNameKeepsOnlyTheSerialLog(t *testing.T) {
	for _, changed := range []bool{false, true} {
		shortHome(t)
		t.Setenv("CORRAL_QEMU_SERIAL", "")
		if err := Create(types.CreateOpts{Name: "vm", Arch: types.ArchAMD64}); err != nil {
			t.Fatal(err)
		}
		if changed {
			hw, _, err := GetHardware("vm")
			if err != nil {
				t.Fatal(err)
			}
			if err := SetHardware("vm", hw); err != nil {
				t.Fatal(err)
			}
		}
		name := longName(maxSocketPath)
		if err := Rename("vm", name); err != nil {
			t.Fatal(err)
		}
		checkSerial(t, name, false)
		// The next start makes the command from the saved settings.
		if err := applyHardware(name); err != nil {
			t.Fatal(err)
		}
		checkSerial(t, name, false)
	}
}

func TestNoTerminalWhileAVMIsMade(t *testing.T) {
	recordedVM(t, "vm")
	if err := updateMetadata("vm", map[string]any{"status": "Creating"}); err != nil {
		t.Fatal(err)
	}
	vms, err := List()
	if err != nil || len(vms) != 1 {
		t.Fatalf("List: %v, %v", vms, err)
	}
	vms[0].SetIdentity()
	if vms[0].Capabilities.TTY {
		t.Error("a VM that is still being made offers a terminal")
	}
}

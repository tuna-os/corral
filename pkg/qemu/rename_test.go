package qemu

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/testenv"
	"github.com/tuna-os/corral/pkg/types"
)

func TestRename(t *testing.T) {
	dir := recordedVM(t, "old", "-name", "old", "-drive", "file=DIR/disk.qcow2,if=virtio", "-serial", "file:/srv/older/x")
	fixed := strings.ReplaceAll(string(must(os.ReadFile(filepath.Join(dir, commandFile)))), "DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, commandFile), []byte(fixed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SetHardware("old", Hardware{CPU: 3, Memory: "2G"}); err != nil {
		t.Fatal(err)
	}
	taken := filepath.Join(VMHome(), "taken")
	if err := os.MkdirAll(taken, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"taken", "../x", "", "old"} {
		if err := Rename("old", bad); err == nil {
			t.Errorf("Rename to %q worked", bad)
		}
	}
	if err := Rename("old", "new"); err != nil {
		t.Fatal(err)
	}
	if Exists("old") || !Exists("new") {
		t.Error("the folder did not move")
	}
	to := filepath.Join(VMHome(), "new")
	for _, f := range []string{commandFile, hardwareFile} {
		data := string(must(os.ReadFile(filepath.Join(to, f))))
		if !strings.Contains(data, to+"/disk.qcow2") || strings.Contains(data, `"old"`) || !strings.Contains(data, "/srv/older/x") {
			t.Errorf("%s = %s", f, data)
		}
	}
	hw, _, err := GetHardware("new")
	if err != nil || hw.CPU != 3 {
		t.Errorf("hardware = %+v, %v", hw, err)
	}
	vms, err := List()
	if err != nil || len(vms) != 1 || vms[0].Name != "new" {
		t.Errorf("list = %+v, %v", vms, err)
	}
}

func TestRename_AFailureLeavesTheVMAsItWas(t *testing.T) {
	dir := recordedVM(t, "old", "-name", "old")
	before := must(os.ReadFile(filepath.Join(dir, commandFile)))
	// A file is in the way of the folder for the units.
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	SetStateDirs(VMHome(), blocked)
	if err := Rename("old", "new"); err == nil {
		t.Fatal("it worked without a unit")
	}
	after, err := os.ReadFile(filepath.Join(dir, commandFile))
	if err != nil || string(after) != string(before) || Exists("new") {
		t.Errorf("command = %s, %v", after, err)
	}
}

func TestComposeArgs_BootDisc(t *testing.T) {
	stubAudio(t, "")
	args := strings.Join(composeArgs("/vm", launchCommand{Args: x86Base}, Hardware{ISO: "/a,b.iso", BootDisc: true}), " ")
	if !strings.Contains(args, "file=/a,,b.iso,if=none,id=cdrom,") || !strings.Contains(args, "ide-cd,drive=cdrom,bootindex=0") ||
		strings.Contains(args, "order=") || strings.Contains(args, "-cdrom") {
		t.Error(args)
	}
}

// TestRename_RealVM starts a renamed VM from its disc.
func TestRename_RealVM(t *testing.T) {
	for _, tool := range []string{"qemu-system-x86_64", "qemu-img"} {
		if _, err := exec.LookPath(tool); err != nil {
			testenv.Skip(t, tool, err.Error())
		}
	}
	stubAudio(t, "")
	stubSandbox(t, false)
	if err := os.RemoveAll(directVM(t, "before")); err != nil {
		t.Fatal(err)
	}
	disc := filepath.Join(t.TempDir(), "disc.iso")
	if err := os.WriteFile(disc, make([]byte, 1<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Create(types.CreateOpts{Name: "before", Mem: "128M", CPU: 1, Disk: "1G", Arch: types.ArchAMD64, Loopback: true}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := Delete("after"); err != nil {
			t.Error(err)
		}
	})
	if err := SetHardware("before", Hardware{CPU: 1, Memory: "128M", ISO: disc, BootDisc: true}); err != nil {
		t.Fatal(err)
	}
	if err := Rename("before", "after"); err != nil {
		t.Fatal(err)
	}
	if err := Start("after"); err != nil {
		t.Fatal(err)
	}
	if err := Rename("after", "again"); err == nil {
		t.Error("a running VM got another name")
	}
	if _, pending, err := GetHardware("after"); err != nil || pending {
		t.Errorf("pending = %v, %v", pending, err)
	}
	if err := SetHardware("after", Hardware{CPU: 1, Memory: "128M", BootDisc: true}); err != nil {
		t.Errorf("ejecting the disc: %v", err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

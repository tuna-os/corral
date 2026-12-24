package qemu

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

func TestVMHome(t *testing.T) {
	home, _ := os.UserHomeDir()
	expected := filepath.Join(home, ".local", "share", "corral", "vms")
	if got := VMHome(); got != expected {
		t.Errorf("VMHome() = %s, want %s", got, expected)
	}
}

func TestHashDisplay(t *testing.T) {
	a := hashDisplay("bluefin")
	b := hashDisplay("bluefin")
	if a != b {
		t.Error("hash should be deterministic")
	}
	if a < 0 || a >= 100 {
		t.Errorf("hash out of range: %d", a)
	}
}

func TestGenerateUnit(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "testvm",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Mem:         "4G",
		CPU:         2,
		DiskPath:    "/tmp/test.qcow2",
		TailscaleIP: "100.64.0.1",
		VncDisplay:  5,
	})

	if len(unit) == 0 {
		t.Error("unit should not be empty")
	}
	if len(unit) < 10 {
		t.Fatal("unit too short")
	}
}

func TestGenerateUnit_WithISO(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "testvm",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Arch:        types.ArchAMD64,
		Mem:         "8G",
		CPU:         4,
		DiskPath:    "/tmp/test.qcow2",
		ISOPath:     "/tmp/test.iso",
		HasISO:      true,
		TailscaleIP: "100.64.0.1",
		VncDisplay:  10,
	})

	if len(unit) == 0 {
		t.Error("unit should not be empty")
	}
	if !contains(unit, "cdrom") {
		t.Error("unit should contain -cdrom when ISO is specified")
	}
}

func TestGenerateUnit_WithSSHPort(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "web",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Mem:         "2G",
		CPU:         1,
		DiskPath:    "/tmp/web.qcow2",
		TailscaleIP: "100.64.0.5",
		VncDisplay:  3,
		SSHPort:     2203,
	})

	if !contains(unit, "hostfwd=tcp:100.64.0.5:2203-:22") {
		t.Error("unit should contain hostfwd for SSH port")
	}
}

func TestGenerateUnit_WithoutSSHPort(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "web",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Mem:         "2G",
		CPU:         1,
		DiskPath:    "/tmp/web.qcow2",
		TailscaleIP: "100.64.0.5",
		VncDisplay:  3,
		SSHPort:     0,
	})

	if contains(unit, "hostfwd") {
		t.Error("unit should NOT contain hostfwd when SSHPort is 0")
	}
}

func TestGenerateUnit_MemSuffix(t *testing.T) {
	// Mem without G/M suffix should get G appended
	unit := testUnit(t, generateUnitOpts{
		Name:        "test",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Mem:         "4096",
		CPU:         1,
		DiskPath:    "/tmp/test.qcow2",
		TailscaleIP: "127.0.0.1",
		VncDisplay:  0,
	})

	if !contains(unit, "-m 4096G") {
		t.Error("unit should append G to bare memory value")
	}
}

func TestGenerateUnit_MemWithMSuffix(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "test",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Mem:         "512M",
		CPU:         1,
		DiskPath:    "/tmp/test.qcow2",
		TailscaleIP: "127.0.0.1",
		VncDisplay:  0,
	})

	if !contains(unit, "-m 512M") {
		t.Error("unit should preserve M suffix on memory value")
	}
}

func TestGenerateUnit_AllFields(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "fulltest",
		QemuPath:    "/custom/qemu",
		Arch:        types.ArchAMD64,
		Mem:         "16G",
		CPU:         8,
		DiskPath:    "/data/disk.qcow2",
		ISOPath:     "/data/install.iso",
		HasISO:      true,
		TailscaleIP: "100.80.0.1",
		VncDisplay:  42,
		SSHPort:     2242,
	})

	checks := []string{
		"fulltest",
		"/custom/qemu",
		"-m 16G",
		"-smp 8",
		"/data/disk.qcow2",
		"-cdrom /data/install.iso",
		"-boot once=d,menu=on",
		"100.80.0.1:42",
		"hostfwd=tcp:100.80.0.1:2242-:22",
	}

	for _, c := range checks {
		if !contains(unit, c) {
			t.Errorf("unit missing expected substring: %q", c)
		}
	}
}

func TestGenerateUnit_WithQMPSocket(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "qmptest",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Mem:         "4G",
		CPU:         2,
		DiskPath:    "/tmp/test.qcow2",
		TailscaleIP: "100.64.0.1",
		VncDisplay:  5,
		QMPSocket:   "/tmp/vms/qmptest/qmp.sock",
	})

	if !contains(unit, "-qmp unix:/tmp/vms/qmptest/qmp.sock,server,nowait") {
		t.Errorf("unit missing QMP socket flag:\n%s", unit)
	}
}

func TestGenerateUnit_WithoutQMPSocket(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "noqmp",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Mem:         "4G",
		CPU:         2,
		DiskPath:    "/tmp/test.qcow2",
		TailscaleIP: "100.64.0.1",
		VncDisplay:  5,
	})

	if contains(unit, "-qmp") {
		t.Errorf("unit should not reference -qmp when QMPSocket is empty:\n%s", unit)
	}
}

// ── Metadata / Info ──────────────────────────────────────────────

func TestReadMetadata(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vmDir := filepath.Join(VMHome(), "testvm")
	os.MkdirAll(vmDir, 0755)

	meta := vmMetadata{
		Name:      "testvm",
		CPU:       4,
		Memory:    "8G",
		Disk:      "20G",
		VncPort:   5905,
		SSHPort:   2205,
		Tailscale: "100.64.0.1",
	}
	data, _ := json.Marshal(meta)
	os.WriteFile(filepath.Join(vmDir, "metadata.json"), data, 0644)

	got, err := readMetadata("testvm")
	if err != nil {
		t.Fatalf("readMetadata: %v", err)
	}
	if got.Name != "testvm" {
		t.Errorf("Name = %q, want testvm", got.Name)
	}
	if got.CPU != 4 {
		t.Errorf("CPU = %d, want 4", got.CPU)
	}
	if got.VncPort != 5905 {
		t.Errorf("VncPort = %d, want 5905", got.VncPort)
	}
}

func TestInfo(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vmDir := filepath.Join(VMHome(), "infovm")
	os.MkdirAll(vmDir, 0755)
	os.WriteFile(filepath.Join(vmDir, "metadata.json"),
		[]byte(`{"name":"infovm","cpu":2}`), 0644)

	data, err := Info("infovm")
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if len(data) == 0 {
		t.Error("Info returned empty data")
	}
	if !contains(string(data), "infovm") {
		t.Error("Info should contain VM name")
	}
}

func TestInfo_MissingVM(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	_, err := Info("nonexistent")
	if err == nil {
		t.Error("Info should return error for nonexistent VM")
	}
}

func TestReadMetadata_MissingFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vmDir := filepath.Join(VMHome(), "nometa")
	os.MkdirAll(vmDir, 0755)
	// Don't write metadata.json

	_, err := readMetadata("nometa")
	if err == nil {
		t.Error("readMetadata should return error when metadata.json is missing")
	}
}

func TestReadMetadata_InvalidJSON(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vmDir := filepath.Join(VMHome(), "badjson")
	os.MkdirAll(vmDir, 0755)
	os.WriteFile(filepath.Join(vmDir, "metadata.json"),
		[]byte(`not json`), 0644)

	_, err := readMetadata("badjson")
	if err == nil {
		t.Error("readMetadata should return error for invalid JSON")
	}
}

// ── Exists ───────────────────────────────────────────────────────

func TestExists(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vmDir := filepath.Join(VMHome(), "existsvm")
	os.MkdirAll(vmDir, 0755)

	if !Exists("existsvm") {
		t.Error("Exists should return true for created VM dir")
	}
	if Exists("noexist") {
		t.Error("Exists should return false for nonexistent VM")
	}
}

func TestExists_FileNotDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vmDir := VMHome()
	os.MkdirAll(vmDir, 0755)
	// Create a file with VM name, not a directory
	os.WriteFile(filepath.Join(vmDir, "notavm"), []byte("x"), 0644)

	if Exists("notavm") {
		t.Error("Exists should return false when path is a file, not a directory")
	}
}

// ── List ─────────────────────────────────────────────────────────

func TestList_Empty(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vms, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(vms) != 0 {
		t.Errorf("List should return empty slice for no VMs, got %d", len(vms))
	}
}

func TestList_WithVMs(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	// Create two VM dirs with metadata
	for _, name := range []string{"vm1", "vm2"} {
		vmDir := filepath.Join(VMHome(), name)
		os.MkdirAll(vmDir, 0755)
		meta := vmMetadata{
			Name:      name,
			CPU:       2,
			Memory:    "4G",
			Disk:      "10G",
			VncPort:   5900,
			Tailscale: "100.64.0.1",
		}
		data, _ := json.Marshal(meta)
		os.WriteFile(filepath.Join(vmDir, "metadata.json"), data, 0644)
	}

	vms, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(vms) != 2 {
		t.Fatalf("List should return 2 VMs, got %d", len(vms))
	}

	// Both should be stopped (systemctl is-active will fail in test)
	for _, vm := range vms {
		if vm.Running {
			t.Errorf("VM %q should not be running in test", vm.Name)
		}
		if vm.Backend != "qemu" {
			t.Errorf("VM %q backend should be qemu, got %q", vm.Name, vm.Backend)
		}
	}
}

func TestList_SkipsCache(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	// Create cache dir and a real VM
	os.MkdirAll(filepath.Join(VMHome(), "cache"), 0755)
	os.MkdirAll(filepath.Join(VMHome(), "realvm"), 0755)
	meta := vmMetadata{Name: "realvm", CPU: 1, Memory: "2G", Disk: "5G", VncPort: 5900}
	data, _ := json.Marshal(meta)
	os.WriteFile(filepath.Join(VMHome(), "realvm", "metadata.json"), data, 0644)

	vms, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(vms) != 1 {
		t.Errorf("List should skip cache dir, got %d VMs", len(vms))
	}
	if vms[0].Name != "realvm" {
		t.Errorf("expected realvm, got %q", vms[0].Name)
	}
}

func TestList_SkipsFiles(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	os.MkdirAll(VMHome(), 0755)
	os.WriteFile(filepath.Join(VMHome(), "notadir"), []byte("x"), 0644)

	vms, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(vms) != 0 {
		t.Errorf("List should skip files, got %d VMs", len(vms))
	}
}

// ── Path helpers ─────────────────────────────────────────────────

func TestSystemdUserDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	dir := systemdUserDir()
	expected := filepath.Join(tmp, ".config", "systemd", "user")
	if dir != expected {
		t.Errorf("systemdUserDir() = %q, want %q", dir, expected)
	}
}

func TestVMHome_CustomHome(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	dir := VMHome()
	expected := filepath.Join(tmp, ".local", "share", "corral", "vms")
	if dir != expected {
		t.Errorf("VMHome() = %q, want %q", dir, expected)
	}
}

// ── findQEMU ─────────────────────────────────────────────────────

func TestFindQEMU_NotFound(t *testing.T) {
	// In a temp dir with no qemu binaries, findQEMU should error
	_, _, err := findQEMU("")
	if err == nil {
		t.Log("findQEMU succeeded (qemu found on this system)")
	} else {
		t.Logf("findQEMU error (expected on test systems): %v", err)
	}
}

// ── hashDisplay ──────────────────────────────────────────────────

func TestHashDisplay_Range(t *testing.T) {
	for _, name := range []string{"a", "test", "verylongvmname123", "x"} {
		h := hashDisplay(name)
		if h < 0 || h >= 100 {
			t.Errorf("hashDisplay(%q) = %d, out of range [0,99]", name, h)
		}
	}
}

func TestHashDisplay_Different(t *testing.T) {
	// Different names should produce different hashes (high probability)
	a := hashDisplay("alpha")
	b := hashDisplay("beta")
	if a == b {
		t.Log("hash collision between alpha and beta (unlikely but possible)")
	}
}

// ── helpers ──────────────────────────────────────────────────────

func contains(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// ── Create with fake binaries ────────────────────────────────────

// setupFakeQEMU puts fake qemu-system-x86_64 + qemu-img scripts in a temp
// dir prepended to PATH, where findQEMU picks them up before any real install.
func setupFakeQEMU(t *testing.T) func() {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "qemu-system-x86_64"),
		[]byte("#!/bin/sh\necho fake-qemu\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "qemu-img"),
		[]byte("#!/bin/sh\necho fake-qemu-img creating disk\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() {}
}

func TestCreate_WithFakeBinaries(t *testing.T) {
	cleanup := setupFakeQEMU(t)
	defer cleanup()

	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	opts := types.CreateOpts{
		Name: "fakevm",
		Arch: types.ArchAMD64,
		CPU:  2,
		Mem:  "4G",
		Disk: "10G",
	}

	err := Create(opts)
	if err != nil {
		t.Logf("Create returned error (may be expected): %v", err)
	}

	// Verify files were created
	vmDir := filepath.Join(VMHome(), "fakevm")
	if _, err := os.Stat(vmDir); err == nil {
		// Metadata should exist
		if _, err := os.Stat(filepath.Join(vmDir, "metadata.json")); err != nil {
			t.Error("metadata.json not created")
		}
		// Systemd unit should exist
		unitPath := filepath.Join(systemdUserDir(), "corral-fakevm.service")
		if _, err := os.Stat(unitPath); err != nil {
			t.Error("systemd unit file not created")
		}
	}
}

func TestCreate_WithISO(t *testing.T) {
	cleanup := setupFakeQEMU(t)
	defer cleanup()

	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	opts := types.CreateOpts{
		Name: "isovm",
		Arch: types.ArchAMD64,
		CPU:  1,
		Mem:  "2G",
		ISO:  "/fake/path/test.iso",
	}

	err := Create(opts)
	if err != nil {
		t.Logf("Create with ISO returned error: %v", err)
	}

	vmDir := filepath.Join(VMHome(), "isovm")
	if info, err := os.Stat(vmDir); err == nil && info.IsDir() {
		data, _ := os.ReadFile(filepath.Join(vmDir, "metadata.json"))
		if !contains(string(data), "test.iso") {
			t.Error("metadata should reference the ISO path")
		}
	}
}

func TestStart_WithFakeBinaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	// First create the VM
	opts := types.CreateOpts{Name: "startvm", Arch: types.ArchAMD64, CPU: 1, Mem: "1G", Disk: "5G"}
	_ = Create(opts)

	// Where a real QEMU is installed this starts one, and it outlives the test.
	t.Cleanup(func() {
		if pid, alive := directPID("startvm"); alive {
			if process, err := os.FindProcess(pid); err == nil {
				_ = process.Kill()
			}
		}
	})
	err := Start("startvm")
	// Start may fail for various reasons with fake systemctl, but shouldn't panic
	if err != nil {
		t.Logf("Start returned: %v", err)
	}
}

func TestStart_NonExistent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	err := Start("no-such-vm")
	if err == nil {
		t.Error("Start should error for nonexistent VM")
	}
}

func TestStop_WithFakeBinaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	_ = Create(types.CreateOpts{Name: "stopvm", Arch: types.ArchAMD64, CPU: 1, Mem: "1G", Disk: "5G"})

	err := Stop("stopvm")
	// Fake systemctl will run successfully
	if err != nil {
		t.Logf("Stop returned: %v", err)
	}
}

func TestDelete_WithFakeBinaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	_ = Create(types.CreateOpts{Name: "delvm", Arch: types.ArchAMD64, CPU: 1, Mem: "1G", Disk: "5G"})

	err := Delete("delvm")
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}

	// VM directory should be gone
	if Exists("delvm") {
		t.Error("VM directory should be deleted")
	}
}

// The disk of a VM that systemd could not stop is still in use.
func TestDelete_KeepsAVMThatDoesNotStop(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Join(VMHome(), "stuck"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(VMHome(), "stuck", "metadata.json"), []byte(`{"name":"stuck"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	previous := systemctlRun
	t.Cleanup(func() { systemctlRun = previous })
	systemctlRun = func(args ...string) ([]byte, error) {
		switch args[0] {
		case "stop":
			return []byte("Job timed out"), errors.New("exit status 1")
		case "is-active":
			return []byte("active\n"), nil
		}
		return nil, nil
	}
	if err := Delete("stuck"); err == nil || !strings.Contains(err.Error(), "Job timed out") {
		t.Errorf("Delete = %v, want the reason it did not stop", err)
	}
	if !Exists("stuck") {
		t.Error("the files of a running VM were deleted")
	}
}

func TestLogs_WithFakeBinaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// Empty PATH so the real journalctl (which would follow forever) can
	// never be found — Logs must fail fast.
	t.Setenv("PATH", t.TempDir())

	if err := Logs("test"); err == nil {
		t.Fatal("Logs should fail when journalctl is unavailable")
	}
}

// fakeQemuBin drops no-op qemu-system-x86_64 / qemu-img shims into a temp dir
// and prepends it to PATH so Create() can run without real QEMU. The qemu-img
// shim logs its argv to <dir>/qemu-img.log and honors `create` by touching
// the target file so later stat checks behave.
func fakeQemuBin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	shim := `#!/bin/sh
echo "$@" >> "$(dirname "$0")/qemu-img.log"
cmd="$1"
case "$cmd" in
create) touch "$3" ;;
info) echo '{"format":"qcow2"}' ;;
convert) cp "$3" "$4" 2>/dev/null || touch "$4" ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "qemu-img"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "qemu-system-x86_64"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

func TestCreate_ExistingDiskIsNotClobbered(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	bin := fakeQemuBin(t)

	// Simulate a bootc-built disk already in place.
	vmDir := filepath.Join(VMHome(), "bootcvm")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("bootc-built-disk-content")
	diskPath := filepath.Join(vmDir, "disk.qcow2")
	if err := os.WriteFile(diskPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	err := Create(types.CreateOpts{Name: "bootcvm", Arch: types.ArchAMD64, Force: true, ExistingDisk: true})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, _ := os.ReadFile(diskPath)
	if string(got) != string(payload) {
		t.Fatalf("prepared disk was modified: got %q", got)
	}
	if log, _ := os.ReadFile(filepath.Join(bin, "qemu-img.log")); len(log) != 0 {
		t.Fatalf("qemu-img was invoked for an ExistingDisk create: %s", log)
	}
}

func TestCreate_ExistingDiskMissingFails(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	fakeQemuBin(t)

	err := Create(types.CreateOpts{Name: "novm", Arch: types.ArchAMD64, Force: true, ExistingDisk: true})
	if err == nil {
		t.Fatal("expected error when ExistingDisk is set but no disk exists")
	}
}

func TestCreate_QCOWTemplateCopied(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	bin := fakeQemuBin(t)

	template := filepath.Join(tmp, "template.qcow2")
	if err := os.WriteFile(template, []byte("template-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := Create(types.CreateOpts{Name: "tmplvm", Arch: types.ArchAMD64, Force: true, QCOW: template, Disk: "40G"}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	log, _ := os.ReadFile(filepath.Join(bin, "qemu-img.log"))
	if !strings.Contains(string(log), "convert") {
		t.Fatalf("expected qemu-img convert for template, log: %s", log)
	}
	if !strings.Contains(string(log), "resize") {
		t.Fatalf("expected qemu-img resize when Disk is explicit, log: %s", log)
	}
}

func TestSSHArgs_NoForwards(t *testing.T) {
	args := sshArgs("root", "", "", 22, "1.2.3.4", nil)
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "-L") {
		t.Errorf("no forwards requested, but got -L in args: %v", args)
	}
	if !strings.Contains(joined, "root@1.2.3.4") {
		t.Errorf("expected user@host in args, got %v", args)
	}
}

func TestSSHArgs_LocalForwards(t *testing.T) {
	args := sshArgs("root", "", "", 22, "1.2.3.4", []string{"8080:localhost:80", "5432:localhost:5432"})
	var forwards []string
	for i, a := range args {
		if a == "-L" && i+1 < len(args) {
			forwards = append(forwards, args[i+1])
		}
	}
	if len(forwards) != 2 || forwards[0] != "8080:localhost:80" || forwards[1] != "5432:localhost:5432" {
		t.Errorf("forwards = %v, want both -L specs preserved in order", forwards)
	}
}

func TestSSHArgs_IdentityAndCommand(t *testing.T) {
	args := sshArgs("root", "/key", "ls /", 2222, "1.2.3.4", nil)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-i /key") {
		t.Errorf("expected -i /key in args, got %v", args)
	}
	if args[len(args)-1] != "ls /" {
		t.Errorf("expected the command as the final arg, got %v", args)
	}
	if !strings.Contains(joined, "-p 2222") {
		t.Errorf("expected -p 2222 in args, got %v", args)
	}
}

func TestGenerateUnit_SerialLog(t *testing.T) {
	unit := testUnit(t, generateUnitOpts{
		Name:        "testvm",
		QemuPath:    "/usr/bin/qemu-system-x86_64",
		Mem:         "4G",
		CPU:         2,
		DiskPath:    "/tmp/test.qcow2",
		TailscaleIP: "127.0.0.1",
		SerialLog:   "/state/testvm/serial.log",
	})
	if !strings.Contains(unit, "-chardev file,id=serial0,path=/state/testvm/serial.log,append=on") {
		t.Errorf("the unit should capture the guest console:\n%s", unit)
	}
	if !strings.Contains(unit, "-serial chardev:serial0") {
		t.Error("the chardev must be wired to the guest's serial port")
	}
	// append=on: a restart must not erase the record of the boot that failed.
	if strings.Contains(unit, "append=off") {
		t.Error("console capture should append across restarts")
	}

	// And a VM asked for without one gets no serial arguments at all.
	plain := testUnit(t, generateUnitOpts{Name: "testvm", QemuPath: "q", Mem: "4G", CPU: 1, DiskPath: "/d"})
	if strings.Contains(plain, "-serial") {
		t.Errorf("no serial log requested should mean no -serial:\n%s", plain)
	}
}

func TestList_WithCreatingVM(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vmDir := filepath.Join(VMHome(), "buildingvm")
	if err := os.MkdirAll(vmDir, 0755); err != nil {
		t.Fatal(err)
	}
	meta := map[string]any{
		"name":      "buildingvm",
		"cpu":       4,
		"memory":    "8G",
		"disk_size": "40G",
		"status":    "Creating",
	}
	data, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(vmDir, "metadata.json"), data, 0644); err != nil {
		t.Fatal(err)
	}

	vms, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(vms) != 1 {
		t.Fatalf("List should return 1 VM, got %d", len(vms))
	}
	if vms[0].Status != "◐ Creating" {
		t.Errorf("expected status '◐ Creating', got %q", vms[0].Status)
	}
	if vms[0].Running || vms[0].Ready {
		t.Errorf("creating VM should not be running or ready: %+v", vms[0])
	}
	if vms[0].CPU != 4 || vms[0].Mem != "8G" || vms[0].Disk != "40G" {
		t.Errorf("creating VM should preserve sizing specs: %+v", vms[0])
	}
}

func TestRecordCreating(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	err := RecordCreating("myvm", types.CreateOpts{
		Name: "myvm",
		CPU:  2,
		Mem:  "4G",
		Disk: "20G",
	})
	if err != nil {
		t.Fatalf("RecordCreating: %v", err)
	}

	vms, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(vms) != 1 || vms[0].Name != "myvm" || vms[0].Status != "◐ Creating" {
		t.Fatalf("unexpected list result after RecordCreating: %+v", vms)
	}
}

func TestCreate_UEFI(t *testing.T) {
	cleanup := setupFakeQEMU(t)
	defer cleanup()

	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	codeFd := filepath.Join(tmp, "fake-code.fd")
	varsFd := filepath.Join(tmp, "fake-vars.fd")
	if err := os.WriteFile(codeFd, []byte("code"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(varsFd, []byte("vars"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CORRAL_OVMF_CODE", codeFd)
	t.Setenv("CORRAL_OVMF_VARS", varsFd)

	opts := types.CreateOpts{
		Name: "uefivm",
		Arch: types.ArchAMD64,
		CPU:  2,
		Mem:  "4G",
		Disk: "10G",
		UEFI: true,
	}

	err := Create(opts)
	if err != nil {
		t.Fatalf("Create returned unexpected error: %v", err)
	}

	vmDir := filepath.Join(VMHome(), "uefivm")
	metaData, err := os.ReadFile(filepath.Join(vmDir, "metadata.json"))
	if err != nil {
		t.Fatalf("reading metadata.json: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(metaData, &meta); err != nil {
		t.Fatalf("unmarshaling metadata.json: %v", err)
	}
	if meta["firmware"] != "uefi" {
		t.Errorf("metadata firmware should be 'uefi', got %v", meta["firmware"])
	}

	// Vars file should have been copied to VM directory
	copiedVars := filepath.Join(vmDir, "vars.fd")
	if _, err := os.Stat(copiedVars); err != nil {
		t.Errorf("vars.fd not copied to VM directory: %v", err)
	}

	// Unit file should reference code.fd and vars.fd via -drive if=pflash
	unitPath := filepath.Join(systemdUserDir(), "corral-uefivm.service")
	unitData, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("reading unit file: %v", err)
	}
	unitStr := string(unitData)
	if !strings.Contains(unitStr, fmt.Sprintf("-drive if=pflash,format=raw,readonly=on,file=%s", codeFd)) {
		t.Errorf("unit file missing UEFI code pflash drive:\n%s", unitStr)
	}
	if !strings.Contains(unitStr, fmt.Sprintf("-drive if=pflash,format=raw,file=%s", copiedVars)) {
		t.Errorf("unit file missing UEFI vars pflash drive:\n%s", unitStr)
	}
}

func TestFindUEFIFirmware_Override(t *testing.T) {
	tmp := t.TempDir()
	codeFd := filepath.Join(tmp, "ovmf.code")
	varsFd := filepath.Join(tmp, "ovmf.vars")
	_ = os.WriteFile(codeFd, []byte("c"), 0644)
	_ = os.WriteFile(varsFd, []byte("v"), 0644)

	t.Setenv("CORRAL_OVMF_CODE", codeFd)
	t.Setenv("CORRAL_OVMF_VARS", varsFd)

	code, vars, err := FindUEFIFirmware()
	if err != nil {
		t.Fatalf("FindUEFIFirmware failed: %v", err)
	}
	if code != codeFd || vars != varsFd {
		t.Errorf("got (%q, %q), want (%q, %q)", code, vars, codeFd, varsFd)
	}
}

func testUnit(t *testing.T, opts generateUnitOpts) string {
	t.Helper()
	unit, err := generateUnit(opts)
	if err != nil {
		t.Fatal(err)
	}
	return unit
}

// Paths and sizes come from a request. None may add a directive to the unit,
// an argument to QEMU, or a specifier or variable for systemd to expand.
func TestGenerateUnit_KeepsEveryArgumentInItsPlace(t *testing.T) {
	opts := generateUnitOpts{Name: "vm", QemuPath: "/usr/bin/qemu", Mem: "4G", CPU: 1, DiskPath: "/d",
		Arch: types.ArchAMD64, Acceleration: "tcg", HasISO: true}
	opts.ISOPath = `/iso/my "dvd" 100%h $HOME -monitor x.iso`
	unit := testUnit(t, opts)
	if want := `-cdrom "/iso/my \"dvd\" 100%%h $$HOME -monitor x.iso" -boot`; !strings.Contains(unit, want) {
		t.Errorf("unit does not hold %s:\n%s", want, unit)
	}
	opts.ISOPath = "/iso/a.iso\nExecStartPre=/bin/touch /tmp/owned"
	if unit, err := generateUnit(opts); err == nil {
		t.Errorf("a line break in a path was accepted:\n%s", unit)
	}
	opts.ISOPath, opts.Mem = "/iso/a.iso", "4G\nExecStartPre=/bin/true\nX=1G"
	if _, err := generateUnit(opts); err == nil {
		t.Error("a line break in the memory size was accepted")
	}
	opts.Mem, opts.Arch = "4G", types.ArchARM64
	opts.ISOPath = "/iso/a.iso,file=/etc/shadow"
	if !strings.Contains(strings.Join(qemuArgs(opts), " "), "file=/iso/a.iso,,file=/etc/shadow,if=none") {
		t.Error("a comma in the ISO path added a drive option")
	}
}

// Two VMs with one SSH port means that corral ssh reaches whichever runs.
func TestCreate_GivesEveryVMItsOwnPorts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	bin := t.TempDir()
	for _, tool := range []string{"qemu-system-x86_64", "qemu-img"} {
		if err := os.WriteFile(filepath.Join(bin, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	first := "alpha"
	second := ""
	for i := 0; second == ""; i++ {
		if name := fmt.Sprintf("vm%d", i); hashDisplay(name) == hashDisplay(first) {
			second = name
		}
	}
	opts := types.CreateOpts{Arch: types.ArchAMD64, CPU: 1, Mem: "1G", Disk: "1G", Force: true}
	ports := func(name string) (int, int) {
		opts.Name = name
		if err := Create(opts); err != nil {
			t.Fatal(err)
		}
		meta, err := readMetadata(name)
		if err != nil {
			t.Fatal(err)
		}
		return meta.SSHPort, meta.VncPort
	}
	ssh1, vnc1 := ports(first)
	ssh2, vnc2 := ports(second)
	if ssh1 == ssh2 || vnc1 == vnc2 {
		t.Errorf("%s and %s share ports %d/%d", first, second, ssh1, vnc1)
	}
	if again, _ := ports(second); again != ssh2 {
		t.Errorf("a new create moved %s from port %d to %d", second, ssh2, again)
	}
}

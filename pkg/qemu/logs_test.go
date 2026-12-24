package qemu

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGetLogs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(VMHome(), "vm")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := userSystemd
	t.Cleanup(func() { userSystemd = old })
	userSystemd = func() bool { return false }

	logs, err := GetLogs("vm")
	if err != nil || logs != (VMLogs{}) {
		t.Fatalf("a VM that never ran: %+v, %v", logs, err)
	}
	serial := "gone\n" + strings.Repeat("x", logEnd) + "\n\x1b[0;32m  OK  \x1b[0m Started\r\n\x1b[2J\x1b(Blogin: "
	if err := os.WriteFile(SerialLogPath("vm"), []byte(serial), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, directLog), []byte("qemu: no such file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	logs, err = GetLogs("vm")
	if err != nil {
		t.Fatal(err)
	}
	if want := "OK   Started\nlogin:"; logs.Serial != want {
		t.Errorf("serial = %q, want %q", logs.Serial, want)
	}
	if logs.QEMU != "qemu: no such file" {
		t.Errorf("qemu = %q", logs.QEMU)
	}
}

func TestGetLogs_RefusesOtherNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := GetLogs("../x"); !errors.Is(err, ErrInvalidVMName) {
		t.Errorf("err = %v", err)
	}
	if _, err := GetLogs("nobody"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v", err)
	}
}

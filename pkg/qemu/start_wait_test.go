package qemu

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// startWithUnit starts a VM whose unit names a monitor, with a systemd that
// says state.
func startWithUnit(t *testing.T, state string, started func(socket string)) error {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	socket := filepath.Join(VMHome(), "vm", "qmp.sock")
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(systemdUserDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	unit := filepath.Join(systemdUserDir(), "corral-vm.service")
	if err := os.WriteFile(unit, []byte("ExecStart=qemu -qmp unix:"+socket+",server,nowait\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldRun, oldSystemd := systemctlRun, userSystemd
	t.Cleanup(func() { systemctlRun, userSystemd = oldRun, oldSystemd })
	userSystemd = func() bool { return true }
	running := false
	systemctlRun = func(args ...string) ([]byte, error) {
		switch {
		case args[0] == "start":
			running = true
			started(socket)
		case args[0] == "is-active" && running:
			return []byte(state + "\n"), nil
		}
		return []byte("inactive\n"), nil
	}
	return Start("vm")
}

func TestStart_WaitsForTheMonitor(t *testing.T) {
	var opened atomic.Bool
	err := startWithUnit(t, "active", func(socket string) {
		go func() {
			time.Sleep(200 * time.Millisecond)
			l, err := net.Listen("unix", socket)
			if err != nil {
				t.Error(err)
				return
			}
			opened.Store(true)
			t.Cleanup(func() {
				if err := l.Close(); err != nil {
					t.Error(err)
				}
			})
			_, _ = l.Accept()
		}()
	})
	if err != nil {
		t.Fatal(err)
	}
	if !opened.Load() {
		t.Fatal("Start returned before the monitor was open")
	}
}

func TestStart_SaysThatQEMUEnded(t *testing.T) {
	err := startWithUnit(t, "failed", func(string) {})
	if err == nil || !strings.Contains(err.Error(), "journalctl") {
		t.Fatalf("err = %v, want where to look", err)
	}
}

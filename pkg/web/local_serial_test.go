package web

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// A local VM with a serial console offers a terminal, and what is typed there
// reaches the serial socket and comes back.
func TestLocalSerialConsole(t *testing.T) {
	// A Unix socket path is short, so not t.TempDir().
	home, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	for name, extra := range map[string]string{"ser": `,"serial_console":true`, "old": ""} {
		dir := filepath.Join(home, ".local", "share", "corral", "vms", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		meta := `{"name":"` + name + `"` + extra + `}`
		if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, vm := range localVMs() {
		if want := vm.Name == "ser"; vm.Capabilities.TTY != want || !vm.Capabilities.VNC {
			t.Errorf("%s: capabilities = %+v", vm.Name, vm.Capabilities)
		}
	}

	ln, err := net.Listen("unix", filepath.Join(home, ".local", "share", "corral", "vms", "ser", "serial.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() { // the guest's ttyS0: it echoes
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = io.Copy(conn, conn)
	}()

	fx := NewTestFixture()
	defer fx.Close()
	ws, err := websocket.Dial(wsURL(fx.Server.URL)+"/api/tty/local/ser", "", fx.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := ws.Write([]byte("root\r")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(ws, got); err != nil || string(got) != "root\r" {
		t.Fatalf("read %q, %v", got, err)
	}
}

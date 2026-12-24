package web

import (
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/qemu"
)

// fakeAgent answers on a VM's port as a guest agent does: it copies "hi" and
// takes each file.
func fakeAgent(t *testing.T, socket string, files chan<- string) {
	t.Helper()
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		send := func(kind uint32, body ...byte) {
			var b []byte
			for _, v := range []uint32{1, uint32(20 + len(body)), 1, kind, 0, 0, uint32(len(body))} {
				b = binary.LittleEndian.AppendUint32(b, v)
			}
			_, _ = conn.Write(append(b, body...))
		}
		send(6, 0, 0, 0, 0, 0x68, 0, 0, 0)
		send(7, 0, 0, 0, 0, 1, 0, 0, 0)
		for {
			head := make([]byte, 28)
			if _, err := io.ReadFull(conn, head); err != nil {
				return
			}
			body := make([]byte, binary.LittleEndian.Uint32(head[24:]))
			if _, err := io.ReadFull(conn, body); err != nil {
				return
			}
			switch binary.LittleEndian.Uint32(head[12:]) {
			case 8:
				send(4, append([]byte{0, 0, 0, 0, 1, 0, 0, 0}, "hi"...)...)
			case 10:
				send(11, append(body[:4:4], 0, 0, 0, 0)...)
			case 12:
				files <- string(body[12:])
				send(11, append(body[:4:4], 3, 0, 0, 0)...)
			}
		}
	}()
}

func TestLocalAgent(t *testing.T) {
	t.Setenv("CORRAL_DESKTOP", "1")
	// A socket has a short path only.
	home, err := os.MkdirTemp("/tmp", "corral-va-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	qemu.SetStateDirs(home, t.TempDir())
	t.Cleanup(func() { qemu.SetStateDirs("", "") })
	dir := filepath.Join(home, "vm")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"name":"vm"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fx := NewTestFixture()
	defer fx.Close()
	send := func(method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, fx.Server.URL+"/api/local/vms/"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}
	if code, body := send("GET", "vm/clipboard", ""); code != 409 || !strings.Contains(body, "spice-vdagent") {
		t.Errorf("without an agent: %d %s", code, body)
	}
	files := make(chan string, 1)
	fakeAgent(t, filepath.Join(dir, "vda.sock"), files)
	if code, body := send("PUT", "vm/clipboard", `{"png":"iVBORw=="}`); code != 200 {
		t.Errorf("PUT: %d %s", code, body)
	}
	if code, body := send("POST", "vm/files?name=a.txt", "content"); code != 200 || <-files != "content" {
		t.Errorf("POST: %d %s", code, body)
	}
	if code, body := send("POST", "vm/files?name=..", "content"); code == 200 {
		t.Errorf("POST a bad name: %d %s", code, body)
	}
	if code, _ := send("PUT", "vm/clipboard", "{"); code != 400 {
		t.Errorf("PUT half a clipboard: %d", code)
	}
}

func TestLocalAgent_TheGuestsClipboard(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "corral-va-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	qemu.SetStateDirs(home, t.TempDir())
	t.Cleanup(func() { qemu.SetStateDirs("", "") })
	t.Setenv("CORRAL_DESKTOP", "1")
	dir := filepath.Join(home, "vm2")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"name":"vm2"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeAgent(t, filepath.Join(dir, "vda.sock"), nil)
	fx := NewTestFixture()
	defer fx.Close()
	// The guest says what it has a moment after the connection.
	for range 100 {
		resp, err := http.Get(fx.Server.URL + "/api/local/vms/vm2/clipboard")
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == 200 {
			if strings.TrimSpace(string(data)) != `{"text":"hi"}` {
				t.Errorf("clipboard = %s", data)
			}
			return
		}
	}
	t.Error("the guest's clipboard never came")
}

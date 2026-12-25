package web

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/types"
)

// A real signed guest starts with Secure Boot, and a person signs in on its
// serial port through the bridge behind the app's Terminal (#929). It needs
// QEMU, Secure Boot firmware, xorriso and an Ubuntu cloud image, so it is
// skipped unless the environment names the image, as the serial job in
// vmtest.yml does.
func TestLocalSecureBootSerialLogin(t *testing.T) {
	image := os.Getenv("CORRAL_SERIAL_IMAGE")
	if image == "" {
		t.Skip("set CORRAL_SERIAL_IMAGE to an Ubuntu cloud image to boot it with Secure Boot")
	}
	// A Unix socket path is short, so not t.TempDir().
	home, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("CORRAL_QEMU_SERIAL", "1")
	// QEMU is a child of this test, not a unit of whoever runs it.
	qemu.SetSystemctl(func(...string) ([]byte, error) {
		return []byte("Failed to connect to bus"), os.ErrNotExist
	})
	t.Cleanup(func() { qemu.SetSystemctl(nil) })

	const name, user, password = "secboot", "tester", "corral-ci"
	seed := filepath.Join(home, "seed.iso")
	files := map[string]string{
		"meta-data": "instance-id: " + name + "\nlocal-hostname: " + name + "\n",
		"user-data": "#cloud-config\nusers:\n  - name: " + user + "\n    plain_text_passwd: " + password +
			"\n    lock_passwd: false\n    shell: /bin/bash\n",
	}
	args := []string{"-as", "genisoimage", "-output", seed, "-volid", "cidata", "-joliet", "-rock"}
	for file, content := range files {
		path := filepath.Join(home, file)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		args = append(args, path)
	}
	if out, err := exec.Command("xorriso", args...).CombinedOutput(); err != nil {
		t.Fatalf("xorriso: %v\n%s", err, out)
	}

	t.Cleanup(func() {
		if err := qemu.Delete(name); err != nil {
			t.Error(err)
		}
	})
	if err := qemu.Create(types.CreateOpts{
		Name: name, Backend: "qemu", CPU: 2, Mem: "2G", Disk: "10G",
		QCOW: image, ISO: seed, UEFI: true, SecureBoot: true, Loopback: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := qemu.Start(name); err != nil {
		t.Fatal(err)
	}

	fx := NewTestFixture()
	defer fx.Close()
	ws, err := websocket.Dial(wsURL(fx.Server.URL)+"/api/tty/local/"+name, "", fx.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()

	var console bytes.Buffer
	t.Cleanup(func() {
		if file := os.Getenv("CORRAL_SERIAL_CONSOLE"); file != "" {
			if err := os.WriteFile(file, console.Bytes(), 0o644); err != nil {
				t.Error(err)
			}
		}
		if t.Failed() {
			tail := console.Bytes()
			t.Logf("end of the serial port:\n%s", tail[max(0, len(tail)-8000):])
			log, _ := os.ReadFile(filepath.Join(qemu.VMHome(), name, "qemu.log"))
			t.Logf("QEMU:\n%s", log)
		}
	})

	// expect reads on until the guest says want after what was already matched.
	seen := 0
	expect := func(want string, timeout time.Duration) {
		t.Helper()
		if err := ws.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			t.Fatal(err)
		}
		chunk := make([]byte, 4096)
		for {
			if i := strings.Index(console.String()[seen:], want); i >= 0 {
				seen += i + len(want)
				return
			}
			n, err := ws.Read(chunk)
			console.Write(chunk[:n])
			if err != nil {
				t.Fatalf("waiting for %q on the serial port: %v", want, err)
			}
		}
	}
	send := func(line string) {
		t.Helper()
		if _, err := ws.Write([]byte(line + "\r")); err != nil {
			t.Fatal(err)
		}
	}

	expect(name+" login: ", 8*time.Minute)
	send(user)
	expect("Password:", time.Minute)
	send(password)
	expect(":~$ ", 2*time.Minute)
	// The echo of each command has the format, not what printf makes of it.
	send(`printf 'USER:%s\n' "$(id -un)"`)
	expect("USER:"+user, time.Minute)
	send(`printf 'STATE:%s\n' "$(mokutil --sb-state)"`)
	expect("STATE:SecureBoot enabled", time.Minute)
}

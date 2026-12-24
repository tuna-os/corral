package web

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/qemu"
)

func TestLocalHardware_OnlyForTheDesktopAppsOwnServer(t *testing.T) {
	home := t.TempDir()
	qemu.SetStateDirs(home, t.TempDir())
	t.Cleanup(func() { qemu.SetStateDirs("", "") })
	qemu.SetUserSystemd(func() bool { return false })
	dir := filepath.Join(home, "vm")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for file, text := range map[string]string{
		"command.json":  `{"binary":"qemu","args":["-m","2G","-smp","2"]}`,
		"metadata.json": `{"name":"vm","cpu":2,"memory":"2G","ssh_port":2201}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fx := NewTestFixture()
	defer fx.Close()
	send := func(method, path, body, login string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, fx.Server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if login != "" {
			req.Header.Set("Tailscale-User-Login", login)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data)
	}
	const hardware = "/api/local/vms/vm/hardware"
	for _, path := range []string{hardware, "/api/local/usb", "/api/local/vms/vm/screenshot", "/api/local/vms/vm/logs", "/api/local/vms/vm/clipboard", "/api/local/vms/vm/display"} {
		if code, _ := send("GET", path, "", ""); code != 404 {
			t.Errorf("GET %s on a shared server: %d", path, code)
		}
	}
	t.Setenv("CORRAL_DESKTOP", "1")
	t.Setenv("CORRAL_ADMINS", "alice")
	for _, path := range []string{hardware, "/api/local/usb", "/api/local/vms/vm/screenshot", "/api/local/vms/vm/logs", "/api/local/vms/vm/clipboard", "/api/local/vms/vm/display"} {
		if code, _ := send("GET", path, "", "mallory"); code != 403 {
			t.Errorf("GET %s as a read-only user: %d", path, code)
		}
	}
	if code, body := send("GET", hardware, "", "alice"); code != 200 || !strings.Contains(body, `"memory":"2G"`) {
		t.Errorf("GET: %d %s", code, body)
	}
	if code, body := send("PUT", hardware, `{"cpu":4,"memory":"3G"}`, "alice"); code != 200 {
		t.Errorf("PUT: %d %s", code, body)
	}
	if _, body := send("GET", hardware, "", "alice"); !strings.Contains(body, `"cpu":4`) {
		t.Errorf("after PUT: %s", body)
	}
	if code, body := send("POST", "/api/local/vms/vm/usb", `{"vendor":1921,"product":21891,"name":"Stick"}`, "alice"); code != 200 {
		t.Errorf("attach: %d %s", code, body)
	}
	if code, body := send("DELETE", "/api/local/vms/vm/usb/07815583", "", "alice"); code != 200 {
		t.Errorf("detach: %d %s", code, body)
	}
	if _, body := send("GET", hardware, "", "alice"); strings.Contains(body, "Stick") {
		t.Errorf("after detaching: %s", body)
	}
	for _, bad := range [][3]string{
		{"PUT", hardware, `{"cpu":0,"memory":"3G"}`}, {"PUT", hardware, `nonsense`},
		{"POST", "/api/local/vms/vm/power/explode", ""}, {"DELETE", "/api/local/vms/vm/usb/zz", ""},
		{"GET", "/api/local/vms/..%2Fvm/hardware", ""}, {"POST", "/api/local/vms/..%2Fvm/power/pause", ""},
	} {
		if code, body := send(bad[0], bad[1], bad[2], "alice"); code != 400 {
			t.Errorf("%s %s %s: %d %s", bad[0], bad[1], bad[2], code, body)
		}
	}
}

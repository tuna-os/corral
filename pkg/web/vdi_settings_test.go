package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

const deskSettings = "/api/vdi/pools/vm/vdi/desk/settings"

func (f *vdiFixture) put(t *testing.T, login string, header http.Header, body any) (int, string) {
	t.Helper()
	return f.putTo(t, deskSettings, login, header, body)
}

func (f *vdiFixture) putTo(t *testing.T, path, login string, header http.Header, body any) (int, string) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("PUT", f.Server.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if login != "" {
		req.Header.Set("Tailscale-User-Login", login)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(answer)
}

func TestVDISettings(t *testing.T) {
	const root, alice = "root@example.com", "alice@example.com"
	f := newVDIFixture(t)
	var form vdi.PoolEdit
	for login, want := range map[string]int{"": 401, alice: 403, root: 200} {
		if code := f.do(t, "GET", deskSettings, login, nil, nil); code != want {
			t.Errorf("%q reads: HTTP %d, want %d", login, code, want)
		}
	}
	if code := f.do(t, "GET", deskSettings, root, nil, &form); code != 200 || !form.Everybody {
		t.Fatalf("HTTP %d, %+v", code, form)
	}

	open := form
	form.Everybody, form.Allow = false, []string{alice}
	if code, _ := f.put(t, "", nil, form); code != 401 && code != 403 {
		t.Errorf("nobody writes: HTTP %d", code)
	}
	if code, _ := f.put(t, "bob@example.com", nil, form); code != 403 {
		t.Errorf("bob writes: HTTP %d", code)
	}
	if code, _ := f.put(t, root, http.Header{"Sec-Fetch-Site": {"cross-site"}}, form); code != 403 {
		t.Errorf("another site writes: HTTP %d", code)
	}
	if names := f.poolNames(t, "bob@example.com", nil); len(names) != 1 {
		t.Fatalf("bob sees %v before the change", names)
	}
	if code, body := f.put(t, root, nil, form); code != 200 {
		t.Fatalf("HTTP %d: %s", code, body)
	}
	if names := f.poolNames(t, "bob@example.com", nil); len(names) != 0 {
		t.Errorf("bob still sees %v", names)
	}
	if names := f.poolNames(t, alice, nil); len(names) != 1 {
		t.Errorf("alice sees %v", names)
	}

	open.Description = "from an old page"
	if code, _ := f.put(t, root, nil, open); code != http.StatusPreconditionFailed {
		t.Errorf("an old form: HTTP %d", code)
	}
	if code, _ := f.put(t, root, nil, map[string]any{"version": form.Version, "everybody": true, "vpn": true}); code != 400 {
		t.Errorf("a setting that Corral does not have: HTTP %d", code)
	}
	form.Allow = nil
	if code, _ := f.put(t, root, nil, form); code != 400 {
		t.Errorf("a list of nobody: HTTP %d", code)
	}
	if names := f.poolNames(t, "bob@example.com", nil); len(names) != 0 {
		t.Errorf("a refused form opened the pool: bob sees %v", names)
	}

	// The names on the list are for admins, and so is what they did.
	var log []TaskEntry
	if code := f.do(t, "GET", "/api/tasklog", "bob@example.com", nil, &log); code != 200 || len(log) != 0 {
		t.Errorf("bob reads the log: HTTP %d, %+v", code, log)
	}
	if code := f.do(t, "GET", "/api/tasklog", root, nil, &log); code != 200 || len(log) == 0 || log[0].User != root {
		t.Errorf("the admin reads the log: HTTP %d, %+v", code, log)
	}
}

func TestVDISize(t *testing.T) {
	const root, alice = "root@example.com", "alice@example.com"
	const path = "/api/vdi/pools/vm/vdi/desk/size"
	f := newVDIFixture(t)
	var form vdi.PoolSize
	for login, want := range map[string]int{"": 401, alice: 403, root: 200} {
		if code := f.do(t, "GET", path, login, nil, nil); code != want {
			t.Errorf("%q reads: HTTP %d, want %d", login, code, want)
		}
	}
	if code := f.do(t, "GET", path, root, nil, &form); code != 200 || !form.Fixed {
		t.Fatalf("HTTP %d, %+v", code, form)
	}
	old := form
	form.Fixed, form.Min, form.Max, form.Ready = false, 1, 8, 2
	if code, _ := f.putTo(t, path, alice, nil, form); code != 403 {
		t.Errorf("alice writes: HTTP %d", code)
	}
	if code, body := f.putTo(t, path, root, nil, form); code != 200 {
		t.Fatalf("HTTP %d: %s", code, body)
	}
	old.Min, old.Max, old.Fixed = 1, 3, false
	if code, _ := f.putTo(t, path, root, nil, old); code != http.StatusPreconditionFailed {
		t.Errorf("an old form: HTTP %d", code)
	}
	form.Max = 0
	if code, _ := f.putTo(t, path, root, nil, form); code != 400 {
		t.Errorf("no maximum: HTTP %d", code)
	}
	if code := f.do(t, "GET", path, root, nil, &form); code != 200 || form.Max != 8 {
		t.Errorf("HTTP %d, %+v", code, form)
	}
}

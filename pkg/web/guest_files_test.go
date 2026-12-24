package web

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// sendGuestFile asks fx to put a file into a guest, as login.
func sendGuestFile(t *testing.T, url, login string, body io.Reader) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, body)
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
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func TestGuestFile_NeedsWhatTheConsoleNeeds(t *testing.T) {
	t.Setenv("CORRAL_ADMINS", "alice@github")
	fx := trustFixture(t)
	file := func() io.Reader { return strings.NewReader("hello") }
	for _, path := range []string{"/api/files/vms/desk?name=a", "/api/files/vms/desk?name=a&context=other"} {
		if code, body := sendGuestFile(t, fx.Server.URL+path, "mallory@github", file()); code != http.StatusForbidden {
			t.Errorf("mallory %s = %d %s", path, code, body)
		}
		if code, body := sendGuestFile(t, fx.Server.URL+path, "", file()); code != http.StatusForbidden {
			t.Errorf("nobody %s = %d %s", path, code, body)
		}
	}
	// The way for people who are not admins must not lead anywhere else.
	for _, path := range []string{"/api/files/../vms/vms/desk/stop", "/api/files/vms/desk/../../../vms/vms/desk/stop"} {
		if code, body := sendGuestFile(t, fx.Server.URL+path, "mallory@github", nil); code == http.StatusOK {
			t.Errorf("mallory %s = %d %s", path, code, body)
		}
	}
	// An admin gets to the VM, which has no display here.
	if code, body := sendGuestFile(t, fx.Server.URL+"/api/files/vms/desk?name=a", "alice@github", file()); code != http.StatusConflict || !strings.Contains(body, "integrated display") {
		t.Errorf("alice = %d %s", code, body)
	}
	for path, want := range map[string]int{
		"/api/files/local/desk?name=a":   http.StatusBadRequest,
		"/api/files/vms/--all?name=a":    http.StatusBadRequest,
		"/api/files/vms/desk":            http.StatusBadRequest,
		"/api/files/vms/a,b=c?name=a":    http.StatusConflict,
		"/api/files/vms/desk/more?name=": http.StatusNotFound,
	} {
		if code, body := sendGuestFile(t, fx.Server.URL+path, "alice@github", file()); code != want {
			t.Errorf("%s = %d %s, want %d", path, code, body, want)
		}
	}
	// Without a size the guest cannot say whether it has the space.
	if code, _ := sendGuestFile(t, fx.Server.URL+"/api/files/vms/desk?name=a", "alice@github", io.MultiReader(file())); code != http.StatusLengthRequired {
		t.Errorf("a body without a size = %d", code)
	}
}

// The holder of a desktop is no admin. Who may type there may send files too.
func TestGuestFile_TheHolderOfADesktopMaySend(t *testing.T) {
	f := newVDIFixture(t)
	f.claim(t, "alice@example.com")
	for login, want := range map[string]int{
		"alice@example.com": http.StatusConflict, // past the checks: no display here
		"root@example.com":  http.StatusConflict,
		"bob@example.com":   http.StatusForbidden,
		"":                  http.StatusForbidden,
	} {
		if code, body := sendGuestFile(t, f.Server.URL+"/api/files/vdi/desk-1?name=a", login, strings.NewReader("x")); code != want {
			t.Errorf("%q = %d %s, want %d", login, code, body, want)
		}
	}
}

func TestGuestFile_NotThroughAPeer(t *testing.T) {
	target := relayTo(t, func(_ http.ResponseWriter, r *http.Request) { t.Errorf("the peer got %s", r.URL) })
	if code, body := sendGuestFile(t, target("files")+"?name=a", "", strings.NewReader("x")); code != http.StatusBadRequest || !strings.Contains(body, "own Corral") {
		t.Errorf("a peer's VM = %d %s", code, body)
	}
}

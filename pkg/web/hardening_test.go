package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/types"
)

func TestExport_PeerDeniedToReadOnlyUser(t *testing.T) {
	isolatedPeerHome(t)
	t.Setenv("CORRAL_ADMINS", "alice@github")
	peer := newPeerStub(t, types.VM{Name: "desk", Namespace: "corral-vms", Backend: "kubevirt"})
	if err := config.SetPeerWithToken("secure", peer.URL, "s3cret"); err != nil {
		t.Fatal(err)
	}
	fx := NewTestFixture()
	defer fx.Close()

	ns := listVMs(t, fx)[0]["namespace"].(string)
	path := "/api/vms/" + ns + "/desk/export"

	mallory := http.Header{"Tailscale-User-Login": {"mallory@github"}}
	if code := trustGET(t, fx, path, mallory); code != http.StatusForbidden {
		t.Fatalf("read-only user exporting a peer's disk: got %d, want 403", code)
	}
	for _, p := range peer.paths() {
		if strings.HasSuffix(p, "/export") {
			t.Fatalf("the export reached the peer for a read-only user: %v", peer.paths())
		}
	}

	alice := http.Header{"Tailscale-User-Login": {"alice@github"}}
	if code := trustGET(t, fx, path, alice); code == http.StatusForbidden {
		t.Fatal("an admin was refused the peer export")
	}
}

// The relay carries the peer token, and the peer answers it as an admin: with
// the cloud-init fields. A read-only user must not get them through the relay
// when a local guest's object would not show them.
func TestVMInfo_PeerRelayRedactsCloudInitForReadOnlyUser(t *testing.T) {
	isolatedPeerHome(t)
	t.Setenv("CORRAL_ADMINS", "alice@github")
	const object = `{"metadata":{"name":"desk"},"spec":{"template":{"spec":{"volumes":[{"name":"ci","cloudInitNoCloud":{"userData":"password: hunter2"}}]}}}}`
	var sawToken bool
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/inventory":
			_ = json.NewEncoder(w).Encode(map[string]any{"vms": []types.VM{{Name: "desk", Namespace: "corral-vms", Backend: "kubevirt"}}})
		case "/api/vms/corral-vms/desk":
			sawToken = r.Header.Get("Authorization") == "Bearer s3cret"
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(object))
		default:
			http.NotFound(w, r)
		}
	}))
	defer peer.Close()
	if err := config.SetPeerWithToken("secure", peer.URL, "s3cret"); err != nil {
		t.Fatal(err)
	}
	fx := NewTestFixture()
	defer fx.Close()
	path := "/api/vms/" + listVMs(t, fx)[0]["namespace"].(string) + "/desk"

	get := func(login string) string {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, fx.Server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Tailscale-User-Login", login)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: got %d: %s", login, resp.StatusCode, body)
		}
		return string(body)
	}

	if body := get("mallory@github"); strings.Contains(body, "hunter2") || !strings.Contains(body, `"desk"`) {
		t.Fatalf("read-only user got the peer guest's cloud-init data, or no object: %s", body)
	}
	if !sawToken {
		t.Fatal("the relay did not carry the peer token; the test does not show the admin answer")
	}
	if body := get("alice@github"); !strings.Contains(body, "hunter2") {
		t.Fatalf("an admin lost the cloud-init data of a peer guest: %s", body)
	}
}

func TestRedactCloudInit(t *testing.T) {
	in := []byte(`{"spec":{"template":{"spec":{"volumes":[{"name":"ci","cloudInitNoCloud":{"userData":"password: hunter2","secretRef":{"name":"x"}}},{"name":"cd","cloudInitConfigDrive":{"userDataBase64":"aHVudGVyMg==","networkData":"n"}}]}}}}`)
	out := string(redactCloudInit(in))
	for _, bad := range []string{"hunter2", "aHVudGVyMg==", "networkData"} {
		if strings.Contains(out, bad) {
			t.Errorf("redacted output still has %q: %s", bad, out)
		}
	}
	if !strings.Contains(out, `"secretRef"`) {
		t.Errorf("redaction removed unrelated fields: %s", out)
	}
	if got := string(redactCloudInit([]byte("not json"))); got != "{}" {
		t.Errorf("non-JSON input = %q, want {}", got)
	}
}

func TestGuestNamePattern(t *testing.T) {
	for _, ok := range []string{"web", "dev-1", "a.b_c"} {
		if !guestNamePattern.MatchString(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "a/b", "x?project=y", "a&b", ".hidden"} {
		if guestNamePattern.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

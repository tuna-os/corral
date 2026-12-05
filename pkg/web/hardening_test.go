package web

import (
	"net/http"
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

package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

// A desktop with an account signs its person in without a password, so the
// console gate is all that protects it (RFC-0006).

const markedVM = `{"metadata":{"annotations":{"corral.dev/vdi-accounts":"true"}}}`

// newAccountsFixture has alice on desk-1, in a pool that signs people in.
func newAccountsFixture(t *testing.T) *vdiFixture {
	t.Helper()
	t.Setenv("CORRAL_PEER_TOKEN", "peer-secret")
	f := newVDIFixture(t)
	f.cluster.SetAccounts(vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "desk"})
	f.claim(t, "alice@example.com")
	for _, ns := range []string{"vdi", "other"} {
		for _, name := range []string{"desk-1", "desk-2"} {
			f.Runner.AddResponse("kubectl get vm --ignore-not-found "+name+" -n "+ns+" -o json", markedVM, nil)
			f.Runner.AddResponse("kubectl --context elsewhere get vm --ignore-not-found "+name+" -n "+ns+" -o json", markedVM, nil)
		}
	}
	return f
}

// gate asks the gate for a console and returns the HTTP status; 200 is open.
func gate(login, ns, name, query string, peer bool) int {
	r := newGateRequest(login, ns, name, query)
	if peer {
		r.Header.Set("Authorization", "Bearer peer-secret")
	}
	return serveGate(r)
}

func TestAccountsGate(t *testing.T) {
	const alice, bob, root = "alice@example.com", "bob@example.com", "root@example.com"
	f := newAccountsFixture(t)
	f.Runner.AddResponse("kubectl config current-context", "here", nil)
	for _, tc := range []struct {
		what, login, ns, name, query string
		peer                         bool
		want                         int
	}{
		{"the holder", alice, "vdi", "desk-1", "", false, 200},
		{"an admin", root, "vdi", "desk-1", "", false, 200},
		{"somebody else", bob, "vdi", "desk-1", "", false, 403},
		{"nobody", "", "vdi", "desk-1", "", false, 403},
		{"a peer", "", "vdi", "desk-1", "", true, 403},
		{"a peer that names the holder", alice, "vdi", "desk-1", "", true, 403},
		{"an admin, a desktop that nobody has", root, "vdi", "desk-2", "", false, 403},
		{"an admin, a namespace the broker does not serve", root, "other", "desk-1", "", false, 409},
		{"the holder, the same cluster by name", alice, "vdi", "desk-1", "context=here", false, 200},
		{"the holder, a desktop of that name in another cluster", alice, "vdi", "desk-1", "context=elsewhere", false, 409},
		{"a local VM", root, "local", "desk-1", "", false, 200},
		{"a libvirt VM", root, "libvirt", "desk-1", "", false, 200},
		{"a VM on a peer", root, "peer-eA", "desk-1", "", false, 200},
		{"a VM without the mark", root, "vdi", "some-vm", "", false, 200},
	} {
		if got := gate(tc.login, tc.ns, tc.name, tc.query, tc.peer); got != tc.want {
			t.Errorf("%s: HTTP %d, want %d", tc.what, got, tc.want)
		}
	}

	t.Run("without the broker", func(t *testing.T) {
		b := vdiBroker
		vdiBroker = nil
		defer func() { vdiBroker = b }()
		for _, login := range []string{alice, bob, root} {
			if got := gate(login, "vdi", "desk-1", "", false); got != http.StatusConflict {
				t.Errorf("%s: HTTP %d, want 409", login, got)
			}
		}
		if got := gate(root, "vdi", "some-vm", "", false); got != 200 {
			t.Errorf("a VM without the mark: HTTP %d", got)
		}
	})
	t.Run("without admins", func(t *testing.T) {
		t.Setenv("CORRAL_ADMINS", "")
		if got := gate(alice, "vdi", "desk-1", "", false); got != http.StatusConflict {
			t.Errorf("HTTP %d, want 409", got)
		}
	})
	t.Run("the VM cannot be read", func(t *testing.T) {
		f.Runner.AddResponse("kubectl get vm --ignore-not-found lost -n vdi -o json", "Unable to connect", errors.New("exit status 1"))
		if got := gate(root, "vdi", "lost", "", false); got != http.StatusInternalServerError {
			t.Errorf("HTTP %d, want 500", got)
		}
	})
	t.Run("a cluster without KubeVirt", func(t *testing.T) {
		f.Runner.AddResponse("kubectl get vm --ignore-not-found ct -n vdi -o json", `error: the server doesn't have a resource type "vm"`, errors.New("exit status 1"))
		if got := gate(root, "vdi", "ct", "", false); got != 200 {
			t.Errorf("HTTP %d, want 200", got)
		}
	})
}

// The guest agent names the account in several places.
func TestAccountsGuestInfo(t *testing.T) {
	f := newAccountsFixture(t)
	f.Runner.AddPrefixResponse("/fake/bin/virtctl guestosinfo", `{"guestAgentVersion":"9.1","hostname":"secretname-pc","os":{"prettyName":"Fedora"},"userList":[{"userName":"secretname"}]}`, nil)
	f.Runner.AddPrefixResponse("/fake/bin/virtctl fslist", `{"items":[{"mountPoint":"/run/media/secretname"}]}`, nil)
	f.Runner.AddPrefixResponse("/fake/bin/virtctl userlist", `{"items":[{"userName":"secretname"}]}`, nil)

	ask := func(login string, h http.Header) string {
		var info map[string]any
		if code := f.do(t, "GET", "/api/vms/vdi/desk-1/guestinfo", login, h, &info); code != 200 {
			t.Fatalf("%s: HTTP %d", login, code)
		}
		return mustJSON(t, info)
	}
	for _, login := range []string{"alice@example.com", "root@example.com"} {
		if got := ask(login, nil); !strings.Contains(got, "/run/media/secretname") {
			t.Errorf("%s does not get everything: %s", login, got)
		}
	}
	hidden := func(what, got string) {
		t.Helper()
		if strings.Contains(got, "secretname") || !strings.Contains(got, "Fedora") || !strings.Contains(got, "9.1") {
			t.Errorf("%s gets %s", what, got)
		}
	}
	hidden("somebody else", ask("bob@example.com", nil))
	hidden("a peer", ask("", http.Header{"Authorization": {"Bearer peer-secret"}}))
	t.Setenv("CORRAL_ADMINS", "")
	hidden("everybody without admins", ask("bob@example.com", nil))
}

func newGateRequest(login, ns, name, query string) *http.Request {
	r := httptest.NewRequest("GET", "/api/vnc/"+ns+"/"+name+"?"+query, nil)
	r.SetPathValue("ns", ns)
	r.SetPathValue("name", name)
	if login != "" {
		r.Header.Set("Tailscale-User-Login", login)
	}
	return r
}

func serveGate(r *http.Request) int {
	w := httptest.NewRecorder()
	open := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	peerServiceAuth(vdiConsoleGate(open)).ServeHTTP(w, r)
	return w.Code
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

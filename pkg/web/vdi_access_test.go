package web

import (
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/vdi"
)

var deskPool = vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "desk"}

func (f *vdiFixture) poolNames(t *testing.T, login string, header http.Header) []string {
	t.Helper()
	var pools []vdi.PoolStatus
	if code := f.do(t, "GET", "/api/vdi/pools", login, header, &pools); code != 200 {
		t.Fatalf("pools as %s: HTTP %d", login, code)
	}
	names := []string{}
	for _, p := range pools {
		names = append(names, p.Name)
	}
	return names
}

// The groups and the email of an OIDC sign-in count, and only next to its login.
func TestVDIAccess_ByGroupAndEmail(t *testing.T) {
	const oidc, path = "https://idp.example.com|7", "/api/vdi/pools/vm/vdi/desk/claim"
	f := newVDIFixture(t)
	f.cluster.SetAccess(deskPool, vdi.PoolAccess{Allow: []string{"group:design", "carol@example.com"}})
	group := http.Header{"Corral-User-Groups": {`["design"]`}}
	email := http.Header{"Tailscale-User-Email": {"Carol@example.com"}}
	for _, tc := range []struct {
		what, login string
		header      http.Header
		in          bool
	}{
		{"an OIDC login with the group", oidc, group, true},
		{"an OIDC login without it", oidc, nil, false},
		{"an OIDC login with the email", oidc, email, true},
		{"the login", "carol@example.com", nil, true},
		{"a tailnet login that sends the group", "bob@example.com", group, false},
		{"a tailnet login that sends the email", "bob@example.com", email, false},
		{"a login that looks like the group", "group:design", nil, false},
		{"an admin", "root@example.com", nil, true},
	} {
		if got := slices.Contains(f.poolNames(t, tc.login, tc.header), "desk"); got != tc.in {
			t.Errorf("%s sees the pool: %v", tc.what, got)
		}
		want := http.StatusNotFound
		if tc.in {
			want = http.StatusOK
		}
		if code := f.do(t, "POST", path, tc.login, tc.header, nil); code != want {
			t.Errorf("%s claims: HTTP %d, want %d", tc.what, code, want)
		}
		if tc.in {
			f.release(t, "root@example.com", vdiDesk1)
		}
	}
}

func TestVDIAccess_TaskLogKeepsTheNames(t *testing.T) {
	f := newVDIFixture(t)
	entries := func(login string) (out []TaskEntry) {
		t.Helper()
		if code := f.do(t, "GET", "/api/tasklog", login, nil, &out); code != 200 {
			t.Fatalf("task log: HTTP %d", code)
		}
		return out
	}
	f.claim(t, "alice@example.com")
	if len(entries("bob@example.com")) != 1 {
		t.Error("the claim in an open pool is not in the log")
	}
	f.release(t, "alice@example.com", vdiDesk1)
	resetActivity()

	f.cluster.SetAccess(deskPool, vdi.PoolAccess{Allow: []string{"alice@example.com"}})
	f.claim(t, "alice@example.com")
	if code := f.do(t, "POST", "/api/vdi/pools/vm/vdi/desk/claim", "bob@example.com", nil, nil); code != http.StatusNotFound {
		t.Errorf("bob claims: HTTP %d", code)
	}
	bob := entries("bob@example.com")
	if len(bob) != 1 || bob[0].User != "bob@example.com" || bob[0].Error != "pool not found: vm/vdi/desk" {
		t.Errorf("bob reads %+v", bob)
	}
	if got := entries("carol@example.com"); len(got) != 0 {
		t.Errorf("carol reads %+v", got)
	}
	if got := entries(""); len(got) != 0 {
		t.Errorf("a caller without a login reads %+v", got)
	}
	if got := entries("root@example.com"); len(got) != 2 {
		t.Errorf("the admin reads %+v", got)
	}
}

type echoDialer struct{}

func (echoDialer) Dial(_, _ string, _ kubevirt.Console) (net.Conn, error) {
	a, b := net.Pipe()
	go func() { _, _ = io.Copy(b, b) }()
	return a, nil
}

// Somebody who leaves the group keeps the screen that is open. The next
// connection is refused.
func TestVDIAccess_AnOpenScreenStays(t *testing.T) {
	f := newVDIFixture(t)
	orig := consoleDialer
	consoleDialer = echoDialer{}
	t.Cleanup(func() { consoleDialer = orig })
	f.cluster.SetAccess(deskPool, vdi.PoolAccess{Allow: []string{"alice@example.com"}})
	f.claim(t, "alice@example.com")
	dial := func() (*websocket.Conn, error) {
		cfg, err := websocket.NewConfig(wsURL(f.Server.URL)+"/api/vnc/vdi/desk-1", f.Server.URL)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Header.Set("Tailscale-User-Login", "alice@example.com")
		return websocket.DialConfig(cfg)
	}
	ws, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	f.waitDesktop(t, "alice@example.com", func(d vdi.Desktop) bool { return d.Connected })
	works := func(when string) {
		t.Helper()
		if err := ws.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := ws.Write([]byte("hello")); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		got := make([]byte, 5)
		if _, err := io.ReadFull(ws, got); err != nil || string(got) != "hello" {
			t.Fatalf("%s: %q, %v", when, got, err)
		}
	}
	works("while alice is on the list")

	f.cluster.SetAccess(deskPool, vdi.PoolAccess{Allow: []string{"group:design"}})
	if err := vdiBroker.Reconcile(); err != nil {
		t.Fatal(err)
	}
	works("after alice left")
	if second, err := dial(); err == nil {
		_ = second.Close()
		t.Error("alice connects again")
	}
	path := "/api/vdi/desktops/" + vdiDesk1.ID()
	for _, call := range []string{"GET /connect", "POST /start", "POST /update"} {
		method, action, _ := strings.Cut(call, " ")
		if code := f.do(t, method, path+action, "alice@example.com", nil, nil); code != http.StatusForbidden {
			t.Errorf("%s: HTTP %d, want 403", action, code)
		}
	}
	var d vdi.Desktop
	if code := f.do(t, "GET", path, "alice@example.com", nil, &d); code != 200 || d.AccessError == "" || !d.Connected {
		t.Errorf("the desktop = HTTP %d, %+v", code, d)
	}
	if f.cluster.Holder(vdiDesk1) != "alice@example.com" {
		t.Error("alice lost the claim")
	}
	works("still")
	if code := f.release(t, "root@example.com", vdiDesk1); code != http.StatusAccepted {
		t.Errorf("release: HTTP %d", code)
	}
}

// A desktop that signs its person in has the rule of its pool too.
func TestVDIAccess_WithAccounts(t *testing.T) {
	f := newAccountsFixture(t)
	f.Runner.AddResponse("kubectl config current-context", "here", nil)
	f.cluster.SetAccess(deskPool, vdi.PoolAccess{Allow: []string{"bob@example.com"}})
	for login, want := range map[string]int{"alice@example.com": 403, "bob@example.com": 403, "root@example.com": 200} {
		if got := gate(login, "vdi", "desk-1", "", false); got != want {
			t.Errorf("%s: HTTP %d, want %d", login, got, want)
		}
	}
}

func TestVDIAccess_ServerWithoutAdmins(t *testing.T) {
	f := newVDIFixture(t)
	t.Setenv("CORRAL_ADMINS", "")
	var err error
	if vdiBroker, err = newVDIBroker(); err != nil {
		t.Fatal(err)
	}
	f.cluster.SetAccess(deskPool, vdi.PoolAccess{Allow: []string{"alice@example.com"}})
	if code := f.do(t, "POST", "/api/vdi/pools/vm/vdi/desk/claim", "alice@example.com", nil, nil); code != http.StatusConflict {
		t.Errorf("claim: HTTP %d, want 409", code)
	}
}

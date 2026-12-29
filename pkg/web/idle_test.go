package web

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/vdi"
	"github.com/tuna-os/corral/pkg/vdi/vditest"
)

// The idle time of a desktop (#957) with real consoles and a clock that the test
// moves. The policy has its own tests in pkg/vdi.

type movedClock struct {
	mu    sync.Mutex
	ahead time.Duration
}

func (c *movedClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.ahead)
}

func (c *movedClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ahead += d
}

func withIdleTime(t *testing.T, after time.Duration, pools ...vdi.PoolRef) *movedClock {
	t.Helper()
	now, times, clk := vdiNow, vdiPoolTimes, &movedClock{}
	vdiNow = clk.now
	vdiPoolTimes = func(string) (map[vdi.PoolRef]vdi.PoolTimes, error) {
		out := map[vdi.PoolRef]vdi.PoolTimes{}
		for _, p := range pools {
			out[p] = vdi.PoolTimes{Idle: after}
		}
		return out, nil
	}
	t.Cleanup(func() { vdiNow, vdiPoolTimes = now, times })
	return clk
}

const idlePath = "/api/vdi/desktops/vm/vdi/desk-1/idle"

func (f *vdiFixture) idle(t *testing.T, method, login string) (s vdi.IdleStatus) {
	t.Helper()
	if code := f.do(t, method, idlePath, login, nil, &s); code != http.StatusOK {
		t.Fatalf("%s %s: HTTP %d", method, idlePath, code)
	}
	return s
}

func TestIdle_NoticeInputAndClose(t *testing.T) {
	t.Setenv("CORRAL_VDI_DISCONNECT_GRACE", "15m")
	clk := withIdleTime(t, 30*time.Minute, vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "desk"})
	f := newVDIFixture(t)
	f.claim(t, alice)
	ws, guest := f.consoleTo(t, "/api/vnc/vdi/desk-1", alice, nil)
	before, after := recorded(t, "novnc-qemu.txt", 3000)
	send(t, ws, before)
	guest.expect(t, before)
	pass := func(d time.Duration) {
		t.Helper()
		clk.advance(d)
		if err := vdiBroker.Reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	pass(0)
	if s := f.idle(t, "GET", alice); !s.Desktop || s.After != 1800 || s.NoticeIn == nil || s.ClosesIn != nil {
		t.Fatalf("in use: %+v", s)
	}
	pass(30 * time.Minute)
	if s := f.idle(t, "GET", alice); s.ClosesIn == nil {
		t.Fatalf("unused: %+v", s)
	}
	// Keys and the mouse in the guest cancel it.
	time.Sleep(5 * time.Millisecond)
	send(t, ws, after)
	guest.expect(t, after)
	deadline := time.Now().Add(5 * time.Second)
	for f.idle(t, "GET", alice).ClosesIn != nil {
		if time.Now().After(deadline) {
			t.Fatal("input in the guest did not cancel the notice")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// And so does the page, for the person of the desktop only.
	pass(30*time.Minute + time.Second)
	if code := f.do(t, "POST", idlePath, "bob@example.com", nil, nil); code != http.StatusForbidden {
		t.Fatalf("bob: HTTP %d", code)
	}
	if s := f.idle(t, "GET", alice); s.ClosesIn == nil {
		t.Fatalf("the second notice: %+v", s)
	}
	if s := f.idle(t, "POST", alice); s.ClosesIn != nil {
		t.Fatalf("after the answer: %+v", s)
	}
	// Nobody comes: the console closes, with nothing read from it here.
	pass(30*time.Minute + time.Second)
	pass(vdi.IdleNotice)
	if _, err := io.Copy(io.Discard, ws); err != nil && !errors.Is(err, net.ErrClosed) && !strings.Contains(err.Error(), "reset") {
		t.Fatalf("the console did not end: %v", err)
	}
	f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return !d.Connected })
	if s := f.idle(t, "GET", alice); !s.Closed || s.Released || s.Grace != 900 {
		t.Fatalf("closed: %+v", s)
	}
	pass(15*time.Minute + time.Second)
	if f.cluster.Running(vdiDesk1) || f.cluster.Holder(vdiDesk1) != alice {
		t.Fatal("the desktop did not stop, or alice lost it")
	}
}

// displayEnd is a console on Corral's display, which the desktop apps use.
type displayEnd struct {
	net.Conn
	ago func() (time.Duration, error)
}

func (d displayEnd) SinceInput(context.Context) (time.Duration, error) { return d.ago() }

func TestIdle_TheDisplayOfAnApp(t *testing.T) {
	clk := withIdleTime(t, 30*time.Minute, vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "desk"})
	f := newVDIFixture(t)
	f.claim(t, alice)
	var mu sync.Mutex
	used, asked := clk.now(), 0
	f.displayOf = func(c net.Conn) net.Conn {
		return displayEnd{c, func() (time.Duration, error) {
			mu.Lock()
			defer mu.Unlock()
			asked++
			return clk.now().Sub(used), nil
		}}
	}
	ws, guest := f.consoleTo(t, "/api/rdp/vdi/desk-1", alice, nil)
	send(t, ws, x224OffersTLS)
	guest.expect(t, x224OffersTLS) // the console is there now
	pass := func(d time.Duration) vdi.IdleStatus {
		t.Helper()
		clk.advance(d)
		if err := vdiBroker.Reconcile(); err != nil {
			t.Fatal(err)
		}
		return f.idle(t, "GET", alice)
	}
	if s := pass(29 * time.Minute); s.NoticeIn == nil || asked != 0 {
		t.Fatalf("%+v, asked %d times", s, asked)
	}
	mu.Lock()
	used = clk.now()
	mu.Unlock()
	if s := pass(2 * time.Minute); s.ClosesIn != nil || asked != 1 {
		t.Fatalf("used in the app: %+v, asked %d times", s, asked)
	}
	if s := pass(30 * time.Minute); s.ClosesIn == nil {
		t.Fatalf("unused: %+v", s)
	}
	if s := f.idle(t, "POST", alice); s.ClosesIn != nil {
		t.Fatalf("the app says that somebody is there: %+v", s)
	}
	pass(31 * time.Minute)
	pass(vdi.IdleNotice)
	f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return !d.Connected })
	if s := f.idle(t, "GET", alice); !s.Closed {
		t.Fatalf("closed: %+v", s)
	}
}

// A guest that is no desktop of the broker is no error: a page asks about each
// console that it opens.
func TestIdle_NoDesktop(t *testing.T) {
	f := newVDIFixture(t)
	for what, path := range map[string]string{
		"nobody has it":   idlePath,
		"other namespace": "/api/vdi/desktops/vm/default/web/idle",
		"other cluster":   idlePath + "?context=elsewhere",
	} {
		var s vdi.IdleStatus
		if code := f.do(t, "GET", path, alice, nil, &s); code != http.StatusOK || s.Desktop {
			t.Errorf("%s: HTTP %d, %+v", what, code, s)
		}
	}
	f.claim(t, alice)
	if code := f.do(t, "GET", idlePath, "bob@example.com", nil, nil); code != http.StatusForbidden {
		t.Errorf("bob: HTTP %d", code)
	}
	var s vdi.IdleStatus
	if code := f.do(t, "GET", idlePath, "", nil, &s); code != http.StatusOK || s.Desktop {
		t.Errorf("no identity: HTTP %d, %+v", code, s)
	}
	if code := f.do(t, "POST", idlePath, "", nil, nil); code != http.StatusUnauthorized {
		t.Errorf("POST without an identity: HTTP %d", code)
	}
	vdiBroker = nil
	if code := f.do(t, "GET", idlePath, alice, nil, &s); code != http.StatusOK || s.Desktop {
		t.Errorf("broker off: HTTP %d, %+v", code, s)
	}
}

// demoGuest is a guest with a black screen that answers every client.
type demoGuest struct{}

func (demoGuest) Dial(string, string, kubevirt.Console) (net.Conn, error) {
	server, guest := net.Pipe()
	go func() { answerDemoVNC(guest); _ = guest.Close() }()
	return server, nil
}

// TestIdleServer is no test. It is the server of e2e/idle.spec.js: the dashboard
// with the demo fleet, a broker on an in-memory cluster, and a clock that
// POST /test/advance?by=30m moves. It runs until POST /test/stop.
func TestIdleServer(t *testing.T) {
	addr := os.Getenv("CORRAL_E2E_IDLE_SERVER")
	if addr == "" {
		t.Skip("CORRAL_E2E_IDLE_SERVER is not set")
	}
	pool := vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "corral-vms", Name: "desk"}
	clk := withIdleTime(t, 30*time.Minute, pool)
	t.Setenv("CORRAL_VDI_BROKER", "1")
	t.Setenv("CORRAL_VDI_DISCONNECT_GRACE", "15m") // the notice names it
	t.Setenv("CORRAL_VDI_NAMESPACES", pool.Namespace)
	t.Setenv("CORRAL_ADMINS", "root@e2e")
	cluster := vditest.New(clk.now)
	cluster.AddPoolOf(pool, vdi.PoolModePersistent, "web-prod", "db-prod", "builder")
	vdiCluster, consoleDialer = cluster, demoGuest{}
	EnableDemo()
	demoEnabled = false // the consoles go through the relay
	mux, err := newMux()
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Addr: addr, ReadHeaderTimeout: 10 * time.Second}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/test/stop":
			go func() { _ = server.Shutdown(context.Background()) }()
			return
		case "/test/advance":
		default:
			mux.ServeHTTP(w, r)
			return
		}
		q, _ := url.ParseQuery(r.URL.RawQuery)
		d, err := time.ParseDuration(q.Get("by"))
		if err == nil {
			clk.advance(d)
			err = vdiBroker.Reconcile()
		}
		if err != nil {
			errResp(w, http.StatusInternalServerError, err)
		}
	})
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}

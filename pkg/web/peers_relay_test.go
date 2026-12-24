package web

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/types"
	"golang.org/x/net/websocket"
)

// relayTo registers a token-gated peer that answers with h, and returns this
// server's URL for the VM "desk" in the peer's namespace corral-vms. kind is
// the route: "vms" or a console.
func relayTo(t *testing.T, h http.HandlerFunc) func(kind string) string {
	t.Helper()
	isolatedPeerHome(t)
	peer := httptest.NewServer(h)
	t.Cleanup(peer.Close)
	if err := config.SetPeerWithToken("hub-b", peer.URL, "s3cret"); err != nil {
		t.Fatal(err)
	}
	fx := NewTestFixture()
	t.Cleanup(fx.Close)
	ns := "peer-" + base64.RawURLEncoding.EncodeToString([]byte("hub-b\x00corral-vms"))
	return func(kind string) string { return fx.Server.URL + "/api/" + kind + "/" + ns + "/desk" }
}

// The listing gives up on a slow peer after a few seconds. A relayed request
// must not: an export streams for as long as the disk is large.
func TestPeerRelay_HasNoTotalTimeout(t *testing.T) {
	if peerRelayClient == peerHTTPClient || peerRelayClient.Timeout != 0 {
		t.Fatalf("the relay client gives up after %s, body included", peerRelayClient.Timeout)
	}
	old := peerHTTPClient.Timeout
	peerHTTPClient.Timeout = 50 * time.Millisecond
	t.Cleanup(func() { peerHTTPClient.Timeout = old })

	target := relayTo(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="desk.img.gz"`)
		w.Header().Set("Content-Length", "8")
		_, _ = io.WriteString(w, "disk")
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, "data")
	})
	resp := mustGet(t, target("vms")+"/export")
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "diskdata" {
		t.Errorf("export = %q, %v, want the whole disk", body, err)
	}
	if resp.ContentLength != 8 || resp.Header.Get("Content-Disposition") != `attachment; filename="desk.img.gz"` {
		t.Errorf("length %d, headers %v: want the peer's length and file name", resp.ContentLength, resp.Header)
	}
}

// Without a length only a broken connection tells the client that the file it
// has is not complete.
func TestPeerRelay_BreaksTheConnectionWhenThePeerDoes(t *testing.T) {
	target := relayTo(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 1<<20)) // enough to reach the client
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	resp := mustGet(t, target("vms")+"/export")
	defer func() { _ = resp.Body.Close() }()
	if body, err := io.ReadAll(resp.Body); err == nil {
		t.Errorf("the cut export of %d bytes looks complete", len(body))
	}
}

// "hub-b" is this server's label for a VM whose peer reported no context. The
// peer does not know it. Every other context is the peer's own.
func TestPeerRelay_SendsThePeersOwnContext(t *testing.T) {
	queries := make(chan string, 1)
	console := websocket.Handler(func(c *websocket.Conn) { queries <- c.Request().URL.RawQuery })
	own := false
	target := relayTo(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/inventory":
			vm := types.VM{Name: "desk", Namespace: "corral-vms", Backend: "kubevirt"}
			if own {
				vm.Context = "hub-b"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"vms": []types.VM{vm}})
		case strings.HasPrefix(r.URL.Path, "/api/vnc/"):
			console.ServeHTTP(w, r)
		default:
			queries <- r.URL.RawQuery
		}
	})
	for _, tc := range []struct {
		name                    string
		own                     bool // the peer has a context that is called hub-b
		query, rest, forConsole string
	}{
		{"this server's label", false, "context=hub-b", "", ""},
		{"the label with another parameter", false, "context=hub-b&format=qcow2", "format=qcow2", ""},
		{"a context of the peer", false, "context=prod", "context=prod", "context=prod"},
		{"a context of the peer with the peer's name", true, "context=hub-b", "context=hub-b", "context=hub-b"},
		{"none", false, "", "", ""},
		{"a bridge parameter only", false, "x=1", "x=1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			own = tc.own
			fetchPeerVMs(t.Context())
			resp := mustGet(t, target("vms")+"/events?"+tc.query)
			_ = resp.Body.Close()
			if got := <-queries; got != tc.rest {
				t.Errorf("REST call relayed with %q, want %q", got, tc.rest)
			}
			u, err := url.Parse(target("vnc"))
			if err != nil {
				t.Fatal(err)
			}
			ws, err := websocket.Dial("ws://"+u.Host+u.Path+"?"+tc.query, "", "http://"+u.Host)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ws.Close() }()
			select {
			case got := <-queries:
				if got != tc.forConsole {
					t.Errorf("console relayed with %q, want %q", got, tc.forConsole)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the console never reached the peer")
			}
		})
	}
}

// A peer that accepts the connection and never answers must not hold the
// console open for ever.
func TestPeerConsole_GivesUpOnASilentPeer(t *testing.T) {
	old := peerConsoleTimeout
	peerConsoleTimeout = 100 * time.Millisecond
	t.Cleanup(func() { peerConsoleTimeout = old })
	ln, err := net.Listen("tcp", "127.0.0.1:0") // the kernel accepts; nobody answers
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	isolatedPeerHome(t)
	if err := config.SetPeer("silent", "http://"+ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	fx := NewTestFixture()
	defer fx.Close()
	ns := "peer-" + base64.RawURLEncoding.EncodeToString([]byte("silent\x00corral-vms"))
	ws, err := websocket.Dial(wsURL(fx.Server.URL)+"/api/vnc/"+ns+"/desk", "", fx.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	if err := ws.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Read(make([]byte, 1)); err != io.EOF {
		t.Errorf("read = %v, want the console closed", err)
	}
}

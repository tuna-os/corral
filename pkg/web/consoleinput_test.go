package web

import (
	"bytes"
	"crypto/tls"
	"encoding/asn1"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/vdi"
)

// What corral web finds out about the use of a desktop while it relays its
// console (#957). The parsers have their own tests in pkg/consoleinput.

// recorded returns what a real client sent before and after a moment, in
// milliseconds. See pkg/consoleinput/testdata.
func recorded(t *testing.T, name string, moment int) (before, after []byte) {
	t.Helper()
	raw, err := os.ReadFile("../consoleinput/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		at, text, _ := strings.Cut(line, " ")
		ms, err := strconv.Atoi(at)
		if err != nil {
			continue // a comment
		}
		data, err := hex.DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		if ms < moment {
			before = append(before, data...)
		} else {
			after = append(after, data...)
		}
	}
	return before, after
}

// guest is the far end of a console. It keeps what arrives.
type guestEnd struct{ conn net.Conn }

func (g guestEnd) expect(t *testing.T, want []byte) {
	t.Helper()
	got := make([]byte, len(want))
	_ = g.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(g.conn, got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the guest did not get the bytes that the client sent (%v)", err)
	}
}

func (f *vdiFixture) consoleTo(t *testing.T, path, login string, header http.Header) (*websocket.Conn, guestEnd) {
	t.Helper()
	serverSide, guestSide := net.Pipe()
	orig := consoleDialer
	var conn net.Conn = serverSide
	if f.displayOf != nil {
		conn = f.displayOf(conn)
	}
	consoleDialer = &fakeConsoleDialer{conn: conn}
	t.Cleanup(func() { consoleDialer = orig })
	cfg, err := websocket.NewConfig(wsURL(f.Server.URL)+path, f.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		cfg.Header[k] = v
	}
	if login != "" {
		cfg.Header.Set("Tailscale-User-Login", login)
	}
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ws.PayloadType = websocket.BinaryFrame
	t.Cleanup(func() { _ = ws.Close(); _ = guestSide.Close() })
	return ws, guestEnd{guestSide}
}

func send(t *testing.T, ws *websocket.Conn, data []byte) {
	t.Helper()
	if _, err := ws.Write(data); err != nil {
		t.Fatal(err)
	}
}

const alice = "alice@example.com"

func TestConsoleInput_VNC(t *testing.T) {
	f := newVDIFixture(t)
	f.claim(t, alice)
	ws, guest := f.consoleTo(t, "/api/vnc/vdi/desk-1", alice, nil)
	before, after := recorded(t, "novnc-qemu.txt", 3000)

	send(t, ws, before)
	guest.expect(t, before)
	d := f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.LastInputAt != nil })
	opened := *d.LastInputAt

	time.Sleep(5 * time.Millisecond)
	send(t, ws, before[14:]) // everything after the sign-in, once more
	guest.expect(t, before[14:])
	if d := f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return true }); !d.LastInputAt.Equal(opened) {
		t.Fatalf("what the client sends by itself counts: %v, %v", d.LastInputAt, opened)
	}

	send(t, ws, after)
	guest.expect(t, after)
	f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.LastInputAt.After(opened) })

	send(t, ws, []byte("this is not VNC"))
	guest.expect(t, []byte("this is not VNC"))
	f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.InputUnknown && d.LastInputAt == nil })
}

func TestConsoleInput_RDPInTheBrowser(t *testing.T) {
	f := newVDIFixture(t)
	f.claim(t, alice)
	ws, guest := f.consoleTo(t, "/api/rdp/vdi/desk-1?rdcleanpath=1", alice, nil)
	cert, _ := generateTestCert(t)
	inside := make(chan net.Conn, 1)
	go func() {
		answerWith(t, guest.conn, x224OffersTLS, x224ChoosesTLS)
		c := tls.Server(guest.conn, &tls.Config{Certificates: []tls.Certificate{cert}})
		if err := c.Handshake(); err != nil {
			t.Errorf("handshake: %v", err)
		}
		inside <- c
	}()
	req, err := asn1.Marshal(rdCleanPathRequest{Version: rdCleanPathVersion, ProxyAuth: "corral", X224: x224OffersTLS})
	if err != nil {
		t.Fatal(err)
	}
	send(t, ws, req)
	var res rdCleanPathResponse
	receive(t, ws, &res)
	guest = guestEnd{<-inside}

	before, after := recorded(t, "ironrdp-xrdp.txt", 4000)
	send(t, ws, before)
	guest.expect(t, before)
	d := f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.LastInputAt != nil })
	opened := *d.LastInputAt
	send(t, ws, after)
	guest.expect(t, after)
	f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.LastInputAt != nil && d.LastInputAt.After(opened) })
}

func TestConsoleInput_Terminal(t *testing.T) {
	f := newVDIFixture(t)
	f.claim(t, alice)
	stubConsole(t, "virtctl")
	f.Runner.AddResponseKV("kubectl", []string{"get", "vm", "desk-1", "-n", "vdi", "-o", "name"}, "vm.kubevirt.io/desk-1", nil)
	ws, _ := f.consoleTo(t, "/api/tty/vdi/desk-1", alice, nil)
	echo := func(s string) {
		send(t, ws, []byte(s))
		got := make([]byte, len(s))
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.ReadFull(ws, got); err != nil || string(got) != s {
			t.Fatalf("echo %q, %v", got, err)
		}
	}
	echo("\x1b[24;80R") // xterm.js answers a program
	d := f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.LastInputAt != nil })
	opened := *d.LastInputAt
	time.Sleep(5 * time.Millisecond)
	echo("ls\r")
	f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.LastInputAt.After(opened) })
}

// These are relayed as before, and the desktop counts as used.
func TestConsoleInput_Unknown(t *testing.T) {
	before, _ := recorded(t, "novnc-qemu.txt", 3000)
	t.Run("raw RDP", func(t *testing.T) {
		f := newVDIFixture(t)
		f.claim(t, alice)
		ws, guest := f.consoleTo(t, "/api/rdp/vdi/desk-1", alice, nil)
		send(t, ws, x224OffersNLA)
		guest.expect(t, x224OffersNLA)
		f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.Connected && d.InputUnknown && d.LastInputAt == nil })
	})
	t.Run("a peer relays it", func(t *testing.T) {
		f := newVDIFixture(t)
		f.claim(t, alice)
		t.Setenv("CORRAL_PEER_TOKEN", "secret")
		ws, guest := f.consoleTo(t, "/api/vnc/vdi/desk-1", "", http.Header{"Authorization": {"Bearer secret"}})
		send(t, ws, before)
		guest.expect(t, before)
		f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.Connected && d.InputUnknown })
	})
	t.Run("one of two consoles", func(t *testing.T) {
		f := newVDIFixture(t)
		f.claim(t, alice)
		vnc, guest := f.consoleTo(t, "/api/vnc/vdi/desk-1", alice, nil)
		send(t, vnc, before)
		guest.expect(t, before)
		f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.LastInputAt != nil })
		rdp, _ := f.consoleTo(t, "/api/rdp/vdi/desk-1", alice, nil)
		f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.InputUnknown })
		_ = rdp.Close()
		f.waitDesktop(t, alice, func(d vdi.Desktop) bool { return d.LastInputAt != nil && !d.InputUnknown })
	})
}

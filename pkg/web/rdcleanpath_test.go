package web

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"io"
	"math/big"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/config"
)

// Packets as RDP peers send them. The offers and the choice are in the last
// four bytes: 1 is TLS, 2 is network level authentication.
var (
	x224OffersNLA  = mustHex("030000130ee000000000000100080003000000")
	x224OffersTLS  = mustHex("030000130ee000000000000100080001000000")
	x224ChoosesNLA = mustHex("030000130ed000001234000200080002000000")
	x224ChoosesTLS = mustHex("030000130ed000001234000200080001000000")
	x224Refuses    = mustHex("030000130ed000001234000300080005000000")
	x224OldGuest   = mustHex("0300000b06d00000123400")
)

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// rdcpSession is one browser session against a guest that `guest` plays.
func rdcpSession(t *testing.T, x224 []byte, guest func(net.Conn)) *websocket.Conn {
	t.Helper()
	fx := NewTestFixture()
	t.Cleanup(fx.Close)

	serverSide, guestSide := net.Pipe()
	fake := &fakeConsoleDialer{conn: serverSide}
	if guest == nil {
		fake = &fakeConsoleDialer{err: net.ErrClosed}
	} else {
		go guest(guestSide)
	}
	orig := consoleDialer
	consoleDialer = fake
	t.Cleanup(func() { consoleDialer = orig })

	ws, err := websocket.Dial(wsURL(fx.Server.URL)+"/api/rdp/tailvm/winvm?rdcleanpath=1", "", fx.Server.URL)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	ws.PayloadType = websocket.BinaryFrame

	req, err := asn1.Marshal(rdCleanPathRequest{
		Version: rdCleanPathVersion, Destination: "elsewhere:3389", ProxyAuth: "corral", X224: x224,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Write(req); err != nil {
		t.Fatalf("send the request: %v", err)
	}
	return ws
}

// answerWith reads the connection request and answers with reply.
func answerWith(t *testing.T, conn net.Conn, want, reply []byte) {
	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, want) {
		t.Errorf("guest got %x (%v), want %x", got, err, want)
	}
	_, _ = conn.Write(reply)
}

func receive(t *testing.T, ws *websocket.Conn, into any) {
	t.Helper()
	var raw []byte
	if err := websocket.Message.Receive(ws, &raw); err != nil {
		t.Fatalf("receive: %v", err)
	}
	if rest, err := asn1.Unmarshal(raw, into); err != nil || len(rest) > 0 {
		t.Fatalf("decode %x: %v, %d bytes left", raw, err, len(rest))
	}
}

func TestRDCleanPath_RelaysInsideTLS(t *testing.T) {
	cert, der := generateTestCert(t)
	ws := rdcpSession(t, x224OffersNLA, func(conn net.Conn) {
		answerWith(t, conn, x224OffersNLA, x224ChoosesNLA)
		guest := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
		buf := make([]byte, 5)
		if _, err := io.ReadFull(guest, buf); err != nil {
			t.Errorf("guest read: %v", err)
		}
		_, _ = guest.Write(append([]byte("re: "), buf...))
	})

	var res rdCleanPathResponse
	receive(t, ws, &res)
	if res.Version != rdCleanPathVersion || !bytes.Equal(res.X224, x224ChoosesNLA) || res.ServerAddr != "winvm" {
		t.Errorf("response = %+v", res)
	}
	if len(res.CertChain) != 1 || !bytes.Equal(res.CertChain[0], der) {
		t.Error("the response does not carry the guest's certificate")
	}

	if _, err := ws.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 9)
	if _, err := io.ReadFull(ws, got); err != nil || string(got) != "re: hello" {
		t.Errorf("relayed %q (%v), want %q", got, err, "re: hello")
	}
}

// A peer Corral only relays the raw stream, so this one does the rest.
func TestRDCleanPath_GuestOnAPeer(t *testing.T) {
	cert, der := generateTestCert(t)
	path := make(chan string, 1)
	peer := httptest.NewServer(websocket.Handler(func(ws *websocket.Conn) {
		path <- ws.Request().URL.String()
		ws.PayloadType = websocket.BinaryFrame
		answerWith(t, ws, x224OffersNLA, x224ChoosesNLA)
		_ = tls.Server(ws, &tls.Config{Certificates: []tls.Certificate{cert}}).Handshake()
	}))
	defer peer.Close()
	t.Setenv("HOME", t.TempDir())
	if err := config.SetPeer("cluster-a", peer.URL); err != nil {
		t.Fatal(err)
	}
	fx := NewTestFixture()
	defer fx.Close()

	ns := "peer-" + base64.RawURLEncoding.EncodeToString([]byte("cluster-a\x00corral-vms"))
	ws, err := websocket.Dial(wsURL(fx.Server.URL)+"/api/rdp/"+ns+"/desk?rdcleanpath=1", "", fx.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.Close() }()
	_ = ws.SetDeadline(time.Now().Add(5 * time.Second))
	ws.PayloadType = websocket.BinaryFrame
	req, _ := asn1.Marshal(rdCleanPathRequest{Version: rdCleanPathVersion, X224: x224OffersNLA})
	if _, err := ws.Write(req); err != nil {
		t.Fatal(err)
	}
	var res rdCleanPathResponse
	receive(t, ws, &res)
	if len(res.CertChain) != 1 || !bytes.Equal(res.CertChain[0], der) {
		t.Error("the response does not carry the guest's certificate")
	}
	if got := <-path; got != "/api/rdp/corral-vms/desk" {
		t.Errorf("the peer was asked for %s", got)
	}
}

func TestRDCleanPath_Errors(t *testing.T) {
	reply := func(request, answer []byte) func(*testing.T) func(net.Conn) {
		return func(t *testing.T) func(net.Conn) {
			return func(conn net.Conn) { answerWith(t, conn, request, answer); _ = conn.Close() }
		}
	}
	for _, tc := range []struct {
		name    string
		request []byte
		guest   func(*testing.T) func(net.Conn)
		code    int
		x224    []byte
	}{
		{"no connection", x224OffersNLA, nil, rdCleanPathUnreachable, nil},
		{"port closed in the guest", x224OffersNLA, reply(x224OffersNLA, nil), rdCleanPathUnreachable, nil},
		{"something else on the port", x224OffersNLA, reply(x224OffersNLA, []byte("SSH-2.0-OpenSSH\r\n")), rdCleanPathUnreachable, nil},
		{"guest refuses", x224OffersTLS, reply(x224OffersTLS, x224Refuses), rdCleanPathNegotiation, x224Refuses},
		{"guest without TLS", x224OffersNLA, reply(x224OffersNLA, x224OldGuest), rdCleanPathNegotiation, x224OldGuest},
		{"guest wants plain TLS", x224OffersNLA, reply(x224OffersNLA, x224ChoosesTLS), rdCleanPathPlainTLS, nil},
		{"TLS fails", x224OffersTLS, reply(x224OffersTLS, x224ChoosesTLS), rdCleanPathTLSFailed, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var guest func(net.Conn)
			if tc.guest != nil {
				guest = tc.guest(t)
			}
			var res rdCleanPathError
			receive(t, rdcpSession(t, tc.request, guest), &res)
			if res.Error.Code != tc.code || !bytes.Equal(res.X224, tc.x224) {
				t.Errorf("error = %+v, want code %d and answer %x", res, tc.code, tc.x224)
			}
		})
	}
}

// The encoding must be IronRDP's, not only one that this file can read back.
func TestRDCleanPath_Encoding(t *testing.T) {
	pdu, err := asn1.Marshal(rdCleanPathResponse{
		Version: rdCleanPathVersion, X224: []byte{1}, CertChain: [][]byte{{2}, {3}}, ServerAddr: "a",
	})
	if want := "301aa00402020d3ea603040101a7083006040102040103a9030c0161"; err != nil || hex.EncodeToString(pdu) != want {
		t.Errorf("response = %x (%v), want %s", pdu, err, want)
	}
	pdu, err = asn1.Marshal(rdCleanPathError{Version: rdCleanPathVersion, Error: rdCleanPathErrorDetail{Code: rdCleanPathUnreachable}})
	if want := "300fa00402020d3ea1073005a003020167"; err != nil || hex.EncodeToString(pdu) != want {
		t.Errorf("error = %x (%v), want %s", pdu, err, want)
	}
}

func TestReadRDCleanPathRequest_Rejects(t *testing.T) {
	for name, raw := range map[string]string{
		"not DER":            "16030100",
		"endless length":     "3080",
		"huge length":        "3084ffffffff",
		"cut short":          "3010a004",
		"another version":    "3006a00402020d3f",
		"no RDP packet":      "3006a00402020d3e",
		"wrong inner fields": "30020500",
	} {
		if req, err := readRDCleanPathRequest(bytes.NewReader(mustHex(raw))); err == nil {
			t.Errorf("%s: accepted as %+v", name, req)
		}
	}
}

func TestX224Offered(t *testing.T) {
	cookie := "0300002a25e00000000000" + hex.EncodeToString([]byte("Cookie: mstshash=ab\r\n")) + "0100080003000000"
	for raw, want := range map[string]uint32{
		hex.EncodeToString(x224OffersNLA): 3,
		hex.EncodeToString(x224OffersTLS): 1,
		cookie:                            3,
		"0300000b06e00000000000":          0,
	} {
		if got := x224Offered(mustHex(raw)); got != want {
			t.Errorf("x224Offered(%s) = %d, want %d", raw, got, want)
		}
	}
}

func generateTestCert(t *testing.T) (tls.Certificate, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, der
}

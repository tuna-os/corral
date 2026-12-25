package web

import (
	"crypto/tls"
	"encoding/asn1"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/consoleinput"
)

// RDCleanPath is Devolutions' protocol for RDP in a browser. A browser cannot
// open a TCP connection or do TLS with the guest, so the proxy does both:
//
//	browser → proxy  request: the first RDP packet (X.224 connection request)
//	proxy → guest    that packet, then the guest's answer, then TLS
//	proxy → browser  response: the guest's answer and its certificates
//	then             the proxy relays what is inside the TLS connection
//
// Each message is one DER-encoded structure with explicit context tags. See
// https://github.com/Devolutions/IronRDP/tree/master/crates/ironrdp-rdcleanpath
// and docs/adr/0002-browser-rdp-via-ironrdp.md.

const (
	rdCleanPathVersion = 3390 // VERSION_1

	rdCleanPathNegotiation = 2   // the guest refused; its answer is included
	rdCleanPathUnreachable = 103 // nothing answers RDP on the guest
	rdCleanPathTLSFailed   = 105
	// Corral's own code, from the range that the protocol leaves to proxies.
	// console/rdp.js knows it too.
	rdCleanPathPlainTLS = 0x4000

	rdCleanPathMaxRequest = 64 << 10
)

// rdCleanPathTimeout limits everything before the relay starts.
var rdCleanPathTimeout = 20 * time.Second

type rdCleanPathRequest struct {
	Version     int    `asn1:"explicit,tag:0"`
	Destination string `asn1:"explicit,optional,utf8,tag:2"`
	ProxyAuth   string `asn1:"explicit,optional,utf8,tag:3"`
	ServerAuth  string `asn1:"explicit,optional,utf8,tag:4"`
	PCB         string `asn1:"explicit,optional,utf8,tag:5"`
	X224        []byte `asn1:"explicit,optional,tag:6"`
}

type rdCleanPathResponse struct {
	Version    int      `asn1:"explicit,tag:0"`
	X224       []byte   `asn1:"explicit,tag:6"`
	CertChain  [][]byte `asn1:"explicit,tag:7"`
	ServerAddr string   `asn1:"explicit,utf8,tag:9"`
}

type rdCleanPathError struct {
	Version int                    `asn1:"explicit,tag:0"`
	Error   rdCleanPathErrorDetail `asn1:"explicit,tag:1"`
	X224    []byte                 `asn1:"explicit,optional,omitempty,tag:6"`
}

type rdCleanPathErrorDetail struct {
	Code     int `asn1:"explicit,tag:0"`
	TLSAlert int `asn1:"explicit,optional,tag:3"`
}

// rdCleanPathBridge serves one in-browser RDP session. rdpBridge closes ws.
//
// The guest comes from the URL, which the access checks have seen. The
// destination and the token in the request are not used.
func rdCleanPathBridge(ws *websocket.Conn) {
	ws.PayloadType = websocket.BinaryFrame
	fail := func(e rdCleanPathErrorDetail, x224 []byte) {
		pdu, err := asn1.Marshal(rdCleanPathError{Version: rdCleanPathVersion, Error: e, X224: x224})
		if err == nil {
			_, err = ws.Write(pdu)
		}
		if err != nil {
			slog.WarnContext(ws.Request().Context(), "tell the browser why RDP failed", "code", e.Code, "error", err)
		}
	}

	idle := time.AfterFunc(rdCleanPathTimeout, func() { _ = ws.Close() })
	req, err := readRDCleanPathRequest(ws)
	idle.Stop()
	if err != nil {
		return
	}

	conn, err := dialRDP(ws)
	if err != nil {
		fail(rdCleanPathErrorDetail{Code: rdCleanPathUnreachable}, nil)
		return
	}
	defer func() { _ = conn.Close() }()
	slow := time.AfterFunc(rdCleanPathTimeout, func() { _ = conn.Close() })
	defer slow.Stop()

	if _, err := conn.Write(req.X224); err != nil {
		fail(rdCleanPathErrorDetail{Code: rdCleanPathUnreachable}, nil)
		return
	}
	// A port-forward accepts the connection before it knows that nothing
	// listens in the guest, so "unreachable" can also show up here.
	answer, err := readTPKT(conn)
	if err != nil {
		fail(rdCleanPathErrorDetail{Code: rdCleanPathUnreachable}, nil)
		return
	}
	chosen := x224Chosen(answer)
	if chosen == 0 {
		fail(rdCleanPathErrorDetail{Code: rdCleanPathNegotiation}, answer)
		return
	}
	// iron-remote-desktop-rdp 0.9.0 offers network level authentication, and
	// if the guest wants plain TLS, as xrdp does, it does not ask the guest to
	// use the password: the operator would have to type it twice. The page
	// connects again without the offer, and then it does ask. IronRDP #2911
	// fixes this. Remove this check when a release has that fix.
	if chosen == x224TLS && x224Offered(req.X224)&^x224TLS != 0 {
		fail(rdCleanPathErrorDetail{Code: rdCleanPathPlainTLS}, nil)
		return
	}

	// Guests make their own certificates, so there is no authority to check
	// them against. The browser gets the certificate: with network level
	// authentication, IronRDP ties the sign-in to its key.
	tlsConn := tls.Client(conn, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec
	if err := tlsConn.Handshake(); err != nil {
		detail := rdCleanPathErrorDetail{Code: rdCleanPathTLSFailed}
		var alert tls.AlertError
		if errors.As(err, &alert) {
			detail.TLSAlert = int(alert)
		}
		fail(detail, nil)
		return
	}
	defer func() { _ = tlsConn.Close() }()
	slow.Stop()

	res := rdCleanPathResponse{Version: rdCleanPathVersion, X224: answer, ServerAddr: ws.Request().PathValue("name")}
	for _, cert := range tlsConn.ConnectionState().PeerCertificates {
		res.CertChain = append(res.CertChain, cert.Raw)
	}
	pdu, err := asn1.Marshal(res)
	if err != nil {
		return
	}
	if _, err := ws.Write(pdu); err != nil {
		return
	}
	relayWebsocket(ws, tlsConn, measured(ws, consoleinput.NewRDP))
}

// readRDCleanPathRequest reads exactly one request from the stream.
func readRDCleanPathRequest(r io.Reader) (*rdCleanPathRequest, error) {
	head := make([]byte, 2, 6)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, err
	}
	if head[0] != 0x30 { // SEQUENCE
		return nil, fmt.Errorf("not an RDCleanPath request: tag %#x", head[0])
	}
	size := int(head[1])
	if size >= 0x80 { // long form: the low bits count the length bytes
		n := size & 0x7f
		if n == 0 || n > 4 {
			return nil, errors.New("bad length in the RDCleanPath request")
		}
		head = head[:2+n]
		if _, err := io.ReadFull(r, head[2:]); err != nil {
			return nil, err
		}
		size = 0
		for _, b := range head[2:] {
			size = size<<8 | int(b)
		}
	}
	if size < 0 || size > rdCleanPathMaxRequest {
		return nil, fmt.Errorf("RDCleanPath request of %d bytes is too large", size)
	}
	raw := make([]byte, len(head)+size)
	copy(raw, head)
	if _, err := io.ReadFull(r, raw[len(head):]); err != nil {
		return nil, err
	}
	var req rdCleanPathRequest
	if _, err := asn1.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if req.Version != rdCleanPathVersion {
		return nil, fmt.Errorf("RDCleanPath version %d is not supported", req.Version)
	}
	if len(req.X224) == 0 {
		return nil, errors.New("the RDCleanPath request has no connection request")
	}
	return &req, nil
}

// readTPKT reads one TPKT packet, the framing of RDP before TLS: version 3, a
// reserved byte, and the length of the whole packet.
func readTPKT(r io.Reader) ([]byte, error) {
	head := make([]byte, 4)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, err
	}
	size := int(binary.BigEndian.Uint16(head[2:]))
	if head[0] != 3 || size < 7 {
		return nil, errors.New("the guest did not answer with RDP")
	}
	packet := make([]byte, size)
	copy(packet, head)
	_, err := io.ReadFull(r, packet[4:])
	return packet, err
}

// x224TLS is plain TLS among RDP's security protocols. The other bits are kinds
// of network level authentication, inside TLS. Zero is RDP's own old encryption.
const x224TLS = 1

// x224Chosen returns the security protocol that a guest's connection confirm
// chooses, or 0 if the guest refuses or only knows RDP's own old encryption.
func x224Chosen(packet []byte) uint32 {
	// TPKT header (4), X.224 confirm (7), then type, flags, length (2) and the
	// protocol (4, little endian).
	const confirm, response = 0xd0, 2
	if len(packet) < 19 || packet[5]&0xf0 != confirm || packet[11] != response {
		return 0
	}
	return binary.LittleEndian.Uint32(packet[15:])
}

// x224Offered returns the security protocols that a connection request offers.
// The offer has the same layout, and is at the end, after an optional cookie.
func x224Offered(packet []byte) uint32 {
	const request = 1
	if len(packet) < 19 {
		return 0
	}
	offer := packet[len(packet)-8:]
	if offer[0] != request || offer[2] != 8 {
		return 0
	}
	return binary.LittleEndian.Uint32(offer[4:])
}

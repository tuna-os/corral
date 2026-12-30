package web

import (
	"errors"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"golang.org/x/net/websocket"
)

// RDP support. Windows VMs run RDP natively; modern Linux desktops expose it
// too (gnome-remote-desktop, xrdp/FreeRDP). Corral detects an open 3389 on
// the VM's pod IP and offers an RDP path for any VM that answers — see
// docs/adr/0002-browser-rdp-via-ironrdp.md.

// rdpDial is the probe dialer — a seam so tests can point it at a local
// listener instead of a pod IP.
var rdpDial = func(addr string) (net.Conn, error) {
	return net.DialTimeout("tcp", addr, 1500*time.Millisecond)
}

// handleRDPCheck reports whether the VM can be opened over RDP: with Corral's
// integrated display beside it, or with its own server on TCP 3389.
// GET /api/vms/{ns}/{name}/rdp → {"open": bool, "ip": "…", "display": bool, "pod": "…", "smartcard": bool}
//
// smartcard says that a client may offer the guest's own server a smart card.
// It is only there when true. See smartcardsOn.
func handleRDPCheck(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("ns"), r.PathValue("name")
	info := vmiIndex(requestRunner(r))[ns+"/"+name]
	// The display needs no IP of the guest.
	if d, ok := requestKube(r).FindDisplay(ns, name); ok {
		jsonResp(w, http.StatusOK, map[string]any{"open": true, "ip": info.IP, "display": true, "pod": d.Pod})
		return
	}
	if info.IP == "" {
		jsonResp(w, http.StatusOK, map[string]any{"open": false, "reason": "VM is not running or has no IP"})
		return
	}
	if err := desktopRules(r, ns, name).GuestRDP(); err != nil {
		jsonResp(w, http.StatusOK, map[string]any{"open": false, "reason": err.Error()})
		return
	}
	conn, err := rdpDial(net.JoinHostPort(info.IP, "3389"))
	if conn != nil {
		conn.Close()
	}
	answer := map[string]any{"open": err == nil, "ip": info.IP}
	// GuestRDP has refused a pool that has a rule, or rules nobody can read.
	if err == nil && smartcardsOn() {
		answer["smartcard"] = true
	}
	jsonResp(w, http.StatusOK, answer)
}

// smartcardsOn says that an admin lets clients offer guests a smart card. It is
// off unless set. The session is encrypted up to the guest, so this cannot stop
// the smart card option of another RDP client.
func smartcardsOn() bool { return os.Getenv("CORRAL_SMARTCARDS") == "1" }

// rdpBridge proxies a binary websocket to the VM's RDP console. Two modes:
//   - Raw RDP (default): bridges the TCP stream directly. The desktop client
//     and any websocket-capable RDP client use this.
//   - RDCleanPath (?rdcleanpath=1): Corral does the TLS handshake with the
//     guest and relays the stream inside it. The dashboard's IronRDP client
//     uses this, because a browser cannot do that handshake itself.
func rdpBridge(ws *websocket.Conn) {
	defer func() { _ = ws.Close() }()
	if ws.Request().URL.Query().Get("rdcleanpath") == "1" {
		rdCleanPathBridge(ws)
		return
	}
	conn, err := dialRDP(ws)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	askDisplay(ws, conn)
	copyWebsocket(ws, conn)
}

// dialRDP opens the RDP port of the VM that the request names: on a peer
// Corral, in the cluster of ?context=, or in the default cluster. ?monitor=2
// asks for the second monitor of Corral's display instead.
func dialRDP(ws *websocket.Conn) (net.Conn, error) {
	ns, name := ws.Request().PathValue("ns"), ws.Request().PathValue("name")
	if ns == "" || name == "" {
		return nil, errors.New("no VM named")
	}
	if ws.Request().URL.Query().Get("monitor") == "2" {
		// A relay to a peer would open its first screen.
		if _, _, isPeer := parsePeerNamespace(ns); isPeer {
			return nil, errors.New("open the second monitor on the VM's own Corral")
		}
		return secondMonitorDial(rURLContext(ws.Request()), ns, name)
	}
	if conn, isPeer := dialPeerConsole(ws, "rdp"); isPeer {
		if conn == nil {
			return nil, errors.New("the peer did not answer")
		}
		return conn, nil
	}
	if gatedRules(ws.Request()).Any() {
		return displayDial(rURLContext(ws.Request()), ns, name)
	}
	if context := rURLContext(ws.Request()); context != "" {
		return kubevirt.RealConsoleDialer{Context: context}.Dial(ns, name, kubevirt.RDP)
	}
	return consoleDialer.Dial(ns, name, kubevirt.RDP)
}

// secondMonitorDial connects to the second monitor of Corral's display. Tests
// change it.
var secondMonitorDial = func(context, ns, name string) (net.Conn, error) {
	return kubevirt.InContext(context).DialSecondMonitor(ns, name)
}

package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/types"
	"golang.org/x/net/websocket"
)

var peerHTTPClient = &http.Client{Timeout: 5 * time.Second}
var peerInventory sync.Map // encoded namespace/name -> types.VM

func newPeerRequest(ctx context.Context, peer config.PeerConfig, method, target string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err == nil && isBackgroundPoll(ctx) {
		req.Header.Set("User-Agent", collectorUserAgent)
	}
	if err == nil && peer.Token != "" {
		req.Header.Set("Authorization", "Bearer "+peer.Token)
	}
	// The peer adopts the ID, so one request is one ID on both servers.
	if id := logging.RequestID(ctx); err == nil && id != "" {
		req.Header.Set(logging.RequestIDHeader, id)
	}
	return req, err
}

// fetchPeerVMs lists every peer's instances. ctx marks whether the fetch is
// on behalf of a user request or the background metrics collector.
func fetchPeerVMs(ctx context.Context) []types.VM {
	var all []types.VM
	for _, peer := range config.Peers() {
		// Clear stale inventory for this peer before publishing the latest view.
		peerInventory.Range(func(key, value any) bool {
			if vm, ok := value.(types.VM); ok && vm.Peer == peer.Name {
				peerInventory.Delete(key)
			}
			return true
		})
		req, err := newPeerRequest(ctx, peer, http.MethodGet, peer.URL+"/api/v1/inventory", nil)
		if err != nil {
			continue
		}
		resp, err := peerHTTPClient.Do(req)
		if err != nil {
			continue
		}
		var inventory struct {
			VMs []types.VM `json:"vms"`
		}
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			req, err = newPeerRequest(ctx, peer, http.MethodGet, peer.URL+"/api/vms", nil)
			if err != nil {
				continue
			}
			resp, err = peerHTTPClient.Do(req)
			if err != nil {
				continue
			}
			err = json.NewDecoder(resp.Body).Decode(&inventory.VMs)
		} else {
			err = json.NewDecoder(resp.Body).Decode(&inventory)
		}
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		vms := inventory.VMs
		for i := range vms {
			vms[i].Peer = peer.Name
			if vms[i].Context == "" {
				vms[i].Context = peer.Name
			}
			// Re-key the identity to this peer. Whatever ID the remote sent is
			// scoped to its own fleet — and a peer old enough to answer only
			// /api/vms may send none at all — so two peers running a same-named
			// VM would arrive indistinguishable and a bare-name selector would
			// pick one at random. Derived before the namespace is encoded, so
			// the ID names the instance the way its peer does.
			vms[i].ID = ""
			vms[i].SetIdentity()
			payload := peer.Name + "\x00" + vms[i].Namespace
			vms[i].Namespace = "peer-" + base64.RawURLEncoding.EncodeToString([]byte(payload))
			peerInventory.Store(vms[i].Namespace+"/"+vms[i].Name, vms[i])
		}
		all = append(all, vms...)
	}
	return all
}

// bridgePeerConsole relays a console of a VM on a peer Corral. It returns false
// if the VM is not on a peer.
func bridgePeerConsole(ws *websocket.Conn, kind string) bool {
	conn, isPeer := dialPeerConsole(ws, kind)
	if conn != nil {
		defer func() { _ = conn.Close() }()
		copyWebsocket(ws, conn)
	}
	return isPeer
}

// dialPeerConsole uses the least-indirect route: advertised guest IP first
// for protocols with a real TCP port, then the remote Corral websocket. The
// connection is nil if the VM is not on a peer, or if neither route answers.
func dialPeerConsole(ws *websocket.Conn, kind string) (conn net.Conn, isPeer bool) {
	ns, name := ws.Request().PathValue("ns"), ws.Request().PathValue("name")
	peer, remoteNS, ok := parsePeerNamespace(ns)
	if !ok {
		return nil, false
	}
	if value, found := peerInventory.Load(ns + "/" + name); found {
		vm := value.(types.VM)
		port := ""
		if kind == "vnc" {
			port = "5900"
		} else if kind == "rdp" {
			port = "3389"
		}
		address := vm.Endpoints[kind]
		if address == "" && vm.IP != "" && port != "" {
			address = net.JoinHostPort(vm.IP, port)
		}
		if address != "" {
			if conn, err := net.DialTimeout("tcp", address, 1500*time.Millisecond); err == nil {
				return conn, true
			}
		}
	}
	u, err := url.Parse(peer.URL)
	if err != nil {
		return nil, true
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = fmt.Sprintf("/api/%s/%s/%s", kind, url.PathEscape(remoteNS), url.PathEscape(name))
	cfg, err := websocket.NewConfig(u.String(), peer.URL)
	if err != nil {
		return nil, true
	}
	if peer.Token != "" {
		cfg.Header.Set("Authorization", "Bearer "+peer.Token)
	}
	upstream, err := websocket.DialConfig(cfg)
	if err != nil {
		return nil, true
	}
	upstream.PayloadType = websocket.BinaryFrame
	return upstream, true
}

func copyWebsocket(ws *websocket.Conn, conn io.ReadWriteCloser) {
	ws.PayloadType = websocket.BinaryFrame
	done := make(chan struct{}, 2)
	go func() { io.Copy(conn, ws); done <- struct{}{} }()
	go func() { io.Copy(ws, conn); done <- struct{}{} }()
	<-done
}

func parsePeerNamespace(ns string) (config.PeerConfig, string, bool) {
	if !strings.HasPrefix(ns, "peer-") {
		return config.PeerConfig{}, "", false
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ns, "peer-"))
	if err != nil {
		return config.PeerConfig{}, "", false
	}
	parts := strings.SplitN(string(b), "\x00", 2)
	if len(parts) != 2 {
		return config.PeerConfig{}, "", false
	}
	for _, p := range config.Peers() {
		if p.Name == parts[0] {
			return p, parts[1], true
		}
	}
	return config.PeerConfig{}, "", false
}

// bulkSubresources stream an instance's disk rather than a page of JSON. An
// export is gigabytes; relaying it hop-by-hop doubles the bytes on the wire and
// pins them in this process's buffers for the duration, for no benefit when the
// client can reach the peer itself (#131).
var bulkSubresources = []string{"/export"}

// isBulk reports whether a proxied path streams bulk data.
func isBulk(path string) bool {
	for _, suffix := range bulkSubresources {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	return false
}

func proxyPeerVM(w http.ResponseWriter, r *http.Request, peer config.PeerConfig, remoteNS string) {
	encodedPrefix := "/api/vms/" + url.PathEscape(r.PathValue("ns")) + "/" + url.PathEscape(r.PathValue("name"))
	remotePrefix := "/api/vms/" + url.PathEscape(remoteNS) + "/" + url.PathEscape(r.PathValue("name"))
	path := strings.Replace(r.URL.EscapedPath(), encodedPrefix, remotePrefix, 1)
	target := peer.URL + path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}

	// Send the client straight to the peer for bulk transfers. Only when the
	// peer needs no credential from us: a token in a redirect the browser
	// follows would leak it, so a token-gated peer keeps relaying — correctness
	// over throughput.
	if isBulk(path) && peer.Token == "" {
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return
	}
	req, err := newPeerRequest(r.Context(), peer, r.Method, target, r.Body)
	if err != nil {
		errResp(w, 500, err)
		return
	}
	req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	resp, err := peerHTTPClient.Do(req)
	if err != nil {
		errResp(w, 502, err)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	// A relay with the peer token is an admin on the peer, so the peer
	// answers with the whole VM object. A caller who is not an admin here
	// gets it as handleVMInfo gives a local guest: without the cloud-init
	// fields.
	if r.Method == http.MethodGet && path == remotePrefix && !isAdmin(r) &&
		strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxPeerVMInfo))
		if err != nil {
			errResp(w, 502, err)
			return
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(redactCloudInit(body))
		return
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// maxPeerVMInfo bounds the VM object that proxyPeerVM reads into memory to
// redact it. An object in a cluster is at most a few megabytes; a longer
// answer is cut, is then not JSON, and the caller gets an empty object.
const maxPeerVMInfo = 16 << 20

// peerGate makes every VM subresource federatable, not just lifecycle and
// info. It runs before the route table so newly-added capability endpoints do
// not accidentally fall through to the local Kubernetes context.
func peerGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/vms/peer-") {
			next.ServeHTTP(w, r)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/vms/"), "/")
		if len(parts) < 2 {
			next.ServeHTTP(w, r)
			return
		}
		r.SetPathValue("ns", parts[0])
		r.SetPathValue("name", parts[1])
		peer, remoteNS, ok := parsePeerNamespace(parts[0])
		if !ok {
			errResp(w, http.StatusBadRequest, fmt.Errorf("invalid Corral peer target"))
			return
		}
		// The relay carries the peer token, so the route table's admin-only
		// checks must be applied here before the request leaves.
		if isDiskExport(r) && !isAdmin(r) {
			errResp(w, http.StatusForbidden, errReadOnly(callerOrAnonymous(r)))
			return
		}
		proxyPeerVM(w, r, peer, remoteNS)
	})
}

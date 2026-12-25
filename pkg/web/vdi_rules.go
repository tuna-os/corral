package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/rfb"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vdi"
)

// The rules of a desktop pool on the routes to a guest (#961). They are about
// what leaves a desktop, so they hold for everybody: for its holder, for an
// admin and for another Corral server. Each route that reaches into a guest is
// in the table of TestRules_EachRoute, and TestRules_NoRouteIsForgotten fails
// for a new one that is not.
//
// Corral cannot see what is in an RDP session that a server in the guest ends:
// it is encrypted, and carries the clipboard, drives, printers and USB devices.
// So a pool with any rule has no RDP but Corral's own display, which obeys.

type rulesKey struct{}

// routeRDP is the route that a rule about anything closes, if the guest itself
// serves it. routeScreen is for the routes that look at the rules themselves.
const (
	routeRDP    = "rdp"
	routeScreen = "screen"
)

// ruleGate reads the rules for the guest of a request, and refuses what they
// turn off. what is the name of a rule, routeRDP or routeScreen.
func ruleGate(what string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ns, name := r.PathValue("ns"), r.PathValue("name")
		rules := desktopRules(r, ns, name)
		err := rules.Err(what)
		if what == routeRDP && rules.Any() {
			if _, ok := requestKube(r).FindDisplay(ns, name); !ok {
				err = rules.GuestRDP()
			}
		}
		if err != nil {
			errResp(w, http.StatusForbidden, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), rulesKey{}, rules)))
	})
}

// gatedRules are the rules that ruleGate found. Without the gate, everything is
// off.
func gatedRules(r *http.Request) vdi.Rules {
	if rules, ok := r.Context().Value(rulesKey{}).(vdi.Rules); ok {
		return rules
	}
	return vdi.UnknownRules("", errors.New("the route does not ask for them"))
}

// desktopRules reads the rules for a guest. Other backends have no pools, and a
// peer keeps the rules of its own guests: see peerHasRules.
func desktopRules(r *http.Request, ns, name string) vdi.Rules {
	if onlyKubeVirt(ns) != nil || strings.HasPrefix(ns, "peer-") {
		return vdi.NoRules
	}
	return vdi.RulesOf(requestRunner(r), ns, name, func() (vdi.MemberClaim, bool, error) {
		if vdiBroker == nil || !brokersCluster(r) {
			return vdi.MemberClaim{}, false, nil
		}
		return vdiCluster.GetClaim(vdi.MemberRef{Kind: vdi.PoolKindVM, Namespace: ns, Name: name})
	})
}

// vncInput is what the viewer sends to the VM, without the clipboard if a rule
// turns that off. QEMU then keeps the clipboard of the guest too.
func vncInput(ws *websocket.Conn) io.Reader {
	if gatedRules(ws.Request()).Off(vdi.RuleClipboard) {
		return rfb.WithoutClipboard(ws)
	}
	return ws
}

// GET /api/vms/{ns}/{name}/rules says what the pool of a VM turns off. Another
// Corral server asks before it goes around this one.
func handleRules(w http.ResponseWriter, r *http.Request) {
	off := desktopRules(r, r.PathValue("ns"), r.PathValue("name")).List()
	if off == nil {
		off = []string{}
	}
	jsonResp(w, http.StatusOK, map[string][]string{"off": off})
}

// peerHasRules reports whether a VM of a peer may only be reached through the
// peer, which keeps its rules. An older Corral has no rules and no such route.
// Every doubt counts as rules.
func peerHasRules(r *http.Request, peer config.PeerConfig, ns, name string) bool {
	target := peer.URL + "/api/vms/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/rules"
	if contexts, ok := relayQuery(r, peer)["context"]; ok {
		target += "?" + url.Values{"context": contexts}.Encode()
	}
	req, err := newPeerRequest(r.Context(), peer, http.MethodGet, target, nil)
	if err != nil {
		return true
	}
	resp, err := peerHTTPClient.Do(req)
	if err != nil {
		return true
	}
	defer logging.Close(resp.Body)
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return false
	}
	var rules struct {
		Off *[]string `json:"off"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&rules)
	return resp.StatusCode != http.StatusOK || err != nil || rules.Off == nil || len(*rules.Off) > 0
}

// applyRules takes from a listing what the rules turn off, so that no client
// offers it. The routes refuse it anyway.
func applyRules(ctx context.Context, vms []types.VM) {
	type cluster struct{ context string }
	pools := map[cluster]map[vdi.PoolKey]string{}
	for _, vm := range vms {
		if vm.Pool == "" || vm.Backend != "kubevirt" || vm.Peer != "" {
			continue
		}
		c, key := cluster{vm.Context}, vdi.PoolKey{Namespace: vm.Namespace, Name: vm.Pool}
		if pools[c] == nil {
			pools[c] = map[vdi.PoolKey]string{}
		}
		if pools[c][key] == "" {
			pools[c][key] = vm.PoolRules
		}
	}
	rules := map[cluster]map[vdi.PoolKey]vdi.Rules{}
	for c, marks := range pools {
		rules[c] = vdi.RulesOfPools(kubeRunner(ctx, c.context), "", marks)
	}
	for i := range vms {
		vm := &vms[i]
		if vm.Pool == "" || vm.Backend != "kubevirt" || vm.Peer != "" {
			continue
		}
		limitListed(vm, rules[cluster{vm.Context}][vdi.PoolKey{Namespace: vm.Namespace, Name: vm.Pool}])
	}
}

func limitListed(vm *types.VM, rules vdi.Rules) {
	if !rules.Any() {
		return
	}
	vm.RulesOff = rules.List()
	vm.DisplayFiles = vm.DisplayFiles && !rules.Off(vdi.RuleFiles)
	vm.DisplayFolder = vm.DisplayFolder && !rules.Off(vdi.RuleFolders)
	if !vm.IntegratedDisplay { // RDP would go to a server in the guest
		vm.Capabilities.RDP = false
		delete(vm.Endpoints, "rdp")
	}
}

// ruledRDPProbe is vdiRDPProbe for a pool with rules: its desktops have no RDP
// of their own, and nobody gets the address for it.
func ruledRDPProbe(r *http.Request) vdi.RDPProbe {
	return func(c vdi.MemberClaim) (string, error) {
		if err := desktopRules(r, c.Member.Namespace, c.Member.Name).GuestRDP(); err != nil {
			return "", err
		}
		return vdiRDPProbe(c)
	}
}

// limitBeforeStart writes the rules on a VM that is about to start.
func limitBeforeStart(r *http.Request, action, ns, name string) error {
	if !slices.Contains([]string{"start", "restart"}, action) {
		return nil
	}
	return vdi.LimitMember(requestRunner(r), ns, name)
}

// displayDial connects to Corral's display and never to a server in the guest.
// Tests change it.
var displayDial = func(context, ns, name string) (net.Conn, error) {
	conn, err := kubevirt.RealConsoleDialer{Context: context}.DialDisplay(ns, name)
	if err != nil {
		return nil, err // Not a nil pointer inside of an interface.
	}
	return conn, nil
}

package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/relay"
	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vdi"
)

const ruleToken = "0123456789abcdef0123456789abcdef"

// ruledFixture is a server whose VM pool "desk" has rules. alice holds desk-1,
// which allows all things itself.
type ruledFixture struct{ *vdiFixture }

func newRuledFixture(t *testing.T) ruledFixture {
	t.Helper()
	t.Setenv("PATH", t.TempDir()) // files go through a real kubectl; none here
	t.Setenv("CORRAL_USB", "1")
	t.Setenv("CORRAL_PEER_TOKEN", ruleToken)
	f := ruledFixture{newVDIFixture(t)}
	f.claim(t, "alice@example.com")
	f.Runner.AddPrefixResponse("kubectl get vm --ignore-not-found desk-1 -n vdi", ruledVM(""), nil)
	f.Runner.AddResponse("kubectl get vm desk-1 -n vdi -o json", `{"spec":{"template":{"spec":{"domain":{"devices":{"clientPassthrough":{}}}}}}}`, nil)
	f.Runner.AddPrefixResponse("kubectl get vmi desk-1 -n vdi", `{"spec":{"domain":{"devices":{"clientPassthrough":{}}}},"status":{"phase":"Running"}}`, nil)
	f.Runner.AddPrefixResponse("kubectl patch vm desk-1 -n vdi", "", nil)
	f.Runner.AddResponse("kubectl get vmis -A -o json", vmiJSON("vdi", "desk-1", "10.1.2.3"), nil)
	f.display(false)
	f.rules()

	fails := func(context.Context, string, string, string) (io.ReadWriteCloser, error) {
		return nil, errors.New("no port here")
	}
	oldFolder, oldPrinter, oldUSB, oldConsole, oldDisplay, oldRDP := folderDial, printerDial, usbDial, consoleDialer, displayDial, rdpDial
	t.Cleanup(func() {
		folderDial, printerDial, usbDial, consoleDialer, displayDial, rdpDial = oldFolder, oldPrinter, oldUSB, oldConsole, oldDisplay, oldRDP
	})
	folderDial, printerDial = fails, fails
	usbDial = func(string, string, string) (io.ReadWriteCloser, error) { return nil, errors.New("no port here") }
	rdpDial = func(string) (net.Conn, error) { a, _ := net.Pipe(); return a, nil }
	return f
}

func ruledVM(mark string) string {
	return fmt.Sprintf(`{"metadata":{"name":"desk-1","namespace":"vdi","labels":{"corral.dev/vdi-pool":"desk"},"annotations":{"corral.dev/vdi-rules":%q}}}`, mark)
}

func (f ruledFixture) rules(off ...string) {
	rules := map[string]string{}
	for _, what := range off {
		rules[what] = "off"
	}
	spec, _ := json.Marshal(map[string]any{"version": 1, "rules": rules, "source": map[string]string{"mode": "persistent"}})
	f.spec(string(spec))
}

func (f ruledFixture) spec(spec string) {
	cm, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"name": "corral-vdi-pool-desk", "namespace": "vdi", "labels": map[string]string{"corral.dev/vdi-pool": "desk"}},
		"data":     map[string]string{"spec": spec},
	})
	f.Runner.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", string(cm), nil)
	f.Runner.AddPrefixResponse("kubectl get configmap -A", `{"items":[`+string(cm)+`]}`, nil)
}

// display says whether desk-1 runs with Corral's display.
func (f ruledFixture) display(on bool) {
	line := "virt-launcher-desk-1 node-1  \n"
	if on {
		line = "virt-launcher-desk-1 node-1 hook-sidecar-0 clipboard,files,folder,printer\n"
	}
	f.Runner.AddPrefixResponse("kubectl get pods -n vdi -l vm.kubevirt.io/name=desk-1", line, nil)
}

// The people who can reach the desktop. The rules hold for all of them.
var ruleCallers = map[string]http.Header{
	"holder":         {"Tailscale-User-Login": {"alice@example.com"}},
	"admin":          {"Tailscale-User-Login": {"root@example.com"}},
	"another Corral": {"Authorization": {"Bearer " + ruleToken}},
}

func (f ruledFixture) ask(t *testing.T, method, path string, who http.Header, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, f.Server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = who.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// ruledRoutes are the routes that carry what a rule is about. closed says with
// which rules the route is refused.
var ruledRoutes = []struct {
	pattern, method, path, body string
	display                     bool // desk-1 has Corral's display
	closed                      []string
}{
	{"POST /api/files/{ns}/{name}", "POST", "/api/files/vdi/desk-1?name=a", "x", true, []string{"files"}},
	{"GET /api/folder/{ns}/{name}", "GET", "/api/folder/vdi/desk-1", "", true, []string{"folders"}},
	{"GET /api/printer/{ns}/{name}", "GET", "/api/printer/vdi/desk-1", "", true, []string{"printers"}},
	{"GET /api/usb/{ns}/{name}", "GET", "/api/usb/vdi/desk-1", "", false, []string{"usb"}},
	{"PUT /api/vms/{ns}/{name}/usb", "PUT", "/api/vms/vdi/desk-1/usb", `{"enabled":true}`, false, []string{"usb"}},
	{"PUT /api/vms/{ns}/{name}/usb", "PUT", "/api/vms/vdi/desk-1/usb", `{"enabled":false}`, false, nil},
	{"GET /api/rdp/{ns}/{name}", "GET", "/api/rdp/vdi/desk-1", "", false, vdi.RuleNames},
	{"GET /api/rdp/{ns}/{name}", "GET", "/api/rdp/vdi/desk-1?rdcleanpath=1", "", false, vdi.RuleNames},
	{"GET /api/rdp/{ns}/{name}", "GET", "/api/rdp/vdi/desk-1", "", true, nil},  // the display has the rule itself
	{"GET /api/vnc/{ns}/{name}", "GET", "/api/vnc/vdi/desk-1", "", false, nil}, // TestRules_VNCClipboard
}

func TestRules_EachRoute(t *testing.T) {
	f := newRuledFixture(t)
	for _, rt := range ruledRoutes {
		f.display(rt.display)
		for _, rule := range append([]string{""}, vdi.RuleNames...) {
			if f.rules(); rule != "" {
				f.rules(rule)
			}
			for who, header := range ruleCallers {
				code, body := f.ask(t, rt.method, rt.path, header, rt.body)
				if who == "holder" && rt.method == "PUT" {
					if code != http.StatusForbidden {
						t.Errorf("the holder, who is no admin, changes the VM: %d %s", code, body)
					}
					continue
				}
				if want := slices.Contains(rt.closed, rule); (code == http.StatusForbidden) != want || want && !strings.Contains(body, "rules of the desktop pool") {
					t.Errorf("%s %s %s with %q off: %d %s; refused should be %v", who, rt.method, rt.path, rule, code, body, want)
				}
			}
		}
	}
}

// Settings that are gone or that nobody can read close every route that a rule
// can close. Without the mark, a pool without settings is one of an older
// Corral and works as before.
func TestRules_UnreadableSettings(t *testing.T) {
	f := newRuledFixture(t)
	for name, tt := range map[string]struct {
		mark, cm string
		err      error
		open     bool
	}{
		"broken":              {"", "{", nil, false},
		"a newer Corral":      {"", `{"metadata":{"labels":{"corral.dev/vdi-pool":"desk"}},"data":{"spec":"{\"version\":1,\"watermark\":true}"}}`, nil, false},
		"no answer":           {"", "", errors.New("timeout"), false},
		"gone":                {"usb", "", nil, false},
		"no right, ruled":     {"usb", "Error from server (Forbidden)", errors.New("exit status 1"), false},
		"no right, never had": {"", "Error from server (Forbidden)", errors.New("exit status 1"), true},
		"never had any":       {"", "", nil, true},
	} {
		f.Runner.AddPrefixResponse("kubectl get vm --ignore-not-found desk-1 -n vdi", ruledVM(tt.mark), nil)
		f.Runner.AddPrefixResponse("kubectl get configmap corral-vdi-pool-desk", tt.cm, tt.err)
		for _, rt := range ruledRoutes {
			f.display(rt.display)
			code, body := f.ask(t, rt.method, rt.path, ruleCallers["admin"], rt.body)
			if want := len(rt.closed) > 0 && !tt.open; (code == http.StatusForbidden) != want {
				t.Errorf("%s: %s %s = %d %s; refused should be %v", name, rt.method, rt.path, code, body, want)
			}
		}
	}
}

// guestRoutes are the routes about one guest that carry none of the ruled
// things, and why.
var guestRoutes = map[string][]string{
	"text that a person types and reads; docs/vdi.md says so": {"GET /api/tty/{ns}/{name}"},
	"says what the rules are, or obeys them in its answer": {
		"GET /api/vms/{ns}/{name}/usb", "GET /api/vms/{ns}/{name}/rdp", "GET /api/vms/{ns}/{name}/rules",
		"GET /api/vdi/desktops/{kind}/{ns}/{member}/connect",
	},
	"a page that uses /api/vnc and /api/rdp": {"GET /console/{ns}/{name}"},
	"the number of the desktops, for admins": {
		"GET /api/vdi/pools/{kind}/{ns}/{pool}/size", "PUT /api/vdi/pools/{kind}/{ns}/{pool}/size",
	},
	"the image of the desktops, for admins": {
		"GET /api/vdi/pools/{kind}/{ns}/{pool}/image", "POST /api/vdi/pools/{kind}/{ns}/{pool}/image",
	},
	"the settings with the rules, for admins": {
		"GET /api/vdi/pools/{kind}/{ns}/{pool}/settings", "PUT /api/vdi/pools/{kind}/{ns}/{pool}/settings",
	},
	"the whole disk, for admins": {"GET /api/vms/{ns}/{name}/export"},
	"starts, stops or describes a desktop": {
		"POST /api/vdi/pools/{kind}/{ns}/{pool}/claim", "GET /api/vdi/desktops/{kind}/{ns}/{member}",
		"GET /api/vdi/desktops/{kind}/{ns}/{member}/idle", "POST /api/vdi/desktops/{kind}/{ns}/{member}/idle",
		"POST /api/vdi/desktops/{kind}/{ns}/{member}/start", "POST /api/vdi/desktops/{kind}/{ns}/{member}/update",
		"POST /api/vdi/desktops/{kind}/{ns}/{member}/release",
	},
	"a VM of the person's own computer, in no pool": {
		"GET /api/local/vms/{name}/clipboard", "PUT /api/local/vms/{name}/clipboard", "POST /api/local/vms/{name}/files",
		"GET /api/local/vms/{name}/hardware", "PUT /api/local/vms/{name}/hardware", "POST /api/local/vms/{name}/usb",
		"DELETE /api/local/vms/{name}/usb/{id}", "POST /api/local/vms/{name}/disk", "POST /api/local/vms/{name}/power/{action}",
		"GET /api/local/vms/{name}/screenshot", "GET /api/local/vms/{name}/display", "GET /api/local/vms/{name}/logs",
		"GET /api/local/vms/{name}/stats", "POST /api/local/vms/{name}/clone", "POST /api/local/vms/{name}/rename",
	},
	"no VM of a pool": {
		"POST /api/cts/{ns}/{name}/{action}", "DELETE /api/cts/{ns}/{name}", "PUT /api/cts/{ns}/{name}/scale",
		"DELETE /api/datavolumes/{ns}/{name}", "GET /api/nodes/{name}/metrics/history", "DELETE /api/sources/{name}",
		"POST /api/plugins/{name}/install", "DELETE /api/plugins/{name}",
	},
	"the VM and not what is in it": {
		"GET /api/vms/{ns}/{name}", "POST /api/vms/{ns}/{name}/{action}", "DELETE /api/vms/{ns}/{name}",
		"GET /api/vms/{ns}/{name}/gpus", "POST /api/vms/{ns}/{name}/gpus", "DELETE /api/vms/{ns}/{name}/gpus/{gpu}",
		"POST /api/vms/{ns}/{name}/nics", "POST /api/vms/{ns}/{name}/migrate", "POST /api/vms/{ns}/{name}/scale",
		"POST /api/vms/{ns}/{name}/expand", "POST /api/vms/{ns}/{name}/clone", "POST /api/vms/{ns}/{name}/template",
		"POST /api/vms/{ns}/{name}/tags", "POST /api/vms/{ns}/{name}/options", "GET /api/vms/{ns}/{name}/guestinfo",
		"POST /api/vms/{ns}/{name}/bootc/rebuild", "GET /api/vms/{ns}/{name}/events", "GET /api/vms/{ns}/{name}/metrics",
		"GET /api/vms/{ns}/{name}/metrics/history", "POST /api/vms/{ns}/{name}/volumes", "DELETE /api/vms/{ns}/{name}/volumes/{vol}",
		"GET /api/vms/{ns}/{name}/snapschedule", "POST /api/vms/{ns}/{name}/snapschedule", "DELETE /api/vms/{ns}/{name}/snapschedule",
		"GET /api/vms/{ns}/{name}/powerschedule", "POST /api/vms/{ns}/{name}/powerschedule", "DELETE /api/vms/{ns}/{name}/powerschedule",
		"GET /api/vms/{ns}/{name}/snapshots", "POST /api/vms/{ns}/{name}/snapshots", "DELETE /api/vms/{ns}/{name}/snapshots/{snap}",
		"POST /api/vms/{ns}/{name}/snapshots/{snap}/restore",
	},
}

// A new route to a guest fails here until somebody says what it carries: in
// ruledRoutes, which tests it with each rule, or in guestRoutes.
func TestRules_NoRouteIsForgotten(t *testing.T) {
	known := map[string]bool{}
	for _, rt := range ruledRoutes {
		known[rt.pattern] = true
	}
	open := map[string]bool{}
	for _, patterns := range guestRoutes {
		for _, p := range patterns {
			if known[p] {
				t.Errorf("%s is in both lists", p)
			}
			known[p], open[p] = true, true
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := regexp.MustCompile(`\.Handle(?:Func)?\(\s*("[^"]*"|[^",]+),(.*)`)
	found := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range registered.FindAllStringSubmatch(string(src), -1) {
			pattern, handler := strings.Trim(m[1], `"`), m[2]
			if pattern == m[1] {
				t.Errorf("%s: the pattern of a route must be written out, not %s: this test reads it", file, m[1])
				continue
			}
			console := strings.Contains(handler, "vdiConsoleGate") || strings.Contains(handler, "requireConsole") || strings.Contains(handler, "consoleWebSocket") || strings.Contains(handler, "websocket.")
			if !console && !regexp.MustCompile(`\{(ns|name|member)\}`).MatchString(pattern) {
				continue
			}
			found++
			if !known[pattern] {
				t.Errorf("%s: say in ruledRoutes or guestRoutes what %q carries to or from a guest", file, pattern)
			}
			if console && !open[pattern] && !strings.Contains(handler, "ruleGate(") {
				t.Errorf("%s: %q reaches into a guest without ruleGate", file, pattern)
			}
		}
	}
	if found != len(known) {
		t.Errorf("%d routes are registered, and the lists have %d", found, len(known))
	}
}

// dialAs opens a console as somebody.
func (f ruledFixture) dialAs(t *testing.T, path string, who http.Header) *websocket.Conn {
	t.Helper()
	cfg, err := websocket.NewConfig(wsURL(f.Server.URL)+path, f.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Header = who.Clone()
	ws, err := websocket.DialConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	ws.PayloadType = websocket.BinaryFrame
	return ws
}

const (
	vncHello  = "RFB 003.008\n\x01\x01"
	vncAsk    = "\x02\x00\x00\x02\x00\x00\x00\x07\xC0\xA1\xE5\xCE" // the raw picture and the clipboard
	vncText   = "\x06\x00\x00\x00\x00\x00\x00\x06secret"
	vncAKey   = "\x04\x01\x00\x00\x00\x00\x00\x61"
	vncNoClip = "\x02\x00\x00\x01\x00\x00\x00\x07"
)

// The clipboard has no route of its own over VNC: the rule takes it out of the
// stream, whatever the client sends.
func TestRules_VNCClipboard(t *testing.T) {
	f := newRuledFixture(t)
	for _, rule := range append([]string{""}, vdi.RuleNames...) {
		if f.rules(); rule != "" {
			f.rules(rule)
		}
		want := vncHello + vncAsk + vncText + vncAKey
		if rule == vdi.RuleClipboard {
			want = vncHello + vncNoClip + vncAKey
		}
		for who, header := range ruleCallers {
			ours, guest := net.Pipe()
			consoleDialer = &fakeConsoleDialer{conn: ours}
			ws := f.dialAs(t, "/api/vnc/vdi/desk-1", header)
			if _, err := ws.Write([]byte(vncHello + vncAsk + vncText + vncAKey)); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(want))
			_ = guest.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.ReadFull(guest, got); err != nil || string(got) != want {
				t.Errorf("%s with %q off: the guest got %q, %v; want %q", who, rule, got, err, want)
			}
			// The picture passes.
			go func() { _, _ = guest.Write([]byte("picture")) }()
			if n, err := io.ReadFull(ws, got[:7]); err != nil || string(got[:n]) != "picture" {
				t.Errorf("%s: %q, %v", who, got[:n], err)
			}
			_ = guest.Close()
		}
	}
}

// With a rule, RDP goes to Corral's display and nowhere else, also when the
// display is gone after the gate looked.
func TestRules_RDPOnlyToTheDisplay(t *testing.T) {
	f := newRuledFixture(t)
	f.display(true)
	guest := &fakeConsoleDialer{err: errors.New("the guest")}
	consoleDialer = guest
	dialed := 0
	displayDial = func(_, ns, name string) (net.Conn, error) {
		dialed++
		if ns+"/"+name != "vdi/desk-1" {
			t.Errorf("dialed %s/%s", ns, name)
		}
		return nil, kubevirt.ErrNoDisplay
	}
	closed := func() {
		ws := f.dialAs(t, "/api/rdp/vdi/desk-1", ruleCallers["holder"])
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		if n, err := ws.Read(make([]byte, 1)); err == nil {
			t.Errorf("read %d bytes", n)
		}
	}
	f.rules(vdi.RuleUSB)
	if closed(); dialed != 1 || guest.gotName != "" {
		t.Errorf("with a rule: display %d times, guest %q", dialed, guest.gotName)
	}
	f.rules()
	if closed(); dialed != 1 || guest.gotName != "desk-1" {
		t.Errorf("without: display %d times, guest %q", dialed, guest.gotName)
	}
}

// What is off is not offered: the desktop apps and the dashboard go by these
// answers.
func TestRules_WhatIsOffIsNotOffered(t *testing.T) {
	f := newRuledFixture(t)
	admin := ruleCallers["admin"]
	get := func(path string, out any) {
		t.Helper()
		code, body := f.ask(t, "GET", path, admin, "")
		if code != http.StatusOK || json.Unmarshal([]byte(body), out) != nil {
			t.Fatalf("%s = %d %s", path, code, body)
		}
	}
	for _, rule := range append([]string{""}, vdi.RuleNames...) {
		if f.rules(); rule != "" {
			f.rules(rule)
		}
		f.display(false)
		var usb usbAnswer
		get("/api/vms/vdi/desk-1/usb", &usb)
		if on := rule != vdi.RuleUSB; usb.Allowed != on || usb.Enabled != on || usb.Ready != on || !usb.Running {
			t.Errorf("%q off: USB = %+v", rule, usb)
		}
		var rdp struct {
			Open bool
			IP   string
		}
		get("/api/vms/vdi/desk-1/rdp", &rdp)
		if on := rule == ""; rdp.Open != on || (rdp.IP != "") != on {
			t.Errorf("%q off: RDP = %+v", rule, rdp)
		}
		f.display(true)
		if get("/api/vms/vdi/desk-1/rdp", &rdp); !rdp.Open {
			t.Errorf("%q off: Corral's display is not offered", rule)
		}
		var target struct {
			vdi.ConnectTarget
		}
		get("/api/vdi/desktops/vm/vdi/desk-1/connect", &target)
		if on := rule == ""; (target.Protocol == vdi.ProtocolRDP) != on || (target.Direct != "") != on {
			t.Errorf("%q off: connect = %s %q, skipped %v", rule, target.Protocol, target.Direct, target.Skipped)
		}
		var rules struct{ Off []string }
		get("/api/vms/vdi/desk-1/rules", &rules)
		if strings.Join(rules.Off, ",") != rule || rules.Off == nil {
			t.Errorf("%q off: rules = %q", rule, rules.Off)
		}
	}
}

func TestRules_Listing(t *testing.T) {
	f := newRuledFixture(t)
	f.rules(vdi.RuleFiles)
	list := func(display bool) []types.VM {
		vm := types.VM{Name: "desk-1", Namespace: "vdi", Backend: "kubevirt", Pool: "desk", IntegratedDisplay: display, DisplayFiles: display, DisplayFolder: display,
			Capabilities: types.CapabilitiesForBackend("kubevirt"), Endpoints: map[string]string{"rdp": "10.1.2.3:3389", "ssh": "10.1.2.3:22"}}
		plain := vm
		plain.Pool, plain.Endpoints = "", map[string]string{"rdp": "x"}
		vms := []types.VM{vm, plain}
		applyRules(context.Background(), vms)
		if p := vms[1]; p.RulesOff != nil || p.DisplayFiles != display || p.Endpoints["rdp"] == "" {
			t.Errorf("a VM of no pool: %+v", p)
		}
		return vms
	}
	if vm := list(true)[0]; vm.DisplayFiles || !vm.DisplayFolder || !vm.Capabilities.RDP || !slices.Equal(vm.RulesOff, []string{"files"}) {
		t.Errorf("with the display: %+v", vm)
	}
	if vm := list(false)[0]; vm.Capabilities.RDP || vm.Endpoints["rdp"] != "" || vm.Endpoints["ssh"] == "" || !vm.Capabilities.VNC {
		t.Errorf("without the display: %+v", vm)
	}
	f.rules()
	if vm := list(true)[0]; !vm.DisplayFiles || vm.RulesOff != nil {
		t.Errorf("without rules: %+v", vm)
	}
	for _, prefix := range []string{"-A", "corral-vdi-pool-desk"} {
		f.Runner.AddPrefixResponse("kubectl get configmap "+prefix, "", errors.New("timeout"))
	}
	if vm := list(true)[0]; vm.DisplayFiles || vm.DisplayFolder || len(vm.RulesOff) != len(vdi.RuleNames) {
		t.Errorf("with settings that nobody can read: %+v", vm)
	}
}

// The labels in the cluster reach the listing.
func TestRules_ListingFromTheCluster(t *testing.T) {
	f := newRuledFixture(t)
	f.rules(vdi.RuleClipboard)
	f.Runner.AddResponse("kubectl get vms -A -o json", `{"items":[`+ruledVM("clipboard")+`]}`, nil)
	code, body := f.ask(t, "GET", "/api/vms", ruleCallers["admin"], "")
	if code != http.StatusOK || !strings.Contains(body, `"rulesOff":["clipboard"]`) {
		t.Errorf("%d %s", code, body)
	}
}

// A console of a peer's VM goes around the peer when its guest answers here.
// One with rules must not: only its own Corral keeps them.
func TestRules_PeerIsNotPassedBy(t *testing.T) {
	for name, tt := range map[string]struct {
		answer http.HandlerFunc
		direct bool
	}{
		"an older Corral": {http.NotFound, true},
		"no rules":        {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"off":[]}`)) }, true},
		"a rule":          {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"off":["clipboard"]}`)) }, false},
		"an error":        {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, false},
		"something else":  {func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }, false},
	} {
		for _, kind := range []string{"vnc", "rdp"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				isolatedPeerHome(t)
				guest, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = guest.Close() }()
				got := make(chan string, 2)
				go func() {
					if conn, err := guest.Accept(); err == nil {
						got <- "guest"
						_ = conn.Close()
					}
				}()
				peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/v1/inventory":
						_ = json.NewEncoder(w).Encode(map[string]any{"vms": []types.VM{{Name: "desk", Namespace: "vms", Backend: "kubevirt", Endpoints: map[string]string{kind: guest.Addr().String()}}}})
					case "/api/vms/vms/desk/rules":
						tt.answer(w, r)
					case "/api/" + kind + "/vms/desk":
						got <- "peer"
						http.Error(w, "no", http.StatusForbidden)
					default:
						http.NotFound(w, r)
					}
				}))
				defer peer.Close()
				if err := config.SetPeer("lab", peer.URL); err != nil {
					t.Fatal(err)
				}
				fx := NewTestFixture()
				defer fx.Close()
				ns := listVMs(t, fx)[0]["namespace"].(string)
				ws, err := websocket.Dial(wsURL(fx.Server.URL)+"/api/"+kind+"/"+ns+"/desk", "", fx.Server.URL)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = ws.Close() }()
				want := map[bool]string{true: "guest", false: "peer"}[tt.direct]
				select {
				case way := <-got:
					if way != want {
						t.Errorf("the console goes to the %s, want the %s", way, want)
					}
				case <-time.After(5 * time.Second):
					t.Error("the console goes nowhere")
				}
			})
		}
	}
}

// The programs for a folder, a printer and USB devices come over the same
// routes, with the token of a peer.
func TestRules_ThePrograms(t *testing.T) {
	f := newRuledFixture(t)
	for rule, kind := range map[string]string{vdi.RuleFolders: "folder", vdi.RulePrinters: "printer", vdi.RuleUSB: "usb"} {
		dial := func() error {
			conn, err := relay.Dial(context.Background(), f.Server.URL, ruleToken, relay.Path(kind, "vdi", "desk-1", ""), "")
			if err == nil {
				_ = conn.Close()
			}
			return err
		}
		if f.rules(); !strings.Contains(fmt.Sprint(dial()), "no port here") {
			t.Errorf("%s without rules: %v", kind, dial())
		}
		if f.rules(rule); dial() == nil || strings.Contains(fmt.Sprint(dial()), "no port here") {
			t.Errorf("%s with the rule: %v", kind, dial())
		}
	}
}

// The start button writes the rules first, and a start that cannot does not
// happen.
func TestRules_StartOfAVM(t *testing.T) {
	f := newRuledFixture(t)
	f.rules(vdi.RuleClipboard)
	if code, body := f.ask(t, "POST", "/api/vms/vdi/desk-1/start", ruleCallers["admin"], ""); code == http.StatusOK || !strings.Contains(body, "write the rules") {
		t.Errorf("%d %s", code, body)
	}
	for _, c := range f.Runner.Calls() {
		if strings.HasSuffix(c.Name, "virtctl") {
			t.Errorf("ran %v", c.Args)
		}
	}
	f.Runner.AddPrefixResponse("kubectl annotate vm desk-1 -n vdi corral.dev/vdi-rules=clipboard", "", nil)
	f.Runner.AddPrefixResponse("/fake/bin/virtctl start desk-1", "", nil)
	if code, body := f.ask(t, "POST", "/api/vms/vdi/desk-1/start", ruleCallers["admin"], ""); code != http.StatusOK {
		t.Errorf("%d %s", code, body)
	}
}

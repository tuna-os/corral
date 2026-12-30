package web

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

// vmiJSON builds a one-VMI kubectl response with the given IP.
func vmiJSON(ns, name, ip string) string {
	return fmt.Sprintf(`{"items":[{"metadata":{"name":%q,"namespace":%q},
		"status":{"nodeName":"node1","interfaces":[{"ipAddress":%q}]}}]}`, name, ns, ip)
}

func getRDP(t *testing.T, url string) map[string]any {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body map[string]any
	json.NewDecoder(resp.Body).Decode(&body)
	return body
}

func TestRDPCheck_Open(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()

	// A local listener stands in for the VM's RDP port.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	fx.Runner.AddResponseKV("kubectl", []string{"get", "vmis", "-A", "-o", "json"},
		vmiJSON("tailvm", "winvm", "10.1.2.3"), nil)

	orig := rdpDial
	rdpDial = func(addr string) (net.Conn, error) {
		if addr != "10.1.2.3:3389" {
			t.Errorf("dialed %q, want the VMI IP on 3389", addr)
		}
		return net.Dial("tcp", l.Addr().String())
	}
	defer func() { rdpDial = orig }()

	body := getRDP(t, fx.Server.URL+"/api/vms/tailvm/winvm/rdp")
	if body["open"] != true {
		t.Errorf("open = %v, want true (body: %v)", body["open"], body)
	}
	if body["ip"] != "10.1.2.3" {
		t.Errorf("ip = %v, want 10.1.2.3", body["ip"])
	}
}

func TestRDPCheck_Closed(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()

	fx.Runner.AddResponseKV("kubectl", []string{"get", "vmis", "-A", "-o", "json"},
		vmiJSON("tailvm", "linuxvm", "10.1.2.4"), nil)

	orig := rdpDial
	rdpDial = func(addr string) (net.Conn, error) {
		return nil, fmt.Errorf("connection refused")
	}
	defer func() { rdpDial = orig }()

	body := getRDP(t, fx.Server.URL+"/api/vms/tailvm/linuxvm/rdp")
	if body["open"] != false {
		t.Errorf("open = %v, want false", body["open"])
	}
}

func TestRDPCheck_NotRunning(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()

	// No VMIs at all — the VM is stopped.
	fx.Runner.AddResponseKV("kubectl", []string{"get", "vmis", "-A", "-o", "json"},
		`{"items":[]}`, nil)

	body := getRDP(t, fx.Server.URL+"/api/vms/tailvm/stopped/rdp")
	if body["open"] != false {
		t.Errorf("open = %v, want false", body["open"])
	}
	if body["reason"] == nil {
		t.Error("expected a reason for the closed report")
	}
}

// The dashboard compares the display's pod to tell a migration from another end
// of a session. The display needs no IP of the guest, and the VM can be in
// another cluster than the default one.
func TestRDPCheck_Display(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		kubectl     []string
		ip          string
	}{
		{"default cluster", "", nil, "10.1.2.5"},
		{"another cluster", "?context=prod", []string{"--context=prod"}, "10.9.9.9"},
		{"no guest IP", "?context=prod", []string{"--context=prod"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CORRAL_KUBE_CONTEXT", "")
			fx := NewTestFixture()
			defer fx.Close()
			add := func(out string, args ...string) {
				fx.Runner.AddResponseKV("kubectl", append(append([]string{}, tc.kubectl...), args...), out, nil)
			}
			// A VM of the same name in the default cluster is another VM.
			fx.Runner.AddResponseKV("kubectl", []string{"get", "vmis", "-A", "-o", "json"},
				vmiJSON("tailvm", "desk", "10.1.2.5"), nil)
			if tc.query != "" {
				add(vmiJSON("tailvm", "desk", tc.ip), "get", "vmis", "-A", "-o", "json")
			}
			add("virt-launcher-desk-b node1 hook-sidecar-0 \n", "get", "pods", "-n", "tailvm",
				"-l", "vm.kubevirt.io/name=desk", "--field-selector=status.phase=Running",
				"-o", `jsonpath={range .items[*]}{.metadata.name}{" "}{.spec.nodeName}{" "}{.metadata.annotations.corral\.dev/display}{" "}{.metadata.annotations.corral\.dev/display-allows}{"\n"}{end}`)

			body := getRDP(t, fx.Server.URL+"/api/vms/tailvm/desk/rdp"+tc.query)
			if body["open"] != true || body["display"] != true || body["pod"] != "virt-launcher-desk-b" {
				t.Errorf("body = %v, want the display in virt-launcher-desk-b", body)
			}
			if body["ip"] != tc.ip {
				t.Errorf("ip = %v, want %q", body["ip"], tc.ip)
			}
		})
	}
}

// The guest's own RDP server is at the IP it has in the cluster of the request.
func TestRDPCheck_GuestInAnotherContext(t *testing.T) {
	fx := NewTestFixture()
	defer fx.Close()
	fx.Runner.AddResponseKV("kubectl", []string{"--context=prod", "get", "vmis", "-A", "-o", "json"},
		vmiJSON("tailvm", "winvm", "10.9.9.9"), nil)

	orig := rdpDial
	rdpDial = func(addr string) (net.Conn, error) {
		if addr != "10.9.9.9:3389" {
			t.Errorf("dialed %q, want the VMI IP of the context", addr)
		}
		return nil, fmt.Errorf("connection refused")
	}
	defer func() { rdpDial = orig }()

	body := getRDP(t, fx.Server.URL+"/api/vms/tailvm/winvm/rdp?context=prod")
	if body["ip"] != "10.9.9.9" {
		t.Errorf("body = %v, want the VMI IP of the context", body)
	}
}

// A client offers a smart card only if the server says so: an admin turned it
// on, the session ends in the guest's own server, and the pool has no rule.
func TestRDPCheck_Smartcard(t *testing.T) {
	for name, tc := range map[string]struct {
		setting string
		rules   []string
		unread  bool
		display bool
		want    bool
	}{
		"off by default":         {},
		"another value":          {setting: "true"},
		"on":                     {setting: "1", want: true},
		"a pool with a rule":     {setting: "1", rules: []string{vdi.RuleUSB}},
		"another rule":           {setting: "1", rules: []string{vdi.RuleClipboard}},
		"rules nobody can read":  {setting: "1", unread: true},
		"the integrated display": {setting: "1", display: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CORRAL_SMARTCARDS", tc.setting)
			f := newRuledFixture(t)
			f.rules(tc.rules...)
			if tc.unread {
				f.spec("{")
			}
			f.display(tc.display)
			f.Runner.AddResponse("kubectl get vmis -A -o json", vmiJSON("vdi", "desk-1", "10.1.2.3"), nil)

			code, body := f.ask(t, "GET", "/api/vms/vdi/desk-1/rdp", ruleCallers["admin"], "")
			var got map[string]any
			if err := json.Unmarshal([]byte(body), &got); err != nil || code != http.StatusOK {
				t.Fatalf("%d %s", code, body)
			}
			if (got["smartcard"] == true) != tc.want {
				t.Errorf("smartcard = %v, want %v: %s", got["smartcard"], tc.want, body)
			}
			// The case must reach the answer that it is about.
			if (got["display"] == true) != tc.display || (got["open"] == true) != (len(tc.rules) == 0 && !tc.unread) {
				t.Errorf("another answer than the case is about: %s", body)
			}
		})
	}
}

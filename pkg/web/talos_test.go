package web

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/talos"
)

func withTalosHost(t *testing.T) *shell.Fake {
	t.Helper()
	withContexts(t, config.ContextConfig{Name: "hv1", Backend: "talos", Context: "10.0.0.5",
		Talos: &config.TalosContextConfig{Link: "eth0"}})
	fake := shell.NewFake()
	talos.SetRunner(fake)
	t.Cleanup(func() { talos.SetRunner(shell.Real{}) })
	fake.AddResponse("talosctl get virtualmachinespecs --output=json --nodes=10.0.0.5",
		`{"metadata": {"id": "web"}, "spec": {"disks": [{"name": "system", "pool": "vms"}]}}`, nil)
	fake.AddResponse("talosctl get virtualmachinestatuses --output=json --nodes=10.0.0.5", "", nil)
	return fake
}

func TestTalosRoutes(t *testing.T) {
	fake := withTalosHost(t)
	fake.AddResponse("talosctl hypervisor start web --nodes=10.0.0.5", "", nil)
	fake.AddResponse("talosctl hypervisor stop web --nodes=10.0.0.5", "no such guest", errors.New("exit status 1"))
	fake.AddResponse("talosctl hypervisor stop web --graceful=false --nodes=10.0.0.5", "", nil)
	fake.AddPrefixResponse("talosctl patch machineconfig", "", nil)
	fake.AddResponse("talosctl hypervisor storage-pool list vms --nodes=10.0.0.5", "NODE   NAME   SIZE\nn   web__system.qcow2   1 GB\n", nil)

	mux, err := newMux()
	if err != nil {
		t.Fatal(err)
	}
	handler := targetGate(mux)
	for _, tc := range []struct {
		method, path string
		status       int
		body         string
	}{
		{"GET", "/api/vms/talos/web", 200, `"node": "10.0.0.5"`},
		{"GET", "/api/vms/talos/gone", 404, "no VM"},
		{"POST", "/api/vms/talos/web/start?context=10.0.0.5", 200, "ok"},
		{"POST", "/api/vms/talos/web/stop", 500, "no such guest"},
		{"POST", "/api/vms/talos/web/pause", 400, "not supported"},
		{"POST", "/api/vms/talos/web/start?context=10.6.6.6", 400, "not a configured talos context"},
		{"POST", "/api/vms/talos/a%26b/start", 400, "invalid talos guest name"},
		{"DELETE", "/api/vms/talos/web", 200, "web__system.qcow2"},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) {
			t.Errorf("%s %s = %d %s, want %d with %q", tc.method, tc.path, w.Code, w.Body, tc.status, tc.body)
		}
	}
	for _, call := range fake.Calls() {
		if strings.Contains(strings.Join(call.Args, " "), "10.6.6.6") {
			t.Errorf("an unconfigured host was dialled: %v", call.Args)
		}
	}
}

// A browser must not be able to turn a file of the web server into a disk.
func TestTalosCreateRefusesAPathOnThisHost(t *testing.T) {
	fake := withTalosHost(t)
	for _, source := range []string{"/etc/shadow", "../x.qcow2", ""} {
		err := createTalosVM(createRequest{Name: "new", Import: source}, config.ContextConfig{Name: "hv1", Backend: "talos", Context: "10.0.0.5"})
		if err == nil {
			t.Errorf("source %q accepted", source)
		}
	}
	if calls := fake.Calls(); len(calls) != 0 {
		t.Errorf("the host was asked: %v", calls)
	}
}

package web

// The browser demo has desktop pools. This runs the real broker against them,
// so a change in the broker's kubectl use fails here and not on the demo site.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/vdi"
)

func TestDemoDesktops(t *testing.T) {
	t.Setenv("CORRAL_VDI_BROKER", "")
	previousBroker := vdiBroker
	newDemoServer(t) // the demo cluster, and its cleanup
	t.Cleanup(func() {
		vdiBroker = previousBroker
		vdi.SetRunner(shell.Real{})
	})
	if err := enableDemoDesktops(); err != nil {
		t.Fatal(err)
	}
	mux, err := newMux()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(asDemoViewer(mux))
	t.Cleanup(srv.Close)

	post := func(path string) vdi.Desktop {
		t.Helper()
		resp, err := http.Post(srv.URL+path, "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 300 {
			t.Fatalf("POST %s: status %d", path, resp.StatusCode)
		}
		var d vdi.Desktop
		if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		return d
	}
	pools := func() map[string]vdi.PoolStatus {
		var list []vdi.PoolStatus
		getJSON(t, srv, "/api/vdi/pools", &list)
		out := map[string]vdi.PoolStatus{}
		for _, p := range list {
			out[p.Name] = p
		}
		return out
	}

	var mine []vdi.Desktop
	getJSON(t, srv, "/api/vdi/desktops", &mine)
	if len(mine) != 1 || mine[0].Member != "office-1" || mine[0].UpdateReady == "" || !mine[0].Running {
		t.Fatalf("the viewer should hold office-1 with an update that waits: %+v", mine)
	}
	var all []vdi.Desktop
	getJSON(t, srv, "/api/vdi/desktops?all=1", &all)
	if len(all) != 2 || all[1].Owner != demoOther || !all[1].Updating {
		t.Fatalf("the other desktop should update while nobody uses it: %+v", all)
	}
	if p := pools(); p["office"].Free != 1 || p["lab"].Free != 2 || p["lab"].Reserved != 1 {
		t.Fatalf("pools: %+v", p)
	}

	if d := post("/api/vdi/desktops/vm/corral-vms/office-1/update"); !d.UpdateAccepted {
		t.Fatalf("the yes was not recorded: %+v", d)
	}
	if d := post("/api/vdi/pools/vm/corral-vms/lab/claim"); d.Member != "lab-1" || d.StartError != "" || !d.Running {
		t.Fatalf("claim: %+v", d)
	}
	if p := pools(); p["lab"].Free != 1 || p["lab"].Claimed != 1 {
		t.Fatalf("lab after the claim: %+v", p["lab"])
	}

	const settings = "/api/vdi/pools/vm/corral-vms/lab/settings"
	var form vdi.PoolEdit
	getJSON(t, srv, settings, &form)
	form.RulesOff = []string{"usb"}
	body, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("PUT", srv.URL+settings, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	saved, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = saved.Body.Close()
	getJSON(t, srv, settings, &form)
	if saved.StatusCode != http.StatusOK || len(form.RulesOff) != 1 {
		t.Fatalf("the settings of a pool: HTTP %d, %+v", saved.StatusCode, form)
	}

	resp, err := http.Post(srv.URL+"/api/vdi/desktops/vm/corral-vms/office-1/release?files=delete", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if pools()["office"].Free == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("office-1 was not released (status %d): %+v", resp.StatusCode, pools()["office"])
		}
	}
}

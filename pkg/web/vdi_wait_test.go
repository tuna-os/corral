package web

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/vdi"
)

// A desktop that fits on no node says that it waits (#956). Only an admin reads
// the scheduler's message, which names the nodes.
func TestVDI_DesktopThatWaitsForANode(t *testing.T) {
	const says = "0/3 nodes are available: 3 Insufficient memory."
	f := newVDIFixture(t)
	f.cluster.SetUnschedulable(vdiDesk1, says)
	d := f.claim(t, "alice@example.com")
	if !d.Waiting || d.Running || d.WaitReason != "" {
		t.Fatalf("claimed desktop = %+v", d)
	}
	one, all := "/api/vdi/desktops/"+vdiDesk1.ID(), "/api/vdi/desktops"
	for _, path := range []string{one, all, one + "/connect"} {
		req, err := http.NewRequest("GET", f.Server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Tailscale-User-Login", "alice@example.com")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || !strings.Contains(string(body), "waiting") || strings.Contains(string(body), "Insufficient") {
			t.Errorf("GET %s as alice = %s, %v", path, body, err)
		}
	}
	var list []vdi.Desktop
	if f.do(t, "GET", one, "root@example.com", nil, &d); !d.Waiting || d.WaitReason != says {
		t.Errorf("the admin sees %+v", d)
	}
	if f.do(t, "GET", all+"?all=1", "root@example.com", nil, &list); len(list) != 1 || list[0].WaitReason != says {
		t.Errorf("the admin lists %+v", list)
	}
	f.cluster.SetUnschedulable(vdiDesk1, "")
	var ready vdi.Desktop
	if f.do(t, "GET", one, "root@example.com", nil, &ready); ready.Waiting || ready.WaitReason != "" || !ready.Running {
		t.Errorf("a desktop with a node = %+v", ready)
	}
}

package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
)

// scalerCluster is a cluster whose pool may have one desktop more, and where
// each try to make it fails.
type scalerCluster struct {
	vdi.Cluster
	report vdi.ScaleReport
}

func (c *scalerCluster) ScalingPools(string) ([]vdi.PoolRef, error) {
	return []vdi.PoolRef{{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "desk"}}, nil
}

func (c *scalerCluster) PoolView(vdi.PoolRef) (vdi.PoolView, error) {
	return vdi.PoolView{
		Rule:    vdi.ScaleRule{Min: 1, Max: 3, Ready: 1},
		Members: []vdi.ViewMember{{Name: "desk-2"}, {Name: "desk-1"}},
		Report:  c.report,
	}, nil
}

func (c *scalerCluster) GrowPool(vdi.PoolRef, string, vdi.ScaleJob) error   { return nil }
func (c *scalerCluster) ShrinkPool(vdi.PoolRef, string, vdi.ScaleJob) error { return nil }
func (c *scalerCluster) ReportScaling(vdi.PoolRef, vdi.ScaleReport) error   { return nil }

func TestVDI_PoolThatMakesADesktop(t *testing.T) {
	f := newVDIFixture(t)
	f.claim(t, "alice@example.com")
	f.claim(t, "bob@example.com")
	at := time.Now()
	c := &scalerCluster{Cluster: f.cluster, report: vdi.ScaleReport{Failures: 3, FailedAt: &at, Reason: "storage of node-7 is full"}}
	vdiBroker = vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}})
	if err := vdiBroker.Reconcile(); err != nil {
		t.Fatal(err)
	}

	claim := func(login string) (*http.Response, map[string]any) {
		req, err := http.NewRequest("POST", f.Server.URL+"/api/vdi/pools/vm/vdi/desk/claim", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Tailscale-User-Login", login)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body := map[string]any{}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		return resp, body
	}
	for range 2 { // they ask again
		resp, body := claim("carol@example.com")
		if resp.StatusCode != http.StatusConflict || body["making"] != true || body["retryAfter"] != 5.0 || resp.Header.Get("Retry-After") != "5" || body["failing"] != true {
			t.Fatalf("claim = %d %v", resp.StatusCode, body)
		}
		if text := body["error"].(string); !strings.Contains(text, "being made") || strings.Contains(text, "node-7") {
			t.Errorf("text = %q", text)
		}
	}
	// There is a place for one person, and carol has it.
	if resp, body := claim("dave@example.com"); resp.StatusCode != http.StatusConflict || body["making"] != nil {
		t.Errorf("claim of a full pool = %d %v", resp.StatusCode, body)
	}

	for login, reason := range map[string]string{"carol@example.com": "", "root@example.com": "storage of node-7 is full"} {
		var pools []vdi.PoolStatus
		if code := f.do(t, "GET", "/api/vdi/pools", login, nil, &pools); code != http.StatusOK || len(pools) != 1 {
			t.Fatalf("pools = %d %+v", code, pools)
		}
		s := pools[0].Scale
		if s == nil || s.InUse != 2 || s.Max != 3 || !s.Failing || s.CanGrow || s.Reason != reason {
			t.Errorf("for %s = %+v", login, s)
		}
	}
}

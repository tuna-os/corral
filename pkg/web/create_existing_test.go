package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/registry"
)

// createBodies are the two synchronous ways POST /api/vms makes a KubeVirt VM.
var createBodies = map[string]string{
	"generic": `{"name":"web","target":"prod","containerDisk":"quay.io/containerdisks/fedora:42"}`,
	"windows": `{"name":"web","target":"prod","windows":true,"iso":"https://example.com/win.iso"}`,
}

// prodFixture is a server with one kubevirt context named prod, on whose
// cluster every apply works. Its other commands fail.
func prodFixture(t *testing.T) *TestFixture {
	t.Helper()
	withContexts(t, config.ContextConfig{Name: "prod", Backend: "kubevirt", Context: "prod"})
	fx := NewTestFixture()
	t.Cleanup(fx.Close)
	fx.Runner.AddResponse("kubectl --context=prod apply -f -", "applied", nil)
	return fx
}

func applies(fx *TestFixture) int {
	n := 0
	for _, c := range fx.Runner.Calls() {
		if strings.Contains(strings.Join(c.Args, " "), "apply -f -") {
			n++
		}
	}
	return n
}

const prodExists = "kubectl --context=prod get vm --ignore-not-found -o name -n corral-vms web"

// Creation is `kubectl apply`, so on a name that is taken it would rewrite the
// VM that has it. The cluster asked must be the one the create goes to.
func TestHandleCreateVM_RefusesAnExistingVM(t *testing.T) {
	for kind, body := range createBodies {
		t.Run(kind, func(t *testing.T) {
			fx := prodFixture(t)
			fx.Runner.AddResponse(prodExists, "Warning: something else\nvirtualmachine.kubevirt.io/web\n", nil)
			resp := mustPost(t, fx.Server.URL+"/api/vms", body)
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusConflict {
				t.Errorf("status %d, want 409", resp.StatusCode)
			}
			if n := applies(fx); n != 0 {
				t.Errorf("%d manifests were applied over the existing VM", n)
			}
		})
	}
}

func TestHandleCreateVM_RefusesWhenTheCheckFails(t *testing.T) {
	for kind, body := range createBodies {
		t.Run(kind, func(t *testing.T) {
			fx := prodFixture(t)
			fx.Runner.AddResponse(prodExists, "Unable to connect to the server", errors.New("exit status 1"))
			resp := mustPost(t, fx.Server.URL+"/api/vms", body)
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusBadGateway {
				t.Errorf("status %d, want 502", resp.StatusCode)
			}
			if n := applies(fx); n != 0 {
				t.Errorf("%d manifests were applied without knowing whether the VM exists", n)
			}
		})
	}
}

// The generated password exists nowhere else, so a create that could not save
// it must not look like a success.
func TestHandleCreateVM_ReportsAnUnsavedPassword(t *testing.T) {
	for kind, body := range createBodies {
		t.Run(kind, func(t *testing.T) {
			fx := prodFixture(t)
			fx.Runner.AddResponse(prodExists, "", nil)
			blocker := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(blocker, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			store = registry.NewStoreAt(filepath.Join(blocker, "registry.json"))
			resp := mustPost(t, fx.Server.URL+"/api/vms", body)
			defer func() { _ = resp.Body.Close() }()
			var result map[string]string
			if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(result["error"], "was created but") {
				t.Fatalf("HTTP %d %v, want a 500 that says the VM was created", resp.StatusCode, result)
			}
		})
	}
}

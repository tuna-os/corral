package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/tuna-os/corral/pkg/move"
)

// testMarketplaceIndex is the plugin index every test sees.
const testMarketplaceIndex = `{"schemaVersion":"corral.marketplace/v2","name":"test","publisher":{"name":"test"},"plugins":[
  {"name":"listed","description":"A plugin in the test index","version":"1.0.0","license":"Apache-2.0",
   "pluginApi":"corral.plugin/v1","publisher":{"name":"test"},"capabilities":["test"],"supportedBackends":["all"],
   "platforms":{"linux/amd64":{"url":"https://plugins.invalid/listed",
     "sha256":"0000000000000000000000000000000000000000000000000000000000000000"}}}]}`

// TestMain gives the package a private HOME and a stub kubeconfig.
//
// HOME, because config.ConfigDir resolves under it: without this the suite
// reads — and, through handlers that persist settings, writes — the developer's
// real ~/.config/corral. That made results order-dependent, since a context or
// backend default written by one test changed what config.Contexts returned for
// every later one. It also isolates qemu.VMHome, so local-backend listings see
// an empty machine instead of the developer's actual VMs.
//
// KUBECONFIG, because config.Contexts only offers the legacy kubevirt context
// when the host has a kubeconfig. Without one the cluster paths would be green
// on a dev box and red on a bare CI runner. Individual tests reassign HOME to
// their own t.TempDir for SSH-key fixtures, and KUBECONFIG survives that.
//
// Nothing here talks to a real cluster: every kubectl call goes through the
// fake runner wired up by NewTestFixture.
//
// Nor to the internet. The plugin marketplace is a local server with one
// plugin: the built-in one needs GitHub, and then the Sigstore trust root,
// whose client retries for some 20 s when it cannot connect. Every other
// outside request goes to a proxy address where nothing listens, so it fails
// at once, on every machine alike. Loopback requests never use a proxy.
//
// Scratch space is stubbed ample for the same reason: move planning refuses
// when the probe reports less room than the provisioned disk, and the real
// answer depends on the developer's or runner's filesystem, not the code.
func TestMain(m *testing.M) {
	move.SetFreeSpaceFunc(func(string) (int64, error) { return 1 << 40, nil })
	dir, err := os.MkdirTemp("", "corral-web-home-*")
	if err != nil {
		panic(err)
	}
	kubeconfig := filepath.Join(dir, "kubeconfig")
	const stub = "apiVersion: v1\nkind: Config\nclusters: []\ncontexts: []\nusers: []\n"
	if err := os.WriteFile(kubeconfig, []byte(stub), 0o600); err != nil {
		panic(err)
	}
	os.Setenv("HOME", dir)
	_ = os.Unsetenv("XDG_CONFIG_HOME")
	os.Setenv("KUBECONFIG", kubeconfig)

	marketplace := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(testMarketplaceIndex))
	}))
	_ = os.Setenv("CORRAL_MARKETPLACE_URLS", marketplace.URL+"/index.json")
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		_ = os.Setenv(name, "http://127.0.0.1:1")
	}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		_ = os.Unsetenv(name)
	}

	code := m.Run()
	marketplace.Close()
	os.RemoveAll(dir)
	os.Exit(code)
}

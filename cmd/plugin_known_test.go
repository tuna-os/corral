package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/plugin"
)

// A marketplace that Corral knows is added by its name, with its signer.
func TestMarketplaceAdd_KnownByName(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("CORRAL_MARKETPLACE_URL", "")
	t.Setenv("CORRAL_MARKETPLACE_URLS", "")
	add := func(args ...string) error { return marketplaceAddCmd.RunE(marketplaceAddCmd, args) }

	if err := add("elsewhere"); err == nil || !strings.Contains(err.Error(), "URL") {
		t.Errorf("add elsewhere = %v, want a request for its URL", err)
	}
	// The signer of a known source is not up for change under its name.
	if err := marketplaceAddCmd.Flags().Set("signer-identity", "https://example.com/other"); err != nil {
		t.Fatal(err)
	}
	err := add("tuna-os")
	if resetErr := marketplaceAddCmd.Flags().Set("signer-identity", ""); resetErr != nil {
		t.Fatal(resetErr)
	}
	if err == nil {
		t.Error("add tuna-os took another signer")
	}

	if err := add("tuna-os"); err != nil {
		t.Fatal(err)
	}
	sources := plugin.Sources()
	got := sources[len(sources)-1]
	want, _ := plugin.KnownSource("tuna-os")
	if len(sources) != 2 || got.URL != want.URL || !got.Enabled || got.AllowUnverified {
		t.Fatalf("sources = %+v, want the built-in one and tuna-os", sources)
	}
	if anchor := got.TrustAnchor(); anchor == nil || *anchor != *want.Signer || !anchor.Valid() {
		t.Errorf("signer = %+v, want %+v", anchor, want.Signer)
	}
}

// Asking for a plugin of a known marketplace says how to get it, and only as
// long as that marketplace is not added.
func TestPluginInstall_NamesTheKnownMarketplace(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("CORRAL_PLUGIN_DIR", t.TempDir())
	t.Setenv("CORRAL_MARKETPLACE_URL", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"schemaVersion":"` + plugin.MarketplaceAPIV2 + `","name":"m","publisher":{"name":"p"},"plugins":[]}`))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CORRAL_MARKETPLACE_URLS", srv.URL)

	install := func(name string) string {
		err := pluginInstallCmd.RunE(pluginInstallCmd, []string{name})
		if err == nil {
			t.Fatalf("install %s: no error", name)
		}
		return err.Error()
	}
	const hint = "corral marketplace add tuna-os"
	if got := install("bootc-vdi"); !strings.Contains(got, hint) {
		t.Errorf("install bootc-vdi = %q, want %q in it", got, hint)
	}
	if got := install("nothing"); strings.Contains(got, hint) {
		t.Errorf("install nothing = %q, want no hint", got)
	}
}

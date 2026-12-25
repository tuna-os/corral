package plugin

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The compiled-in list and the published index must name the same plugins.
func TestFirstPartyMatchesTheMarketplace(t *testing.T) {
	data, err := os.ReadFile("../../marketplace/index.json")
	if err != nil {
		t.Fatal(err)
	}
	var idx struct {
		Plugins []struct {
			Name              string
			SupportedBackends []string
		}
	}
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatal(err)
	}
	published := map[string][]string{}
	for _, p := range idx.Plugins {
		if p.Name != "incus" { // a compatibility binary that is not published
			published[p.Name] = p.SupportedBackends
		}
	}
	if got, want := slices.Sorted(maps.Keys(firstParty)), slices.Sorted(maps.Keys(published)); !slices.Equal(got, want) {
		t.Fatalf("firstParty names %v, the marketplace has %v", got, want)
	}
	for name, backends := range published {
		if len(backends) > 0 && !reflect.DeepEqual(backends, firstParty[name]) {
			t.Errorf("%s supports %v, firstParty says %v", name, backends, firstParty[name])
		}
	}
}

func TestFetchable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CORRAL_PLUGIN_DIR", dir)
	t.Setenv("PATH", dir)
	if !Fetchable("bootc") || Fetchable("bootcc") {
		t.Error("only a first-party plugin name is fetchable")
	}
	if err := os.WriteFile(filepath.Join(dir, "corral-bootc"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if Fetchable("bootc") {
		t.Error("an installed plugin is fetched again")
	}
}

// Game streams are fetched on need like the other first-party plugins.
func TestSunshineIsFetchable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CORRAL_PLUGIN_DIR", dir)
	t.Setenv("PATH", dir)
	if !Fetchable("sunshine") {
		t.Error("corral sunshine is not offered for installation")
	}
}

// A plugin in the list but not in the publish loop has no binary to fetch.
func TestPublishBuildsEveryFirstPartyPlugin(t *testing.T) {
	data, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	loop := regexp.MustCompile(`for plugin in ([a-z ]+); do`).FindStringSubmatch(string(data))
	if loop == nil {
		t.Fatal("ci.yml has no plugin build loop")
	}
	if got, want := slices.Sorted(slices.Values(strings.Fields(loop[1]))), slices.Sorted(maps.Keys(firstParty)); !slices.Equal(got, want) {
		t.Errorf("publish-plugins builds %v, firstParty names %v", got, want)
	}
}

func TestForBackend(t *testing.T) {
	if got := ForBackend("kubevirt"); !slices.Contains(got, "bootc") || slices.Contains(got, "auth") {
		t.Errorf("kubevirt plugins = %v", got)
	}
	if got := ForBackend("qemu"); len(got) != 0 {
		t.Errorf("qemu plugins = %v", got)
	}
}

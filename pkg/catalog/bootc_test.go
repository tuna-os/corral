package catalog

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// namesBeforeBootables are the bootc names that Corral had when its catalog
// was its own list, before it came from bootables.org.
var namesBeforeBootables = []string{
	"fedora-bootc", "fedora-bootc-43", "fedora-bootc-44", "centos-bootc-stream9", "centos-bootc-stream10",
	"aurora", "aurora-dx", "aurora-nvidia-open", "bazzite", "bazzite-deck", "bazzite-dx", "bazzite-dx-gnome",
	"bazzite-dx-nvidia", "bazzite-dx-nvidia-gnome", "bazzite-gnome", "bluefin", "bluefin-dx",
	"bluefin-dx-nvidia-open", "bluefin-nvidia-open", "kinoite-main", "kinoite-nvidia", "projectbluefin-base",
	"projectbluefin-bluefin", "projectbluefin-bluefin-lts", "projectbluefin-bluefin-lts-hwe",
	"projectbluefin-bluefin-lts-hwe-nvidia", "projectbluefin-bluefin-nvidia", "projectbluefin-dakota",
	"projectbluefin-dakota-nvidia", "projectbluefin-lab-runner", "projectbluefin-lab-runner-aarch64",
	"projectbluefin-lab-runner-x86_64", "projectbluefin-skopeo", "projectbluefin-skopeo-aarch64",
	"projectbluefin-skopeo-x86_64", "projectbluefin-static", "projectbluefin-static-aarch64",
	"projectbluefin-static-x86_64", "silverblue-main", "silverblue-nvidia", "steambox", "steambox-gnome",
	"tuna-albacore", "tuna-arch-bootc", "tuna-bonito", "tuna-bootc-installer", "tuna-bootc-migrate-composefs",
	"tuna-centos-bootc", "tuna-chunkah", "tuna-corral", "tuna-dakota", "tuna-debian-bootc", "tuna-decks-rust",
	"tuna-grouper", "tuna-hanthor-rust", "tuna-letters-rust", "tuna-mariner", "tuna-mock-runner",
	"tuna-skipjack", "tuna-tables-rust", "tuna-tacklebox", "tuna-tavern", "tuna-yellowfin", "ucore",
	"ucore-hci", "ucore-minimal",
}

// People have these names in scripts, so each must keep giving an image.
func TestEveryNameBeforeBootablesStillResolves(t *testing.T) {
	for _, name := range namesBeforeBootables {
		if got := ResolveBootc(name); got == name || !strings.Contains(got, "/") {
			t.Errorf("ResolveBootc(%q) = %q, want an image reference", name, got)
		}
	}
	for name, want := range map[string]string{
		"bluefin":          "ghcr.io/ublue-os/bluefin:stable",
		"bazzite":          "ghcr.io/ublue-os/bazzite:stable",
		"tuna-bonito":      "ghcr.io/tuna-os/bonito:gnome",     // has a new name
		"steambox":         "ghcr.io/ublue-os/steambox:latest", // not on bootables.org
		"kinoite-nvidia":   "ghcr.io/ublue-os/kinoite-nvidia:latest",
		"tuna-bonito-xfce": "ghcr.io/tuna-os/bonito:xfce", // one repository, many desktops
	} {
		if got := ResolveBootc(name); got != want {
			t.Errorf("ResolveBootc(%q) = %q, want %q", name, got, want)
		}
	}
}

var (
	bootcNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	bootcRefPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.[a-z]+(:[0-9]+)?(/[a-z0-9][a-z0-9._-]*)+:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
)

func TestBootcNamesAndRefs(t *testing.T) {
	seen := map[string]bool{}
	check := func(name, ref string) {
		t.Helper()
		if seen[name] {
			t.Errorf("the name %q is there twice", name)
		}
		seen[name] = true
		if !bootcNamePattern.MatchString(name) {
			t.Errorf("bad name %q", name)
		}
		if !bootcRefPattern.MatchString(ref) {
			t.Errorf("%s: bad reference %q", name, ref)
		}
	}
	for _, b := range BootcImages {
		check(b.Name, b.Image)
	}
	for _, old := range BootcOldNames {
		check(old.Name, old.Image)
		if old.Note == "" {
			t.Errorf("%s: no note", old.Name)
		}
	}
}

func TestBootablesListings(t *testing.T) {
	for _, b := range generatedBootcImages {
		if len(b.Architectures) == 0 || b.Publisher == "" || b.Base == "" {
			t.Errorf("%s: missing fields: %+v", b.Name, b)
		}
		if !strings.HasPrefix(b.Page, "https://bootables.org/image.html?id=") {
			t.Errorf("%s: page %q", b.Name, b.Page)
		}
		s := b.Signer
		if keyless := s.Issuer != "" && s.Identity != ""; keyless == (s.Key != "") {
			t.Errorf("%s: the signer needs either an identity or a key: %+v", b.Name, s)
		}
		if s.Identity != "" {
			if _, err := regexp.Compile(s.Identity); err != nil || s.Identity[0] != '^' || !strings.HasSuffix(s.Identity, "$") {
				t.Errorf("%s: identity %q is not an anchored expression: %v", b.Name, s.Identity, err)
			}
		}
	}
}

func TestImagesThatSuitAVMComeFirst(t *testing.T) {
	rank := func(b BootcImage) int {
		switch {
		case b.MadeFor != "" || b.Stale || !slices.Contains(b.Architectures, "amd64"):
			return 2
		case b.Experimental:
			return 1
		}
		return 0
	}
	if !slices.IsSortedFunc(generatedBootcImages, func(a, b BootcImage) int { return rank(a) - rank(b) }) {
		t.Error("the images are not sorted by how well they suit a VM")
	}
	if b := FindBootc("bazzite-deck"); b == nil || b.MadeFor != "handhelds" {
		t.Errorf("bazzite-deck = %+v, want it marked as made for handhelds", b)
	}
}

func TestSearchBootc(t *testing.T) {
	if got := SearchBootc("", ""); len(got) != len(BootcImages) {
		t.Errorf("an empty search gave %d of %d images", len(got), len(BootcImages))
	}
	for _, tc := range []struct {
		term, desktop string
		want, not     string
	}{
		{"", "gnome", "bluefin", "aurora"},
		{"", "KDE", "aurora", "bluefin"},
		{"", "none", "fedora-bootc", "bluefin"},
		{"arch linux", "", "tuna-marlin-gnome", "bluefin"},
		{"universal blue", "gnome", "bluefin", "tuna-bonito-gnome"},
	} {
		var names []string
		for _, b := range SearchBootc(tc.term, tc.desktop) {
			names = append(names, b.Name)
		}
		if !slices.Contains(names, tc.want) || slices.Contains(names, tc.not) {
			t.Errorf("SearchBootc(%q, %q) = %v, want it to have %s and not %s", tc.term, tc.desktop, names, tc.want, tc.not)
		}
	}
}

func TestBootcNotice(t *testing.T) {
	for name, want := range map[string]string{
		"tuna-bonito":                  "now called tuna-bonito-gnome",
		"steambox":                     "not in the bootables.org catalog",
		"bazzite-deck":                 "made for handhelds",
		"bluefin":                      "",
		"ghcr.io/ublue-os/bluefin:gts": "",
	} {
		if got := BootcNotice(name); !strings.Contains(got, want) || (want == "") != (got == "") {
			t.Errorf("BootcNotice(%q) = %q, want %q in it", name, got, want)
		}
	}
}

func TestBootcTables(t *testing.T) {
	var out bytes.Buffer
	images := []BootcImage{{
		Name: "x", Image: "ghcr.io/x/x:latest", Description: "about x", Desktop: "GNOME", Base: "Fedora 44",
		Architectures: []string{"amd64", "arm64"}, Experimental: true, Stale: true, MadeFor: "NVIDIA GPUs",
	}, {Name: "bare", Image: "ghcr.io/x/bare:latest", Description: "about bare"}}
	if err := WriteBootcTable(&out, images, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"GNOME", "Fedora 44", "amd64,arm64", "experimental, for NVIDIA GPUs, no recent build", "about x", "about bare"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := WriteBootcTable(&out, images, true); err != nil || !strings.Contains(out.String(), "ghcr.io/x/x:latest") {
		t.Errorf("no reference in\n%s (%v)", out.String(), err)
	}
	out.Reset()
	if err := WriteBootcOldNames(&out); err != nil || !strings.Contains(out.String(), "tuna-bonito ") {
		t.Errorf("no old name in\n%s (%v)", out.String(), err)
	}
}

package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
)

func TestTheme_GetAndPut_StandardMode(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	activeTheme = themeDefaults
	cliTheme = ThemeConfig{}

	mux, err := newMux()
	if err != nil {
		t.Fatalf("newMux: %v", err)
	}

	// Initial GET should return defaults
	req := httptest.NewRequest(http.MethodGet, "/api/theme", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/theme: expected 200, got %d", rec.Code)
	}
	var theme ThemeConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &theme); err != nil {
		t.Fatalf("decode theme: %v", err)
	}
	if theme.Accent != themeDefaults.Accent || theme.BrandTitle != themeDefaults.BrandTitle {
		t.Errorf("expected default theme, got %+v", theme)
	}

	// PUT should update active theme and persist to config.yaml
	putBody := `{"accent":"#10b981","brand_title":"CustomBrand","brand_subtitle":"Staging"}`
	req = httptest.NewRequest(http.MethodPut, "/api/theme", strings.NewReader(putBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/theme: expected 200, got %d", rec.Code)
	}
	var updated ThemeConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated theme: %v", err)
	}
	if updated.Accent != "#10b981" || updated.BrandTitle != "CustomBrand" || updated.BrandSubtitle != "Staging" {
		t.Errorf("updated theme mismatch: %+v", updated)
	}

	// Verify it was saved to config.yaml
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if cfg.Web.Accent != "#10b981" || cfg.Web.BrandTitle != "CustomBrand" || cfg.Web.BrandSubtitle != "Staging" {
		t.Errorf("config.yaml not updated properly: %+v", cfg.Web)
	}
}

// The Settings page sends every field, so an empty one is a cleared one. A
// client that leaves a field out keeps it.
func TestTheme_Put_EmptyClearsAndMissingKeeps(t *testing.T) {
	for _, demo := range []bool{false, true} {
		t.Run(fmt.Sprintf("demo=%v", demo), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", "")
			prevDemo, prevTheme, prevCLI := demoMode, activeTheme, cliTheme
			demoMode, activeTheme, cliTheme = demo, themeDefaults, ThemeConfig{}
			t.Cleanup(func() { demoMode, activeTheme, cliTheme = prevDemo, prevTheme, prevCLI })

			put := func(body string) ThemeConfig {
				t.Helper()
				rec := httptest.NewRecorder()
				handlePutTheme(rec, httptest.NewRequest(http.MethodPut, "/api/theme", strings.NewReader(body)))
				if rec.Code != http.StatusOK {
					t.Fatalf("PUT /api/theme: got %d: %s", rec.Code, rec.Body)
				}
				var got ThemeConfig
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Fatalf("decode theme: %v", err)
				}
				return got
			}

			put(`{"accent":"#10b981","brand_title":"Lab","brand_emoji":"X","brand_subtitle":"Staging","custom_css":"a{}"}`)
			got := put(`{"accent":"","brand_emoji":"","brand_subtitle":"","custom_css":""}`)
			want := themeDefaults
			want.Accent, want.Accent2, want.BrandTitle = "#10b981", deriveAccent2("#10b981"), "Lab"
			if got != want {
				t.Errorf("after clearing:\n got %+v\nwant %+v", got, want)
			}
			if demo {
				return
			}
			cfg, err := config.Load("")
			if err != nil {
				t.Fatalf("config.Load: %v", err)
			}
			if w := cfg.Web; w.BrandTitle != "Lab" || w.BrandEmoji != "" || w.BrandSubtitle != "" || w.CustomCSS != "" {
				t.Errorf("config.yaml after clearing: %+v", w)
			}
		})
	}
}

func TestTheme_Put_DemoMode_MemoryOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")

	activeTheme = themeDefaults
	cliTheme = ThemeConfig{}
	prevDemo := demoMode
	// Only the theme handler's demo switch is under test. EnableDemo would
	// also swap every backend seam for the fake cluster and leak it into
	// later tests; newDemoServer is the helper that restores those.
	demoMode = true
	t.Cleanup(func() {
		demoMode = prevDemo
		activeTheme = themeDefaults
		cliTheme = ThemeConfig{}
	})

	mux, err := newMux()
	if err != nil {
		t.Fatalf("newMux: %v", err)
	}

	cfgPath := config.DefaultPath()
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("expected config file %q not to exist before PUT", cfgPath)
	}

	putBody := `{"accent":"#22c55e","brand_title":"SmokeTest"}`
	req := httptest.NewRequest(http.MethodPut, "/api/theme", bytes.NewBufferString(putBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/theme: expected 200, got %d", rec.Code)
	}

	var theme ThemeConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &theme); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if theme.Accent != "#22c55e" || theme.BrandTitle != "SmokeTest" {
		t.Errorf("theme not updated in memory: %+v", theme)
	}

	// Config file must NOT exist on disk
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Errorf("demo PUT /api/theme wrote config to %s", cfgPath)
	}
}

// Sending the default accent back must not move accent_2.
//
// Restoring a theme sends its accent again. Every path that sets an accent
// used to recompute accent_2 as darkenHex(accent), and the default accent
// darkens to #d27736 rather than the designed default of #d9742e, so a
// round-trip through the default shifted accent_2 to a colour nobody chose.
func TestTheme_DefaultAccentKeepsItsDesignedCompanion(t *testing.T) {
	saved := activeTheme
	t.Cleanup(func() { activeTheme = saved })

	activeTheme = themeDefaults
	applyThemeUpdate(themeUpdate{Accent: "#22c55e"})
	if activeTheme.Accent2 == themeDefaults.Accent2 {
		t.Fatalf("a different accent kept the default accent_2 %s; it should derive one", activeTheme.Accent2)
	}

	// Back to the default, and accent_2 has to come back with it.
	applyThemeUpdate(themeUpdate{Accent: themeDefaults.Accent})
	if activeTheme.Accent2 != themeDefaults.Accent2 {
		t.Fatalf("returning to the default accent left accent_2 at %s, want %s",
			activeTheme.Accent2, themeDefaults.Accent2)
	}

	// The same colour in capitals is the same colour.
	applyThemeUpdate(themeUpdate{Accent: strings.ToUpper(themeDefaults.Accent)})
	if activeTheme.Accent2 != themeDefaults.Accent2 {
		t.Fatalf("the default accent in capitals gave accent_2 %s, want %s",
			activeTheme.Accent2, themeDefaults.Accent2)
	}
}

// An explicit accent_2 wins over anything derived, from any source.
func TestTheme_ExplicitAccent2Wins(t *testing.T) {
	saved := activeTheme
	t.Cleanup(func() { activeTheme = saved })

	activeTheme = themeDefaults
	applyThemeUpdate(themeUpdate{Accent: themeDefaults.Accent, Accent2: "#123456"})
	if activeTheme.Accent2 != "#123456" {
		t.Fatalf("an explicit accent_2 was overridden: got %s", activeTheme.Accent2)
	}
}

// Every other accent still gets a derived companion.
func TestTheme_DeriveAccent2(t *testing.T) {
	if got := deriveAccent2("#22c55e"); got != darkenHex("#22c55e") {
		t.Errorf("deriveAccent2 for a custom accent = %s, want darkenHex = %s", got, darkenHex("#22c55e"))
	}
	if got := deriveAccent2(themeDefaults.Accent); got != themeDefaults.Accent2 {
		t.Errorf("deriveAccent2 for the default accent = %s, want %s", got, themeDefaults.Accent2)
	}
}

// Run with -race: pages are served while an admin changes the theme.
func TestTheme_ReadsAndWritesDoNotRace(t *testing.T) {
	saved := currentTheme()
	t.Cleanup(func() { activeTheme = saved })
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			applyThemeUpdate(themeUpdate{Accent: "#123456"})
			loadThemeFromConfig(&config.Config{})
			applyCLITheme()
		}
	}()
	for range 100 {
		injectTheme("<head></head>")
		handleGetTheme(httptest.NewRecorder(), nil)
	}
	<-done
}

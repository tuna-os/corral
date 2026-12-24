package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	escape "html"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/tuna-os/corral/pkg/config"
)

// ThemeConfig is the assembled theme — CLI flags override config.yaml, which
// overrides the built-in defaults.
type ThemeConfig struct {
	Accent        string `json:"accent"`
	Accent2       string `json:"accent_2"`
	BrandTitle    string `json:"brand_title"`
	BrandEmoji    string `json:"brand_emoji"`
	BrandSubtitle string `json:"brand_subtitle"`
	CustomCSS     string `json:"custom_css"`
}

// Built-in defaults. The empty BrandEmoji sentinel means "show the emoji";
// only an explicit empty-string from the user suppresses it.
var themeDefaults = ThemeConfig{
	Accent:        "#f0883e",
	Accent2:       "#d9742e",
	BrandTitle:    "Corral",
	BrandEmoji:    "\U0001F920", // 🤠
	BrandSubtitle: "Virtual Environment",
}

var (
	themeMu     sync.RWMutex // guards activeTheme
	activeTheme ThemeConfig
	cliTheme    ThemeConfig // CLI overrides saved separately so they win over config file
)

func init() {
	activeTheme = themeDefaults
}

// currentTheme is a copy of the active theme: a PUT may replace it while a
// page is being served.
func currentTheme() ThemeConfig {
	themeMu.RLock()
	defer themeMu.RUnlock()
	return activeTheme
}

// SetCLITheme records CLI flag overrides. Called before Serve.
func SetCLITheme(accent, brandTitle, brandEmoji, brandSubtitle, customCSS string) {
	cliTheme.Accent = accent
	cliTheme.BrandTitle = brandTitle
	cliTheme.BrandEmoji = brandEmoji
	cliTheme.BrandSubtitle = brandSubtitle
	if customCSS != "" {
		data, err := os.ReadFile(customCSS)
		if err == nil {
			cliTheme.CustomCSS = strings.TrimSpace(string(data))
		}
	}
}

// applyCLITheme applies CLI overrides on top of the current theme.
// Called after loadThemeFromConfig so CLI flags always win.
func applyCLITheme() {
	themeMu.Lock()
	defer themeMu.Unlock()
	if cliTheme.Accent != "" {
		activeTheme.Accent = cliTheme.Accent
		activeTheme.Accent2 = deriveAccent2(cliTheme.Accent)
	}
	if cliTheme.BrandTitle != "" {
		activeTheme.BrandTitle = cliTheme.BrandTitle
	}
	if cliTheme.BrandEmoji != "" {
		activeTheme.BrandEmoji = cliTheme.BrandEmoji
	}
	if cliTheme.BrandSubtitle != "" {
		activeTheme.BrandSubtitle = cliTheme.BrandSubtitle
	}
	if cliTheme.CustomCSS != "" {
		activeTheme.CustomCSS = cliTheme.CustomCSS
	}
}

// loadThemeFromConfig reads config.yaml and applies non-zero values on top of
// the current theme (which may already include CLI overrides — those win). Only
// fields that haven't already been set by CLI flags are applied.
func loadThemeFromConfig(cfg *config.Config) {
	themeMu.Lock()
	defer themeMu.Unlock()
	if cfg.Web.Accent != "" {
		activeTheme.Accent = cfg.Web.Accent
		activeTheme.Accent2 = deriveAccent2(cfg.Web.Accent)
	}
	if cfg.Web.Accent2 != "" {
		activeTheme.Accent2 = cfg.Web.Accent2
	}
	if cfg.Web.BrandTitle != "" {
		activeTheme.BrandTitle = cfg.Web.BrandTitle
	}
	if cfg.Web.BrandEmoji != "" {
		activeTheme.BrandEmoji = cfg.Web.BrandEmoji
	}
	if cfg.Web.BrandSubtitle != "" {
		activeTheme.BrandSubtitle = cfg.Web.BrandSubtitle
	}
	if cfg.Web.CustomCSS != "" {
		activeTheme.CustomCSS = cfg.Web.CustomCSS
	}
}

// deriveAccent2 is the second accent to use when only the first was given.
//
// Three places set the accent - a CLI flag, config.yaml and a PUT to
// /api/theme - and each used to compute accent_2 as darkenHex(accent). That
// rule disagrees with the built-in pair: the default accent darkens to #d27736,
// but the default accent_2 is the hand-picked #d9742e. So sending the default
// accent back, which is what restoring a theme does, silently shifted accent_2
// to a colour nobody chose.
//
// The default accent keeps the companion it was designed with, and any other
// accent gets a derived one. Case is ignored because #F0883E is the same
// colour; an explicit accent_2 from any source still wins over both.
func deriveAccent2(accent string) string {
	if strings.EqualFold(accent, themeDefaults.Accent) {
		return themeDefaults.Accent2
	}
	return darkenHex(accent)
}

// darkenHex returns a slightly darkened variant of a CSS hex colour string by
// reducing each RGB component by ~12%. Returns the original for invalid input.
func darkenHex(hex string) string {
	h := strings.TrimPrefix(hex, "#")
	if len(h) != 6 {
		return hex
	}
	r, g, b := h[0:2], h[2:4], h[4:6]
	dim := func(c string) string {
		v := int(hexToByte(c))
		v = v * 7 / 8 // ~87.5%
		return fmt.Sprintf("%02x", v)
	}
	return "#" + dim(r) + dim(g) + dim(b)
}

func hexToByte(hex string) byte {
	v := byte(0)
	for _, c := range []byte(hex) {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v += c - '0'
		case c >= 'a' && c <= 'f':
			v += c - 'a' + 10
		case c >= 'A' && c <= 'F':
			v += c - 'A' + 10
		}
	}
	return v
}

// themeStyle returns the <style> block that overrides CSS custom properties and
// injects custom CSS. Safe to include in <head>.
func (t ThemeConfig) themeStyle() string {
	var b strings.Builder
	b.WriteString("<style id=\"corral-theme\">\n")
	b.WriteString(":root {\n")
	fmt.Fprintf(&b, "  --accent: %s;\n", t.Accent)
	fmt.Fprintf(&b, "  --accent-2: %s;\n", t.Accent2)
	b.WriteString("}\n")
	if t.CustomCSS != "" {
		b.WriteString(t.CustomCSS)
		b.WriteString("\n")
	}
	// Only the closing tag below may end the element. In CSS, \/ is a slash.
	return strings.ReplaceAll(b.String(), "</", `<\/`) + "</style>"
}

// injectTheme rewrites the embedded index.html with the active theme.
func injectTheme(html string) string {
	theme := currentTheme()
	// Inject the theme <style> block before </head>.
	html = strings.Replace(html, "</head>", theme.themeStyle()+"\n</head>", 1)

	// Branding: replace the hardcoded header content.
	oldBrand := `<div class="brand">🤠 <strong>Corral</strong> <span>Virtual Environment</span></div>`
	emojiSpan := ""
	if theme.BrandEmoji != "" {
		emojiSpan = escape.EscapeString(theme.BrandEmoji) + " "
	}
	newBrand := fmt.Sprintf(`<div class="brand">%s<strong>%s</strong> <span>%s</span></div>`,
		emojiSpan, escape.EscapeString(theme.BrandTitle), escape.EscapeString(theme.BrandSubtitle))
	html = strings.Replace(html, oldBrand, newBrand, 1)

	return html
}

// handleGetTheme returns the current theme as JSON.
func handleGetTheme(w http.ResponseWriter, r *http.Request) {
	jsonResp(w, http.StatusOK, currentTheme())
}

// themeUpdate is the body of PUT /api/theme. A field that is not sent stays as
// it is. An empty brand or CSS field clears what was set, and the built-in
// default is back; an empty accent keeps the one there is.
type themeUpdate struct {
	Accent        string  `json:"accent"`
	Accent2       string  `json:"accent_2"`
	BrandTitle    *string `json:"brand_title"`
	BrandEmoji    *string `json:"brand_emoji"`
	BrandSubtitle *string `json:"brand_subtitle"`
	CustomCSS     *string `json:"custom_css"`
}

// applyThemeUpdate modifies activeTheme with the fields that req sets.
func applyThemeUpdate(req themeUpdate) {
	themeMu.Lock()
	defer themeMu.Unlock()
	if req.Accent != "" {
		activeTheme.Accent = req.Accent
		activeTheme.Accent2 = deriveAccent2(req.Accent)
	}
	if req.Accent2 != "" {
		activeTheme.Accent2 = req.Accent2
	}
	set := func(field, value *string, fallback string) {
		if value != nil {
			*field = cmp.Or(*value, fallback)
		}
	}
	set(&activeTheme.BrandTitle, req.BrandTitle, themeDefaults.BrandTitle)
	set(&activeTheme.BrandEmoji, req.BrandEmoji, themeDefaults.BrandEmoji)
	set(&activeTheme.BrandSubtitle, req.BrandSubtitle, themeDefaults.BrandSubtitle)
	set(&activeTheme.CustomCSS, req.CustomCSS, themeDefaults.CustomCSS)
}

// handlePutTheme accepts a partial theme JSON, merges the fields it sets into
// config.yaml, and writes it back (or keeps changes in memory only in demo mode).
// The active theme is updated immediately.
func handlePutTheme(w http.ResponseWriter, r *http.Request) {
	var req themeUpdate
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		errResp(w, http.StatusBadRequest, err)
		return
	}

	if demoMode {
		applyThemeUpdate(req)
		jsonResp(w, http.StatusOK, currentTheme())
		return
	}

	var cfg *config.Config
	err := config.Update(func(c *config.Config) error {
		// Merge incoming values into c.Web. See themeUpdate for what an empty one means.
		if req.Accent != "" {
			c.Web.Accent = req.Accent
		}
		if req.Accent2 != "" {
			c.Web.Accent2 = req.Accent2
		}
		if req.BrandTitle != nil {
			c.Web.BrandTitle = *req.BrandTitle
		}
		if req.BrandEmoji != nil {
			c.Web.BrandEmoji = *req.BrandEmoji
		}
		if req.BrandSubtitle != nil {
			c.Web.BrandSubtitle = *req.BrandSubtitle
		}
		if req.CustomCSS != nil {
			c.Web.CustomCSS = *req.CustomCSS
		}
		cfg = c
		return nil
	})
	if err != nil {
		errResp(w, http.StatusInternalServerError, fmt.Errorf("saving config: %w", err))
		return
	}

	// Update the active theme so the change takes effect on next page load.
	// The config only adds to it, so what was cleared has to go first.
	applyThemeUpdate(req)
	loadThemeFromConfig(cfg)
	applyCLITheme()
	jsonResp(w, http.StatusOK, currentTheme())
}

package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
)

// Tailscale sets the login header and passes an email header on unread. Only
// corral-auth, whose OIDC logins begin with the URL of the issuer, speaks for the
// email.
func TestIsAdmin_EmailHeaderCountsOnlyFromTheGateway(t *testing.T) {
	t.Setenv("CORRAL_ADMINS", "alice@example.com")
	for _, tc := range []struct {
		login, email string
		want         bool
	}{
		{"mallory@github", "alice@example.com", false},
		{"mallory@example.com", "alice@example.com", false},
		{"", "alice@example.com", false},
		{"mal|lory@example.com", "alice@example.com", false},
		{"basic|mallory", "alice@example.com", false},
		{"passkey|mallory", "alice@example.com", false},
		{"https://idp.example.com", "alice@example.com", false},
		{"alice@example.com", "", true},
		{"https://idp.example.com|1234", "Alice@example.com", true},
		{"https://idp.example.com|1234", "bob@example.com", false},
		{"https://idp.example.com|1234", "", false},
	} {
		r := httptest.NewRequest(http.MethodDelete, "/api/vms/ns/web", nil)
		r.Header.Set("Tailscale-User-Login", tc.login)
		r.Header.Set("Tailscale-User-Email", tc.email)
		if got := isAdmin(r); got != tc.want {
			t.Errorf("login %q with email %q: admin = %v, want %v", tc.login, tc.email, got, tc.want)
		}
	}
}

func TestAuthenticationRequiredCoversEveryDataRoute(t *testing.T) {
	t.Setenv("CORRAL_AUTH_REQUIRED", "1")
	fx := trustFixture(t)
	status := func(method, path, bearer string) int {
		t.Helper()
		req, err := http.NewRequest(method, fx.Server.URL+path, strings.NewReader("vmid=123&name=pwn"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if bearer != "" {
			req.Header.Set("Authorization", bearer)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for _, route := range []struct{ method, path string }{
		{"POST", "/api2/json/nodes/n/qemu"}, {"GET", "/api2/json/cluster/resources"}, {"GET", "/api2/json/version"},
		{"GET", "/metrics"}, {"GET", "/api/vms"}, {"GET", "//metrics"}, {"GET", "/x/../api2/json/nodes"},
	} {
		if got := status(route.method, route.path, ""); got != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s = %d, want 401", route.method, route.path, got)
		}
	}
	for _, path := range []string{"/", "/healthz", "/api/whoami"} {
		if got := status("GET", path, ""); got != http.StatusOK {
			t.Errorf("anonymous GET %s = %d, want 200", path, got)
		}
	}

	t.Setenv("CORRAL_METRICS_TOKEN", "scrape")
	if got := status("GET", "/metrics", "Bearer scrape"); got != http.StatusOK {
		t.Errorf("scrape with the metrics token = %d", got)
	}
	if got := status("GET", "/metrics", "Bearer wrong"); got != http.StatusUnauthorized {
		t.Errorf("scrape with a wrong token = %d", got)
	}
	if got := status("GET", "/api/vms", "Bearer scrape"); got != http.StatusUnauthorized {
		t.Errorf("the metrics token opened /api/vms: %d", got)
	}
}

// With its own token, the Proxmox API answers its clients' logins itself.
func TestAuthenticationRequiredLeavesTheProxmoxTokenInCharge(t *testing.T) {
	t.Setenv("CORRAL_AUTH_REQUIRED", "1")
	t.Setenv("CORRAL_PROXMOX_TOKEN", "pve-secret")
	fx := trustFixture(t)
	const path = "/api2/json/nodes"
	if got := trustGET(t, fx, path, nil); got != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", got)
	}
	header := http.Header{"Authorization": {"PVEAPIToken=root@pam!x=pve-secret"}}
	if got := trustGET(t, fx, path, header); got == http.StatusUnauthorized {
		t.Error("the Proxmox token was refused")
	}
}

// The relay speaks to the peer as an admin, so the checks here must see the
// route that the peer will serve.
func TestPeerRelay_PathTricksDoNotPassTheChecks(t *testing.T) {
	t.Setenv("CORRAL_ADMINS", "alice@github")
	reached := ""
	target := relayTo(t, func(w http.ResponseWriter, r *http.Request) {
		reached = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"spec":{"template":{"spec":{"volumes":[{"name":"c","cloudInitNoCloud":{"userData":"password: hunter2"}}]}}}}`)
	})
	for _, suffix := range []string{
		"", "/", "/.", "/x/..", "/%2e", "/x/%2e%2e", "//",
		"/export", "/export/", "/export/.", "/x/../export", "/%65xport", "/export/%2e", "//export",
	} {
		reached = ""
		req, err := http.NewRequest(http.MethodGet, target("vms")+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Tailscale-User-Login", "mallory@github")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if strings.Contains(string(body), "hunter2") {
			t.Errorf("%q gave a read-only user the cloud-init password", suffix)
		}
		if strings.HasSuffix(strings.TrimRight(reached, "/."), "/export") {
			t.Errorf("%q reached the peer's export as %s", suffix, reached)
		}
	}
}

func TestPeerRelay_DoesNotFollowARedirectWithTheToken(t *testing.T) {
	followed := false
	target := relayTo(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed = true
			return
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	_ = mustGet(t, target("vms")+"/events").Body.Close()
	if followed {
		t.Error("the relay took the peer token to a path that was not checked")
	}
}

func TestInjectTheme_BrandingIsText(t *testing.T) {
	previous := currentTheme()
	t.Cleanup(func() { themeMu.Lock(); activeTheme = previous; themeMu.Unlock() })
	const script = `<script>alert(1)</script>`
	loadThemeFromConfig(&config.Config{Web: config.WebConfig{BrandTitle: script, BrandEmoji: script,
		BrandSubtitle: script, CustomCSS: `a{content:"x"}</style>` + script}})
	page := injectTheme(`<head></head><div class="brand">🤠 <strong>Corral</strong> <span>Virtual Environment</span></div>`)
	if strings.Contains(page, "<script>alert(1)</script>") {
		t.Errorf("branding ran as markup: %s", page)
	}
	if strings.Count(page, "</style") != 1 {
		t.Errorf("the custom CSS closed the style element: %s", page)
	}
	if !strings.Contains(page, "&lt;script&gt;") {
		t.Errorf("the branding text is gone: %s", page)
	}
}

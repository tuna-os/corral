package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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

// Tailscale sets the login header and passes a groups header on unread. Only
// an OIDC login of corral-auth speaks for the groups.
func TestCallerGroups_CountOnlyFromTheGateway(t *testing.T) {
	const oidc = "https://idp.example.com|1234"
	design := []string{`["design"]`}
	for _, tc := range []struct {
		login  string
		header []string
		want   []string
	}{
		{oidc, design, []string{"design"}},
		{oidc, []string{`["a,b","büro"]`}, []string{"a,b", "büro"}},
		{oidc, nil, nil},
		{"alice@github", design, nil},
		{"team|desk", design, nil},
		{"", design, nil}, // a tagged Tailscale device, or no proxy at all
		{"basic|alice", design, nil},
		{"passkey|abc", design, nil},
		{"https://idp.example.com", design, nil},
		{oidc, []string{`["design"]`, `["ops"]`}, nil},
		{oidc, []string{"design"}, nil},
		{oidc, []string{`["design",1]`}, nil},
		{oidc, []string{""}, nil},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/whoami", nil)
		if tc.login != "" {
			r.Header.Set("Tailscale-User-Login", tc.login)
		}
		r.Header["Corral-User-Groups"] = tc.header
		if got := callerGroups(r); !slices.Equal(got, tc.want) {
			t.Errorf("login %q with groups %q: %q, want %q", tc.login, tc.header, got, tc.want)
		}
		if got := vdiActor(r).Groups; !slices.Equal(got, tc.want) {
			t.Errorf("login %q with groups %q: the broker sees %q, want %q", tc.login, tc.header, got, tc.want)
		}
	}
}

// A peer is a service and has no groups, also when it sends a person's headers.
func TestCallerGroups_PeerTokenHasNone(t *testing.T) {
	t.Setenv("CORRAL_PEER_TOKEN", "peer-secret")
	r := httptest.NewRequest(http.MethodGet, "/api/whoami", nil)
	r.Header.Set("Authorization", "Bearer peer-secret")
	r.Header.Set("Tailscale-User-Login", "https://idp.example.com|1234")
	r.Header.Set("Corral-User-Groups", `["design"]`)
	peerServiceAuth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if a := vdiActor(r); a.Identity != "corral-peer" || a.Groups != nil {
			t.Errorf("actor = %+v, want the peer without groups", a)
		}
	})).ServeHTTP(httptest.NewRecorder(), r)
}

// The relay to a peer carries the token and no identity of the caller.
func TestPeerRelay_DoesNotCarryTheCallersIdentity(t *testing.T) {
	var got http.Header
	target := relayTo(t, func(_ http.ResponseWriter, r *http.Request) { got = r.Header })
	req, err := http.NewRequest(http.MethodGet, target("vms"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Tailscale-User-Login", "https://idp.example.com|1234")
	req.Header.Set("Corral-User-Groups", `["design"]`)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if got == nil {
		t.Fatal("the request did not reach the peer")
	}
	for _, name := range []string{"Corral-User-Groups", "Tailscale-User-Login"} {
		if v := got.Values(name); len(v) != 0 {
			t.Errorf("the peer got %s %q", name, v)
		}
	}
}

package web

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
)

// Identity & authorization.
//
// The Tailscale operator Ingress that fronts corral-web proves the caller's
// tailnet identity and forwards it as request headers (Tailscale-User-Login /
// -Name). We surface that identity and gate mutating API calls behind an admin
// allowlist (CORRAL_ADMINS). See docs/adr/0003-identity-source.md.

// caller returns the authenticated tailnet login + display name from the
// Tailscale ingress headers. Both are empty when the request didn't arrive
// through the identity-proving proxy (e.g. local port-forward).
func caller(r *http.Request) (login, name string) {
	if service := strings.TrimSpace(r.Header.Get("Corral-Service-Identity")); service != "" {
		return service, service
	}
	login = strings.TrimSpace(r.Header.Get("Tailscale-User-Login"))
	name = strings.TrimSpace(r.Header.Get("Tailscale-User-Name"))
	if name == "" {
		name = login
	}
	return login, name
}

// adminLogins parses CORRAL_ADMINS (comma/space separated tailnet logins).
// Empty → nil, which means "no allowlist configured": single-user/open mode.
func adminLogins() map[string]bool {
	raw := strings.TrimSpace(os.Getenv("CORRAL_ADMINS"))
	if raw == "" {
		return nil
	}
	set := map[string]bool{}
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if f = strings.TrimSpace(f); f != "" {
			set[strings.ToLower(f)] = true
		}
	}
	return set
}

// authEnforced reports whether an admin allowlist is configured. When false the
// UI is single-user and every caller is an admin (back-compat default).
func authEnforced() bool { return len(adminLogins()) > 0 }

func authenticationRequired() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("CORRAL_AUTH_REQUIRED")))
	return v == "1" || v == "true" || v == "yes"
}

// validateWebSocketOrigin prevents a browser on another host from using an
// unauthenticated Corral deployment as a WebSocket proxy. Native clients often
// omit Origin, so that remains valid when the optional auth gate is disabled.
// When auth is enabled, only a verified Corral service identity may omit it.
func validateWebSocketOrigin(r *http.Request) error {
	if authenticationRequired() && r.Header.Get("Corral-Service-Identity") != "" {
		return nil
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		if authenticationRequired() {
			return fmt.Errorf("websocket origin is required")
		}
		return nil
	}

	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("websocket origin %q is invalid", origin)
	}
	if !strings.EqualFold(u.Host, r.Host) {
		return fmt.Errorf("websocket origin %q does not match host", origin)
	}
	return nil
}

// isAdmin reports whether the caller may perform mutating actions.
func isAdmin(r *http.Request) bool {
	if r.Header.Get("Corral-Service-Identity") != "" {
		return true
	}
	admins := adminLogins()
	if len(admins) == 0 {
		return true // no allowlist → open / single-user
	}
	login, _ := caller(r)
	if login == "" {
		return false
	}
	email := gatewayEmail(r, login)
	return admins[strings.ToLower(login)] || (email != "" && admins[email])
}

// oidcLogin reports whether corral-auth wrote login for an OIDC sign-in:
// issuer|subject, where the issuer is a URL. Tailscale never sends such a login,
// and it replaces the login header of every request. Its logins are names and
// email addresses, and those can have a "|" too.
func oidcLogin(login string) bool {
	issuer, _, ok := strings.Cut(login, "|")
	return ok && (strings.HasPrefix(issuer, "https://") || strings.HasPrefix(issuer, "http://"))
}

// gatewayEmail is the verified email that corral-auth sends with an OIDC
// login. Tailscale does not know the Tailscale-User-Email header and passes on
// what the client put there, so the header counts only next to such a login.
func gatewayEmail(r *http.Request, login string) string {
	if !oidcLogin(login) {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(r.Header.Get("Tailscale-User-Email")))
}

// callerGroups returns the groups of a caller who signed in through OIDC at
// corral-auth, and nil for everybody else. It is the only reader of the
// Corral-User-Groups header. Tailscale does not know that header and passes on
// what the client put there, so it counts only next to a login that Tailscale
// never sends: issuer|subject, where the issuer is a URL. The "basic|" and
// "passkey|" logins have no groups. A header that is there twice, or is not a
// JSON array of names, counts for nothing.
func callerGroups(r *http.Request) []string {
	login, _ := caller(r)
	isURL := strings.HasPrefix(login, "https://") || strings.HasPrefix(login, "http://")
	sent := r.Header.Values("Corral-User-Groups")
	if !isURL || !strings.Contains(login, "|") || len(sent) != 1 {
		return nil
	}
	var groups []string
	if err := json.Unmarshal([]byte(sent[0]), &groups); err != nil {
		return nil
	}
	return groups
}

// peerServiceAuth validates the optional machine credential used by another
// Corral instance. It marks only constant-time verified requests as trusted;
// client-supplied service identity headers are always removed first.
func peerServiceAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("Corral-Service-Identity")
		if hasBearer(r, os.Getenv("CORRAL_PEER_TOKEN")) {
			r.Header.Set("Corral-Service-Identity", "corral-peer")
		}
		next.ServeHTTP(w, r)
	})
}

// needsLogin reports whether CORRAL_AUTH_REQUIRED keeps an anonymous caller
// from this route: everything but the page itself, whoami and the probes.
func needsLogin(r *http.Request) bool {
	switch p := r.URL.Path; {
	case p == "/api/whoami":
		return false
	case strings.HasPrefix(p, "/api2/"):
		// With a token of its own, the Proxmox API authenticates its clients.
		return os.Getenv("CORRAL_PROXMOX_TOKEN") == ""
	case p == "/metrics":
		return !hasBearer(r, os.Getenv("CORRAL_METRICS_TOKEN"))
	default:
		return strings.HasPrefix(p, "/api/")
	}
}

// hasBearer reports whether r carries token as its bearer token. No token
// configured means no.
func hasBearer(r *http.Request, token string) bool {
	token = strings.TrimSpace(token)
	provided := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	return token != "" && subtle.ConstantTimeCompare([]byte(provided), []byte(token)) == 1
}

// adminGate wraps the router: safe (GET/HEAD/OPTIONS) requests always pass;
// mutating requests require an admin. This is defense in depth — the UI also
// hides controls, but the server is the real boundary.
func adminGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		login, _ := caller(r)
		if login == "" && authenticationRequired() && needsLogin(r) {
			errResp(w, http.StatusUnauthorized, fmt.Errorf("authentication required"))
			return
		}
		// A browser marks a request another site made it send. Refuse
		// those mutations: the identity header the ingress adds, and a
		// cached Basic credential, travel with them all the same. Clients
		// that send neither Sec-Fetch-Site nor Origin (CLI, peers) pass.
		if err := crossOriginProtection.Check(r); err != nil {
			errResp(w, http.StatusForbidden, fmt.Errorf("cross-origin request refused"))
			return
		}
		if isDiskExport(r) && crossSiteGET(r) {
			errResp(w, http.StatusForbidden, fmt.Errorf("cross-origin disk export refused"))
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if selfServiceMutation(r) {
			next.ServeHTTP(w, r)
			return
		}
		if !isAdmin(r) {
			who := login
			if who == "" {
				who = "an unauthenticated caller"
			}
			errResp(w, http.StatusForbidden,
				errReadOnly(who))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// crossOriginProtection is the standard library's Sec-Fetch-Site / Origin
// check for unsafe methods.
var crossOriginProtection = http.NewCrossOriginProtection()

// isDiskExport reports the export route, a GET that hands out a guest's disk.
func isDiskExport(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/vms/") && strings.HasSuffix(r.URL.Path, "/export")
}

// crossSiteGET reports a safe-method request that a browser says another
// origin started, or whose Origin names another host. A link the user
// typed or bookmarked carries Sec-Fetch-Site: none and passes.
func crossSiteGET(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return true
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return true
		}
	}
	return false
}

// requireAdmin keeps a safe-method route to admins once an admin allowlist
// is configured. adminGate lets every GET through; the disk export is a GET
// that hands out the whole disk, so it needs this on top.
func requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isAdmin(r) {
			errResp(w, http.StatusForbidden, errReadOnly(callerOrAnonymous(r)))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireConsole keeps interactive consoles to admins once an admin
// allowlist is configured: a console is full control of the guest. The one
// exception is a VDI desktop the caller holds, which the broker hands out
// to non-admins by design; vdiConsoleGate still applies after this.
func requireConsole(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAdmin(r) {
			next.ServeHTTP(w, r)
			return
		}
		// A desktop holder is authorized for the broker's own cluster only. The
		// dashboard names that one too when it is a configured context.
		if !brokersCluster(r) {
			errResp(w, http.StatusForbidden, errReadOnly(callerOrAnonymous(r)))
			return
		}
		if b := vdiBroker; b != nil {
			login, _ := caller(r)
			holds, err := b.HoldsMember(login, r.PathValue("ns"), r.PathValue("name"))
			if err != nil {
				errResp(w, http.StatusInternalServerError, err)
				return
			}
			if holds {
				next.ServeHTTP(w, r)
				return
			}
		}
		errResp(w, http.StatusForbidden, errReadOnly(callerOrAnonymous(r)))
	})
}

func callerOrAnonymous(r *http.Request) string {
	if login, _ := caller(r); login != "" {
		return login
	}
	return "an unauthenticated caller"
}

// selfServiceMutation reports a mutation that a non-admin may send because
// its handler authorizes against the owner of the resource instead of the
// admin allowlist. The VDI broker routes qualify (#227): each resolves
// the caller through vdiRoute, which refuses anonymous callers, and the
// broker checks that the caller holds the desktop. The path must be clean
// so that a dot-segment cannot smuggle another route past the gate.
//
// /api/files/ sends a file into a guest and qualifies too. Its route has the
// checks of the consoles (requireConsole, vdiConsoleGate), so who may type in
// a guest may also send, if the VM allows files.
func selfServiceMutation(r *http.Request) bool {
	p := r.URL.Path
	return r.Method == http.MethodPost && path.Clean(p) == p &&
		(strings.HasPrefix(p, "/api/vdi/") || strings.HasPrefix(p, "/api/files/"))
}

func errReadOnly(who string) error {
	return &readOnlyError{who: who}
}

type readOnlyError struct{ who string }

func (e *readOnlyError) Error() string {
	return "read-only: " + e.who + " is not in CORRAL_ADMINS"
}

// handleWhoami exposes the caller's identity and privilege so the UI can show
// the logged-in user and switch to read-only mode for non-admins.
func handleWhoami(w http.ResponseWriter, r *http.Request) {
	login, name := caller(r)
	who := map[string]any{
		"login":    login,
		"name":     name,
		"admin":    isAdmin(r),
		"enforced": authEnforced(),
	}
	if groups := callerGroups(r); len(groups) > 0 {
		who["groups"] = groups
	}
	jsonResp(w, http.StatusOK, who)
}

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/web"
)

// groupsGateway keeps the groups design and ops of the claim "groups", and
// forwards to upstream.
func groupsGateway(t *testing.T, upstream http.Handler) *gateway {
	t.Helper()
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	g := testGateway()
	g.proxy = newProxy(u)
	if err := g.useGroups("groups", "design, ops", ""); err != nil {
		t.Fatal(err)
	}
	return g
}

// captureLog returns what slog writes for the rest of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// get sends a request with the cookies of a sign-in through the gateway.
func get(g *gateway, signIn *httptest.ResponseRecorder, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/whoami", nil)
	for k, v := range header {
		req.Header[k] = v
	}
	if signIn != nil {
		for _, c := range signIn.Result().Cookies() {
			req.AddCookie(c)
		}
	}
	rec := httptest.NewRecorder()
	g.handler().ServeHTTP(rec, req)
	return rec
}

// The whole way: the claim of a provider, the gateway, and the real pipeline
// of corral web. What the client sends is replaced or removed.
func TestGroups_ArriveInCorralWeb(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	h, err := web.DemoHandler()
	if err != nil {
		t.Fatal(err)
	}
	g := groupsGateway(t, h)
	forged := http.Header{groupsHeader: {`["admins"]`, `["design"]`}, "Connection": {groupsHeader}}
	for _, tc := range []struct {
		claim any
		want  []string
	}{
		{[]string{"staff", "ops", "design", "design"}, []string{"design", "ops"}},
		{"ops", []string{"ops"}},
		{[]string{"staff"}, nil},
	} {
		signIn := oidcSignIn(t, g, map[string]any{"groups": tc.claim})
		for _, header := range []http.Header{nil, forged} {
			var who struct {
				Login  string   `json:"login"`
				Groups []string `json:"groups"`
			}
			rec := get(g, signIn, header)
			if err := json.Unmarshal(rec.Body.Bytes(), &who); err != nil {
				t.Fatalf("whoami %d %q: %v", rec.Code, rec.Body, err)
			}
			if who.Login != "https://issuer.invalid|mallory" || !slices.Equal(who.Groups, tc.want) {
				t.Errorf("claim %v, client headers %v: corral web sees %q in %q, want groups %q", tc.claim, header, who.Login, who.Groups, tc.want)
			}
		}
	}
}

// No sign-in method lets a header of the client through.
func TestGroups_ForgedHeaderStopsAtTheGateway(t *testing.T) {
	var got http.Header
	upstream := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header })
	srv := httptest.NewServer(upstream)
	defer srv.Close()
	g := groupsGateway(t, upstream)
	g.basic = basicGateway(t, srv.URL).basic
	g.peerToken = "peer-token"

	basic := httptest.NewRequest(http.MethodGet, "/", nil)
	basic.SetBasicAuth("alice", "correct horse")
	noGroups := oidcSignIn(t, g, nil)
	passkey := httptest.NewRecorder()
	http.SetCookie(passkey, sessionCookie(t, "passkey|abc", "alice"))
	for name, tc := range map[string]struct {
		signIn *httptest.ResponseRecorder
		auth   string
	}{
		"OIDC without groups": {noGroups, ""},
		"passkey":             {passkey, ""},
		"basic":               {nil, basic.Header.Get("Authorization")},
		"peer":                {nil, "Bearer peer-token"},
	} {
		for _, spelling := range []string{"Corral-User-Groups", "corral-user-groups"} {
			got = nil
			header := http.Header{spelling: {`["design"]`}}
			if tc.auth != "" {
				header.Set("Authorization", tc.auth)
			}
			// Over the wire, where the server puts the name in its usual form.
			front := httptest.NewServer(g.handler())
			req, err := http.NewRequest(http.MethodGet, front.URL+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header = header
			if tc.signIn != nil {
				for _, c := range tc.signIn.Result().Cookies() {
					req.AddCookie(c)
				}
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			front.Close()
			if got == nil {
				t.Fatalf("%s: the request did not reach corral web (%d)", name, resp.StatusCode)
			}
			if v := got.Values(groupsHeader); len(v) != 0 {
				t.Errorf("%s: corral web got the client's groups %q", name, v)
			}
		}
	}
}

func TestGroups_LogSaysWhyThereAreNone(t *testing.T) {
	overage := "too many groups"
	for name, tc := range map[string]struct {
		claims map[string]any
		reason string
	}{
		"no claim":           {nil, "no such claim"},
		"null":               {map[string]any{"groups": nil}, "no such claim"},
		"Entra overage":      {map[string]any{"_claim_names": map[string]string{"groups": "src1"}, "_claim_sources": map[string]any{"src1": map[string]string{"endpoint": "https://graph.invalid/getMemberObjects"}}}, overage},
		"Entra implicit":     {map[string]any{"hasgroups": true}, overage},
		"another claim away": {map[string]any{"_claim_names": map[string]string{"address": "src1"}, "_claim_sources": map[string]any{"src1": map[string]string{}}}, "no such claim"},
		"empty list":         {map[string]any{"groups": []string{}}, "none of the 0 groups"},
		"not kept":           {map[string]any{"groups": []string{"staff", "all"}}, "none of the 2 groups"},
		"number":             {map[string]any{"groups": 7}, "not a list"},
		"object":             {map[string]any{"groups": map[string]any{"design": true}}, "not a list"},
		"wrong items":        {map[string]any{"groups": []any{1, true, []string{"design"}, "staff"}}, "3 of the 4 values"},
		"separators":         {map[string]any{"groups": "design,ops"}, "none of the 1 groups"},
		"near misses":        {map[string]any{"groups": []string{" design", "Design", "design\r\nX: y", "design\x00", `design","ops`}}, "none of the 5 groups"},
	} {
		t.Run(name, func(t *testing.T) {
			g := groupsGateway(t, http.NotFoundHandler())
			log := captureLog(t)
			signIn := oidcSignIn(t, g, tc.claims)
			if signIn.Code != http.StatusFound {
				t.Fatalf("sign-in = %d %s, want 302", signIn.Code, signIn.Body)
			}
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, c := range signIn.Result().Cookies() {
				req.AddCookie(c)
			}
			if login, _, _, groups := g.identity(req); login == "" || len(groups) != 0 {
				t.Errorf("signed in as %q with groups %q, want a login and no groups", login, groups)
			}
			if !strings.Contains(log.String(), tc.reason) {
				t.Errorf("the log does not say %q:\n%s", tc.reason, log)
			}
		})
	}
}

// Values that are not names do not take the real groups of a person away.
func TestGroups_OddItemsAreSkipped(t *testing.T) {
	names, _ := claimedGroups(map[string]any{"groups": []any{1.0, "design", nil}}, "groups")
	if !slices.Equal(names, []string{"design"}) {
		t.Errorf("groups = %q, want design", names)
	}
}

func TestGroups_OffByDefault(t *testing.T) {
	log := captureLog(t)
	g := testGateway()
	if err := g.useGroups("", "", ""); err != nil {
		t.Fatal(err)
	}
	signIn := oidcSignIn(t, g, map[string]any{"groups": []string{"design"}})
	s, err := g.sessions.Get(&http.Request{Header: http.Header{"Cookie": {strings.Split(signIn.Header().Get("Set-Cookie"), ";")[0]}}}, "corral_oidc")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Values["groups"]; ok || log.Len() != 0 {
		t.Errorf("a gateway without --groups-claim stored groups or logged: %v %s", s.Values, log)
	}
}

func TestGroups_SessionLimits(t *testing.T) {
	var all []string
	for i := range 300 {
		all = append(all, fmt.Sprintf("department-%03d", i))
	}
	g := groupsGateway(t, http.NotFoundHandler())
	if rec := oidcSignIn(t, g, map[string]any{"groups": append(all, "design")}); rec.Code != http.StatusFound {
		t.Fatalf("a person in 301 groups, one of them kept: %d %s", rec.Code, rec.Body)
	}

	// Go through each length around the limit. A session is either refused
	// with a message, or its cookie is one that a browser keeps.
	refused, accepted := 0, 0
	for n := 100; n <= len(all); n++ {
		if err := g.useGroups("groups", strings.Join(all[:n], ","), ""); err != nil {
			t.Fatal(err)
		}
		log := captureLog(t)
		rec := oidcSignIn(t, g, map[string]any{"groups": all})
		cookie := rec.Header().Get("Set-Cookie")
		if rec.Code == http.StatusFound {
			accepted++
			if len(cookie) > maxCookie {
				t.Fatalf("%d groups: a browser drops this cookie of %d bytes", n, len(cookie))
			}
			continue
		}
		refused++
		if rec.Code != http.StatusInternalServerError || cookie != "" || !strings.Contains(rec.Body.String(), "too large for a cookie") || !strings.Contains(log.String(), "does not fit") {
			t.Fatalf("%d groups: %d %q, cookie %q, log %s", n, rec.Code, rec.Body, cookie, log)
		}
	}
	if accepted == 0 || refused == 0 {
		t.Fatalf("accepted %d and refused %d sessions, so the limit was not tested", accepted, refused)
	}
}

// A cookie from before this version has no groups value. It stays valid.
func TestGroups_OldSessionStaysValid(t *testing.T) {
	g := groupsGateway(t, http.NotFoundHandler())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(sessionCookie(t, "https://issuer.invalid|alice", "alice"))
	if login, _, _, groups := g.identity(req); login != "https://issuer.invalid|alice" || groups != nil {
		t.Errorf("identity = %q %q, want alice without groups", login, groups)
	}
}

func TestGroups_SessionFollowsTheConfiguration(t *testing.T) {
	g := groupsGateway(t, http.NotFoundHandler())
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range oidcSignIn(t, g, map[string]any{"groups": []string{"design", "ops"}}).Result().Cookies() {
		req.AddCookie(c)
	}
	if _, _, _, groups := g.identity(req); !slices.Equal(groups, []string{"design", "ops"}) {
		t.Fatalf("groups = %q", groups)
	}
	if err := g.useGroups("groups", "ops", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, _, groups := g.identity(req); !slices.Equal(groups, []string{"ops"}) {
		t.Errorf("groups = %q after design left --groups, want ops", groups)
	}
	s, err := g.session(req)
	if err != nil {
		t.Fatal(err)
	}
	g.revoke(s.Values["sid"].(string))
	if login, _, _, groups := g.identity(req); login != "" || groups != nil {
		t.Errorf("a logged-out session is %q in %q", login, groups)
	}
}

func TestUseGroups(t *testing.T) {
	for _, tc := range []struct {
		claim, list, scope string
		want               []string // nil: refused
	}{
		{"groups", "design,ops,design,", "", []string{"design", "ops"}},
		{"groups", "design\n\"cn=ops,ou=it\"\n", "", []string{"design", "cn=ops,ou=it"}},
		{"groups", "Domain Admins, /team/büro", "groups offline", []string{"Domain Admins", "/team/büro"}},
		{"groups", "", "", nil},
		{"groups", " , ", "", nil},
		{"groups", `"design`, "", nil},
		{"groups", "de\x00sign", "", nil},
		{"groups", "\"de\nsign\"", "", nil},
		{"groups", "de\xffsign", "", nil},
		{"", "design", "", nil},
		{"", "", "groups", nil},
	} {
		g := testGateway()
		err := g.useGroups(tc.claim, tc.list, tc.scope)
		if (err != nil) != (tc.want == nil) || !slices.Equal(g.groups, tc.want) {
			t.Errorf("claim %q list %q: groups %q, err %v; want %q", tc.claim, tc.list, g.groups, err, tc.want)
		}
		if err == nil && !slices.Equal(g.oauth.Scopes, strings.Fields(tc.scope)) {
			t.Errorf("scopes = %q, want %q added", g.oauth.Scopes, tc.scope)
		}
	}
	if err := (&gateway{}).useGroups("groups", "design", ""); err == nil {
		t.Error("groups were accepted without an OIDC provider")
	}
}

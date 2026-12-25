package main

import (
	"encoding/csv"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gorilla/sessions"
)

// groupsHeader carries the groups of an OIDC sign-in to corral web, as a JSON
// array of names: a group name may hold any separator a plain list would use.
const groupsHeader = "Corral-User-Groups"

// maxCookie is what every browser keeps of one cookie, its name and attributes
// included. A browser drops a longer one without a word, and the person would
// be sent back to the sign-in forever.
const maxCookie = 4096

// useGroups turns the groups of an OIDC sign-in on. claimName is the claim of
// the ID token that lists them, and list names the groups to keep, separated
// by commas. A name that holds a comma is quoted as in CSV.
func (g *gateway) useGroups(claimName, list, scope string) error {
	if claimName == "" && list == "" && scope == "" {
		return nil
	}
	if claimName == "" || g.oauth == nil {
		return fmt.Errorf("--groups and --groups-scope need --groups-claim, and groups need an OIDC sign-in (--issuer)")
	}
	keep, err := parseGroups(list)
	if err != nil {
		return fmt.Errorf("--groups: %w", err)
	}
	if len(keep) == 0 {
		return fmt.Errorf("--groups-claim needs --groups, the names of the groups to keep")
	}
	g.groupsClaim, g.groups = claimName, keep
	g.oauth.Scopes = append(g.oauth.Scopes, strings.Fields(scope)...)
	return nil
}

func parseGroups(list string) ([]string, error) {
	r := csv.NewReader(strings.NewReader(list))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	lines, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	var groups []string
	for _, name := range slices.Concat(lines...) {
		name = strings.TrimSpace(name)
		if !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
			return nil, fmt.Errorf("%q is not a usable group name", name)
		}
		if name != "" && !slices.Contains(groups, name) {
			groups = append(groups, name)
		}
	}
	return groups, nil
}

// keepGroups returns the configured groups that names holds, by exact match.
// The result has only strings that the admin wrote, each at most once, so
// nothing that a provider or a cookie says reaches the header as it is.
func (g *gateway) keepGroups(names []string) []string {
	var kept []string
	for _, group := range g.groups {
		if slices.Contains(names, group) {
			kept = append(kept, group)
		}
	}
	return kept
}

// signInGroups returns the groups to keep of a verified ID token. A person who
// ends up with none can still sign in, and the log says why there are none.
func (g *gateway) signInGroups(claims map[string]any, login string) []string {
	if g.groupsClaim == "" {
		return nil
	}
	names, why := claimedGroups(claims, g.groupsClaim)
	kept := g.keepGroups(names)
	if len(kept) == 0 {
		if why == "" {
			why = fmt.Sprintf("none of the %d groups in the claim is in --groups", len(names))
		}
		slog.Warn("OIDC sign-in without groups", "login", login, "claim", g.groupsClaim, "reason", why)
	}
	return kept
}

// claimedGroups reads a claim that is a list of names or one name. A value of
// another type is not a group, and is never converted into one.
func claimedGroups(claims map[string]any, name string) (groups []string, why string) {
	switch v := claims[name].(type) {
	case string:
		return []string{v}, ""
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				groups = append(groups, s)
			}
		}
		if len(groups) < len(v) {
			why = fmt.Sprintf("%d of the %d values in the claim are not text, and none of the others is in --groups", len(v)-len(groups), len(v))
		}
		return groups, why
	case nil:
		// Entra leaves the list out for a person in more than 200 groups. It
		// says so with _claim_names or, in the implicit flow, hasgroups.
		elsewhere, _ := claims["_claim_names"].(map[string]any)
		if _, moved := elsewhere[name]; moved || verified(claims["hasgroups"]) {
			return nil, "the provider left the list out because the person is in too many groups; let it send only the groups assigned to this application"
		}
		return nil, "the ID token has no such claim"
	default:
		return nil, fmt.Sprintf("the claim is not a list of names (%T)", v)
	}
}

// saveSignIn saves the session of a completed OIDC sign-in, or answers with an
// error if a browser would not keep its cookie.
func saveSignIn(w http.ResponseWriter, r *http.Request, s *sessions.Session) bool {
	err := s.Save(r, w)
	size := len(w.Header().Get("Set-Cookie"))
	if err == nil && size <= maxCookie {
		return true
	}
	w.Header().Del("Set-Cookie")
	groups, _ := s.Values["groups"].([]string)
	slog.Error("OIDC sign-in failed: the session does not fit in a cookie", "login", s.Values["login"], "groups", len(groups), "cookieBytes", size, "maxBytes", maxCookie, "err", err)
	http.Error(w, "The session is too large for a cookie (4096 bytes), so you are not signed in. You are probably in too many of the groups that Corral keeps. Ask your administrator to list fewer groups in --groups of corral-auth.", http.StatusInternalServerError)
	return false
}

package vmtest

import (
	"regexp"
	"sort"
	"strings"

	"github.com/tuna-os/corral/pkg/logging"
)

// redactor removes secrets from text before it is published: the ones this
// run's spec holds, by value, and the usual shapes of everyone else's.
//
// It is the second line of defence. The first is the allowlist in publish.go,
// which keeps files that exist to hold secrets out altogether.
type redactor struct {
	known *strings.Replacer
}

// minFileSecret is the shortest line of a spec file treated as secret. Shorter
// ones ("[Unit]", "x=1") are structure, and would blank out half a boot log.
const minFileSecret = 8

func newRedactor(spec *Spec) redactor {
	seen := map[string]bool{}
	add := func(value string) {
		if value = strings.TrimSpace(value); value != "" {
			seen[value] = true
		}
	}
	add(spec.RootPassword)
	for _, user := range spec.Users {
		add(user.Password)
	}
	for _, file := range spec.Files {
		for line := range strings.Lines(file.Content) {
			if len(strings.TrimSpace(line)) >= minFileSecret {
				add(line)
			}
		}
	}
	values := make([]string, 0, len(seen))
	for value := range seen {
		values = append(values, value)
	}
	// Longest first: a Replacer prefers earlier pairs, and a short secret that
	// prefixes a longer one must not leave the rest of it behind.
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	pairs := make([]string, 0, 2*len(values))
	for _, value := range values {
		pairs = append(pairs, value, logging.Redacted)
	}
	return redactor{known: strings.NewReplacer(pairs...)}
}

// secretShapes are the ones pkg/logging does not know: it cleans one command
// line at a time, and this cleans whole console logs.
var secretShapes = []struct {
	pattern *regexp.Regexp
	replace string
}{
	// A block with no END line is cut off, not harmless: take the rest.
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`), logging.Redacted},
	// Quoted values, which can hold spaces.
	{regexp.MustCompile(`(?i)((?:password|passwd|passphrase|secret|token|key|credential)[a-z0-9_.-]*["']?[ \t]*[:=][ \t]*)("[^"\r\n]*"|'[^'\r\n]*')`), "${1}" + logging.Redacted},
	{regexp.MustCompile(`(?i)(passphrase[ \t]*[:=][ \t]*)\S+`), "${1}" + logging.Redacted},
	// --token VALUE, and curl's -u user:password.
	{regexp.MustCompile(`(?i)(--?[a-z0-9-]*(?:password|passwd|passphrase|secret|token|api-?key)[ \t]+)\S+`), "${1}" + logging.Redacted},
	{regexp.MustCompile(`(\s(?:-u|--user|--creds)[ =])[^\s:]+:\S+`), "${1}" + logging.Redacted},
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16})\b`), logging.Redacted},
	// crypt(3) hashes, as in /etc/shadow.
	{regexp.MustCompile(`\$(?:1|2[aby]|5|6|7|y|gy)\$[./A-Za-z0-9$=,]{8,}`), logging.Redacted},
}

func (r redactor) text(s string) string {
	s = r.known.Replace(s)
	for _, shape := range secretShapes {
		s = shape.pattern.ReplaceAllString(s, shape.replace)
	}
	return logging.Redact(s)
}

// clip redacts s and then bounds it. In that order: a cut through the middle
// of a secret would leave a piece no pattern recognises.
func (r redactor) clip(s string, limit int) string {
	s = r.text(s)
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "… [truncated]"
}

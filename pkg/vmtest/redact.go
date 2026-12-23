package vmtest

import (
	"regexp"
	"slices"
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
	short *regexp.Regexp // nil when the spec holds no short value
}

// minSubstring is the shortest value from a spec's text that is redacted
// wherever it appears. A shorter one ("abc123", but also "Type") is redacted
// only as a word of its own, or it would blank out half a boot log.
const minSubstring = 8

// minAssigned is the shortest value that counts as the value of a key. Below
// it are switches and small numbers.
const minAssigned = 4

const quotedOrWord = `("[^"\r\n]*"|'[^'\r\n]*'|[^\s"',;}]+)`

var (
	// assigned finds the value in key=value and key: value.
	assigned = regexp.MustCompile(`[\w.-]["']?[ \t]*[:=][ \t]*` + quotedOrWord)
	// secretAssigned finds it where the key names a secret. The separator may
	// be a space, as in --token VALUE.
	secretAssigned = regexp.MustCompile(`(?i)(?:pass|secret|token|key|credential)[\w.-]*["']?(?:[ \t]*[:=][ \t]*|[ \t]+)` + quotedOrWord)

	letterOrDigit = regexp.MustCompile(`[\pL\pN]`)
	startsWord    = regexp.MustCompile(`^\w`)
	endsWord      = regexp.MustCompile(`\w$`)
)

func newRedactor(spec *Spec) redactor {
	seen := map[string]bool{}
	short := map[string]bool{}
	add := func(value string) {
		if value = strings.TrimSpace(value); value != "" {
			seen[value] = true
		}
	}
	// addText takes a value from text that also holds things that are not
	// secret.
	addText := func(value string) {
		value = strings.TrimSpace(value)
		switch {
		case !letterOrDigit.MatchString(value):
		case strings.HasSuffix(value, ":"):
			// A key. Removing it would hide the shape of the value after it.
		case len(value) >= minSubstring:
			seen[value] = true
		default:
			short[value] = true
		}
	}
	addAssigned := func(pattern *regexp.Regexp, text string) {
		for _, match := range pattern.FindAllStringSubmatch(text, -1) {
			value := strings.Trim(match[1], `"'`)
			switch strings.ToLower(value) {
			case "true", "false", "none", "null":
				continue
			}
			if len(value) >= minAssigned {
				addText(value)
			}
		}
	}
	add(spec.RootPassword)
	for _, user := range spec.Users {
		add(user.Password)
	}
	for _, file := range spec.Files {
		for line := range strings.Lines(file.Content) {
			addText(line)
		}
		addAssigned(assigned, file.Content)
		addAssigned(secretAssigned, file.Content)
	}
	// Commands and kernel arguments are mostly not secret, so only the values
	// whose key says otherwise.
	commands := slices.Concat(spec.Kargs, spec.ExtraRun, spec.Checks, spec.imageScripts(), spec.bootScripts())
	for _, command := range commands {
		addAssigned(secretAssigned, command)
	}

	var pairs []string
	for _, value := range longestFirst(seen) {
		pairs = append(pairs, value, logging.Redacted)
	}
	r := redactor{known: strings.NewReplacer(pairs...)}
	if len(short) > 0 {
		var words []string
		for _, value := range longestFirst(short) {
			word := regexp.QuoteMeta(value)
			if startsWord.MatchString(value) {
				word = `\b` + word
			}
			if endsWord.MatchString(value) {
				word += `\b`
			}
			words = append(words, word)
		}
		r.short = regexp.MustCompile(strings.Join(words, "|"))
	}
	return r
}

// longestFirst orders values so that a secret which prefixes a longer one does
// not leave the rest of it behind: both matchers prefer the earlier.
func longestFirst(set map[string]bool) []string {
	values := make([]string, 0, len(set))
	for value := range set {
		values = append(values, value)
	}
	sort.Slice(values, func(i, j int) bool { return len(values[i]) > len(values[j]) })
	return values
}

// privateKey matches a PEM private key. A block with no END line is cut off,
// not harmless: take the rest.
var privateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(-----END [A-Z0-9 ]*PRIVATE KEY-----|\z)`)

// secretShapes are the ones pkg/logging does not know: it cleans one command
// line at a time, and this cleans whole console logs.
var secretShapes = []struct {
	pattern *regexp.Regexp
	replace string
}{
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

// text redacts in an order that keeps one step from hiding what the next one
// looks for: whole keys before their first line can match a spec file's, and
// short words last, because one of them may be the "token" in "token: ...".
func (r redactor) text(s string) string {
	s = privateKey.ReplaceAllString(s, logging.Redacted)
	s = r.known.Replace(s)
	for _, shape := range secretShapes {
		s = shape.pattern.ReplaceAllString(s, shape.replace)
	}
	s = logging.Redact(s)
	if r.short != nil {
		s = r.short.ReplaceAllString(s, logging.Redacted)
	}
	return s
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

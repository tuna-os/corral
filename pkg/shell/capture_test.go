package shell

import (
	"strings"
	"testing"
)

// A kubectl that works can still warn on stderr, and callers parse stdout.
func TestReal_WarningsStayOutOfGoodOutput(t *testing.T) {
	const script = `echo "E1224 couldn't get resource list" >&2; echo '{"items":[]}'; exit $0`
	for name, run := range map[string]func(string) ([]byte, error){
		"Run":      func(code string) ([]byte, error) { return Real{}.Run("sh", "-c", script, code) },
		"RunStdin": func(code string) ([]byte, error) { return Real{}.RunStdin("x", "sh", "-c", script, code) },
	} {
		out, err := run("0")
		if err != nil || string(out) != "{\"items\":[]}\n" {
			t.Errorf("%s: out = %q, err = %v; want stdout alone", name, out, err)
		}
		// A failure keeps the message, which is on stderr.
		out, err = run("3")
		if err == nil || !strings.Contains(string(out), "couldn't get resource list") {
			t.Errorf("%s: out = %q, err = %v; want the reason it failed", name, out, err)
		}
	}
}

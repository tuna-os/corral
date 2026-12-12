package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// CI runs the tests shuffled. A test that sets HOME with os.Setenv and then
// "cleans up" with os.Unsetenv leaves HOME unset for whichever test runs next,
// and a test that shells out to the Go tool then dies with "module cache not
// found". t.Setenv restores the old value.
func TestTestsRestoreHomeWithTSetenv(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files found (err=%v)", err)
	}
	bad := regexp.MustCompile(`\bos\.(Setenv|Unsetenv)\("HOME"`)
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			if bad.MatchString(line) {
				t.Errorf("%s:%d: use t.Setenv(\"HOME\", ...) so HOME is restored after the test", f, i+1)
			}
		}
	}
}

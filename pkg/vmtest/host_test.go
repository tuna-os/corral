package vmtest

import (
	"errors"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
)

// fakeRunner installs a scriptable runner and restores the real one after.
func fakeRunner(t *testing.T) *shell.Fake {
	t.Helper()
	fake := shell.NewFake()
	SetRunner(fake)
	t.Cleanup(func() { SetRunner(shell.Real{}) })
	return fake
}

// fakeLookPath answers binary lookups for the length of one test.
func fakeLookPath(t *testing.T, found map[string]bool) {
	t.Helper()
	original := lookPath
	t.Cleanup(func() { lookPath = original })
	lookPath = func(name string) (string, error) {
		if found[name] {
			return "/fake/bin/" + name, nil
		}
		return "", errors.New("not installed: " + name)
	}
}

func TestCommandOutput_PrefersTheCommandsOwnMessage(t *testing.T) {
	if got := commandOutput([]byte(" real reason \n"), errors.New("exit 1")); got != "real reason" {
		t.Errorf("commandOutput = %q", got)
	}
	if got := commandOutput(nil, errors.New("exit 1")); got != "exit 1" {
		t.Errorf("commandOutput = %q", got)
	}
}

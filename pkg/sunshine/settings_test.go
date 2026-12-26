package sunshine

import (
	"path/filepath"
	"testing"
)

// The value is what corral-sunshine used before the path moved here, so that
// saved files still load.
func TestSettingsPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	got, err := SettingsPath("lab", "vms", "games")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "corral", "sunshine", "96ec5abe38104249579607523314a2fc.json"); got != want {
		t.Errorf("SettingsPath = %s, want %s", got, want)
	}
}

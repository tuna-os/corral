package cmd

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/plugin"
)

func TestFetchPlugin(t *testing.T) {
	for name, tc := range map[string]struct {
		auto        string // CORRAL_PLUGIN_AUTO_INSTALL
		interactive bool
		answer      string
		findErr     error
		installed   bool
		asks        bool
		autoAfter   bool
		want        string // in the error
	}{
		"yes":                  {interactive: true, answer: "y\n", asks: true, installed: true},
		"always is remembered": {interactive: true, answer: "always\n", asks: true, installed: true, autoAfter: true},
		"enter is no":          {interactive: true, answer: "\n", asks: true, want: "was not installed"},
		"end of input is no":   {interactive: true, asks: true, want: "was not installed"},
		"script":               {want: "corral plugin install bootc --accept-permissions"},
		"script with consent":  {auto: "1", installed: true, autoAfter: true},
		"consent does not ask": {auto: "true", interactive: true, installed: true, autoAfter: true},
		"offline":              {auto: "1", findErr: errors.New("no route"), autoAfter: true, want: "no route"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("CORRAL_PLUGIN_AUTO_INSTALL", tc.auto)
			var out bytes.Buffer
			installed := false
			err := pluginFetch{
				find: func(name string) (*plugin.Entry, error) {
					return &plugin.Entry{Name: name, Version: "0.2.0", Permissions: []string{"execute subprocesses"}}, tc.findErr
				},
				install:     func(*plugin.Entry) error { installed = true; return nil },
				interactive: func() bool { return tc.interactive },
				in:          strings.NewReader(tc.answer), out: &out,
			}.run("bootc")
			if installed != tc.installed {
				t.Errorf("installed = %v, want %v", installed, tc.installed)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if asked := strings.Contains(out.String(), "Permissions: execute subprocesses"); asked != tc.asks {
				t.Errorf("asked = %v, want %v:\n%s", asked, tc.asks, &out)
			}
			if got := config.PluginAutoInstall(); got != tc.autoAfter {
				t.Errorf("auto-install after = %v, want %v", got, tc.autoAfter)
			}
		})
	}
}

package cmd

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/plugin"
	"golang.org/x/term"
)

// pluginFetch gets a missing first-party plugin for the command that needs
// it. The fields are the parts a test replaces.
type pluginFetch struct {
	find        func(name string) (*plugin.Entry, error)
	install     func(*plugin.Entry) error
	interactive func() bool
	in          io.Reader
	out         io.Writer // stderr: stdout belongs to the plugin
}

var fetchPlugin = pluginFetch{
	find:    plugin.FindFirstParty,
	install: (*plugin.Entry).Install,
	interactive: func() bool {
		return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stderr.Fd()))
	},
	in:  os.Stdin,
	out: os.Stderr,
}.run

// run installs the plugin if the operator agrees, now or earlier through
// plugins.autoInstall. Without either it changes nothing.
func (f pluginFetch) run(name string) error {
	auto := config.PluginAutoInstall()
	if !auto && !f.interactive() {
		return fmt.Errorf("`corral %s` needs the %s plugin, which is not installed\n"+
			"  install it:                corral plugin install %s --accept-permissions\n"+
			"  or fetch plugins on use:   corral config set-plugin-auto-install on", name, name, name)
	}
	e, err := f.find(name)
	if err != nil {
		return fmt.Errorf("`corral %s` needs the %s plugin, and Corral cannot fetch it: %w", name, name, err)
	}
	if !auto {
		if _, err := fmt.Fprintf(f.out, "`corral %s` needs the %s plugin (version %s, signed by tuna-os).\nPermissions: %s\n"+
			"Install it? [y]es, [a]lways for signed tuna-os plugins, [N]o: ",
			name, name, e.Version, strings.Join(e.Permissions, ", ")); err != nil {
			return err // an answer to a question nobody saw is not consent
		}
		line, _ := bufio.NewReader(f.in).ReadString('\n') // no answer is a no
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
		case "a", "always":
			if err := config.SetPluginAutoInstall(true); err != nil {
				return err
			}
		default:
			return fmt.Errorf("the %s plugin was not installed", name)
		}
	}
	if _, err := fmt.Fprintf(f.out, "Installing the %s plugin %s…\n", name, e.Version); err != nil {
		return err
	}
	return f.install(e)
}

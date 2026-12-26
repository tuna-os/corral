package cmd

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/backend"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/plugin"
	"github.com/tuna-os/corral/pkg/sunshine"
	"github.com/tuna-os/corral/pkg/types"
)

// The TUI's game stream runs the installed sunshine plugin (#923). It never
// installs or downloads anything.

// gameStreamArgs are the sunshine plugin's arguments that stream the VM's
// desktop. ok is false unless the plugin is installed and its `setup` has saved
// what `stream` needs for this VM. No secret is among them: the plugin reads
// those from the file.
func gameStreamArgs(vm types.VM) (args []string, ok bool) {
	if !vmProvides[backend.GameStreamer](vm) || vm.Peer != "" || !vm.Running ||
		strings.Contains(vm.Status, "Paused") || vm.IP == "" || plugin.Resolve("sunshine") == "" {
		return nil, false
	}
	args = []string{"stream", vm.IP, "--vm", vm.Name, "--namespace", vm.Namespace}
	// A VM with no context was listed from the selected or current one, which
	// is the plugin's default. Naming a Corral context that has none would
	// make the plugin ignore the selected one.
	kubeContext := vm.Context
	if kubeContext == "" {
		kubeContext = config.KubeContext()
	} else {
		name := corralContextName(vm.Backend, kubeContext)
		if name == "" {
			return nil, false
		}
		args = append(args, "--context", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	kubeContext, err := sunshine.KubeContext(ctx, kubeContext)
	if err != nil {
		return nil, false
	}
	path, err := sunshine.SettingsPath(kubeContext, vm.Namespace, vm.Name)
	if err != nil {
		return nil, false
	}
	s, err := sunshine.Load(path)
	return args, err == nil && s.User != "" && s.Password != "" && s.Fingerprint != ""
}

// corralContextName is the name of a Corral context for the backend's context,
// or "" if there is none.
func corralContextName(backendName, backendContext string) string {
	for _, c := range config.Contexts() {
		// The plugin looks the name up, so another context must not shadow it.
		found, ok := config.FindContext(c.Name)
		if ok && found.Backend == backendName && found.Context == backendContext {
			return c.Name
		}
	}
	return ""
}

// streamGame runs the stream. The plugin shows its own errors.
func streamGame(vm types.VM) error {
	args, ok := gameStreamArgs(vm)
	if !ok {
		return errors.New("Sunshine is no longer set up for " + vm.Name)
	}
	return plugin.Dispatch("sunshine", args)
}

package backend

import (
	"fmt"
	"os"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/types"
)

// contextEnv names the variable each backend's package-level helpers read for
// the context to talk to. Adapters bind their context explicitly; these
// helpers predate that and still find it in the environment. A backend absent
// here has no such helpers, so there is nothing to export.
var contextEnv = map[string]string{
	"kubevirt": "CORRAL_KUBE_CONTEXT",
	"incus":    "CORRAL_INCUS_REMOTE",
	"libvirt":  "CORRAL_LIBVIRT_URI",
}

// ActivateContext exports a reference's context into the variable its
// backend's package-level helpers read, so a helper that predates per-client
// contexts still talks to the instance's own cluster, remote, or hypervisor.
// It is for one-shot CLI commands: the same variables hold the session's default
// context, so a long-lived caller must restore them with SnapshotContexts.
func ActivateContext(ref types.InstanceRef) {
	if name, ok := contextEnv[ref.Backend]; ok {
		_ = os.Setenv(name, ref.Context)
	}
}

// UseContext activates the Corral context that a plugin's --context names, so
// that every kubectl, incus and virsh call of this process goes there. An empty
// name keeps the selected context. It is for one-shot commands, like
// ActivateContext.
func UseContext(name string) error {
	if name == "" {
		return nil
	}
	target, ok := config.FindContext(name)
	if !ok {
		return fmt.Errorf("unknown context %q (see corral context ls)", name)
	}
	ActivateContext(types.InstanceRef{Backend: target.Backend, Context: target.Context})
	return nil
}

// SnapshotContexts records the variables ActivateContext can overwrite and
// returns a function that puts each back as it was, unset ones included.
// The environment always accepts back a name and value it held, so restore
// panics if it does not: carrying on would leave the caller on another
// operation's cluster.
func SnapshotContexts() (restore func()) {
	type value struct {
		text string
		set  bool
	}
	saved := make(map[string]value, len(contextEnv))
	for _, name := range contextEnv {
		text, set := os.LookupEnv(name)
		saved[name] = value{text, set}
	}
	return func() {
		for name, v := range saved {
			var err error
			if v.set {
				err = os.Setenv(name, v.text)
			} else {
				err = os.Unsetenv(name)
			}
			if err != nil {
				panic(fmt.Sprintf("restore %s: %v", name, err))
			}
		}
	}
}

package backend

import (
	"os"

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

// SnapshotContexts records the variables ActivateContext can overwrite and
// returns a function that puts each back as it was, unset ones included.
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
			if v.set {
				_ = os.Setenv(name, v.text)
			} else {
				_ = os.Unsetenv(name)
			}
		}
	}
}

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
// It is meant for one-shot CLI commands: the variable stays set until the
// process exits, so a long-lived caller (the TUI) must take SnapshotContexts
// first and restore it after the operation.
func ActivateContext(ref types.InstanceRef) {
	if name, ok := contextEnv[ref.Backend]; ok {
		_ = os.Setenv(name, ref.Context)
	}
}

// SnapshotContexts records every context variable ActivateContext can change,
// set or unset, and returns a func that puts each back exactly as it was. A
// long-lived caller wraps one operation in it so the session's default
// context survives the operation's ActivateContext calls.
func SnapshotContexts() (restore func()) {
	type saved struct {
		value string
		set   bool
	}
	before := make(map[string]saved, len(contextEnv))
	for _, name := range contextEnv {
		value, set := os.LookupEnv(name)
		before[name] = saved{value: value, set: set}
	}
	return func() {
		for name, s := range before {
			if s.set {
				_ = os.Setenv(name, s.value)
			} else {
				_ = os.Unsetenv(name)
			}
		}
	}
}

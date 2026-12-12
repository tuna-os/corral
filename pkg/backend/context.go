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
//
// The same variables hold the session's default context, and nothing puts
// them back. That is fine for a one-shot CLI command; a long-lived caller
// (the TUI) must take a SnapshotContexts first and restore it afterwards.
func ActivateContext(ref types.InstanceRef) {
	if name, ok := contextEnv[ref.Backend]; ok {
		_ = os.Setenv(name, ref.Context)
	}
}

// SnapshotContexts records every variable ActivateContext can set, and returns
// a function that puts each one back as it was: set to its old value, or unset
// if it was unset.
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

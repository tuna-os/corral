package setup

import (
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/talos"
)

// probeTalos asks each configured hypervisor host whether it answers. Like
// Proxmox it never looks for hosts of its own: a talosconfig usually names
// Kubernetes nodes, and those are not Corral's to dial.
func probeTalos() BackendResult {
	r := BackendResult{Backend: "talos"}
	var targets []config.ContextConfig
	for _, c := range config.Contexts() {
		if c.Backend == "talos" {
			targets = append(targets, c)
		}
	}
	if len(targets) == 0 {
		r.Verdict = VerdictNotConfigured
		r.Detail = "no talos context configured — the scan never dials hosts from a talosconfig"
		r.Remedy = "corral context add NAME --backend talos --context NODE"
		return r
	}
	r.Configured = true
	r.Verdict = VerdictDegraded
	if _, err := runner.LookPath("talosctl"); err != nil {
		r.Detail = "talosctl is not installed"
		r.Remedy = "install talosctl 1.15 or later"
		return r
	}
	for _, t := range targets {
		first := talos.NewClient(t.Context).WithRunner(runner).Probe()[0]
		if first.OK {
			r.Verdict = VerdictReady
			r.Detail = "Talos host " + t.Context + " (" + t.Name + ") answers"
			r.Remedy = ""
			return r
		}
		r.Detail = first.Detail
		r.Remedy = "corral doctor --context " + t.Name
	}
	return r
}

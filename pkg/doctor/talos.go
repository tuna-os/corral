package doctor

import (
	"github.com/tuna-os/corral/pkg/talos"
)

func talosChecks(node string) []Check {
	if _, err := runner.LookPath("talosctl"); err != nil {
		return []Check{{Name: "talosctl CLI", Detail: "talosctl is not installed; Corral needs version 1.15 or later", Severity: "required"}}
	}
	var checks []Check
	for _, p := range talos.NewClient(node).WithRunner(runner).Probe() {
		severity := "required"
		if p.Optional {
			severity = "warning"
		}
		checks = append(checks, Check{Name: p.Name, OK: p.OK, Detail: p.Detail, Severity: severity})
	}
	return checks
}

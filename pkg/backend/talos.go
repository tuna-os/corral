package backend

import (
	"context"

	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/talos"
	"github.com/tuna-os/corral/pkg/types"
)

// ── Talos Hypervisor ──────────────────────────────────────────────
//
// talosctl against one Talos 1.15 host (ADR-0014). No Suspender: Talos accepts
// powerState "suspended" in a document and then refuses to run it. No Storer:
// a patch can add or grow a disk but cannot remove one. No Sheller yet.

type talosAdapter struct{ client talos.Client }

func (talosAdapter) Backend() string { return "talos" }

func (a talosAdapter) withContext(ctx context.Context) Adapter {
	return talosAdapter{client: a.client.WithContext(ctx)}
}

func (a talosAdapter) List() ([]types.VM, error) { return a.client.List() }

func (a talosAdapter) Create(opts types.CreateOpts) error { return a.client.Create(opts) }

func (a talosAdapter) Start(name string) error   { return a.client.Start(name) }
func (a talosAdapter) Stop(name string) error    { return a.client.Stop(name) }
func (a talosAdapter) Restart(name string) error { return a.client.Restart(name) }

func (a talosAdapter) Delete(name string) error {
	_, err := a.client.Delete(name)
	return err
}

func (a talosAdapter) DeleteWithNotice(name string) (string, error) { return a.client.Delete(name) }

func (a talosAdapter) Scale(name string, cores int, mem string) error {
	return a.client.Scale(name, cores, mem)
}

// HotplugsLive is false: Talos applies new hardware by a power cycle, and
// Scale refuses a guest that runs.
func (talosAdapter) HotplugsLive(string) bool { return false }

func (a talosAdapter) Address(name string) (string, error)  { return a.client.Address(name) }
func (a talosAdapter) Describe(name string) ([]byte, error) { return a.client.Info(name) }
func (a talosAdapter) Details(name string) (types.VMDetails, error) {
	return a.client.Details(name)
}

// Logs and SerialLogs are the same source: the serial output the host keeps
// is the only log Talos has for a guest.
func (a talosAdapter) Logs(name string) error                 { return a.client.Logs(name, 0) }
func (a talosAdapter) SerialLogs(name string, tail int) error { return a.client.Logs(name, tail) }

func (a talosAdapter) View(name string) error { return a.client.Viewer(name) }

func (a talosAdapter) Screenshot(name, outPath string) (qemu.Frame, error) {
	if err := a.client.Screenshot(name, outPath); err != nil {
		return qemu.Frame{}, err
	}
	return qemu.AnalyzePNG(outPath)
}

// GuestInfo reports the firmware. Talos records no guest OS.
func (a talosAdapter) GuestInfo(name string) (GuestInfo, error) {
	uefi, err := a.client.UEFI(name)
	return GuestInfo{UEFI: uefi}, err
}

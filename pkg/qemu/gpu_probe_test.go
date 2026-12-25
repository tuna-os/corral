package qemu

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/types"
)

// scripts/gpu-probe.sh must try QEMU with the GPU options that a VM gets, and
// must say what is missing without failing.
func TestGPUProbeScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the probe is for Linux")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "fake-qemu")
	args := filepath.Join(dir, "args")
	if err := os.WriteFile(fake, []byte(`#!/bin/sh
case "$*" in
"--version") echo "QEMU emulator version 10.0.0" ;;
"-display help") echo dbus ;;
"-device virtio-vga-gl,help") echo "  venus=<bool>" ;;
*) printf '%s\n' "$@" > "`+args+`"
   while read -r line; do case "$line" in *quit*) echo '{"reason": "host-qmp-quit"}'; exit 0 ;; esac; done
   exit 1 ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "renderD128"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	probe := func(qemu string) string {
		cmd := exec.Command("bash", "../../scripts/gpu-probe.sh", filepath.Join(dir, "report.md"))
		cmd.Env = append(os.Environ(), "GPU_PROBE_QEMU="+qemu, "GPU_PROBE_DRI="+dir,
			"GPU_PROBE_SECONDS=0", "GPU_PROBE_INSTALL=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("the probe failed: %v\n%s", err, out)
		}
		return string(out)
	}

	report := probe(fake)
	if !strings.Contains(report, "| QEMU start with the GPU | present |") {
		t.Errorf("QEMU did not start:\n%s", report)
	}
	got, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	ran := strings.Split(string(got), "\n")
	want := qemuArgs(generateUnitOpts{Name: "vm", Arch: types.ArchAMD64, Acceleration: "tcg", Mem: "1", CPU: 1, GPU: true})
	for _, w := range []string{gpuVGA + gpuOptions, sharedMemoryObject("1G")} {
		if !slices.Contains(want, w) || !slices.Contains(ran, w) {
			t.Errorf("%q is not in both %q and %q", w, want, ran)
		}
	}
	for _, w := range []string{"dbus,p2p=yes,gl=on", "none"} {
		if !slices.Contains(ran, w) {
			t.Errorf("%q is not in %q", w, ran)
		}
	}

	if report := probe(filepath.Join(dir, "no-such-qemu")); !strings.Contains(report, "| QEMU | missing |") ||
		!strings.Contains(report, "| QEMU start with the GPU | unknown |") {
		t.Errorf("a missing QEMU is not stated:\n%s", report)
	}
}

package cmd

import (
	"testing"

	"github.com/tuna-os/corral/pkg/config"
)

// sizeForm is a create form with a QEMU and a KubeVirt target, on QEMU, with
// the cursor on the target row.
func sizeForm() createModel {
	c := newCreateModel()
	c.targets = []config.ContextConfig{{Name: "local", Backend: "qemu"}, {Name: "cluster", Backend: "kubevirt"}}
	c.targetIdx = 0
	c.applySizeDefaults()
	c.cursor = 1
	return c
}

func wantSizes(t *testing.T, c createModel, mem, disk string) {
	t.Helper()
	if c.mem.Value() != mem || c.disk.Value() != disk {
		t.Errorf("%s: mem %q, disk %q; want %q, %q", c.backend(), c.mem.Value(), c.disk.Value(), mem, disk)
	}
}

func TestCreateModelSizeDefaults_FollowTheTarget(t *testing.T) {
	c := sizeForm()
	wantSizes(t, c, "4G", "20G")
	c, _, _ = c.Update(key("right"))
	wantSizes(t, c, "4Gi", "20Gi")
	c, _, _ = c.Update(key("left"))
	wantSizes(t, c, "4G", "20G")
}

func TestCreateModelSizeDefaults_KeepWhatTheUserTyped(t *testing.T) {
	c := sizeForm()
	for i, row := range c.visibleRows() {
		if row == "disk" {
			c.cursor = i
		}
	}
	c.syncFocus()
	c, _, _ = c.Update(key("backspace")) // 20G → 20
	c, _, _ = c.Update(key("G"))         // typed, though it reads like the default
	c.cursor = 1
	c, _, _ = c.Update(key("right"))
	wantSizes(t, c, "4Gi", "20G")
}

// A swapped default is longer than the one it replaces; editing it has to
// start at its end.
func TestCreateModelSizeDefaults_CursorAtTheEnd(t *testing.T) {
	c := sizeForm()
	c, _, _ = c.Update(key("right"))
	for i, row := range c.visibleRows() {
		if row == "disk" {
			c.cursor = i
		}
	}
	c.syncFocus()
	c, _, _ = c.Update(key("backspace"))
	wantSizes(t, c, "4Gi", "20G")
}

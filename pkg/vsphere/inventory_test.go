package vsphere

import (
	"context"
	"strings"
	"testing"

	"github.com/vmware/govmomi/simulator"
)

func TestListReturnsSimulatorInventory(t *testing.T) {
	client, names := simClient(t)

	vms, err := client.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(vms) != len(names) {
		t.Fatalf("len(vms) = %d, want %d", len(vms), len(names))
	}
	byName := map[string]bool{}
	for _, vm := range vms {
		byName[vm.Name] = true
		if vm.Backend != "vsphere" {
			t.Fatalf("backend = %q", vm.Backend)
		}
		if vm.Context != "simulator" {
			t.Fatalf("context = %q, want the configured host", vm.Context)
		}
		if vm.Namespace != "" {
			t.Fatalf("namespace = %q, want empty", vm.Namespace)
		}
		if vm.CPU <= 0 || vm.Mem == "" {
			t.Fatalf("bad shape: %+v", vm)
		}
		if vm.Node == "" {
			t.Fatalf("node is empty: %+v", vm)
		}
		if vm.Status != "Running" || !vm.Running || !vm.Ready {
			t.Fatalf("simulator VMs boot powered on: %+v", vm)
		}
		if vm.ID == "" {
			t.Fatal("SetIdentity was not applied: empty ID")
		}
		if !vm.Capabilities.Start || !vm.Capabilities.Snapshots || !vm.Capabilities.Migrate {
			t.Fatalf("capabilities disagree with the matrix: %+v", vm.Capabilities)
		}
	}
	for _, want := range names {
		if !byName[want] {
			t.Fatalf("missing VM %q", want)
		}
	}
}

func TestDescribeRejectsUnknownNames(t *testing.T) {
	client, _ := simClient(t)
	if _, err := client.describe(context.Background(), "ghost"); err == nil {
		t.Fatal("expected an error for an unknown VM")
	}
}

// vSphere keeps names unique in one folder only. Acting on whichever VM comes
// first would reach one the operator did not mean.
func TestDescribeRefusesAnAmbiguousName(t *testing.T) {
	model := simulator.VPX()
	model.Datacenter = 2
	client := simClientFor(t, model)
	ctx := context.Background()

	const name, other = "DC0_H0_VM0", "DC1_H0_VM0"
	task, err := simVM(t, client, other).Rename(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := task.Wait(ctx); err != nil {
		t.Fatal(err)
	}

	_, err = client.describe(ctx, name)
	if err == nil {
		t.Fatal("a name in two folders was resolved to one VM")
	}
	for _, want := range []string{"ambiguous", "/DC0/", "/DC1/"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	if _, err := client.describe(ctx, "DC0_H0_VM1"); err != nil {
		t.Errorf("a unique name was refused: %v", err)
	}
}

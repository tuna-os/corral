package backend

import (
	"testing"

	"github.com/vmware/govmomi/simulator"

	"github.com/tuna-os/corral/pkg/types"
	"github.com/tuna-os/corral/pkg/vsphere"
)

// A VM's life on a simulated vCenter, through the adapter and a real login.
// Each step is checked in the inventory, not in what the call returned.
func TestVSphereAdapter_LifeOfAVM(t *testing.T) {
	model := simulator.VPX()
	if err := model.Create(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(model.Remove)
	server := model.Service.NewServer()
	t.Cleanup(server.Close)
	password, _ := server.URL.User.Password()
	client, err := vsphere.New(vsphere.Config{
		Host: "http://" + server.URL.Host, Username: server.URL.User.Username(), Password: password})
	if err != nil {
		t.Fatal(err)
	}
	vsphere.SetClientForContext("lab", client)
	t.Cleanup(vsphere.ResetClients)

	const name = "DC0_H0_VM0"
	ref := types.InstanceRef{Backend: "vsphere", Context: "lab", Name: name}
	adapter, err := For(ref)
	if err != nil {
		t.Fatal(err)
	}
	is := func(name, want string) func() bool {
		return func() bool {
			vm, found, err := Find(types.InstanceRef{Backend: "vsphere", Context: "lab", Name: name})
			return err == nil && found && vm.Status == want
		}
	}
	gone := func() bool {
		_, found, err := Find(ref)
		return err == nil && !found
	}
	power := adapter.(Power)
	for _, step := range []struct {
		name string
		call func() error
		then func() bool
	}{
		{"clone", func() error { return adapter.(Cloner).Clone(name, "copy") }, func() bool {
			_, found, err := Find(types.InstanceRef{Backend: "vsphere", Context: "lab", Name: "copy"})
			return err == nil && found
		}},
		{"restart", func() error { return adapter.(Restarter).Restart(name) }, is(name, "Running")},
		{"pause", func() error { return adapter.(Suspender).Pause(name) }, func() bool { return !is(name, "Running")() }},
		{"resume", func() error { return adapter.(Suspender).Resume(name) }, is(name, "Running")},
		{"stop", func() error { return power.Stop(name) }, is(name, "Stopped")},
		{"scale", func() error { return adapter.(Sizer).Scale(name, 3, "2Gi") }, func() bool {
			vm, _, err := Find(ref)
			return err == nil && vm.CPU == 3
		}},
		{"start", func() error { return power.Start(name) }, is(name, "Running")},
		{"disks", func() error { return nil }, func() bool {
			disks, err := DataDisks(ref)
			return err == nil && len(disks) == 1
		}},
		{"stop again", func() error { return power.Stop(name) }, is(name, "Stopped")},
		{"delete", func() error { return power.Delete(name) }, gone},
	} {
		if err := step.call(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if !step.then() {
			vm, found, err := Find(ref)
			t.Fatalf("%s: the inventory has %+v (found %v, %v)", step.name, vm, found, err)
		}
	}
}

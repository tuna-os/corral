package backend

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/libvirt"
	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

// lister stands in for a backend; scoped adds a namespace to it.
type lister struct {
	vms []types.VM
	err error
}

func (lister) Backend() string             { return "lister" }
func (l lister) List() ([]types.VM, error) { return l.vms, l.err }

type scoped struct{ lister }

func (scoped) DefaultNamespace() string { return "main" }

func register(t *testing.T, name string, adapter Adapter) {
	t.Helper()
	Register(name, func(types.InstanceRef) (Adapter, error) { return adapter, nil })
	t.Cleanup(func() { delete(factories, name) })
}

func TestFind(t *testing.T) {
	vms := []types.VM{{Name: "web", Namespace: "other"}, {Name: "db", Namespace: "main"}}
	register(t, "flat", lister{vms: vms})
	register(t, "scoped", scoped{lister{vms: vms}})
	register(t, "down", lister{err: errors.New("refused")})

	for _, tc := range []struct {
		ref  types.InstanceRef
		want bool
	}{
		{types.InstanceRef{Backend: "flat", Name: "web", Namespace: "ignored"}, true},
		{types.InstanceRef{Backend: "flat", Name: "gone"}, false},
		{types.InstanceRef{Backend: "scoped", Name: "db"}, true},
		{types.InstanceRef{Backend: "scoped", Name: "web"}, false}, // another namespace's VM
		{types.InstanceRef{Backend: "scoped", Name: "web", Namespace: "other"}, true},
	} {
		if _, found, err := Find(tc.ref); err != nil || found != tc.want {
			t.Errorf("Find(%v) = %v, %v; want %v", tc.ref, found, err, tc.want)
		}
	}
	// "I could not ask" is never "no".
	for _, name := range []string{"down", "no-such-backend"} {
		if _, _, err := Find(types.InstanceRef{Backend: name, Name: "web"}); err == nil {
			t.Errorf("Find on %s hid the failure", name)
		}
	}
}

func TestDataDisks(t *testing.T) {
	fake := shell.NewFake()
	libvirt.SetRunner(fake)
	t.Cleanup(func() { libvirt.SetRunner(shell.Real{}) })
	fake.AddPrefixResponse("virsh -c qemu:///system domblklist web",
		" file disk vda /a.qcow2\n file cdrom sda /b.iso\n network disk vdb pool/c\n", nil)
	got, err := DataDisks(types.InstanceRef{Backend: "libvirt", Context: "qemu:///system", Name: "web"})
	if err != nil || !reflect.DeepEqual(got, []string{"vda", "vdb"}) {
		t.Errorf("libvirt disks = %v, %v", got, err)
	}

	raw := map[string]any{
		"scsi0": "local:vm-1-disk-0,size=20G", "virtio1": "local:vm-1-disk-1", "scsihw": "virtio-scsi-single",
		"ide2": "local:iso/x.iso,media=cdrom", "efidisk0": "local:vm-1-disk-2", "unused0": "local:vm-1-disk-3",
	}
	if got := pveDataDisks(raw); !reflect.DeepEqual(got, []string{"scsi0", "virtio1"}) {
		t.Errorf("proxmox disks = %v", got)
	}

	register(t, "flat", lister{})
	if _, err := DataDisks(types.InstanceRef{Backend: "flat", Name: "web"}); err == nil {
		t.Error("a backend that cannot list disks must say so")
	}
}

func TestUseContext(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CORRAL_KUBE_CONTEXT", "staging")
	if err := UseContext(""); err != nil || config.KubeContext() != "staging" {
		t.Errorf("no --context changed the context to %q (%v)", config.KubeContext(), err)
	}
	if err := UseContext("nowhere"); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Errorf("err = %v, want the unknown name", err)
	}
	if err := config.AddContext(config.ContextConfig{Name: "production", Backend: "kubevirt", Context: "prod-cluster"}); err != nil {
		t.Fatal(err)
	}
	if err := UseContext("production"); err != nil {
		t.Fatal(err)
	}
	if got := config.KubeContext(); got != "prod-cluster" {
		t.Errorf("kubectl would go to %q, want prod-cluster", got)
	}
}

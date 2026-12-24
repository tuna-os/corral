package backend

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/tuna-os/corral/pkg/types"
)

// List inventories the backend and context that ref names.
func List(ref types.InstanceRef) ([]types.VM, error) {
	adapter, err := For(ref)
	if err != nil {
		return nil, err
	}
	lister, ok := adapter.(Lister)
	if !ok {
		return nil, fmt.Errorf("the %s backend cannot list its instances", ref.Backend)
	}
	return lister.List()
}

// Find looks ref up in its backend's own listing. found is false only when the
// backend answered and does not list it. Where a backend scopes guests by
// namespace, a ref without one means the default namespace.
func Find(ref types.InstanceRef) (vm types.VM, found bool, err error) {
	adapter, err := For(ref)
	if err != nil {
		return types.VM{}, false, err
	}
	vms, err := List(ref)
	if err != nil {
		return types.VM{}, false, err
	}
	scoped, ok := adapter.(Namespacer)
	if ok && ref.Namespace == "" {
		ref.Namespace = scoped.DefaultNamespace()
	}
	for _, vm := range vms {
		if vm.Name == ref.Name && (!ok || vm.Namespace == ref.Namespace) {
			return vm, true, nil
		}
	}
	return types.VM{}, false, nil
}

// diskLister names an instance's data disks. It is not a Family: it is not an
// operation a user asks for, but what a move needs to know to say which disks
// stay behind.
type diskLister interface {
	dataDisks(name string) ([]string, error)
}

// DataDisks names the disks that hold an instance's data. CD drives and
// firmware state are not in the list. An error means the disks are unknown,
// which a caller must not read as "one".
func DataDisks(ref types.InstanceRef) ([]string, error) {
	adapter, err := For(ref)
	if err != nil {
		return nil, err
	}
	lister, ok := adapter.(diskLister)
	if !ok {
		return nil, fmt.Errorf("the %s backend cannot list an instance's disks", ref.Backend)
	}
	return lister.dataDisks(ref.Name)
}

// Corral gives a local VM exactly one disk.
func (qemuAdapter) dataDisks(string) ([]string, error) { return []string{"disk.qcow2"}, nil }

func (a libvirtAdapter) dataDisks(name string) ([]string, error) { return a.client.Disks(name) }

func (a kubevirtAdapter) dataDisks(name string) ([]string, error) {
	details, err := a.client.Details(name)
	if err != nil {
		return nil, err
	}
	var disks []string
	for _, disk := range details.Disks {
		if disk.Claim != "" && disk.Type != "cdrom" {
			disks = append(disks, disk.Name)
		}
	}
	return disks, nil
}

// pveDiskKey matches the configuration keys PVE keeps a guest's disks under.
// efidisk0 and tpmstate0 are firmware state, and unusedN is detached.
var pveDiskKey = regexp.MustCompile(`^(scsi|virtio|sata|ide)[0-9]+$`)

func (a proxmoxAdapter) dataDisks(name string) ([]string, error) {
	client, err := a.client()
	if err != nil {
		return nil, err
	}
	cfg, err := client.GuestConfig(name)
	if err != nil {
		return nil, err
	}
	return pveDataDisks(cfg.Raw), nil
}

func pveDataDisks(raw map[string]any) []string {
	var disks []string
	for key, value := range raw {
		volume, _ := value.(string)
		if pveDiskKey.MatchString(key) && !strings.Contains(volume, "media=cdrom") {
			disks = append(disks, key)
		}
	}
	sort.Strings(disks)
	return disks
}

func (a vsphereAdapter) dataDisks(name string) ([]string, error) {
	client, err := a.client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := a.ctx()
	defer cancel()
	return client.Disks(ctx, name)
}

// An Incus export holds the root disk. A custom volume is a storage object of
// its own, which `incus delete` leaves alone, so no data depends on this list.
func (incusAdapter) dataDisks(string) ([]string, error) { return []string{"root"}, nil }

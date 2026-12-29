package create

import (
	"fmt"
	"os"
	"strings"

	"github.com/tuna-os/corral/pkg/backend"
	"github.com/tuna-os/corral/pkg/catalog"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/types"
)

// validateTemplate refuses a --template request that names another boot
// source or sets a flag a clone cannot honour. A clone copies the template as
// it is, so --mem, --ttl and the other creation options would be dropped
// without a word while the command succeeded.
func (r request) validateTemplate() error {
	if r.Template == "" {
		return nil
	}
	if r.Image != "" || r.ContainerDisk != "" || r.Import != "" || r.ISO != "" || r.PVC != "" || r.Bootc != "" || r.QCOW != "" {
		return fmt.Errorf("--template is mutually exclusive with --image, --container-disk, --import, --iso, --pvc, --bootc, and --qcow")
	}
	var ignored []string
	for _, f := range []struct {
		set  bool
		name string
	}{
		{r.File != "", "--file"},
		{r.MemSet, "--mem"}, {r.CPUSet, "--cpu"}, {r.Disk != "", "--disk"},
		{r.Force, "--force"},
		{r.Node != "", "--node"},
		{r.CloudInit != "", "--cloud-init"}, {r.CloudInitPassword != "", "--cloud-init-password"},
		{r.InstanceType != "", "--instancetype"}, {r.Preference != "", "--preference"},
		{r.StorageClass != "", "--storage-class"},
		{r.Ephemeral, "--ephemeral"}, {r.TTL != "", "--ttl"},
		{r.LAN, "--lan"}, {r.NetworkNAD != "", "--network-nad"}, {r.BridgeIface != "", "--bridge-iface"}, {r.LANService, "--lan-service"},
		{r.Start, "--start"}, {r.WaitSSH, "--wait-ssh"},
		{r.DedicatedCPUs, "--dedicated-cpus"}, {r.IsolateEmulator, "--isolate-emulator-thread"}, {len(r.Tags) > 0, "--tag"},
		{len(r.Kargs) > 0, "--karg"},
		{r.Firmware != "", "--firmware"}, {r.Arch != "", "--arch"}, {r.Loopback, "--loopback"},
		{r.Vsock || r.VsockCID != 0, "--vsock"}, {r.TPM, "--tpm"}, {r.SecureBoot, "--secure-boot"},
	} {
		if f.set {
			ignored = append(ignored, f.name)
		}
	}
	if len(ignored) > 0 {
		return fmt.Errorf("--template clones the template VM as it is, so it cannot be combined with %s", strings.Join(ignored, ", "))
	}
	return nil
}

func (r request) runKubevirtCreate(name string) error {
	kubeCtx := r.createContext(config.KubeContext)
	backend.ActivateContext(types.InstanceRef{Backend: "kubevirt", Context: kubeCtx})
	ns := r.Namespace
	if ns == "" {
		ns = kubevirt.DefaultNamespace
	}
	if r.Template != "" {
		client := kubevirt.NewClientForContext(ns, kubeCtx)
		// The clone would otherwise be applied over, or fail on, a VM that is there.
		if err := client.EnsureVMAbsent(name); err != nil {
			return err
		}
		if err := client.CreateFromTemplate(r.Template, name); err != nil {
			return err
		}
		if err := kubevirt.InContext(kubeCtx).ApplyProxy(name, ns, []int{22, 5900}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: tailnet expose failed: %v\n", err)
		}
		if r.Registry != nil {
			if err := r.Registry.SetRef(types.InstanceRef{Backend: "kubevirt", Context: kubeCtx, Namespace: ns, Name: name}, types.RegistryEntry{
				Backend:   "kubevirt",
				Namespace: ns,
			}); err != nil {
				return fmt.Errorf("saving registry: %w", err)
			}
		}
		fmt.Fprintf(os.Stderr, "VM %q created from template %q in ns/%s\n", name, r.Template, ns)
		fmt.Fprintf(os.Stderr, "  Start:  corral start %s\n", name)
		fmt.Fprintf(os.Stderr, "  SSH:    corral ssh %s\n", name)
		return nil
	}
	placement, err := r.createPlacement()
	if err != nil {
		return err
	}

	containerDisk := r.ContainerDisk
	importURL := r.Import
	iso := r.ISO
	if r.Image != "" {
		img := catalog.Find(r.Image)
		if img == nil {
			return fmt.Errorf("unknown image %q — see `corral images`", r.Image)
		}
		// Catalog entries boot three ways: containerdisks directly, official
		// cloud images via CDI import, installer ISOs via the ISO path.
		switch img.Kind() {
		case "containerDisk":
			containerDisk = img.ContainerDisk
		case "import":
			importURL = img.URL
		case "iso":
			iso = img.ISO
		}
	}

	opts := types.CreateOpts{
		Name:      name,
		Namespace: ns,
		Mem:       r.Mem,
		CPU:       r.CPU,
		Disk:      r.Disk,
		ISO:       iso,
		// --firmware was honoured only by the QEMU paths, so a KubeVirt ISO
		// install always got SeaBIOS and a UEFI-only ISO (Utah, Dakota) found
		// nothing to boot. Opt-in here: changing the KubeVirt default would
		// re-firmware every existing catalog image.
		UEFI:              r.Firmware == "uefi",
		ContainerDisk:     containerDisk,
		ImportURL:         importURL,
		PVC:               r.PVC,
		Node:              r.Node,
		CloudInitPassword: r.CloudInitPassword,
		CloudInitExtra:    r.CloudInit,
		InstanceType:      r.InstanceType,
		Preference:        r.Preference,
		SSHPublicKey:      kubevirt.LoadSSHPublicKey(),
		StorageClass:      r.StorageClass,
		Ephemeral:         r.Ephemeral,
		TTL:               r.TTL,

		DedicatedCPUs:         placement.DedicatedCPUs,
		IsolateEmulatorThread: placement.IsolateEmulatorThread,
		Tags:                  placement.Tags,
	}
	if placement.DedicatedCPUs {
		if err := kubevirt.CheckDedicatedCPUs(r.Node); err != nil {
			return err
		}
	}
	if err := r.KubevirtCreate(opts); err != nil {
		return err
	}
	// Expose SSH/VNC on the tailnet via the Tailscale operator proxy (no
	// in-guest tailscale needed). Best-effort — the VM is already created.
	if err := kubevirt.ApplyProxy(name, ns, []int{22, 5900}); err != nil {
		fmt.Fprintf(os.Stderr, "warning: tailnet expose failed: %v\n", err)
	}

	if r.LAN || r.NetworkNAD != "" {
		if err := r.attachLANBridge(ns, name); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		}
	}
	if r.LANService {
		if err := kubevirt.ApplyLANService(name, ns, []int{22}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: LAN service not created: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "  LAN:    corral lanservice %s   # check the assigned external IP\n", name)
		}
	}

	if r.Registry != nil {
		if err := r.Registry.SetRef(types.InstanceRef{Backend: "kubevirt", Context: r.createContext(config.KubeContext), Namespace: ns, Name: name}, types.RegistryEntry{
			Backend:   "kubevirt",
			Namespace: ns,
			Password:  kubevirt.LastPassword,
		}); err != nil {
			return fmt.Errorf("saving registry: %w", err)
		}
	}

	fmt.Fprintf(os.Stderr, "VM %q created in ns/%s\n", name, ns)
	fmt.Fprintf(os.Stderr, "  Start:  corral start %s\n", name)
	fmt.Fprintf(os.Stderr, "  SSH:    corral ssh %s\n", name)
	return nil
}

// attachLANBridge resolves which Multus NAD to use (--network-nad, or the
// cluster's only one) and hotplugs a bridge-bound secondary NIC onto the
// just-created VM — see kubevirt.ResolveNAD/AddNIC and issue #82.
func (r request) attachLANBridge(ns, name string) error {
	nad, err := kubevirt.ResolveNAD(r.NetworkNAD, kubevirt.ListNADs())
	if err != nil {
		return fmt.Errorf("LAN bridge not attached: %w", err)
	}
	if err := kubevirt.NewClient(ns).AddNIC(name, nad, r.BridgeIface); err != nil {
		return fmt.Errorf("LAN bridge not attached: %w", err)
	}
	iface := r.BridgeIface
	if iface == "" {
		iface = "net1"
	}
	fmt.Fprintf(os.Stderr, "  LAN:    bridged via %s (guest iface %s)\n", nad, iface)
	return nil
}

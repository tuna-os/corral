package kubevirt

import (
	"fmt"
	"strings"

	"github.com/tuna-os/corral/pkg/windows"
)

// Windows VM support, shared by the corral-windows plugin (CLI) and the web
// server (GUI create flow). A Windows guest needs q35 + UEFI + TPM + Hyper-V
// enlightenments, the installer ISO as a CD-ROM, and the virtio-win driver
// ISO as a second CD-ROM so Setup can load disk/network drivers.

// VirtioWinImage is KubeVirt's containerdisk build of the virtio-win driver
// ISO — digest-pinned (see #66) against supply-chain tampering on the
// mutable :latest tag.
//
// NOT pinned to the :latest tag's own digest: quay.io/kubevirt's :latest
// tag is stale, still pointing at a legacy Docker Schema v1 manifest
// (content-type application/vnd.docker.distribution.manifest.v1+prettyjws)
// that modern containerd (v2.1+) refuses to pull at all — "media type ...
// is no longer supported". Found live: a real Windows VM create got stuck
// in ImagePullBackOff on this exact image. Pinned instead to the latest
// dated build tag (quay.io publishes these daily, in modern OCI image
// index format) as of 2026-07-02 — re-verify periodically since dated
// tags are, deliberately, not moving targets.
const VirtioWinImage = "quay.io/kubevirt/virtio-container-disk:20260702_54ce361f5b@sha256:3925a851dd92aafdd0999c2133ae4aaaed67c20a7c124fc5d454bdab2fa1f13c"

// ExternalISOAnnotation is set on a Windows VM whose installer ISO is a PVC
// the user brought (corral windows create --iso-pvc), with the PVC's name. It
// is what lets a delete tell that PVC from the <name>-iso DataVolume corral
// imports, since the two can share a name. Corral never deletes a PVC named
// here.
const ExternalISOAnnotation = "corral.dev/external-iso-pvc"

// WindowsOptions configures Windows VM generation and creation on KubeVirt.
// One of these is required: ISO (a URL to import via CDI), ISOPVC (an existing PVC name)
// or Import (a finished Windows disk, so there is no Setup: a URL or docker://IMAGE).
type WindowsOptions struct {
	Name        string
	Namespace   string
	ISO         string
	ISOPVC      string
	Import      string
	Disk        string
	Mem         string
	CPU         int
	Unattended  bool
	VirtioImage string
}

// GenerateWindowsVM builds the Windows-tuned VirtualMachine manifest. Boot
// order is disk(1) → installer ISO(2): the empty disk falls through to the ISO
// on first boot, and Windows boots from disk directly once installed.
// When unattended is true, a fourth CD-ROM (the Secret-backed
// autounattend.xml ISO — see autounattend_secret.go) is attached so Windows
// Setup runs with zero interactive prompts.
func GenerateWindowsVM(name, ns, mem string, cpu int, unattended bool) map[string]any {
	return GenerateWindowsVMWithISO(name, ns, mem, cpu, unattended, name+"-iso")
}

// GenerateWindowsVMWithISO is GenerateWindowsVM with the installer ISO read
// from the PVC isoClaim, which is how an ISO that already exists is reused.
func GenerateWindowsVMWithISO(name, ns, mem string, cpu int, unattended bool, isoClaim string) map[string]any {
	return GenerateWindowsVMWithOptions(WindowsOptions{
		Name:       name,
		Namespace:  ns,
		ISOPVC:     isoClaim,
		Mem:        mem,
		CPU:        cpu,
		Unattended: unattended,
	})
}

// GenerateWindowsVMWithOptions builds the Windows-tuned VirtualMachine
// manifest from opts. When opts.VirtioImage is blank, VirtioWinImage is used.
func GenerateWindowsVMWithOptions(opts WindowsOptions) map[string]any {
	name := opts.Name
	ns := opts.Namespace
	mem := opts.Mem
	cpu := opts.CPU
	unattended := opts.Unattended
	isoClaim := opts.ISOPVC
	if isoClaim == "" {
		isoClaim = name + "-iso"
	}
	virtioImage := strings.TrimSpace(opts.VirtioImage)
	if virtioImage == "" {
		virtioImage = VirtioWinImage
	}
	disks := []map[string]any{
		{"name": "rootdisk", "bootOrder": 1, "disk": map[string]any{"bus": "virtio"}},
	}
	volumes := []map[string]any{
		{"name": "rootdisk", "persistentVolumeClaim": map[string]any{"claimName": name + "-disk"}},
	}
	if opts.Import == "" {
		disks = append(disks,
			map[string]any{"name": "windows-iso", "bootOrder": 2, "cdrom": map[string]any{"bus": "sata"}},
			map[string]any{"name": "virtio-drivers", "cdrom": map[string]any{"bus": "sata"}})
		volumes = append(volumes,
			map[string]any{"name": "windows-iso", "persistentVolumeClaim": map[string]any{"claimName": isoClaim}},
			map[string]any{"name": "virtio-drivers", "containerDisk": map[string]any{"image": virtioImage}})
	}
	if unattended {
		disks = append(disks, map[string]any{"name": "autounattend", "cdrom": map[string]any{"bus": "sata"}})
		volumes = append(volumes, map[string]any{"name": "autounattend", "secret": map[string]any{"secretName": AutounattendName(name)}})
	}
	return map[string]any{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachine",
		"metadata": map[string]any{
			"name":      name,
			"namespace": ns,
			"labels":    map[string]any{"corral.dev/os": "windows"},
		},
		"spec": map[string]any{
			"running": false,
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": map[string]any{"kubevirt.io/vm": name},
				},
				"spec": map[string]any{
					"domain": map[string]any{
						"machine": map[string]any{"type": "q35"},
						"firmware": map[string]any{
							"bootloader": map[string]any{
								// secureBoot needs SMM; off keeps it simple and
								// boots every Windows version.
								"efi": map[string]any{"secureBoot": false},
							},
						},
						"features": map[string]any{
							"acpi": map[string]any{},
							"apic": map[string]any{},
							"smm":  map[string]any{"enabled": false},
							// Hyper-V enlightenments: Windows runs poorly without them.
							"hyperv": map[string]any{
								"relaxed": map[string]any{},
								"vapic":   map[string]any{},
								"vpindex": map[string]any{},
								"synic":   map[string]any{},
								"synictimer": map[string]any{
									"direct": map[string]any{},
								},
								"spinlocks":   map[string]any{"spinlocks": 8191},
								"frequencies": map[string]any{},
								"ipi":         map[string]any{},
							},
						},
						"clock": map[string]any{
							"utc": map[string]any{},
							"timer": map[string]any{
								"hpet":   map[string]any{"present": false},
								"pit":    map[string]any{"tickPolicy": "delay"},
								"rtc":    map[string]any{"tickPolicy": "catchup"},
								"hyperv": map[string]any{},
							},
						},
						// Hotplug-ready like Linux VMs, but see windowsCPUSpec.
						"cpu":    windowsCPUSpec(cpu),
						"memory": windowsMemSpec(mem),
						"devices": map[string]any{
							"tpm":   map[string]any{},
							"disks": disks,
							"interfaces": []map[string]any{
								// e1000e works during Setup before virtio NIC
								// drivers are installed.
								{"name": "default", "masquerade": map[string]any{}, "model": "e1000e"},
							},
							"inputs": []map[string]any{
								{"type": "tablet", "bus": "usb", "name": "tablet"},
							},
						},
					},
					"networks": []map[string]any{
						{"name": "default", "pod": map[string]any{}},
					},
					"volumes": volumes,
				},
			},
		},
	}
}

// CreateWindowsVM imports the installer ISO, provisions the boot disk, and
// applies the Windows-tuned VM, then exposes ConsolePorts (SSH/VNC/RDP)
// through the corral tailnet proxy — same as every other creation path.
// disk/mem default to 64Gi/8Gi, cpu to 4.
//
// When unattended is true (the recommended default), also generates a
// random Administrator password meeting Windows' complexity policy,
// applies an autounattend.xml Secret/CD-ROM built from it (see
// autounattend_secret.go), and returns the password — the caller (CLI/web) is
// responsible for surfacing/saving it, the same way cloud-init VM
// passwords are handled. Returns "" when unattended is false, since
// there's then no way for corral to know what account/password ends up
// on the guest — the operator drives Setup manually.
func CreateWindowsVM(name, ns, iso, disk, mem string, cpu int, unattended bool) (password string, err error) {
	return Kube{}.CreateWindowsVM(name, ns, iso, disk, mem, cpu, unattended)
}

// CreateWindowsVM is the context-bound form of the package-level helper.
func (k Kube) CreateWindowsVM(name, ns, iso, disk, mem string, cpu int, unattended bool) (password string, err error) {
	if iso == "" {
		return "", fmt.Errorf("a Windows installer ISO URL is required")
	}
	return k.createWindowsVM(WindowsOptions{
		Name: name, Namespace: ns, ISO: iso, Disk: disk, Mem: mem, CPU: cpu, Unattended: unattended,
	})
}

// CreateWindowsVMFromPVC is CreateWindowsVM for an installer ISO that is
// already in the PVC isoPVC (in ns, for example one uploaded through CDI).
// No ISO DataVolume is created. The VM records the PVC in
// ExternalISOAnnotation, and deleting the VM (PurgeVM) or collecting orphans
// (GC) leaves it alone, even when it is named <name>-iso.
func (k Kube) CreateWindowsVMFromPVC(name, ns, isoPVC, disk, mem string, cpu int, unattended bool) (password string, err error) {
	if isoPVC == "" {
		return "", fmt.Errorf("an existing installer ISO PVC name is required")
	}
	return k.createWindowsVM(WindowsOptions{
		Name: name, Namespace: ns, ISOPVC: isoPVC, Disk: disk, Mem: mem, CPU: cpu, Unattended: unattended,
	})
}

// CreateWindowsVMWithOptions creates a Windows VM with full WindowsOptions
// (including optional custom VirtioImage).
func (k Kube) CreateWindowsVMWithOptions(opts WindowsOptions) (password string, err error) {
	if opts.Import != "" {
		switch {
		case opts.ISO != "" || opts.ISOPVC != "":
			return "", fmt.Errorf("a finished Windows disk and an installer ISO are mutually exclusive")
		case opts.Unattended:
			return "", fmt.Errorf("a finished Windows disk has no Setup to run unattended")
		case opts.VirtioImage != "":
			return "", fmt.Errorf("a finished Windows disk has its virtio drivers already, so it takes no driver image")
		}
		return k.createWindowsVM(opts)
	}
	switch {
	case opts.ISO != "" && opts.ISOPVC != "":
		return "", fmt.Errorf("a Windows installer ISO URL and an existing ISO PVC name are mutually exclusive")
	case opts.ISO == "" && opts.ISOPVC == "":
		return "", fmt.Errorf("a Windows installer ISO URL or an existing ISO PVC name is required")
	}
	return k.createWindowsVM(opts)
}

// createWindowsVM imports opts.ISO into a new <name>-iso DataVolume, or, when
// opts.ISOPVC is set, uses that PVC as it is.
func (k Kube) createWindowsVM(opts WindowsOptions) (password string, err error) {
	name := opts.Name
	ns := opts.Namespace
	if ns == "" {
		ns = DefaultNamespace
	}
	disk := opts.Disk
	if disk == "" {
		disk = "64Gi"
	}
	mem := opts.Mem
	if mem == "" {
		mem = "8Gi"
	}
	cpu := opts.CPU
	if cpu == 0 {
		cpu = 4
	}
	// Checked before anything is applied, so a bad size leaves nothing behind.
	if cpu < 0 {
		return "", fmt.Errorf("invalid cpu %d: must be 1 or more", cpu)
	}
	if _, err := windowsMemMib(mem); err != nil {
		return "", err
	}
	k.EnsureNamespace(ns)
	sc := k.PreferredStorageClass()
	claim := k.storageClaimSpec(sc)

	isoClaim := opts.ISOPVC
	if isoClaim == "" && opts.Import == "" {
		isoClaim = name + "-iso"
		if err := k.Apply(labelForVM(generateDataVolumeForClaim(isoClaim, ns, opts.ISO, DetectISOSize(opts.ISO), sc, claim), name)); err != nil {
			return "", fmt.Errorf("creating ISO DataVolume: %w", err)
		}
	}
	bootDisk := generatePVCForClaim(name+"-disk", ns, disk, sc, claim)
	if opts.Import != "" {
		bootDisk = generateBootDataVolumeForClaim(name+"-disk", ns, opts.Import, disk, sc, claim)
	}
	if err := k.Apply(labelForVM(bootDisk, name)); err != nil {
		return "", fmt.Errorf("creating boot disk: %w", err)
	}
	if opts.Unattended {
		password = windows.RandomPassword()
		xml := windows.AutounattendXML(name, password)
		if err := k.Apply(GenerateAutounattendSecret(name, ns, xml)); err != nil {
			return "", fmt.Errorf("creating autounattend Secret: %w", err)
		}
	}
	vm := GenerateWindowsVMWithOptions(WindowsOptions{
		Name:        name,
		Namespace:   ns,
		ISOPVC:      isoClaim,
		Import:      opts.Import,
		Mem:         mem,
		CPU:         cpu,
		Unattended:  opts.Unattended,
		VirtioImage: opts.VirtioImage,
	})
	if opts.ISOPVC != "" {
		meta := vm["metadata"].(map[string]any)
		meta["annotations"] = map[string]any{ExternalISOAnnotation: opts.ISOPVC}
	}
	if err := k.Apply(vm); err != nil {
		return "", fmt.Errorf("creating VM: %w", err)
	}
	if err := k.ApplyProxy(name, ns, ConsolePorts); err != nil {
		return "", fmt.Errorf("exposing console: %w", err)
	}
	return password, nil
}

func CreateWindowsVMInContext(name, ns, iso, disk, mem string, cpu int, unattended bool, context string) (password string, err error) {
	return InContext(context).CreateWindowsVM(name, ns, iso, disk, mem, cpu, unattended)
}

func CreateWindowsVMFromPVCInContext(name, ns, isoPVC, disk, mem string, cpu int, unattended bool, context string) (password string, err error) {
	return InContext(context).CreateWindowsVMFromPVC(name, ns, isoPVC, disk, mem, cpu, unattended)
}

// CreateWindowsVMWithOptionsInContext creates a Windows VM in the named kubeconfig context.
func CreateWindowsVMWithOptionsInContext(opts WindowsOptions, context string) (password string, err error) {
	return InContext(context).CreateWindowsVMWithOptions(opts)
}

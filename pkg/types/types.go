package types

import (
	"fmt"
	"net/url"
	"strings"
)

// Backend is the seam between corral's two compute backends (qemu, kubevirt):
// the operations both genuinely implement today. It's deliberately smaller
// than either backend's full capability set — kubevirt.Client has migrate/
// snapshot/scale/GPU operations qemu has no counterpart for, and qemu has no
// restart/pause/unpause plumbing kubevirt does. Those stay reachable through
// the concrete types directly; this interface only covers what both sides
// can promise.
type Backend interface {
	ListVMs() ([]VM, error)
	VMExists(name string) bool
	StartVM(name string) error
	StopVM(name string) error
	DeleteVM(name string) error
	VMInfo(name string) ([]byte, error)
	SSH(name, username, identityFile, command string, port int, password string, localForwards []string) error
	Viewer(name string) error
	Logs(name string) error
}

// VM represents a virtual machine from either backend.
type VM struct {
	// ID is the stable, fully-scoped identity used by APIs and selectors. Name
	// remains the human display name and is only accepted as a selector when it
	// resolves to exactly one instance.
	ID      string `json:"id"`
	Name    string `json:"name"`
	Backend string `json:"backend"` // "qemu", "kubevirt", or "incus"
	Status  string `json:"status"`  // "Running", "Stopped", "Starting", "↓ 42.5%"
	Ready   bool   `json:"ready"`
	Running bool   `json:"running"`
	// Context disambiguates instances with the same name across independent
	// universes (an Incus remote or Kubernetes context).
	Context      string               `json:"context,omitempty"`
	Peer         string               `json:"peer,omitempty"`
	Capabilities InstanceCapabilities `json:"capabilities"`
	Endpoints    map[string]string    `json:"endpoints,omitempty"`

	CPU  int    `json:"cpu"`
	Mem  string `json:"mem"`
	Disk string `json:"disk,omitempty"`
	Node string `json:"node,omitempty"`
	VNC  string `json:"vnc,omitempty"` // port or "on"/"off"/"pending"
	IP   string `json:"ip,omitempty"`
	ISO  string `json:"iso,omitempty"` // ISO download progress

	// KubeVirt-specific
	Namespace      string `json:"namespace,omitempty"`
	LiveMigratable bool   `json:"liveMigratable"` // VMI LiveMigratable condition
	AgentConnected bool   `json:"agentConnected"` // qemu-guest-agent reachable
	// IntegratedDisplay says that Corral serves this VM's screen over RDP. VNC
	// does not work for it then.
	IntegratedDisplay bool `json:"integratedDisplay,omitempty"`
	// DirectDisplay says that a local VM's screen is on QEMU's D-Bus display
	// only, for a program on the same computer: it has 3D graphics and no VNC.
	DirectDisplay bool `json:"directDisplay,omitempty"`
	// DisplayFiles says that this display also takes files for the guest.
	DisplayFiles bool `json:"displayFiles,omitempty"`
	// DisplayMonitor says that this display has a second monitor, on
	// /api/rdp/{ns}/{name}?monitor=2.
	DisplayMonitor bool `json:"displayMonitor,omitempty"`
	// DisplayFolder says that who opens the console can share a folder.
	DisplayFolder bool `json:"displayFolder,omitempty"`
	// RulesOff is what the desktop pool of the VM turns off: clipboard, files,
	// folders, usb, printers. Pool and PoolRules are the labels behind it.
	RulesOff   []string `json:"rulesOff,omitempty"`
	Pool       string   `json:"-"`
	PoolRules  string   `json:"-"`
	IsTemplate bool     `json:"isTemplate"`     // labeled corral.dev/template=true
	Bootc      bool     `json:"bootc"`          // kernel-boot VM (built by the bootc plugin)
	Tags       []string `json:"tags,omitempty"` // from corral.dev/tag.<name>=true labels
	// TagValues is every corral.dev/tag.<key> label, key to value: the
	// key=value tags `corral create --tag` writes, plus the =true ones above.
	TagValues map[string]string `json:"tagValues,omitempty"`

	// Ephemeral GC (see pkg/kubevirt/gc.go): labeled corral.dev/ephemeral=true
	// at create time with a TTL. `corral gc` stops (not deletes) the VM once
	// ExpiresAt passes — PVCs and disk state survive a stop — and only
	// deletes it outright after it's sat stopped past the grace period.
	Ephemeral bool   `json:"ephemeral,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"` // RFC3339; when running past this, gc stops it
	StoppedAt string `json:"stoppedAt,omitempty"` // RFC3339; when gc stopped it (unset if user-stopped)
}

// VMDetails is one VM's placement and hardware as `corral info --json`
// prints it: the facts a script would otherwise scrape from the backend's own
// objects. A field the backend cannot report stays zero.
type VMDetails struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
	Context   string `json:"context,omitempty"`
	Backend   string `json:"backend"`
	Status    string `json:"status"` // the backend's own state, e.g. Running, Stopped
	Ready     bool   `json:"ready"`
	// Node is where the VM runs; while it is stopped, the node it is pinned to.
	Node     string     `json:"node,omitempty"`
	CPU      VMCPU      `json:"cpu"`
	Memory   string     `json:"memory,omitempty"`
	Disks    []VMDisk   `json:"disks,omitempty"`
	Inputs   []VMInput  `json:"inputs,omitempty"`
	Firmware VMFirmware `json:"firmware"`
	IPs      []string   `json:"ips,omitempty"`
	// TagValues is every corral.dev/tag.<key> label, as in types.VM.
	TagValues map[string]string `json:"tagValues,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
	// Image is the bootc image the VM was built from, when recorded.
	Image string `json:"image,omitempty"`
}

// VMCPU is a VM's vCPU topology and placement.
type VMCPU struct {
	VCPUs                 int    `json:"vcpus"`
	Sockets               int    `json:"sockets"`
	Cores                 int    `json:"cores"`
	Threads               int    `json:"threads"`
	Model                 string `json:"model,omitempty"`
	DedicatedCPUPlacement bool   `json:"dedicatedCpuPlacement"`
	IsolateEmulatorThread bool   `json:"isolateEmulatorThread"`
}

// VMDisk is one disk attached to a VM and what backs it.
type VMDisk struct {
	Name   string `json:"name"`
	Type   string `json:"type"` // disk, cdrom, lun
	Bus    string `json:"bus,omitempty"`
	Source string `json:"source,omitempty"` // persistentVolumeClaim, dataVolume, containerDisk, cloudInitNoCloud, ...
	Claim  string `json:"claim,omitempty"`  // PVC or DataVolume name
	Image  string `json:"image,omitempty"`  // containerDisk image
	Size   string `json:"size,omitempty"`   // PVC capacity, when known
}

// VMInput is one input device: a tablet on usb gives absolute pointing.
type VMInput struct {
	Name string `json:"name,omitempty"`
	Type string `json:"type"`
	Bus  string `json:"bus,omitempty"`
}

// VMFirmware is how the VM boots.
type VMFirmware struct {
	Type       string `json:"type"` // uefi, bios, kernelBoot
	SecureBoot bool   `json:"secureBoot"`
	Machine    string `json:"machine,omitempty"`
}

// InstanceRef identifies one instance without relying on globally unique
// names. Context is a kubeconfig context, Incus remote, or libvirt URI.
type InstanceRef struct {
	Peer      string `json:"peer,omitempty"`
	Backend   string `json:"backend"`
	Context   string `json:"context,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func (r InstanceRef) Validate() error {
	if strings.TrimSpace(r.Backend) == "" || strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("instance backend and name are required")
	}
	return nil
}

// String is a reversible, URL-safe selector suitable for CLI arguments and
// API payloads: backend/context/namespace/name, optionally prefixed by peer.
func (r InstanceRef) String() string {
	parts := []string{r.Backend, r.Context, r.Namespace, r.Name}
	if r.Peer != "" {
		parts = append([]string{"peer", r.Peer}, parts...)
	}
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func ParseInstanceRef(s string) (InstanceRef, error) {
	raw := strings.Split(s, "/")
	for i := range raw {
		part, err := url.PathUnescape(raw[i])
		if err != nil {
			return InstanceRef{}, fmt.Errorf("invalid instance selector %q: %w", s, err)
		}
		raw[i] = part
	}
	var r InstanceRef
	if len(raw) == 6 && raw[0] == "peer" {
		r.Peer, raw = raw[1], raw[2:]
	}
	if len(raw) != 4 {
		return InstanceRef{}, fmt.Errorf("invalid instance selector %q (want backend/context/namespace/name)", s)
	}
	r.Backend, r.Context, r.Namespace, r.Name = raw[0], raw[1], raw[2], raw[3]
	return r, r.Validate()
}

func (v VM) Ref() InstanceRef {
	return InstanceRef{Peer: v.Peer, Backend: v.Backend, Context: v.Context, Namespace: v.Namespace, Name: v.Name}
}

func (v *VM) SetIdentity() {
	if v.ID == "" {
		v.ID = v.Ref().String()
	}
	if v.Capabilities == (InstanceCapabilities{}) {
		v.Capabilities = CapabilitiesForBackend(v.Backend)
	}
}

// InstanceCapabilities prevents clients from guessing supported operations
// from namespace strings. Remote peers may further restrict this set.
type InstanceCapabilities struct {
	Start     bool `json:"start"`
	Stop      bool `json:"stop"`
	Delete    bool `json:"delete"`
	SSH       bool `json:"ssh"`
	TTY       bool `json:"tty"`
	VNC       bool `json:"vnc"`
	RDP       bool `json:"rdp"`
	Metrics   bool `json:"metrics"`
	Snapshots bool `json:"snapshots"`
	Migrate   bool `json:"migrate"`
	Volumes   bool `json:"volumes"`
	GPU       bool `json:"gpu"`
}

func CapabilitiesForBackend(backend string) InstanceCapabilities {
	switch backend {
	case "kubevirt":
		return InstanceCapabilities{Start: true, Stop: true, Delete: true, SSH: true, TTY: true, VNC: true, RDP: true, Metrics: true, Snapshots: true, Migrate: true, Volumes: true, GPU: true}
	case "qemu":
		// Snapshots: qcow2 internal snapshots via qemu-img. Only while the VM
		// is stopped and only on a qcow2 disk — the adapter refuses the rest
		// with a reason, which is a better experience than a hidden tab.
		// TTY: the serial port. qemu.List says which VMs have one.
		return InstanceCapabilities{Start: true, Stop: true, Delete: true, SSH: true, TTY: true, VNC: true,
			Metrics: true, Snapshots: true}
	case "incus":
		return InstanceCapabilities{Start: true, Stop: true, Delete: true, SSH: true, TTY: true,
			Metrics: true, Snapshots: true}
	case "libvirt":
		return InstanceCapabilities{Start: true, Stop: true, Delete: true, VNC: true,
			Metrics: true, Snapshots: true}
	case "proxmox":
		// Consoles are declared off deliberately: PVE serves them over its own
		// websocket and pkg/proxmoxbe can mint the tickets, but no bridge is
		// wired yet — advertising a console nothing can open is the exact
		// failure the parity conformance tests exist to catch.
		return InstanceCapabilities{Start: true, Stop: true, Delete: true, SSH: true,
			Metrics: true, Snapshots: true, Migrate: true, Volumes: true, GPU: true}
	case "virtualbox":
		// Power, reset, pause, clone, offline scale, SSH, and snapshots are
		// wired through the backend contracts; everything else stays off until
		// an adapter implements it — the parity conformance tests enforce this
		// agreement with the matrix.
		return InstanceCapabilities{Start: true, Stop: true, Delete: true, SSH: true, Snapshots: true}
	case "vsphere":
		// Power, reset, suspend, scale, migrate, clone, template mark, and
		// snapshots are wired through the backend contracts; everything else
		// stays off until an adapter implements it — the parity conformance
		// tests enforce this agreement with the matrix.
		return InstanceCapabilities{Start: true, Stop: true, Delete: true,
			Snapshots: true, Migrate: true}
	case "xen":
		// Power, reboot, suspend, migrate, clone, and snapshots are wired
		// through the backend contracts; everything else stays off until an
		// adapter implements it — the parity conformance tests enforce this
		// agreement with the matrix.
		return InstanceCapabilities{Start: true, Stop: true, Delete: true,
			Snapshots: true, Migrate: true}
	case "nutanix":
		// Power, reboot, migrate, clone, and snapshots are wired through
		// the backend contracts; consoles stay off because Corral wires no
		// viewer to the token endpoint, and everything else stays off
		// until an adapter implements it — the parity conformance tests
		// enforce this agreement with the matrix.
		return InstanceCapabilities{Start: true, Stop: true, Delete: true,
			Snapshots: true, Migrate: true}
	case "talos":
		// The inventory narrows TTY and VNC per VM: Talos attaches a console
		// only when the VM's document enables it.
		return InstanceCapabilities{Start: true, Stop: true, Delete: true, TTY: true, VNC: true}
	default:
		return InstanceCapabilities{}
	}
}

// Capabilities reports what optional operations the cluster supports, so the
// UI can enable/disable controls instead of failing on click.
type Capabilities struct {
	StorageClass string `json:"storageClass"` // preferred SC for new disks ("" = cluster default)
	CanExpand    bool   `json:"canExpand"`    // default SC has allowVolumeExpansion
	CanSnapshot  bool   `json:"canSnapshot"`  // a VolumeSnapshotClass exists
}

// RegistryEntry persists backend choice per VM.
type RegistryEntry struct {
	Backend   string `json:"backend"`
	Context   string `json:"context,omitempty"`
	Peer      string `json:"peer,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Password  string `json:"password,omitempty"`
	Username  string `json:"username,omitempty"` // remembered from the last explicit `corral ssh -u`
}

// GuestArch identifies a guest instruction set, independently of the host binary.
type GuestArch string

const (
	ArchAMD64 GuestArch = "amd64"
	ArchARM64 GuestArch = "arm64"
)

// Validate permits the empty value so existing callers retain the host default.
func (arch GuestArch) Validate() error {
	switch arch {
	case "", ArchAMD64, ArchARM64:
		return nil
	default:
		return fmt.Errorf("unsupported guest architecture %q: use amd64 or arm64", arch)
	}
}

// CreateOpts holds all VM creation options.
type CreateOpts struct {
	Name              string
	Backend           string    // "qemu" or "kubevirt"
	Arch              GuestArch // local QEMU guest architecture; "" uses the host architecture
	Loopback          bool      // bind local QEMU VNC/SSH only to 127.0.0.1, never the tailnet
	Mem               string
	CPU               int
	Disk              string
	ISO               string
	QCOW              string
	Force             bool
	ContainerDisk     string
	ImportURL         string // qcow2/raw disk image URL → CDI import as the boot disk
	PVC               string
	Namespace         string
	Node              string
	CloudInitPassword string
	CloudInitExtra    string
	SSHPublicKey      string
	InstanceType      string // KubeVirt cluster instancetype (sets CPU/mem); overrides CPU/Mem
	Preference        string // KubeVirt cluster preference (devices/firmware defaults)
	StorageClass      string // overrides PreferredStorageClass() for this VM's disks; "" = default
	Ephemeral         bool   // labels the VM for `corral gc` (see pkg/kubevirt/gc.go)
	TTL               string // duration string (e.g. "4h"); with Ephemeral, sets corral.dev/expires-at
	// DedicatedCPUs pins each vCPU to a dedicated host CPU (KubeVirt
	// dedicatedCpuPlacement); IsolateEmulatorThread adds one more for the
	// emulator thread. Tags become corral.dev/tag.<key>=<value> labels.
	DedicatedCPUs         bool
	IsolateEmulatorThread bool
	Tags                  map[string]string
	// ExistingDisk means the VM dir already holds a prepared disk.qcow2 (e.g.
	// a bootc-built disk) — Create must boot it as-is, never recreate it.
	ExistingDisk bool
	// UEFI asks for an EFI boot path. A guest installed under UEFI that boots
	// on a BIOS machine shows a blank screen and nothing else, so a backend
	// that cannot express this must refuse rather than create something that
	// looks fine until it is started (ADR-0010).
	UEFI bool
	// SecureBoot boots a local QEMU amd64 guest under UEFI firmware that
	// verifies signatures against the keys enrolled in its variables. It needs
	// UEFI. A backend that cannot express it must refuse it.
	SecureBoot bool
	// Vsock enables AF_VSOCK on the guest via vhost-vsock-pci. When true the
	// guest gets an additional SSH transport that does not depend on TCP
	// hostfwd or on sshd being enabled on the host network — it is the
	// fallback systemd-ssh-generator's AF_VSOCK listener exists for (tunaOS
	// live ISO / published-media mode), authenticated by a per-VM keypair
	// delivered via SMBIOS credentials. Matches tuna-os/tunaos
	// scripts/iso-e2e.sh setup_vsock().
	Vsock bool
	// VsockCID is the guest CID for AF_VSOCK (3..0xFFFFFFFF, 0 = auto-derive
	// from VM name hash). 0-2 are reserved (hypervisor/loopback/host).
	VsockCID uint32
	// TPM enables an emulated TPM 2.0 (swtpm + tpm-crb). Required for LUKS
	// tpm2-luks enrollment and measured-boot paths that OVMF/AAVMF measures
	// into — the emulated device tuna-os/tunaos luks-e2e.sh drives via
	// start_swtpm(). When true QEMU is wired with -tpmdev emulator via a
	// per-VM swtpm socket; the swtpm daemon is managed alongside the VM
	// lifecycle.
	TPM bool
}

// PortMap maps protocol names to port numbers.
var PortMap = map[string]int{
	"ssh":   22,
	"rdp":   3389,
	"vnc":   5900,
	"http":  80,
	"https": 443,
}

// DefaultPorts are the ports offered in the edit menu.
var DefaultPorts = []int{22, 3389, 5900, 80, 443}

// PeerProtocol is the version of the Corral-to-Corral federation protocol this
// build speaks. `corral web` advertises it on /api/v1/meta and `corral doctor`
// compares a peer's against it, so it lives here rather than being written out
// in both places — a peer diagnosed as compatible has to be one the aggregator
// will actually federate with.
const PeerProtocol = 1

package talos

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/tuna-os/corral/pkg/types"
)

// spec is the part of a VirtualMachineSpec that Corral reads. The resource
// also carries the cloud-init seed, which is left out on purpose: whatever is
// not decoded here cannot leak into `corral info`.
type spec struct {
	PowerState string `json:"powerState"`
	CPU        struct {
		Count    int `json:"count"`
		Topology *struct {
			Sockets int `json:"sockets"`
			Cores   int `json:"cores"`
			Threads int `json:"threads"`
		} `json:"topology"`
	} `json:"cpu"`
	Memory struct {
		Size uint64 `json:"size"`
	} `json:"memory"`
	Firmware struct {
		Type       string `json:"type"`
		SecureBoot bool   `json:"secureBoot"`
	} `json:"firmware"`
	Console struct {
		Serial bool `json:"serial"`
		VNC    bool `json:"vnc"`
	} `json:"console"`
	Disks []struct {
		Name string `json:"name"`
		Pool string `json:"pool"`
		Size uint64 `json:"size"`
		Bus  string `json:"bus"`
		Type string `json:"type"`
	} `json:"disks"`
	Interfaces []struct {
		Name       string `json:"name"`
		Link       string `json:"link"`
		Attachment string `json:"attachment"`
	} `json:"interfaces"`
}

type status struct {
	PowerState     string   `json:"powerState"`
	Stage          string   `json:"stage"`
	Error          string   `json:"error"`
	Addresses      []string `json:"addresses"`
	RestartPending bool     `json:"restartPending"`
}

func (c Client) specs() (map[string]spec, error) { return get[spec](c, "virtualmachinespecs") }
func (c Client) statuses() (map[string]status, error) {
	return get[status](c, "virtualmachinestatuses")
}

// lookup returns one VM, or an error that names it.
func (c Client) lookup(name string) (spec, status, error) {
	if err := validName(name); err != nil {
		return spec{}, status{}, err
	}
	specs, err := c.specs()
	if err != nil {
		return spec{}, status{}, err
	}
	found, ok := specs[name]
	if !ok {
		return spec{}, status{}, fmt.Errorf("talos: no VM %q on %s", name, c.Node)
	}
	statuses, err := c.statuses()
	if err != nil {
		return spec{}, status{}, err
	}
	return found, statuses[name], nil
}

// List returns every VM the host's machine configuration declares, including
// the ones Corral did not create.
func (c Client) List() ([]types.VM, error) {
	specs, err := c.specs()
	if err != nil {
		return nil, fmt.Errorf("talos list: %w", err)
	}
	statuses, err := c.statuses()
	if err != nil {
		return nil, fmt.Errorf("talos list: %w", err)
	}
	vms := make([]types.VM, 0, len(specs))
	for name, vm := range specs {
		vms = append(vms, c.vm(name, vm, statuses[name]))
	}
	sort.Slice(vms, func(i, j int) bool { return vms[i].Name < vms[j].Name })
	return vms, nil
}

func (c Client) vm(name string, s spec, st status) types.VM {
	running := st.PowerState == "running"
	vm := types.VM{
		Name: name, Backend: "talos", Namespace: Namespace, Context: c.Node, Node: c.Node,
		Status: displayStatus(st), Running: running, Ready: running && st.Stage == "ready",
		CPU: s.CPU.Count, Mem: size(s.Memory.Size), IP: address(st.Addresses),
		AgentConnected: len(st.Addresses) > 0,
	}
	for _, disk := range s.Disks {
		if disk.Type != "cdrom" {
			vm.Disk = size(disk.Size)
			break
		}
	}
	vm.Capabilities = types.CapabilitiesForBackend("talos")
	// Talos attaches a console only when the document asks for it, and the
	// document of a VM from elsewhere often does not.
	vm.Capabilities.TTY = s.Console.Serial
	vm.Capabilities.VNC = s.Console.VNC
	vm.SetIdentity()
	return vm
}

// displayStatus folds Talos's power state and stage into one word. The stage
// is "pending" while the host still works towards the wanted state, so a VM
// that is not running yet is not simply stopped.
func displayStatus(st status) string {
	switch {
	case st.Stage == "error":
		return "Error"
	case st.PowerState == "running":
		return "Running"
	case st.PowerState == "stopped" && st.Stage != "pending":
		return "Stopped"
	}
	return "Pending"
}

// address picks the guest's address from the CIDRs its agent reports: the
// first IPv4 that another host can use, else the first such IPv6.
func address(cidrs []string) string {
	v6 := ""
	for _, cidr := range cidrs {
		prefix, err := netip.ParsePrefix(cidr)
		if err != nil {
			continue
		}
		ip := prefix.Addr()
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		if ip.Is4() {
			return ip.String()
		}
		if v6 == "" {
			v6 = ip.String()
		}
	}
	return v6
}

// Address returns the guest's address, which only its agent can report.
func (c Client) Address(name string) (string, error) {
	_, st, err := c.lookup(name)
	if err != nil {
		return "", err
	}
	if ip := address(st.Addresses); ip != "" {
		return ip, nil
	}
	return "", fmt.Errorf("talos: %q reports no address; the guest must run qemu-guest-agent, and its document must enable guest.agent", name)
}

// Info describes one VM as JSON, without its cloud-init seed.
func (c Client) Info(name string) ([]byte, error) {
	s, st, err := c.lookup(name)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(struct {
		Name   string `json:"name"`
		Node   string `json:"node"`
		Spec   spec   `json:"spec"`
		Status status `json:"status"`
	}{name, c.Node, s, st}, "", "  ")
}

// Details is Info in the shape `corral info --json` prints.
func (c Client) Details(name string) (types.VMDetails, error) {
	s, st, err := c.lookup(name)
	if err != nil {
		return types.VMDetails{}, err
	}
	vm := c.vm(name, s, st)
	details := types.VMDetails{
		Name: name, Namespace: Namespace, Context: c.Node, Backend: "talos",
		Status: vm.Status, Ready: vm.Ready, Node: c.Node,
		CPU: types.VMCPU{VCPUs: s.CPU.Count}, Memory: vm.Mem,
	}
	if t := s.CPU.Topology; t != nil {
		details.CPU.Sockets, details.CPU.Cores, details.CPU.Threads = t.Sockets, t.Cores, t.Threads
	}
	for _, disk := range s.Disks {
		kind := disk.Type
		if kind == "" {
			kind = "disk"
		}
		details.Disks = append(details.Disks, types.VMDisk{
			Name: disk.Name, Type: kind, Bus: disk.Bus, Source: "storagePool/" + disk.Pool, Size: size(disk.Size),
		})
	}
	return details, nil
}

// UEFI reports whether the guest boots EFI firmware.
func (c Client) UEFI(name string) (bool, error) {
	s, _, err := c.lookup(name)
	return strings.EqualFold(s.Firmware.Type, "uefi"), err
}

func size(b uint64) string {
	switch {
	case b == 0:
		return ""
	case b%(1<<30) == 0:
		return fmt.Sprintf("%dGi", b>>30)
	case b >= 10<<30:
		return fmt.Sprintf("%.1fGi", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%dMi", b>>20)
}

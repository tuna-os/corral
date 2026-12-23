package talos

import (
	"fmt"
	"sort"
	"strings"
)

// Finding is one thing Corral needs from a host, and whether it is there.
type Finding struct {
	Name     string
	OK       bool
	Optional bool // only create needs it
	Detail   string
}

// Probe checks a host with reads only. The first finding is whether the host
// answers the hypervisor API; when it does not, there are no others.
func (c Client) Probe() []Finding {
	if _, err := c.specs(); err != nil {
		return []Finding{{Name: "Talos hypervisor reachable", Detail: err.Error() +
			"; verify the node address, the talosconfig (role os:admin), and that the host runs Talos 1.15 or later"}}
	}
	return []Finding{
		{Name: "Talos hypervisor reachable", OK: true, Detail: "the hypervisor API answers on " + c.Node},
		c.probeServices(),
		c.probeReady("Talos storage pool", "storagepoolstatuses", "StoragePoolConfig", c.Options.Pool, "pool"),
		c.probeReady("Talos content library", "contentlibrarystatuses", "ContentLibraryConfig", c.Options.Library, "library"),
		c.probeLink(),
	}
}

// probeServices looks for the libvirtd system extension, which runs the VMs.
func (c Client) probeServices() Finding {
	f := Finding{Name: "Talos libvirtd extension"}
	services, err := get[struct {
		Running bool `json:"running"`
	}](c, "services")
	if err != nil {
		f.Detail = err.Error()
		return f
	}
	var down []string
	for _, id := range []string{"ext-virtqemud", "ext-virtstoraged"} {
		if !services[id].Running {
			down = append(down, id)
		}
	}
	if len(down) > 0 {
		f.Detail = strings.Join(down, " and ") + " not running; install the libvirtd system extension in the host's image"
		return f
	}
	f.OK, f.Detail = true, "the QEMU and storage services run"
	return f
}

func (c Client) probeReady(name, kind, document, configured, key string) Finding {
	f := Finding{Name: name, Optional: true}
	found, err := get[struct {
		Phase string `json:"phase"`
		Error string `json:"error"`
	}](c, kind)
	if err != nil {
		f.Detail = err.Error()
		return f
	}
	names := make([]string, 0, len(found))
	for id := range found {
		names = append(names, id)
	}
	sort.Strings(names)
	chosen := configured
	switch {
	case len(names) == 0:
		f.Detail = "none declared; add a " + document + " to the host's machine configuration to create VMs"
		return f
	case chosen == "" && len(names) > 1:
		f.Detail = fmt.Sprintf("more than one (%s); set talos.%s in config.yaml", strings.Join(names, ", "), key)
		return f
	case chosen == "":
		chosen = names[0]
	}
	status, ok := found[chosen]
	switch {
	case !ok:
		f.Detail = fmt.Sprintf("%s is not on this host (have: %s)", chosen, strings.Join(names, ", "))
	case status.Phase != "ready":
		f.Detail = strings.TrimSuffix(fmt.Sprintf("%s is %s: %s", chosen, status.Phase, status.Error), ": ")
	default:
		f.OK, f.Detail = true, chosen+" is ready"
	}
	return f
}

func (c Client) probeLink() Finding {
	f := Finding{Name: "Talos guest network", Optional: true, OK: c.Options.Link != "", Detail: "new guests attach to " + c.Options.Link}
	if !f.OK {
		f.Detail = "set talos.link in config.yaml to the host link for new guests, or \"none\""
	}
	return f
}

package plugin

import (
	"fmt"
	"slices"
)

// firstParty names the plugins of the built-in marketplace and the backends
// each one works on. It is compiled in so that a mistyped command is refused
// at once, with no marketplace request. A test compares it with
// marketplace/index.json.
var firstParty = map[string][]string{
	"auth":      {"all"},
	"backup":    {"kubevirt"},
	"bootc":     {"kubevirt"},
	"gpu":       {"kubevirt"},
	"proxmox":   {"kubevirt"},
	"schedule":  {"kubevirt"},
	"snapsched": {"kubevirt"},
	"sunshine":  {"all"},
	"vdi":       {"kubevirt"},
	"windows":   {"kubevirt"},
}

// Fetchable reports whether name is a first-party plugin that is not
// installed, so Corral can offer to fetch it when a command needs it.
func Fetchable(name string) bool {
	_, ok := firstParty[name]
	return ok && !IsInstalled(name)
}

// ForBackend lists the first-party plugins made for a backend, sorted.
// Plugins that work on every backend say nothing about this one.
func ForBackend(backend string) []string {
	var names []string
	for name, backends := range firstParty {
		if slices.Contains(backends, backend) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// FindFirstParty reads a plugin's entry from the built-in marketplace. It reads
// no other source, so a custom marketplace cannot supply a plugin that Corral
// fetches by itself.
func FindFirstParty(name string) (*Entry, error) {
	idx, err := fetchSource(Source{Name: "corral", URL: DefaultMarketplaceURL, Enabled: true})
	if err != nil {
		return nil, fmt.Errorf("reading the built-in marketplace: %w", err)
	}
	e := idx.Find(name)
	if e == nil {
		return nil, fmt.Errorf("%w: %q", ErrPluginNotFound, name)
	}
	if e.Signer == nil || *e.Signer != FirstPartySigner || e.Unverified {
		return nil, fmt.Errorf("plugin %q is not held to the first-party signature", name)
	}
	return e, nil
}

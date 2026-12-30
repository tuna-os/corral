package kubevirt

import (
	"fmt"
	"math/big"
	"regexp"
)

// windowsCPUSpec differs from the Linux cpuSpec: the vCPUs are cores, not
// sockets, because Windows 10/11 use at most 2 CPU sockets (Home 1) and would
// leave the rest idle. maxSockets 2 keeps one hotplug step for the editions
// that can take it.
func windowsCPUSpec(cpu int) map[string]any {
	return map[string]any{
		"sockets":    1,
		"cores":      max(cpu, 1),
		"threads":    1,
		"maxSockets": 2,
		"model":      "host-passthrough",
	}
}

// quantityRe is a positive Kubernetes quantity. The exponent is kept short so
// that parsing one stays cheap.
var quantityRe = regexp.MustCompile(`^\+?([0-9]+(?:\.[0-9]*)?|\.[0-9]+)([KMGTPE]i|[kMGTPE]|[eE]\+?[0-9]{1,2})?$`)

var quantityUnits = map[string]int64{
	"":  1,
	"k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15, "E": 1e18,
	"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
}

// KubeVirt rejects a VM with maxGuest unless guest is at least 1Gi and a
// multiple of 2Mi.
const minHotplugMib = 1024

func canHotplug(mib int) bool { return mib >= minHotplugMib && mib%2 == 0 }

// hotplugMib rounds mib up to a multiple of 2 and refuses less than 1Gi.
func hotplugMib(mem string, mib int) (int, error) {
	mib += mib % 2
	if mib < minHotplugMib {
		return 0, fmt.Errorf("invalid memory %q: a Windows VM needs at least 1Gi", mem)
	}
	return mib, nil
}

// windowsMemMib converts a Windows VM's memory quantity to MiB, as hotplugMib
// allows it. Unlike parseMem it reads the quantity as Kubernetes does (G is decimal, a
// bare number is bytes), and it rejects what it cannot read.
func windowsMemMib(mem string) (int, error) {
	invalid := fmt.Errorf("invalid memory %q: use a size such as 8Gi", mem)
	m := quantityRe.FindStringSubmatch(mem)
	if m == nil {
		return 0, invalid
	}
	number, unit := m[1], m[2]
	if len(unit) > 1 && (unit[0] == 'e' || unit[0] == 'E') && unit != "Ei" {
		number, unit = number+unit, ""
	}
	bytes, ok := new(big.Rat).SetString(number)
	if !ok {
		return 0, invalid
	}
	bytes.Mul(bytes, new(big.Rat).SetInt64(quantityUnits[unit]))
	mib := bytes.Quo(bytes, big.NewRat(1<<20, 1))
	// Over 1<<40 Mi would overflow maxGuest.
	if mib.Cmp(big.NewRat(1<<40, 1)) > 0 {
		return 0, invalid
	}
	up := new(big.Int).Add(mib.Num(), new(big.Int).Sub(mib.Denom(), big.NewInt(1)))
	return hotplugMib(mem, int(up.Quo(up, mib.Denom()).Int64()))
}

// windowsMemSpec is memSpec for a quantity string. One that windowsMemMib
// refuses is passed on as it is, without maxGuest, for the API server to judge.
func windowsMemSpec(mem string) map[string]any {
	mib, err := windowsMemMib(mem)
	if err != nil {
		return map[string]any{"guest": mem}
	}
	return memSpec(mib)
}

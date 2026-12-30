// Package vdi implements Phase 1 of RFC-0001 (docs/rfc/0001-vdi-plugin.md):
// static desktop pools with manual assignment, built entirely on existing
// Corral primitives — kubevirt.Client.Clone stamps out pool members from an
// already-built "golden" VM (built the normal way, via corral bootc /
// corral-windows / corral create), and assignment is a pair of labels on
// the VM object, not a new CRD or storage system. See the RFC's "Phase 1"
// section for why: proving pool creation + connect-routing works is the
// goal here, not building a broker.
package vdi

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/shell"
)

const (
	labelPool = "corral.dev/vdi-pool"
	// labelAssignedTo is a label-safe rendering of the claim holder, for
	// `kubectl get -l` views. annoAssignedTo holds the exact identity:
	// identities such as e-mail addresses are not valid label values.
	// Both are presentation state; the Lease is authoritative.
	labelAssignedTo = "corral.dev/vdi-assigned-to"
	annoAssignedTo  = "corral.dev/vdi-assigned-to"
	annoClaimedAt   = "corral.dev/vdi-claimed-at"
	// neverClaimed is what annoClaimedAt says from the moment a persistent
	// member is made until its first claim. Every Corral writes a time there
	// in a claim and removes it in a release, so the value is true also when
	// an older one gave the desktop out. No value means that nobody knows.
	neverClaimed = "never"
	// labelMode marks the members of an ephemeral pool; annoGolden names
	// the VM they are recreated from.
	labelMode  = "corral.dev/vdi-mode"
	annoGolden = "corral.dev/vdi-golden"
	// annoWipe is on the claim of a persistent member that a release makes again.
	annoWipe      = "corral.dev/vdi-wipe"
	leasePrefix   = "corral-vdi-"
	claimDuration = time.Hour
)

// ErrPoolNotFound is returned for a pool that has no definition or members.
var ErrPoolNotFound = errors.New("pool not found")

// ErrPoolExhausted is returned when a claim finds no free member.
var ErrPoolExhausted = errors.New("pool has no free members")

// StartError reports a claim that succeeded on a member that then failed
// to start. The claim is still held; starting the member again is safe.
type StartError struct {
	Member string
	Err    error
}

func (e *StartError) Error() string {
	return fmt.Sprintf("claimed %s but failed to start it (the claim is kept; retry the start): %v", e.Member, e.Err)
}

func (e *StartError) Unwrap() error { return e.Err }

// The clone timeouts are vars (not consts) so tests can shrink them.
var (
	// poolCloneTimeout is long because some storage copies the whole disk, and
	// for a disk of 10 GB that alone can take longer than two minutes.
	poolCloneTimeout = 30 * time.Minute
	// cloneWaitTimeout is for a release, which has one of the few jobs of the
	// broker. See releaseJobLimit too.
	cloneWaitTimeout  = 2 * time.Minute
	clonePollInterval = time.Second
)

var runner shell.Runner = shell.Real{}

// SetRunner overrides the command runner (for unit tests). Also rewires
// pkg/kubevirt's runner seams — pool operations drive VM lifecycle through
// kubevirt.Client (default runner) and kubevirt.Clone (separate apply
// runner) — so tests only need to call this one seam.
func SetRunner(r shell.Runner) {
	runner = r
	kubevirt.SetDefaultRunner(r)
	kubevirt.SetApplyRunner(r)
}

// run returns the message of a failed command in the error too: the error of
// a real command is only its exit status, and callers ask for "not found".
func run(name string, args ...string) ([]byte, error) {
	out, err := runner.Run(name, args...)
	return out, withOutput(out, err)
}

func withOutput(out []byte, err error) error {
	if msg := strings.TrimSpace(string(out)); err != nil && msg != "" {
		return fmt.Errorf("%w: %s", err, msg)
	}
	return err
}

// CreateOpts describes a new pool.
type CreateOpts struct {
	Name      string // pool name; members are named "<name>-1".."<name>-N"
	Namespace string
	From      string // name of an existing, already-built "golden" VM to clone
	Size      int
	// Ephemeral pools recreate a member from From after each claim, so
	// the next user gets a fresh desktop. Persistent members (the default)
	// keep their disks across claims.
	Ephemeral bool
	// Home gives each person a home disk that survives the desktop. Nil: none.
	Home *HomeSettings
	// Accounts makes each desktop sign its person in by itself, with an
	// account of their own (RFC-0006). It needs Ephemeral.
	Accounts bool
	// Allow says who may use the pool. Nil: everybody who signs in.
	Allow AllowList
}

// Member is one desktop in a pool.
type Member struct {
	Name       string `json:"name"`
	AssignedTo string `json:"assignedTo,omitempty"` // "" = free
	ClaimedAt  string `json:"claimedAt,omitempty"`  // RFC3339, empty if free
	Running    bool   `json:"running"`
}

// Pool groups a set of Members under one pool label.
type Pool struct {
	Name      string   `json:"name"`
	Namespace string   `json:"namespace"`
	Members   []Member `json:"members"`
}

func memberName(pool string, i int) string { return fmt.Sprintf("%s-%d", pool, i) }

// DeviceType characterizes whether a resource is exclusive passthrough or mediated/vGPU.
type DeviceType string

const (
	DeviceTypePCIHostDevice    DeviceType = "exclusive PCI passthrough"
	DeviceTypeMediatedDevice   DeviceType = "mediated device (vGPU)"
	DeviceTypeExternalProvider DeviceType = "external provider device (vGPU/SR-IOV)"
	DeviceTypeUnknown          DeviceType = "host device"
)

// DeviceRequest holds information about a GPU/host-device requested by a VM.
type DeviceRequest struct {
	ResourceName string     `json:"resourceName"`
	Count        int        `json:"count"`
	Type         DeviceType `json:"type"`
}

// DeviceCapacityReport summarizes resource availability across cluster nodes.
type DeviceCapacityReport struct {
	ResourceName      string         `json:"resourceName"`
	Type              DeviceType     `json:"type"`
	ReplicasRequested int            `json:"replicasRequested"`
	PerVMCount        int            `json:"perVmCount"`
	TotalNeeded       int            `json:"totalNeeded"`
	AllocatableTotal  int            `json:"allocatableTotal"`
	AllocatedExisting int            `json:"allocatedExisting"`
	AvailableTotal    int            `json:"availableTotal"`
	NodeAllocatable   map[string]int `json:"nodeAllocatable"`
	NodeAvailable     map[string]int `json:"nodeAvailable"`
	MaxConcurrency    int            `json:"maxConcurrency"`
}

type vmSpecDevices struct {
	Spec struct {
		Template struct {
			Spec struct {
				Domain struct {
					Devices struct {
						GPUs []struct {
							DeviceName string `json:"deviceName"`
							Name       string `json:"name"`
						} `json:"gpus"`
						HostDevices []struct {
							DeviceName string `json:"deviceName"`
							Name       string `json:"name"`
						} `json:"hostDevices"`
					} `json:"devices"`
				} `json:"domain"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

type permittedDevicesConfig struct {
	Spec struct {
		Configuration struct {
			PermittedHostDevices struct {
				PCIHostDevices []struct {
					ResourceName             string `json:"resourceName"`
					ExternalResourceProvider bool   `json:"externalResourceProvider"`
				} `json:"pciHostDevices"`
				MediatedDevices []struct {
					ResourceName             string `json:"resourceName"`
					ExternalResourceProvider bool   `json:"externalResourceProvider"`
				} `json:"mediatedDevices"`
			} `json:"permittedHostDevices"`
		} `json:"configuration"`
	} `json:"spec"`
}

// inspectVMDeviceRequests returns the host device requests of a VM and their
// types. A VM that it cannot read has none.
func inspectVMDeviceRequests(ns, vmName string) ([]DeviceRequest, error) {
	reqs, err := vmDeviceRequests(ns, vmName)
	if err != nil {
		return nil, nil
	}
	return reqs, nil
}

// vmDeviceRequests is inspectVMDeviceRequests that fails when it cannot read
// the VM.
func vmDeviceRequests(ns, vmName string) ([]DeviceRequest, error) {
	out, err := run("kubectl", "get", "vm", vmName, "-n", ns, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("read the devices of VM %s: %w", vmName, err)
	}
	var vm vmSpecDevices
	if err := json.Unmarshal(out, &vm); err != nil {
		return nil, fmt.Errorf("decode the devices of VM %s: %w", vmName, err)
	}

	counts := map[string]int{}
	for _, g := range vm.Spec.Template.Spec.Domain.Devices.GPUs {
		if g.DeviceName != "" {
			counts[g.DeviceName]++
		}
	}
	for _, h := range vm.Spec.Template.Spec.Domain.Devices.HostDevices {
		if h.DeviceName != "" {
			counts[h.DeviceName]++
		}
	}

	if len(counts) == 0 {
		return nil, nil
	}

	// Look up device types from KubeVirt permittedHostDevices config if present
	devTypes := map[string]DeviceType{}
	if kvOut, err := run("kubectl", "get", "kubevirt", "kubevirt", "-n", "kubevirt", "-o", "json"); err == nil {
		var kv permittedDevicesConfig
		if json.Unmarshal(kvOut, &kv) == nil {
			for _, pci := range kv.Spec.Configuration.PermittedHostDevices.PCIHostDevices {
				if pci.ExternalResourceProvider {
					devTypes[pci.ResourceName] = DeviceTypeExternalProvider
				} else {
					devTypes[pci.ResourceName] = DeviceTypePCIHostDevice
				}
			}
			for _, mdev := range kv.Spec.Configuration.PermittedHostDevices.MediatedDevices {
				devTypes[mdev.ResourceName] = DeviceTypeMediatedDevice
			}
		}
	}

	var reqs []DeviceRequest
	for resName, count := range counts {
		dt, ok := devTypes[resName]
		if !ok {
			dt = DeviceTypeUnknown
		}
		reqs = append(reqs, DeviceRequest{
			ResourceName: resName,
			Count:        count,
			Type:         dt,
		})
	}
	sort.Slice(reqs, func(i, j int) bool { return reqs[i].ResourceName < reqs[j].ResourceName })
	return reqs, nil
}

type nodeResourceItem struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Status struct {
		Allocatable map[string]string `json:"allocatable"`
	} `json:"status"`
}

type vmiResourceItem struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		NodeName string `json:"nodeName"`
		Domain   struct {
			Devices struct {
				GPUs []struct {
					DeviceName string `json:"deviceName"`
				} `json:"gpus"`
				HostDevices []struct {
					DeviceName string `json:"deviceName"`
				} `json:"hostDevices"`
			} `json:"devices"`
		} `json:"domain"`
	} `json:"spec"`
	Status struct {
		NodeName string `json:"nodeName"`
		Phase    string `json:"phase"`
	} `json:"status"`
}

// ValidatePoolDeviceCapacity verifies cluster device capacity for the golden VM and desired pool size.
func ValidatePoolDeviceCapacity(ns, goldenVM string, size int) ([]DeviceCapacityReport, error) {
	reqs, err := inspectVMDeviceRequests(ns, goldenVM)
	if err != nil {
		return nil, err
	}
	if len(reqs) == 0 {
		return nil, nil
	}
	return checkDeviceCapacity(reqs, size)
}

// checkDeviceCapacity verifies that size more VMs with these requests can run.
func checkDeviceCapacity(reqs []DeviceRequest, size int) ([]DeviceCapacityReport, error) {
	// 1. Get Node Allocatable resources
	nodesOut, err := run("kubectl", "get", "nodes", "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("listing nodes to check device capacity: %w", err)
	}
	var nodeRes struct {
		Items []nodeResourceItem `json:"items"`
	}
	if err := json.Unmarshal(nodesOut, &nodeRes); err != nil {
		return nil, fmt.Errorf("parsing nodes: %w", err)
	}

	// 2. Get active VMIs to count already allocated devices
	vmisOut, err := run("kubectl", "get", "vmi", "-A", "-o", "json")
	var vmiRes struct {
		Items []vmiResourceItem `json:"items"`
	}
	if err == nil {
		err = json.Unmarshal(vmisOut, &vmiRes)
	}
	if err != nil { // without it, every device would look free
		return nil, fmt.Errorf("listing the devices in use: %w", err)
	}

	var reports []DeviceCapacityReport
	for _, req := range reqs {
		resName := req.ResourceName
		nodeAlloc := map[string]int{}
		totalAllocatable := 0

		for _, n := range nodeRes.Items {
			valStr := n.Status.Allocatable[resName]
			if valStr != "" {
				if parsed, err := strconv.Atoi(valStr); err == nil && parsed > 0 {
					nodeAlloc[n.Metadata.Name] = parsed
					totalAllocatable += parsed
				}
			}
		}

		nodeAllocated := map[string]int{}
		totalAllocated := 0
		for _, vmi := range vmiRes.Items {
			// Ignore failed or succeeded VMIs
			if vmi.Status.Phase == "Failed" || vmi.Status.Phase == "Succeeded" {
				continue
			}
			vmiCount := 0
			for _, g := range vmi.Spec.Domain.Devices.GPUs {
				if g.DeviceName == resName {
					vmiCount++
				}
			}
			for _, h := range vmi.Spec.Domain.Devices.HostDevices {
				if h.DeviceName == resName {
					vmiCount++
				}
			}
			if vmiCount > 0 {
				node := vmi.Status.NodeName
				if node == "" {
					node = vmi.Spec.NodeName
				}
				totalAllocated += vmiCount
				if node != "" {
					nodeAllocated[node] += vmiCount
				}
			}
		}

		nodeAvailable := map[string]int{}
		totalAvailable := 0
		maxConcurrency := 0
		for node, alloc := range nodeAlloc {
			avail := alloc - nodeAllocated[node]
			if avail < 0 {
				avail = 0
			}
			nodeAvailable[node] = avail
			totalAvailable += avail
			if req.Count > 0 {
				maxConcurrency += avail / req.Count
			}
		}

		needed := req.Count * size
		rep := DeviceCapacityReport{
			ResourceName:      resName,
			Type:              req.Type,
			ReplicasRequested: size,
			PerVMCount:        req.Count,
			TotalNeeded:       needed,
			AllocatableTotal:  totalAllocatable,
			AllocatedExisting: totalAllocated,
			AvailableTotal:    totalAvailable,
			NodeAllocatable:   nodeAlloc,
			NodeAvailable:     nodeAvailable,
			MaxConcurrency:    maxConcurrency,
		}
		reports = append(reports, rep)

		// Verification:
		// Check total capacity and per-node placement feasibility
		if totalAllocatable == 0 {
			return reports, fmt.Errorf("device admission failed: golden VM requests %d x %q (%s), but resource is not allocatable on any node in the cluster",
				req.Count, resName, req.Type)
		}

		if totalAvailable < needed || maxConcurrency < size {
			var nodeBreakdown []string
			for node, alloc := range nodeAlloc {
				avail := nodeAvailable[node]
				nodeBreakdown = append(nodeBreakdown, fmt.Sprintf("node %s: %d available / %d allocatable", node, avail, alloc))
			}
			sort.Strings(nodeBreakdown)
			return reports, fmt.Errorf("insufficient device capacity for %q (%s): requested %d replicas (%d devices total: %d per VM), but only %d available (%d existing allocations, max concurrency %d across nodes: %s)",
				resName, req.Type, size, needed, req.Count, totalAvailable, totalAllocated, maxConcurrency, strings.Join(nodeBreakdown, "; "))
		}
	}

	return reports, nil
}

// CreatePool clones the golden VM Size times and labels each clone as a
// pool member. Members start unassigned and — matching how a freshly
// cloned VM already behaves — powered on (Clone doesn't change run state;
// callers wanting scale-to-zero pools should stop members after create).
func CreatePool(opts CreateOpts) (Pool, error) {
	if opts.Size < 1 {
		return Pool{}, fmt.Errorf("--size must be >= 1")
	}
	home, accounts := "", ""
	if opts.Accounts {
		if !opts.Ephemeral {
			return Pool{}, ErrAccountsPersistent
		}
		accounts = accountsOn
	}
	if opts.Home != nil {
		if err := opts.Home.Validate(); err != nil {
			return Pool{}, err
		}
		home = opts.Home.mark()
	}
	if err := opts.Allow.validate(); err != nil {
		return Pool{}, err
	}
	if opts.Allow.hasGroup() {
		if err := ensureGroups(opts.Namespace); err != nil {
			return Pool{}, err
		}
	}
	source := PoolSource{From: opts.From, Mode: PoolModePersistent, Home: opts.Home, Accounts: opts.Accounts}
	if opts.Ephemeral {
		source.Mode = PoolModeEphemeral
	}
	ns := opts.Namespace
	client := kubevirt.NewClient(ns)
	if !client.VMExists(opts.From) {
		return Pool{}, fmt.Errorf("golden VM %q not found in ns/%s — build it first (corral create / corral bootc / corral-windows)", opts.From, ns)
	}

	// Validate GPU / host-device capacity before partial clone mutation
	if _, err := ValidatePoolDeviceCapacity(ns, opts.From, opts.Size); err != nil {
		return Pool{}, err
	}
	// Before the first clone, so that nobody gets a desktop of a pool whose
	// settings could not be written.
	if err := recordNewPool(ns, opts.Name, source, opts.Allow); err != nil {
		return Pool{}, err
	}
	pool, err := cloneMembers(opts, home, accounts)
	reportPool(ns, opts.Name, "create", err)
	return pool, err
}

// cloneMembers makes the members of a new pool. home and accounts are the marks
// that they get.
func cloneMembers(opts CreateOpts, home, accounts string) (Pool, error) {
	ns, client := opts.Namespace, kubevirt.NewClient(opts.Namespace)
	pool := Pool{Name: opts.Name, Namespace: ns}
	spec := memberSpec{pool: opts.Name, golden: opts.From, home: home, accounts: accounts, settings: settingsOn, ephemeral: opts.Ephemeral}
	// A create that runs again finds members that people may have had.
	existing, namesErr := VMNames(ns)
	for i := 1; i <= opts.Size; i++ {
		name := memberName(opts.Name, i)
		if err := client.Clone(opts.From, name); err != nil {
			return pool, fmt.Errorf("cloning member %d/%d (%s): %w", i, opts.Size, name, err)
		}
		// Clone() returns as soon as the VirtualMachineClone CRD is applied,
		// not once KubeVirt's clone controller has actually produced the
		// target VM — labeling it immediately races the controller. Found
		// live: the very first CreatePool run against a real cluster failed
		// here because the label command ran before the VM object existed.
		if err := waitForVM(ns, name, poolCloneTimeout); err != nil {
			return pool, fmt.Errorf("cloning member %d/%d (%s): %w", i, opts.Size, name, err)
		}
		if err := stampMember(ns, name, spec, namesErr == nil && !existing[name]); err != nil {
			return pool, fmt.Errorf("labeling member %s: %w", name, err)
		}
		pool.Members = append(pool.Members, Member{Name: name})
	}
	return pool, nil
}

// stampMember makes a clone a free member of its pool. The pool label comes
// last: a member that anyone can claim has all marks. fresh says that the clone
// was made just now, so that nobody can have had it.
func stampMember(ns, member string, spec memberSpec, fresh bool) error {
	if err := markHome(ns, member, spec.home); err != nil {
		return err
	}
	if err := markAccounts(ns, member, spec.accounts); err != nil {
		return err
	}
	if err := markSettings(ns, member, spec.settings); err != nil {
		return err
	}
	if err := limitClone(ns, member, spec.pool, spec.rules); err != nil {
		return err
	}
	holdNode(ns, member)
	switch {
	case spec.ephemeral:
		if err := markEphemeral(ns, member, spec.golden); err != nil {
			return err
		}
	case fresh:
		if _, err := run("kubectl", "annotate", "vm", member, "-n", ns, annoClaimedAt+"="+neverClaimed, annoAssignedTo+"-", "--overwrite"); err != nil {
			return err
		}
		_, err := run("kubectl", "label", "vm", member, "-n", ns, labelPool+"="+spec.pool, labelAssignedTo+"-", "--overwrite")
		return err
	}
	return labelMember(ns, member, spec.pool, "")
}

// ErrCloneSlow is a clone that has not failed but takes longer than a try waits. The
// next try goes on with it.
var ErrCloneSlow = errors.New("the storage is slow")

// waitForVM polls until the clone controller has actually created the
// target VM object, the clone fails, or timeout elapses.
func waitForVM(ns, name string, timeout time.Duration) error {
	return waitForVMWhile(ns, name, timeout, func() error { return nil })
}

// waitForVMWhile is waitForVM that ends when goOn has an error.
func waitForVMWhile(ns, name string, timeout time.Duration, goOn func() error) error {
	deadline := time.Now().Add(timeout)
	client := kubevirt.NewClient(ns)
	for {
		if client.VMExists(name) {
			return nil
		}
		if err := cloneFailed(ns, name); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: timed out after %s waiting for the clone to produce VM %q", ErrCloneSlow, timeout, name)
		}
		if err := goOn(); err != nil {
			return err
		}
		time.Sleep(clonePollInterval)
	}
}

// cloneFailed returns an error if the newest clone into the VM name has failed.
// A failed read counts as not failed: the caller asks again.
func cloneFailed(ns, name string) error {
	out, err := run("kubectl", "get", "vmclone", "-n", ns, "-l", kubevirt.VMLabel+"="+name,
		"--sort-by=.metadata.creationTimestamp", "-o",
		"jsonpath={.items[-1:].status.phase}/{.items[-1:].status.snapshotName}/{.items[-1:].status.restoreName}")
	if err != nil {
		return nil
	}
	f := strings.Split(strings.TrimSpace(string(out))+"//", "/")
	why := ""
	if f[0] != "Failed" {
		if why = cloneStepFailure(ns, f[0], f[1], f[2]); why == "" {
			return nil
		}
		why = ": " + why
	}
	return fmt.Errorf("KubeVirt could not make the clone %q%s: see kubectl describe vmclone -n %s", name, why, ns)
}

// cloneStepFailure says why the snapshot or the restore that a clone waits for
// has failed for good: the clone itself does not say so, and stays in its phase.
// It returns "" if that did not fail, or cannot be read.
func cloneStepFailure(ns, phase, snapshot, restore string) string {
	kind, object := "vmsnapshot", snapshot
	switch phase {
	case "SnapshotInProgress":
	case "RestoreInProgress", "CreatingTargetVM": // a failed restore passes for a ready one
		kind, object = "vmrestore", restore
	default:
		return ""
	}
	if object == "" {
		return ""
	}
	out, err := run("kubectl", "get", kind, object, "-n", ns, "-o", "json")
	if err != nil {
		return ""
	}
	var o struct {
		Status struct {
			Phase string `json:"phase"` // a restore has none
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Conditions []struct {
				Type    string `json:"type"`
				Status  string `json:"status"`
				Message string `json:"message"`
				Reason  string `json:"reason"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if json.Unmarshal(out, &o) != nil {
		return ""
	}
	failed, message := o.Status.Phase == "Failed", o.Status.Error.Message
	for _, c := range o.Status.Conditions {
		if c.Type == "Failure" && c.Status == "True" {
			failed = true
			if message == "" {
				message = cmp.Or(c.Reason, c.Message)
			}
		}
	}
	if !failed {
		return ""
	}
	return strings.TrimSuffix(fmt.Sprintf("%s %s failed: %s", kind, object, message), ": ")
}

// labelMember writes a member's presentation state: the pool label and, for
// a claimed member, the holder (exact in an annotation, label-safe in a
// label) and the claim time. An empty assignedTo clears the claim fields.
func labelMember(ns, name, pool, assignedTo string) error {
	if assignedTo == "" {
		if _, err := run("kubectl", "label", "vm", name, "-n", ns, labelPool+"="+pool, labelAssignedTo+"-", "--overwrite"); err != nil {
			return err
		}
		_, err := run("kubectl", "annotate", "vm", name, "-n", ns, annoClaimedAt+"-", annoAssignedTo+"-", "--overwrite")
		return err
	}
	if _, err := run("kubectl", "label", "vm", name, "-n", ns, labelPool+"="+pool, labelAssignedTo+"="+labelSafe(assignedTo), "--overwrite"); err != nil {
		return err
	}
	_, err := run("kubectl", "annotate", "vm", name, "-n", ns,
		annoClaimedAt+"="+time.Now().UTC().Format(time.RFC3339), annoAssignedTo+"="+assignedTo, "--overwrite")
	return err
}

// labelSafe renders an identity as a Kubernetes label value: at most 63
// characters from [A-Za-z0-9-_.], starting and ending alphanumeric.
// "alice@example.com" becomes "alice_example.com".
func labelSafe(identity string) string {
	b := []byte(identity)
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			b[i] = '_'
		}
	}
	if len(b) > 63 {
		b = b[:63]
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' }
	for len(b) > 0 && !alnum(b[0]) {
		b = b[1:]
	}
	for len(b) > 0 && !alnum(b[len(b)-1]) {
		b = b[:len(b)-1]
	}
	if len(b) == 0 {
		return "claimed"
	}
	return string(b)
}

// markEphemeral records that member is recreated from golden on release.
func markEphemeral(ns, member, golden string) error {
	if _, err := run("kubectl", "annotate", "vm", member, "-n", ns, annoGolden+"="+golden, annoMadeFrom+"="+golden, "--overwrite"); err != nil {
		return err
	}
	_, err := run("kubectl", "label", "vm", member, "-n", ns, labelMode+"="+PoolModeEphemeral, "--overwrite")
	return err
}

// markHome records the home disk settings of the pool on a member.
func markHome(ns, member, mark string) error {
	if mark == "" {
		return nil
	}
	_, err := run("kubectl", "annotate", "vm", member, "-n", ns, annoHome+"="+mark, "--overwrite")
	return err
}

type vmListItem struct {
	Metadata struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		ResourceVersion string            `json:"resourceVersion"`
		Deleted         string            `json:"deletionTimestamp"`
		Labels          map[string]string `json:"labels"`
		Annotations     map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Running  *bool `json:"running"`
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Volumes []volumeItem `json:"volumes"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		PrintableStatus string `json:"printableStatus"`
	} `json:"status"`
}

// listPoolVMs lists the members of pool in namespace. An empty pool lists
// every pool member; an empty namespace lists all namespaces.
func listPoolVMs(namespace, pool string) ([]vmListItem, error) {
	return poolVMs(runner, namespace, pool)
}

// poolVMs is listPoolVMs in the cluster of r.
func poolVMs(r shell.Runner, namespace, pool string) ([]vmListItem, error) {
	args := []string{"get", "vm", "-A", "-o", "json"}
	if namespace != "" {
		args = []string{"get", "vm", "-n", namespace, "-o", "json"}
	}
	if pool != "" {
		args = append(args, "-l", labelPool+"="+pool)
	} else {
		args = append(args, "-l", labelPool)
	}
	out, err := r.Run("kubectl", args...)
	if err != nil {
		return nil, err
	}
	var res struct {
		Items []vmListItem `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

// assignedIdentity is the presentation holder of a member: the exact
// annotation, or the label that Phase 1 wrote before the annotation existed.
func assignedIdentity(v vmListItem) string {
	if who := v.Metadata.Annotations[annoAssignedTo]; who != "" {
		return who
	}
	return v.Metadata.Labels[labelAssignedTo]
}

func toMember(v vmListItem) Member {
	claimedAt := v.Metadata.Annotations[annoClaimedAt]
	if claimedAt == neverClaimed {
		claimedAt = ""
	}
	return Member{
		Name:       v.Metadata.Name,
		AssignedTo: assignedIdentity(v),
		ClaimedAt:  claimedAt,
		Running:    v.Status.PrintableStatus == "Running",
	}
}

// ListPools returns every pool, grouped from VMs carrying the pool label —
// there's no separate Pool object, the label on the members is the source
// of truth (same "no extra state to go stale" reasoning as CT's PVC
// annotation).
func ListPools() ([]Pool, error) {
	items, err := listPoolVMs("", "")
	if err != nil {
		return nil, err
	}
	byPool := map[string]*Pool{}
	var order []string
	for _, v := range items {
		name := v.Metadata.Labels[labelPool]
		if name == "" {
			continue
		}
		key := v.Metadata.Namespace + "/" + name
		p, ok := byPool[key]
		if !ok {
			p = &Pool{Name: name, Namespace: v.Metadata.Namespace}
			byPool[key] = p
			order = append(order, key)
		}
		p.Members = append(p.Members, toMember(v))
	}
	pools := make([]Pool, 0, len(order))
	for _, key := range order {
		pools = append(pools, *byPool[key])
	}
	return pools, nil
}

// Claim atomically acquires one pool member for identity and starts it if
// it is stopped. A start failure returns the member with a *StartError:
// the claim is held and a later start may succeed.
//
// In a pool with home disks, the member starts with the disk of identity, and
// in one with accounts with the session disk. A new claim that cannot get them
// is given back, so that nobody works on a desktop that forgets.
func Claim(namespace, pool, identity string) (string, error) {
	m, err := claimVM(namespace, pool, identity)
	if err != nil {
		return m.Name, err
	}
	holdNode(namespace, m.Name) // a member of an older release has no marks
	limitErr := limitClaimed(&m)
	if limitErr != nil || m.Home != "" || m.Accounts != "" {
		err := limitErr
		if err == nil {
			err = startWithDisks(m)
		}
		if err == nil || errors.As(err, new(*StartError)) {
			return m.Name, err
		}
		if !m.Fresh {
			return m.Name, &StartError{Member: m.Name, Err: err}
		}
		err = fmt.Errorf("desktop for %s: %w", m.Identity, err)
		if undoErr := giveBack(m); undoErr != nil {
			err = fmt.Errorf("%w (and %s stays claimed: %w)", err, m.Name, undoErr)
		}
		return "", err
	}
	if m.Phase == "Running" {
		return m.Name, nil
	}
	if err := kubevirt.NewClient(namespace).StartVM(m.Name); err != nil {
		return m.Name, &StartError{Member: m.Name, Err: err}
	}
	return m.Name, nil
}

// startClaimed starts a VM member again for the holder of c.
func startClaimed(c MemberClaim) error {
	ns, name := c.Member.Namespace, c.Member.Name
	if err := LimitMember(runner, ns, name); err != nil {
		return err
	}
	holdNode(ns, name)
	if c.Home == "" && c.Accounts == "" {
		return kubevirt.NewClient(ns).StartVM(name)
	}
	return startWithDisks(heldMember{Namespace: ns, Pool: c.Pool, Name: name, Identity: c.Holder, Home: c.Home, Accounts: c.Accounts})
}

// claimVM acquires one member of pool for identity through the member's
// Lease (#226) and records the presentation labels. A member identity
// already holds is returned first, so a retried claim never takes a second
// desktop.
func claimVM(namespace, pool, identity string) (heldMember, error) {
	identity = strings.TrimSpace(identity)
	if identity == "" {
		return heldMember{}, fmt.Errorf("claim identity must not be empty")
	}
	if reservedIdentity(identity) {
		return heldMember{}, fmt.Errorf("claim identity %q is reserved for Corral", identity)
	}
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return heldMember{}, err
	}
	if len(items) == 0 {
		return heldMember{}, fmt.Errorf("%w: %q has no members in ns/%s", ErrPoolNotFound, pool, namespace)
	}
	rules := PoolRules(runner, namespace, pool, rulesMark(items))
	home, disk, accounts := homeMark(items), homeName(pool, identity), accountsMark(items)
	if _, ephemeral := goldenOf(items); accounts != "" && !ephemeral {
		return heldMember{}, fmt.Errorf("pool %q: %w", pool, ErrAccountsPersistent)
	}
	// First the member that identity has, then one that still has the home
	// disk of identity because something stopped half way.
	rank := func(v vmListItem) int {
		switch {
		case assignedIdentity(v) == identity:
			return 0
		case homeClaim(v.Spec.Template.Spec.Volumes) == disk:
			return 1
		}
		return 2
	}
	sort.SliceStable(items, func(a, b int) bool { return rank(items[a]) < rank(items[b]) })
	for _, v := range items {
		if assignedTo := assignedIdentity(v); assignedTo != "" && assignedTo != identity {
			// The member is another identity's until a release ends that
			// claim. This holds for a legacy Phase 1 label with no Lease
			// and for a Lease that expired: see acquireLease.
			continue
		}
		name := v.Metadata.Name
		acquired, fresh, claimErr := acquireMarkedLease(namespace, pool, name, identity, map[string]string{annoHome: home, annoAccounts: accounts, annoSettings: settingsMark(items)})
		if claimErr != nil {
			return heldMember{}, claimErr
		}
		if !acquired {
			continue
		}
		if err := labelMember(namespace, name, pool, identity); err != nil {
			if fresh && isNotFound(nil, err) {
				// The pool shrank since the list was made: there is no desktop
				// behind this claim.
				if err := dropClaim(namespace, name, identity); err != nil {
					return heldMember{}, err
				}
				continue
			}
			return heldMember{}, fmt.Errorf("claimed %s but failed to update presentation labels; release lease %s: %w", name, leaseName(name), err)
		}
		return heldMember{Namespace: namespace, Pool: pool, Name: name, Identity: identity, Home: home, Accounts: accounts, Phase: v.Status.PrintableStatus, Fresh: fresh, Rules: rules, vm: v}, nil
	}
	return heldMember{}, fmt.Errorf("%w: %q in ns/%s (all %d members claimed or contended)", ErrPoolExhausted, pool, namespace, len(items))
}

// dropClaim ends a claim of identity on a member that does not exist.
func dropClaim(namespace, member, identity string) error {
	l, found, err := findLease(namespace, leaseName(member))
	if err != nil || !found || l.Spec.HolderIdentity != identity {
		return err
	}
	return deleteLease(namespace, leaseName(member), l.Metadata.ResourceVersion)
}

// Assign is the Phase 1 compatibility name for Claim.
func Assign(namespace, pool, user string) (string, error) { return Claim(namespace, pool, user) }

// Release releases a member only when identity owns its Lease. A
// persistent member stops and keeps its disks; an ephemeral member is
// deleted and cloned again from its golden VM. The lifecycle step runs
// before the claim ends: when it fails, the holder keeps the claim and the
// release can be retried. Deleting the Lease is the atomic ownership
// transition; labels are cleared as presentation state. An empty identity
// is an administrative release, which also clears legacy label-only
// assignments. A home disk leaves the member first, and is never deleted. A
// session disk leaves with it, and its Secret is deleted.
func Release(namespace, member, identity string) error {
	return releaseMember(namespace, member, identity, false)
}

// Wipe is Unassign that also deletes what is on the disks of a persistent member,
// and makes it again from its template. A home disk stays.
func Wipe(namespace, member string) error { return releaseMember(namespace, member, "", true) }

// wipeOn is the value of annoWipe.
const wipeOn = "true"

// wipeSource is the VM that a persistent member is a clone of. Only the settings of
// the pool say it.
func wipeSource(namespace, pool string) (string, error) {
	c, err := SettingsOf(namespace, pool)
	if err != nil {
		return "", err
	}
	from := c.Settings.Source.From
	if from == "" {
		return "", fmt.Errorf("pool %q: %w: corral vdi pool scale %s --size N --from VM", pool, ErrNoTemplate, pool)
	}
	return from, templateExists(namespace, from)
}

func releaseMember(namespace, member, identity string, wipe bool) error {
	unlock, err := lockMember(namespace, member)
	if err != nil {
		return err
	}
	defer unlock()
	l, err := readLease(namespace, leaseName(member))
	held := err == nil
	switch {
	case err != nil && !isNotFound(nil, err):
		return fmt.Errorf("read claim for %s: %w", member, err)
	case !held && identity != "":
		return fmt.Errorf("member %s has no claim for %q", member, identity)
	case held && identity != "" && l.Spec.HolderIdentity != identity:
		return fmt.Errorf("member %s is claimed by %q, not %q", member, l.Spec.HolderIdentity, identity)
	}
	vm, found, err := getVM(namespace, member)
	if err != nil {
		return fmt.Errorf("release %s: %w", member, err)
	}
	spec, err := memberSpecOf(namespace, member, vm, found, l)
	if err != nil {
		return fmt.Errorf("release %s: %w", member, err)
	}
	if wipe && !spec.ephemeral && spec.wipe == "" {
		if spec.golden, err = wipeSource(namespace, spec.pool); err != nil {
			return fmt.Errorf("release %s: %w", member, err)
		}
		spec.wipe = wipeOn
	}
	again := spec.ephemeral || spec.wipe != "" // it is made again
	volumes := vm.Spec.Template.Spec.Volumes
	withDisks := spec.home != "" || spec.accounts != "" || homeClaim(volumes) != "" || volumeClaim(volumes, sessionVolume) != ""
	if !held && (again || withDisks) {
		// An admin releases a member that nobody holds. Nobody may claim it
		// while it is made again.
		if l, held, err = reserveMember(namespace, member, spec); err == nil && !held {
			err = errors.New("somebody just claimed it")
		}
		if err != nil {
			return fmt.Errorf("release %s: %w", member, err)
		}
	}
	if held && again && spec.golden != "" {
		if l, err = markLease(namespace, l, spec.marks()); err != nil {
			return fmt.Errorf("release %s: %w (the claim is kept; retry the release)", member, err)
		}
	}
	stopped := false
	if withDisks {
		if err := detachDisks(namespace, member, found, homeName(spec.pool, l.Spec.HolderIdentity), sessionName(l)); err != nil {
			return fmt.Errorf("release %s: take the disks of the person away: %w (the claim is kept; retry the release)", member, err)
		}
		stopped = true
	}
	switch {
	case again:
		if err := recycleVM(namespace, member, spec, found, cloneWaitTimeout); err != nil {
			return fmt.Errorf("release %s: recreate from %q: %w (the claim is kept; retry the release)", member, spec.golden, err)
		}
	case found:
		if !stopped {
			if err := kubevirt.NewClient(namespace).StopVM(member); err != nil && !isNotRunning(err) {
				return fmt.Errorf("release %s: stop: %w (the claim is kept; retry the release)", member, err)
			}
		}
		if vm.Metadata.Annotations[annoHome] == "" {
			// A scale that stopped half way left a new clone without it.
			if err := markHome(namespace, member, spec.home); err != nil {
				return fmt.Errorf("release %s: %w", member, err)
			}
		}
		if err := labelMember(namespace, member, spec.pool, ""); err != nil {
			return fmt.Errorf("release %s: clear presentation labels: %w", member, err)
		}
	}
	if held {
		if err := deleteLease(namespace, leaseName(member), l.Metadata.ResourceVersion); err != nil {
			return fmt.Errorf("release %s: delete claim lease: %w", member, err)
		}
	}
	return nil
}

// memberSpec is what a member is, so that a release can make it again.
type memberSpec struct {
	pool, golden, home, accounts string
	settings, rules              string // annoSettings, annoRules
	wipe                         string // annoWipe: golden is only for this release
	ephemeral                    bool
	// unused is a VM that an earlier try cloned and did not get to mark. Nobody
	// can have had it, because only a member with its marks can be claimed.
	unused bool
	// leaving is the mark of a reservation whose member is about to be deleted.
	leaving string
}

// marks are what a claim or a reservation keeps while the member is made again.
func (s memberSpec) marks() map[string]string {
	return map[string]string{annoGolden: s.golden, annoHome: s.home, annoAccounts: s.accounts, annoSettings: s.settings, annoRules: s.rules, annoWipe: s.wipe}
}

// memberSpecOf reads what a member is from its VM, its claim and its siblings.
func memberSpecOf(namespace, member string, vm vmListItem, found bool, l lease) (memberSpec, error) {
	s := memberSpec{
		pool: vm.Metadata.Labels[labelPool], golden: vm.Metadata.Annotations[annoGolden], home: vm.Metadata.Annotations[annoHome],
		ephemeral: vm.Metadata.Labels[labelMode] == PoolModeEphemeral,
	}
	s.pool = either(s.pool, l.Metadata.Labels[labelPool])
	s.home = either(s.home, l.Metadata.Annotations[annoHome])
	s.accounts = either(vm.Metadata.Annotations[annoAccounts], l.Metadata.Annotations[annoAccounts])
	s.settings = either(vm.Metadata.Annotations[annoSettings], l.Metadata.Annotations[annoSettings])
	s.rules = either(vm.Metadata.Annotations[annoRules], l.Metadata.Annotations[annoRules])
	if g := l.Metadata.Annotations[annoGolden]; g != "" {
		// An earlier recycle failed after it began. The clone that it left
		// carries only the golden VM's labels, so the claim says what the
		// member is.
		s.golden, s.wipe = g, l.Metadata.Annotations[annoWipe]
		s.ephemeral = s.wipe == ""
		s.unused = found && vm.unmarked() && vm.Status.PrintableStatus == "Stopped"
	}
	if found || s.ephemeral || s.wipe != "" || s.pool == "" {
		return s, nil
	}
	// A failed recycle can leave the member deleted; its siblings still say
	// how to recreate it.
	items, err := listPoolVMs(namespace, s.pool)
	if err != nil {
		return s, err
	}
	s.golden, s.ephemeral = goldenOf(items)
	s.home = either(s.home, homeMark(items))
	s.accounts = either(s.accounts, accountsMark(items))
	s.settings = either(s.settings, settingsMark(items))
	s.rules = either(s.rules, rulesMark(items))
	return s, nil
}

// unmarked reports a VM without anything that stampMember or a claim writes.
func (v vmListItem) unmarked() bool {
	return v.Metadata.Labels[labelPool] == "" && v.Metadata.Annotations[annoGolden] == "" && assignedIdentity(v) == ""
}

// giveBack ends a claim that was just made, whose desktop did not start here.
func giveBack(m heldMember) error {
	unlock, err := lockMember(m.Namespace, m.Name)
	if err != nil {
		return err
	}
	defer unlock()
	l, found, err := findLease(m.Namespace, leaseName(m.Name))
	if err != nil || !found || l.Spec.HolderIdentity != m.Identity {
		return err
	}
	if l.Metadata.Annotations[annoGolden] != "" {
		return errors.New("a release began to make it again and must end")
	}
	var spec memberSpec
	ran := false
	if m.Accounts != "" {
		// Another process can start this desktop for the same person in this
		// moment. The mark stops it, as in a release.
		vm, vmFound, err := getVM(m.Namespace, m.Name)
		if err != nil {
			return err
		}
		if spec, err = memberSpecOf(m.Namespace, m.Name, vm, vmFound, l); err != nil {
			return err
		}
		if l, err = markLease(m.Namespace, l, spec.marks()); err != nil {
			return err
		}
		volumes, _, err := runningVolumes(m.Namespace, m.Name)
		if err != nil {
			return err
		}
		ran = volumeClaim(volumes, sessionVolume) != ""
	}
	if err := detachDisks(m.Namespace, m.Name, true, homeName(m.Pool, m.Identity), sessionName(l)); err != nil {
		return err
	}
	if ran { // the account of the person is on its disk
		if err := recycleVM(m.Namespace, m.Name, spec, true, cloneWaitTimeout); err != nil {
			return err
		}
	} else if err := labelMember(m.Namespace, m.Name, m.Pool, ""); err != nil {
		return err
	}
	return deleteLease(m.Namespace, leaseName(m.Name), l.Metadata.ResourceVersion)
}

// getVM reads one VM; found is false when it does not exist.
func getVM(namespace, name string) (vmListItem, bool, error) {
	out, err := run("kubectl", "get", "vm", name, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return vmListItem{}, false, err
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return vmListItem{}, false, nil
	}
	var v vmListItem
	if err := json.Unmarshal(out, &v); err != nil {
		return vmListItem{}, false, fmt.Errorf("decode VM %s: %w", name, err)
	}
	return v, true, nil
}

// goldenOf reads the mode and golden VM of a pool from its members.
func goldenOf(items []vmListItem) (golden string, ephemeral bool) {
	for _, v := range items {
		if v.Metadata.Labels[labelMode] == PoolModeEphemeral && v.Metadata.Annotations[annoGolden] != "" {
			return v.Metadata.Annotations[annoGolden], true
		}
	}
	return "", false
}

// markLease records what the member is on the claim Lease before a recycle
// starts. The Lease outlives a recycle that fails after the delete or the
// clone, so a retried Release still recycles the member. It returns the
// Lease as it is after the write. An empty mark is not written.
func markLease(namespace string, l lease, marks map[string]string) (lease, error) {
	annotations := map[string]string{}
	for k, v := range l.Metadata.Annotations {
		annotations[k] = v
	}
	changed := false
	for k, v := range marks {
		if v != "" && annotations[k] != v {
			annotations[k], changed = v, true
		}
	}
	if !changed {
		return l, nil
	}
	marked := l
	marked.Metadata.Annotations = annotations
	if !updateLease(namespace, marked) {
		return l, fmt.Errorf("record ephemeral mode on claim lease %s: the claim changed", l.Metadata.Name)
	}
	current, err := readLease(namespace, l.Metadata.Name)
	if err != nil {
		return l, fmt.Errorf("read claim lease %s: %w", l.Metadata.Name, err)
	}
	if current.Spec.HolderIdentity != l.Spec.HolderIdentity {
		return l, fmt.Errorf("claim lease %s changed holder to %q", l.Metadata.Name, current.Spec.HolderIdentity)
	}
	return current, nil
}

// recycleVM deletes an ephemeral member and clones it again from its golden
// VM, as an unclaimed member of its pool. Each of its waits ends after timeout.
// The next try goes on with a clone that is not ready, or that became ready after the
// last one: where the storage copies the disk, a new one each time would never be ready.
func recycleVM(namespace, member string, spec memberSpec, exists bool, timeout time.Duration) error {
	if spec.golden == "" {
		return fmt.Errorf("member %s has no %s annotation", member, annoGolden)
	}
	begun := false
	if !exists || spec.unused { // an old one must go first, and its clones with it
		var err error
		if begun, err = cloneRuns(namespace, spec.golden, member, exists); err != nil {
			return err
		}
	}
	if !begun {
		if err := removeVM(namespace, member, exists, timeout); err != nil {
			return err
		}
		if err := kubevirt.NewClient(namespace).Clone(spec.golden, member); err != nil {
			return err
		}
	}
	if err := waitForVM(namespace, member, timeout); err != nil {
		return err
	}
	spec.ephemeral = spec.wipe == ""
	return stampMember(namespace, member, spec, true)
}

// cloneRuns reports whether one clone from golden is about to make member, or with
// exists, whether it made the member that is there. One that
// is older than poolCloneTimeout is stuck and does not count. Two would disturb each
// other, so then none counts.
func cloneRuns(namespace, golden, member string, exists bool) (bool, error) {
	out, err := run("kubectl", "get", "vmclone", "-n", namespace, "-l", kubevirt.VMLabel+"="+member, "-o", "json")
	if err != nil {
		return false, fmt.Errorf("list the clones of %s: %w", member, err)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Created time.Time `json:"creationTimestamp"`
			} `json:"metadata"`
			Spec struct {
				Source struct {
					Name string `json:"name"`
				} `json:"source"`
			} `json:"spec"`
			Status struct {
				Phase        string `json:"phase"`
				SnapshotName string `json:"snapshotName"`
				RestoreName  string `json:"restoreName"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return false, fmt.Errorf("decode the clones of %s: %w", member, err)
	}
	if len(list.Items) != 1 {
		return false, nil
	}
	c := list.Items[0]
	if exists && c.Status.Phase == "Succeeded" {
		return c.Spec.Source.Name == golden, nil
	}
	return c.Spec.Source.Name == golden && c.Status.Phase != "Failed" && c.Status.Phase != "Succeeded" &&
		time.Since(c.Metadata.Created) < poolCloneTimeout &&
		cloneStepFailure(namespace, c.Status.Phase, c.Status.SnapshotName, c.Status.RestoreName) == "", nil
}

// removeVM deletes a member with its own disks, and waits until it is gone: a
// new one with the name could not be told from it before. A home disk is not
// its own.
func removeVM(namespace, member string, exists bool, timeout time.Duration) error {
	// A clone that an earlier try left would make the member again, or in the
	// moment when it is deleted.
	if _, err := run("kubectl", "delete", "virtualmachineclones.clone.kubevirt.io", "-n", namespace, "-l", kubevirt.VMLabel+"="+member, "--ignore-not-found"); err != nil {
		return fmt.Errorf("remove old clone requests: %w", err)
	}
	if !exists {
		return nil
	}
	client := kubevirt.NewClient(namespace)
	removed, err := client.PurgeVM(member)
	if err != nil {
		return err
	}
	return client.WaitRemoved(removed, timeout)
}

// isNotRunning reports virtctl refusing to stop a VM that already stopped,
// which a retried release must treat as done.
func isNotRunning(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "not running")
}

// Unassign preserves the original administrative API.
func Unassign(namespace, member string) error { return Release(namespace, member, "") }

func poolOf(namespace, member string) string {
	out, err := run("kubectl", "get", "vm", member, "-n", namespace, "-o",
		"jsonpath={.metadata.labels.corral\\.dev/vdi-pool}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// DeletePool deletes every member of pool, and its settings last: when it fails
// before, it can run again. Home disks stay.
func DeletePool(namespace, pool string) error {
	if err := stopScaling(namespace, pool); err != nil {
		return err
	}
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		if _, found, err := readPoolConfigMap(runner, namespace, pool); err != nil {
			return err
		} else if !found {
			return fmt.Errorf("pool %q not found (or has no members) in ns/%s", pool, namespace)
		}
	}
	client := kubevirt.NewClient(namespace)
	var firstErr error
	var removed []string
	for _, v := range items {
		gone, err := client.PurgeVM(v.Metadata.Name)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		removed = append(removed, gone...)
	}
	if firstErr != nil {
		return firstErr
	}
	if accountsMark(items) != "" {
		// While a desktop still stops, its person is signed in. The claim is
		// what keeps other people from its console.
		if err := client.WaitRemoved(removed, homeStopTimeout); err != nil {
			return fmt.Errorf("the claims of pool %q stay until its desktops are gone: %w", pool, err)
		}
	}
	// The claims go too. One that stays keeps its member of a new pool with
	// this name, and its person from the home disk.
	leases, err := poolLeases(namespace, pool)
	if err != nil {
		return err
	}
	for _, l := range leases {
		if err := deleteLease(namespace, l.Metadata.Name, l.Metadata.ResourceVersion); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return firstErr
	}
	return deletePoolConfig(namespace, pool)
}

// USBConsequence explains what USB redirection entails.
type USBConsequence string

const (
	USBConsequenceExclusive   USBConsequence = "the local host loses access to the device while redirection is active"
	USBConsequenceMigration   USBConsequence = "live migration is blocked while a host device is redirected"
	USBConsequenceTermination USBConsequence = "disconnecting the session will drop guest connection to the device"
	USBConsequenceTrust       USBConsequence = "the assigned guest receives raw USB access to the device"
)

// USBConsequences returns the consequences of redirecting a device.
func USBConsequences() []USBConsequence {
	return []USBConsequence{
		USBConsequenceExclusive,
		USBConsequenceMigration,
		USBConsequenceTermination,
		USBConsequenceTrust,
	}
}

// USBRedirOpts holds parameters for redirecting a USB device to an assigned desktop.
type USBRedirOpts struct {
	Namespace string
	Member    string
	User      string // expected caller identity for ownership check ("" skips check)
	Context   string
}

// ValidateUSBRedir verifies assignment, running state, and authorization for member.
func ValidateUSBRedir(opts USBRedirOpts) (Member, error) {
	ns := opts.Namespace
	member := opts.Member
	if member == "" {
		return Member{}, fmt.Errorf("member name is required")
	}

	pool := poolOf(ns, member)
	if pool == "" {
		return Member{}, fmt.Errorf("member %q is not part of a VDI pool in ns/%s", member, ns)
	}

	items, err := listPoolVMs(ns, pool)
	if err != nil {
		return Member{}, fmt.Errorf("querying pool %q: %w", pool, err)
	}

	var targetItem *vmListItem
	for _, it := range items {
		if it.Metadata.Name == member {
			targetItem = &it
			break
		}
	}

	if targetItem == nil {
		return Member{}, fmt.Errorf("member %q not found in pool %q (ns/%s)", member, pool, ns)
	}

	m := toMember(*targetItem)
	if m.AssignedTo == "" {
		return m, fmt.Errorf("member %q is not assigned to any user (claim/assign first with `corral vdi assign`)", member)
	}

	if opts.User != "" && m.AssignedTo != opts.User {
		return m, fmt.Errorf("authorization failed: member %q is assigned to %q, not %q", member, m.AssignedTo, opts.User)
	}

	if !m.Running {
		return m, fmt.Errorf("member %q is stopped; start it before redirecting USB devices", member)
	}
	mark := targetItem.Metadata.Annotations[annoRules]
	if err := PoolRules(runner, ns, pool, mark).Err(RuleUSB); err != nil {
		return m, fmt.Errorf("member %q: %w", member, err)
	}

	return m, nil
}

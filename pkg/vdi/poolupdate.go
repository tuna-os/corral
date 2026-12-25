package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
)

// A new image for a pool (#928). An ephemeral member is made again from the VM
// that annoGolden names, so an update writes the new name there. A member that
// somebody uses changes when that claim ends. A free one is made again now, or
// the next session would still have the old image.

// annoMadeFrom is the golden VM that the member's disks came from. It differs
// from annoGolden while an update waits for the claim to end.
const annoMadeFrom = "corral.dev/vdi-made-from"

// PoolUpdateHolder holds the Leases of the free members that an update makes
// again. No user can have the name.
const PoolUpdateHolder = "corral-vdi/pool-update"

// ErrPersistentPool refuses an update that no desktop would get.
var ErrPersistentPool = errors.New("the pool is persistent: its desktops keep the disks that they have, so a new image would reach nobody")

// PoolTemplate is what new clones of a pool are made from.
type PoolTemplate struct {
	Golden    string
	Ephemeral bool
	Home      bool // its people have home disks
	Accounts  bool // its desktops make an account for their person
}

// PoolUpdate says what an update did.
type PoolUpdate struct {
	Renewed []string // free members, made again
	Current []string // members that have the new template already
	Later   []string // members in use: they change when the claim ends
}

// TemplateOf reads the template of a pool from its members.
func TemplateOf(namespace, pool string) (PoolTemplate, error) {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return PoolTemplate{}, err
	}
	if len(items) == 0 {
		return PoolTemplate{}, fmt.Errorf("%w: %q has no members in ns/%s", ErrPoolNotFound, pool, namespace)
	}
	golden, ephemeral := goldenOf(items)
	return PoolTemplate{Golden: golden, Ephemeral: ephemeral, Home: homeMark(items) != "", Accounts: accountsMark(items) != ""}, nil
}

// VMSize is the part of a VM that a new template should keep.
type VMSize struct {
	CPU                             int
	Mem, Disk, StorageClass, SSHKey string
}

// SizeOf reads the size of a VM and of the first disk that is a claim. What it
// cannot find stays empty.
func SizeOf(namespace, vm string) (VMSize, error) {
	out, err := run("kubectl", "get", "vm", vm, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return VMSize{}, fmt.Errorf("read VM %s: %w", vm, err)
	}
	var v struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Spec struct {
					Domain struct {
						CPU struct {
							Sockets int `json:"sockets"`
							Cores   int `json:"cores"`
							Threads int `json:"threads"`
						} `json:"cpu"`
						Memory struct {
							Guest string `json:"guest"`
						} `json:"memory"`
					} `json:"domain"`
					Volumes []struct {
						PVC struct {
							Name string `json:"claimName"`
						} `json:"persistentVolumeClaim"`
					} `json:"volumes"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return VMSize{}, nil
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return VMSize{}, fmt.Errorf("decode VM %s: %w", vm, err)
	}
	spec := v.Spec.Template.Spec
	cpu := spec.Domain.CPU
	size := VMSize{Mem: spec.Domain.Memory.Guest, SSHKey: v.Metadata.Annotations["corral.bootc/ssh-key"]}
	if cpu.Sockets+cpu.Cores+cpu.Threads > 0 {
		size.CPU = max(cpu.Sockets, 1) * max(cpu.Cores, 1) * max(cpu.Threads, 1)
	}
	for _, volume := range spec.Volumes {
		if volume.PVC.Name == "" {
			continue
		}
		out, err := run("kubectl", "get", "pvc", volume.PVC.Name, "-n", namespace, "-o", "json")
		if err != nil {
			return VMSize{}, fmt.Errorf("read the disk of %s: %w", vm, err)
		}
		var pvc struct {
			Spec struct {
				Class     string `json:"storageClassName"`
				Resources struct {
					Requests map[string]string `json:"requests"`
				} `json:"resources"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(out, &pvc); err != nil {
			return VMSize{}, fmt.Errorf("decode the disk of %s: %w", vm, err)
		}
		size.Disk, size.StorageClass = pvc.Spec.Resources.Requests["storage"], pvc.Spec.Class
		break
	}
	return size, nil
}

// VMNames lists the VMs of a namespace. An error is not an empty list: a build
// under a name that is in use would write over its disk.
func VMNames(namespace string) (map[string]bool, error) {
	out, err := run("kubectl", "get", "vm", "-n", namespace, "-o", "name")
	if err != nil {
		return nil, fmt.Errorf("list the VMs of ns/%s: %w", namespace, err)
	}
	names := map[string]bool{}
	for _, line := range strings.Fields(string(out)) {
		names[line[strings.LastIndex(line, "/")+1:]] = true
	}
	return names, nil
}

// UpdatePool makes golden the template of an ephemeral pool. It touches no
// member that somebody holds, except for the mark that says what comes next.
// When it fails half way, run it again: it goes on where it stopped.
func UpdatePool(namespace, pool, golden string) (PoolUpdate, error) {
	template, err := TemplateOf(namespace, pool)
	if err != nil {
		return PoolUpdate{}, err
	}
	if !template.Ephemeral {
		return PoolUpdate{}, fmt.Errorf("pool %q: %w", pool, ErrPersistentPool)
	}
	names, err := VMNames(namespace)
	if err != nil {
		return PoolUpdate{}, err
	}
	if !names[golden] {
		return PoolUpdate{}, fmt.Errorf("template VM %q not found in ns/%s", golden, namespace)
	}
	config, err := SettingsOf(namespace, pool) // before anything changes
	if err != nil {
		return PoolUpdate{}, err
	}
	done, err := updateMembers(namespace, pool, golden)
	if config.Found {
		// The marks changed, also when some members could not be made again.
		_, recordErr := ChangeSettings(namespace, pool, func(s *PoolSettings) error {
			s.Source.From = golden
			return nil
		})
		err = errors.Join(err, recordErr)
		reportPool(namespace, pool, "update", err)
	}
	return done, err
}

func updateMembers(namespace, pool, golden string) (PoolUpdate, error) {
	// All marks first: from here on, each release takes the new template.
	if err := markPoolGolden(namespace, pool, golden); err != nil {
		return PoolUpdate{}, err
	}
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return PoolUpdate{}, err
	}
	spec := memberSpec{pool: pool, golden: golden, home: homeMark(items), accounts: accountsMark(items), settings: settingsMark(items), rules: rulesMark(items), ephemeral: true}
	var done PoolUpdate
	var errs []error
	seen := map[string]bool{}
	for {
		joined := 0
		for _, v := range items {
			name := v.Metadata.Name
			if seen[name] {
				continue
			}
			seen[name] = true
			joined++
			if v.Metadata.Annotations[annoMadeFrom] == golden {
				done.Current = append(done.Current, name)
				continue
			}
			renewed, err := renewFreeMember(namespace, spec, v)
			switch {
			case err != nil:
				errs = append(errs, err)
			case renewed:
				done.Renewed = append(done.Renewed, name)
			default:
				done.Later = append(done.Later, name)
			}
		}
		if joined == 0 {
			break
		}
		// Again, because a release that began before the marks may have written
		// the old template back, and a clone that began before them may have
		// joined the pool since the list was made.
		if err := markPoolGolden(namespace, pool, golden); err != nil {
			errs = append(errs, err)
			break
		}
		if items, err = listPoolVMs(namespace, pool); err != nil {
			errs = append(errs, err)
			break
		}
	}
	return done, errors.Join(errs...)
}

// markPoolGolden writes golden on the members of pool, and on the claims that
// have a mark from a release that failed: that mark wins over the member's.
func markPoolGolden(namespace, pool, golden string) error {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return err
	}
	for _, v := range items {
		if v.Metadata.Annotations[annoGolden] == golden {
			continue
		}
		_, err := run("kubectl", "annotate", "vm", v.Metadata.Name, "-n", namespace, annoGolden+"="+golden, "--overwrite")
		if err != nil {
			return fmt.Errorf("write the new template on %s: %w", v.Metadata.Name, err)
		}
	}
	for range 5 { // the broker writes to the Leases too
		leases, err := poolLeases(namespace, pool)
		if err != nil {
			return err
		}
		again := false
		for _, l := range leases {
			if g := l.Metadata.Annotations[annoGolden]; g != "" && g != golden {
				l.Metadata.Annotations[annoGolden] = golden
				again = !updateLease(namespace, l) || again
			}
		}
		if !again {
			return nil
		}
	}
	return fmt.Errorf("the claims of pool %q keep changing, try again", pool)
}

// poolLeases lists the claims and reservations on the members of a VM pool.
func poolLeases(namespace, pool string) ([]lease, error) {
	return leasesOfPool(runner, namespace, pool)
}

func leasesOfPool(r shell.Runner, namespace, pool string) ([]lease, error) {
	out, err := r.Run("kubectl", "get", "lease", "-n", namespace, "-l", labelPool+"="+pool, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("list the claims of pool %q: %w", pool, err)
	}
	var res struct {
		Items []lease `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("decode the claims of pool %q: %w", pool, err)
	}
	return res.Items, nil
}

// reserveMember takes a member that nobody holds, with the same reservation as
// an update program (docs/vdi.md), so nobody gets a desktop that is about to go.
// The marks on it let `corral vdi unassign` repair the member when this stops
// half way. ok is false when somebody has the member.
func reserveMember(namespace, member string, spec memberSpec) (l lease, ok bool, err error) {
	ref := reservationRef(namespace, member, spec)
	now := time.Now().UTC()
	created, current, err := createLease(ref, PoolUpdateHolder, claimDuration, now)
	if err != nil {
		return lease{}, false, err
	}
	if !created {
		if current.Spec.HolderIdentity != PoolUpdateHolder {
			return lease{}, false, nil
		}
		if !leaseExpired(current, now) || !replaceLease(ref, PoolUpdateHolder, claimDuration, now, current.Metadata.ResourceVersion) {
			return lease{}, false, fmt.Errorf("%s is being made again; if that stopped, run: corral vdi unassign %s", member, member)
		}
	}
	l, err = readLease(namespace, leaseName(member))
	if err == nil && l.Spec.HolderIdentity != PoolUpdateHolder {
		err = fmt.Errorf("the reservation of %s has another holder", member)
	}
	return l, err == nil, err
}

// reservationRef is the Lease of a reservation, with the marks of the member.
func reservationRef(namespace, member string, spec memberSpec) leaseRef {
	ref := leaseRef{Namespace: namespace, Name: leaseName(member),
		Labels:      map[string]string{labelReserved: member, labelPool: spec.pool},
		Annotations: map[string]string{}}
	marks := spec.marks()
	marks[annoLeaving] = spec.leaving
	for key, mark := range marks {
		if mark != "" {
			ref.Annotations[key] = mark
		}
	}
	return ref
}

// renewFreeMember makes a free member again from the template. renewed is false
// when somebody has it.
func renewFreeMember(namespace string, spec memberSpec, v vmListItem) (renewed bool, err error) {
	name := v.Metadata.Name
	if assignedIdentity(v) != "" {
		return false, nil
	}
	l, ok, err := reserveMember(namespace, name, spec)
	if err != nil || !ok {
		return false, err
	}
	if err := recycleVM(namespace, name, spec, true, poolCloneTimeout); err != nil {
		return false, fmt.Errorf("make %s again from %q: %w (nobody can claim it now; repair it with: corral vdi unassign %s)", name, spec.golden, err, name)
	}
	if err := deleteLease(namespace, leaseName(name), l.Metadata.ResourceVersion); err != nil {
		return false, fmt.Errorf("give %s back: %w (run: corral vdi unassign %s)", name, err, name)
	}
	return true, nil
}

// reservedIdentity reports the names that Corral itself uses as a holder.
func reservedIdentity(identity string) bool {
	return slices.Contains([]string{CTReconcilerHolder, PoolUpdateHolder}, identity)
}

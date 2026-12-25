package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

// updateHolder holds a free member while a pool update recreates it. Its Lease
// is a reservation (labelReserved), so the broker does not take it for a
// session. It stays after a failed recreate, and the next update finds it.
const updateHolder = "corral-vdi/update"

// reservedIdentity reports a Lease holder name that no user may have.
func reservedIdentity(identity string) bool {
	return identity == CTReconcilerHolder || identity == updateHolder
}

// listUpdateLeases lists the members of pool that an update holds.
func listUpdateLeases(namespace, pool string) ([]lease, error) {
	out, err := run("kubectl", "get", "lease", "-n", namespace, "-l", labelPool+"="+pool+","+labelReserved, "-o", "json")
	if err != nil {
		return nil, err
	}
	var res struct {
		Items []lease `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("decode update leases: %w", err)
	}
	return slices.DeleteFunc(res.Items, func(l lease) bool { return l.Spec.HolderIdentity != updateHolder }), nil
}

// CheckRepoint reports whether pool can change its golden VM. Only the
// members of an ephemeral pool are ever cloned again. A member that a failed
// recreate lost is not listed, but its Lease still records a golden VM.
func CheckRepoint(namespace, pool string) error {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return err
	}
	for _, v := range items {
		if v.Metadata.Labels[labelMode] == PoolModeEphemeral {
			return nil
		}
	}
	claims, err := listClaimLeases(namespace)
	if err != nil {
		return err
	}
	held, err := listUpdateLeases(namespace, pool)
	if err != nil {
		return err
	}
	for _, l := range append(claims, held...) {
		if l.Metadata.Labels[labelPool] == pool && l.Metadata.Annotations[annoGolden] != "" {
			return nil
		}
	}
	if len(items) == 0 {
		return fmt.Errorf("%w: %q has no members in ns/%s", ErrPoolNotFound, pool, namespace)
	}
	return fmt.Errorf("pool %q is persistent: its members keep their disks", pool)
}

// RepointPool makes golden the template of an ephemeral pool. A free member is
// recreated now. A claimed member keeps its VM and is recreated at its next
// release. The error names every free member that still has the old image. It
// is safe to run again after an error.
func RepointPool(namespace, pool, golden string) error {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return err
	}
	var errs []error
	var free []string
	for _, v := range items {
		if v.Metadata.Labels[labelMode] != PoolModeEphemeral {
			continue
		}
		name := v.Metadata.Name
		if err := markEphemeral(namespace, name, golden); err != nil {
			// A release that runs now can have deleted the VM. Its Lease,
			// marked below, then carries the new golden VM.
			if _, found, getErr := getVM(namespace, name); found || getErr != nil {
				errs = append(errs, fmt.Errorf("%s: %w", name, err))
			}
		}
		if assignedIdentity(v) == "" {
			free = append(free, name)
		}
	}
	errs = append(errs, markClaims(namespace, pool, golden))

	// Also the members that an earlier run could not recreate.
	held, err := listUpdateLeases(namespace, pool)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, l := range held {
		if name := l.Metadata.Labels[labelReserved]; !slices.Contains(free, name) {
			free = append(free, name)
		}
	}
	for _, name := range free {
		if err := recreateFree(namespace, pool, name, golden); err != nil {
			errs = append(errs, fmt.Errorf("%s keeps the old image: %w", name, err))
		}
	}
	// Recreating takes minutes, and users can claim members meanwhile.
	errs = append(errs, markClaims(namespace, pool, golden))
	return errors.Join(errs...)
}

// recreateFree holds an unclaimed member and recreates it from golden,
// whatever its power state: it has no session.
func recreateFree(namespace, pool, member, golden string) error {
	ref := leaseRef{
		Namespace: namespace, Name: leaseName(member),
		Labels:      map[string]string{labelPool: pool, labelReserved: member},
		Annotations: map[string]string{annoGolden: golden},
	}
	created, current, err := createLease(ref, updateHolder, claimDuration, time.Now().UTC())
	if err != nil {
		return err
	}
	if !created {
		if holder := current.Spec.HolderIdentity; holder != updateHolder {
			return fmt.Errorf("%q holds its Lease", holder)
		}
		if err := setLeaseGolden(namespace, ref.Name, golden); err != nil {
			return err
		}
	}
	return Release(namespace, member, updateHolder)
}

// markClaims records golden on the Lease of every claim in pool. The Lease
// overrides the VM's annotation at a release, and a release that runs now
// reads it again after its clone.
func markClaims(namespace, pool, golden string) error {
	leases, err := listClaimLeases(namespace)
	if err != nil {
		return err
	}
	var errs []error
	for _, l := range leases {
		if l.Metadata.Labels[labelPool] == pool && l.Metadata.Labels[labelCTPool] == "" {
			errs = append(errs, setLeaseGolden(namespace, l.Metadata.Name, golden))
		}
	}
	return errors.Join(errs...)
}

// setLeaseGolden writes golden on a Lease. The broker writes to Leases too, so
// a lost race is tried again. A Lease that is gone needs no mark.
func setLeaseGolden(namespace, name, golden string) error {
	for range 5 {
		l, found, err := findLease(namespace, name)
		if err != nil || !found || l.Metadata.Annotations[annoGolden] == golden {
			return err
		}
		if l.Metadata.Annotations == nil {
			l.Metadata.Annotations = map[string]string{}
		}
		l.Metadata.Annotations[annoGolden] = golden
		if updateLease(namespace, l) {
			return nil
		}
	}
	return fmt.Errorf("lease %s keeps changing", name)
}

// sameClaim reports that two reads of a Lease show one claim.
func sameClaim(a, b lease) bool {
	return a.Spec.HolderIdentity == b.Spec.HolderIdentity && a.Spec.AcquireTime == b.Spec.AcquireTime
}

// endRecycledClaim deletes the Lease l of a member that was just recreated
// from golden. A pool update can change the golden VM during the clone; the
// member is then recreated again.
func endRecycledClaim(namespace, member, pool, golden string, l lease, timeout time.Duration) error {
	var err error
	for range 3 {
		current, readErr := readLease(namespace, l.Metadata.Name)
		switch {
		case readErr != nil && isNotFound(nil, readErr):
			return nil
		case readErr != nil:
			return fmt.Errorf("read claim lease: %w", readErr)
		case !sameClaim(current, l):
			return fmt.Errorf("the claim changed")
		}
		if next := current.Metadata.Annotations[annoGolden]; next != "" && next != golden {
			golden, err = next, fmt.Errorf("the golden VM keeps changing")
			exists := kubevirt.NewClient(namespace).VMExists(member)
			if err := recycleVM(namespace, member, pool, golden, exists, timeout); err != nil {
				return fmt.Errorf("recreate from %q: %w", golden, err)
			}
			continue
		}
		if err = deleteLease(namespace, l.Metadata.Name, current.Metadata.ResourceVersion); err == nil {
			return nil
		}
	}
	return fmt.Errorf("delete claim lease: %w", err)
}

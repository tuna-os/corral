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

// poolClaimLeases lists the claims on the VM members of pool, also those of
// members whose VM is gone.
func poolClaimLeases(namespace, pool string) ([]lease, error) {
	leases, err := listClaimLeases(namespace)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(leases, func(l lease) bool {
		return l.Metadata.Labels[labelPool] != pool || l.Metadata.Labels[labelCTPool] != ""
	}), nil
}

// CheckRepoint reports whether pool can change its golden VM. Only the
// members of an ephemeral pool are ever cloned again. A failed recreate can
// take the mode label from a member, or delete it. A pool with no ephemeral
// member therefore passes only when an update holds every member that is left,
// or when no member is left and a Lease records a golden VM. A claim alone
// proves nothing about a listed member: it can be from a deleted pool.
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
	held, err := listUpdateLeases(namespace, pool)
	if err != nil {
		return err
	}
	if len(items) > 0 {
		for _, v := range items {
			if !slices.ContainsFunc(held, func(l lease) bool { return l.Metadata.Labels[labelReserved] == v.Metadata.Name }) {
				return fmt.Errorf("pool %q is persistent: its members keep their disks", pool)
			}
		}
		return nil
	}
	claims, err := poolClaimLeases(namespace, pool)
	if err != nil {
		return err
	}
	if len(held) > 0 || slices.ContainsFunc(claims, func(l lease) bool { return l.Metadata.Annotations[annoGolden] != "" }) {
		return nil
	}
	return fmt.Errorf("%w: %q has no members in ns/%s", ErrPoolNotFound, pool, namespace)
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
	recreate := func(names []string) {
		for _, name := range names {
			if err := recreateFree(namespace, pool, name, golden); err != nil {
				errs = append(errs, fmt.Errorf("%s keeps the old image: %w", name, err))
			}
		}
	}
	recreate(free)
	// A release can finish before the update marks its Lease, and leave a
	// free member with the old image.
	released, err := releasedMembers(namespace, pool, free)
	errs = append(errs, err)
	recreate(released)
	// Recreating takes minutes, and users can claim members meanwhile.
	errs = append(errs, markClaims(namespace, pool, golden))
	return errors.Join(errs...)
}

// releasedMembers lists the ephemeral members of pool that are free now and
// are not in tried: their claim ended during the update. The annotation of
// such a VM does not show which image it has, so all of them are recreated.
func releasedMembers(namespace, pool string, tried []string) ([]string, error) {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, v := range items {
		name := v.Metadata.Name
		if v.Metadata.Labels[labelMode] != PoolModeEphemeral || assignedIdentity(v) != "" || slices.Contains(tried, name) {
			continue
		}
		l, found, err := findLease(namespace, leaseName(name))
		if err != nil {
			return names, fmt.Errorf("%s: %w", name, err)
		}
		// A claimed member changes at its release.
		if !found || l.Metadata.Labels[labelVDIMember] == "" {
			names = append(names, name)
		}
	}
	return names, nil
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
// reads it again after its clone. The Lease of a persistent member gets no
// golden VM, because a release would then delete the member's disks. A member
// that already has one on its Lease lost its mode label in a failed recreate.
func markClaims(namespace, pool, golden string) error {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return err
	}
	persistent := map[string]bool{} // by Lease name
	for _, v := range items {
		if v.Metadata.Labels[labelMode] != PoolModeEphemeral {
			persistent[leaseName(v.Metadata.Name)] = true
		}
	}
	leases, err := poolClaimLeases(namespace, pool)
	if err != nil {
		return err
	}
	var errs []error
	for _, l := range leases {
		if persistent[l.Metadata.Name] && l.Metadata.Annotations[annoGolden] == "" {
			continue
		}
		errs = append(errs, setLeaseGolden(namespace, l.Metadata.Name, golden))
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

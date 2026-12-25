package vdi

import (
	"fmt"
	"strings"
)

// updateHolder claims a free member while a pool update recreates it, so no
// user can claim a desktop that is about to be deleted.
const updateHolder = "corral-vdi-update"

// CheckRepoint reports whether pool can change its golden VM. Only the
// members of an ephemeral pool are ever cloned again.
func CheckRepoint(namespace, pool string) error {
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return fmt.Errorf("%w: %q has no members in ns/%s", ErrPoolNotFound, pool, namespace)
	}
	_, ephemeral, err := poolGolden(namespace, pool)
	if err == nil && !ephemeral {
		err = fmt.Errorf("pool %q is persistent: its members keep their disks", pool)
	}
	return err
}

// RepointPool makes golden the template of an ephemeral pool. A free, stopped
// member is recreated now. Every other member keeps its VM and is recreated at
// its next release. It is safe to run again after an error.
func RepointPool(namespace, pool, golden string) error {
	// A claim that records a golden VM (after a failed recycle) overrides the
	// member's annotation, so it must change too.
	leases, err := listClaimLeases(namespace)
	if err != nil {
		return err
	}
	for _, l := range leases {
		if l.Metadata.Labels[labelPool] != pool || l.Metadata.Annotations[annoGolden] == "" {
			continue
		}
		if _, err := markLeaseEphemeral(namespace, l, golden); err != nil {
			return err
		}
	}
	items, err := listPoolVMs(namespace, pool)
	if err != nil {
		return err
	}
	for _, v := range items {
		if v.Metadata.Labels[labelMode] != PoolModeEphemeral {
			continue
		}
		if err := markEphemeral(namespace, v.Metadata.Name, golden); err != nil {
			return err
		}
	}
	for _, v := range items {
		who := assignedIdentity(v)
		if v.Metadata.Labels[labelMode] != PoolModeEphemeral || (who != "" && who != updateHolder) ||
			!strings.EqualFold(v.Status.PrintableStatus, "Stopped") {
			continue
		}
		acquired, err := acquireLease(namespace, pool, v.Metadata.Name, updateHolder)
		if err != nil {
			return err
		}
		if !acquired {
			continue
		}
		if err := Release(namespace, v.Metadata.Name, updateHolder); err != nil {
			return err
		}
	}
	return nil
}

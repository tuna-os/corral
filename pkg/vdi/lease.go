package vdi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The claim primitive (#226): one coordination.k8s.io Lease per pool
// member. Creating the Lease is first-writer-wins; every later transition
// (takeover of an expired claim, release) is preconditioned on the Lease's
// resourceVersion, so two writers can never both succeed.

const labelVDIMember = "corral.dev/vdi-member"

// The contract with a program that updates desktops (docs/vdi.md). It takes a
// free member with a Lease that has labelReserved, and talks to the holder of a
// used one through the annotations on the holder's Lease.
const (
	labelReserved   = "corral.dev/vdi-reserved"
	annoUpdateReady = "corral.dev/vdi-update-ready"
	annoUpdateNow   = "corral.dev/vdi-update-now"
	annoUpdateBy    = "corral.dev/vdi-update-by"
)

type lease struct {
	Metadata struct {
		Name            string            `json:"name"`
		UID             string            `json:"uid,omitempty"`
		ResourceVersion string            `json:"resourceVersion"`
		Labels          map[string]string `json:"labels,omitempty"`
		Annotations     map[string]string `json:"annotations,omitempty"`
	} `json:"metadata"`
	Spec struct {
		HolderIdentity       string `json:"holderIdentity"`
		AcquireTime          string `json:"acquireTime"`
		RenewTime            string `json:"renewTime"`
		LeaseDurationSeconds int32  `json:"leaseDurationSeconds"`
	} `json:"spec"`
}

// leaseRef names one member's Lease and the labels it carries.
// Annotations is set only when a holder renews its own expired claim and
// the old Lease carries a mark that the new one must keep.
type leaseRef struct {
	Namespace   string
	Name        string
	Labels      map[string]string
	Annotations map[string]string
}

func leaseName(member string) string { return leasePrefix + member }

// leaseTimeLayout is the MicroTime wire format of a Lease's acquireTime and
// renewTime (RFC3339Micro in k8s.io/apimachinery). The API server rejects
// any other number of fractional digits, so RFC3339Nano fails.
const leaseTimeLayout = "2006-01-02T15:04:05.000000Z07:00"

func leaseTime(t time.Time) string { return t.UTC().Format(leaseTimeLayout) }

// vmLeaseRef is the Lease of a VM-backed pool member.
func vmLeaseRef(namespace, pool, member string) leaseRef {
	return leaseRef{Namespace: namespace, Name: leaseName(member), Labels: map[string]string{labelPool: pool, labelVDIMember: member}}
}

func leaseExpired(l lease, now time.Time) bool {
	if l.Spec.HolderIdentity == "" || l.Spec.RenewTime == "" || l.Spec.LeaseDurationSeconds <= 0 {
		return true
	}
	renewed, err := time.Parse(time.RFC3339Nano, l.Spec.RenewTime)
	return err != nil || now.After(renewed.Add(time.Duration(l.Spec.LeaseDurationSeconds)*time.Second))
}

func leaseManifest(ref leaseRef, holder string, duration time.Duration, now time.Time, resourceVersion string) []byte {
	metadata := map[string]any{"name": ref.Name, "namespace": ref.Namespace, "labels": ref.Labels}
	if len(ref.Annotations) > 0 {
		metadata["annotations"] = ref.Annotations
	}
	if resourceVersion != "" {
		metadata["resourceVersion"] = resourceVersion
	}
	data, err := json.Marshal(map[string]any{
		"apiVersion": "coordination.k8s.io/v1", "kind": "Lease", "metadata": metadata,
		"spec": map[string]any{
			"holderIdentity": holder, "acquireTime": leaseTime(now),
			"renewTime": leaseTime(now), "leaseDurationSeconds": int32(duration.Seconds()),
		},
	})
	if err != nil {
		panic(err)
	}
	return data
}

// createLease attempts the first-writer-wins creation. When the Lease
// already exists it returns created=false with the current Lease so the
// caller can decide whether a takeover is allowed.
func createLease(ref leaseRef, holder string, duration time.Duration, now time.Time) (bool, lease, error) {
	for try := 1; ; try++ {
		_, err := runner.RunStdin(string(leaseManifest(ref, holder, duration, now, "")), "kubectl", "create", "-f", "-")
		if err == nil {
			return true, lease{}, nil
		}
		current, getErr := readLease(ref.Namespace, ref.Name)
		if getErr == nil {
			return false, current, nil
		}
		// The Lease that was in the way can go before the read: a broker that
		// made this member gives it back in that moment.
		if try == 3 || !strings.Contains(getErr.Error(), "(NotFound)") {
			return false, lease{}, fmt.Errorf("claim %s: lease create failed (%v); read failed: %w", ref.Name, err, getErr)
		}
	}
}

// replaceLease is a compare-and-swap on resourceVersion. Any failure is
// reported as a lost race (false), never as success.
func replaceLease(ref leaseRef, holder string, duration time.Duration, now time.Time, resourceVersion string) bool {
	_, err := runner.RunStdin(string(leaseManifest(ref, holder, duration, now, resourceVersion)), "kubectl", "replace", "-f", "-")
	return err == nil
}

// updateLease writes l back with its labels and annotations, preconditioned
// on its resourceVersion. A lost race returns false, never success.
func updateLease(namespace string, l lease) bool {
	data, err := json.Marshal(map[string]any{
		"apiVersion": "coordination.k8s.io/v1", "kind": "Lease",
		"metadata": map[string]any{
			"name": l.Metadata.Name, "namespace": namespace, "resourceVersion": l.Metadata.ResourceVersion,
			"labels": l.Metadata.Labels, "annotations": l.Metadata.Annotations,
		},
		"spec": l.Spec,
	})
	if err != nil {
		panic(err)
	}
	_, err = runner.RunStdin(string(data), "kubectl", "replace", "-f", "-")
	return err == nil
}

// deleteLease removes a Lease only if it still has resourceVersion.
// `kubectl delete` has no precondition flag, so this sends DeleteOptions
// with a resourceVersion precondition through the raw API. A Lease that is
// already gone counts as deleted.
func deleteLease(namespace, name, resourceVersion string) error {
	body, err := json.Marshal(map[string]any{
		"kind": "DeleteOptions", "apiVersion": "v1",
		"preconditions": map[string]string{"resourceVersion": resourceVersion},
	})
	if err != nil {
		return err
	}
	path := "/apis/coordination.k8s.io/v1/namespaces/" + namespace + "/leases/" + name
	out, err := runner.RunStdin(string(body), "kubectl", "delete", "--raw", path, "-f", "-")
	if err != nil && !isNotFound(out, err) {
		return fmt.Errorf("delete lease %s: %w", name, err)
	}
	return nil
}

func readLease(namespace, name string) (lease, error) {
	out, err := run("kubectl", "get", "lease", name, "-n", namespace, "-o", "json")
	if err != nil {
		return lease{}, err
	}
	var l lease
	if err := json.Unmarshal(out, &l); err != nil {
		return lease{}, fmt.Errorf("decode claim lease: %w", err)
	}
	return l, nil
}

// findLease is readLease that reports an absent Lease as found=false
// instead of an error.
func findLease(namespace, name string) (lease, bool, error) {
	out, err := run("kubectl", "get", "lease", name, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return lease{}, false, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return lease{}, false, nil
	}
	var l lease
	if err := json.Unmarshal(out, &l); err != nil {
		return lease{}, false, fmt.Errorf("decode claim lease: %w", err)
	}
	return l, true, nil
}

func isNotFound(out []byte, err error) bool {
	msg := strings.ToLower(string(out))
	if err != nil {
		msg += " " + strings.ToLower(err.Error())
	}
	return strings.Contains(msg, "notfound") || strings.Contains(msg, "not found")
}

// acquireLease uses Lease creation as a first-writer-wins primitive. The
// holder renews its own expired Lease with a compare-and-swap on its
// resourceVersion.
//
// An expired Lease of another identity is never taken over. The member
// behind it did not go through a release: the VM can still run the
// holder's session, and an ephemeral member still has the holder's disks.
// Only a release stops or recreates the member, so only a release (the
// holder's, or an administrator's) ends the claim. CT pools have the same
// rule.
func acquireLease(namespace, pool, member, identity string) (bool, error) {
	acquired, _, err := acquireMarkedLease(namespace, pool, member, identity, nil)
	return acquired, err
}

// acquireMarkedLease is acquireLease with marks on the Lease: what the pool has
// for its people. An empty mark is not written. fresh reports a new claim, not
// one that identity had before.
func acquireMarkedLease(namespace, pool, member, identity string, marks map[string]string) (acquired, fresh bool, err error) {
	now := time.Now().UTC()
	ref := vmLeaseRef(namespace, pool, member)
	ref.Annotations = map[string]string{}
	for key, mark := range marks {
		if mark != "" {
			ref.Annotations[key] = mark
		}
	}
	created, current, err := createLease(ref, identity, claimDuration, now)
	if err != nil || created {
		return created, created, err
	}
	if holder := current.Spec.HolderIdentity; holder != "" && holder != identity {
		return false, false, nil
	}
	if mark := parseReleaseMark(current.Metadata.Annotations[annoRelease]); mark.Asked() {
		return false, false, fmt.Errorf("%s: %w", member, mark.Busy())
	}
	if !leaseExpired(current, now) {
		return true, false, nil
	}
	// A release that failed after it began to recreate the member left the
	// golden VM on the Lease. Keep it, or the next release takes the new
	// clone for a persistent member and keeps its disks. The other marks
	// are there for the same reason.
	for _, key := range []string{annoGolden, annoWipe, annoHome, annoAccounts, annoSettings} {
		if mark := current.Metadata.Annotations[key]; mark != "" {
			ref.Annotations[key] = mark
		}
	}
	return replaceLease(ref, identity, claimDuration, now, current.Metadata.ResourceVersion), false, nil
}

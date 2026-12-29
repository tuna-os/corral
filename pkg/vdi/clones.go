package vdi

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

// vmClone is one VirtualMachineClone.
type vmClone struct {
	Metadata struct {
		Created time.Time `json:"creationTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Source struct {
			Name string `json:"name"`
		} `json:"source"`
	} `json:"spec"`
	Status struct {
		Phase    string `json:"phase"`
		Snapshot string `json:"snapshotName"`
		Restore  string `json:"restoreName"`
	} `json:"status"`
}

// clonesInto lists the clones that make the VM name, the oldest first.
func clonesInto(ns, name string) ([]vmClone, error) {
	out, err := run("kubectl", "get", "vmclone", "-n", ns, "-l", kubevirt.VMLabel+"="+name, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("list the clones of %s: %w", name, err)
	}
	var list struct {
		Items []vmClone `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("decode the clones of %s: %w", name, err)
	}
	slices.SortStableFunc(list.Items, func(a, b vmClone) int { return a.Metadata.Created.Compare(b.Metadata.Created) })
	return list.Items, nil
}

// newestCloneFailure says why the newest clone into the VM name can never make it. It
// is empty while it still can, and after an error: the caller asks again.
func newestCloneFailure(ns, name string) string {
	clones, err := clonesInto(ns, name)
	if err != nil || len(clones) == 0 {
		return ""
	}
	return clones[len(clones)-1].failure(ns)
}

// failure says why the clone can never end well. KubeVirt leaves a clone in progress
// for ever when its snapshot or its restore has failed, so this looks at those too.
func (c vmClone) failure(ns string) string {
	switch {
	case c.Status.Phase == "Failed":
		return "see kubectl describe vmclone -n " + ns
	case c.Status.Phase == "Succeeded":
		return ""
	}
	if name := c.Status.Restore; name != "" {
		return stepFailure(ns, "vmrestore", name)
	}
	if name := c.Status.Snapshot; name != "" {
		return stepFailure(ns, "vmsnapshot", name)
	}
	return ""
}

// stepFailure says why a snapshot or a restore has failed for good. KubeVirt tries
// again after other errors, so those do not count.
func stepFailure(ns, kind, name string) string {
	out, err := run("kubectl", "get", kind, name, "-n", ns, "-o", "json")
	if err != nil {
		return ""
	}
	var step struct {
		Status struct {
			Phase string `json:"phase"` // of a snapshot. A restore has none
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if json.Unmarshal(out, &step) != nil {
		return ""
	}
	failed, why := step.Status.Phase == "Failed", step.Status.Error.Message
	for _, c := range step.Status.Conditions {
		if c.Type == "Failure" && c.Status == "True" {
			failed, why = true, cmp.Or(why, c.Reason)
		}
	}
	if !failed {
		return ""
	}
	what := map[string]string{"vmsnapshot": "the snapshot of the template failed", "vmrestore": "the disks could not be made from the snapshot"}[kind]
	return fmt.Sprintf("%s: %s (%s %s in ns/%s)", what, cmp.Or(why, "no reason given"), kind, name, ns)
}

// cloneRuns reports whether one clone from golden is about to make member. One that
// is older than poolCloneTimeout is stuck and does not count, and neither does one
// that can only fail. Two would disturb each other, so then none counts.
func cloneRuns(namespace, golden, member string) (bool, error) {
	clones, err := clonesInto(namespace, member)
	if err != nil || len(clones) != 1 {
		return false, err
	}
	c := clones[0]
	return c.Spec.Source.Name == golden && c.Status.Phase != "Succeeded" &&
		time.Since(c.Metadata.Created) < poolCloneTimeout && c.failure(namespace) == "", nil
}

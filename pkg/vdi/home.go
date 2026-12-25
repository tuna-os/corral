// Home disks: one PVC for each person and VM pool, which follows the person
// from desktop to desktop. Nothing here deletes a home PVC, and it carries
// neither the labels nor a name that VM delete or `corral gc` collect.
package vdi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
)

const (
	// annoHomeSize marks the members (and recycling claims) of a pool with
	// home disks, and holds the size of a new disk.
	annoHomeSize  = "corral.dev/vdi-home-size"
	labelHomePool = "corral.dev/vdi-home-pool"
	// annoHomeHolderUID is on the Lease of a home disk: the UID of the VM
	// that holds it. A VM made again under the same name has another one.
	annoHomeHolderUID = "corral.dev/vdi-home-holder-uid"
	// homeVolume names the volume and disk on a member. It is also the disk
	// serial, so a guest finds it at /dev/disk/by-id/virtio-corral-home.
	homeVolume = "corral-home"
)

var homeSizeRe = regexp.MustCompile(`^[1-9][0-9]*(Mi|Gi|Ti)$`)

// homeName names the PVC of identity in pool, and the Lease that says which
// member may mount it.
func homeName(pool, identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return fmt.Sprintf("corral-vdi-home-%s-%x", pool, sum[:8])
}

// startWithHome starts a claimed member with the holder's home disk attached.
// A member that runs without the disk is stopped first.
func startWithHome(namespace, pool, member, identity, size string, running bool) error {
	client := kubevirt.NewClient(namespace)
	if size != "" {
		home := homeName(pool, identity)
		volumes, err := mountedClaims(namespace, "vm", member)
		if err != nil {
			return err
		}
		if !slices.Equal(volumes[member], []string{home}) {
			if err := attachHome(namespace, pool, member, identity, size); err != nil {
				return fmt.Errorf("attach home disk %s: %w", home, err)
			}
			running = false
		} else if running {
			// The instance can be older than the disk on the VM.
			live, err := mountedClaims(namespace, "vmi", member)
			if err != nil {
				return err
			}
			if !slices.Equal(live[member], []string{home}) {
				if err := stopAndWait(namespace, member); err != nil {
					return err
				}
				running = false
			}
		}
	}
	if running {
		return nil
	}
	return client.StartVM(member)
}

func attachHome(namespace, pool, member, identity, size string) error {
	home := homeName(pool, identity)
	if err := ensureHomePVC(namespace, pool, home, identity, size); err != nil {
		return err
	}
	// The Lease decides between claims that run at the same time.
	if err := acquireHomeLease(namespace, pool, home, member); err != nil {
		return err
	}
	// A desktop that still stops has the disk after its Lease is gone.
	for _, kind := range []string{"vm", "vmi"} {
		users, err := mountedClaims(namespace, kind, "")
		if err != nil {
			return err
		}
		for user, claims := range users {
			if user != member && slices.Contains(claims, home) {
				return fmt.Errorf("the disk is in use by %s; try again after it stops", user)
			}
		}
	}
	if err := stopAndWait(namespace, member); err != nil {
		return err
	}
	return setHomeVolume(namespace, member, home)
}

// mountedClaims lists, for each VM or VMI in namespace (or only the one
// named), the PVC of its home volume, if any.
func mountedClaims(namespace, kind, name string) (map[string][]string, error) {
	args := []string{"get", kind, "-n", namespace, "-o", "json"}
	if name != "" {
		args = []string{"get", kind, name, "-n", namespace, "--ignore-not-found", "-o", "json"}
	}
	out, err := run("kubectl", args...)
	if err != nil {
		return nil, err
	}
	type volumes []struct {
		Name                  string `json:"name"`
		PersistentVolumeClaim struct {
			ClaimName string `json:"claimName"`
		} `json:"persistentVolumeClaim"`
	}
	type object struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Volumes  volumes `json:"volumes"` // VMI
			Template struct {
				Spec struct {
					Volumes volumes `json:"volumes"` // VM
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	var list struct {
		Items []object `json:"items"`
	}
	if name != "" && len(bytes.TrimSpace(out)) == 0 {
		return nil, nil // the object does not exist
	}
	if name != "" {
		list.Items = make([]object, 1)
		err = json.Unmarshal(out, &list.Items[0])
	} else {
		err = json.Unmarshal(out, &list)
	}
	if err != nil {
		return nil, fmt.Errorf("decode %s volumes: %w", kind, err)
	}
	claims := map[string][]string{}
	for _, o := range list.Items {
		for _, v := range append(o.Spec.Volumes, o.Spec.Template.Spec.Volumes...) {
			if v.Name == homeVolume {
				claims[o.Metadata.Name] = append(claims[o.Metadata.Name], v.PersistentVolumeClaim.ClaimName)
			}
		}
	}
	return claims, nil
}

// ensureHomePVC creates the home PVC once. It never changes one that exists.
// It uses the default StorageClass, not the node-local one that Corral
// prefers for VM disks, because the next desktop can be on another node.
func ensureHomePVC(namespace, pool, name, identity, size string) error {
	exists := func() (bool, error) {
		out, err := run("kubectl", "get", "pvc", name, "-n", namespace, "--ignore-not-found", "-o", "name")
		return strings.TrimSpace(string(out)) != "", err
	}
	if found, err := exists(); err != nil || found {
		return err
	}
	pvc := kubevirt.GeneratePVC(name, namespace, size)
	meta := pvc["metadata"].(map[string]any)
	meta["labels"] = map[string]any{labelHomePool: pool}
	meta["annotations"] = map[string]any{annoAssignedTo: identity}
	data, err := json.Marshal(pvc)
	if err != nil {
		return err
	}
	if out, err := runner.RunStdin(string(data), "kubectl", "create", "-f", "-"); err != nil {
		if found, getErr := exists(); getErr != nil || !found {
			return fmt.Errorf("create home PVC: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// acquireHomeLease gives member the right to mount the home disk. It takes
// the right from another member only when the VM that got it no longer
// exists. A new VM with the same name, as in a new pool, is another VM.
func acquireHomeLease(namespace, pool, name, member string) error {
	vm, found, err := getVM(namespace, member)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("VM %s not found", member)
	}
	now := time.Now().UTC()
	ref := leaseRef{
		Namespace: namespace, Name: name, Labels: map[string]string{labelHomePool: pool},
		Annotations: map[string]string{annoHomeHolderUID: vm.Metadata.UID},
	}
	created, current, err := createLease(ref, member, claimDuration, now)
	if err != nil || created {
		return err
	}
	holder, uid := current.Spec.HolderIdentity, current.Metadata.Annotations[annoHomeHolderUID]
	if holder == member {
		if uid == vm.Metadata.UID {
			return nil
		}
	} else {
		other, found, err := getVM(namespace, holder)
		if err != nil {
			return err
		}
		if found && other.Metadata.UID == uid {
			return fmt.Errorf("the disk is in use by %s", holder)
		}
	}
	if !replaceLease(ref, member, claimDuration, now, current.Metadata.ResourceVersion) {
		return fmt.Errorf("the disk is in use by %s", holder)
	}
	return nil
}

// releaseHomeLease ends member's right to mount the home disk.
func releaseHomeLease(namespace, name, member string) error {
	l, found, err := findLease(namespace, name)
	if err != nil || !found || l.Spec.HolderIdentity != member {
		return err
	}
	return deleteLease(namespace, name, l.Metadata.ResourceVersion)
}

// stopAndWait stops member and waits until its instance is gone.
func stopAndWait(namespace, member string) error {
	deadline := time.Now().Add(cloneWaitTimeout)
	for stopped := false; ; stopped = true {
		out, err := run("kubectl", "get", "vmi", member, "-n", namespace, "--ignore-not-found", "-o", "name")
		if err != nil || strings.TrimSpace(string(out)) == "" {
			return err
		}
		if !stopped {
			if err := kubevirt.NewClient(namespace).StopVM(member); err != nil && !isNotRunning(err) {
				return fmt.Errorf("stop %s: %w", member, err)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s did not stop in %s", member, cloneWaitTimeout)
		}
		time.Sleep(clonePollInterval)
	}
}

// setHomeVolume puts the PVC claim on member as its home disk, in place of
// any other. An empty claim only removes the home disk.
func setHomeVolume(namespace, member, claim string) error {
	out, err := run("kubectl", "get", "vm", member, "-n", namespace, "-o", "json")
	if err != nil {
		return err
	}
	// Maps, not structs: the patch replaces both lists and must keep every field.
	var vm struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Spec struct {
					Domain struct {
						Devices struct {
							Disks []map[string]any `json:"disks"`
						} `json:"devices"`
					} `json:"domain"`
					Volumes []map[string]any `json:"volumes"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &vm); err != nil {
		return fmt.Errorf("decode VM %s: %w", member, err)
	}
	spec := vm.Spec.Template.Spec
	isHome := func(m map[string]any) bool { return m["name"] == homeVolume }
	disks := slices.DeleteFunc(spec.Domain.Devices.Disks, isHome)
	volumes := slices.DeleteFunc(spec.Volumes, isHome)
	if claim != "" {
		disks = append(disks, map[string]any{"name": homeVolume, "serial": homeVolume, "disk": map[string]any{"bus": "virtio"}})
		volumes = append(volumes, map[string]any{"name": homeVolume, "persistentVolumeClaim": map[string]any{"claimName": claim}})
	}
	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"resourceVersion": vm.Metadata.ResourceVersion},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"domain": map[string]any{"devices": map[string]any{"disks": disks}}, "volumes": volumes,
		}}},
	})
	if err != nil {
		return err
	}
	_, err = run("kubectl", "patch", "vm", member, "-n", namespace, "--type", "merge", "-p", string(patch))
	return err
}

// markHome records on member that its pool has home disks.
func markHome(namespace, member, size string) error {
	_, err := run("kubectl", "annotate", "vm", member, "-n", namespace, annoHomeSize+"="+size, "--overwrite")
	return err
}

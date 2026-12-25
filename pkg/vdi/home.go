package vdi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/bootc"
	"github.com/tuna-os/corral/pkg/kubevirt"
)

// Home disks (#925). In a pool that has them, each person has one PVC. Corral
// puts it into the VM when the person gets a desktop, and takes it out when the
// claim ends. The VM is off for both: a hotplugged disk could come after the
// person signed in.
//
// Two VMs must never run with one home disk. The PVC says which member has it
// (annoHomeMember), and each change of that mark needs the resourceVersion that
// was read. The order makes two claims at the same time safe, also from two
// programs. A claim
//
//	1. writes the mark,
//	2. looks for any other VM or VMI that has the disk, and stops if there is one,
//	3. writes the disk into its VM,
//	4. reads the mark again, and stops if it moved,
//	5. starts the VM.
//
// Of two claims, the later one to write sees the other in step 2 or 4. A release
// takes the disk away only when the VMI is gone, and clears the mark last. After
// a crash the mark can be too old, never too new. A mark is taken over only when
// its member no longer belongs to the person and no VM has the disk.
//
// Nothing here deletes a home disk except DeleteHome.

const (
	// annoHome is the HomeSettings of the pool, on each member. It is on the
	// claim's Lease too, because a member that is made again loses its marks.
	annoHome = "corral.dev/vdi-home"

	labelHome      = "corral.dev/vdi-home"
	labelHomePool  = "corral.dev/vdi-home-pool"
	annoHomeOwner  = "corral.dev/vdi-home-owner"
	annoHomeMember = "corral.dev/vdi-home-member"

	homePrefix = "corral-home-"
	// homeVolume names the volume and the disk in the VM. The guest finds the
	// disk by its serial, which is the same.
	homeVolume = bootc.HomeDiskSerial
)

// homeStopTimeout is how long a release waits for a VM to end. After that the
// claim and the home disk stay as they are, and the release can be retried.
var homeStopTimeout = 3 * time.Minute

var (
	// ErrHomeBusy refuses a desktop because another one has the home disk.
	ErrHomeBusy = errors.New("the home disk is in use")
	// ErrNoHome is returned for a home disk that does not exist.
	ErrNoHome = errors.New("no such home disk")

	errRunsWithoutHome = errors.New("the desktop runs without your home disk; release it and claim one again")
	errMemberBusy      = errors.New("another start or release of this desktop runs, try again")
)

// HomeSettings say how a pool makes the home disk of a new person.
type HomeSettings struct {
	Size         string `json:"size"`
	StorageClass string `json:"storageClass,omitempty"`
	// AccessMode is ReadWriteOnce if empty. ReadWriteOncePod makes the
	// storage refuse a second VM too, when its driver can.
	AccessMode string `json:"accessMode,omitempty"`
}

var quantity = regexp.MustCompile(`^[1-9][0-9]*(\.[0-9]+)?(Mi|Gi|Ti|Pi|M|G|T|P)$`)

// Validate checks what a person can type wrong.
func (s HomeSettings) Validate() error {
	if !quantity.MatchString(s.Size) {
		return fmt.Errorf("home disk size %q: want a size such as 20Gi", s.Size)
	}
	if !slices.Contains([]string{"", "ReadWriteOnce", "ReadWriteOncePod", "ReadWriteMany"}, s.AccessMode) {
		return fmt.Errorf("home disk access mode %q: want ReadWriteOnce, ReadWriteOncePod or ReadWriteMany", s.AccessMode)
	}
	return nil
}

func (s HomeSettings) mark() string {
	data, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func parseHome(mark string) (HomeSettings, error) {
	var s HomeSettings
	if err := json.Unmarshal([]byte(mark), &s); err != nil {
		return s, fmt.Errorf("read the home disk settings %q: %w", mark, err)
	}
	return s, s.Validate()
}

// homeMark finds the home disk settings of a pool on its members. "" is a pool
// without home disks.
func homeMark(items []vmListItem) string {
	for _, v := range items {
		if mark := v.Metadata.Annotations[annoHome]; mark != "" {
			return mark
		}
	}
	return ""
}

// homeName is the PVC of a person in a pool. It is a hash, because an identity
// is often an e-mail address: not valid as a name, and not for everyone's eyes.
func homeName(pool, identity string) string {
	sum := sha256.Sum256([]byte(pool + "\x00" + identity))
	return homePrefix + hex.EncodeToString(sum[:12])
}

// Home is one home disk.
type Home struct {
	Name         string `json:"name"`
	Namespace    string `json:"namespace"`
	Pool         string `json:"pool"`
	Owner        string `json:"owner"`
	Member       string `json:"member,omitempty"` // the desktop that has it
	Size         string `json:"size"`
	StorageClass string `json:"storageClass,omitempty"`
	Phase        string `json:"phase,omitempty"`
	Created      string `json:"created,omitempty"`

	uid, version string
	marked       bool // it has the label of a home disk
	deleting     bool
}

type pvcItem struct {
	Metadata struct {
		Name              string            `json:"name"`
		Namespace         string            `json:"namespace"`
		UID               string            `json:"uid"`
		ResourceVersion   string            `json:"resourceVersion"`
		CreationTimestamp string            `json:"creationTimestamp"`
		DeletionTimestamp string            `json:"deletionTimestamp"`
		Labels            map[string]string `json:"labels"`
		Annotations       map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		StorageClass string `json:"storageClassName"`
		Resources    struct {
			Requests map[string]string `json:"requests"`
		} `json:"resources"`
	} `json:"spec"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
}

func (p pvcItem) home() Home {
	m := p.Metadata
	return Home{
		Name: m.Name, Namespace: m.Namespace, Pool: m.Labels[labelHomePool], Owner: m.Annotations[annoHomeOwner],
		Member: m.Annotations[annoHomeMember], Size: p.Spec.Resources.Requests["storage"], StorageClass: p.Spec.StorageClass,
		Phase: p.Status.Phase, Created: m.CreationTimestamp,
		uid: m.UID, version: m.ResourceVersion, marked: m.Labels[labelHome] == "true", deleting: m.DeletionTimestamp != "",
	}
}

func getHome(namespace, name string) (Home, bool, error) {
	out, err := run("kubectl", "get", "pvc", name, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return Home{}, false, fmt.Errorf("read home disk %s: %w", name, err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return Home{}, false, nil
	}
	var p pvcItem
	if err := json.Unmarshal(out, &p); err != nil {
		return Home{}, false, fmt.Errorf("decode home disk %s: %w", name, err)
	}
	return p.home(), true, nil
}

// ListHomes lists the home disks of a pool, or of all pools if pool is empty.
func ListHomes(namespace, pool string) ([]Home, error) {
	selector := labelHome + "=true"
	if pool != "" {
		selector += "," + labelHomePool + "=" + pool
	}
	out, err := run("kubectl", "get", "pvc", "-n", namespace, "-l", selector, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("list home disks: %w", err)
	}
	var res struct {
		Items []pvcItem `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("decode home disks: %w", err)
	}
	homes := make([]Home, 0, len(res.Items))
	for _, p := range res.Items {
		homes = append(homes, p.home())
	}
	sort.Slice(homes, func(i, j int) bool {
		if homes[i].Pool != homes[j].Pool {
			return homes[i].Pool < homes[j].Pool
		}
		return homes[i].Owner < homes[j].Owner
	})
	return homes, nil
}

// DeleteHome deletes one home disk with all files on it. It refuses one that a
// desktop has. The API server checks that the disk is still the one that was
// looked at, so a claim at the same moment wins.
func DeleteHome(namespace, name string) error {
	h, found, err := getHome(namespace, name)
	if err != nil {
		return err
	}
	if !found || !h.marked {
		return fmt.Errorf("%w: %s in ns/%s", ErrNoHome, name, namespace)
	}
	if err := homeIsFree(namespace, h, ""); err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"kind": "DeleteOptions", "apiVersion": "v1",
		"preconditions": map[string]string{"uid": h.uid, "resourceVersion": h.version},
	})
	if err != nil {
		return err
	}
	path := "/api/v1/namespaces/" + namespace + "/persistentvolumeclaims/" + name
	if out, err := runner.RunStdin(string(body), "kubectl", "delete", "--raw", path, "-f", "-"); err != nil && !isNotFound(out, err) {
		return fmt.Errorf("delete home disk %s: %w", name, withOutput(out, err))
	}
	return nil
}

// ensureHome returns the home disk of identity, and makes it the first time.
func ensureHome(namespace, pool, identity string, s HomeSettings) (Home, error) {
	name := homeName(pool, identity)
	h, found, err := getHome(namespace, name)
	if err != nil {
		return Home{}, err
	}
	if !found {
		spec := map[string]any{
			"accessModes": []string{either(s.AccessMode, "ReadWriteOnce")}, "volumeMode": "Filesystem",
			"resources": map[string]any{"requests": map[string]string{"storage": s.Size}},
		}
		if s.StorageClass != "" {
			spec["storageClassName"] = s.StorageClass
		}
		// No label of a VM and not corral.dev/managed: with one of them, the
		// delete of a VM or `corral gc` could take the disk.
		data, err := json.Marshal(map[string]any{
			"apiVersion": "v1", "kind": "PersistentVolumeClaim",
			"metadata": map[string]any{
				"name": name, "namespace": namespace,
				"labels":      map[string]string{labelHome: "true", labelHomePool: pool},
				"annotations": map[string]string{annoHomeOwner: identity, annoHomeMember: ""},
			},
			"spec": spec,
		})
		if err != nil {
			return Home{}, err
		}
		out, createErr := runner.RunStdin(string(data), "kubectl", "create", "-f", "-")
		if h, found, err = getHome(namespace, name); err != nil {
			return Home{}, err
		}
		if !found {
			return Home{}, fmt.Errorf("make home disk %s: %w", name, withOutput(out, createErr))
		}
	}
	switch {
	case !h.marked || h.Owner != identity || h.Pool != pool:
		return Home{}, fmt.Errorf("PVC %s in ns/%s is not the home disk of %q in pool %q", name, namespace, identity, pool)
	case h.deleting:
		return Home{}, fmt.Errorf("home disk %s is being deleted, try again when it is gone", name)
	}
	return h, nil
}

func either(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// moveHome writes which member has the disk, provided that the mark is still
// what h says. An answer that got lost counts by what the PVC says.
func moveHome(namespace string, h Home, member string) error {
	was := h.Member
	for range 5 { // Kubernetes writes to the PVC too, for example when it binds
		if h.Member == member {
			return nil
		}
		patch, err := json.Marshal(map[string]any{"metadata": map[string]any{
			"resourceVersion": h.version, "annotations": map[string]string{annoHomeMember: member},
		}})
		if err != nil {
			return err
		}
		_, patchErr := run("kubectl", "patch", "pvc", h.Name, "-n", namespace, "--type", "merge", "-p", string(patch))
		if patchErr == nil {
			return nil
		}
		now, found, err := getHome(namespace, h.Name)
		switch {
		case err != nil:
			return errors.Join(patchErr, err)
		case !found:
			return fmt.Errorf("%w: %s", ErrNoHome, h.Name)
		case now.Member == member:
			return nil
		case now.Member != was:
			return fmt.Errorf("%w: desktop %s just got it", ErrHomeBusy, now.Member)
		case now.version == h.version:
			return fmt.Errorf("mark home disk %s: %w", h.Name, patchErr)
		}
		h = now
	}
	return fmt.Errorf("home disk %s keeps changing, try again", h.Name)
}

// homeIsFree refuses a home disk that a desktop other than member has or can get.
func homeIsFree(namespace string, h Home, member string) error {
	if h.Member != "" && h.Member != member {
		// The claim may be at work between its mark and its VM.
		l, found, err := findLease(namespace, leaseName(h.Member))
		if err != nil {
			return fmt.Errorf("read the claim of %s: %w", h.Member, err)
		}
		if found && l.Spec.HolderIdentity == h.Owner {
			return fmt.Errorf("%w: %s has desktop %s (an admin ends that with: corral vdi unassign %s)", ErrHomeBusy, h.Owner, h.Member, h.Member)
		}
	}
	users, err := homeUsers(namespace, h.Name, member)
	if err == nil && len(users) > 0 {
		err = homeIsOn(users)
	}
	return err
}

// homeIsOn says how to get a disk back that a crash left on a desktop.
func homeIsOn(users []string) error {
	return fmt.Errorf("%w: it is on %s (if nobody uses that desktop, an admin frees the disk with: corral vdi unassign %s)", ErrHomeBusy, strings.Join(users, ", "), users[0])
}

type volumeItem struct {
	Name string `json:"name"`
	PVC  struct {
		ClaimName string `json:"claimName"`
	} `json:"persistentVolumeClaim"`
	DataVolume struct {
		Name string `json:"name"`
	} `json:"dataVolume"`
	Secret struct {
		SecretName string `json:"secretName"`
	} `json:"secret"`
}

// claim is the object that the volume comes from.
func (v volumeItem) claim() string {
	return either(either(v.PVC.ClaimName, v.DataVolume.Name), v.Secret.SecretName)
}

// homeUsers lists the VMs, other than except, that have the claim in their
// definition or run with it.
func homeUsers(namespace, claim, except string) ([]string, error) {
	out, err := run("kubectl", "get", "vm,vmi", "-n", namespace, "-o", "json")
	if err != nil {
		return nil, fmt.Errorf("look for desktops with home disk %s: %w", claim, err)
	}
	var res struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Volumes  []volumeItem `json:"volumes"` // VMI
				Template struct {
					Spec struct {
						Volumes []volumeItem `json:"volumes"` // VM
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("decode the desktops of ns/%s: %w", namespace, err)
	}
	var users []string
	for _, item := range res.Items {
		name := item.Metadata.Name
		if name == except || slices.Contains(users, name) {
			continue
		}
		for _, v := range append(item.Spec.Volumes, item.Spec.Template.Spec.Volumes...) {
			if v.claim() == claim {
				users = append(users, name)
				break
			}
		}
	}
	sort.Strings(users)
	return users, nil
}

// runningVolumes reports whether a member has a VMI, and the volumes of that.
func runningVolumes(namespace, member string) (volumes []volumeItem, exists bool, err error) {
	out, err := run("kubectl", "get", "vmi", member, "-n", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, false, fmt.Errorf("ask whether %s runs: %w", member, err)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, false, nil
	}
	var vmi struct {
		Spec struct {
			Volumes []volumeItem `json:"volumes"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(out, &vmi); err != nil {
		return nil, false, fmt.Errorf("decode VMI %s: %w", member, err)
	}
	return vmi.Spec.Volumes, true, nil
}

func homeClaim(volumes []volumeItem) string { return volumeClaim(volumes, homeVolume) }

// volumeClaim is what the volume with this name comes from.
func volumeClaim(volumes []volumeItem, name string) string {
	for _, v := range volumes {
		if v.Name == name {
			return v.claim()
		}
	}
	return ""
}

// stopAndWait stops a member and waits until its VMI is gone. KubeVirt removes
// the VMI after its pods, so no QEMU has the disks open then.
func stopAndWait(namespace, member string) error {
	if err := kubevirt.NewClient(namespace).StopVM(member); err != nil && !isNotRunning(err) {
		return fmt.Errorf("stop: %w", err)
	}
	return waitStopped(namespace, member)
}

func waitStopped(namespace, member string) error {
	deadline := time.Now().Add(homeStopTimeout)
	for {
		_, exists, err := runningVolumes(namespace, member)
		if err != nil || !exists {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s still runs after %s", member, homeStopTimeout)
		}
		time.Sleep(clonePollInterval)
	}
}

// setHomeVolume makes claim the home disk in the definition of a VM, or takes
// the disk out if claim is empty. It returns the claim that was there.
func setHomeVolume(namespace, member, claim string) (was string, err error) {
	return setDisk(namespace, member, homeVolume, claim, nil)
}

// setDisk makes claim the disk with the name disk in the definition of a VM, or
// takes it out if claim is empty. It returns the claim that was there. guard is
// asked after the VM was read, and the change is made only if the VM is still
// the same: so what guard saw was true of this VM.
func setDisk(namespace, member, disk, claim string, guard func() error) (was string, err error) {
	for range 5 { // KubeVirt writes to the VM too
		out, err := run("kubectl", "get", "vm", member, "-n", namespace, "-o", "json")
		if err != nil {
			return "", fmt.Errorf("read VM %s: %w", member, err)
		}
		patch, had, err := diskPatch(out, disk, claim)
		if err != nil {
			return "", fmt.Errorf("VM %s: %w", member, err)
		}
		if was == "" {
			was = had
		}
		if patch == nil {
			return was, nil
		}
		if guard != nil {
			if err := guard(); err != nil {
				return "", err
			}
		}
		_, err = run("kubectl", "patch", "vm", member, "-n", namespace, "--type", "merge", "-p", string(patch))
		if err == nil {
			return was, nil
		}
		if msg := strings.ToLower(err.Error()); !strings.Contains(msg, "conflict") && !strings.Contains(msg, "object has been modified") {
			return "", fmt.Errorf("change the disks of VM %s: %w", member, err)
		}
	}
	return "", fmt.Errorf("VM %s keeps changing, try again", member)
}

// dropDisk takes a disk out of the definition of a VM if it still comes from
// claim. The disk of somebody who came later stays.
func dropDisk(namespace, member, disk, claim string) error {
	vm, found, err := getVM(namespace, member)
	if err != nil || !found || volumeClaim(vm.Spec.Template.Spec.Volumes, disk) != claim {
		return err
	}
	_, err = setDisk(namespace, member, disk, "", func() error {
		// The patch needs the version of the VM that has claim in it.
		now, found, err := getVM(namespace, member)
		if err == nil && (!found || volumeClaim(now.Spec.Template.Spec.Volumes, disk) != claim) {
			err = fmt.Errorf("VM %s has another disk now", member)
		}
		return err
	})
	return err
}

// diskPatch is the merge patch that makes claim the home disk or the session
// disk of a VM. A merge
// patch replaces whole lists, so everything else in them is copied as it is.
// The patch is nil when there is nothing to change.
func diskPatch(vm []byte, disk, claim string) (patch []byte, was string, err error) {
	type object = map[string]json.RawMessage
	var v struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
		Spec struct {
			Template struct {
				Spec struct {
					Domain struct {
						Devices struct {
							Disks []object `json:"disks"`
						} `json:"devices"`
					} `json:"domain"`
					Volumes []object `json:"volumes"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(vm, &v); err != nil {
		return nil, "", fmt.Errorf("decode its disks: %w", err)
	}
	isDisk := func(o object) bool {
		var name string
		return json.Unmarshal(o["name"], &name) == nil && name == disk
	}
	spec := v.Spec.Template.Spec
	for _, o := range spec.Volumes {
		if isDisk(o) {
			data, err := json.Marshal(o)
			if err != nil {
				return nil, "", err
			}
			var volume volumeItem
			if err := json.Unmarshal(data, &volume); err != nil {
				return nil, "", fmt.Errorf("decode its %s disk: %w", disk, err)
			}
			was = volume.claim()
		}
	}
	hasDisk := slices.ContainsFunc(spec.Domain.Devices.Disks, isDisk)
	if was == claim && hasDisk == (claim != "") {
		return nil, was, nil
	}
	volumes := []any{}
	for _, o := range slices.DeleteFunc(spec.Volumes, isDisk) {
		volumes = append(volumes, o)
	}
	disks := []any{}
	for _, o := range slices.DeleteFunc(spec.Domain.Devices.Disks, isDisk) {
		disks = append(disks, o)
	}
	if claim != "" {
		// The guest finds the disk by its serial, which is the name too.
		volume, target := map[string]any{"name": disk}, map[string]any{"bus": "virtio"}
		if disk == sessionVolume {
			volume["secret"], target["readonly"] = map[string]string{"secretName": claim}, true
		} else {
			volume["persistentVolumeClaim"] = map[string]string{"claimName": claim}
		}
		volumes = append(volumes, volume)
		disks = append(disks, map[string]any{"name": disk, "serial": disk, "disk": target})
	}
	patch, err = json.Marshal(map[string]any{
		"metadata": map[string]string{"resourceVersion": v.Metadata.ResourceVersion},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"domain": map[string]any{"devices": map[string]any{"disks": disks}}, "volumes": volumes,
		}}},
	})
	return patch, was, err
}

// attachHome puts the home disk of identity into a member that identity holds.
// mayStop says that nobody works on the desktop yet. stopped reports that it was
// stopped, because a VM gets new disks only while it is off.
func attachHome(namespace, pool, member, identity string, s HomeSettings, mayStop bool) (stopped bool, err error) {
	h, err := ensureHome(namespace, pool, identity, s)
	if err != nil {
		return false, err
	}
	if h.Member != member {
		if err := homeIsFree(namespace, h, member); err != nil {
			return false, err
		}
		if err := moveHome(namespace, h, member); err != nil {
			return false, err
		}
	}
	// Look again now that the mark is there.
	users, err := homeUsers(namespace, h.Name, member)
	if err != nil {
		return false, err
	}
	if len(users) > 0 {
		return false, errors.Join(homeIsOn(users), giveHome(namespace, h.Name, member, users[0]))
	}
	volumes, runs, err := runningVolumes(namespace, member)
	if err != nil {
		return false, err
	}
	claim := homeClaim(volumes)
	if runs && claim != h.Name || !runs && mayStop {
		// A disk of somebody else goes in any case.
		if claim == "" && !mayStop {
			return false, errRunsWithoutHome
		}
		if err := stopAndWait(namespace, member); err != nil {
			return false, err
		}
		stopped = true
	}
	was, err := setHomeVolume(namespace, member, h.Name)
	if err != nil {
		return stopped, err
	}
	if was != "" && was != h.Name {
		if err := giveHome(namespace, was, member, ""); err != nil {
			return stopped, err
		}
	}
	now, found, err := getHome(namespace, h.Name)
	if err != nil {
		return stopped, err
	}
	if !found || now.deleting || now.Member != member {
		_, undoErr := setHomeVolume(namespace, member, "")
		return stopped, errors.Join(fmt.Errorf("%w: it moved to %q", ErrHomeBusy, now.Member), undoErr)
	}
	return stopped, nil
}

// giveHome moves the mark of a disk from one member to another, or to none. It
// leaves a mark that is not from's alone.
func giveHome(namespace, name, from, to string) error {
	h, found, err := getHome(namespace, name)
	if err != nil || !found || h.Member != from {
		return err
	}
	return moveHome(namespace, h, to)
}

// detachDisks takes the disks of a person away from a member whose claim ends.
// exists says that the member has a VM. home and session are the disks that it
// may have; "" is none.
func detachDisks(namespace, member string, exists bool, home, session string) error {
	homes, sessions := []string{home}, []string{session}
	if !exists {
		if err := waitStopped(namespace, member); err != nil {
			return err
		}
	} else {
		if err := stopAndWait(namespace, member); err != nil {
			return err
		}
		was, err := setHomeVolume(namespace, member, "")
		if err != nil {
			return err
		}
		homes = append(homes, was)
		if was, err = setDisk(namespace, member, sessionVolume, "", nil); err != nil {
			return err
		}
		sessions = append(sessions, was)
		// Somebody may have started it between the stop and the change.
		if volumes, _, err := runningVolumes(namespace, member); err != nil {
			return err
		} else if homeClaim(volumes) != "" || volumeClaim(volumes, sessionVolume) != "" {
			return fmt.Errorf("%s was started again", member)
		}
	}
	for _, name := range homes {
		if name == "" {
			continue
		}
		if err := giveHome(namespace, name, member, ""); err != nil {
			return err
		}
	}
	for i, name := range sessions {
		if slices.Contains(sessions[:i], name) {
			continue
		}
		if err := deleteSession(namespace, name); err != nil {
			return err
		}
	}
	return nil
}

// memberLocks keep a start and a release of one member apart in this process.
// Between processes, the order of the steps above keeps the home disk safe.
var memberLocks sync.Map

// memberLockTimeout is how long a start waits for a release that is just ending.
var memberLockTimeout = 5 * time.Second

var lockMember = func(namespace, member string) (unlock func(), err error) {
	key := presenceKey(namespace, member)
	deadline := time.Now().Add(memberLockTimeout)
	for {
		if _, busy := memberLocks.LoadOrStore(key, true); !busy {
			return func() { memberLocks.Delete(key) }, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s: %w", member, errMemberBusy)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// heldMember is a member that identity has claimed.
type heldMember struct {
	Namespace, Pool, Name, Identity string
	// Home is the mark with the pool's home disk settings.
	Home string
	// Accounts is the mark of a pool that signs people in by itself.
	Accounts string
	// Rules are those of the pool, and vm is the member as the claim saw it.
	Rules Rules
	vm    vmListItem
	// Phase is the printableStatus of the VM.
	Phase string
	// Fresh says that the claim was made just now.
	Fresh bool
}

// startWithDisks starts a member with the home disk and the session disk of its
// holder in it, if the pool has them.
func startWithDisks(m heldMember) error {
	unlock, err := lockMember(m.Namespace, m.Name)
	if err != nil {
		return err
	}
	defer unlock()
	l, found, err := findLease(m.Namespace, leaseName(m.Name))
	if err != nil {
		return fmt.Errorf("read the claim of %s: %w", m.Name, err)
	}
	if !found || l.Spec.HolderIdentity != m.Identity {
		return fmt.Errorf("%w: %s no longer has %s", ErrNotFound, m.Identity, m.Name)
	}
	// A free member can run, for example when its template did. One that is
	// neither off nor running may start in this moment without the disks.
	mayStop, stopped := m.Fresh && m.Phase != "Stopped", false
	if m.Home != "" {
		settings, err := parseHome(m.Home)
		if err != nil {
			return err
		}
		if stopped, err = attachHome(m.Namespace, m.Pool, m.Name, m.Identity, settings, mayStop); err != nil {
			return err
		}
	}
	// Last, because it looks once more whether the claim is still there.
	if m.Accounts != "" {
		again, err := attachSession(m.Namespace, m.Name, l, mayStop && !stopped)
		if err != nil {
			return err
		}
		stopped = stopped || again
	}
	if m.Phase == "Running" && !stopped {
		return nil
	}
	if err := kubevirt.NewClient(m.Namespace).StartVM(m.Name); err != nil {
		return &StartError{Member: m.Name, Err: err}
	}
	return nil
}

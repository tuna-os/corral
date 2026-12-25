package vdi

import (
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
)

type obj = map[string]any

// homeCluster is an in-memory cluster with the objects that home disks touch.
type homeCluster struct {
	mu      sync.Mutex
	vms     map[string]obj
	vmis    map[string][]any // member → the volumes of its running instance
	leases  map[string]lease
	pvcs    map[string]obj
	lingers bool // a stopped VM keeps its instance, as while it shuts down
	calls   []string
}

func newHomeCluster(t *testing.T) *homeCluster {
	t.Helper()
	c := &homeCluster{vms: map[string]obj{"golden": newVM("golden")}, vmis: map[string][]any{}, leases: map[string]lease{}, pvcs: map[string]obj{}}
	SetRunner(c)
	orig, interval := cloneWaitTimeout, clonePollInterval
	cloneWaitTimeout, clonePollInterval = 20*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		cloneWaitTimeout, clonePollInterval = orig, interval
		SetRunner(shell.Real{})
	})
	return c
}

func newVM(name string) obj {
	return obj{
		"metadata": obj{"name": name, "namespace": "vdi", "labels": obj{}, "annotations": obj{}},
		"spec": obj{"template": obj{"spec": obj{
			"domain":  obj{"devices": obj{"disks": []any{obj{"name": "root"}}}},
			"volumes": []any{obj{"name": "root", "persistentVolumeClaim": obj{"claimName": name + "-disk"}}},
		}}},
		"status": obj{"printableStatus": "Stopped"},
	}
}

func dig(o any, path ...string) any {
	for _, p := range path {
		m, _ := o.(obj)
		o = m[p]
	}
	return o
}

func volumesOf(vm obj) []any {
	v, _ := dig(vm, "spec", "template", "spec", "volumes").([]any)
	return v
}

// claimNames lists the PVCs that volumes mount.
func claimNames(volumes []any) (names []string) {
	for _, v := range volumes {
		if n, ok := dig(v, "persistentVolumeClaim", "claimName").(string); ok {
			names = append(names, n)
		}
	}
	return names
}

func (c *homeCluster) LookPath(name string) (string, error) { return "/fake/bin/" + name, nil }

func (c *homeCluster) Run(name string, args ...string) ([]byte, error) {
	return c.RunStdin("", name, args...)
}

func (c *homeCluster) RunStdin(stdin, name string, args ...string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, filepath.Base(name)+" "+strings.Join(args, " "))
	out := func(v any) ([]byte, error) { return json.Marshal(v) }
	if filepath.Base(name) == "virtctl" {
		vm := c.vms[args[1]]
		if args[0] == "start" {
			vm["status"] = obj{"printableStatus": "Running"}
			c.vmis[args[1]] = volumesOf(vm)
		} else {
			vm["status"] = obj{"printableStatus": "Stopped"}
			if !c.lingers {
				delete(c.vmis, args[1])
			}
		}
		return nil, nil
	}
	named := len(args) > 2 && !strings.HasPrefix(args[2], "-")
	switch args[0] + " " + args[1] {
	case "get vm":
		if named {
			vm, ok := c.vms[args[2]]
			switch {
			case !ok && slices.Contains(args, "name"):
				return nil, errors.New("not found")
			case !ok:
				return nil, nil
			}
			return out(vm)
		}
		var items []any
		for _, n := range slices.Sorted(maps.Keys(c.vms)) {
			if i := slices.Index(args, "-l"); i < 0 || "corral.dev/vdi-pool="+asString(dig(c.vms[n], "metadata", "labels", labelPool)) == args[i+1] {
				items = append(items, c.vms[n])
			}
		}
		return out(obj{"items": items})
	case "get vmi":
		if named {
			if _, ok := c.vmis[args[2]]; ok {
				return []byte("vmi/" + args[2]), nil
			}
			return nil, nil
		}
		var items []any
		for n, v := range c.vmis {
			items = append(items, obj{"metadata": obj{"name": n}, "spec": obj{"volumes": v}})
		}
		return out(obj{"items": items})
	case "label vm", "annotate vm":
		field := map[string]string{"label": "labels", "annotate": "annotations"}[args[0]]
		m := dig(c.vms[args[2]], "metadata", field).(obj)
		for _, kv := range args[5:] {
			if k, v, ok := strings.Cut(kv, "="); ok {
				m[k] = v
			} else if kv != "--overwrite" {
				delete(m, strings.TrimSuffix(kv, "-"))
			}
		}
		return nil, nil
	case "patch vm":
		var p obj
		if err := json.Unmarshal([]byte(args[len(args)-1]), &p); err != nil {
			return nil, err
		}
		spec := dig(c.vms[args[2]], "spec", "template", "spec").(obj)
		spec["volumes"] = dig(p, "spec", "template", "spec", "volumes")
		dig(spec, "domain", "devices").(obj)["disks"] = dig(p, "spec", "template", "spec", "domain", "devices", "disks")
		return nil, nil
	case "get pvc":
		if named && c.pvcs[args[2]] != nil {
			return []byte("persistentvolumeclaim/" + args[2]), nil
		}
		return nil, nil
	case "get lease":
		l, ok := c.leases[args[2]]
		if !ok {
			if slices.Contains(args, "--ignore-not-found") {
				return nil, nil
			}
			return nil, errors.New("NotFound")
		}
		return out(l)
	case "create -f", "replace -f":
		var o obj
		if err := json.Unmarshal([]byte(stdin), &o); err != nil {
			return nil, err
		}
		n := dig(o, "metadata", "name").(string)
		if o["kind"] == "PersistentVolumeClaim" {
			c.pvcs[n] = o
			return nil, nil
		}
		var l lease
		if err := json.Unmarshal([]byte(stdin), &l); err != nil {
			return nil, err
		}
		old, exists := c.leases[n]
		if exists != (args[0] == "replace") || (exists && old.Metadata.ResourceVersion != l.Metadata.ResourceVersion) {
			return nil, errors.New("conflict")
		}
		l.Metadata.ResourceVersion = strconv.Itoa(len(c.calls))
		c.leases[n] = l
		return nil, nil
	case "delete --raw":
		delete(c.leases, filepath.Base(args[2]))
		return nil, nil
	case "delete vm":
		delete(c.vms, args[2])
		delete(c.vmis, args[2])
		return nil, nil
	case "apply -f": // a VirtualMachineClone
		var o obj
		if err := json.Unmarshal([]byte(stdin), &o); err != nil {
			return nil, err
		}
		n := dig(o, "spec", "target", "name").(string)
		c.vms[n] = newVM(n)
		return nil, nil
	}
	return nil, nil
}

func asString(v any) string { s, _ := v.(string); return s }

func (c *homeCluster) pool(t *testing.T, size int, ephemeral bool) {
	t.Helper()
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: "vdi", From: "golden", Size: size, Ephemeral: ephemeral, HomeSize: "20Gi"}); err != nil {
		t.Fatal(err)
	}
}

func claimDesk(t *testing.T, who string) string {
	t.Helper()
	member, err := Claim("vdi", "desk", who)
	if err != nil {
		t.Fatalf("claim for %s: %v", who, err)
	}
	return member
}

func release(t *testing.T, member, who string) {
	t.Helper()
	if err := Release("vdi", member, who); err != nil {
		t.Fatal(err)
	}
}

func TestHome_FollowsThePersonToAnotherDesktop(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		c := newHomeCluster(t)
		c.pool(t, 2, ephemeral)
		home := homeName("desk", "alice@example.com")

		first := claimDesk(t, "alice@example.com")
		if got := claimNames(c.vmis[first]); !slices.Contains(got, home) {
			t.Fatalf("desktop started with %v, want home %s", got, home)
		}
		patch := c.calls[slices.IndexFunc(c.calls, func(s string) bool { return strings.HasPrefix(s, "kubectl patch vm") })]
		if !strings.Contains(patch, `"serial":"corral-home"`) {
			t.Errorf("no stable disk serial in %s", patch)
		}
		release(t, first, "alice@example.com")
		if got := claimNames(volumesOf(c.vms[first])); slices.Contains(got, home) {
			t.Errorf("released desktop still mounts %v", got)
		}
		claimDesk(t, "bob") // takes the first desktop
		second := claimDesk(t, "alice@example.com")
		if second == first || !slices.Contains(claimNames(c.vmis[second]), home) {
			t.Fatalf("ephemeral=%v: %s mounts %v, want %s", ephemeral, second, claimNames(c.vmis[second]), home)
		}
		if len(c.pvcs) != 2 {
			t.Errorf("home disks = %d, want one for each person", len(c.pvcs))
		}
	}
}

func TestHome_FlagSurvivesAnEphemeralRecycle(t *testing.T) {
	c := newHomeCluster(t)
	c.pool(t, 1, true)
	release(t, claimDesk(t, "alice"), "alice")
	if got := dig(c.vms["desk-1"], "metadata", "annotations", annoHomeSize); got != "20Gi" {
		t.Fatalf("recycled member has home size %v", got)
	}
	claim := claimOf("vdi", claimLease(MemberClaim{Member: MemberRef{Kind: PoolKindVM, Name: "desk-1"}, HomeSize: "20Gi"}))
	if claim.HomeSize != "20Gi" {
		t.Errorf("a broker write of the claim drops the home size: %+v", claim)
	}
}

// A member of a new pool can be running already. It must restart to get the disk.
func TestHome_RestartsARunningDesktop(t *testing.T) {
	c := newHomeCluster(t)
	c.pool(t, 1, false)
	c.vms["desk-1"]["status"] = obj{"printableStatus": "Running"}
	c.vmis["desk-1"] = volumesOf(c.vms["desk-1"])
	claimDesk(t, "alice")
	if !slices.Contains(claimNames(c.vmis["desk-1"]), homeName("desk", "alice")) {
		t.Fatalf("running desktop mounts %v", claimNames(c.vmis["desk-1"]))
	}
}

func TestHome_RefusedWhileTheOldDesktopIsStopping(t *testing.T) {
	c := newHomeCluster(t)
	c.pool(t, 2, false)
	first := claimDesk(t, "alice")
	c.lingers = true
	release(t, first, "alice")
	if err := labelMember("vdi", first, "desk", "bob"); err != nil { // another person has it now
		t.Fatal(err)
	}

	member, err := Claim("vdi", "desk", "alice")
	var startErr *StartError
	if !errors.As(err, &startErr) || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("claim while %s stops: %v", first, err)
	}
	if _, running := c.vmis[member]; running {
		t.Fatalf("%s started while %s still holds the home disk", member, first)
	}
	// The broker's start retries the attachment.
	delete(c.vmis, first)
	claim := MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: member}, Pool: "desk", Holder: "alice"}
	if err := KubeCluster().StartMember(claim); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(claimNames(c.vmis[member]), homeName("desk", "alice")) {
		t.Errorf("retried start mounts %v", claimNames(c.vmis[member]))
	}
}

// Two claims that run at the same time can each pick a different member.
func TestHome_ConcurrentAttachHasOneWinner(t *testing.T) {
	for range 20 {
		c := newHomeCluster(t)
		c.pool(t, 2, false)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, member := range []string{"desk-1", "desk-2"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = startWithHome("vdi", "desk", member, "alice", "20Gi", false)
			}()
		}
		wg.Wait()
		users := 0
		for _, vm := range c.vms {
			if slices.Contains(claimNames(volumesOf(vm)), homeName("desk", "alice")) {
				users++
			}
		}
		if users != 1 || (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("%d desktops mount the home disk; errors %v", users, errs)
		}
	}
}

func TestHome_PoolDeleteKeepsDisks(t *testing.T) {
	c := newHomeCluster(t)
	c.pool(t, 1, false)
	claimDesk(t, "alice")
	if err := DeletePool("vdi", "desk"); err != nil {
		t.Fatal(err)
	}
	home := homeName("desk", "alice")
	for _, call := range c.calls {
		if strings.HasPrefix(call, "kubectl delete") && strings.Contains(call, home) {
			t.Errorf("pool delete removed the home disk: %s", call)
		}
	}
	// A new pool with the same name gives the disk back.
	c.pool(t, 1, false)
	claimDesk(t, "alice")
	if !slices.Contains(claimNames(c.vmis["desk-1"]), home) {
		t.Errorf("new pool mounts %v", claimNames(c.vmis["desk-1"]))
	}
}

func TestHome_PoolWithoutTheFlagIsUnchanged(t *testing.T) {
	c := newHomeCluster(t)
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: "vdi", From: "golden", Size: 1}); err != nil {
		t.Fatal(err)
	}
	release(t, claimDesk(t, "alice"), "alice")
	if len(c.pvcs) != 0 || slices.ContainsFunc(c.calls, func(s string) bool { return strings.Contains(s, "vmi") && strings.Contains(s, "get") }) {
		t.Errorf("pool without homes touched them: %v", c.calls)
	}
}

func TestCreatePool_RejectsBadHomeSize(t *testing.T) {
	newHomeCluster(t)
	_, err := CreatePool(CreateOpts{Name: "desk", Namespace: "vdi", From: "golden", Size: 1, HomeSize: "lots"})
	if err == nil || !strings.Contains(err.Error(), "home size") {
		t.Fatalf("got %v", err)
	}
}

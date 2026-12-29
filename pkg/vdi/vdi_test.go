package vdi

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/shell"
)

func withFake(t *testing.T) *shell.Fake {
	t.Helper()
	fake := shell.NewFake()
	SetRunner(fake)
	t.Cleanup(func() { SetRunner(shell.Real{}) })
	return fake
}

// noPoolSettings answers for a pool without a ConfigMap, and lets Corral make it.
func noPoolSettings(fake *shell.Fake) {
	fake.AddPrefixResponse("kubectl get configmap "+poolConfigPrefix, "", nil)
	fake.AddResponseKV("kubectl", []string{"create", "-f", "-"}, "", nil)
	// It has no members with the mark of settings, and no claims.
	for _, ns := range []string{"ns1", "corral-vms"} {
		fake.AddPrefixResponse("kubectl get vm -n "+ns+" -o json", `{"items":[]}`, nil)
		fake.AddPrefixResponse("kubectl get lease -n "+ns, `{"items":[]}`, nil)
	}
}

func TestCreatePool_ClonesAndLabelsMembers(t *testing.T) {
	fake := withFake(t)
	noPoolSettings(fake)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden", "-n", "corral-vms", "-o", "name"}, "vm/golden", nil)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	for i := 1; i <= 3; i++ {
		name := memberName("devpool", i)
		fake.AddResponseKV("kubectl", []string{"get", "vm", name, "-n", "corral-vms", "-o", "name"}, "vm/"+name, nil)
		fake.AddResponseKV("kubectl", []string{"label", "vm", name, "-n", "corral-vms", labelPool + "=devpool", labelAssignedTo + "-", "--overwrite"}, "", nil)
		fake.AddResponseKV("kubectl", []string{"annotate", "vm", name, "-n", "corral-vms", annoClaimedAt + "-", annoAssignedTo + "-", "--overwrite"}, "", nil)
		fake.AddResponseKV("kubectl", []string{"annotate", "vm", name, "-n", "corral-vms", annoSettings + "=true", "--overwrite"}, "", nil)
	}

	pool, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "golden", Size: 3})
	if err != nil {
		t.Fatalf("CreatePool: %v", err)
	}
	if len(pool.Members) != 3 {
		t.Fatalf("got %d members, want 3", len(pool.Members))
	}
	for i, m := range pool.Members {
		want := memberName("devpool", i+1)
		if m.Name != want {
			t.Errorf("member %d = %q, want %q", i, m.Name, want)
		}
	}
}

func TestCreatePool_GoldenVMMissing(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "ghost", "-n", "corral-vms", "-o", "name"}, "", &fakeErr{"not found"})

	_, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "ghost", Size: 2})
	if err == nil {
		t.Error("expected an error when the golden VM doesn't exist")
	}
}

// TestCreatePool_WaitsForCloneToProduceVM is a regression test for a bug
// found live: Clone() returns as soon as the VirtualMachineClone CRD is
// applied, not once KubeVirt's clone controller actually creates the
// target VM — labeling it immediately (the original implementation) races
// the controller and fails on a real cluster before the VM exists yet.
func TestCreatePool_WaitsForCloneToProduceVM(t *testing.T) {
	fake := withFake(t)
	noPoolSettings(fake)
	orig, origInterval := poolCloneTimeout, clonePollInterval
	poolCloneTimeout, clonePollInterval = 50*time.Millisecond, 5*time.Millisecond
	defer func() { poolCloneTimeout, clonePollInterval = orig, origInterval }()

	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden", "-n", "corral-vms", "-o", "name"}, "vm/golden", nil)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	// Deliberately no "get vm devpool-1 ... -o name" response registered —
	// the clone never "finishes" from CreatePool's point of view, so this
	// must time out rather than racing straight into labelMember.
	_, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "golden", Size: 1})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected a timeout error waiting for the clone, got: %v", err)
	}
}

// A clone that failed must not keep the admin waiting for the whole timeout.
func TestCreatePool_StopsWhenTheCloneFails(t *testing.T) {
	fake := withFake(t)
	noPoolSettings(fake)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden", "-n", "corral-vms", "-o", "name"}, "vm/golden", nil)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	fake.AddPrefixResponse("kubectl get vmclone -n corral-vms -l corral.dev/vm=devpool-1", "Failed//", nil)
	_, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "golden", Size: 1})
	if err == nil || !strings.Contains(err.Error(), "could not make the clone") {
		t.Fatalf("got: %v", err)
	}
}

// The clone stays in its phase when its snapshot or restore fails for good.
func TestCreatePool_StopsWhenAStepOfTheCloneFails(t *testing.T) {
	for name, c := range map[string]struct {
		clone, get, object string
		err                error
		want               string
	}{
		"snapshot": {"SnapshotInProgress/snap/", "vmsnapshot snap",
			`{"status":{"phase":"Failed","error":{"message":"DeadlineExceeded"}}}`, nil, "DeadlineExceeded"},
		"snapshot without error": {"SnapshotInProgress/snap/", "vmsnapshot snap",
			`{"status":{"phase":"Failed","conditions":[{"type":"Failure","status":"True","reason":"too late"}]}}`, nil, "too late"},
		"restore": {"CreatingTargetVM/snap/rest", "vmrestore rest",
			`{"status":{"conditions":[{"type":"Failure","status":"True","reason":"target not ready"}]}}`, nil, "target not ready"},
		"snapshot unreadable": {"SnapshotInProgress/snap/", "vmsnapshot snap", "forbidden", errors.New("exit 1"), "timed out"},
		"snapshot retrying": {"SnapshotInProgress/snap/", "vmsnapshot snap",
			`{"status":{"phase":"InProgress","error":{"message":"busy"}}}`, nil, "timed out"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := withFake(t)
			noPoolSettings(fake)
			orig, origInterval := poolCloneTimeout, clonePollInterval
			poolCloneTimeout, clonePollInterval = 20*time.Millisecond, time.Millisecond
			defer func() { poolCloneTimeout, clonePollInterval = orig, origInterval }()
			fake.AddResponseKV("kubectl", []string{"get", "vm", "golden", "-n", "corral-vms", "-o", "name"}, "vm/golden", nil)
			fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
			fake.AddPrefixResponse("kubectl get vmclone -n corral-vms -l corral.dev/vm=devpool-1", c.clone, nil)
			fake.AddPrefixResponse("kubectl get "+c.get+" -n corral-vms", c.object, c.err)
			_, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "golden", Size: 1})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

func TestCreatePool_RejectsZeroSize(t *testing.T) {
	withFake(t)
	_, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "golden", Size: 0})
	if err == nil {
		t.Error("expected an error for --size 0")
	}
}

func TestListPools_GroupsByPoolLabel(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-A", "-o", "json", "-l", labelPool}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool"}},
			"status":{"printableStatus":"Running"}},
		{"metadata":{"name":"devpool-2","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"alice"},
			"annotations":{"corral.dev/vdi-claimed-at":"2026-07-02T12:00:00Z"}},
			"status":{"printableStatus":"Running"}},
		{"metadata":{"name":"qapool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"qapool"}},
			"status":{"printableStatus":"Stopped"}}
	]}`, nil)

	pools, err := ListPools()
	if err != nil {
		t.Fatalf("ListPools: %v", err)
	}
	if len(pools) != 2 {
		t.Fatalf("got %d pools, want 2", len(pools))
	}
	byName := map[string]Pool{}
	for _, p := range pools {
		byName[p.Name] = p
	}
	if len(byName["devpool"].Members) != 2 {
		t.Errorf("devpool has %d members, want 2", len(byName["devpool"].Members))
	}
	if len(byName["qapool"].Members) != 1 {
		t.Errorf("qapool has %d members, want 1", len(byName["qapool"].Members))
	}
	var claimed Member
	for _, m := range byName["devpool"].Members {
		if m.AssignedTo != "" {
			claimed = m
		}
	}
	if claimed.AssignedTo != "alice" || claimed.ClaimedAt == "" {
		t.Errorf("expected devpool-2 assigned to alice with a claim time, got %+v", claimed)
	}
}

func TestAssign_ClaimsFirstFreeMemberAndStartsIfStopped(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"bob"}},
			"status":{"printableStatus":"Running"}},
		{"metadata":{"name":"devpool-2","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool"}},
			"status":{"printableStatus":"Stopped"}}
	]}`, nil)
	fake.AddResponseKV("kubectl", []string{"create", "-f", "-"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"label", "vm", "devpool-2", "-n", "corral-vms", labelPool + "=devpool", labelAssignedTo + "=alice", "--overwrite"}, "", nil)
	fake.AddPrefixResponse("kubectl annotate vm devpool-2 -n corral-vms corral.dev/vdi-claimed-at=", "", nil)
	fake.AddResponseKV("/fake/bin/virtctl", []string{"start", "devpool-2", "-n", "corral-vms"}, "", nil)

	got, err := Assign("corral-vms", "devpool", "alice")
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}
	if got != "devpool-2" {
		t.Errorf("Assign picked %q, want devpool-2 (the free member)", got)
	}
	started := false
	for _, c := range fake.Calls() {
		if strings.Contains(c.Name, "virtctl") && len(c.Args) > 0 && c.Args[0] == "start" {
			started = true
		}
	}
	if !started {
		t.Error("expected the newly assigned (stopped) member to be started")
	}
}

func TestAssign_NoFreeMembers(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"bob"}},
			"status":{"printableStatus":"Running"}}
	]}`, nil)

	_, err := Assign("corral-vms", "devpool", "alice")
	if err == nil {
		t.Error("expected an error when every member is already claimed")
	}
}

func TestAssign_PoolNotFound(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=ghost"}, `{"items":[]}`, nil)

	_, err := Assign("corral-vms", "ghost", "alice")
	if err == nil {
		t.Error("expected an error for a pool with no members")
	}
}

func TestUnassign_ClearsLabelAndStops(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "lease", leaseName("devpool-2"), "-n", "corral-vms", "-o", "json"}, "", &fakeErr{"NotFound"})
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-2", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, vmJSON("devpool-2"), nil)
	fake.AddResponseKV("kubectl", []string{"label", "vm", "devpool-2", "-n", "corral-vms", labelPool + "=devpool", labelAssignedTo + "-", "--overwrite"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"annotate", "vm", "devpool-2", "-n", "corral-vms", annoClaimedAt + "-", annoAssignedTo + "-", "--overwrite"}, "", nil)
	fake.AddResponseKV("/fake/bin/virtctl", []string{"stop", "devpool-2", "-n", "corral-vms"}, "", nil)

	if err := Unassign("corral-vms", "devpool-2"); err != nil {
		t.Fatalf("Unassign: %v", err)
	}
	stopped := false
	for _, c := range fake.Calls() {
		if strings.Contains(c.Name, "virtctl") && len(c.Args) > 0 && c.Args[0] == "stop" {
			stopped = true
		}
	}
	if !stopped {
		t.Error("expected Unassign to stop the member")
	}
}

func TestClaim_RecordsAtomicLease(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("kubectl get configmap "+poolConfigPrefix, "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool"}},"status":{"printableStatus":"Running"}}]}`, nil)
	fake.AddResponseKV("kubectl", []string{"create", "-f", "-"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"label", "vm", "devpool-1", "-n", "corral-vms", labelPool + "=devpool", labelAssignedTo + "=alice", "--overwrite"}, "", nil)
	fake.AddPrefixResponse("kubectl annotate vm devpool-1 -n corral-vms "+annoClaimedAt+"=", "", nil)

	got, err := Claim("corral-vms", "devpool", "alice")
	if err != nil || got != "devpool-1" {
		t.Fatalf("Claim = %q, %v", got, err)
	}
	// Everything before the Lease only reads.
	calls := fake.Calls()
	at := slices.IndexFunc(calls, func(c shell.Call) bool { return c.Args[0] != "get" })
	if at < 0 || calls[at].Name != "kubectl" || calls[at].Args[0] != "create" {
		t.Fatalf("expected lease create, calls=%+v", calls)
	}
	if !strings.Contains(calls[at].Stdin, `"kind":"Lease"`) || !strings.Contains(calls[at].Stdin, `"holderIdentity":"alice"`) || !strings.Contains(calls[at].Stdin, labelPool) {
		t.Fatalf("lease manifest missing claim state: %s", calls[at].Stdin)
	}
}

func TestRelease_RejectsNonOwner(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "lease", leaseName("devpool-1"), "-n", "corral-vms", "-o", "json"}, `{"metadata":{"resourceVersion":"7"},"spec":{"holderIdentity":"bob","renewTime":"2099-01-01T00:00:00Z","leaseDurationSeconds":3600}}`, nil)
	if err := Release("corral-vms", "devpool-1", "alice"); err == nil || !strings.Contains(err.Error(), "claimed by") {
		t.Fatalf("expected ownership error, got %v", err)
	}
	for _, call := range fake.Calls() {
		if call.Args[0] == "delete" || call.Args[0] == "label" {
			t.Fatalf("release mutated a non-owned claim: %+v", call)
		}
	}
}

func TestDeletePool_DeletesAllMembers(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms"},"status":{"printableStatus":"Running"}},
		{"metadata":{"name":"devpool-2","namespace":"corral-vms"},"status":{"printableStatus":"Stopped"}}
	]}`, nil)
	fake.AddPrefixResponse("kubectl delete", "", nil) // DeleteVM's delete per object kind
	// DeleteVM looks for other VMs that mount a disk.
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json"}, `{"items":[]}`, nil)
	fake.AddPrefixResponse("kubectl get pvc -n corral-vms -l corral.dev/vm=", "", nil)
	fake.AddPrefixResponse("kubectl get datavolume -n corral-vms -l corral.dev/vm=", "", nil)
	// The claims of the pool go with it.
	fake.AddPrefixResponse("kubectl get lease -n corral-vms -l corral.dev/vdi-pool=devpool", `{"items":[{"metadata":{"name":"corral-vdi-devpool-1","resourceVersion":"3"}}]}`, nil)

	if err := DeletePool("corral-vms", "devpool"); err != nil {
		t.Fatalf("DeletePool: %v", err)
	}
	calls := fake.Calls()
	if last := calls[len(calls)-2]; !strings.HasSuffix(strings.Join(last.Args, " "), "/leases/corral-vdi-devpool-1 -f -") || !strings.Contains(last.Stdin, `"resourceVersion":"3"`) {
		t.Errorf("the claim of devpool-1 stays: command before the last %+v", last)
	}
	// The settings go last, so that a delete that failed can run again.
	if last := strings.Join(calls[len(calls)-1].Args, " "); !strings.HasPrefix(last, "delete configmap corral-vdi-pool-devpool ") {
		t.Errorf("the settings stay: last command %s", last)
	}
	deleted := map[string]bool{}
	for _, c := range fake.Calls() {
		if c.Name == "kubectl" && len(c.Args) > 1 && c.Args[0] == "delete" && c.Args[1] == "vm" {
			deleted[c.Args[2]] = true
		}
	}
	if !deleted["devpool-1"] || !deleted["devpool-2"] {
		t.Errorf("expected both members deleted, got %v", deleted)
	}
}

func TestDeletePool_NotFound(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=ghost"}, `{"items":[]}`, nil)
	noPoolSettings(fake)

	if err := DeletePool("corral-vms", "ghost"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Error("expected an error deleting a pool with no members")
	}
}

const kvCRWithDevices = `{
  "spec": {"configuration": {"permittedHostDevices": {
    "pciHostDevices": [
      {"pciVendorSelector": "1002:744c", "resourceName": "amd.com/gpu"},
      {"pciVendorSelector": "10de:2204", "resourceName": "nvidia.com/GA102", "externalResourceProvider": true}
    ],
    "mediatedDevices": [
      {"mdevNameSelector": "GRID-T4-2Q", "resourceName": "nvidia.com/GRID-T4-2Q"}
    ]
  }}}
}`

const goldenVMWithGPU = `{
  "metadata": {"name": "golden-gpu", "namespace": "corral-vms"},
  "spec": {
    "template": {
      "spec": {
        "domain": {
          "devices": {
            "gpus": [
              {"name": "gpu1", "deviceName": "amd.com/gpu"}
            ]
          }
        }
      }
    }
  }
}`

const goldenVMWithMediated = `{
  "metadata": {"name": "golden-mdev", "namespace": "corral-vms"},
  "spec": {
    "template": {
      "spec": {
        "domain": {
          "devices": {
            "gpus": [
              {"name": "gpu1", "deviceName": "nvidia.com/GRID-T4-2Q"}
            ]
          }
        }
      }
    }
  }
}`

func TestValidatePoolDeviceCapacity_ExclusiveSuccess(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-gpu", "-n", "corral-vms", "-o", "json"}, goldenVMWithGPU, nil)
	fake.AddResponseKV("kubectl", []string{"get", "kubevirt", "kubevirt", "-n", "kubevirt", "-o", "json"}, kvCRWithDevices, nil)
	fake.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, `{
	  "items": [
	    {"metadata": {"name": "node-1"}, "status": {"allocatable": {"amd.com/gpu": "2"}}},
	    {"metadata": {"name": "node-2"}, "status": {"allocatable": {"amd.com/gpu": "2"}}}
	  ]
	}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vmi", "-A", "-o", "json"}, `{"items":[]}`, nil)

	reps, err := ValidatePoolDeviceCapacity("corral-vms", "golden-gpu", 4)
	if err != nil {
		t.Fatalf("ValidatePoolDeviceCapacity: %v", err)
	}
	if len(reps) != 1 {
		t.Fatalf("expected 1 report, got %d", len(reps))
	}
	if reps[0].Type != DeviceTypePCIHostDevice {
		t.Errorf("got type %q, want %q", reps[0].Type, DeviceTypePCIHostDevice)
	}
	if reps[0].AllocatableTotal != 4 || reps[0].AvailableTotal != 4 || reps[0].MaxConcurrency != 4 {
		t.Errorf("unexpected capacity: %+v", reps[0])
	}
}

func TestValidatePoolDeviceCapacity_MediatedDevice(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-mdev", "-n", "corral-vms", "-o", "json"}, goldenVMWithMediated, nil)
	fake.AddResponseKV("kubectl", []string{"get", "kubevirt", "kubevirt", "-n", "kubevirt", "-o", "json"}, kvCRWithDevices, nil)
	fake.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, `{
	  "items": [
	    {"metadata": {"name": "node-1"}, "status": {"allocatable": {"nvidia.com/GRID-T4-2Q": "8"}}}
	  ]
	}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vmi", "-A", "-o", "json"}, `{"items":[]}`, nil)

	reps, err := ValidatePoolDeviceCapacity("corral-vms", "golden-mdev", 8)
	if err != nil {
		t.Fatalf("ValidatePoolDeviceCapacity: %v", err)
	}
	if reps[0].Type != DeviceTypeMediatedDevice {
		t.Errorf("got type %q, want %q", reps[0].Type, DeviceTypeMediatedDevice)
	}
	if reps[0].AvailableTotal != 8 {
		t.Errorf("expected 8 available, got %d", reps[0].AvailableTotal)
	}
}

func TestValidatePoolDeviceCapacity_ExistingAllocationsAndHeterogeneousNodes(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-gpu", "-n", "corral-vms", "-o", "json"}, goldenVMWithGPU, nil)
	fake.AddResponseKV("kubectl", []string{"get", "kubevirt", "kubevirt", "-n", "kubevirt", "-o", "json"}, kvCRWithDevices, nil)
	// node-1 has 2 GPUs, node-2 has 1 GPU, node-3 has 0
	fake.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, `{
	  "items": [
	    {"metadata": {"name": "node-1"}, "status": {"allocatable": {"amd.com/gpu": "2"}}},
	    {"metadata": {"name": "node-2"}, "status": {"allocatable": {"amd.com/gpu": "1"}}},
	    {"metadata": {"name": "node-3"}, "status": {"allocatable": {"cpu": "16"}}}
	  ]
	}`, nil)
	// Existing VMI already consumes 1 GPU on node-1
	fake.AddResponseKV("kubectl", []string{"get", "vmi", "-A", "-o", "json"}, `{
	  "items": [
	    {
	      "metadata": {"name": "workstation-1", "namespace": "default"},
	      "status": {"nodeName": "node-1", "phase": "Running"},
	      "spec": {"domain": {"devices": {"gpus": [{"deviceName": "amd.com/gpu"}]}}}
	    }
	  ]
	}`, nil)

	// Asking for size 2 should succeed (1 on node-1, 1 on node-2)
	reps, err := ValidatePoolDeviceCapacity("corral-vms", "golden-gpu", 2)
	if err != nil {
		t.Fatalf("ValidatePoolDeviceCapacity: %v", err)
	}
	if reps[0].AllocatedExisting != 1 || reps[0].AvailableTotal != 2 {
		t.Errorf("expected 1 allocated, 2 available; got %+v", reps[0])
	}

	// Asking for size 3 should fail (only 2 available across nodes)
	_, err = ValidatePoolDeviceCapacity("corral-vms", "golden-gpu", 3)
	if err == nil || !strings.Contains(err.Error(), "insufficient device capacity") {
		t.Fatalf("expected insufficient capacity error, got: %v", err)
	}
	if !strings.Contains(err.Error(), "node node-1: 1 available / 2 allocatable") {
		t.Errorf("expected per-node breakdown in error: %v", err)
	}
}

func TestValidatePoolDeviceCapacity_NotAllocatableOnAnyNode(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-gpu", "-n", "corral-vms", "-o", "json"}, goldenVMWithGPU, nil)
	fake.AddResponseKV("kubectl", []string{"get", "kubevirt", "kubevirt", "-n", "kubevirt", "-o", "json"}, kvCRWithDevices, nil)
	fake.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, `{
	  "items": [
	    {"metadata": {"name": "node-1"}, "status": {"allocatable": {"cpu": "8"}}}
	  ]
	}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vmi", "-A", "-o", "json"}, `{"items":[]}`, nil)

	_, err := ValidatePoolDeviceCapacity("corral-vms", "golden-gpu", 1)
	if err == nil || !strings.Contains(err.Error(), "not allocatable on any node") {
		t.Fatalf("expected not allocatable error, got: %v", err)
	}
}

func TestValidatePoolDeviceCapacity_UnknownCapability(t *testing.T) {
	fake := withFake(t)
	// VM requests a custom vendor device not listed in KubeVirt permittedHostDevices
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-custom", "-n", "corral-vms", "-o", "json"}, `{
	  "metadata": {"name": "golden-custom", "namespace": "corral-vms"},
	  "spec": {
	    "template": {
	      "spec": {
	        "domain": {
	          "devices": {
	            "hostDevices": [
	              {"name": "fpga1", "deviceName": "xilinx.com/fpga"}
	            ]
	          }
	        }
	      }
	    }
	  }
	}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "kubevirt", "kubevirt", "-n", "kubevirt", "-o", "json"}, kvCRWithDevices, nil)
	fake.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, `{
	  "items": [
	    {"metadata": {"name": "node-1"}, "status": {"allocatable": {"xilinx.com/fpga": "2"}}}
	  ]
	}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vmi", "-A", "-o", "json"}, `{"items":[]}`, nil)

	reps, err := ValidatePoolDeviceCapacity("corral-vms", "golden-custom", 2)
	if err != nil {
		t.Fatalf("ValidatePoolDeviceCapacity: %v", err)
	}
	if reps[0].Type != DeviceTypeUnknown {
		t.Errorf("got type %q, want %q", reps[0].Type, DeviceTypeUnknown)
	}
}

func TestCreatePool_DeviceCapacityExhaustionRefusesCreation(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-gpu", "-n", "corral-vms", "-o", "name"}, "vm/golden-gpu", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-gpu", "-n", "corral-vms", "-o", "json"}, goldenVMWithGPU, nil)
	fake.AddResponseKV("kubectl", []string{"get", "kubevirt", "kubevirt", "-n", "kubevirt", "-o", "json"}, kvCRWithDevices, nil)
	fake.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, `{
	  "items": [
	    {"metadata": {"name": "node-1"}, "status": {"allocatable": {"amd.com/gpu": "1"}}}
	  ]
	}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vmi", "-A", "-o", "json"}, `{"items":[]}`, nil)

	// Attempt to create pool of size 2 with only 1 GPU in cluster
	_, err := CreatePool(CreateOpts{Name: "gpupool", Namespace: "corral-vms", From: "golden-gpu", Size: 2})
	if err == nil || !strings.Contains(err.Error(), "insufficient device capacity") {
		t.Fatalf("expected admission refusal, got: %v", err)
	}

	// Verify no clone apply commands ran
	for _, c := range fake.Calls() {
		if c.Name == "kubectl" && len(c.Args) > 0 && c.Args[0] == "apply" {
			t.Errorf("unexpected apply call on refused pool creation: %v", c)
		}
	}
}

func TestValidateUSBRedir_Success(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-", "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", `jsonpath={.metadata.labels.corral\.dev/vdi-pool}`}, "devpool", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"alice"}},
			"status":{"printableStatus":"Running"}}
	]}`, nil)

	m, err := ValidateUSBRedir(USBRedirOpts{
		Namespace: "corral-vms",
		Member:    "devpool-1",
		User:      "alice",
	})
	if err != nil {
		t.Fatalf("ValidateUSBRedir: %v", err)
	}
	if m.Name != "devpool-1" || m.AssignedTo != "alice" {
		t.Errorf("got %+v, want member devpool-1 assigned to alice", m)
	}

	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-devpool", `{"metadata":{"labels":{"corral.dev/vdi-pool":"devpool"}},"data":{"spec":"{\"version\":1,\"rules\":{\"usb\":\"off\"},\"source\":{\"mode\":\"persistent\"}}"}}`, nil)
	if _, err := ValidateUSBRedir(USBRedirOpts{Namespace: "corral-vms", Member: "devpool-1"}); !errors.Is(err, ErrRuleOff) {
		t.Errorf("a pool without USB devices: %v", err)
	}
}

func TestValidateUSBRedir_Unassigned(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", `jsonpath={.metadata.labels.corral\.dev/vdi-pool}`}, "devpool", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool"}},
			"status":{"printableStatus":"Running"}}
	]}`, nil)

	_, err := ValidateUSBRedir(USBRedirOpts{
		Namespace: "corral-vms",
		Member:    "devpool-1",
	})
	if err == nil || !strings.Contains(err.Error(), "not assigned") {
		t.Errorf("expected not assigned error, got %v", err)
	}
}

func TestValidateUSBRedir_UnauthorizedUser(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", `jsonpath={.metadata.labels.corral\.dev/vdi-pool}`}, "devpool", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"bob"}},
			"status":{"printableStatus":"Running"}}
	]}`, nil)

	_, err := ValidateUSBRedir(USBRedirOpts{
		Namespace: "corral-vms",
		Member:    "devpool-1",
		User:      "alice",
	})
	if err == nil || !strings.Contains(err.Error(), "authorization failed") {
		t.Errorf("expected authorization failed error, got %v", err)
	}
}

func TestValidateUSBRedir_Stopped(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", `jsonpath={.metadata.labels.corral\.dev/vdi-pool}`}, "devpool", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","namespace":"corral-vms","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"alice"}},
			"status":{"printableStatus":"Stopped"}}
	]}`, nil)

	_, err := ValidateUSBRedir(USBRedirOpts{
		Namespace: "corral-vms",
		Member:    "devpool-1",
		User:      "alice",
	})
	if err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Errorf("expected stopped member error, got %v", err)
	}
}

func TestUSBConsequences(t *testing.T) {
	if c := USBConsequences(); len(c) < 3 {
		t.Errorf("expected consequences explained, got %v", c)
	}
}

type fakeErr struct{ msg string }

func (e *fakeErr) Error() string { return e.msg }

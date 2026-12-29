package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/shell"
)

// Tests of KubeCluster, the kubectl-backed broker Cluster. VM pool calls
// go through the scripted shell fake; CT pool calls through fakeCT.

const brokerLeases = `{"items":[
	{"metadata":{"name":"corral-vdi-desk-1","resourceVersion":"11","labels":{"corral.dev/vdi-pool":"desk","corral.dev/vdi-member":"desk-1"}},
	 "spec":{"holderIdentity":"alice@example.com","acquireTime":"2026-10-15T09:00:00Z","renewTime":"2099-10-15T09:00:00Z","leaseDurationSeconds":3600}},
	{"metadata":{"name":"corral-vdi-ct-lab-1","resourceVersion":"12","labels":{"corral.dev/vdi-ct-pool":"lab","corral.dev/vdi-member":"lab-1"}},
	 "spec":{"holderIdentity":"bob@example.com","acquireTime":"2026-10-15T09:30:00Z","renewTime":"2026-10-15T09:30:00Z","leaseDurationSeconds":3600}},
	{"metadata":{"name":"corral-vdi-ct-lab-2","resourceVersion":"13","labels":{"corral.dev/vdi-ct-pool":"lab","corral.dev/vdi-member":"lab-2"}},
	 "spec":{"holderIdentity":"corral-vdi/reconciler","acquireTime":"2026-10-15T09:30:00Z","renewTime":"2026-10-15T09:30:00Z","leaseDurationSeconds":600}}
]}`

func TestKubeCluster_ClaimsParsesVMAndCTLeasesAndSkipsTheReconciler(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "-n", "vdi", "-l", labelVDIMember, "-o", "json"}, brokerLeases, nil)

	claims, err := KubeCluster().Claims("vdi")
	if err != nil {
		t.Fatal(err)
	}
	if len(claims) != 2 {
		t.Fatalf("claims = %+v, want the VM and the user CT claim", claims)
	}
	vm, ct := claims[0], claims[1]
	if vm.Member != (MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: "desk-1"}) || vm.Pool != "desk" || vm.Holder != "alice@example.com" || vm.Version != "11" || vm.Duration != time.Hour {
		t.Errorf("VM claim = %+v", vm)
	}
	if !vm.AcquiredAt.Equal(time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("VM acquired at %v", vm.AcquiredAt)
	}
	if ct.Member.Kind != PoolKindCT || ct.Pool != "lab" || ct.Member.Name != "lab-1" || ct.Holder != "bob@example.com" {
		t.Errorf("CT claim = %+v", ct)
	}
}

func TestKubeCluster_GetClaimChecksTheKind(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "corral-vdi-desk-1", "-n", "vdi", "--ignore-not-found", "-o", "json"},
		`{"metadata":{"name":"corral-vdi-desk-1","resourceVersion":"11","labels":{"corral.dev/vdi-pool":"desk","corral.dev/vdi-member":"desk-1"}},"spec":{"holderIdentity":"alice"}}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "corral-vdi-ct-desk-1", "-n", "vdi", "--ignore-not-found", "-o", "json"}, "", nil)
	// A VM member named like a CT Lease: corral-vdi-ct-x is VM member "ct-x"'s Lease.
	fake.AddResponseKV("kubectl", []string{"get", "lease", "corral-vdi-ct-x", "-n", "vdi", "--ignore-not-found", "-o", "json"},
		`{"metadata":{"name":"corral-vdi-ct-x","labels":{"corral.dev/vdi-pool":"p","corral.dev/vdi-member":"ct-x"}},"spec":{"holderIdentity":"mallory"}}`, nil)

	c, found, err := KubeCluster().GetClaim(MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: "desk-1"})
	if err != nil || !found || c.Holder != "alice" || c.Pool != "desk" {
		t.Fatalf("VM GetClaim = %+v, %v, %v", c, found, err)
	}
	if _, found, err := KubeCluster().GetClaim(MemberRef{Kind: PoolKindCT, Namespace: "vdi", Name: "desk-1"}); err != nil || found {
		t.Fatalf("absent CT claim: found=%v err=%v", found, err)
	}
	if _, found, _ := KubeCluster().GetClaim(MemberRef{Kind: PoolKindCT, Namespace: "vdi", Name: "x"}); found {
		t.Fatal("a VM member's Lease was read as CT member x's claim")
	}
}

func TestKubeCluster_PoolsCountsVMAndCTPools(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("kubectl get lease -n vdi -l corral.dev/vdi-reserved -o jsonpath=", "vmdesk-4\n", nil)
	f := newFakeCT(t)
	applyAndReconcile(t, deskSpec(2))
	f.putLease("desk-1", "carol", time.Hour)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "vdi", "-o", "json", "-l", labelPool}, `{"items":[
		{"metadata":{"name":"vmdesk-1","labels":{"corral.dev/vdi-pool":"vmdesk"}}},
		{"metadata":{"name":"vmdesk-2","labels":{"corral.dev/vdi-pool":"vmdesk"}}},
		{"metadata":{"name":"vmdesk-3","labels":{"corral.dev/vdi-pool":"vmdesk","corral.dev/vdi-assigned-to":"legacy"}}},
		{"metadata":{"name":"vmdesk-4","labels":{"corral.dev/vdi-pool":"vmdesk"}}}
	]}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "-n", "vdi", "-l", labelVDIMember, "-o", "json"}, `{"items":[
		{"metadata":{"labels":{"corral.dev/vdi-pool":"vmdesk","corral.dev/vdi-member":"vmdesk-1"}},
		 "spec":{"holderIdentity":"alice","renewTime":"2099-01-01T00:00:00Z","leaseDurationSeconds":3600}}
	]}`, nil)

	pools, err := KubeCluster().Pools("vdi")
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) != 2 {
		t.Fatalf("pools = %+v", pools)
	}
	ct, vm := pools[0], pools[1]
	if ct.ID != "ct/vdi/desk" || ct.Mode != PoolModeEphemeral || ct.Members != 2 || ct.Claimed != 1 || ct.Free != 1 {
		t.Errorf("CT pool = %+v", ct)
	}
	// vmdesk-3 carries a legacy label-only assignment: neither claimed nor free.
	// Another program updates vmdesk-4, so nobody can claim it.
	if vm.ID != "vm/vdi/vmdesk" || vm.Mode != PoolModePersistent || vm.Members != 4 || vm.Claimed != 1 || vm.Free != 1 || vm.Reserved != 1 {
		t.Errorf("VM pool = %+v", vm)
	}
}

func TestKubeCluster_MemberStateAndStart(t *testing.T) {
	fake := withFake(t)
	f := newFakeCT(t)
	applyAndReconcile(t, deskSpec(1))
	fake.AddResponseKV("kubectl", []string{"get", "vm", "vmdesk-1", "-n", "vdi", "-o", "json"}, `{"status":{"printableStatus":"Stopped"}}`, nil)
	fake.AddResponse("kubectl get vm --ignore-not-found vmdesk-1 -n vdi -o json", `{"status":{"printableStatus":"Stopped"}}`, nil)
	fake.AddResponseKV("/fake/bin/virtctl", []string{"start", "vmdesk-1", "-n", "vdi"}, "", nil)

	k := KubeCluster()
	vm := MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: "vmdesk-1"}, Pool: "vmdesk"}
	if s, err := k.MemberState(vm); err != nil || s.Running || s.Phase != "Stopped" {
		t.Fatalf("VM state = %+v, %v", s, err)
	}
	if err := k.StartMember(vm); err != nil {
		t.Fatal(err)
	}
	ct := MemberClaim{Member: MemberRef{Kind: PoolKindCT, Namespace: "vdi", Name: "desk-1"}, Pool: "desk"}
	if s, err := k.MemberState(ct); err != nil || !s.Running || s.Phase != string(CTMemberReady) {
		t.Fatalf("CT state = %+v, %v", s, err)
	}
	gone := MemberClaim{Member: MemberRef{Kind: PoolKindCT, Namespace: "vdi", Name: "desk-9"}, Pool: "desk"}
	if s, _ := k.MemberState(gone); s.Phase != string(CTMemberMissing) {
		t.Fatalf("missing CT state = %+v", s)
	}
	f.member("desk-1").PodPhase = ""
	if err := k.StartMember(ct); err != nil || f.starts["desk-1"] != 1 {
		t.Fatalf("CT start: %v (starts %d)", err, f.starts["desk-1"])
	}
}

func TestKubeCluster_ClaimAndReleaseCTMember(t *testing.T) {
	withFake(t)
	f := newFakeCT(t)
	applyAndReconcile(t, deskSpec(1))
	k := KubeCluster()
	member, err := k.ClaimMember(PoolRef{Kind: PoolKindCT, Namespace: "vdi", Name: "desk"}, "alice")
	if err != nil || member != "desk-1" || f.leaseHolder("desk-1") != "alice" {
		t.Fatalf("CT claim = %q, %v", member, err)
	}
	c := MemberClaim{Member: MemberRef{Kind: PoolKindCT, Namespace: "vdi", Name: "desk-1"}, Pool: "desk", Holder: "mallory"}
	if err := k.ReleaseMember(c); err == nil || f.leaseHolder("desk-1") != "alice" {
		t.Fatalf("a release naming the wrong holder ended alice's claim: %v", err)
	}
	c.Holder = "alice"
	if err := k.ReleaseMember(c); err != nil || f.leaseCount() != 0 || f.creates["desk-1"] != 2 {
		t.Fatalf("release: %v (leases %d, creates %d)", err, f.leaseCount(), f.creates["desk-1"])
	}
}

func TestClaim_ReturnsTheMemberAlreadyHeldFirst(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[
		{"metadata":{"name":"devpool-1","labels":{"corral.dev/vdi-pool":"devpool"}},"status":{"printableStatus":"Running"}},
		{"metadata":{"name":"devpool-2","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-assigned-to":"alice_example.com"},
			"annotations":{"corral.dev/vdi-assigned-to":"alice@example.com"}},"status":{"printableStatus":"Running"}}
	]}`, nil)
	fake.AddResponseKV("kubectl", []string{"create", "-f", "-"}, "", &fakeErr{"AlreadyExists"})
	fake.AddResponseKV("kubectl", []string{"get", "lease", leaseName("devpool-2"), "-n", "corral-vms", "-o", "json"},
		`{"metadata":{"resourceVersion":"4"},"spec":{"holderIdentity":"alice@example.com","renewTime":"2099-01-01T00:00:00Z","leaseDurationSeconds":3600}}`, nil)
	fake.AddResponseKV("kubectl", []string{"label", "vm", "devpool-2", "-n", "corral-vms", labelPool + "=devpool", labelAssignedTo + "=alice_example.com", "--overwrite"}, "", nil)
	fake.AddPrefixResponse("kubectl annotate vm devpool-2 -n corral-vms "+annoClaimedAt+"=", "", nil)

	got, err := Claim("corral-vms", "devpool", "alice@example.com")
	if err != nil || got != "devpool-2" {
		t.Fatalf("Claim = %q, %v; want alice's existing devpool-2", got, err)
	}
	var annotated bool
	for _, c := range fake.Calls() {
		if c.Args[0] == "annotate" && strings.Contains(strings.Join(c.Args, " "), annoAssignedTo+"=alice@example.com") {
			annotated = true
		}
	}
	if !annotated {
		t.Error("the exact identity was not recorded in the assigned-to annotation")
	}
}

func TestClaim_StartFailureKeepsTheClaim(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"},
		`{"items":[{"metadata":{"name":"devpool-1","labels":{"corral.dev/vdi-pool":"devpool"}},"status":{"printableStatus":"Stopped"}}]}`, nil)
	fake.AddResponseKV("kubectl", []string{"create", "-f", "-"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"label", "vm", "devpool-1", "-n", "corral-vms", labelPool + "=devpool", labelAssignedTo + "=alice", "--overwrite"}, "", nil)
	fake.AddPrefixResponse("kubectl annotate vm devpool-1 -n corral-vms "+annoClaimedAt+"=", "", nil)
	fake.AddResponseKV("/fake/bin/virtctl", []string{"start", "devpool-1", "-n", "corral-vms"}, "", &fakeErr{"insufficient memory"})

	got, err := Claim("corral-vms", "devpool", "alice")
	var startErr *StartError
	if got != "devpool-1" || !errors.As(err, &startErr) || startErr.Member != "devpool-1" {
		t.Fatalf("Claim = %q, %v; want devpool-1 with a StartError", got, err)
	}
	for _, c := range fake.Calls() {
		if c.Args[0] == "delete" {
			t.Fatalf("a failed start withdrew the claim: %+v", c)
		}
	}
}

func TestClaim_ErrorsAreTyped(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=ghost"}, `{"items":[]}`, nil)
	if _, err := Claim("corral-vms", "ghost", "alice"); !errors.Is(err, ErrPoolNotFound) {
		t.Errorf("missing pool: %v", err)
	}
	if _, err := Claim("corral-vms", "ghost", CTReconcilerHolder); err == nil {
		t.Error("claimed as the reconciler")
	}
}

func TestRelease_StopFailureKeepsTheClaim(t *testing.T) {
	fake := withFake(t)
	fake.AddResponse("kubectl "+leaseGetArgs, leaseJSON("alice", time.Now().UTC().Format(time.RFC3339Nano), "7"), nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, vmJSON("devpool-1"), nil)
	fake.AddResponseKV("/fake/bin/virtctl", []string{"stop", "devpool-1", "-n", "corral-vms"}, "", &fakeErr{"connection refused"})
	err := Release("corral-vms", "devpool-1", "alice")
	if err == nil || !strings.Contains(err.Error(), "claim is kept") {
		t.Fatalf("Release = %v, want a retryable stop failure", err)
	}
	for _, c := range fake.Calls() {
		if c.Args[0] == "delete" || c.Args[0] == "label" || c.Args[0] == "annotate" {
			t.Fatalf("a failed stop changed the claim: %+v", c)
		}
	}
}

func TestRelease_AlreadyStoppedMemberStillReleases(t *testing.T) {
	fake := withFake(t)
	fake.AddResponse("kubectl "+leaseGetArgs, leaseJSON("alice", time.Now().UTC().Format(time.RFC3339Nano), "7"), nil)
	fake.AddResponseKV("/fake/bin/virtctl", []string{"stop", "devpool-1", "-n", "corral-vms"}, "", &fakeErr{"VM is not running"})
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, vmJSON("devpool-1"), nil)
	fake.AddResponseKV("kubectl", []string{"label", "vm", "devpool-1", "-n", "corral-vms", labelPool + "=devpool", labelAssignedTo + "-", "--overwrite"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"annotate", "vm", "devpool-1", "-n", "corral-vms", annoClaimedAt + "-", annoAssignedTo + "-", "--overwrite"}, "", nil)
	fake.AddPrefixResponse("kubectl delete", "", nil)
	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatalf("Release of a stopped member: %v", err)
	}
}

func TestLabelSafe(t *testing.T) {
	cases := map[string]string{
		"alice":                        "alice",
		"alice@example.com":            "alice_example.com",
		"@github":                      "github",
		"--":                           "claimed",
		strings.Repeat("a", 70) + "@x": strings.Repeat("a", 63),
	}
	for in, want := range cases {
		if got := labelSafe(in); got != want {
			t.Errorf("labelSafe(%q) = %q, want %q", in, got, want)
		}
	}
}

// vmJSON is a persistent member of devpool.
func vmJSON(name string) string {
	return `{"metadata":{"name":"` + name + `","labels":{"corral.dev/vdi-pool":"devpool"}},"status":{"printableStatus":"Running"}}`
}

func TestKubeCluster_UpdateClaimWritesPresenceUnderTheVersion(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"replace", "-f", "-"}, "", nil)
	at := time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	c := MemberClaim{
		Member: MemberRef{Kind: PoolKindCT, Namespace: "vdi", Name: "lab-1"}, Pool: "lab", Holder: "alice",
		AcquiredAt: at, RenewedAt: at.Add(time.Hour), Duration: time.Hour, Version: "42",
		Session: SessionMarks{ConnectedAt: at.Add(time.Minute), DisconnectedAt: at.Add(2 * time.Minute)},
	}
	updated, err := KubeCluster().UpdateClaim(c)
	if err != nil || !updated {
		t.Fatalf("UpdateClaim = %v, %v", updated, err)
	}
	var l lease
	if err := json.Unmarshal([]byte(fake.LastCall().Stdin), &l); err != nil {
		t.Fatal(err)
	}
	if l.Metadata.Name != "corral-vdi-ct-lab-1" || l.Metadata.ResourceVersion != "42" || l.Metadata.Labels[labelCTPool] != "lab" {
		t.Fatalf("lease metadata = %+v", l.Metadata)
	}
	if l.Spec.HolderIdentity != "alice" || l.Spec.AcquireTime != "2026-10-15T09:00:00.000000Z" || l.Spec.RenewTime != "2026-10-15T10:00:00.000000Z" || l.Spec.LeaseDurationSeconds != 3600 {
		t.Fatalf("lease spec = %+v", l.Spec)
	}
	back := claimOf("vdi", l)
	if !back.Session.ConnectedAt.Equal(c.Session.ConnectedAt) || !back.Session.DisconnectedAt.Equal(c.Session.DisconnectedAt) || back.Member != c.Member {
		t.Fatalf("round trip = %+v", back)
	}

	fake.AddResponseKV("kubectl", []string{"replace", "-f", "-"}, "", &fakeErr{"Conflict"})
	if updated, err := KubeCluster().UpdateClaim(c); err != nil || updated {
		t.Fatalf("conflicting UpdateClaim = %v, %v; want false, nil", updated, err)
	}
	c.Version = ""
	if _, err := KubeCluster().UpdateClaim(c); err == nil {
		t.Fatal("UpdateClaim without a version must fail")
	}
}

func TestCreatePool_EphemeralMarksMembers(t *testing.T) {
	fake := withFake(t)
	noPoolSettings(fake)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden", "-n", "corral-vms", "-o", "name"}, "vm/golden", nil)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", "name"}, "vm/devpool-1", nil)
	fake.AddPrefixResponse("kubectl label vm devpool-1", "", nil)
	fake.AddPrefixResponse("kubectl annotate vm devpool-1", "", nil)

	if _, err := CreatePool(CreateOpts{Name: "devpool", Namespace: "corral-vms", From: "golden", Size: 1, Ephemeral: true}); err != nil {
		t.Fatal(err)
	}
	var mode, golden bool
	for _, c := range fake.Calls() {
		all := strings.Join(c.Args, " ")
		mode = mode || strings.Contains(all, labelMode+"="+PoolModeEphemeral)
		golden = golden || strings.Contains(all, annoGolden+"=golden")
	}
	if !mode || !golden {
		t.Fatalf("ephemeral marks: mode=%v golden=%v", mode, golden)
	}
}

func ephemeralVMJSON(name string) string {
	return `{"metadata":{"name":"` + name + `","labels":{"corral.dev/vdi-pool":"devpool","corral.dev/vdi-mode":"ephemeral"},` +
		`"annotations":{"corral.dev/vdi-golden":"golden"}},"status":{"printableStatus":"Running"}}`
}

func scriptRecycle(fake interface {
	AddResponseKV(string, []string, string, error)
	AddPrefixResponse(string, string, error)
}) {
	fake.AddPrefixResponse("/fake/bin/virtctl stop devpool-1", "", nil)
	fake.AddResponseKV("kubectl", []string{"replace", "-f", "-"}, "", nil)
	fake.AddPrefixResponse("kubectl delete", "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json"}, `{"items":[]}`, nil) // DeleteVM looks for other VMs that mount a disk
	fake.AddPrefixResponse("kubectl get pvc -n corral-vms -l corral.dev/vm=devpool-1", "", nil)
	fake.AddPrefixResponse("kubectl get datavolume -n corral-vms -l corral.dev/vm=devpool-1", "", nil)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", "name"}, "vm/devpool-1", nil)
	fake.AddPrefixResponse("kubectl label vm devpool-1", "", nil)
	fake.AddPrefixResponse("kubectl annotate vm devpool-1", "", nil)
}

func TestRelease_EphemeralMemberIsRecreatedFromGolden(t *testing.T) {
	fake := withFake(t)
	fake.AddResponse("kubectl "+leaseGetArgs, leaseJSON("alice", time.Now().UTC().Format(time.RFC3339Nano), "7"), nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, ephemeralVMJSON("devpool-1"), nil)
	scriptRecycle(fake)

	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
	var deletedVM, cloned, deletedLease int
	for _, c := range fake.Calls() {
		all := strings.Join(c.Args, " ")
		switch {
		case strings.HasPrefix(all, "delete vm devpool-1 "): // the member, not its bootc builder
			deletedVM++
		case strings.HasPrefix(all, "apply") && strings.Contains(c.Stdin, `"name":"golden"`) && strings.Contains(c.Stdin, "devpool-1"):
			cloned++
			if deletedVM == 0 {
				t.Fatal("cloned before the old member was deleted")
			}
		case strings.HasPrefix(all, "delete --raw") && strings.Contains(all, leaseName("devpool-1")):
			deletedLease++
			if cloned == 0 {
				t.Fatal("the claim ended before the member was recreated")
			}
		}
	}
	if deletedVM != 1 || cloned != 1 || deletedLease != 1 {
		t.Fatalf("deletedVM=%d cloned=%d deletedLease=%d", deletedVM, cloned, deletedLease)
	}
}

func TestRelease_EphemeralRecreateFailureKeepsTheClaim(t *testing.T) {
	fake := withFake(t)
	fake.AddResponse("kubectl "+leaseGetArgs, leaseJSON("alice", time.Now().UTC().Format(time.RFC3339Nano), "7"), nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, ephemeralVMJSON("devpool-1"), nil)
	scriptRecycle(fake)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "", &fakeErr{"admission webhook denied"})

	if err := Release("corral-vms", "devpool-1", "alice"); err == nil || !strings.Contains(err.Error(), "claim is kept") {
		t.Fatalf("Release = %v, want a retryable recreate failure", err)
	}
	for _, c := range fake.Calls() {
		if strings.HasPrefix(strings.Join(c.Args, " "), "delete --raw") {
			t.Fatal("a failed recreate ended the claim")
		}
	}
}

func TestRelease_RetryRecreatesAMemberAFailedRecycleDeleted(t *testing.T) {
	cloned, deleted := retryRelease(t, `{"items":[]}`)
	if !cloned {
		t.Fatal("the deleted member was not recreated from the golden VM of its siblings")
	}
	if !deleted {
		t.Error("clones that began in the meantime stay")
	}
}

// Storage that copies the disk can need longer than one try waits.
func TestRelease_RetryGoesOnWithTheCloneThatRuns(t *testing.T) {
	clone := func(from, phase string, age time.Duration) string {
		return fmt.Sprintf(`{"metadata":{"creationTimestamp":%q},"spec":{"source":{"name":%q}},"status":{"phase":%q}}`,
			time.Now().Add(-age).UTC().Format(time.RFC3339), from, phase)
	}
	runs := clone("golden", "SnapshotInProgress", 2*time.Minute)
	for name, c := range map[string]struct {
		clones string
		goesOn bool
	}{
		"runs":           {runs, true},
		"no phase yet":   {clone("golden", "", 0), true},
		"old template":   {clone("golden-0", "SnapshotInProgress", time.Minute), false},
		"failed":         {clone("golden", "Failed", time.Minute), false},
		"done, but gone": {clone("golden", "Succeeded", time.Minute), false},
		"stuck":          {clone("golden", "SnapshotInProgress", 31*time.Minute), false},
		"two":            {runs + "," + runs, false},
		// A retry that waits for this one would never end well.
		"dead snapshot": {strings.Replace(runs, `"phase":`, `"snapshotName":"dead","phase":`, 1), false},
	} {
		t.Run(name, func(t *testing.T) {
			cloned, deleted := retryRelease(t, `{"items":[`+c.clones+`]}`)
			if cloned == c.goesOn || deleted == c.goesOn {
				t.Errorf("a new clone: %v, old ones deleted: %v", cloned, deleted)
			}
		})
	}
}

// retryRelease releases a member whose VM is deleted already.
func retryRelease(t *testing.T, clones string) (cloned, deleted bool) {
	t.Helper()
	fake := withFake(t)
	fake.AddPrefixResponse("kubectl get vmclone -n corral-vms -l corral.dev/vm=devpool-1 -o json", clones, nil)
	fake.AddPrefixResponse("kubectl get vmsnapshot dead ", `{"status":{"phase":"Failed"}}`, nil)
	fake.AddResponse("kubectl "+leaseGetArgs, `{"metadata":{"name":"corral-vdi-devpool-1","resourceVersion":"7","labels":{"corral.dev/vdi-pool":"devpool"}},`+
		`"spec":{"holderIdentity":"alice","renewTime":"2099-01-01T00:00:00Z","leaseDurationSeconds":3600}}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"},
		`{"items":[`+ephemeralVMJSON("devpool-2")+`]}`, nil)
	scriptRecycle(fake)

	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
	for _, c := range fake.Calls() {
		cloned = cloned || (c.Args[0] == "apply" && strings.Contains(c.Stdin, `"name":"golden"`))
		deleted = deleted || (c.Args[0] == "delete" && strings.HasPrefix(c.Args[1], "virtualmachineclones"))
		if strings.HasPrefix(strings.Join(c.Args, " "), "delete vm") {
			t.Fatal("deleted a member that does not exist")
		}
	}
	return cloned, deleted
}

// A recycle that fails after the clone leaves a VM with only the golden
// VM's labels. The claim Lease must say that the member is ephemeral
// before the recycle starts, because the Lease is what survives (#757).
func TestRelease_EphemeralRecycleMarksTheClaimBeforeItStarts(t *testing.T) {
	fake := withFake(t)
	fake.AddResponse("kubectl "+leaseGetArgs, leaseJSON("alice", time.Now().UTC().Format(time.RFC3339Nano), "7"), nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, ephemeralVMJSON("devpool-1"), nil)
	scriptRecycle(fake)
	fake.AddPrefixResponse("kubectl label vm devpool-1", "", &fakeErr{"etcdserver: request timed out"})

	if err := Release("corral-vms", "devpool-1", "alice"); err == nil || !strings.Contains(err.Error(), "claim is kept") {
		t.Fatalf("Release = %v, want a retryable failure after the clone", err)
	}
	var marked, cloned bool
	for _, c := range fake.Calls() {
		all := strings.Join(c.Args, " ")
		switch {
		case all == "replace -f -":
			var l lease
			if err := json.Unmarshal([]byte(c.Stdin), &l); err != nil {
				t.Fatal(err)
			}
			if l.Metadata.Annotations[annoGolden] != "golden" || l.Metadata.ResourceVersion != "7" {
				t.Fatalf("lease write = %+v, want the golden VM under version 7", l.Metadata)
			}
			marked = true
		case strings.HasPrefix(all, "delete vm devpool-1 "), all == "apply -f -":
			cloned = cloned || all == "apply -f -"
			if !marked {
				t.Fatalf("%q ran before the claim recorded the ephemeral mode", all)
			}
		case strings.HasPrefix(all, "delete --raw"):
			t.Fatal("a failed recycle ended the claim")
		}
	}
	if !marked || !cloned {
		t.Fatalf("marked=%v cloned=%v", marked, cloned)
	}
}

// The retry finds the clone that the failed recycle left: it has the
// golden VM's labels and no ephemeral mark, and the pool has no sibling to
// ask. The mark on the claim must still make the release recycle it (#757).
func TestRelease_RetryRecyclesACloneThatLostItsEphemeralMark(t *testing.T) {
	fake := withFake(t)
	fake.AddResponse("kubectl "+leaseGetArgs, `{"metadata":{"name":"corral-vdi-devpool-1","resourceVersion":"8","labels":{"corral.dev/vdi-pool":"devpool"},`+
		`"annotations":{"corral.dev/vdi-golden":"golden"}},"spec":{"holderIdentity":"alice","renewTime":"2099-01-01T00:00:00Z","leaseDurationSeconds":3600}}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"},
		`{"metadata":{"name":"devpool-1","labels":{"app":"desktop"}},"status":{"printableStatus":"Running"}}`, nil)
	scriptRecycle(fake)

	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
	var cloned, remarked, deletedLease bool
	for _, c := range fake.Calls() {
		all := strings.Join(c.Args, " ")
		cloned = cloned || (all == "apply -f -" && strings.Contains(c.Stdin, `"name":"golden"`))
		remarked = remarked || strings.HasPrefix(all, "label vm devpool-1 -n corral-vms "+labelMode+"="+PoolModeEphemeral)
		deletedLease = deletedLease || (strings.HasPrefix(all, "delete --raw") && strings.Contains(all, leaseName("devpool-1")))
		if all == "replace -f -" {
			t.Fatal("rewrote a claim that already has the mark")
		}
	}
	if !cloned || !remarked || !deletedLease {
		t.Fatalf("cloned=%v remarked=%v deletedLease=%v: the member went back to the pool as persistent", cloned, remarked, deletedLease)
	}
}

// A presence update between a failed release and its retry must keep the
// ephemeral mark on the claim (#757).
func TestKubeCluster_ClaimRoundTripKeepsTheEphemeralMark(t *testing.T) {
	var l lease
	l.Metadata.Labels = map[string]string{labelPool: "devpool", labelVDIMember: "devpool-1"}
	l.Metadata.Annotations = map[string]string{annoGolden: "golden"}
	c := claimOf("corral-vms", l)
	c.Session.ConnectedAt = time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)
	if got := claimLease(c).Metadata.Annotations[annoGolden]; got != "golden" {
		t.Fatalf("golden after round trip = %q", got)
	}
}

// The broker writes the whole Lease when it renews a claim. What the update
// program and the holder said must stay on it.
func TestKubeCluster_ClaimRoundTripKeepsTheUpdateMarks(t *testing.T) {
	var l lease
	l.Metadata.Labels = map[string]string{labelPool: "devpool", labelVDIMember: "devpool-1"}
	l.Metadata.Annotations = map[string]string{annoUpdateReady: "v2", annoUpdateNow: "v1", annoUpdateBy: "2030-01-02T18:00:00Z"}
	c := claimOf("corral-vms", l)
	if c.Update.Accepted() {
		t.Error("a yes to v1 counts for v2")
	}
	got := claimLease(c).Metadata.Annotations
	if got[annoUpdateReady] != "v2" || got[annoUpdateNow] != "v1" || got[annoUpdateBy] != "2030-01-02T18:00:00Z" {
		t.Fatalf("after round trip: %v", got)
	}
}

func TestRelease_MissingPersistentMemberJustEndsTheClaim(t *testing.T) {
	fake := withFake(t)
	fake.AddResponse("kubectl "+leaseGetArgs, `{"metadata":{"name":"corral-vdi-devpool-1","resourceVersion":"7","labels":{"corral.dev/vdi-pool":"devpool"}},`+
		`"spec":{"holderIdentity":"alice","renewTime":"2099-01-01T00:00:00Z","leaseDurationSeconds":3600}}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "--ignore-not-found", "-o", "json"}, "", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", labelPool + "=devpool"}, `{"items":[`+vmJSON("devpool-2")+`]}`, nil)
	fake.AddPrefixResponse("kubectl delete --raw", "", nil)
	if err := Release("corral-vms", "devpool-1", "alice"); err != nil {
		t.Fatal(err)
	}
}

func TestKubeCluster_PoolsReportsEphemeralVMPools(t *testing.T) {
	fake := withFake(t)
	fake.AddPrefixResponse("kubectl get lease -n vdi -l corral.dev/vdi-reserved -o jsonpath=", "", nil)
	newFakeCT(t)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "vdi", "-o", "json", "-l", labelPool}, `{"items":[`+ephemeralVMJSON("devpool-1")+`]}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "-n", "vdi", "-l", labelVDIMember, "-o", "json"}, `{"items":[]}`, nil)
	pools, err := KubeCluster().Pools("vdi")
	if err != nil || len(pools) != 1 || pools[0].Mode != PoolModeEphemeral || pools[0].Free != 1 {
		t.Fatalf("pools = %+v, %v", pools, err)
	}
}

// A desktop has the old rules while its display allows what the VM may not
// have any more.
func TestKubeCluster_OldRules(t *testing.T) {
	fake := withFake(t)
	kubevirt.SetPackageRunner(fake)
	t.Cleanup(func() { kubevirt.SetPackageRunner(shell.Real{}) })
	fake.AddPrefixResponse("kubectl get vm vmdesk-1 -n vdi", `{"spec":{"template":{"metadata":{"annotations":{"corral.dev/display-held-back":"clipboard"}}}},"status":{"printableStatus":"Running"}}`, nil)
	vm := MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: "vmdesk-1"}, Pool: "vmdesk"}
	for allows, old := range map[string]bool{"clipboard,files": true, "files": false, "": false} {
		fake.AddPrefixResponse("kubectl get pods -n vdi -l vm.kubevirt.io/name=vmdesk-1", "launcher node-1 hook-sidecar-0 "+allows+"\n", nil)
		if s, err := KubeCluster().MemberState(vm); err != nil || !s.Integrated || s.OldRules != old {
			t.Errorf("running with %q: %+v, %v", allows, s, err)
		}
	}
}

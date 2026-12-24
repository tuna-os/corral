package vdi

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const homeSettings = `{"size":"20Gi"}`

// homePool is a pool with home disks in a simulated cluster.
func homePool(t *testing.T, seed int64, size int, ephemeral bool) *simKube {
	t.Helper()
	s := newSim(t, seed)
	s.addPool("desk", size, ephemeral, homeSettings)
	return s
}

func mustClaim(t *testing.T, s *simKube, who string) string {
	t.Helper()
	m, err := Claim(simNS, "desk", who)
	if err != nil {
		t.Fatalf("claim for %s: %v\n%s", who, err, strings.Join(s.log, "\n"))
	}
	s.hasHome(m, who)
	return m
}

// hasHome checks that member runs with the home disk of who and no other.
func (s *simKube) hasHome(member, who string) {
	s.t.Helper()
	want := homeName("desk", who)
	if defined, runs := s.homeOf(member); defined != want || runs != want {
		s.t.Fatalf("%s for %s: defined with %q, runs with %q, want %s\n%s", member, who, defined, runs, want, strings.Join(s.log, "\n"))
	}
	h, _, err := getHome(simNS, want)
	if err != nil || h.Member != member || h.Owner != who {
		s.t.Fatalf("home disk of %s = %+v, %v, want it on %s", who, h, err, member)
	}
}

// isFree checks that nothing of a claim is left on member.
func (s *simKube) isFree(member string) {
	s.t.Helper()
	defined, runs := s.homeOf(member)
	if s.holder(member) != "" || defined != "" || runs != "" || s.vmis[member] != nil {
		s.t.Fatalf("%s is not free: holder %q, home disk %q/%q, VMI %v", member, s.holder(member), defined, runs, s.vmis[member])
	}
	if vm := s.objects["vm/"+member]; vm != nil && sessionOf(templateSpec(vm)["volumes"]) != "" {
		s.t.Fatalf("free desktop %s has a session disk", member)
	}
}

func TestHome_FollowsThePerson(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		t.Run(fmt.Sprintf("ephemeral=%v", ephemeral), func(t *testing.T) {
			s := homePool(t, 1, 2, ephemeral)
			first := mustClaim(t, s, "alice@example.com")
			uid := s.homes[homeName("desk", "alice@example.com")]
			if err := Release(simNS, first, "alice@example.com"); err != nil {
				t.Fatal(err)
			}
			s.isFree(first)
			if got := mustClaim(t, s, "bob@example.com"); got != first {
				t.Fatalf("bob got %s, want %s", got, first)
			}
			second := mustClaim(t, s, "alice@example.com")
			if second == first {
				t.Fatal("alice got the desktop of bob")
			}
			if s.homes[homeName("desk", "alice@example.com")] != uid {
				t.Fatal("alice got another home disk")
			}
			if again := mustClaim(t, s, "alice@example.com"); again != second {
				t.Fatalf("a second claim gave %s, want %s", again, second)
			}
			// The disk that the VM had is still there and first.
			spec := templateSpec(s.objects["vm/"+second])
			disks := spec["domain"].(simObject)["devices"].(simObject)["disks"].([]any)
			if len(disks) != 2 || disks[0].(simObject)["bootOrder"] == nil || disks[1].(simObject)["serial"] != "corral-home" {
				t.Fatalf("disks = %v", disks)
			}
		})
	}
}

func TestHome_NameHidesTheIdentity(t *testing.T) {
	name := homeName("desk", "alice@example.com")
	if strings.Contains(name, "alice") || strings.ContainsAny(name, "@_.") || len(name) > 63 {
		t.Errorf("name = %q", name)
	}
	if name == homeName("desk", "bob@example.com") || name == homeName("lab", "alice@example.com") {
		t.Error("two home disks have one name")
	}
	// `corral gc` and the delete of a VM know disks by these endings.
	for _, suffix := range []string{"-disk", "-data", "-iso"} {
		if strings.HasSuffix(name, suffix) {
			t.Errorf("%s looks like the disk of a VM", name)
		}
	}
	s := homePool(t, 1, 1, false)
	mustClaim(t, s, "alice@example.com")
	pvc, err := json.Marshal(s.objects["pvc/"+name])
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"corral.dev/managed", `"corral.dev/vm"`} {
		if strings.Contains(string(pvc), label) {
			t.Errorf("the home disk has %s, so a clean-up could delete it: %s", label, pvc)
		}
	}
}

func TestHome_PoolWithoutHomesStaysAsItWas(t *testing.T) {
	s := newSim(t, 1)
	s.addPool("desk", 1, false, "")
	m, err := Claim(simNS, "desk", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if defined, _ := s.homeOf(m); defined != "" || len(s.homes) != 0 {
		t.Fatalf("a pool without home disks made %v", s.homes)
	}
}

// A free member runs when its template ran, or when an update program has just
// used it. It must not go to a person without the home disk.
func TestHome_RunningFreeMemberIsStoppedFirst(t *testing.T) {
	s := homePool(t, 1, 1, false)
	if err := s.power("start", "desk-1"); err != nil {
		t.Fatal(err)
	}
	mustClaim(t, s, "alice")
}

// A desktop in use is not stopped to put the disk in: the person could lose work.
func TestHome_DesktopInUseIsNotStopped(t *testing.T) {
	s := homePool(t, 1, 1, false)
	mustClaim(t, s, "alice")
	s.vmis["desk-1"].volumes = []any{}
	var startErr *StartError
	if _, err := Claim(simNS, "desk", "alice"); !errors.As(err, &startErr) || !errors.Is(err, errRunsWithoutHome) {
		t.Fatalf("claim = %v", err)
	}
	if s.vmis["desk-1"] == nil || s.vmis["desk-1"].stopping > 0 {
		t.Fatal("the desktop was stopped")
	}
}

func TestHome_SecondDesktopIsRefused(t *testing.T) {
	s := homePool(t, 1, 3, false)
	mustClaim(t, s, "alice")
	// The claim on desk-1 is alice's, but her list of desktops does not show
	// it: what a second claim at the same moment sees.
	vm := s.objects["vm/desk-1"]
	sub(meta(vm), "annotations")[annoAssignedTo] = "somebody"
	if m, err := Claim(simNS, "desk", "alice"); !errors.Is(err, ErrHomeBusy) || m != "" {
		t.Fatalf("second claim = %q, %v, want ErrHomeBusy", m, err)
	}
	s.isFree("desk-2")
	s.isFree("desk-3")
	s.hasHome("desk-1", "alice")
}

// Somebody made a VM by hand that has the disk, without any mark.
func TestHome_VMOutsideThePoolKeepsTheDisk(t *testing.T) {
	s := homePool(t, 1, 1, false)
	m := mustClaim(t, s, "alice")
	if err := Release(simNS, m, "alice"); err != nil {
		t.Fatal(err)
	}
	s.addVM("rescue", nil, nil)
	if _, err := setHomeVolume(simNS, "rescue", homeName("desk", "alice")); err != nil {
		t.Fatal(err)
	}
	if err := s.power("start", "rescue"); err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(simNS, "desk", "alice"); !errors.Is(err, ErrHomeBusy) || !strings.Contains(err.Error(), "rescue") {
		t.Fatalf("claim = %v, want ErrHomeBusy with the name of the VM", err)
	}
	s.isFree(m)
}

func TestHome_ReleaseWaitsForTheVMAndKeepsTheClaim(t *testing.T) {
	s := homePool(t, 1, 2, false)
	old := homeStopTimeout
	homeStopTimeout = 5 * time.Millisecond
	t.Cleanup(func() { homeStopTimeout = old })
	m := mustClaim(t, s, "alice")
	s.vmis[m].stuck = true // the node is gone, for example
	if err := Release(simNS, m, "alice"); err == nil || !strings.Contains(err.Error(), "claim is kept") {
		t.Fatalf("release = %v", err)
	}
	if s.holder(m) != "alice" {
		t.Fatal("the claim ended while the VM still has the disk")
	}
	h, _, err := getHome(simNS, homeName("desk", "alice"))
	if err != nil || h.Member != m {
		t.Fatalf("home disk = %+v, %v", h, err)
	}
	s.vmis[m].stuck = false
	if err := Release(simNS, m, "alice"); err != nil {
		t.Fatal(err)
	}
	s.isFree(m)
}

// The program that updates free desktops starts them without a home disk.
func TestHome_FreeMemberForAnUpdateProgram(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		s := homePool(t, 1, 1, ephemeral)
		m := mustClaim(t, s, "alice")
		if err := Release(simNS, m, "alice"); err != nil {
			t.Fatal(err)
		}
		if err := s.power("start", m); err != nil {
			t.Fatal(err)
		}
		if _, runs := s.homeOf(m); runs != "" {
			t.Fatalf("an update would run with home disk %s", runs)
		}
	}
}

func TestHome_DeletedPoolKeepsTheDisks(t *testing.T) {
	s := homePool(t, 1, 2, false)
	mustClaim(t, s, "alice")
	if err := DeletePool(simNS, "desk"); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		s.tick()
	}
	if s.objects["vm/desk-1"] != nil || s.holder("desk-1") != "" {
		t.Fatal("the pool is still there")
	}
	s.addPool("desk", 2, false, homeSettings)
	mustClaim(t, s, "alice") // the same disk: check() compares the uid
}

func TestDeleteHome(t *testing.T) {
	s := homePool(t, 1, 1, false)
	m := mustClaim(t, s, "alice")
	name := homeName("desk", "alice")
	if err := DeleteHome(simNS, name); !errors.Is(err, ErrHomeBusy) {
		t.Fatalf("delete of a disk in use = %v", err)
	}
	if err := DeleteHome(simNS, "golden-disk"); !errors.Is(err, ErrNoHome) {
		t.Fatalf("delete of a disk that does not exist = %v", err)
	}
	s.put("pvc", simObject{"metadata": simObject{"name": "database"}, "spec": simObject{}})
	if err := DeleteHome(simNS, "database"); !errors.Is(err, ErrNoHome) || s.objects["pvc/database"] == nil {
		t.Fatalf("delete of a PVC that is no home disk = %v", err)
	}
	if err := Release(simNS, m, "alice"); err != nil {
		t.Fatal(err)
	}
	homes, err := ListHomes(simNS, "desk")
	if err != nil || len(homes) != 1 || homes[0].Owner != "alice" || homes[0].Member != "" || homes[0].Size != "20Gi" {
		t.Fatalf("homes = %+v, %v", homes, err)
	}
	if err := DeleteHome(simNS, name); err != nil || s.objects["pvc/"+name] != nil {
		t.Fatalf("delete = %v", err)
	}
}

// A claim that takes the disk between the look and the delete wins.
func TestDeleteHome_LosesAgainstAClaim(t *testing.T) {
	for seed := range int64(200) {
		s := homePool(t, seed, 1, false)
		m := mustClaim(t, s, "alice")
		if err := Release(simNS, m, "alice"); err != nil {
			t.Fatal(err)
		}
		var claimErr error
		s.runAll(
			func() { _, claimErr = Claim(simNS, "desk", "alice") },
			func() { _ = DeleteHome(simNS, homeName("desk", "alice")) }, // remove() checks that nobody has it
		)
		if claimErr == nil {
			s.hasHome(m, "alice")
		}
	}
}

func TestHomeSettings_Validate(t *testing.T) {
	for _, bad := range []HomeSettings{{}, {Size: "20"}, {Size: "-1Gi"}, {Size: "big"}, {Size: "1Gi", AccessMode: "ReadOnlyMany"}} {
		if bad.Validate() == nil {
			t.Errorf("%+v is accepted", bad)
		}
	}
	if err := (HomeSettings{Size: "20Gi", AccessMode: "ReadWriteOncePod"}).Validate(); err != nil {
		t.Error(err)
	}
}

func TestKubeCluster_ClaimRoundTripKeepsTheHomeMark(t *testing.T) {
	var l lease
	l.Metadata.Labels = map[string]string{labelPool: "desk", labelVDIMember: "desk-1"}
	l.Metadata.Annotations = map[string]string{annoHome: homeSettings}
	if got := claimLease(claimOf(simNS, l)).Metadata.Annotations[annoHome]; got != homeSettings {
		t.Fatalf("after round trip: %q", got)
	}
}

// Each command of a claim and of a release fails or kills Corral once. A retry
// must always get the person the same files, and lose nothing.
func TestHome_FaultAtEachStep(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		for _, fault := range []simFault{simFailBefore, simFailAfter, simCrash} {
			for _, op := range []string{"claim", "release"} {
				step := 1
				for ; ; step++ {
					if !faultAt(t, ephemeral, fault, op, step) {
						break
					}
				}
				if step < 10 {
					t.Errorf("%s has only %d steps", op, step)
				}
			}
		}
	}
}

// faultAt reports false when the operation has fewer than step commands.
func faultAt(t *testing.T, ephemeral bool, fault simFault, op string, step int) bool {
	s := homePool(t, int64(step), 2, ephemeral)
	member := ""
	if op == "release" {
		member = mustClaim(t, s, "alice")
	}
	base, hit := s.calls, false
	s.inject = func(n int, _ string) simFault {
		if n == base+step {
			hit = true
			return fault
		}
		return simOK
	}
	s.runAll(func() {
		if op == "claim" {
			_, _ = Claim(simNS, "desk", "alice")
		} else {
			_ = Release(simNS, member, "alice")
		}
	})
	s.inject = nil
	if !hit {
		return false
	}
	// Who did not lose the claim tries the same again. Then somebody else comes.
	if op == "release" && s.holder(member) == "alice" {
		if err := Release(simNS, member, "alice"); err != nil {
			t.Fatalf("release again after a fault at step %d: %v\n%s", step, err, strings.Join(s.log, "\n"))
		}
		s.isFree(member)
	}
	got := mustClaim(t, s, "alice")
	mustClaim(t, s, "bob")
	if err := Release(simNS, got, "alice"); err != nil {
		t.Fatalf("release after a fault at step %d: %v\n%s", step, err, strings.Join(s.log, "\n"))
	}
	s.isFree(got)
	mustClaim(t, s, "alice")
	return true
}

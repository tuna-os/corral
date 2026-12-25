package vdi

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestHome_Random runs claims, releases, starts, stops, updates of the pool and
// an update program against the simulated cluster, up to four at the same time,
// with commands that fail and callers that die. After each command the cluster
// checks that no home disk is on two running VMs, that none is gone, and that
// nobody's session runs on a desktop that they do not hold.
//
// "one process" is `corral web`: its operations share the member locks.
// "many processes" has no locks, as with `corral vdi` beside the broker.
//
// CORRAL_VDI_RANDOM sets the number of seeds for a longer run.
func TestHome_Random(t *testing.T) {
	seeds := 60 / seedsDivisor
	if n, err := strconv.Atoi(os.Getenv("CORRAL_VDI_RANDOM")); err == nil {
		seeds = n
	}
	for _, pool := range []poolKind{
		{name: "persistent, homes", home: true},
		{name: "ephemeral, homes", home: true, ephemeral: true},
		{name: "ephemeral, accounts", accounts: true, ephemeral: true},
		{name: "ephemeral, homes, accounts", home: true, accounts: true, ephemeral: true},
	} {
		for _, locks := range []bool{true, false} {
			for _, faults := range []bool{false, true} {
				name := fmt.Sprintf("%s/one process=%v/faults=%v", pool.name, locks, faults)
				t.Run(name, func(t *testing.T) {
					claims := 0
					for seed := range seeds {
						claims += randomRun(t, int64(seed), pool, locks, faults)
					}
					if claims < seeds {
						t.Errorf("only %d claims worked in %d runs", claims, seeds)
					}
				})
			}
		}
	}
}

// poolKind is what a pool gives its people.
type poolKind struct {
	name                      string
	ephemeral, home, accounts bool
}

func (k poolKind) make(t *testing.T, seed int64, size int) *simKube {
	t.Helper()
	s := newSim(t, seed)
	home := ""
	if k.home {
		home = homeSettings
	}
	s.addPool("desk", size, k.ephemeral, home)
	if k.accounts {
		for i := 1; i <= size; i++ {
			sub(meta(s.objects["vm/"+memberName("desk", i)]), "annotations")[annoAccounts] = accountsOn
		}
	}
	return s
}

// has checks that member runs with everything that who gets in this pool.
func (k poolKind) has(s *simKube, member, who string) {
	s.t.Helper()
	if k.home {
		s.hasHome(member, who)
	}
	if k.accounts {
		s.hasSession(member, who)
	}
}

func randomRun(t *testing.T, seed int64, pool poolKind, locks, faults bool) (claims int) {
	s, ephemeral := pool.make(t, seed, 3), pool.ephemeral
	// Without a crash and without a second process, Corral cleans up itself.
	s.noGC = locks && !faults
	if !locks {
		lockMember = func(string, string) (func(), error) { return func() {}, nil }
	}
	s.addVM("golden-2", nil, nil)
	people := []string{"alice@example.com", "bob@example.com", "carol@example.com", "dave@example.com"}
	rng := rand.New(rand.NewSource(seed + 1000))
	restore := patience(t, 50*time.Millisecond)
	defer restore()
	for range 12 {
		if faults {
			s.failBefore, s.failAfter, s.crash = 0.02, 0.02, 0.01
		}
		ops := make([]func(), 1+rng.Intn(4))
		for i := range ops {
			who, member := people[rng.Intn(len(people))], memberName("desk", 1+rng.Intn(3))
			switch rng.Intn(10) {
			case 0, 1, 2, 3:
				ops[i] = func() {
					if m, err := Claim(simNS, "desk", who); err == nil && m != "" {
						claims++
					}
				}
			case 4, 5, 6:
				ops[i] = func() { _ = Release(simNS, member, s.holder(member)) }
			case 7:
				ops[i] = func() {
					l, found, err := findLease(simNS, leaseName(member))
					if err == nil && found && l.Metadata.Labels[labelVDIMember] != "" {
						_ = startClaimed(claimOf(simNS, l))
					}
				}
			case 8:
				ops[i] = func() { updateProgram(s, member, locks) }
			case 9:
				ops[i] = func() {
					if ephemeral {
						_, _ = UpdatePool(simNS, "desk", "golden-2")
					} else { // the person shuts the desktop down
						_, _ = run("/fake/bin/virtctl", "stop", member, "-n", simNS)
					}
				}
			}
		}
		s.runAll(ops...)
	}
	// The faults end and an admin cleans up. Then each person gets the files.
	// One process always leaves the claim on a member that needs this. Two can
	// leave a member without a claim that still runs with a disk; the refusal
	// of the next claim names it.
	s.failBefore, s.failAfter, s.crash = 0, 0, 0
	restore()
	for i := 1; i <= 3; i++ {
		member := memberName("desk", i)
		if s.holder(member) != "" || !locks {
			if err := Unassign(simNS, member); err != nil {
				t.Fatalf("seed %d: unassign %s: %v\n%s", seed, member, err, strings.Join(s.log, "\n"))
			}
		}
	}
	for _, who := range people {
		m, err := Claim(simNS, "desk", who)
		if err != nil {
			t.Fatalf("seed %d: claim for %s after all faults: %v\n%s", seed, who, err, strings.Join(s.log, "\n"))
		}
		pool.has(s, m, who)
		if err := Release(simNS, m, who); err != nil {
			t.Fatalf("seed %d: release of %s: %v", seed, m, err)
		}
		s.isFree(m)
	}
	s.noSessionsLeft()
	return claims
}

// updateProgram does with a free member what docs/vdi.md allows: reserve it,
// start it, stop it, give it back.
func updateProgram(s *simKube, member string, oneProcess bool) {
	ref := leaseRef{Namespace: simNS, Name: leaseName(member), Labels: map[string]string{labelReserved: member}}
	created, _, err := createLease(ref, "bootc-vdi", time.Hour, time.Now())
	if err != nil || !created {
		return
	}
	if _, err := run("/fake/bin/virtctl", "start", member, "-n", simNS); err == nil && oneProcess {
		if _, runs := s.homeOf(member); runs != "" {
			s.t.Errorf("a free member was updated with home disk %s in it\n%s", runs, strings.Join(s.log, "\n"))
		}
		if vmi := s.vmis[member]; vmi != nil && sessionOf(vmi.volumes) != "" {
			s.t.Errorf("a free member was updated with the session %s in it\n%s", sessionOf(vmi.volumes), strings.Join(s.log, "\n"))
		}
	}
	_ = stopAndWait(simNS, member)
	if l, found, err := findLease(simNS, ref.Name); err == nil && found {
		_ = deleteLease(simNS, ref.Name, l.Metadata.ResourceVersion)
	}
}

// updatePool tests: the template of a pool changes under its people.

func updatablePool(t *testing.T, seed int64, size int) *simKube {
	s := homePool(t, seed, size, true)
	s.addVM("golden-2", nil, nil)
	return s
}

func (s *simKube) madeFrom(member string) string {
	from, _ := s.objects["vm/"+member]["madeFrom"].(string)
	return from
}

func TestUpdatePool_FreeNowInUseLater(t *testing.T) {
	s := updatablePool(t, 1, 3)
	used := mustClaim(t, s, "alice")
	vmi := s.vmis[used]
	reserved := leaseRef{Namespace: simNS, Name: leaseName("desk-3"), Labels: map[string]string{labelReserved: "desk-3"}}
	if created, _, err := createLease(reserved, "bootc-vdi", time.Hour, time.Now()); err != nil || !created {
		t.Fatal(created, err)
	}
	done, err := UpdatePool(simNS, "desk", "golden-2")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(done.Renewed, " ") != "desk-2" || strings.Join(done.Later, " ") != "desk-1 desk-3" {
		t.Fatalf("done = %+v", done)
	}
	if s.vmis[used] != vmi || vmi.stopping > 0 || s.madeFrom(used) != "" {
		t.Fatal("the update touched a desktop in use")
	}
	s.isFree("desk-2")
	if s.madeFrom("desk-2") != "golden-2" {
		t.Fatalf("the next session gets the old image: %q", s.madeFrom("desk-2"))
	}
	if m := mustClaim(t, s, "bob"); m != "desk-2" {
		t.Fatalf("bob got %s", m)
	}
	if err := Release(simNS, used, "alice"); err != nil {
		t.Fatal(err)
	}
	if s.madeFrom(used) != "golden-2" {
		t.Fatal("a release made the desktop again from the old image")
	}
	// A second run finds nothing to do for those.
	if done, err = UpdatePool(simNS, "desk", "golden-2"); err != nil || len(done.Renewed) != 0 || strings.Join(done.Current, " ") != "desk-1 desk-2" {
		t.Fatalf("second update = %+v, %v", done, err)
	}
}

func TestUpdatePool_Refusals(t *testing.T) {
	s := updatablePool(t, 1, 1)
	if _, err := UpdatePool(simNS, "desk", "golden-3"); err == nil {
		t.Error("a template that does not exist is accepted")
	}
	if _, err := UpdatePool(simNS, "lab", "golden-2"); !errors.Is(err, ErrPoolNotFound) {
		t.Errorf("unknown pool: %v", err)
	}
	if got := sub(meta(s.objects["vm/desk-1"]), "annotations")[annoGolden]; got != "golden" {
		t.Errorf("a refused update changed the template to %v", got)
	}
	s = homePool(t, 1, 1, false)
	s.addVM("golden-2", nil, nil)
	if _, err := UpdatePool(simNS, "desk", "golden-2"); !errors.Is(err, ErrPersistentPool) {
		t.Errorf("persistent pool: %v", err)
	}
}

// A release that failed half way left the old template on the claim. That mark
// wins over the one on the VM, so an update must change it too.
func TestUpdatePool_ReachesAReleaseThatFailed(t *testing.T) {
	s := updatablePool(t, 1, 1)
	m := mustClaim(t, s, "alice")
	s.inject = func(_ int, cmd string) simFault {
		if strings.HasPrefix(cmd, "kubectl apply") {
			return simFailBefore
		}
		return simOK
	}
	if err := Release(simNS, m, "alice"); err == nil {
		t.Fatal("the release worked")
	}
	s.inject = nil
	// The member is gone, so the pool of one has no sibling that knows more.
	if _, err := UpdatePool(simNS, "desk", "golden-2"); !errors.Is(err, ErrPoolNotFound) {
		t.Fatalf("update of a pool without members = %v", err)
	}
	s = updatablePool(t, 1, 2)
	m = mustClaim(t, s, "alice")
	s.inject = func(_ int, cmd string) simFault {
		if strings.HasPrefix(cmd, "kubectl apply") {
			return simFailBefore
		}
		return simOK
	}
	if err := Release(simNS, m, "alice"); err == nil {
		t.Fatal("the release worked")
	}
	s.inject = nil
	if _, err := UpdatePool(simNS, "desk", "golden-2"); err != nil {
		t.Fatal(err)
	}
	if err := Release(simNS, m, "alice"); err != nil {
		t.Fatal(err)
	}
	if s.madeFrom(m) != "golden-2" {
		t.Fatalf("made from %q", s.madeFrom(m))
	}
}

// Each command of an update fails or kills it once. Running it again, after an
// admin gave a stuck member back, always ends with the new image everywhere.
func TestUpdatePool_FaultAtEachStep(t *testing.T) {
	for _, fault := range []simFault{simFailBefore, simFailAfter, simCrash} {
		for step := 1; ; step++ {
			s := updatablePool(t, int64(step), 2)
			hit := false
			s.inject = func(n int, _ string) simFault {
				if n == step {
					hit = true
					return fault
				}
				return simOK
			}
			s.runAll(func() { _, _ = UpdatePool(simNS, "desk", "golden-2") })
			s.inject = nil
			if !hit {
				if step < 20 {
					t.Errorf("only %d steps", step)
				}
				break
			}
			for _, m := range []string{"desk-1", "desk-2"} {
				if s.holder(m) != "" {
					if err := Unassign(simNS, m); err != nil {
						t.Fatalf("step %d: unassign %s: %v\n%s", step, m, err, strings.Join(s.log, "\n"))
					}
				}
			}
			if _, err := UpdatePool(simNS, "desk", "golden-2"); err != nil {
				t.Fatalf("step %d: %v\n%s", step, err, strings.Join(s.log, "\n"))
			}
			for i, who := range []string{"alice", "bob"} {
				m := mustClaim(t, s, who)
				if s.madeFrom(m) != "golden-2" {
					t.Fatalf("step %d: person %d got the old image\n%s", step, i, strings.Join(s.log, "\n"))
				}
			}
		}
	}
}

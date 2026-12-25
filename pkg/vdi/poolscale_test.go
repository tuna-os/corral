package vdi

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func scaleTo(t *testing.T, s *simKube, opts ScaleOpts) PoolScale {
	t.Helper()
	done, err := ScalePool(simNS, "desk", opts)
	if err != nil {
		t.Fatalf("scale to %d: %v (%s)\n%s", opts.Size, err, done.Left(), strings.Join(s.log, "\n"))
	}
	return done
}

// members are the VMs with the label of the pool.
func (s *simKube) members() (names []string) {
	for _, o := range s.list("vm", labelPool+"=desk") {
		names = append(names, meta(o.(simObject))["name"].(string))
	}
	return names
}

func (s *simKube) wantMembers(want string) {
	s.t.Helper()
	if got := strings.Join(s.members(), " "); got != want {
		s.t.Fatalf("members = %s, want %s\n%s", got, want, strings.Join(s.log, "\n"))
	}
}

func TestScalePool_UpAndDownWithOneInUse(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		t.Run(fmt.Sprintf("ephemeral=%v", ephemeral), func(t *testing.T) {
			s := settingsPool(t, CreateOpts{Size: 1, Ephemeral: ephemeral, Home: &HomeSettings{Size: "20Gi"}})
			alice := mustClaim(t, s, "alice")
			vmi := s.vmis[alice]
			if done := scaleTo(t, s, ScaleOpts{Size: 3}); strings.Join(done.Added, " ") != "desk-2 desk-3" || done.Size != 3 {
				t.Fatalf("up = %+v", done)
			}
			s.wantMembers("desk-1 desk-2 desk-3")
			// The new ones are desktops like the old one.
			bob := mustClaim(t, s, "bob")
			if err := Release(simNS, bob, "bob"); err != nil {
				t.Fatal(err)
			}
			if s.madeFrom("desk-3") != "golden" {
				t.Errorf("desk-3 is made from %q", s.madeFrom("desk-3"))
			}
			done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 1})
			if ephemeral {
				if err != nil || strings.Join(done.Deleted, " ") != "desk-3 desk-2" {
					t.Fatalf("down = %+v, %v", done, err)
				}
			} else {
				// bob had desk-2, and its disk stays.
				if err == nil || strings.Join(done.Deleted, " ") != "desk-3" || strings.Join(done.Used, " ") != bob || done.Size != 2 {
					t.Fatalf("down = %+v, %v", done, err)
				}
				if done = scaleTo(t, s, ScaleOpts{Size: 1, DeleteUsed: true}); strings.Join(done.Deleted, " ") != bob {
					t.Fatalf("down with --delete-used = %+v", done)
				}
			}
			s.wantMembers(alice)
			if s.vmis[alice] != vmi || vmi.stopping > 0 {
				t.Fatal("the shrink touched the desktop of alice")
			}
			if len(s.list("lease", "")) != 1 {
				t.Errorf("reservations stay: %v", s.list("lease", ""))
			}
			// The files of bob are there when the pool grows again.
			home := meta(s.objects["pvc/"+homeName("desk", "bob")])["uid"]
			scaleTo(t, s, ScaleOpts{Size: 2})
			mustClaim(t, s, "bob")
			if meta(s.objects["pvc/"+homeName("desk", "bob")])["uid"] != home {
				t.Error("bob got a new home disk")
			}
			if info, err := DescribePool(simNS, "desk"); err != nil || info.Status.Change != "scale" || info.Status.Members != 2 {
				t.Errorf("report = %+v, %v", info.Status, err)
			}
		})
	}
}

func TestScalePool_NeverDeletesADesktopInUse(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 3})
	for _, who := range []string{"alice", "bob"} {
		if _, err := Claim(simNS, "desk", who); err != nil {
			t.Fatal(err)
		}
	}
	// desk-1 has an expired claim: that is still a claim. desk-3 has the label
	// of v0.6.0, without a Lease.
	expired := s.objects["lease/"+leaseName("desk-1")]["spec"].(simObject)
	expired["renewTime"] = leaseTime(time.Now().Add(-48 * time.Hour))
	if err := labelMember(simNS, "desk-3", "desk", "carol"); err != nil {
		t.Fatal(err)
	}
	done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 1, DeleteUsed: true})
	if err == nil || len(done.Deleted) != 0 || len(done.InUse) != 3 || done.Size != 3 {
		t.Fatalf("scale = %+v, %v", done, err)
	}
	s.wantMembers("desk-1 desk-2 desk-3")
}

// Every version of Corral writes the time of a claim on the VM and removes it in
// the release. So the mark is right also when an older one gave the desktop out,
// and a member without it can have files.
func TestScalePool_WhoHadADesktop(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 3})
	if pools, err := ListPools(); err != nil || pools[0].Members[0].ClaimedAt != "" {
		t.Errorf("a free member shows a claim: %+v, %v", pools, err)
	}
	for _, cmd := range [][]string{ // what v0.6.0 runs
		{"label", "vm", "desk-3", "-n", simNS, labelPool + "=desk", labelAssignedTo + "=bob", "--overwrite"},
		{"annotate", "vm", "desk-3", "-n", simNS, annoClaimedAt + "=2026-08-05T09:14:02Z", "--overwrite"},
		{"label", "vm", "desk-3", "-n", simNS, labelPool + "=desk", labelAssignedTo + "-", "--overwrite"},
		{"annotate", "vm", "desk-3", "-n", simNS, annoClaimedAt + "-", "--overwrite"},
	} {
		if _, err := run("kubectl", cmd...); err != nil {
			t.Fatal(err)
		}
	}
	done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 1})
	if err != nil || strings.Join(done.Deleted, " ") != "desk-2 desk-1" {
		t.Fatalf("scale = %+v, %v: want the two that nobody had", done, err)
	}

	// A create that runs again finds a member that bob had.
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 3}); err != nil {
		t.Fatal(err)
	}
	if mark := sub(meta(s.objects["vm/desk-3"]), "annotations")[annoClaimedAt]; mark != nil {
		t.Errorf("a second create says of desk-3 that nobody had it: %v", mark)
	}

	// A pool that an older Corral made.
	s = newSim(t, 1)
	s.addPool("desk", 2, false, "")
	if done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 1}); err == nil || len(done.Deleted) != 0 || len(done.Used) != 2 {
		t.Fatalf("scale of an old pool = %+v, %v", done, err)
	}
	if done := scaleTo(t, s, ScaleOpts{Size: 1, DeleteUsed: true}); strings.Join(done.Deleted, " ") != "desk-2" {
		t.Fatalf("scale of an old pool with --delete-used = %+v", done)
	}
}

func TestScalePool_Template(t *testing.T) {
	// An old persistent pool does not know what it is made from.
	s := newSim(t, 1)
	s.addPool("desk", 1, false, homeSettings)
	if _, err := ScalePool(simNS, "desk", ScaleOpts{Size: 2}); !errors.Is(err, ErrNoTemplate) {
		t.Fatalf("scale without a template = %v", err)
	}
	if _, err := ScalePool(simNS, "desk", ScaleOpts{Size: 2, From: "nothing"}); err == nil {
		t.Fatal("a template that does not exist is accepted")
	}
	scaleTo(t, s, ScaleOpts{Size: 2, From: "golden"})
	scaleTo(t, s, ScaleOpts{Size: 3}) // it knows now
	if got := sub(meta(s.objects["vm/desk-3"]), "annotations")[annoHome]; got != homeSettings {
		t.Errorf("the new member has home disks %v", got)
	}
	// An old ephemeral one has it on its members, and needs no ConfigMap.
	s = newSim(t, 1)
	s.addPool("desk", 1, true, "")
	s.addVM("golden-2", nil, nil)
	if _, err := ScalePool(simNS, "desk", ScaleOpts{Size: 2, From: "golden-2"}); err == nil || !strings.Contains(err.Error(), "pool update") {
		t.Fatalf("another template for one member of an ephemeral pool = %v", err)
	}
	scaleTo(t, s, ScaleOpts{Size: 2})
	if s.config() != nil || s.madeFrom("desk-2") != "golden" {
		t.Errorf("ConfigMap %v, desk-2 made from %q", s.config(), s.madeFrom("desk-2"))
	}
	for name, opts := range map[string]struct {
		pool string
		size int
	}{"size 0": {"desk", 0}, "no pool": {"lab", 2}} {
		if _, err := ScalePool(simNS, opts.pool, ScaleOpts{Size: opts.size}); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	// Settings that nobody can read could hold a limit.
	s = settingsPool(t, CreateOpts{Size: 1})
	s.setData("spec", `{"version":1,"max":1,"source":{"mode":"persistent","from":"golden"}}`)
	if _, err := ScalePool(simNS, "desk", ScaleOpts{Size: 2}); !errors.Is(err, ErrPoolSettings) {
		t.Errorf("scale with unreadable settings = %v", err)
	}
	s.wantMembers("desk-1")
}

// A VM or a claim that has the name of the next member is left alone.
func TestScalePool_NamesThatAreTaken(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	s.addVM("desk-2", map[string]string{"app": "database"}, nil)
	if created, _, err := createLease(vmLeaseRef(simNS, "other", "desk-3"), "bob", time.Hour, time.Now()); err != nil || !created {
		t.Fatal(created, err)
	}
	if done := scaleTo(t, s, ScaleOpts{Size: 2}); strings.Join(done.Added, " ") != "desk-4" {
		t.Fatalf("scale = %+v", done)
	}
	if sub(meta(s.objects["vm/desk-2"]), "labels")[labelPool] != nil {
		t.Error("a foreign VM is in the pool")
	}
}

func TestScalePool_GraphicsCards(t *testing.T) {
	s := newSim(t, 1)
	s.devices = simObject{"gpus": []any{simObject{"name": "gpu", "deviceName": "amd.com/gpu"}}}
	s.addVM("golden", nil, nil)
	s.put("nodes", simObject{"metadata": simObject{"name": "node-1"}, "status": simObject{"allocatable": simObject{"amd.com/gpu": "3"}}})
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(simNS, "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	// Three cards: alice has one, the desktop that is off needs one.
	if done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 4}); err == nil || !strings.Contains(err.Error(), "insufficient device capacity") || len(done.Added) != 0 {
		t.Fatalf("scale past the cards = %+v, %v", done, err)
	}
	s.wantMembers("desk-1 desk-2")
	scaleTo(t, s, ScaleOpts{Size: 3})
	// Nobody can say which cards are free.
	for _, broken := range []string{"kubectl get vmi -A", "kubectl get vmi -n", "kubectl get nodes", "kubectl get vm golden"} {
		s.inject = func(_ int, cmd string) simFault {
			if strings.HasPrefix(cmd, broken) {
				return simFailBefore
			}
			return simOK
		}
		if done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 4}); err == nil || len(done.Added) != 0 {
			t.Errorf("%s fails: %+v, %v", broken, done, err)
		}
	}
}

// Somebody claims, or has claimed and released, between the list and the
// reservation. And somebody claims a desktop that was deleted since they made
// their list.
func TestScalePool_ClaimInBetween(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 2})
	between := func(prefix string, do func()) {
		once := true
		s.inject = func(_ int, cmd string) simFault {
			if once && strings.HasPrefix(cmd, prefix) {
				once = false
				s.mu.Unlock()
				do()
				s.mu.Lock()
			}
			return simOK
		}
	}
	between("kubectl create", func() {
		m, err := Claim(simNS, "desk", "alice")
		if err != nil || m != "desk-1" {
			t.Fatal(m, err)
		}
		if m, err = Claim(simNS, "desk", "bob"); err != nil || m != "desk-2" {
			t.Fatal(m, err)
		}
		if err := Release(simNS, "desk-2", "bob"); err != nil {
			t.Fatal(err)
		}
	})
	done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 1})
	if err == nil || len(done.Deleted) != 0 || strings.Join(done.Used, " ") != "desk-2" || strings.Join(done.InUse, " ") != "desk-1" {
		t.Fatalf("scale = %+v, %v", done, err)
	}

	between("kubectl create", func() {
		if done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 1, DeleteUsed: true}); err != nil || strings.Join(done.Deleted, " ") != "desk-2" {
			t.Fatalf("scale = %+v, %v", done, err)
		}
	})
	if m, err := Claim(simNS, "desk", "carol"); !errors.Is(err, ErrPoolExhausted) {
		t.Fatalf("carol got %q, %v", m, err)
	}
	if holder := s.holder("desk-2"); holder != "" {
		t.Errorf("%s has a desktop that does not exist", holder)
	}
}

// Each command of a scale fails or kills it once. Then an admin repairs what the
// error names, and the scale runs again.
func TestScalePool_FaultAtEachStep(t *testing.T) {
	for _, ephemeral := range []bool{false, true} {
		for _, size := range []int{1, 4} {
			for _, fault := range []simFault{simFailBefore, simFailAfter, simCrash} {
				for step := 1; ; step++ {
					s := settingsPool(t, CreateOpts{Size: 3, Ephemeral: ephemeral, Home: &HomeSettings{Size: "20Gi"}})
					alice := mustClaim(t, s, "alice")
					first, hit := s.calls, false
					s.inject = func(n int, _ string) simFault {
						if n == first+step {
							hit = true
							return fault
						}
						return simOK
					}
					restore := patience(t, 50*time.Millisecond)
					s.runAll(func() { _, _ = ScalePool(simNS, "desk", ScaleOpts{Size: size, DeleteUsed: true}) })
					restore()
					s.inject = nil
					if !hit {
						if step < 15 {
							t.Errorf("only %d steps", step)
						}
						break
					}
					for i := 1; i <= 5; i++ {
						if m := memberName("desk", i); s.holder(m) == PoolUpdateHolder {
							if err := Unassign(simNS, m); err != nil {
								t.Fatalf("step %d: unassign %s: %v\n%s", step, m, err, strings.Join(s.log, "\n"))
							}
						}
					}
					scaleTo(t, s, ScaleOpts{Size: size, DeleteUsed: true})
					if got := s.members(); len(got) != size || !slices.Contains(got, alice) {
						t.Fatalf("size %d, step %d: members %v\n%s", size, step, got, strings.Join(s.log, "\n"))
					}
					s.hasHome(alice, "alice")
					for _, m := range s.members() {
						if sub(meta(s.objects["vm/"+m]), "annotations")[annoHome] == nil {
							t.Fatalf("step %d: %s does not know about home disks\n%s", step, m, strings.Join(s.log, "\n"))
						}
					}
				}
			}
		}
	}
}

// Of two admins who grow a pool at the same time, neither makes it too big.
func TestScalePool_TwoGrow(t *testing.T) {
	for seed := range 100 {
		s := newSim(t, int64(seed))
		s.addPool("desk", 1, true, "")
		grow := func() { _, _ = ScalePool(simNS, "desk", ScaleOpts{Size: 3}) }
		s.runAll(grow, grow, grow)
		if got := s.members(); len(got) > 3 {
			t.Fatalf("seed %d: members %v\n%s", seed, got, strings.Join(s.log, "\n"))
		}
		scaleTo(t, s, ScaleOpts{Size: 3})
	}
}

// TestScalePool_Random scales a pool while people claim and release, with two
// scales at the same time, commands that fail and callers that die. Before each
// delete of a VM the test checks that nobody has it, that nobody ever had it
// unless the scale may delete those, and that enough desktops stay. The simulated
// cluster checks the home disks after each command.
//
// CORRAL_VDI_RANDOM sets the number of seeds for a longer run.
func TestScalePool_Random(t *testing.T) {
	seeds := 25 / seedsDivisor
	if n, err := strconv.Atoi(os.Getenv("CORRAL_VDI_RANDOM")); err == nil {
		seeds = n
	}
	for _, ephemeral := range []bool{false, true} {
		for _, deleteUsed := range []bool{false, true} {
			for _, faults := range []bool{false, true} {
				t.Run(fmt.Sprintf("ephemeral=%v/delete-used=%v/faults=%v", ephemeral, deleteUsed, faults), func(t *testing.T) {
					claims, deleted := 0, 0
					for seed := range seeds {
						c, d := randomScale(t, int64(seed), ephemeral, deleteUsed, faults)
						claims, deleted = claims+c, deleted+d
					}
					if claims < seeds || deleted < seeds/4 {
						t.Errorf("only %d claims and %d deleted desktops in %d runs", claims, deleted, seeds)
					}
				})
			}
		}
	}
}

// watchDeletes fails the test when a scale deletes what it must not.
func watchDeletes(s *simKube, deleteUsed bool, least *int) (deleted *int) {
	deleted = new(int)
	had := map[any]bool{} // UIDs of VMs that somebody had
	inject := s.inject
	s.inject = func(n int, cmd string) simFault {
		for key, l := range s.objects {
			if member, ok := strings.CutPrefix(key, "lease/"+leasePrefix); ok && sub(meta(l), "labels")[labelVDIMember] != nil && s.objects["vm/"+member] != nil {
				had[meta(s.objects["vm/"+member])["uid"]] = true
			}
		}
		if inject != nil {
			return inject(n, cmd)
		}
		return simOK
	}
	s.onDelete = func(name string) {
		vm := s.objects["vm/"+name]
		fail := func(format string, args ...any) {
			s.t.Fatalf("%s is deleted: %s\n%s", name, fmt.Sprintf(format, args...), strings.Join(s.log, "\n"))
		}
		l := s.objects["lease/"+leaseName(name)]
		if l == nil {
			fail("nothing keeps it from a claim")
		}
		marks := sub(meta(l), "annotations")
		if marks[annoLeaving] == nil {
			if marks[annoGolden] == nil { // a release that makes it again has this
				fail("%s has it", s.holder(name))
			}
			return
		}
		*deleted++
		if holder := s.holder(name); holder != PoolUpdateHolder {
			fail("%s has it", holder)
		}
		ephemeral := sub(meta(vm), "labels")[labelMode] == PoolModeEphemeral
		if !ephemeral && !deleteUsed && had[meta(vm)["uid"]] {
			fail("somebody had it")
		}
		stay := 0
		for _, member := range s.members() {
			if member != name && meta(s.objects["vm/"+member])["deletionTimestamp"] == nil {
				stay++
			}
		}
		// A release makes these again.
		for key, l := range s.objects {
			member, ok := strings.CutPrefix(key, "lease/"+leasePrefix)
			if vm := s.objects["vm/"+member]; ok && sub(meta(l), "labels")[labelVDIMember] != nil &&
				(vm == nil || sub(meta(vm), "labels")[labelPool] == nil || meta(vm)["deletionTimestamp"] != nil) {
				stay++
			}
		}
		if stay < *least {
			fail("%d stay, and nobody asked for less than %d", stay, *least)
		}
	}
	return deleted
}

func randomScale(t *testing.T, seed int64, ephemeral, deleteUsed, faults bool) (claims, deletes int) {
	s := newSim(t, seed)
	s.addVM("golden", nil, nil)
	if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 3, Ephemeral: ephemeral, Home: &HomeSettings{Size: "20Gi"}}); err != nil {
		t.Fatal(err)
	}
	least := 3
	deleted := watchDeletes(s, deleteUsed, &least)
	people := []string{"alice@example.com", "bob@example.com", "carol@example.com"}
	rng := rand.New(rand.NewSource(seed + 1000))
	restore := patience(t, 50*time.Millisecond)
	defer restore()
	for range 8 {
		if faults {
			s.failBefore, s.failAfter, s.crash = 0.01, 0.01, 0.005
		}
		ops := make([]func(), 2+rng.Intn(3))
		sizes := []int{}
		for i := range ops {
			who, member, size := people[rng.Intn(len(people))], memberName("desk", 1+rng.Intn(4)), 1+rng.Intn(4)
			switch rng.Intn(6) {
			case 0, 1:
				ops[i] = func() {
					if m, err := Claim(simNS, "desk", who); err == nil && m != "" {
						claims++
					}
				}
			case 2:
				ops[i] = func() {
					if holder := s.holder(member); holder != "" && holder != PoolUpdateHolder {
						_ = Release(simNS, member, holder)
					}
				}
			default:
				sizes = append(sizes, size)
				ops[i] = func() { _, _ = ScalePool(simNS, "desk", ScaleOpts{Size: size, DeleteUsed: deleteUsed}) }
			}
		}
		// No delete may leave less than the smallest size that is asked for.
		least = 100
		if len(sizes) > 0 {
			least = slices.Min(sizes)
		}
		s.runAll(ops...)
	}
	s.failBefore, s.failAfter, s.crash = 0, 0, 0
	restore()
	// An admin repairs what is stuck. Then the pool gets the size, and everybody
	// gets the files.
	s.onDelete = nil
	for i := 1; i <= 12; i++ {
		member := memberName("desk", i)
		vm := s.objects["vm/"+member]
		// A claim that a person sends again during the release can leave its
		// mark on the VM without a Lease.
		marked := vm != nil && (sub(meta(vm), "annotations")[annoAssignedTo] != nil || sub(meta(vm), "labels")[labelAssignedTo] != nil)
		if s.holder(member) != "" || marked {
			if err := Unassign(simNS, member); err != nil {
				t.Fatalf("seed %d: unassign %s: %v\n%s", seed, member, err, strings.Join(s.log, "\n"))
			}
		}
	}
	for _, size := range []int{4, 3} {
		scaleTo(t, s, ScaleOpts{Size: size, DeleteUsed: true})
		if got := s.members(); len(got) != size {
			t.Fatalf("seed %d: size %d: members %v\n%s", seed, size, got, strings.Join(s.log, "\n"))
		}
	}
	for _, who := range people {
		mustClaim(t, s, who)
	}
	return claims, *deleted
}

package vdi

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Release jobs on the simulated cluster, with the real steps of a release.

func simBroker(late time.Duration) *Broker {
	return NewBroker(KubeCluster(), BrokerConfig{Namespaces: []string{simNS}, Now: func() time.Time { return time.Now().Add(late) }})
}

// Each command of a release fails or kills the broker once. The next broker, or
// the next pass, ends the release if it had begun, whatever was left.
func TestRelease_FaultAtEachStepIsTakenUp(t *testing.T) {
	pool := poolKind{home: true, accounts: true, ephemeral: true}
	desk := MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk-1"}
	for _, fault := range []simFault{simFailBefore, simFailAfter, simCrash} {
		takenUp := 0
		for step := 1; ; step++ {
			s := pool.make(t, int64(step), 1)
			if _, err := Claim(simNS, "desk", "alice"); err != nil {
				t.Fatal(err)
			}
			b := simBroker(0)
			c, found, err := KubeCluster().GetClaim(desk)
			if err != nil || !found {
				t.Fatal(found, err)
			}
			base, hit := s.calls, false
			s.inject = func(n int, _ string) simFault {
				if n == base+step {
					hit = true
					return fault
				}
				return simOK
			}
			s.runAll(func() { _ = b.release(c) })
			s.inject = nil
			if !hit {
				if step < 20 {
					t.Errorf("only %d steps", step)
				}
				break
			}
			c, held, err := KubeCluster().GetClaim(desk)
			if err != nil {
				t.Fatal(err)
			}
			next := simBroker(releaseJobLimit + time.Minute)
			if err := next.Reconcile(); err != nil {
				t.Fatalf("step %d: %v\n%s", step, err, strings.Join(s.log, "\n"))
			}
			if c.Release.Asked() {
				takenUp++
			} else if held {
				// The release failed, or died before its first write: alice
				// keeps the desktop and can ask again.
				if s.holder("desk-1") != "alice" {
					t.Fatalf("step %d: nobody asked for a release now", step)
				}
				run, err := next.BeginRelease(Actor{Identity: "alice"}, desk)
				if err != nil {
					t.Fatal(err)
				}
				if err := run(); err != nil {
					t.Fatalf("step %d: %v\n%s", step, err, strings.Join(s.log, "\n"))
				}
			}
			s.isFree("desk-1")
			if _, err := Claim(simNS, "desk", "bob"); err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			pool.has(s, "desk-1", "bob")
		}
		if fault == simCrash && takenUp < 15 {
			t.Errorf("only %d releases were taken up after a crash", takenUp)
		}
	}
}

// The same for the wipe of a persistent desktop. Nobody ever gets it with the files
// of alice, and it stays a persistent one.
func TestWipe_FaultAtEachStepIsTakenUp(t *testing.T) {
	desk := MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk-1"}
	root := Actor{Identity: "root", Admin: true}
	for _, fault := range []simFault{simFailBefore, simFailAfter, simCrash} {
		for step := 1; ; step++ {
			s := settingsPool(t, CreateOpts{Size: 1})
			if _, err := Claim(simNS, "desk", "alice"); err != nil {
				t.Fatal(err)
			}
			sub(meta(s.objects["vm/desk-1"]), "annotations")["files"] = "of alice"
			b := simBroker(0)
			c, _, err := KubeCluster().GetClaim(desk)
			if err == nil {
				c, err = b.checkFiles(root, c, true)
			}
			if err != nil {
				t.Fatal(err)
			}
			base, hit := s.calls, false
			s.inject = func(n int, _ string) simFault {
				if n == base+step {
					hit = true
					return fault
				}
				return simOK
			}
			s.runAll(func() { _ = b.release(c) })
			s.inject = nil
			if !hit {
				if step < 15 {
					t.Errorf("only %d steps", step)
				}
				break
			}
			next := simBroker(releaseJobLimit + time.Minute)
			if err := next.Reconcile(); err != nil {
				t.Fatalf("step %d: %v\n%s", step, err, strings.Join(s.log, "\n"))
			}
			if s.holder("desk-1") == "alice" { // it failed before the first write, or was given back to her
				again, err := next.BeginWipe(root, desk)
				if err != nil {
					t.Fatalf("step %d: %v", step, err)
				}
				if err := again(); err != nil {
					t.Fatalf("step %d: %v\n%s", step, err, strings.Join(s.log, "\n"))
				}
			}
			if _, err := Claim(simNS, "desk", "bob"); err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			m := meta(s.objects["vm/desk-1"])
			if sub(m, "annotations")["files"] != nil {
				t.Fatalf("step %d: bob has the files of alice\n%s", step, strings.Join(s.log, "\n"))
			}
			if sub(m, "labels")[labelMode] != nil || sub(m, "annotations")[annoGolden] != nil {
				t.Fatalf("step %d: the desktop is an ephemeral one now: %v", step, m)
			}
			if c, _, _ := KubeCluster().GetClaim(desk); c.Wipe != "" || c.Golden != "" {
				t.Fatalf("step %d: the claim of bob has the marks of a wipe: %+v", step, c)
			}
		}
	}
}

// The command does the same, also for a desktop that nobody has.
func TestWipe_FromTheCommandLine(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	for _, claimed := range []bool{true, false} {
		if claimed {
			if _, err := Claim(simNS, "desk", "alice"); err != nil {
				t.Fatal(err)
			}
		}
		sub(meta(s.objects["vm/desk-1"]), "annotations")["files"] = "of alice"
		if err := Wipe(simNS, "desk-1"); err != nil {
			t.Fatal(err)
		}
		s.isFree("desk-1")
		if sub(meta(s.objects["vm/desk-1"]), "annotations")["files"] != nil {
			t.Error("the files are still there")
		}
	}
	// Without a template, nothing is deleted.
	if _, err := ChangeSettings(simNS, "desk", func(p *PoolSettings) error { p.Source.From = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := Claim(simNS, "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := Wipe(simNS, "desk-1"); !errors.Is(err, ErrNoTemplate) || s.holder("desk-1") != "alice" || s.objects["vm/desk-1"] == nil {
		t.Errorf("a wipe without a template: %v", err)
	}
}

// The storage needs longer to copy the disk than a release waits. The person cannot get
// the old desktop back, so the broker goes on until the new one is there, with the one
// copy that it began.
func TestRelease_SlowStorage(t *testing.T) {
	for name, c := range map[string]struct {
		passes int  // that also end before the copy
		other  bool // another process goes on
	}{"ready before the next pass": {}, "slower": {passes: 3}, "restart": {passes: 1, other: true}} {
		t.Run(name, func(t *testing.T) {
			pool := poolKind{home: true, accounts: true, ephemeral: true}
			s := pool.make(t, 1, 1)
			if _, err := Claim(simNS, "desk", "alice"); err != nil {
				t.Fatal(err)
			}
			before := meta(s.objects["vm/desk-1"])["uid"]
			desk := MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk-1"}
			made := 0
			s.inject = func(int, string) simFault {
				for _, c := range s.clones {
					if c.delay < 1000 {
						made++
						c.delay = 1 << 40
					}
				}
				return simOK
			}
			limit := cloneWaitTimeout
			t.Cleanup(func() { cloneWaitTimeout = limit })
			cloneWaitTimeout = 20 * time.Millisecond

			b := simBroker(0)
			run, err := b.BeginRelease(Actor{Identity: "alice"}, desk)
			if err != nil {
				t.Fatal(err)
			}
			if err := run(); !errors.Is(err, ErrCloneSlow) {
				t.Fatalf("release = %v", err)
			}
			if _, err := b.Start(Actor{Identity: "alice"}, desk); !errors.Is(err, ErrReleasing) {
				t.Errorf("alice wants the desktop that is gone: %v", err)
			}
			if c.other {
				b = simBroker(0)
			}
			for range c.passes {
				if err := b.Reconcile(); !errors.Is(err, ErrCloneSlow) {
					t.Fatalf("a pass = %v", err)
				}
			}
			for _, c := range s.clones {
				c.delay = 1000 // more than a pass needs to look, and less than it waits
			}
			s.inject = nil
			for len(s.clones) > 0 {
				s.tick()
			}
			after := meta(s.objects["vm/desk-1"])["uid"]
			if err := b.Reconcile(); err != nil {
				t.Fatalf("%v\n%s", err, strings.Join(s.log, "\n"))
			}
			s.isFree("desk-1")
			if now := meta(s.objects["vm/desk-1"])["uid"]; made != 1 || now != after || now == before {
				t.Errorf("%d copies; the desktop was %v, then %v, and is %v", made, before, after, now)
			}
			if _, err := Claim(simNS, "desk", "bob"); err != nil {
				t.Fatal(err)
			}
			pool.has(s, "desk-1", "bob")
		})
	}
}

// The same for a wipe: the next person gets a new persistent desktop, without the files.
func TestWipe_SlowStorage(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	if _, err := Claim(simNS, "desk", "alice"); err != nil {
		t.Fatal(err)
	}
	sub(meta(s.objects["vm/desk-1"]), "annotations")["files"] = "of alice"
	limit := cloneWaitTimeout
	t.Cleanup(func() { cloneWaitTimeout = limit })
	cloneWaitTimeout = 20 * time.Millisecond
	s.inject = func(int, string) simFault {
		for _, c := range s.clones {
			c.delay = 1 << 40
		}
		return simOK
	}
	b := simBroker(0)
	run, err := b.BeginWipe(Actor{Identity: "root", Admin: true}, MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: "desk-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := run(); !errors.Is(err, ErrCloneSlow) {
		t.Fatalf("wipe = %v", err)
	}
	s.inject = nil
	for _, c := range s.clones {
		c.delay = 0
	}
	for len(s.clones) > 0 {
		s.tick()
	}
	made := meta(s.objects["vm/desk-1"])["uid"]
	if err := b.Reconcile(); err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(s.log, "\n"))
	}
	s.isFree("desk-1")
	m := meta(s.objects["vm/desk-1"])
	if m["uid"] != made || sub(m, "annotations")["files"] != nil || sub(m, "labels")[labelMode] != nil || sub(m, "annotations")[annoGolden] != nil {
		t.Errorf("the desktop: %v, made %v", m, made)
	}
}

// A desktop that somebody can have used is never taken for a new one.
func TestMemberSpec_UnusedIsOnlyAnUnmarkedClone(t *testing.T) {
	var l lease
	l.Metadata.Annotations = map[string]string{annoGolden: "golden"}
	for name, c := range map[string]struct {
		labels, annotations map[string]string
		l                   lease
		phase               string
		want                bool
	}{
		"new":                 {l: l, want: true},
		"runs":                {l: l, phase: "Running"},
		"no release began":    {},
		"in the pool":         {l: l, labels: map[string]string{labelPool: "desk"}},
		"marked":              {l: l, annotations: map[string]string{annoGolden: "golden"}},
		"assigned, no pool":   {l: l, labels: map[string]string{labelAssignedTo: "alice"}},
		"assigned annotation": {l: l, annotations: map[string]string{annoAssignedTo: "alice"}},
	} {
		var vm vmListItem
		vm.Status.PrintableStatus = either(c.phase, "Stopped")
		vm.Metadata.Labels, vm.Metadata.Annotations = c.labels, c.annotations
		if s, err := memberSpecOf(simNS, "desk-1", vm, true, c.l); err != nil || s.unused != c.want {
			t.Errorf("%s: unused = %v, %v", name, s.unused, err)
		}
	}
}

// A pool update and a release want the same desktop. The Lease lets one of them
// have it.
func TestRelease_AndPoolUpdate(t *testing.T) {
	s := updatablePool(t, 1, 2)
	used := mustClaim(t, s, "alice")
	b := simBroker(0)
	ref := MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: used}
	c, _, err := KubeCluster().GetClaim(ref)
	if err != nil {
		t.Fatal(err)
	}
	if c, err = b.markRelease(c, releaseJobLimit, nil); err != nil { // the release begins
		t.Fatal(err)
	}
	done, err := UpdatePool(simNS, "desk", "golden-2")
	if err != nil || strings.Join(done.Later, " ") != used {
		t.Fatalf("update = %+v, %v", done, err)
	}
	if _, err := Claim(simNS, "desk", "alice"); !errors.Is(err, ErrReleasing) {
		t.Fatalf("claim during the release: %v", err)
	}
	if err := KubeCluster().ReleaseMember(c); err != nil {
		t.Fatal(err)
	}
	if s.madeFrom(used) != "golden-2" {
		t.Fatalf("made from %q", s.madeFrom(used))
	}

	// Now the update has the desktop.
	if _, ok, err := reserveMember(simNS, used, memberSpec{pool: "desk", golden: "golden-2", ephemeral: true}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	calls := s.calls
	if err := simBroker(24 * time.Hour).Reconcile(); err != nil {
		t.Fatal(err)
	}
	// It lists the claims, the unfinished releases, and the pools with settings.
	if s.calls != calls+3 || s.holder(used) != PoolUpdateHolder {
		t.Fatalf("the broker touched a desktop that an update has\n%s", strings.Join(s.log[len(s.log)-5:], "\n"))
	}
}

func TestReleaseMark_OnTheLease(t *testing.T) {
	until := time.Date(2026, 12, 25, 10, 0, 0, 123, time.UTC)
	for _, mark := range []ReleaseMark{{}, {By: "a"}, {By: "b", Until: until}, {By: "c", Until: until, Action: ActionStop}, {By: "d", Until: until, Action: ActionRelease}, {By: "e", Until: until, Action: ActionUpdate}} {
		c := claimOf("vdi", claimLease(MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: "desk-1"}, Release: mark}))
		if c.Release.By != mark.By || !c.Release.Until.Equal(mark.Until) || c.Release.Action != mark.Action {
			t.Errorf("%+v came back as %+v", mark, c.Release)
		}
	}
	for _, s := range []string{"not a mark", "x", "2026-12-25T10:00:00Z", "2026-12-25T10:00:00Z b melt"} {
		if m := parseReleaseMark(s); !m.Asked() || m.Action != "" {
			t.Errorf("%q, a mark that nobody can read: %+v", s, m)
		}
	}
}

func TestKubeCluster_UnfinishedReleases(t *testing.T) {
	fake := withFake(t)
	fake.AddResponseKV("kubectl", []string{"get", "lease", "-n", "vdi", "-l", labelVDIMember, "-o", "json"}, brokerLeases, nil)
	late := ctNow
	defer func() { ctNow = late }()
	renewed := time.Date(2026, 10, 15, 9, 30, 0, 0, time.UTC)
	for after, want := range map[time.Duration]int{9 * time.Minute: 0, 11 * time.Minute: 1} {
		ctNow = func() time.Time { return renewed.Add(after) }
		got, err := KubeCluster().UnfinishedReleases("vdi")
		if err != nil || len(got) != want {
			t.Fatalf("after %s: %+v, %v", after, got, err)
		}
		if want == 1 && (got[0].Member.Name != "lab-2" || got[0].Pool != "lab") {
			t.Fatalf("got %+v", got[0])
		}
	}
}

func TestKubeCluster_ReleaseMemberEndsAnUnfinishedCTRelease(t *testing.T) {
	withFake(t)
	f := newFakeCT(t)
	applyAndReconcile(t, deskSpec(1))
	f.putLease("desk-1", CTReconcilerHolder, -time.Minute)
	c := MemberClaim{Member: MemberRef{Kind: PoolKindCT, Namespace: "vdi", Name: "desk-1"}, Pool: "desk", Holder: CTReconcilerHolder}
	if err := KubeCluster().ReleaseMember(c); err != nil {
		t.Fatal(err)
	}
	if h := f.leaseHolder("desk-1"); h != "" || f.member("desk-1") == nil {
		t.Fatalf("holder %q", h)
	}
}

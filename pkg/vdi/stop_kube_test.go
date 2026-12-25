package vdi

import (
	"strings"
	"testing"
	"time"
)

// KubeCluster and the end of a session, on the simulated cluster.

func simClaim(t *testing.T, name string) MemberClaim {
	t.Helper()
	c, found, err := KubeCluster().GetClaim(MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: name})
	if err != nil || !found {
		t.Fatalf("claim of %s: found %v, %v", name, found, err)
	}
	return c
}

// The policy stops a persistent desktop. Everything that belongs to its person
// stays, and the same person gets the same desktop again.
func TestStopMember_KeepsEverything(t *testing.T) {
	s := newSim(t, 1)
	s.addPool("desk", 2, false, homeSettings)
	member, err := Claim(simNS, "desk", "alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	c, home := simClaim(t, member), homeName("desk", "alice@example.com")
	if err := KubeCluster().StopMember(c); err != nil {
		t.Fatal(err)
	}
	if err := waitStopped(simNS, member); err != nil {
		t.Fatal(err)
	}
	if err := KubeCluster().StopMember(c); err != nil {
		t.Fatalf("a second stop: %v", err)
	}
	vm, _, err := getVM(simNS, member)
	if err != nil || assignedIdentity(vm) != "alice@example.com" || homeClaim(vm.Spec.Template.Spec.Volumes) != home {
		t.Fatalf("after the stop: assigned to %q, home %q, %v", assignedIdentity(vm), homeClaim(vm.Spec.Template.Spec.Volumes), err)
	}
	if now := simClaim(t, member); now.Holder != "alice@example.com" || !now.AcquiredAt.Equal(c.AcquiredAt) {
		t.Fatalf("claim = %+v", now)
	}
	if other, err := Claim(simNS, "desk", "bob@example.com"); err != nil || other == member {
		t.Fatalf("bob got %s, %v", other, err)
	}
	if again, err := Claim(simNS, "desk", "alice@example.com"); err != nil || again != member {
		t.Fatalf("alice got %s, %v; want %s", again, err, member)
	}
	if _, running, _ := runningVolumes(simNS, member); !running {
		t.Fatal("the new claim did not start it")
	}
}

func TestStopMember_Refuses(t *testing.T) {
	s := newSim(t, 1)
	s.addPool("desk", 1, false, "")
	if _, err := Claim(simNS, "desk", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	c := simClaim(t, "desk-1")
	other := c
	other.Holder = "bob@example.com"
	if err := KubeCluster().StopMember(other); err == nil {
		t.Error("stopped the desktop of somebody else")
	}
	s.inject = func(_ int, cmd string) simFault {
		if strings.HasPrefix(cmd, "virtctl stop") {
			return simFailBefore
		}
		return simOK
	}
	if err := KubeCluster().StopMember(c); err == nil {
		t.Error("a stop that failed is no success")
	}
	if _, running, _ := runningVolumes(simNS, "desk-1"); !running {
		t.Fatal("stopped")
	}
	if err := KubeCluster().StopMember(MemberClaim{Member: MemberRef{Kind: PoolKindCT, Namespace: simNS, Name: "lab-1"}}); err == nil {
		t.Error("stopped a CT")
	}
}

func TestMemberState_SaysWhatIsEphemeral(t *testing.T) {
	s := newSim(t, 1)
	s.addPool("desk", 2, false, "")
	s.addPool("eph", 2, true, "")
	claim := func(name string) MemberClaim {
		return MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: name}, Pool: name[:len(name)-2], Holder: "alice"}
	}
	want := func(what string, c MemberClaim, ephemeral bool) {
		t.Helper()
		if got, err := KubeCluster().MemberState(c); err != nil || got.Ephemeral != ephemeral || !got.Stopped || got.Running {
			t.Errorf("%s: %+v, %v; want ephemeral %v", what, got, err, ephemeral)
		}
	}
	want("persistent", claim("desk-1"), false)
	want("ephemeral", claim("eph-1"), true)
	// A release that stopped half way left a clone without marks.
	half := claim("desk-1")
	half.Golden = "golden"
	want("half recycled", half, true)
	// Somebody deleted the VM. The others in the pool say what it was.
	delete(s.objects, "vm/desk-1")
	delete(s.objects, "vm/eph-1")
	want("persistent and gone", claim("desk-1"), false)
	want("ephemeral and gone", claim("eph-1"), true)
	s.inject = func(int, string) simFault { return simFailBefore }
	if _, err := KubeCluster().MemberState(claim("eph-2")); err == nil {
		t.Error("no error while the cluster does not answer")
	}
}

func TestStopMember_VMIsGone(t *testing.T) {
	s := newSim(t, 1)
	s.addPool("desk", 1, false, "")
	if _, err := Claim(simNS, "desk", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	c := simClaim(t, "desk-1")
	delete(s.objects, "vm/desk-1")
	delete(s.vmis, "desk-1")
	if err := KubeCluster().StopMember(c); err != nil {
		t.Fatal(err)
	}
}

func TestClaimLease_KeepsStartAndStop(t *testing.T) {
	at := time.Date(2026, 10, 15, 9, 0, 0, 5, time.UTC)
	c := MemberClaim{Member: MemberRef{Kind: PoolKindVM, Namespace: "vdi", Name: "desk-1"}, Pool: "desk", Holder: "alice",
		Session: SessionMarks{ConnectedAt: at, DisconnectedAt: at.Add(1), StartedAt: at.Add(2), StoppedAt: at.Add(3)}}
	if got := claimOf("vdi", claimLease(c)).Session; !sameMarks(got, c.Session) {
		t.Fatalf("marks = %+v, want %+v", got, c.Session)
	}
}

// Each command of a stop fails or kills the broker once. alice keeps the desktop
// and her files each time, and the next broker ends what had begun.
func TestStop_FaultAtEachStep(t *testing.T) {
	pool := poolKind{home: true}
	const grace = 10 * time.Minute
	for _, fault := range []simFault{simFailBefore, simFailAfter, simCrash} {
		takenUp := 0
		for step := 1; ; step++ {
			s := pool.make(t, int64(step), 1)
			if _, err := Claim(simNS, "desk", "alice"); err != nil {
				t.Fatal(err)
			}
			b := simBroker(0)
			b.grace = grace
			b.ConsoleOpened(simNS, "desk-1")()
			b.now = func() time.Time { return time.Now().Add(grace) }
			c := simClaim(t, "desk-1")
			base, hit := s.calls, false
			s.inject = func(n int, _ string) simFault {
				if n == base+step {
					hit = true
					return fault
				}
				return simOK
			}
			s.runAll(func() { _ = b.endSession(c) })
			s.inject = nil
			if !hit {
				if step < 6 {
					t.Errorf("only %d steps", step)
				}
				break
			}
			c = simClaim(t, "desk-1")
			if c.Release.Asked() {
				takenUp++
				if c.Release.Action != ActionStop {
					t.Fatalf("step %d: mark %+v", step, c.Release)
				}
			}
			next := simBroker(grace + releaseJobLimit + time.Minute) // without a policy
			if err := next.Reconcile(); err != nil {
				t.Fatalf("step %d: %v\n%s", step, err, strings.Join(s.log, "\n"))
			}
			now := simClaim(t, "desk-1")
			if now.Holder != "alice" || now.Release.Asked() || !now.AcquiredAt.Equal(c.AcquiredAt) {
				t.Fatalf("step %d: claim %+v", step, now)
			}
			if c.Release.Asked() {
				if err := waitStopped(simNS, "desk-1"); err != nil {
					t.Fatalf("step %d: the stop was not taken up: %v", step, err)
				}
			}
			if again, err := Claim(simNS, "desk", "alice"); err != nil || again != "desk-1" {
				t.Fatalf("step %d: %s, %v", step, again, err)
			}
			pool.has(s, "desk-1", "alice")
		}
		if fault == simCrash && takenUp < 4 {
			t.Errorf("only %d stops were taken up after a crash", takenUp)
		}
	}
}

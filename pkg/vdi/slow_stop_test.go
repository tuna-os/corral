package vdi_test

import (
	"errors"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
)

// Tests of the stop of a persistent desktop as a job, beside the releases (#957).

// While the stop runs, nobody gets the desktop. A release that a person asks for
// then comes after the stop, and is a release of its own.
func TestStop_AskedForWhileItRuns(t *testing.T) {
	clk, c, b := slowEnv(t, vdi.PoolModePersistent, 1, 0)
	b.ConsoleOpened("vdi", "desk-1")()
	letGo := c.hold(desk1)
	clk.Advance(grace)
	defer runBroker(t, b, func(err error) { t.Error(err) })()
	defer letGo()
	eventually(t, "the stop runs", func() bool { return c.stopping(desk1) == 1 })
	if cl, _ := c.Claim(desk1); cl.Release.Action != vdi.ActionStop {
		t.Errorf("mark = %+v", cl.Release)
	}
	if _, err := b.Claim(person(1), vmPool); !errors.Is(err, vdi.ErrStopping) {
		t.Errorf("claim during the stop: %v", err)
	}
	if _, err := b.Start(person(1), desk1); !errors.Is(err, vdi.ErrStopping) {
		t.Errorf("start during the stop: %v", err)
	}
	run, err := b.BeginRelease(person(1), desk1)
	if err != nil {
		t.Fatal(err)
	}
	asked := make(chan error, 1)
	go func() { asked <- run() }()
	letGo()
	if err := <-asked; err != nil {
		t.Fatal(err)
	}
	if c.stopping(desk1) != 1 || c.begun(desk1) != 1 || c.Holder(desk1) != "" {
		t.Fatalf("%d stops, %d releases, holder %q", c.stopping(desk1), c.begun(desk1), c.Holder(desk1))
	}
}

// A stop waits for its turn, and the person comes back in that time.
func TestStop_PersonIsBackWhileItWaits(t *testing.T) {
	for how, back := range map[string]func(*testing.T, *vdi.Broker){
		"console": func(_ *testing.T, b *vdi.Broker) { b.ConsoleOpened("vdi", "desk-1") },
		"claim":   func(t *testing.T, b *vdi.Broker) { mustClaim(t, b, person(1), vmPool) },
		"start": func(t *testing.T, b *vdi.Broker) {
			if d, err := b.Start(person(1), desk1); err != nil || !d.Running {
				t.Errorf("start: %+v, %v", d, err)
			}
		},
	} {
		t.Run(how, func(t *testing.T) {
			clk, c, b := slowEnv(t, vdi.PoolModePersistent, 2, 1)
			letGo := c.hold(desk2)
			defer letGo()
			released := make(chan error, 1)
			go func() { released <- release(t, b, person(2), desk2) }() // has the only slot
			eventually(t, "the release runs", func() bool { return c.begun(desk2) == 1 })
			b.ConsoleOpened("vdi", "desk-1")()
			clk.Advance(40 * time.Minute)
			stop := runBroker(t, b, func(err error) { t.Error(err) })
			// The renewal shows that a pass saw the claim, and gave it a job.
			eventually(t, "the stop waits", func() bool { cl, _ := c.Claim(desk1); return cl.RenewedAt.Equal(clk.Now()) })
			back(t, b)
			letGo()
			if err := <-released; err != nil {
				t.Fatal(err)
			}
			// The next stop has its turn after the one that waited.
			mustClaim(t, b, person(2), vmPool)
			b.ConsoleOpened("vdi", "desk-2")()
			clk.Advance(grace)
			eventually(t, "desk-2 stops", func() bool { return c.ended(desk2, vdi.PoolModePersistent, person(2)) })
			stop()
			cl, _ := c.Claim(desk1)
			if c.stopping(desk1) != 0 || !c.Running(desk1) || cl.Release.Asked() || cl.Holder != person(1).Identity {
				t.Fatalf("%d stops of a desktop whose person is back; claim %+v", c.stopping(desk1), cl)
			}
		})
	}
}

// A process dies during the stop, or after it and before the note on the Lease.
// The next one ends the stop, and never makes a release of it.
func TestStop_TakenUpAfterARestart(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		clk, c, _ := slowEnv(t, vdi.PoolModePersistent, 1, 0)
		dying := &process{slowCluster: c}
		dead := vdi.NewBroker(dying, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, DisconnectGrace: grace})
		dead.ConsoleOpened("vdi", "desk-1")()
		clk.Advance(grace)
		letGo := c.hold(desk1)
		defer letGo()
		go func() { _ = dead.Reconcile() }()
		eventually(t, "the stop runs", func() bool { return c.stopping(desk1) == 1 })
		if stopped {
			died := make(chan struct{})
			go func() { dying.die(); close(died) }() // waits for the stop
			time.Sleep(10 * time.Millisecond)
			letGo()
			<-died
		}
		before, _ := c.Claim(desk1)
		if before.Release.Action != vdi.ActionStop || c.Running(desk1) == stopped {
			t.Fatalf("claim = %+v, running %v", before, c.Running(desk1))
		}

		var events []vdi.AuditEvent
		// This broker has no policy: only the mark says what to do.
		next := vdi.NewBroker(c.Cluster, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, Audit: func(e vdi.AuditEvent) { events = append(events, e) }})
		if _, err := next.Start(person(1), desk1); !errors.Is(err, vdi.ErrStopping) {
			t.Errorf("start while the other process may still stop it: %v", err)
		}
		if err := next.Reconcile(); err != nil {
			t.Fatal(err)
		}
		if now, _ := c.Claim(desk1); now.Version != before.Version {
			t.Fatal("a second process touched the claim of a stop that may still run")
		}
		clk.Advance(before.Release.Until.Sub(clk.Now()))
		for range 2 {
			if err := next.Reconcile(); err != nil {
				t.Fatal(err)
			}
		}
		if !c.ended(desk1, vdi.PoolModePersistent, person(1)) {
			cl, _ := c.Claim(desk1)
			t.Fatalf("stopped before: %v; claim = %+v, running %v", stopped, cl, c.Running(desk1))
		}
		if len(events) != 1 || events[0].Action != "stop" || events[0].Reason != vdi.ReclaimUnfinishedStop || events[0].Err != nil {
			t.Fatalf("audit = %+v", events)
		}
		if d, err := next.Start(person(1), desk1); err != nil || !d.Running || d.StoppedAt != nil {
			t.Fatalf("start after it: %+v, %v", d, err)
		}
	}
}

// What a mark without an action becomes.
func TestStop_MarkWithoutAnAction(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		unknown bool
		freed   bool
	}{
		{vdi.PoolModePersistent, false, false},
		{vdi.PoolModePersistent, true, false},
		{vdi.PoolModeEphemeral, false, true},
		{vdi.PoolModeEphemeral, true, false},
	} {
		_, c, b := slowEnv(t, tc.mode, 1, 0)
		cl, _ := c.Claim(desk1)
		cl.Release = vdi.ReleaseMark{By: "nobody can read this"}
		c.SetClaim(cl)
		if tc.unknown {
			c.FailStates(1)
		}
		if err := b.Reconcile(); (err != nil) != tc.unknown {
			t.Errorf("%+v: %v", tc, err)
		}
		now, held := c.Claim(desk1)
		if held == tc.freed || now.Release.Asked() || held && c.Running(desk1) {
			t.Errorf("%+v: held %v, claim %+v", tc, held, now)
		}
		if err := b.Reconcile(); err != nil || (c.Holder(desk1) == "") != tc.freed {
			t.Errorf("%+v: the next pass: %v, holder %q", tc, err, c.Holder(desk1))
		}
	}
}

// The stop worked, and its note on the Lease failed. The same process repeats it,
// with one entry in the task log.
func TestStop_NoteFails(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	c := newSlowCluster(env.cluster)
	b := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: env.clk.Now, DisconnectGrace: grace, Audit: func(e vdi.AuditEvent) {
		env.events = append(env.events, e)
		if e.Action == "stop" {
			env.cluster.FailUpdates(1)
		}
	}})
	b.ConsoleOpened("vdi", "desk-1")()
	env.clk.Advance(grace)
	if err := b.Reconcile(); err == nil {
		t.Fatal("the failure got lost")
	}
	if cl, _ := c.Claim(desk1); !cl.Release.Asked() {
		t.Fatal("the test did not reach its point")
	}
	env.clk.Advance(time.Second)
	if err := b.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if !c.ended(desk1, vdi.PoolModePersistent, alice) || len(env.stops()) != 1 {
		t.Fatalf("stops = %+v", env.stops())
	}
}

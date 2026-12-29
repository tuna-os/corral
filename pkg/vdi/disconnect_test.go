package vdi_test

import (
	"errors"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
)

// policyEnv has a persistent VM pool, "desk", and an ephemeral CT pool.
func (env *sessionEnv) policy(persistentRuns bool, times vdi.ReadTimes) {
	env.broker = vdi.NewBroker(env.cluster, vdi.BrokerConfig{
		Namespaces: []string{"vdi"}, Now: env.clk.Now, DisconnectGrace: vdi.DefaultDisconnectGrace, PersistentRuns: persistentRuns, Times: times,
	})
}

func (env *sessionEnv) leaves(t *testing.T, after time.Duration) {
	t.Helper()
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.clk.Advance(after)
	env.reconcile(t)
}

func TestDisconnect_Defaults(t *testing.T) {
	env := newSessionEnv(t, 0)
	env.policy(true, nil)
	mustClaim(t, env.broker, alice, vmPool)
	d := mustClaim(t, env.broker, bob, ctPool)
	env.broker.ConsoleOpened("vdi", d.Member)()
	env.leaves(t, vdi.DefaultDisconnectGrace-time.Minute)
	ct := vdi.MemberRef{Kind: vdi.PoolKindCT, Namespace: "vdi", Name: d.Member}
	if env.cluster.Holder(ct) == "" {
		t.Fatal("an ephemeral desktop is gone within the time")
	}
	env.clk.Advance(time.Minute)
	env.reconcile(t)
	if env.cluster.Holder(ct) != "" {
		t.Fatal("an ephemeral desktop stays with a person who does not come back")
	}
	env.passes(t, 30*24*time.Hour)
	if !env.cluster.Running(desk1) {
		t.Fatal("a persistent desktop was turned off")
	}
	if d, err := env.broker.Desktop(alice, desk1); err != nil || d.ReclaimAt != nil || d.LastUsedAt == nil || !d.LastUsedAt.Equal(t0) {
		t.Fatalf("desktop = %+v, %v", d, err)
	}
}

func TestDisconnect_OfThePool(t *testing.T) {
	after := 20 * time.Hour
	for what, tc := range map[string]struct {
		times map[vdi.PoolRef]vdi.PoolTimes
		stops bool
	}{
		"a time":       {map[vdi.PoolRef]vdi.PoolTimes{vmPool: {Disconnect: &after}}, true},
		"never":        {map[vdi.PoolRef]vdi.PoolTimes{vmPool: {Disconnect: new(time.Duration)}}, false},
		"another pool": {map[vdi.PoolRef]vdi.PoolTimes{ctPool: {Disconnect: &after}}, true}, // as the server says
	} {
		env := newSessionEnv(t, 0)
		env.policy(false, func(string) (map[vdi.PoolRef]vdi.PoolTimes, error) { return tc.times, nil })
		mustClaim(t, env.broker, alice, vmPool)
		env.leaves(t, 0)
		env.passes(t, after+time.Hour)
		if env.cluster.Running(desk1) == tc.stops {
			t.Errorf("%s: running %v", what, !tc.stops)
		}
	}
}

// Nobody loses a desktop because the settings could not be read.
func TestDisconnect_DoubtLetsItRun(t *testing.T) {
	env := newSessionEnv(t, 0)
	fail := true
	env.policy(false, func(string) (map[vdi.PoolRef]vdi.PoolTimes, error) {
		if fail {
			return nil, errors.New("the API server timed out")
		}
		return map[vdi.PoolRef]vdi.PoolTimes{}, nil
	})
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.clk.Advance(48 * time.Hour)
	if err := env.broker.Reconcile(); err == nil || !env.cluster.Running(desk1) {
		t.Fatalf("no settings yet: %v, running %v", err, env.cluster.Running(desk1))
	}
	// The pool had settings, and they are gone.
	fail = false
	cl, _ := env.cluster.Claim(desk1)
	cl.Settings = "true"
	env.cluster.SetClaim(cl)
	env.reconcile(t)
	if !env.cluster.Running(desk1) {
		t.Fatal("lost settings count as none")
	}
	cl, _ = env.cluster.Claim(desk1)
	cl.Settings = ""
	env.cluster.SetClaim(cl)
	env.reconcile(t)
	if env.cluster.Running(desk1) {
		t.Fatal("it runs on in a pool without settings")
	}
}

func TestVisit_ThePersonSeesIt(t *testing.T) {
	b, c, events := newBroker(t)
	mustClaim(t, b, alice, vmPool)
	open := func(a vdi.Actor) {
		t.Helper()
		if err := b.AuthorizeConsole(a, "vdi", "desk-1"); err != nil {
			t.Fatal(err)
		}
	}
	open(alice)
	if d, _ := b.Desktop(alice, desk1); d.Visitor != "" {
		t.Fatalf("alice visits herself: %+v", d)
	}
	open(admin)
	open(admin) // the page asks again
	if d, _ := b.Desktop(alice, desk1); d.Visitor != admin.Identity || d.VisitedAt == nil || !d.VisitedAt.Equal(t0) {
		t.Fatalf("desktop = %+v", d)
	}
	visits := 0
	for _, e := range *events {
		if e.Action == "visit" && e.Actor == admin.Identity && e.Holder == alice.Identity {
			visits++
		}
	}
	if visits != 1 {
		t.Errorf("%d visits in the audit log", visits)
	}
	if err := release(t, b, admin, desk1); err != nil {
		t.Fatal(err)
	}
	mustClaim(t, b, bob, vmPool)
	if d, _ := b.Desktop(bob, desk1); d.Visitor != "" {
		t.Error("bob sees a visit to alice")
	}
	c.FailUpdates(1)
	if err := b.AuthorizeConsole(admin, "vdi", "desk-1"); err == nil {
		t.Error("the screen opens although bob cannot hear of it")
	}
}

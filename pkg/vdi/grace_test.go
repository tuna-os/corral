package vdi_test

import (
	"errors"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
)

var kiosk = vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "kiosk"}

// poolTime is what a pool says about its grace time.
type poolTime struct {
	after time.Duration
	set   bool
	err   error
}

func (env *sessionEnv) withGrace(times map[vdi.PoolRef]*poolTime) {
	env.broker = vdi.NewBroker(env.cluster, vdi.BrokerConfig{
		Namespaces: []string{"vdi"}, Now: env.clk.Now, DisconnectGrace: grace,
		PoolGrace: func(pool vdi.PoolRef) (time.Duration, bool, error) {
			if p := times[pool]; p != nil {
				return p.after, p.set, p.err
			}
			return 0, false, nil
		},
	})
}

// disconnected claims a desktop of each pool, and opens and closes its console.
func disconnected(t *testing.T, env *sessionEnv, pools ...vdi.PoolRef) (refs []vdi.MemberRef) {
	t.Helper()
	for _, pool := range pools {
		d := mustClaim(t, env.broker, alice, pool)
		env.broker.ConsoleOpened(d.Namespace, d.Member)()
		refs = append(refs, vdi.MemberRef{Kind: d.Kind, Namespace: d.Namespace, Name: d.Member})
	}
	return refs
}

func TestGrace_EachPoolStopsAtItsOwnTime(t *testing.T) {
	env := newSessionEnv(t, 0)
	env.cluster.AddPool(kiosk, vdi.PoolModePersistent, 1)
	env.withGrace(map[vdi.PoolRef]*poolTime{
		vmPool: {after: 4 * time.Hour, set: true},
		kiosk:  {after: time.Minute, set: true},
	})
	refs := disconnected(t, env, vmPool, kiosk)
	office, short := refs[0], refs[1]
	for ref, after := range map[vdi.MemberRef]time.Duration{office: 4 * time.Hour, short: time.Minute} {
		if d, err := env.broker.Desktop(alice, ref); err != nil || d.ReclaimAt == nil || !d.ReclaimAt.Equal(t0.Add(after)) {
			t.Fatalf("%s = %+v, %v", ref.ID(), d, err)
		}
		if s := env.idle(t, ref); s.Grace != after.Seconds() {
			t.Errorf("%s: grace %v", ref.ID(), s.Grace)
		}
	}
	env.clk.Advance(time.Minute)
	env.reconcile(t)
	if env.cluster.Running(short) || !env.cluster.Running(office) {
		t.Fatal("after a minute, only the kiosk desktop stops")
	}
	env.clk.Advance(4*time.Hour - time.Minute - time.Second)
	env.reconcile(t)
	if !env.cluster.Running(office) {
		t.Fatal("stopped before the time of its pool")
	}
	env.clk.Advance(time.Second)
	env.reconcile(t)
	if env.cluster.Running(office) {
		t.Fatal("not stopped at the time of its pool")
	}
}

func TestGrace_ZeroOfAPoolKeepsItRunningAndNoTimeIsTheDefault(t *testing.T) {
	env := newSessionEnv(t, 0)
	env.cluster.AddPool(kiosk, vdi.PoolModePersistent, 1)
	env.withGrace(map[vdi.PoolRef]*poolTime{vmPool: {set: true}})
	refs := disconnected(t, env, vmPool, kiosk)
	env.clk.Advance(grace)
	env.reconcile(t)
	if !env.cluster.Running(refs[0]) || env.cluster.Running(refs[1]) {
		t.Fatalf("running: %v with 0, %v without a time", env.cluster.Running(refs[0]), env.cluster.Running(refs[1]))
	}
}

func TestGrace_UnreadableSettingsDoNotStopEarlier(t *testing.T) {
	env := newSessionEnv(t, 0)
	env.cluster.AddPool(kiosk, vdi.PoolModePersistent, 1)
	times := map[vdi.PoolRef]*poolTime{
		vmPool: {after: time.Hour, set: true},
		kiosk:  {err: vdi.ErrPoolSettings}, // never read
	}
	env.withGrace(times)
	refs := disconnected(t, env, vmPool, kiosk)
	pass := func() {
		t.Helper()
		if err := env.broker.Reconcile(); err != nil && !errors.Is(err, vdi.ErrPoolSettings) {
			t.Fatal(err)
		}
	}
	pass()
	times[vmPool].err = vdi.ErrPoolSettings // read before: the last time holds
	env.clk.Advance(time.Hour - time.Second)
	pass()
	if !env.cluster.Running(refs[0]) || !env.cluster.Running(refs[1]) {
		t.Fatal("stopped earlier than before")
	}
	env.clk.Advance(time.Second)
	pass()
	if env.cluster.Running(refs[0]) {
		t.Fatal("the last time that was read does not hold")
	}
	env.clk.Advance(24 * time.Hour)
	pass()
	if !env.cluster.Running(refs[1]) {
		t.Fatal("stopped a desktop whose time nobody knows")
	}
	times[kiosk].err = nil // readable again, without a time: the default
	pass()
	if env.cluster.Running(refs[1]) {
		t.Fatal("not stopped when the settings are readable again")
	}
}

// Neither the pool nor the server says a time.
func TestGrace_WithoutAnyTime(t *testing.T) {
	env := newSessionEnv(t, 0)
	env.broker = vdi.NewBroker(env.cluster, vdi.BrokerConfig{
		Namespaces: []string{"vdi"}, Now: env.clk.Now, DisconnectGrace: vdi.DefaultDisconnectGrace, PersistentRuns: true,
		PoolGrace: func(vdi.PoolRef) (time.Duration, bool, error) { return 0, false, nil },
	})
	mustClaim(t, env.broker, alice, vmPool)
	d := mustClaim(t, env.broker, bob, ctPool)
	env.broker.ConsoleOpened("vdi", d.Member)()
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.clk.Advance(vdi.DefaultDisconnectGrace - time.Minute)
	env.reconcile(t)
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

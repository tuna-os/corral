package vdi_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
)

// Fake-clock tests of the idle time (#957).

// fakeConsole is a console whose use a test decides.
type fakeConsole struct {
	mu      sync.Mutex
	at      time.Time
	unknown bool
	closed  func()

	ended bool // the broker closed it
}

// Close is what the relay does: the console ends, and says so.
func (f *fakeConsole) Close() {
	f.mu.Lock()
	f.ended = true
	f.mu.Unlock()
	f.closed()
}

func (f *fakeConsole) LastInput() (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.at, !f.unknown
}

func (f *fakeConsole) set(at time.Time, unknown bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.at, f.unknown = at, unknown
}

func (env *sessionEnv) open(member string) *fakeConsole {
	f := &fakeConsole{}
	f.closed = env.broker.OpenConsole("vdi", member, vdi.Console{LastInput: f.LastInput, Close: f.Close})
	return f
}

// used is when desk-1 was last used, as the API says, in time since t0. It is
// -1 if that is not known, and -2 if no console is open.
func (env *sessionEnv) used(t *testing.T) time.Duration {
	t.Helper()
	d, err := env.broker.Desktop(alice, desk1)
	switch {
	case err != nil:
		t.Fatal(err)
	case d.InputUnknown && d.LastInputAt == nil:
		return -1
	case d.LastInputAt == nil:
		return -2
	}
	return d.LastInputAt.Sub(t0)
}

func TestLastInput_LatestOfAllConsoles(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	want := func(what string, want time.Duration) {
		t.Helper()
		if got := env.used(t); got != want {
			t.Fatalf("%s: last use %v, want %v", what, got, want)
		}
	}
	want("no console", -2)

	env.clk.Advance(time.Minute)
	one := env.open("desk-1")
	want("opened, and nothing typed", time.Minute)
	env.clk.Advance(time.Minute)
	one.set(env.clk.Now(), false)
	want("typed", 2*time.Minute)

	env.clk.Advance(time.Minute)
	two := env.open("desk-1")
	want("a second console", 3*time.Minute)
	env.clk.Advance(time.Minute)
	one.set(env.clk.Now(), false)
	want("typed in the first", 4*time.Minute)
	env.clk.Advance(time.Minute)
	one.closed()
	want("the first has closed", 4*time.Minute)

	env.clk.Advance(time.Minute)
	raw := env.broker.ConsoleOpened("vdi", "desk-1")
	want("a console that nobody measures", -1)
	env.clk.Advance(time.Minute)
	raw()
	want("in use until it closed", 7*time.Minute)

	two.set(time.Time{}, true)
	want("damaged", -1)
	two.closed()
	want("all closed", -2)
}

// What the person before did is not the use of this one.
func TestLastInput_NotBeforeTheClaim(t *testing.T) {
	env := newSessionEnv(t, 0)
	env.open("desk-1")
	env.clk.Advance(time.Hour)
	mustClaim(t, env.broker, alice, vmPool)
	if got := env.used(t); got != time.Hour {
		t.Fatalf("last use %v", got)
	}
}

const idleAfter = 30 * time.Minute

// newIdleEnv has an idle time for both pools. times can be changed.
func newIdleEnv(t *testing.T) (*sessionEnv, map[vdi.PoolRef]time.Duration) {
	t.Helper()
	env := newSessionEnv(t, 0)
	times := map[vdi.PoolRef]time.Duration{vmPool: idleAfter, ctPool: idleAfter}
	env.withIdle(func(string) (map[vdi.PoolRef]vdi.PoolTimes, error) { return idleTimes(times), nil })
	return env, times
}

func idleTimes(idle map[vdi.PoolRef]time.Duration) map[vdi.PoolRef]vdi.PoolTimes {
	out := map[vdi.PoolRef]vdi.PoolTimes{}
	for pool, after := range idle {
		out[pool] = vdi.PoolTimes{Idle: after}
	}
	return out
}

func (env *sessionEnv) withIdle(times vdi.ReadTimes) {
	env.broker = vdi.NewBroker(env.cluster, vdi.BrokerConfig{
		Namespaces: []string{"vdi"}, Now: env.clk.Now, DisconnectGrace: grace, Times: times,
		Audit: func(e vdi.AuditEvent) {
			env.mu.Lock()
			defer env.mu.Unlock()
			env.events = append(env.events, e)
		},
	})
}

func (env *sessionEnv) actions() (out []string) {
	env.mu.Lock()
	defer env.mu.Unlock()
	for _, e := range env.events {
		out = append(out, e.Action+" "+e.Reason)
	}
	return out
}

// pass lets time go by, with a Reconcile every 30 seconds as corral web does.
func (env *sessionEnv) pass(t *testing.T, d time.Duration) {
	t.Helper()
	for ; d > 0; d -= 30 * time.Second {
		env.clk.Advance(min(d, 30*time.Second))
		env.reconcile(t)
	}
}

func (env *sessionEnv) idle(t *testing.T, ref vdi.MemberRef) vdi.IdleStatus {
	t.Helper()
	s, err := env.broker.Idle(alice, ref)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (env *sessionEnv) wantNotice(t *testing.T, ref vdi.MemberRef, want bool) {
	t.Helper()
	if s := env.idle(t, ref); (s.ClosesIn != nil) != want || want && s.NoticeIn != nil {
		t.Fatalf("status = %+v, want a notice: %v", s, want)
	}
}

func TestIdle_PersistentDesktopStopsAndStaysWithItsPerson(t *testing.T) {
	env, _ := newIdleEnv(t)
	mustClaim(t, env.broker, alice, vmPool)
	console := env.open("desk-1")
	env.pass(t, 10*time.Minute)
	console.set(env.clk.Now(), false)

	env.pass(t, idleAfter-30*time.Second)
	env.wantNotice(t, desk1, false)
	if s := env.idle(t, desk1); s.NoticeIn == nil || *s.NoticeIn != 30 || s.After != 1800 {
		t.Fatalf("before the notice: %+v", s)
	}
	env.pass(t, 30*time.Second)
	env.wantNotice(t, desk1, true)
	if s := env.idle(t, desk1); *s.ClosesIn != 120 || s.Released || s.Grace != grace.Seconds() {
		t.Fatalf("notice: %+v", s)
	}
	env.pass(t, vdi.IdleNotice-30*time.Second)
	if console.ended {
		t.Fatal("closed before the end of the notice")
	}
	env.pass(t, 30*time.Second)
	if !console.ended {
		t.Fatal("not closed after the notice")
	}
	if s := env.idle(t, desk1); !s.Closed || s.ClosesIn != nil {
		t.Fatalf("closed: %+v", s)
	}

	// The time to come back.
	env.pass(t, grace-30*time.Second)
	if !env.cluster.Running(desk1) {
		t.Fatal("stopped before the grace period ended")
	}
	if d, _ := env.broker.Desktop(alice, desk1); d.ReclaimReason != vdi.ReclaimDisconnected || d.ReclaimAction != vdi.ActionStop || !d.ReclaimAt.Equal(env.clk.Now().Add(30*time.Second)) {
		t.Fatalf("desktop = %+v", d)
	}
	env.pass(t, 30*time.Second)
	if env.cluster.Running(desk1) || env.cluster.Holder(desk1) != alice.Identity {
		t.Fatalf("running %v, holder %q", env.cluster.Running(desk1), env.cluster.Holder(desk1))
	}
	env.pass(t, 3*time.Hour)
	if _, stops, _ := env.cluster.Counts(desk1); stops != 1 {
		t.Fatalf("stopped %d times", stops)
	}
	if got := env.actions(); len(got) != 3 || got[1] != "disconnect idle" || got[2] != "stop disconnect-grace" {
		t.Fatalf("audit = %q", got)
	}
	if d, _ := env.broker.Desktop(alice, desk1); d.ReclaimAt != nil || d.ClaimExpired {
		t.Fatalf("a stopped desktop = %+v", d)
	}
	// When its person comes back, there is a new notice only after a new idle time.
	if d := mustClaim(t, env.broker, alice, vmPool); d.Member != "desk-1" || !d.Running {
		t.Fatalf("alice got %+v", d)
	}
	again := env.open("desk-1")
	if s := env.idle(t, desk1); s.Closed || s.NoticeIn == nil || *s.NoticeIn != 1800 {
		t.Fatalf("a new console: %+v", s)
	}
	env.pass(t, idleAfter)
	if env.wantNotice(t, desk1, true); again.ended {
		t.Fatal("closed without a notice")
	}
}

func TestIdle_EphemeralDesktopIsReleased(t *testing.T) {
	env, _ := newIdleEnv(t)
	d := mustClaim(t, env.broker, alice, ctPool)
	ref := vdi.MemberRef{Kind: d.Kind, Namespace: d.Namespace, Name: d.Member}
	console := env.open(d.Member)
	env.pass(t, idleAfter+vdi.IdleNotice)
	if !console.ended {
		t.Fatal("not closed")
	}
	if s := env.idle(t, ref); !s.Released {
		t.Fatalf("status = %+v", s)
	}
	env.pass(t, grace)
	if _, _, recreates := env.cluster.Counts(ref); env.cluster.Holder(ref) != "" || recreates != 1 {
		t.Fatalf("holder %q, made again %d times", env.cluster.Holder(ref), recreates)
	}
}

func TestIdle_AnyUseCancelsTheNotice(t *testing.T) {
	for name, use := range map[string]func(*testing.T, *sessionEnv, *fakeConsole){
		"input":         func(_ *testing.T, env *sessionEnv, c *fakeConsole) { c.set(env.clk.Now(), false) },
		"a new console": func(_ *testing.T, env *sessionEnv, _ *fakeConsole) { env.open("desk-1") },
		"the page": func(t *testing.T, env *sessionEnv, _ *fakeConsole) {
			if s, err := env.broker.Active(alice, desk1); err != nil || s.ClosesIn != nil {
				t.Fatalf("Active = %+v, %v", s, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env, _ := newIdleEnv(t)
			mustClaim(t, env.broker, alice, vmPool)
			console := env.open("desk-1")
			env.pass(t, idleAfter+vdi.IdleNotice-30*time.Second)
			env.wantNotice(t, desk1, true)
			env.clk.Advance(29 * time.Second)
			use(t, env, console)
			env.wantNotice(t, desk1, false) // at once, not with the next pass
			env.pass(t, idleAfter-30*time.Second)
			env.wantNotice(t, desk1, false)
			if console.ended {
				t.Fatal("closed after a cancel")
			}
			env.pass(t, 30*time.Second)
			env.wantNotice(t, desk1, true)
			env.pass(t, vdi.IdleNotice)
			if !console.ended {
				t.Fatal("the second notice did not end")
			}
		})
	}
}

func TestIdle_SeveralConsoles(t *testing.T) {
	env, _ := newIdleEnv(t)
	mustClaim(t, env.broker, alice, vmPool)
	forgotten, used := env.open("desk-1"), env.open("desk-1")
	for range 10 {
		env.pass(t, 10*time.Minute)
		used.set(env.clk.Now(), false)
	}
	env.pass(t, idleAfter-time.Minute)
	if env.wantNotice(t, desk1, false); forgotten.ended {
		t.Fatal("the use of one console does not count for the other")
	}
	env.pass(t, time.Minute+vdi.IdleNotice)
	if !forgotten.ended || !used.ended {
		t.Fatal("not all consoles closed")
	}
}

func TestIdle_UnknownIsNeverIdle(t *testing.T) {
	env, _ := newIdleEnv(t)
	mustClaim(t, env.broker, alice, vmPool)
	console := env.open("desk-1")
	raw := env.broker.ConsoleOpened("vdi", "desk-1")
	env.pass(t, 5*time.Hour)
	if s := env.idle(t, desk1); s.ClosesIn != nil || s.NoticeIn != nil || console.ended {
		t.Fatalf("status = %+v, closed %v", s, console.ended)
	}
	raw()
	env.pass(t, idleAfter-30*time.Second)
	env.wantNotice(t, desk1, false) // in use until it closed
	env.pass(t, 30*time.Second)
	env.wantNotice(t, desk1, true)
	console.set(time.Time{}, true) // the stream is damaged now
	env.wantNotice(t, desk1, false)
	env.pass(t, 5*time.Hour)
	if console.ended {
		t.Fatal("closed a console that cannot be measured")
	}
}

// A setting that comes while a console was unused for long gives its notice too.
func TestIdle_SettingChanges(t *testing.T) {
	env, times := newIdleEnv(t)
	delete(times, vmPool)
	mustClaim(t, env.broker, alice, vmPool)
	console := env.open("desk-1")
	env.pass(t, 5*time.Hour)
	if s := env.idle(t, desk1); !s.Desktop || s.After != 0 || s.NoticeIn != nil {
		t.Fatalf("off: %+v", s)
	}
	times[vmPool] = idleAfter
	env.pass(t, 30*time.Second)
	env.wantNotice(t, desk1, true)
	env.pass(t, time.Minute)
	times[vmPool] = 0
	env.pass(t, 5*time.Hour)
	if env.wantNotice(t, desk1, false); console.ended {
		t.Fatal("closed after the setting went")
	}
}

func TestIdle_OnlyTheHolderAndAdmins(t *testing.T) {
	env, _ := newIdleEnv(t)
	if s, err := env.broker.Idle(bob, desk1); err != nil || s.Desktop {
		t.Fatalf("a VM that nobody has: %+v, %v", s, err)
	}
	mustClaim(t, env.broker, alice, vmPool)
	env.open("desk-1")
	env.pass(t, idleAfter)
	for _, ask := range []func(vdi.Actor, vdi.MemberRef) (vdi.IdleStatus, error){env.broker.Active, env.broker.Idle} {
		if _, err := ask(bob, desk1); !errors.Is(err, vdi.ErrForbidden) {
			t.Fatalf("bob: %v", err)
		}
	}
	env.wantNotice(t, desk1, true)
	if s, err := env.broker.Active(admin, desk1); err != nil || s.ClosesIn != nil {
		t.Fatalf("an admin: %+v, %v", s, err)
	}
}

func TestIdle_Off(t *testing.T) {
	for name, times := range map[string]vdi.ReadTimes{
		"nobody asks": nil,
		"other pools": func(string) (map[vdi.PoolRef]vdi.PoolTimes, error) {
			return idleTimes(map[vdi.PoolRef]time.Duration{ctPool: idleAfter, vmPool: 0}), nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newSessionEnv(t, 0)
			env.withIdle(times)
			mustClaim(t, env.broker, alice, vmPool)
			console := env.open("desk-1")
			env.pass(t, 5*time.Hour)
			if s := env.idle(t, desk1); console.ended || !s.Desktop || s.NoticeIn != nil || s.ClosesIn != nil {
				t.Fatalf("closed %v, %+v", console.ended, s)
			}
		})
	}
}

// Without settings nothing is idle. A failure later keeps the last ones.
func TestIdle_SettingsThatCannotBeRead(t *testing.T) {
	env := newSessionEnv(t, 0)
	fail := true
	env.withIdle(func(string) (map[vdi.PoolRef]vdi.PoolTimes, error) {
		if fail {
			return nil, errors.New("the API server timed out")
		}
		return idleTimes(map[vdi.PoolRef]time.Duration{vmPool: idleAfter}), nil
	})
	mustClaim(t, env.broker, alice, vmPool)
	console := env.open("desk-1")
	pass := func(d time.Duration, says bool) {
		t.Helper()
		env.clk.Advance(d)
		if err := env.broker.Reconcile(); (err != nil) != says {
			t.Fatalf("Reconcile = %v", err)
		}
	}
	pass(time.Hour, true)
	pass(time.Hour, false) // it says so once
	env.wantNotice(t, desk1, false)
	fail = false
	pass(time.Second, false)
	env.wantNotice(t, desk1, true)
	fail = true
	pass(vdi.IdleNotice, true)
	if !console.ended {
		t.Fatal("the last known settings do not hold")
	}
}

// One pool that cannot be read does not count as idle, and does not take the
// setting of another one away.
func TestIdle_OnePoolCannotBeRead(t *testing.T) {
	env := newSessionEnv(t, 0)
	ok := true
	env.withIdle(func(string) (map[vdi.PoolRef]vdi.PoolTimes, error) {
		if ok {
			return idleTimes(map[vdi.PoolRef]time.Duration{vmPool: idleAfter, ctPool: idleAfter}), nil
		}
		return idleTimes(map[vdi.PoolRef]time.Duration{ctPool: idleAfter}), errors.New("desk cannot be read")
	})
	mustClaim(t, env.broker, alice, vmPool)
	env.open("desk-1")
	env.pass(t, time.Second)
	if s := env.idle(t, desk1); s.After == 0 {
		t.Fatalf("before: %+v", s)
	}
	ok = false
	if err := env.broker.Reconcile(); err == nil {
		t.Fatal("nobody hears of it")
	}
	env.pass(t, 5*time.Hour)
	env.wantNotice(t, desk1, false)
}

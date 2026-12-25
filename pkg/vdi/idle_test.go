package vdi_test

import (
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
	f.closed = env.broker.OpenConsole("vdi", member, vdi.Console{LastInput: f.LastInput})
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

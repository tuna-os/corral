package vdi_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
)

// The idle time of a desktop whose display Corral has to ask (#958).

// fakeDisplay is the display of a console that the relay cannot read.
type fakeDisplay struct {
	fakeConsole
	now   func() time.Time
	mu    sync.Mutex
	input time.Time // the last use that the display knows
	fail  error
	asked int
	hold  chan struct{} // if set, an answer waits for it
}

func (f *fakeDisplay) ask(ctx context.Context) (time.Duration, error) {
	f.mu.Lock()
	f.asked++
	ago, err, hold := f.now().Sub(f.input), f.fail, f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	return ago, err
}

func (f *fakeDisplay) use(at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.input = at
}

func (f *fakeDisplay) questions() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asked
}

func (env *sessionEnv) openDisplay(member string) *fakeDisplay {
	f := &fakeDisplay{now: env.clk.Now, input: env.clk.Now()}
	f.unknown = true
	f.closed = env.broker.OpenConsole("vdi", member, vdi.Console{
		LastInput: f.LastInput, Close: f.Close, Ask: func() vdi.AskInput { return f.ask },
	})
	return f
}

func newDisplayEnv(t *testing.T) (*sessionEnv, *fakeDisplay) {
	t.Helper()
	env, _ := newIdleEnv(t)
	mustClaim(t, env.broker, alice, vmPool)
	return env, env.openDisplay("desk-1")
}

func TestIdleDisplay_AskedOnlyWhenItMatters(t *testing.T) {
	env, display := newDisplayEnv(t)
	asked := func(what string, want int) {
		t.Helper()
		if got := display.questions(); got != want {
			t.Fatalf("%s: asked %d times, want %d", what, got, want)
		}
	}
	env.pass(t, 10*time.Minute)
	display.use(env.clk.Now())
	env.pass(t, idleAfter-10*time.Minute-30*time.Second)
	asked("in use for certain", 0)
	if s := env.idle(t, desk1); s.NoticeIn == nil || *s.NoticeIn != 30 {
		t.Fatalf("the first time that a notice is possible: %+v", s)
	}
	if env.used(t) != -1 {
		t.Fatal("the API says a time that nobody knows")
	}
	env.pass(t, 30*time.Second)
	asked("it could be idle", 1)
	env.wantNotice(t, desk1, false)
	env.pass(t, 9*time.Minute+30*time.Second)
	asked("used 10 minutes later", 1)
	env.pass(t, 30*time.Second)
	asked("idle", 2)
	env.wantNotice(t, desk1, true)

	// Somebody uses it, and no app says so.
	display.use(env.clk.Now().Add(time.Second))
	env.pass(t, 30*time.Second)
	env.wantNotice(t, desk1, false)
	env.pass(t, idleAfter)
	env.wantNotice(t, desk1, true)
	// The last moment counts too.
	env.pass(t, vdi.IdleNotice-30*time.Second)
	display.use(env.clk.Now().Add(29 * time.Second))
	env.pass(t, 30*time.Second)
	if env.wantNotice(t, desk1, false); display.ended {
		t.Fatal("closed while somebody used it")
	}
	env.pass(t, idleAfter+vdi.IdleNotice)
	if !display.ended {
		t.Fatal("not closed after the notice")
	}
	if s := env.idle(t, desk1); !s.Closed {
		t.Fatalf("closed: %+v", s)
	}
}

// An older version, a display that hangs, a wrong answer.
func TestIdleDisplay_NoAnswerIsUse(t *testing.T) {
	for name, fail := range map[string]func(*fakeDisplay){
		"an error":           func(d *fakeDisplay) { d.fail = errors.New("the display server is not on idle.sock") },
		"a time in the past": func(d *fakeDisplay) { d.input = d.now().Add(1000 * time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			env, display := newDisplayEnv(t)
			fail(display)
			env.pass(t, 5*time.Hour)
			env.wantNotice(t, desk1, false)
			if n := display.questions(); display.ended || n == 0 || n > 10 {
				t.Fatalf("ended %v, asked %d times in 5 hours", display.ended, n)
			}
		})
	}
	t.Run("only at the end of the notice", func(t *testing.T) {
		env, display := newDisplayEnv(t)
		env.pass(t, idleAfter+vdi.IdleNotice-30*time.Second)
		env.wantNotice(t, desk1, true)
		display.mu.Lock()
		display.fail = errors.New("timed out")
		display.mu.Unlock()
		env.pass(t, 5*time.Hour)
		if env.wantNotice(t, desk1, false); display.ended {
			t.Fatal("closed without an answer")
		}
	})
}

func TestIdleDisplay_SeveralViewers(t *testing.T) {
	env, display := newDisplayEnv(t)
	terminal := env.open("desk-1")
	env.pass(t, idleAfter-time.Minute)
	terminal.set(env.clk.Now(), false)
	env.pass(t, idleAfter-30*time.Second)
	if n := display.questions(); n != 0 {
		t.Fatalf("asked %d times, though the terminal was in use", n)
	}
	raw := env.broker.ConsoleOpened("vdi", "desk-1")
	env.pass(t, 5*time.Hour)
	if n := display.questions(); n != 0 {
		t.Fatalf("asked %d times, though another console cannot be measured", n)
	}
	raw()
	// A viewer who takes the place of the first one. The display forgets nothing.
	display.use(env.clk.Now())
	next := env.openDisplay("desk-1")
	display.closed()
	env.pass(t, idleAfter)
	env.wantNotice(t, desk1, true)
	env.pass(t, vdi.IdleNotice)
	if !next.ended || !terminal.ended || display.ended {
		t.Fatal("not the consoles that are open")
	}
}

// After a restart, corral web knows nothing. The app connects again, and that
// is use.
func TestIdleDisplay_Restart(t *testing.T) {
	env, old := newDisplayEnv(t)
	env.pass(t, idleAfter+time.Minute)
	env.wantNotice(t, desk1, true)
	env.withIdle(func(string) (map[vdi.PoolRef]vdi.PoolTimes, error) {
		return idleTimes(map[vdi.PoolRef]time.Duration{vmPool: idleAfter}), nil
	})
	env.pass(t, 5*time.Minute)
	again := env.openDisplay("desk-1")
	again.use(old.input)
	env.pass(t, idleAfter-30*time.Second)
	env.wantNotice(t, desk1, false)
	env.pass(t, 30*time.Second)
	env.wantNotice(t, desk1, true)
}

// A slow display holds nobody else up, and what happens meanwhile counts.
func TestIdleDisplay_SlowAnswer(t *testing.T) {
	for name, happens := range map[string]func(*testing.T, *sessionEnv, *fakeDisplay){
		"the person answers": func(t *testing.T, env *sessionEnv, _ *fakeDisplay) {
			if _, err := env.broker.Active(alice, desk1); err != nil {
				t.Fatal(err)
			}
		},
		"another console opens": func(_ *testing.T, env *sessionEnv, _ *fakeDisplay) { env.open("desk-1") },
		"the console closes":    func(_ *testing.T, _ *sessionEnv, d *fakeDisplay) { d.closed() },
	} {
		t.Run(name, func(t *testing.T) {
			env, display := newDisplayEnv(t)
			env.pass(t, idleAfter-time.Second)
			hold := make(chan struct{})
			display.mu.Lock()
			display.hold = hold
			display.mu.Unlock()
			env.clk.Advance(time.Second)
			ctx, cancel := context.WithCancel(t.Context())
			ran := make(chan struct{})
			go func() { env.broker.Run(ctx, time.Millisecond, nil); close(ran) }()
			for display.questions() == 0 {
				time.Sleep(time.Millisecond)
			}
			// Run goes on, and asks nothing twice.
			time.Sleep(20 * time.Millisecond)
			if n := display.questions(); n != 1 {
				t.Fatalf("asked %d times at once", n)
			}
			happens(t, env, display)
			cancel()
			<-ran
			close(hold)
			env.reconcile(t)
			if env.wantNotice(t, desk1, false); display.ended {
				t.Fatal("the late answer won")
			}
		})
	}
}

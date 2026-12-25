package vdi_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
	"github.com/tuna-os/corral/pkg/vdi/vditest"
)

// Tests of releases that take long, beside everything else that the broker does
// (#953).

const (
	soon = 10 * time.Second // for something that must happen
)

// slowCluster holds up the releases of some members until the test lets them
// go, and watches that no member has two at the same time.
type slowCluster struct {
	*vditest.Cluster
	mu      sync.Mutex
	gates   map[string]chan struct{}
	busy    map[string]int
	most    int // the most releases at the same time
	began   map[string]int
	doubled string // a member that had two at the same time
	takes   time.Duration
}

func newSlowCluster(c *vditest.Cluster) *slowCluster {
	return &slowCluster{Cluster: c, gates: map[string]chan struct{}{}, busy: map[string]int{}, began: map[string]int{}}
}

// hold makes the releases of ref wait until the returned function is called.
func (c *slowCluster) hold(ref vdi.MemberRef) (letGo func()) {
	gate := make(chan struct{})
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gates[ref.ID()] = gate
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.gates, ref.ID())
		close(gate)
	})
}

func (c *slowCluster) ReleaseMember(cl vdi.MemberClaim) error {
	id := cl.Member.ID()
	c.mu.Lock()
	c.busy[id]++
	c.began[id]++
	if c.busy[id] > 1 {
		c.doubled = id
	}
	c.most = max(c.most, c.runningLocked())
	gate := c.gates[id]
	c.mu.Unlock()
	if gate != nil {
		<-gate
	}
	time.Sleep(c.takes)
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.busy[id]--
	}()
	return c.Cluster.ReleaseMember(cl)
}

func (c *slowCluster) runningLocked() (n int) {
	for _, b := range c.busy {
		n += b
	}
	return n
}

func (c *slowCluster) running() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runningLocked()
}

func (c *slowCluster) begun(ref vdi.MemberRef) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.began[ref.ID()]
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(soon); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("this did not happen within %s: %s", soon, what)
		}
	}
}

func runBroker(t *testing.T, b *vdi.Broker, onError func(error)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Run(ctx, time.Millisecond, onError)
	}()
	return func() { cancel(); <-done }
}

// desk-1 takes long to stop. Its person left, and so did the one of desk-3;
// the one of desk-2 works on.
func TestRelease_SlowOneHoldsUpNobody(t *testing.T) {
	clk := &clock{now: t0}
	c := newSlowCluster(vditest.New(clk.Now))
	c.AddPool(vmPool, vdi.PoolModePersistent, 3)
	b := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, DisconnectGrace: grace})
	carol := vdi.Actor{Identity: "carol@example.com"}
	mustClaim(t, b, alice, vmPool)
	mustClaim(t, b, bob, vmPool)
	mustClaim(t, b, carol, vmPool)
	desk3 := vdi.MemberRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "desk-3"}
	b.ConsoleOpened("vdi", "desk-1")()
	b.ConsoleOpened("vdi", "desk-2")
	b.ConsoleOpened("vdi", "desk-3")()
	letGo := c.hold(desk1)
	clk.Advance(40 * time.Minute) // more than the half of a Lease

	stop := runBroker(t, b, nil)
	defer stop()
	defer letGo()
	eventually(t, "desk-1 is being released", func() bool { return c.begun(desk1) == 1 })
	eventually(t, "the claim on desk-2 is renewed", func() bool {
		cl, _ := c.Claim(desk2)
		return cl.RenewedAt.Equal(clk.Now())
	})
	eventually(t, "desk-3 is released", func() bool { return c.Holder(desk3) == "" })
	if c.Holder(desk1) != alice.Identity {
		t.Fatal("desk-1 was free before its release ended")
	}
	letGo()
	eventually(t, "desk-1 is released", func() bool { return c.Holder(desk1) == "" })
}

func member(n int) vdi.MemberRef {
	return vdi.MemberRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: fmt.Sprintf("desk-%d", n)}
}

func person(n int) vdi.Actor { return vdi.Actor{Identity: fmt.Sprintf("user%d@example.com", n)} }

// slowEnv has a pool of size desktops that all have a person.
func slowEnv(t *testing.T, size, maxJobs int) (*clock, *slowCluster, *vdi.Broker) {
	t.Helper()
	clk := &clock{now: t0}
	c := newSlowCluster(vditest.New(clk.Now))
	c.AddPool(vmPool, vdi.PoolModePersistent, size)
	b := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, DisconnectGrace: grace, MaxJobs: maxJobs})
	for i := 1; i <= size; i++ {
		mustClaim(t, b, person(i), vmPool)
	}
	return clk, c, b
}

func TestRelease_LimitOfJobs(t *testing.T) {
	for _, tc := range []struct{ configured, limit int }{{0, vdi.DefaultMaxJobs}, {2, 2}} {
		size := tc.limit + 3
		clk, c, b := slowEnv(t, size, tc.configured)
		var gates []func()
		for i := 1; i <= size; i++ {
			b.ConsoleOpened("vdi", member(i).Name)()
			gates = append(gates, c.hold(member(i)))
		}
		clk.Advance(40 * time.Minute)
		stop := runBroker(t, b, func(err error) { t.Error(err) })
		eventually(t, "the limit is reached", func() bool { return c.running() == tc.limit })
		// The claims that wait for their turn are renewed.
		eventually(t, "all claims are renewed", func() bool {
			for i := 1; i <= size; i++ {
				if cl, _ := c.Claim(member(i)); !cl.RenewedAt.Equal(clk.Now()) {
					return false
				}
			}
			return true
		})
		// A person's release counts too.
		asked := make(chan error, 1)
		run, err := b.BeginRelease(person(size), member(size))
		if err != nil {
			t.Fatal(err)
		}
		go func() { asked <- run() }()
		for _, letGo := range gates {
			letGo()
		}
		if err := <-asked; err != nil {
			t.Error(err)
		}
		eventually(t, "all are released", func() bool {
			claims, _ := c.Claims("vdi")
			return len(claims) == 0
		})
		stop()
		if c.most != tc.limit || c.doubled != "" {
			t.Errorf("%d releases at the same time, want %d; two for %q", c.most, tc.limit, c.doubled)
		}
	}
}

// A person asks for the release of a desktop that the broker is releasing.
func TestRelease_AskedForWhileItRuns(t *testing.T) {
	clk, c, b := slowEnv(t, 1, 0)
	b.ConsoleOpened("vdi", "desk-1")()
	letGo := c.hold(desk1)
	defer letGo()
	clk.Advance(grace)
	defer runBroker(t, b, nil)()
	defer letGo()
	eventually(t, "the reclaim runs", func() bool { return c.begun(desk1) == 1 })

	asked := make(chan error, 2)
	for range 2 {
		run, err := b.BeginRelease(person(1), desk1)
		if err != nil {
			t.Fatal(err)
		}
		go func() { asked <- run() }()
	}
	// Until it is done, nobody gets the desktop that is about to go.
	if _, err := b.Claim(person(1), vmPool); !errors.Is(err, vdi.ErrReleasing) {
		t.Errorf("claim during the release: %v", err)
	}
	if _, err := b.Start(person(1), desk1); !errors.Is(err, vdi.ErrReleasing) {
		t.Errorf("start during the release: %v", err)
	}
	letGo()
	for range 2 {
		if err := <-asked; err != nil {
			t.Error(err)
		}
	}
	if err := release(t, b, person(1), desk1); !errors.Is(err, vdi.ErrNotFound) {
		t.Errorf("release of a desktop that is free: %v", err)
	}
	if c.begun(desk1) != 1 {
		t.Fatalf("%d releases of one claim", c.begun(desk1))
	}
	if _, err := b.Claim(person(1), vmPool); err != nil {
		t.Fatalf("claim after the release: %v", err)
	}
}

// A reclaim waits for its turn, and the person comes back in that time.
func TestRelease_ReconnectWhileItWaits(t *testing.T) {
	clk, c, b := slowEnv(t, 2, 1)
	b.ConsoleOpened("vdi", "desk-1")()
	b.ConsoleOpened("vdi", "desk-2")()
	letGo := c.hold(desk1)
	defer letGo()
	other := c.hold(desk2)
	defer other()
	clk.Advance(grace)
	stop := runBroker(t, b, func(err error) { t.Error(err) })
	eventually(t, "one runs", func() bool { return c.running() == 1 })
	waits, waiting := desk2, "desk-2"
	if c.begun(desk2) == 1 {
		waits, waiting = desk1, "desk-1"
	}
	b.ConsoleOpened("vdi", waiting)
	letGo()
	other()
	eventually(t, "the first is released", func() bool { return c.running() == 0 && c.Holder(desk1)+c.Holder(desk2) == c.Holder(waits) })
	eventually(t, "the reconnect is recorded", func() bool {
		cl, _ := c.Claim(waits)
		return cl.Session.DisconnectedAt.IsZero()
	})
	stop()
	if c.begun(waits) != 0 || c.Holder(waits) == "" {
		t.Fatalf("%s was taken away from a person who is back", waiting)
	}
}

func TestRelease_FailedOneGivesTheDesktopBack(t *testing.T) {
	_, c, b := slowEnv(t, 1, 0)
	c.FailReleases(desk1, 1)
	if err := release(t, b, person(1), desk1); err == nil {
		t.Fatal("the failure got lost")
	}
	if cl, _ := c.Claim(desk1); cl.Holder != person(1).Identity || cl.Release.Asked() {
		t.Fatalf("claim = %+v", cl)
	}
	if err := b.Reconcile(); err != nil || c.Holder(desk1) == "" {
		t.Fatalf("the broker went on with a release that failed: %v", err)
	}
	if _, err := b.Start(person(1), desk1); err != nil {
		t.Fatal(err)
	}
	if err := release(t, b, person(1), desk1); err != nil {
		t.Fatal(err)
	}
}

// The process dies while it releases a desktop. The next one waits until no
// release can still run, and then takes it up.
func TestRelease_TakenUpAfterARestart(t *testing.T) {
	clk, c, dead := slowEnv(t, 1, 0)
	letGo := c.hold(desk1)
	run, err := dead.BeginRelease(person(1), desk1)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error)
	go func() { ended <- run() }()
	eventually(t, "the release runs", func() bool { return c.begun(desk1) == 1 })
	before, _ := c.Claim(desk1)

	var events []vdi.AuditEvent
	next := vdi.NewBroker(c.Cluster, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, Audit: func(e vdi.AuditEvent) { events = append(events, e) }})
	if _, err := next.BeginRelease(person(1), desk1); !errors.Is(err, vdi.ErrReleasing) {
		t.Errorf("a second process releases it too: %v", err)
	}
	clk.Advance(before.Release.Until.Sub(clk.Now()) - time.Second)
	if err := next.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if now, _ := c.Claim(desk1); now.Version != before.Version {
		t.Fatal("a second process touched the claim of a release that may still run")
	}
	clk.Advance(time.Second)
	if err := next.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if c.Holder(desk1) != "" || c.Running(desk1) {
		t.Fatal("the release was not taken up")
	}
	if len(events) != 1 || events[0].Reason != vdi.ReclaimUnfinished || events[0].Holder != person(1).Identity {
		t.Fatalf("audit = %+v", events)
	}
	letGo()
	if err := <-ended; err == nil {
		t.Error("the first process released the claim a second time")
	}
}

// When Run ends, the running release ends too, and the one that waits is there
// for the next broker, which need not wait for it.
func TestRelease_Shutdown(t *testing.T) {
	_, c, b := slowEnv(t, 2, 1)
	letGo := c.hold(desk1)
	defer letGo()
	stop := runBroker(t, b, nil)
	results := make(chan error, 2)
	go func() { results <- release(t, b, person(1), desk1) }()
	eventually(t, "the first runs", func() bool { return c.begun(desk1) == 1 })
	go func() { results <- release(t, b, person(2), desk2) }()
	eventually(t, "the second waits", func() bool { cl, _ := c.Claim(desk2); return cl.Release.Asked() })
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	if err := <-results; err == nil {
		t.Fatal("the release that waited says that it is done")
	}
	select {
	case <-stopped:
		t.Fatal("Run ended before the running release")
	default:
	}
	letGo()
	<-stopped
	if err := <-results; err != nil || c.Holder(desk1) != "" {
		t.Fatalf("the running release: %v", err)
	}
	if c.begun(desk2) != 0 || c.Holder(desk2) == "" {
		t.Fatal("a release began after the end")
	}
	next := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: func() time.Time { return t0 }})
	if err := next.Reconcile(); err != nil || c.Holder(desk2) != "" {
		t.Fatalf("the next broker did not take it up: %v", err)
	}
}

func TestRelease_CTReleaseThatStoppedIsTakenUp(t *testing.T) {
	env := newSessionEnv(t, 0)
	ref := vdi.MemberRef{Kind: vdi.PoolKindCT, Namespace: "vdi", Name: "lab-1"}
	env.cluster.SetClaim(vdi.MemberClaim{Member: ref, Pool: "lab", Holder: vdi.CTReconcilerHolder, AcquiredAt: t0, RenewedAt: t0, Duration: 10 * time.Minute})
	env.clk.Advance(10 * time.Minute)
	env.reconcile(t)
	if env.cluster.Holder(ref) == "" {
		t.Fatal("the broker took a member that may still be worked on")
	}
	env.clk.Advance(time.Second)
	env.reconcile(t)
	if _, _, recreates := env.cluster.Counts(ref); env.cluster.Holder(ref) != "" || recreates != 1 {
		t.Fatalf("holder %q, made again %d times", env.cluster.Holder(ref), recreates)
	}
	if r := env.reclaims(); len(r) != 1 || r[0].Reason != vdi.ReclaimUnfinished {
		t.Fatalf("audit = %+v", r)
	}
}

// process is the way of one broker to the cluster. After die, its calls never
// come back.
type process struct {
	*slowCluster
	calls sync.RWMutex
	dead  bool
}

// die returns when no call of the process is under way.
func (p *process) die() {
	p.calls.Lock()
	defer p.calls.Unlock()
	p.dead = true
}

func (p *process) call() (end func()) {
	p.calls.RLock()
	if p.dead {
		p.calls.RUnlock()
		select {}
	}
	return p.calls.RUnlock
}

func (p *process) Claims(namespace string) ([]vdi.MemberClaim, error) {
	defer p.call()()
	return p.slowCluster.Claims(namespace)
}

func (p *process) GetClaim(ref vdi.MemberRef) (vdi.MemberClaim, bool, error) {
	defer p.call()()
	return p.slowCluster.GetClaim(ref)
}

func (p *process) UpdateClaim(c vdi.MemberClaim) (bool, error) {
	defer p.call()()
	return p.slowCluster.UpdateClaim(c)
}

func (p *process) ReleaseMember(c vdi.MemberClaim) error {
	defer p.call()()
	return p.slowCluster.ReleaseMember(c)
}

// TestRelease_Random runs two brokers at the same time, with people who come,
// go and ask for releases, releases that fail, and a broker that dies. No
// desktop has two releases at the same time, and at the end no release is
// forgotten. CORRAL_VDI_RANDOM sets the number of seeds.
func TestRelease_Random(t *testing.T) {
	seeds := 60
	if n, err := strconv.Atoi(os.Getenv("CORRAL_VDI_RANDOM")); err == nil {
		seeds = n
	}
	const size, limit = 6, 2
	for seed := range seeds {
		rng := rand.New(rand.NewSource(int64(seed)))
		clk := &clock{now: t0}
		c := newSlowCluster(vditest.New(clk.Now))
		c.takes = time.Duration(rng.Intn(300)) * time.Microsecond
		c.AddPool(vmPool, vdi.PoolModeEphemeral, size)
		start := func() (*process, *vdi.Broker, func()) {
			p := &process{slowCluster: c}
			b := vdi.NewBroker(p, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, DisconnectGrace: grace, MaxJobs: limit})
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); b.Run(ctx, 100*time.Microsecond, nil) }()
			return p, b, func() { cancel(); <-done }
		}
		_, first, stopFirst := start()
		second, secondBroker, _ := start()
		brokers := []*vdi.Broker{first, secondBroker}
		var asked sync.WaitGroup
		for range 40 {
			n, b := 1+rng.Intn(size), brokers[rng.Intn(2)]
			switch rng.Intn(6) {
			case 0, 1:
				if _, err := b.Claim(person(n), vmPool); err != nil && !errors.Is(err, vdi.ErrReleasing) && !errors.Is(err, vdi.ErrPoolExhausted) {
					t.Fatalf("seed %d: %v", seed, err)
				}
			case 2, 3:
				if run, err := b.BeginRelease(admin, member(n)); err == nil {
					if b == first {
						asked.Go(func() { _ = run() })
					} else { // it can die
						go func() { _ = run() }()
					}
				}
			case 4:
				b.ConsoleOpened("vdi", member(n).Name)()
				clk.Advance(time.Minute)
			case 5:
				c.FailReleases(member(n), 1)
			}
			time.Sleep(time.Duration(rng.Intn(100)) * time.Microsecond)
		}
		second.die()
		asked.Wait()
		stopFirst()
		if c.doubled != "" || c.most > 2*limit {
			t.Fatalf("seed %d: two releases of %q, %d at the same time", seed, c.doubled, c.most)
		}
		// A new broker comes after the time of the marks.
		marked := map[vdi.MemberRef]bool{}
		for n := 1; n <= size; n++ {
			c.FailReleases(member(n), 0)
			cl, _ := c.Claim(member(n))
			marked[member(n)] = cl.Release.Asked()
		}
		clk.Advance(15 * time.Minute)
		last := vdi.NewBroker(c.Cluster, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now})
		if err := last.Reconcile(); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		for ref, was := range marked {
			if was && c.Holder(ref) != "" {
				t.Fatalf("seed %d: the release of %s is forgotten", seed, ref.ID())
			}
			if cl, _ := c.Claim(ref); cl.Release.Asked() {
				t.Fatalf("seed %d: %s keeps its mark", seed, ref.ID())
			}
		}
	}
}

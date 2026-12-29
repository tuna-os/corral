package vdi_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
	"github.com/tuna-os/corral/pkg/vdi/vditest"
)

// Tests of releases and stops that take long, beside everything else that the broker does
// (#953).

const (
	soon = 10 * time.Second // for something that must happen
)

// slowCluster holds up the releases and stops of some members until the test lets them
// go, and watches that no member has two at the same time.
type slowCluster struct {
	*vditest.Cluster
	mu    sync.Mutex
	gates map[string]chan struct{}
	busy  map[string]int
	most  int            // the most releases at the same time
	began map[string]int // releases
	stops map[string]int
	// onRelease sees each release before it starts.
	onRelease func(vdi.MemberClaim)
	doubled   string // a member that had two at the same time
	takes     time.Duration
}

func newSlowCluster(c *vditest.Cluster) *slowCluster {
	return &slowCluster{Cluster: c, gates: map[string]chan struct{}{}, busy: map[string]int{}, began: map[string]int{}, stops: map[string]int{}}
}

// hold makes the releases and stops of ref wait until the returned function is called.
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
	if c.onRelease != nil {
		c.onRelease(cl)
	}
	return c.slowly(cl, c.began, c.Cluster.ReleaseMember)
}

func (c *slowCluster) StopMember(cl vdi.MemberClaim) error {
	return c.slowly(cl, c.stops, c.Cluster.StopMember)
}

func (c *slowCluster) slowly(cl vdi.MemberClaim, count map[string]int, do func(vdi.MemberClaim) error) error {
	id := cl.Member.ID()
	c.mu.Lock()
	c.busy[id]++
	count[id]++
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
	// The end itself is one step. Right after it, the next person can have the
	// desktop, and give it back.
	c.mu.Lock()
	c.busy[id]--
	c.mu.Unlock()
	return do(cl)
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

func (c *slowCluster) stopping(ref vdi.MemberRef) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stops[ref.ID()]
}

// ended reports that the session of ref is over: a persistent desktop stopped and
// stays with its person, an ephemeral one is free.
func (c *slowCluster) ended(ref vdi.MemberRef, mode string, who vdi.Actor) bool {
	cl, _ := c.Claim(ref)
	if mode == vdi.PoolModeEphemeral {
		return cl.Holder == ""
	}
	return cl.Holder == who.Identity && !c.Running(ref) && !cl.Session.StoppedAt.IsZero() && !cl.Release.Asked()
}

var modes = []string{vdi.PoolModePersistent, vdi.PoolModeEphemeral}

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
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) { slowOneHoldsUpNobody(t, mode) })
	}
}

func slowOneHoldsUpNobody(t *testing.T, mode string) {
	clk := &clock{now: t0}
	c := newSlowCluster(vditest.New(clk.Now))
	c.AddPool(vmPool, mode, 3)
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
	eventually(t, "the session on desk-1 is being ended", func() bool { return c.begun(desk1)+c.stopping(desk1) == 1 })
	eventually(t, "the claim on desk-2 is renewed", func() bool {
		cl, _ := c.Claim(desk2)
		return cl.RenewedAt.Equal(clk.Now())
	})
	eventually(t, "the session on desk-3 is over", func() bool { return c.ended(desk3, mode, carol) })
	if c.Holder(desk1) != alice.Identity || !c.Running(desk1) {
		t.Fatal("desk-1 was free or stopped before that ended")
	}
	letGo()
	eventually(t, "the session on desk-1 is over", func() bool { return c.ended(desk1, mode, alice) })
}

func member(n int) vdi.MemberRef {
	return vdi.MemberRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: fmt.Sprintf("desk-%d", n)}
}

func person(n int) vdi.Actor { return vdi.Actor{Identity: fmt.Sprintf("user%d@example.com", n)} }

// slowEnv has a pool of size desktops that all have a person.
func slowEnv(t *testing.T, mode string, size, maxJobs int) (*clock, *slowCluster, *vdi.Broker) {
	t.Helper()
	clk := &clock{now: t0}
	c := newSlowCluster(vditest.New(clk.Now))
	c.AddPool(vmPool, mode, size)
	b := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, DisconnectGrace: grace, MaxJobs: maxJobs})
	for i := 1; i <= size; i++ {
		mustClaim(t, b, person(i), vmPool)
	}
	return clk, c, b
}

func TestRelease_LimitOfJobs(t *testing.T) {
	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) { limitOfJobs(t, mode) })
	}
}

func limitOfJobs(t *testing.T, mode string) {
	for _, tc := range []struct{ configured, limit int }{{0, vdi.DefaultMaxJobs}, {2, 2}} {
		size := tc.limit + 3
		clk, c, b := slowEnv(t, mode, size, tc.configured)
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
		// A release that somebody asks for counts too.
		asked := make(chan error, 1)
		run, err := b.BeginWipe(admin, member(size))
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
		eventually(t, "all sessions are over", func() bool {
			for i := 1; i < size; i++ {
				if !c.ended(member(i), mode, person(i)) {
					return false
				}
			}
			return c.Holder(member(size)) == ""
		})
		stop()
		if c.most != tc.limit || c.doubled != "" {
			t.Errorf("%d releases at the same time, want %d; two for %q", c.most, tc.limit, c.doubled)
		}
	}
}

// A person asks for the release of a desktop that the broker is releasing.
func TestRelease_AskedForWhileItRuns(t *testing.T) {
	clk, c, b := slowEnv(t, vdi.PoolModeEphemeral, 1, 0)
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
	clk, c, b := slowEnv(t, vdi.PoolModeEphemeral, 2, 1)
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
	_, c, b := slowEnv(t, vdi.PoolModePersistent, 1, 0)
	c.FailReleases(desk1, 1)
	if err := release(t, b, admin, desk1); err == nil {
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
	if err := release(t, b, admin, desk1); err != nil {
		t.Fatal(err)
	}
}

// The process dies while it releases a desktop. The next one waits until no
// release can still run, and then takes it up.
func TestRelease_TakenUpAfterARestart(t *testing.T) {
	clk, c, dead := slowEnv(t, vdi.PoolModePersistent, 1, 0)
	letGo := c.hold(desk1)
	run, err := dead.BeginWipe(admin, desk1)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error)
	go func() { ended <- run() }()
	eventually(t, "the release runs", func() bool { return c.begun(desk1) == 1 })
	before, _ := c.Claim(desk1)

	var events []vdi.AuditEvent
	next := vdi.NewBroker(c.Cluster, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, Audit: func(e vdi.AuditEvent) { events = append(events, e) }})
	if _, err := next.BeginWipe(admin, desk1); !errors.Is(err, vdi.ErrReleasing) {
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
	if _, _, wipes := c.Counts(desk1); c.Holder(desk1) != "" || c.Running(desk1) || wipes != 1 {
		t.Fatal("the release was not taken up with its wipe")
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
	_, c, b := slowEnv(t, vdi.PoolModeEphemeral, 2, 1)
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

func (p *process) StopMember(c vdi.MemberClaim) error {
	defer p.call()()
	return p.slowCluster.StopMember(c)
}

// keepPool is the persistent pool of TestRelease_Random, beside an ephemeral one.
var keepPool = vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "keep"}

// asks notes which claims somebody asked to release. No other claim on a
// persistent desktop may end.
type asks struct {
	*vditest.Cluster
	mu     sync.Mutex
	asked  map[string]bool
	stolen []string
}

func session(c vdi.MemberClaim) string { return c.Member.ID() + " " + c.SessionID() }

func (a *asks) ask(ref vdi.MemberRef) {
	if c, held := a.Claim(ref); held {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.asked[session(c)] = true
	}
}

func (a *asks) wasAsked(c vdi.MemberClaim) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked[session(c)]
}

// released sees each release before it starts.
func (a *asks) released(c vdi.MemberClaim) {
	if c.Pool == keepPool.Name && !a.wasAsked(c) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.stolen = append(a.stolen, session(c))
	}
}

// TestRelease_Random runs two brokers at the same time, with people who come,
// go and ask for releases, stops and releases that fail, and a broker that dies.
// No desktop has two of them at the same time, and at the end none is forgotten.
// A claim on a persistent desktop only ends if its holder or an admin asked for
// it. CORRAL_VDI_RANDOM sets the number of seeds.
func TestRelease_Random(t *testing.T) {
	seeds := 60
	if n, err := strconv.Atoi(os.Getenv("CORRAL_VDI_RANDOM")); err == nil {
		seeds = n
	}
	stops, takenUp := 0, 0
	for seed := range seeds {
		s, u := randomBrokers(t, seed)
		stops, takenUp = stops+s, takenUp+u
	}
	t.Logf("%d stops, %d of them taken up", stops, takenUp)
	if seeds >= 60 && (stops < seeds || takenUp == 0) {
		t.Errorf("only %d stops, and %d of them taken up", stops, takenUp)
	}
}

func randomBrokers(t *testing.T, seed int) (stops, takenUp int) {
	const size, limit = 4, 2 // of each pool
	rng := rand.New(rand.NewSource(int64(seed)))
	clk := &clock{now: t0}
	c := newSlowCluster(vditest.New(clk.Now))
	c.takes = time.Duration(rng.Intn(300)) * time.Microsecond
	c.AddPool(vmPool, vdi.PoolModeEphemeral, size)
	c.AddPool(keepPool, vdi.PoolModePersistent, size)
	a := &asks{Cluster: c.Cluster, asked: map[string]bool{}}
	c.onRelease = a.released
	pools := []vdi.PoolRef{vmPool, keepPool}
	var members []vdi.MemberRef
	for _, p := range pools {
		for n := 1; n <= size; n++ {
			members = append(members, vdi.MemberRef{Kind: p.Kind, Namespace: p.Namespace, Name: fmt.Sprintf("%s-%d", p.Name, n)})
		}
	}
	start := func() (*process, *vdi.Broker, func()) {
		p := &process{slowCluster: c}
		b := vdi.NewBroker(p, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now, DisconnectGrace: grace, MaxSession: 3 * time.Hour, MaxJobs: limit})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); b.Run(ctx, 100*time.Microsecond, nil) }()
		return p, b, func() { cancel(); <-done }
	}
	_, first, stopFirst := start()
	second, secondBroker, _ := start()
	brokers := []*vdi.Broker{first, secondBroker}
	busy := func(err error) bool { return errors.Is(err, vdi.ErrReleasing) || errors.Is(err, vdi.ErrStopping) }
	// pass lets time go by, less than the time of a mark. Real work ends long
	// before that, so it waits for the work of the step before.
	pass := func(d time.Duration) {
		eventually(t, "the work of the last step ends", func() bool {
			return !slices.ContainsFunc(members, func(ref vdi.MemberRef) bool {
				cl, _ := c.Claim(ref)
				return cl.Release.Until.After(clk.Now())
			})
		})
		clk.Advance(d)
	}
	var asked sync.WaitGroup
	for range 60 {
		who, ref, b := person(1+rng.Intn(size)), members[rng.Intn(len(members))], brokers[rng.Intn(2)]
		switch rng.Intn(7) {
		case 0, 1:
			if _, err := b.Claim(who, pools[rng.Intn(2)]); err != nil && !busy(err) && !errors.Is(err, vdi.ErrPoolExhausted) {
				t.Fatalf("seed %d: %v", seed, err)
			}
		case 2:
			a.ask(ref)
			if run, err := b.BeginWipe(admin, ref); err == nil {
				if b == first {
					asked.Go(func() { _ = run() })
				} else { // it can die
					go func() { _ = run() }()
				}
			}
		case 3:
			if _, err := b.Start(admin, ref); err != nil && !busy(err) && !errors.Is(err, vdi.ErrNotFound) {
				t.Fatalf("seed %d: %v", seed, err)
			}
		case 4, 5:
			b.ConsoleOpened("vdi", ref.Name)()
			pass(time.Duration(rng.Intn(10)) * time.Minute)
		case 6:
			c.FailReleases(ref, 1)
		}
		time.Sleep(time.Duration(rng.Intn(100)) * time.Microsecond)
	}
	// It dies with work under way: everybody on a persistent desktop leaves.
	for n := 1; n <= size; n++ {
		ref := vdi.MemberRef{Kind: keepPool.Kind, Namespace: "vdi", Name: fmt.Sprintf("keep-%d", n)}
		for _, b := range brokers {
			b.ConsoleOpened("vdi", ref.Name)()
		}
	}
	pass(grace / 2)
	pass(grace / 2)
	time.Sleep(time.Duration(rng.Intn(600)) * time.Microsecond)
	second.die()
	asked.Wait()
	stopFirst()
	if c.doubled != "" || c.most > 2*limit {
		t.Fatalf("seed %d: two at the same time for %q, %d in all", seed, c.doubled, c.most)
	}
	// A new broker comes after the time of the marks.
	left := map[vdi.MemberRef]vdi.MemberClaim{}
	for _, ref := range members {
		c.FailReleases(ref, 0)
		left[ref], _ = c.Claim(ref)
	}
	clk.Advance(15 * time.Minute)
	last := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now})
	if err := last.Reconcile(); err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	for ref, was := range left {
		now, held := c.Claim(ref)
		switch {
		case now.Release.Asked():
			t.Fatalf("seed %d: %s keeps its mark", seed, ref.ID())
		case was.Release.Action == vdi.ActionRelease && held:
			t.Fatalf("seed %d: the release of %s is forgotten", seed, ref.ID())
		case was.Release.Action == vdi.ActionStop:
			takenUp++
			if !held || now.Holder != was.Holder || c.Running(ref) || now.Session.StoppedAt.IsZero() {
				t.Fatalf("seed %d: the stop of %s became %+v", seed, ref.ID(), now)
			}
		}
	}
	if len(a.stolen) > 0 {
		t.Fatalf("seed %d: nobody asked for the release of %q", seed, a.stolen)
	}
	for _, n := range c.stops {
		stops += n
	}
	return stops, takenUp
}

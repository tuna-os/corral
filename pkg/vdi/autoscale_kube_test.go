package vdi

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The tests here run in a bubble of testing/synctest: the time is not real, and
// goes on when everybody waits. So they do not depend on how busy the machine is.

// simNet is a simKube whose answers take their time, so that the commands of
// several brokers and people mix. The seed decides how.
type simNet struct {
	*simKube
	slow time.Duration
}

func (n simNet) wait() {
	n.mu.Lock()
	d := time.Duration(n.rng.Int63n(int64(n.slow))) + 1
	n.mu.Unlock()
	time.Sleep(d)
}

func (n simNet) Run(name string, args ...string) ([]byte, error) {
	return n.RunStdin("", name, args...)
}

func (n simNet) RunStdin(stdin, name string, args ...string) ([]byte, error) {
	n.wait()
	return n.simKube.RunStdin(stdin, name, args...)
}

// scalingPool is a pool that scales, on a simulated cluster.
func scalingPool(t *testing.T, seed int64, opts CreateOpts, rule ScaleRule, slow time.Duration) *simKube {
	t.Helper()
	s := newSim(t, seed)
	s.addVM("golden", nil, nil)
	opts.Name, opts.Namespace, opts.From = "desk", simNS, "golden"
	if _, err := CreatePool(opts); err != nil {
		t.Fatal(err)
	}
	setRule(t, rule)
	net := simNet{s, slow}
	SetRunner(net)
	lockMember = func(ns, member string) (func(), error) { // no other process, so it only waits
		key := ns + "/" + member
		for range 5000 {
			s.mu.Lock()
			free := !s.locks[key]
			if free {
				s.locks[key] = true
			}
			s.mu.Unlock()
			if free {
				return func() { s.mu.Lock(); delete(s.locks, key); s.mu.Unlock() }, nil
			}
			net.wait()
		}
		return nil, errMemberBusy
	}
	return s
}

func setRule(t *testing.T, r ScaleRule) {
	t.Helper()
	if _, err := SetScaling(simNS, "desk", ScaleChange{Min: &r.Min, Max: &r.Max, Ready: &r.Ready}); err != nil {
		t.Fatal(err)
	}
}

// look reads the cluster while brokers change it.
func (s *simKube) look(read func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	read()
}

// has is wantMembers while brokers run.
func (s *simKube) has(want string) {
	s.t.Helper()
	s.look(func() { s.wantMembers(want) })
}

// runBroker is `corral web`. stop returns when it is gone.
func runBroker() (b *Broker, stop func()) { return runBrokerEach(30 * time.Second) }

func runBrokerEach(interval time.Duration) (b *Broker, stop func()) {
	b = NewBroker(KubeCluster(), BrokerConfig{Namespaces: []string{simNS}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); b.Run(ctx, interval, nil) }()
	return b, func() { cancel(); <-done }
}

func (s *simKube) scaling() ScaleReport {
	s.t.Helper()
	c, err := SettingsOf(simNS, "desk")
	if err != nil {
		s.t.Fatal(err)
	}
	if c.Status == nil || c.Status.Scaling == nil {
		return ScaleReport{}
	}
	return *c.Status.Scaling
}

// tail is how many commands a failure shows.
var tail = func() int {
	if n, err := strconv.Atoi(os.Getenv("CORRAL_VDI_TAIL")); err == nil {
		return n
	}
	return 60
}()

func (s *simKube) fatalf(format string, args ...any) {
	s.t.Helper()
	s.t.Fatalf(format+"\n%s", append(args, strings.Join(s.log[max(0, len(s.log)-tail):], "\n"))...)
}

func TestScaling_GrowsAtOnceAndShrinksLate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := scalingPool(t, 1, CreateOpts{Size: 1, Ephemeral: true}, ScaleRule{Min: 2, Max: 4, Ready: 1}, time.Second)
		b, stop := runBroker()
		defer stop()
		time.Sleep(time.Minute)
		s.has("desk-1 desk-2") // the minimum
		s.look(func() {
			if len(s.vmis) != 0 {
				t.Error("a new desktop runs")
			}
		})
		alice, err := b.Claim(Actor{Identity: "alice"}, deskPool)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Claim(Actor{Identity: "bob"}, deskPool); err != nil {
			t.Fatal(err)
		}
		time.Sleep(29 * time.Second) // before the next tick
		s.has("desk-1 desk-2 desk-3")
		s.look(func() {
			if s.madeFrom("desk-3") != "golden" {
				t.Errorf("desk-3 is made from %q", s.madeFrom("desk-3"))
			}
		})
		release, err := b.BeginRelease(Actor{Identity: "alice"}, MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: alice.Member})
		if err != nil {
			t.Fatal(err)
		}
		if err := release(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(shrinkAfter - time.Minute)
		s.has("desk-1 desk-2 desk-3")
		time.Sleep(3 * time.Minute)
		s.look(func() {
			if got := s.members(); len(got) != 2 || s.holder("desk-2") != "bob" && s.holder("desk-1") != "bob" {
				s.fatalf("members = %v", got)
			}
		})
	})
}

// A persistent pool keeps the desktops that somebody had.
func TestScaling_PersistentPoolKeepsFiles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := scalingPool(t, 1, CreateOpts{Size: 4}, ScaleRule{Min: 1, Max: 6, Ready: 0}, time.Second)
		b, stop := runBroker()
		defer stop()
		time.Sleep(time.Second)
		d, err := b.Claim(Actor{Identity: "alice"}, deskPool)
		if err != nil {
			t.Fatal(err)
		}
		if err := Release(simNS, d.Member, "alice"); err != nil {
			t.Fatal(err)
		}
		d2, err := Claim(simNS, "desk", "bob")
		if err != nil || d2 != d.Member {
			t.Fatal(d2, err)
		}
		if _, err := Claim(simNS, "desk", "carol"); err != nil {
			t.Fatal(err)
		}
		if err := Release(simNS, d.Member, "bob"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		s.has("desk-1 desk-2") // carol's, and the one with the files of bob
		done, err := TrimPool(simNS, "desk")
		if err != nil || strings.Join(done.Deleted, " ") != d.Member || done.Size != 1 {
			t.Fatalf("trim = %+v, %v", done, err)
		}
		time.Sleep(time.Hour)
		s.has("desk-2")
	})
}

func TestScaling_TwoPeopleWaitAndGetTwoDesktops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		scalingPool(t, 1, CreateOpts{Size: 1}, ScaleRule{Min: 1, Max: 3, Ready: 0}, time.Second)
		b, stop := runBroker()
		defer stop()
		time.Sleep(10 * time.Second)
		if _, err := b.Claim(Actor{Identity: "alice"}, deskPool); err != nil {
			t.Fatal(err)
		}
		var people sync.WaitGroup
		var mu sync.Mutex
		got := map[string]bool{}
		for _, who := range []string{"bob", "carol"} {
			people.Go(func() {
				for n := range 100 {
					d, err := b.Claim(Actor{Identity: who}, deskPool)
					var making *MakingError
					switch {
					case err == nil:
						mu.Lock()
						got[d.Member] = true
						mu.Unlock()
						return
					case !errors.As(err, &making):
						t.Errorf("%s at try %d: %v", who, n, err)
						return
					}
					time.Sleep(MakingRetry)
				}
				t.Errorf("%s waits for ever", who)
			})
		}
		people.Wait()
		if len(got) != 2 {
			t.Errorf("two people got %v", got)
		}
		// Now the pool is full, and nobody is told to wait.
		if _, err := b.Claim(Actor{Identity: "dave"}, deskPool); !errors.Is(err, ErrPoolExhausted) || !strings.Contains(err.Error(), "full") {
			t.Errorf("claim of a full pool = %v", err)
		}
	})
}

// Clones that fail are tried again more and more rarely, also after a restart.
func TestScaling_FailedClones(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := scalingPool(t, 1, CreateOpts{Size: 1, Ephemeral: true}, ScaleRule{Min: 3, Max: 4, Ready: 1}, 10*time.Millisecond)
		s.cloneFault = 1
		tries := func(during time.Duration) (n int) {
			s.mu.Lock()
			s.inject = func(_ int, cmd string) simFault {
				if strings.HasPrefix(cmd, "kubectl apply") {
					n++
				}
				return simOK
			}
			s.mu.Unlock()
			time.Sleep(during)
			s.look(func() { s.inject = nil })
			return n
		}
		b, stop := runBroker()
		// At first two at a time, then after 30 s, 1, 2, 4, 8, 16, 30, 30 minutes.
		if n := tries(20 * time.Second); n != 2 {
			t.Errorf("%d clones at first", n)
		}
		if n := tries(15 * time.Minute); n < 4 || n > 5 {
			t.Errorf("%d clones in the first quarter of an hour", n)
		}
		if n := tries(4 * time.Hour); n < 8 || n > 9 {
			t.Errorf("%d clones in 4 hours", n)
		}
		s.has("desk-1")
		s.look(func() {
			if len(s.list("lease", "")) != 0 || len(s.clones) != 0 {
				s.fatalf("a failed clone left something: %v, %d clones", s.list("lease", ""), len(s.clones))
			}
		})
		r := s.scaling()
		if r.Failures < 12 || !strings.Contains(r.Reason, "KubeVirt could not make the clone") || r.NextTry == nil {
			t.Errorf("status = %+v", r)
		}
		pools, err := b.Pools(Actor{Identity: "root", Admin: true})
		if err != nil || pools[0].Scale == nil || !pools[0].Scale.Failing || pools[0].Scale.Reason != r.Reason {
			t.Errorf("pools = %+v, %v", pools, err)
		}
		if open := pools[0].ForActor(Actor{Identity: "alice"}); open.Scale.Reason != "" || !open.Scale.Failing || pools[0].Scale.Reason == "" {
			t.Errorf("for alice = %+v", open.Scale)
		}
		for range 5 { // corral web that crashes again and again
			stop()
			_, stop = runBroker()
			if n := tries(5 * time.Minute); n != 0 {
				t.Errorf("%d clones after a restart", n)
			}
		}
		s.look(func() { s.cloneFault = 0 })
		time.Sleep(scaleRetryMax + time.Minute)
		s.has("desk-1 desk-2 desk-3")
		if r := s.scaling(); r != (ScaleReport{}) {
			t.Errorf("status after it worked = %+v", r)
		}
		stop()
	})
}

func TestScaling_GraphicsCards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSim(t, 1)
		s.devices = simObject{"gpus": []any{simObject{"name": "gpu", "deviceName": "amd.com/gpu"}}}
		s.addVM("golden", nil, nil)
		node := simObject{"metadata": simObject{"name": "node-1"}, "status": simObject{"allocatable": simObject{"amd.com/gpu": "2"}}}
		s.put("nodes", node)
		if _, err := CreatePool(CreateOpts{Name: "desk", Namespace: simNS, From: "golden", Size: 1}); err != nil {
			t.Fatal(err)
		}
		setRule(t, ScaleRule{Min: 1, Max: 4, Ready: 1})
		SetRunner(simNet{s, time.Second})
		b, stop := runBroker()
		defer stop()
		time.Sleep(10 * time.Second)
		for _, who := range []string{"alice", "bob"} {
			if _, err := b.Claim(Actor{Identity: who}, deskPool); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Minute)
		}
		s.has("desk-1 desk-2")
		if r := s.scaling(); !strings.Contains(r.Reason, "insufficient device capacity") || r.Failures != 0 {
			t.Errorf("status = %+v", r)
		}
		if _, err := b.Claim(Actor{Identity: "carol"}, deskPool); !errors.Is(err, ErrPoolExhausted) {
			t.Errorf("claim without a card = %v", err)
		}
		s.mu.Lock()
		node["status"] = simObject{"allocatable": simObject{"amd.com/gpu": "3"}}
		s.mu.Unlock()
		time.Sleep(3 * time.Minute)
		s.has("desk-1 desk-2 desk-3")
	})
}

// Settings that nobody can read, or that are gone: nothing is made or deleted.
func TestScaling_WithoutReadableSettings(t *testing.T) {
	for name, breakIt := range map[string]func(*simKube){
		"newer":   func(s *simKube) { s.setData("spec", strings.Replace(s.spec(), `"max"`, `"most":9,"max"`, 1)) },
		"missing": func(s *simKube) { delete(s.objects, "configmap/corral-vdi-pool-desk") },
		"no max":  func(s *simKube) { s.setData("spec", strings.Replace(s.spec(), `"max":5`, `"max":0`, 1)) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := scalingPool(t, 1, CreateOpts{Size: 3, Ephemeral: true}, ScaleRule{Min: 1, Max: 5, Ready: 3}, 10*time.Millisecond)
				b, stop := runBroker()
				defer stop()
				time.Sleep(time.Minute)
				s.mu.Lock()
				breakIt(s)
				s.mu.Unlock()
				for _, who := range []string{"a", "b", "c"} {
					if _, err := Claim(simNS, "desk", who); err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(time.Hour)
				s.has("desk-1 desk-2 desk-3")
				if _, err := b.Claim(Actor{Identity: "d"}, deskPool); !errors.Is(err, ErrPoolNotFound) { // see access.go
					t.Errorf("claim = %v", err)
				}
				if _, err := b.Claim(Actor{Identity: "root", Admin: true}, deskPool); !errors.Is(err, ErrPoolExhausted) {
					t.Errorf("claim = %v", err)
				}
			})
		})
	}
}

// A pool without a rule costs one command for the whole namespace in each pass.
func TestScaling_LeavesOtherPoolsAlone(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 2})
	for _, who := range []string{"alice", "bob"} {
		if _, err := Claim(simNS, "desk", who); err != nil {
			t.Fatal(err)
		}
	}
	b := simBroker(0)
	from := len(s.log)
	if err := b.Reconcile(); err != nil {
		t.Fatal(err)
	}
	pass := s.log[from:]
	if _, err := b.Claim(Actor{Identity: "carol"}, deskPool); err == nil || errors.As(err, new(*MakingError)) {
		t.Errorf("claim = %v", err)
	}
	reads := 0
	for _, cmd := range pass {
		if strings.Contains(cmd, "configmap") {
			reads++
		}
	}
	if reads != 1 {
		t.Errorf("%d commands about settings:\n%s", reads, strings.Join(pass, "\n"))
	}
	if pools, err := b.Pools(Actor{Identity: "root", Admin: true}); err != nil || pools[0].Scale != nil {
		t.Errorf("pools = %+v, %v", pools, err)
	}
}

func TestSetScaling(t *testing.T) {
	n := func(i int) *int { return &i }
	s := settingsPool(t, CreateOpts{Size: 2})
	if _, err := SetScaling(simNS, "desk", ScaleChange{Min: n(1)}); !errors.Is(err, errNoMax) {
		t.Errorf("without a maximum = %v", err)
	}
	for _, c := range []ScaleChange{{Max: n(3), Min: n(4)}, {Max: n(3), Min: n(0)}, {Max: n(3), Ready: n(4)}, {Max: n(3), Ready: n(-1)}, {Max: n(3), From: "nothing"}} {
		if _, err := SetScaling(simNS, "desk", c); err == nil {
			t.Errorf("%+v is accepted", c)
		}
	}
	if strings.Contains(s.spec(), "scale") {
		t.Fatalf("a refused rule is written: %s", s.spec())
	}
	if rule, err := SetScaling(simNS, "desk", ScaleChange{Max: n(4)}); err != nil || rule != (ScaleRule{Min: 1, Max: 4, Ready: 1}) {
		t.Fatalf("rule = %v, %v", rule, err)
	}
	if rule, err := SetScaling(simNS, "desk", ScaleChange{Ready: n(2)}); err != nil || rule != (ScaleRule{Min: 1, Max: 4, Ready: 2}) {
		t.Fatalf("rule = %v, %v", rule, err)
	}
	// A size does not end the scaling by the way.
	if _, err := ScalePool(simNS, "desk", ScaleOpts{Size: 9}); !errors.Is(err, ErrPoolScales) {
		t.Errorf("scale --size of a pool that scales = %v", err)
	}
	s.has("desk-1 desk-2")
	if err := FixSize(simNS, "desk"); err != nil || strings.Contains(s.spec(), "scale") {
		t.Fatalf("fix = %v, spec %s", err, s.spec())
	}
	if _, err := TrimPool(simNS, "desk"); !errors.Is(err, errNotScaling) {
		t.Errorf("trim of a fixed pool = %v", err)
	}
	scaleTo(t, s, ScaleOpts{Size: 3})

	// The template of an old persistent pool is not known.
	s = newSim(t, 1)
	s.addPool("desk", 1, false, "")
	if _, err := SetScaling(simNS, "desk", ScaleChange{Max: n(4)}); !errors.Is(err, ErrNoTemplate) {
		t.Errorf("without a template = %v", err)
	}
	if _, err := SetScaling(simNS, "desk", ScaleChange{Max: n(4), From: "golden"}); err != nil {
		t.Error(err)
	}
	if err := FixSize(simNS, "lab"); !errors.Is(err, ErrPoolNotFound) {
		t.Errorf("fix of no pool = %v", err)
	}
}

// An admin who scales a pool by hand while somebody gives it a rule does not get
// past the maximum.
func TestScaling_RuleComesDuringAScaleByHand(t *testing.T) {
	s := settingsPool(t, CreateOpts{Size: 1})
	set := false
	s.also = func(after string) {
		if !set && strings.Contains(after, "desk-2") && strings.HasPrefix(after, "kubectl label") {
			set = true
			spec := strings.Replace(s.spec(), `"source"`, `"scale":{"min":1,"max":2,"ready":1},"source"`, 1)
			s.setData("spec", spec)
		}
	}
	done, err := ScalePool(simNS, "desk", ScaleOpts{Size: 5})
	if !errors.Is(err, ErrPoolScales) || done.Size != 2 {
		t.Errorf("scale = %+v, %v", done, err)
	}
	if len(s.list("lease", "")) != 0 {
		t.Errorf("reservations stay: %v", s.list("lease", ""))
	}
}

// The broker dies at each command of a grow and of a shrink. The next one finds
// what it left, and ends with the right pool.
func TestScaling_BrokerDiesAtEachStep(t *testing.T) {
	for _, ephemeral := range []bool{true, false} {
		for _, grow := range []bool{true, false} {
			t.Run(fmt.Sprintf("ephemeral=%v/grow=%v", ephemeral, grow), func(t *testing.T) {
				for step := 1; ; step++ {
					hit := false
					synctest.Test(t, func(t *testing.T) { hit = dieAt(t, step, ephemeral, grow) })
					if t.Failed() {
						return
					}
					if !hit {
						if step < 15 {
							t.Errorf("only %d steps", step)
						}
						return
					}
				}
			})
		}
	}
}

func dieAt(t *testing.T, step int, ephemeral, grow bool) (hit bool) {
	size, rule, want := 1, ScaleRule{Min: 2, Max: 2, Ready: 0}, "desk-1 desk-2"
	if !grow {
		size, rule, want = 2, ScaleRule{Min: 1, Max: 2, Ready: 0}, "desk-1"
	}
	s := scalingPool(t, int64(step), CreateOpts{Size: size, Ephemeral: ephemeral}, rule, time.Millisecond)
	s.addVM("desk-9", map[string]string{"app": "database"}, nil) // nobody touches it
	first := simBroker(0)
	if !grow {
		if err := first.Reconcile(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(shrinkAfter)
	}
	n := 0
	s.inject = func(int, string) simFault {
		if n++; n == step {
			hit = true
			s.down = true
			go first.jobs.stop() // so that it does not wait for a clone
		}
		return simOK
	}
	if err := first.Reconcile(); err != nil && !hit {
		t.Fatalf("step %d: %v", step, err)
	}
	s.look(func() { s.inject, s.down = nil, false })
	second := simBroker(0)
	for range 16 {
		if err := second.Reconcile(); err != nil {
			t.Fatalf("step %d: %v", step, err)
		}
		time.Sleep(time.Minute)
	}
	s.has(want)
	if left := s.list("lease", ""); len(left) != 0 {
		s.fatalf("step %d: reservations stay: %v", step, left)
	}
	if s.objects["vm/desk-9"] == nil {
		s.fatalf("step %d: a VM of somebody else is gone", step)
	}
	if grow {
		m := sub(meta(s.objects["vm/desk-2"]), "annotations")
		if ephemeral && m[annoMadeFrom] != "golden" || !ephemeral && m[annoClaimedAt] != neverClaimed {
			t.Errorf("step %d: marks of the new desktop: %v", step, m)
		}
	}
	return hit
}

// A pool update in the middle of a clone: no desktop has the old image after it.
func TestScaling_AndPoolUpdate(t *testing.T) {
	for seed := range int64(20) {
		synctest.Test(t, func(t *testing.T) {
			s := scalingPool(t, seed, CreateOpts{Size: 1, Ephemeral: true}, ScaleRule{Min: 3, Max: 3, Ready: 0}, time.Second)
			s.addVM("golden-2", nil, nil)
			_, stop := runBroker()
			defer stop()
			time.Sleep(time.Duration(seed) * time.Second)
			for range 3 { // a desktop can be reserved by the broker at that moment
				if _, err := UpdatePool(simNS, "desk", "golden-2"); err == nil {
					break
				}
				time.Sleep(time.Minute)
			}
			time.Sleep(5 * time.Minute)
			s.has("desk-1 desk-2 desk-3")
			s.look(func() {
				for _, m := range s.members() {
					if s.madeFrom(m) != "golden-2" {
						s.fatalf("seed %d: %s is made from %q", seed, m, s.madeFrom(m))
					}
				}
			})
		})
	}
}

// TestScaling_Random runs two brokers and an admin on one pool for some hours,
// with people who come, wait and go, commands and clones that fail, and brokers
// that stop and die. After each command:
//
//   - the pool has at most its maximum, with the clones that are under way,
//   - a desktop that goes away is reserved, belongs to nobody, and in a persistent
//     pool nobody ever had it,
//   - enough desktops stay for the minimum and for everybody who has one.
//
// When the faults are over, the pool gets to the size of its rule, and nothing is
// left over. CORRAL_VDI_RANDOM sets the number of seeds.
func TestScaling_Random(t *testing.T) {
	seeds := 5
	if n, err := strconv.Atoi(os.Getenv("CORRAL_VDI_RANDOM")); err == nil {
		seeds = n
	}
	for _, ephemeral := range []bool{true, false} {
		for _, faults := range []bool{false, true} {
			t.Run(fmt.Sprintf("ephemeral=%v/faults=%v", ephemeral, faults), func(t *testing.T) {
				var r scalingRun
				for seed := range seeds {
					synctest.Test(t, func(t *testing.T) { r.run(t, int64(seed), ephemeral, faults) })
					if t.Failed() {
						return
					}
				}
				t.Logf("%d claims, %d of them waited, %d desktops deleted", r.claims, r.waited, r.deleted)
				if r.claims < 5*seeds || r.waited < seeds/5 || r.deleted < seeds/5 {
					t.Errorf("too little happened: %+v", &r)
				}
			})
		}
	}
}

type scalingRun struct {
	mu                      sync.Mutex
	claims, waited, deleted int
}

func (r *scalingRun) count(n *int) { r.mu.Lock(); *n++; r.mu.Unlock() }

// watch checks the promises after each command.
func (r *scalingRun) watch(s *simKube, ephemeral bool, rule *ScaleRule) {
	s.also = func(after string) {
		n := 0
		for key := range s.objects {
			if strings.HasPrefix(key, "vm/desk-") {
				n++
			}
		}
		for _, c := range s.clones {
			if s.objects["vm/"+c.to] == nil {
				n++
			}
		}
		if n > rule.Max {
			s.fatalf("%d desktops, and the maximum is %d, after %q", n, rule.Max, after)
		}
	}
	s.onDelete = func(name string) {
		vm, l := s.objects["vm/"+name], s.objects["lease/"+leaseName(name)]
		if !strings.HasPrefix(name, "desk-") || strings.HasSuffix(name, "-builder") || vm == nil || meta(vm)["deletionTimestamp"] != nil {
			return
		}
		if l == nil {
			s.fatalf("%s is deleted without a reservation", name)
		}
		if sub(meta(l), "labels")[labelReserved] == nil {
			if !ephemeral && sub(meta(l), "annotations")[annoWipe] == nil {
				s.fatalf("%s is deleted, and %s has it", name, s.holder(name))
			}
			return // a release makes it again
		}
		marks := sub(meta(vm), "annotations")
		if who := marks[annoAssignedTo]; who != nil || s.holder(name) != PoolUpdateHolder {
			s.fatalf("%s is deleted, and %v has it", name, who)
		}
		if !ephemeral && sub(meta(vm), "labels")[labelPool] != nil && marks[annoClaimedAt] != neverClaimed {
			s.fatalf("%s is deleted, and can have files: %v", name, marks)
		}
		if sub(meta(l), "annotations")[annoLeaving] == nil {
			return // a clone that nobody got
		}
		stays := map[any]bool{}
		for _, o := range s.list("vm", labelPool+"=desk") {
			if o := meta(o.(simObject)); o["deletionTimestamp"] == nil {
				stays[o["name"]] = true
			}
		}
		for _, o := range s.list("lease", labelVDIMember) { // a release makes it again
			stays[sub(meta(o.(simObject)), "labels")[labelVDIMember]] = true
		}
		delete(stays, name)
		stay := len(stays)
		if stay < rule.Min {
			s.fatalf("%s is deleted, and %d stay: the minimum is %d", name, stay, rule.Min)
		}
		r.count(&r.deleted)
	}
}

func (r *scalingRun) run(t *testing.T, seed int64, ephemeral, faults bool) {
	const tick = 2 * time.Minute // fewer passes: with -race this takes long
	rng := rand.New(rand.NewSource(seed + 5000))
	rule := ScaleRule{Min: 1 + rng.Intn(2), Max: 4 + rng.Intn(3), Ready: rng.Intn(3)}
	s := scalingPool(t, seed, CreateOpts{Size: 1 + rng.Intn(3), Ephemeral: ephemeral}, rule, 200*time.Millisecond)
	r.watch(s, ephemeral, &rule)
	if faults {
		s.failBefore, s.failAfter, s.cloneFault = 0.005, 0.005, 0.1
	}
	var brokers [2]*Broker
	var stops [2]func()
	var mu sync.Mutex
	for i := range brokers {
		brokers[i], stops[i] = runBrokerEach(tick)
	}
	pick := func(i int) *Broker { mu.Lock(); defer mu.Unlock(); return brokers[i] }

	end := time.Now().Add(3 * time.Hour)
	var people sync.WaitGroup
	for n := range 5 {
		mine := rand.New(rand.NewSource(seed*100 + int64(n)))
		people.Go(func() { r.person(fmt.Sprintf("p%d", n), mine, func() *Broker { return pick(mine.Intn(2)) }, end) })
	}
	for time.Now().Before(end) {
		time.Sleep(time.Duration(rng.Intn(15)) * time.Minute)
		switch i := rng.Intn(2); rng.Intn(4) {
		case 0: // an admin comes in between
			_, _ = ScalePool(simNS, "desk", ScaleOpts{Size: 9})
			if ephemeral {
				_, _ = TrimPool(simNS, "desk")
			}
		case 1: // a restart
			stops[i]()
			b, stop := runBrokerEach(tick)
			mu.Lock()
			brokers[i], stops[i] = b, stop
			mu.Unlock()
		case 2: // both die at some command
			if !faults {
				continue
			}
			s.mu.Lock()
			s.down = true
			s.mu.Unlock()
			for i := range brokers {
				stops[i]()
			}
			s.mu.Lock()
			s.down = false
			s.mu.Unlock()
			for i := range brokers {
				b, stop := runBrokerEach(tick)
				mu.Lock()
				brokers[i], stops[i] = b, stop
				mu.Unlock()
			}
		}
	}
	people.Wait()
	s.mu.Lock()
	s.failBefore, s.failAfter, s.cloneFault = 0, 0, 0
	s.mu.Unlock()
	time.Sleep(time.Hour)
	if ephemeral { // an admin whose command failed runs it again
		done, err := TrimPool(simNS, "desk")
		if (err == nil) != (len(done.Unfinished) == 0) {
			s.fatalf("seed %d: trim = %+v, %v", seed, done, err)
		}
		for _, name := range done.Unfinished {
			if err := Unassign(simNS, name); err != nil {
				s.fatalf("seed %d: unassign %s: %v", seed, name, err)
			}
		}
	}
	// Longer than the longest wait after a failure, and two waits of a shrink.
	time.Sleep(2 * time.Hour)
	for i := range brokers {
		stops[i]()
	}
	r.settled(t, s, seed, ephemeral, rule)
}

// person claims a desktop, waits for it, uses it, and gives it back, or not.
func (r *scalingRun) person(who string, rng *rand.Rand, broker func() *Broker, end time.Time) {
	for time.Now().Before(end) {
		time.Sleep(time.Duration(rng.Intn(40)) * time.Minute)
		waited := false
		for range 60 {
			_, err := broker().Claim(Actor{Identity: who}, deskPool)
			if err == nil {
				r.count(&r.claims)
				if waited {
					r.count(&r.waited)
				}
				break
			}
			waited = errors.As(err, new(*MakingError))
			time.Sleep(MakingRetry)
		}
		time.Sleep(time.Duration(rng.Intn(60)) * time.Minute)
		if rng.Intn(6) == 0 {
			return // they keep it
		}
		b := broker()
		mine, err := b.Desktops(Actor{Identity: who}, false)
		if err != nil {
			continue
		}
		for _, d := range mine {
			ref := MemberRef{Kind: PoolKindVM, Namespace: simNS, Name: d.Member}
			if release, err := b.BeginWipe(Actor{Identity: who, Admin: true}, ref); err == nil {
				_ = release()
			}
		}
	}
}

// settled checks the pool after a quiet time.
func (r *scalingRun) settled(t *testing.T, s *simKube, seed int64, ephemeral bool, rule ScaleRule) {
	t.Helper()
	_, v, err := readScaling(simNS, "desk")
	if err != nil {
		t.Fatal(err)
	}
	claimed, free := v.count(MemberClaimed), v.count(MemberFree)
	if claimed+free != len(v.Members) {
		s.fatalf("seed %d: something is left over: %+v", seed, v.Members)
	}
	want, spare := rule.Wanted(claimed), 0
	for _, m := range v.Members {
		if m.Spare {
			spare++
		}
	}
	// Desktops with files stay, also when there are too many.
	if n := claimed + free; n < want || n > want && (ephemeral || spare > 0) {
		s.fatalf("seed %d: %d desktops, %d in use, %d spare, want %d by %v", seed, n, claimed, spare, want, rule)
	}
	if !v.Report.equal(ScaleReport{}) {
		s.fatalf("seed %d: the status is %+v", seed, v.Report)
	}
	for _, m := range v.Members {
		if m.Use == MemberFree && s.vmis[m.Name] != nil {
			s.fatalf("seed %d: the free desktop %s runs", seed, m.Name)
		}
	}
}

// Nothing makes the desktops of a pool again while an admin deletes it.
func TestScaling_DeletePool(t *testing.T) {
	for seed := range int64(20) {
		synctest.Test(t, func(t *testing.T) {
			s := scalingPool(t, seed, CreateOpts{Size: 1, Ephemeral: true}, ScaleRule{Min: 3, Max: 4, Ready: 1}, time.Second)
			_, stop := runBroker()
			defer stop()
			time.Sleep(time.Duration(seed) * 5 * time.Second) // also in the middle of a clone
			if err := DeletePool(simNS, "desk"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Hour)
			s.look(func() {
				for key := range s.objects {
					if strings.Contains(key, "desk") {
						s.fatalf("seed %d: %s is there after the delete", seed, key)
					}
				}
			})
		})
	}
}

// The decision can be old when a job begins. So it looks again after it has
// reserved the desktop, and leaves the pool as it is when it is not needed.
func TestScaling_JobsLookAgain(t *testing.T) {
	claim := func(t *testing.T, who string) string {
		t.Helper()
		m, err := Claim(simNS, "desk", who)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	reserve := func(t *testing.T, member string) {
		t.Helper()
		if _, ok, err := reserveMember(simNS, member, memberSpec{pool: "desk"}); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	for _, c := range []struct {
		name    string
		grow    bool
		rule    ScaleRule
		waiting int
		before  func(t *testing.T, s *simKube) (member string)
		want    error
	}{
		{"shrink", false, ScaleRule{Min: 1, Max: 3, Ready: 0}, 0, func(*testing.T, *simKube) string { return "desk-3" }, nil},
		{"shrink: claimed", false, ScaleRule{Min: 1, Max: 3, Ready: 0}, 0, func(t *testing.T, _ *simKube) string { return claim(t, "alice") }, errNameTaken},
		{"shrink: has files", false, ScaleRule{Min: 1, Max: 3, Ready: 0}, 0, func(t *testing.T, _ *simKube) string {
			m := claim(t, "alice")
			if err := Release(simNS, m, "alice"); err != nil {
				t.Fatal(err)
			}
			return m
		}, errNotNeeded},
		{"shrink: at the minimum", false, ScaleRule{Min: 3, Max: 3, Ready: 0}, 0, func(*testing.T, *simKube) string { return "desk-3" }, errNotNeeded},
		{"shrink: people wait", false, ScaleRule{Min: 1, Max: 3, Ready: 0}, 3, func(*testing.T, *simKube) string { return "desk-3" }, errNotNeeded},
		{"grow", true, ScaleRule{Min: 4, Max: 4, Ready: 0}, 0, func(*testing.T, *simKube) string { return "desk-4" }, nil},
		{"grow: enough", true, ScaleRule{Min: 3, Max: 4, Ready: 0}, 0, func(*testing.T, *simKube) string { return "desk-4" }, errNotNeeded},
		{"grow: a number past the maximum", true, ScaleRule{Min: 4, Max: 4, Ready: 0}, 0, func(*testing.T, *simKube) string { return "desk-5" }, errNotNeeded},
		{"grow: at the maximum with an update", true, ScaleRule{Min: 3, Max: 3, Ready: 0}, 0, func(t *testing.T, s *simKube) string {
			// A pool with other numbers, from before it had this maximum.
			s.addVM("desk-7", map[string]string{labelPool: "desk"}, nil)
			delete(s.objects, "vm/desk-2")
			reserve(t, "desk-7")
			return "desk-2"
		}, errNotNeeded},
		{"grow: the VM of somebody else", true, ScaleRule{Min: 4, Max: 4, Ready: 0}, 0, func(_ *testing.T, s *simKube) string {
			s.addVM("desk-4", map[string]string{"app": "database"}, nil)
			return "desk-4"
		}, errNameTaken},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := scalingPool(t, 1, CreateOpts{Size: 3}, c.rule, time.Millisecond)
				name := c.before(t, s)
				before := len(s.members())
				leases := len(s.list("lease", ""))
				work, change := KubeCluster().(PoolScaler).ShrinkPool, -1
				if c.grow {
					work, change = KubeCluster().(PoolScaler).GrowPool, 1
				}
				if err := work(deskPool, name, ScaleJob{By: "me", Waiting: c.waiting}); !errors.Is(err, c.want) {
					s.fatalf("err = %v, want %v", err, c.want)
				}
				if c.want != nil {
					change = 0
				}
				if n := len(s.members()); n != before+change {
					s.fatalf("%d members, before %d", n, before)
				}
				if n := len(s.list("lease", "")); n != leases {
					s.fatalf("%d leases, before %d", n, leases)
				}
				if c.name == "grow: the VM of somebody else" && s.objects["vm/desk-4"] == nil {
					s.fatalf("it is gone")
				}
			})
		})
	}
}

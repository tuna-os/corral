package vdi_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/vdi"
	"github.com/tuna-os/corral/pkg/vdi/vditest"
)

// Fake-clock tests of session tracking and reclaim (#228).

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type sessionEnv struct {
	clk     *clock
	cluster *vditest.Cluster
	broker  *vdi.Broker
	events  []vdi.AuditEvent
	mu      sync.Mutex
}

const grace = 15 * time.Minute

func newSessionEnv(t *testing.T, maxSession time.Duration) *sessionEnv {
	t.Helper()
	env := &sessionEnv{clk: &clock{now: t0}}
	env.cluster = vditest.New(env.clk.Now)
	env.cluster.AddPool(vmPool, vdi.PoolModePersistent, 2)
	env.cluster.AddPool(ctPool, vdi.PoolModeEphemeral, 1)
	env.broker = env.newBroker(maxSession)
	return env
}

// newBroker starts a broker process over the env's cluster, as a restart
// would.
func (env *sessionEnv) newBroker(maxSession time.Duration) *vdi.Broker {
	return vdi.NewBroker(env.cluster, vdi.BrokerConfig{
		Namespaces: []string{"vdi"}, Now: env.clk.Now, DisconnectGrace: grace, MaxSession: maxSession,
		Audit: func(e vdi.AuditEvent) {
			env.mu.Lock()
			defer env.mu.Unlock()
			env.events = append(env.events, e)
		},
	})
}

func (env *sessionEnv) reclaims() []vdi.AuditEvent { return env.audited("reclaim") }
func (env *sessionEnv) stops() []vdi.AuditEvent    { return env.audited("stop") }

func (env *sessionEnv) audited(action string) []vdi.AuditEvent {
	env.mu.Lock()
	defer env.mu.Unlock()
	var out []vdi.AuditEvent
	for _, e := range env.events {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// keptAndStopped reports whether desk-1 is stopped, and alice still has it.
func (env *sessionEnv) keptAndStopped() bool {
	return env.cluster.Holder(desk1) == alice.Identity && !env.cluster.Running(desk1)
}

func (env *sessionEnv) reconcile(t *testing.T) {
	t.Helper()
	if err := env.broker.Reconcile(); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

func TestSession_DisconnectGraceStopsAPersistentDesktop(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	closeConsole := env.broker.ConsoleOpened("vdi", "desk-1")
	env.clk.Advance(time.Hour) // an hour connected: age alone never reclaims
	env.reconcile(t)
	if env.cluster.Holder(desk1) == "" {
		t.Fatal("a connected session was reclaimed")
	}
	closeConsole()
	env.clk.Advance(grace - time.Second)
	env.reconcile(t)
	if env.cluster.Holder(desk1) != alice.Identity {
		t.Fatal("reclaimed before the grace period ended")
	}
	d, err := env.broker.Desktop(alice, desk1)
	if err != nil || d.Connected || d.DisconnectedAt == nil || d.ReclaimReason != vdi.ReclaimDisconnected || d.ReclaimAction != vdi.ActionStop || !d.ReclaimAt.Equal(t0.Add(time.Hour+grace)) {
		t.Fatalf("desktop = %+v, %v", d, err)
	}
	env.clk.Advance(time.Second)
	env.reconcile(t)
	if !env.keptAndStopped() {
		t.Fatal("not stopped, or not kept, when the grace period ended")
	}
	r := env.stops()
	if len(env.reclaims()) != 0 || len(r) != 1 || r[0].Reason != vdi.ReclaimDisconnected || r[0].Holder != alice.Identity || r[0].Actor != vdi.ReclaimActor || r[0].Err != nil {
		t.Fatalf("stop audit = %+v", r)
	}
}

func TestSession_ReconnectCancelsPendingReclaim(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.clk.Advance(10 * time.Minute)
	env.reconcile(t) // persists the disconnect
	if c, _ := env.cluster.Claim(desk1); c.Session.DisconnectedAt.IsZero() {
		t.Fatal("the disconnect was not recorded on the claim")
	}
	reopen := env.broker.ConsoleOpened("vdi", "desk-1")
	env.clk.Advance(time.Hour)
	env.reconcile(t)
	if env.cluster.Holder(desk1) != alice.Identity {
		t.Fatal("a reconnected session was reclaimed")
	}
	if c, _ := env.cluster.Claim(desk1); !c.Session.DisconnectedAt.IsZero() || c.Session.ConnectedAt.IsZero() {
		t.Fatalf("the reconnect was not recorded: %+v", c.Session)
	}
	if d, _ := env.broker.Desktop(alice, desk1); !d.Connected || d.ReclaimAt != nil {
		t.Fatalf("connected desktop = %+v", d)
	}
	reopen()
	env.clk.Advance(grace)
	env.reconcile(t)
	if !env.keptAndStopped() {
		t.Fatal("the second disconnect did not start a new grace period")
	}
}

func TestSession_DuplicateAndOverlappingConsoleEvents(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	first := env.broker.ConsoleOpened("vdi", "desk-1")
	second := env.broker.ConsoleOpened("vdi", "desk-1") // a second tab
	first()
	first() // a duplicate close counts once
	env.clk.Advance(2 * grace)
	env.reconcile(t)
	if env.cluster.Holder(desk1) != alice.Identity {
		t.Fatal("reclaimed while the second console was still open")
	}
	second()
	second()
	env.clk.Advance(grace)
	env.reconcile(t)
	if !env.keptAndStopped() {
		t.Fatal("not stopped after the last console closed")
	}
	// Duplicate reconciles after the stop change nothing.
	env.reconcile(t)
	env.reconcile(t)
	if n := len(env.stops()); n != 1 {
		t.Fatalf("%d stops, want 1", n)
	}
}

func TestSession_NeverConnectedClaimIsKeptAndRenewed(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	for range 8 {
		env.clk.Advance(20 * time.Minute)
		env.reconcile(t)
	}
	c, ok := env.cluster.Claim(desk1)
	if !ok || c.Holder != alice.Identity {
		t.Fatal("a claim without a console session was reclaimed")
	}
	if c.Expired(env.clk.Now()) || !c.AcquiredAt.Equal(t0) {
		t.Fatalf("claim not renewed or its acquisition time changed: %+v", c)
	}
	if env.cluster.Updates() == 0 {
		t.Fatal("no renewals")
	}
}

func TestSession_MaxDurationAppliesWhileConnected(t *testing.T) {
	env := newSessionEnv(t, 8*time.Hour)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")
	env.clk.Advance(8*time.Hour - time.Minute)
	env.reconcile(t)
	if d, _ := env.broker.Desktop(alice, desk1); d.ReclaimReason != vdi.ReclaimMaxDuration || !d.ReclaimAt.Equal(t0.Add(8*time.Hour)) {
		t.Fatalf("desktop = %+v", d)
	}
	env.clk.Advance(time.Minute)
	env.reconcile(t)
	r := env.stops()
	if !env.keptAndStopped() || len(r) != 1 || r[0].Reason != vdi.ReclaimMaxDuration {
		t.Fatalf("max duration: holder %q, stops %+v", env.cluster.Holder(desk1), r)
	}
}

func TestSession_EarlierDeadlineWins(t *testing.T) {
	env := newSessionEnv(t, 30*time.Minute)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.clk.Advance(time.Minute)
	if d, _ := env.broker.Desktop(alice, desk1); d.ReclaimReason != vdi.ReclaimDisconnected || !d.ReclaimAt.Equal(t0.Add(grace)) {
		t.Fatalf("desktop = %+v; want the disconnect deadline, which is earlier", d)
	}
}

func TestSession_LifecycleFailureKeepsTheClaimAndRetries(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.cluster.FailReleases(desk1, 1)
	env.clk.Advance(grace)
	if err := env.broker.Reconcile(); err == nil {
		t.Fatal("expected the failed reclaim to be reported")
	}
	if env.cluster.Holder(desk1) != alice.Identity {
		t.Fatal("a failed reclaim lost the claim")
	}
	if r := env.stops(); len(r) != 1 || r[0].Err == nil {
		t.Fatalf("failed stop audit = %+v", r)
	}
	env.clk.Advance(time.Minute)
	env.reconcile(t)
	if !env.keptAndStopped() {
		t.Fatal("the stop was not retried")
	}
}

func TestSession_RenewFailureIsReported(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")
	env.cluster.FailUpdates(1)
	if err := env.broker.Reconcile(); err == nil {
		t.Fatal("expected the failed renewal to be reported")
	}
	env.reconcile(t)
	if c, _ := env.cluster.Claim(desk1); c.Session.ConnectedAt.IsZero() {
		t.Fatal("the presence was not recorded on the retry")
	}
}

func TestSession_RestartDoesNotReclaimALiveClaim(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1") // open when the broker dies
	env.reconcile(t)

	// Restart an hour later: the console died with the old process.
	env.clk.Advance(time.Hour)
	restartedAt := env.clk.Now()
	env.broker = env.newBroker(0)
	env.reconcile(t)
	if env.cluster.Holder(desk1) != alice.Identity {
		t.Fatal("the restart reclaimed a live claim")
	}
	c, _ := env.cluster.Claim(desk1)
	if !c.Session.DisconnectedAt.Equal(restartedAt) {
		t.Fatalf("grace must start at the restart, got disconnect %v", c.Session.DisconnectedAt)
	}
	// A second restart keeps the recorded disconnect time.
	env.clk.Advance(grace / 2)
	env.broker = env.newBroker(0)
	env.reconcile(t)
	if c, _ := env.cluster.Claim(desk1); !c.Session.DisconnectedAt.Equal(restartedAt) {
		t.Fatalf("a restart moved the disconnect time to %v", c.Session.DisconnectedAt)
	}
	// The user reconnects to the new process in time: no reclaim.
	env.broker.ConsoleOpened("vdi", "desk-1")
	env.clk.Advance(grace)
	env.reconcile(t)
	if env.cluster.Holder(desk1) != alice.Identity {
		t.Fatal("a reconnect after the restart did not cancel the reclaim")
	}
}

func TestSession_RestartStopsAfterAnExpiredGrace(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.reconcile(t)
	env.clk.Advance(time.Hour)
	env.broker = env.newBroker(0)
	env.reconcile(t)
	if !env.keptAndStopped() {
		t.Fatal("a desktop disconnected for longer than the grace period runs on after a restart")
	}
}

func TestSession_PresenceOfAnEarlierClaimIsIgnored(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")()
	if err := release(t, env.broker, alice, desk1); err != nil {
		t.Fatal(err)
	}
	env.clk.Advance(time.Minute)
	mustClaim(t, env.broker, bob, vmPool)
	env.clk.Advance(2 * grace)
	env.reconcile(t)
	if env.cluster.Holder(desk1) != bob.Identity {
		t.Fatal("alice's disconnect reclaimed bob's new claim")
	}
}

func TestSession_EphemeralCTMemberIsRecreatedOnReclaim(t *testing.T) {
	env := newSessionEnv(t, 0)
	d := mustClaim(t, env.broker, alice, ctPool)
	ref := vdi.MemberRef{Kind: vdi.PoolKindCT, Namespace: "vdi", Name: d.Member}
	env.broker.ConsoleOpened("vdi", d.Member)()
	env.clk.Advance(grace)
	env.reconcile(t)
	if _, _, recreates := env.cluster.Counts(ref); recreates != 1 || env.cluster.Holder(ref) != "" {
		t.Fatalf("recreates = %d, holder %q", recreates, env.cluster.Holder(ref))
	}
}

func TestSession_UnservedNamespaceConsolesAreIgnored(t *testing.T) {
	env := newSessionEnv(t, 0)
	env.broker.ConsoleOpened("kube-system", "desk-1")()
	env.reconcile(t)
}

func TestSession_ConcurrentConsolesAndReconcile(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for range 20 {
				env.broker.ConsoleOpened("vdi", "desk-1")()
			}
		}()
		go func() {
			defer wg.Done()
			_ = env.broker.Reconcile()
		}()
	}
	keep := env.broker.ConsoleOpened("vdi", "desk-1")
	wg.Wait()
	env.clk.Advance(2 * grace)
	env.reconcile(t)
	if env.cluster.Holder(desk1) != alice.Identity {
		t.Fatal("reclaimed while a console was open")
	}
	keep()
}

func TestSession_DisabledGraceNeverReclaimsOnDisconnect(t *testing.T) {
	clk := &clock{now: t0}
	c := vditest.New(clk.Now)
	c.AddPool(vmPool, vdi.PoolModePersistent, 1)
	b := vdi.NewBroker(c, vdi.BrokerConfig{Namespaces: []string{"vdi"}, Now: clk.Now})
	mustClaim(t, b, alice, vmPool)
	b.ConsoleOpened("vdi", "desk-1")()
	clk.Advance(48 * time.Hour)
	if err := b.Reconcile(); err != nil {
		t.Fatal(err)
	}
	if c.Holder(desk1) != alice.Identity {
		t.Fatal("reclaimed with the disconnect grace disabled")
	}
}

func TestSession_RunReconcilesUntilCancelled(t *testing.T) {
	env := newSessionEnv(t, 0)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")
	env.cluster.FailUpdates(1)
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		env.broker.Run(ctx, time.Millisecond, func(err error) {
			select {
			case errs <- err:
			default:
			}
		})
		close(done)
	}()
	if err := <-errs; err == nil {
		t.Fatal("Run passed a nil error")
	}
	cancel()
	<-done
	if env.cluster.Holder(desk1) != alice.Identity {
		t.Fatal("Run reclaimed a connected claim")
	}
}

// passes lets time go by, with a Reconcile every minute.
func (env *sessionEnv) passes(t *testing.T, d time.Duration) {
	t.Helper()
	for ; d > 0; d -= time.Minute {
		env.clk.Advance(min(d, time.Minute))
		env.reconcile(t)
	}
}

// stoppedDesktop is a desktop of alice that the policy stopped.
func stoppedDesktop(t *testing.T, maxSession time.Duration) *sessionEnv {
	t.Helper()
	env := newSessionEnv(t, maxSession)
	mustClaim(t, env.broker, alice, vmPool)
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.passes(t, grace)
	if !env.keptAndStopped() {
		t.Fatal("not stopped")
	}
	return env
}

func TestSession_StoppedDesktopStaysWithItsPerson(t *testing.T) {
	env := stoppedDesktop(t, 0)
	env.passes(t, 5*time.Hour) // much longer than a Lease without renewal
	if _, stops, _ := env.cluster.Counts(desk1); stops != 1 || len(env.stops()) != 1 {
		t.Fatalf("%d stops, %d audited; want one", stops, len(env.stops()))
	}
	d, err := env.broker.Desktop(alice, desk1)
	if err != nil || d.ClaimExpired || d.ReclaimAt != nil || d.StoppedAt == nil || !d.StoppedAt.Equal(t0.Add(grace)) {
		t.Fatalf("desktop = %+v, %v", d, err)
	}
	if all, _ := env.broker.Desktops(admin, true); len(all) != 1 || all[0].Owner != alice.Identity || all[0].StoppedAt == nil {
		t.Fatalf("an admin sees %+v", all)
	}
	// Nobody else gets it: not while another one is free, and not after.
	if d := mustClaim(t, env.broker, bob, vmPool); d.Member != "desk-2" {
		t.Fatalf("bob got %s", d.Member)
	}
	if _, err := env.broker.Claim(admin, vmPool); !errors.Is(err, vdi.ErrPoolExhausted) {
		t.Fatalf("a third person: %v", err)
	}
	// Only a release frees it.
	if err := release(t, env.broker, admin, desk1); err != nil {
		t.Fatal(err)
	}
	if d := mustClaim(t, env.broker, admin, vmPool); d.Member != "desk-1" || d.StoppedAt != nil {
		t.Fatalf("after the release: %+v", d)
	}
}

// Each way to start the desktop again gives it a full session, also when the
// claim is older than the maximum.
func TestSession_PolicyCountsFromTheNextStart(t *testing.T) {
	const maximum = 8 * time.Hour
	for name, start := range map[string]func(*sessionEnv) (vdi.Desktop, error){
		"start": func(env *sessionEnv) (vdi.Desktop, error) { return env.broker.Start(alice, desk1) },
		"claim": func(env *sessionEnv) (vdi.Desktop, error) { return env.broker.Claim(alice, vmPool) },
		"start by an admin of a desktop that already runs": func(env *sessionEnv) (vdi.Desktop, error) {
			env.cluster.SetRunning(desk1, true)
			return env.broker.Start(admin, desk1)
		},
		"a console, after a start without the broker": func(env *sessionEnv) (vdi.Desktop, error) {
			env.cluster.SetRunning(desk1, true)
			env.broker.ConsoleOpened("vdi", "desk-1")
			return env.broker.Desktop(alice, desk1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := stoppedDesktop(t, maximum)
			env.passes(t, 24*time.Hour)
			d, err := start(env)
			if err != nil || d.Member != "desk-1" || !d.Running || d.StoppedAt != nil || d.ReclaimReason != vdi.ReclaimMaxDuration || !d.ReclaimAt.Equal(env.clk.Now().Add(maximum)) {
				t.Fatalf("started: %+v, %v", d, err)
			}
			env.passes(t, time.Minute) // the start is on the Lease now
			env.broker = env.newBroker(maximum)
			env.broker.ConsoleOpened("vdi", "desk-1") // and stays open
			env.passes(t, maximum-2*time.Minute)
			if !env.cluster.Running(desk1) {
				t.Fatal("stopped too early")
			}
			env.passes(t, time.Minute)
			if !env.keptAndStopped() || len(env.stops()) != 2 {
				t.Fatalf("not stopped at the maximum after the start: %+v", env.stops())
			}
		})
	}
}

func TestSession_GraceAfterTheNextStart(t *testing.T) {
	env := stoppedDesktop(t, 0)
	if _, err := env.broker.Start(alice, desk1); err != nil {
		t.Fatal(err)
	}
	env.passes(t, time.Hour) // the console closed before the start: that is over
	if !env.cluster.Running(desk1) {
		t.Fatal("stopped for a disconnect from before the start")
	}
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.passes(t, grace-time.Minute)
	if !env.cluster.Running(desk1) {
		t.Fatal("stopped before the grace period ended")
	}
	env.passes(t, time.Minute)
	if !env.keptAndStopped() || len(env.stops()) != 2 {
		t.Fatal("not stopped after the grace period")
	}
}

// A console that is open when the maximum ends closes because the desktop
// stopped. That is no new session.
func TestSession_ConsoleThatClosesAfterTheStop(t *testing.T) {
	env := newSessionEnv(t, time.Hour)
	mustClaim(t, env.broker, alice, vmPool)
	closeConsole := env.broker.ConsoleOpened("vdi", "desk-1")
	env.passes(t, time.Hour)
	env.clk.Advance(time.Second)
	closeConsole()
	env.passes(t, 3*time.Hour)
	if !env.keptAndStopped() || len(env.stops()) != 1 {
		t.Fatalf("stops = %+v", env.stops())
	}
	// A page that tries to connect again to the stopped desktop is refused by
	// the cluster. There is nothing to stop then, and nothing to audit.
	env.broker.ConsoleOpened("vdi", "desk-1")()
	env.passes(t, 3*time.Hour)
	if d, _ := env.broker.Desktop(alice, desk1); len(env.stops()) != 1 || d.StoppedAt == nil {
		t.Fatalf("stops = %+v, desktop = %+v", env.stops(), d)
	}
}

func TestSession_StopIsRememberedAcrossARestart(t *testing.T) {
	env := stoppedDesktop(t, time.Hour)
	env.broker = env.newBroker(time.Hour)
	env.passes(t, 3*time.Hour)
	if len(env.stops()) != 1 {
		t.Fatalf("stops = %+v", env.stops())
	}
	if _, err := env.broker.Start(alice, desk1); err != nil {
		t.Fatal(err)
	}
	env.passes(t, time.Minute)
	env.broker = env.newBroker(time.Hour)
	env.passes(t, 58*time.Minute)
	if !env.cluster.Running(desk1) {
		t.Fatal("the restart forgot the start")
	}
}

// An ephemeral desktop has nothing to keep.
func TestSession_EphemeralIsReleased(t *testing.T) {
	eph := vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "eph"}
	for _, pool := range []vdi.PoolRef{eph, ctPool} {
		for _, reason := range []string{vdi.ReclaimDisconnected, vdi.ReclaimMaxDuration} {
			t.Run(string(pool.Kind)+" "+reason, func(t *testing.T) {
				env := newSessionEnv(t, time.Hour)
				env.cluster.AddPool(eph, vdi.PoolModeEphemeral, 1)
				d := mustClaim(t, env.broker, alice, pool)
				ref := vdi.MemberRef{Kind: d.Kind, Namespace: "vdi", Name: d.Member}
				closeConsole, after := env.broker.ConsoleOpened("vdi", d.Member), time.Hour
				if reason == vdi.ReclaimDisconnected {
					closeConsole()
					after = grace
				}
				if d, _ := env.broker.Desktop(alice, ref); d.ReclaimAction != vdi.ActionRelease || d.ReclaimReason != reason {
					t.Fatalf("desktop = %+v", d)
				}
				env.cluster.FailReleases(ref, 1)
				env.passes(t, after-time.Minute)
				env.clk.Advance(time.Minute)
				if err := env.broker.Reconcile(); err == nil || env.cluster.Holder(ref) != alice.Identity {
					t.Fatalf("a release that fails: %v", err)
				}
				env.passes(t, time.Minute)
				if _, _, recreates := env.cluster.Counts(ref); env.cluster.Holder(ref) != "" || recreates != 1 || len(env.stops()) != 0 {
					t.Fatalf("holder %q, made again %d times", env.cluster.Holder(ref), recreates)
				}
				if r := env.reclaims(); len(r) != 2 || r[0].Err == nil || r[1].Err != nil || r[1].Reason != reason {
					t.Fatalf("audit = %+v", r)
				}
			})
		}
	}
}

// If the cluster does not say what a desktop is, it stops and is not released.
// The next pass knows more.
func TestSession_UnknownModeReleasesNothing(t *testing.T) {
	for _, pool := range []vdi.PoolRef{vmPool, {Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "eph"}} {
		t.Run(pool.Name, func(t *testing.T) {
			env := newSessionEnv(t, 0)
			env.cluster.AddPool(vdi.PoolRef{Kind: vdi.PoolKindVM, Namespace: "vdi", Name: "eph"}, vdi.PoolModeEphemeral, 1)
			d := mustClaim(t, env.broker, alice, pool)
			ref := vdi.MemberRef{Kind: d.Kind, Namespace: "vdi", Name: d.Member}
			env.broker.ConsoleOpened("vdi", d.Member)()
			env.clk.Advance(grace)
			env.cluster.FailStates(1)
			if err := env.broker.Reconcile(); err == nil {
				t.Fatal("no error")
			}
			if env.cluster.Holder(ref) != alice.Identity || env.cluster.Running(ref) {
				t.Fatalf("holder %q, running %v", env.cluster.Holder(ref), env.cluster.Running(ref))
			}
			env.passes(t, time.Hour)
			want := alice.Identity
			if pool != vmPool {
				want = ""
			}
			if env.cluster.Holder(ref) != want || len(env.stops()) != 1 {
				t.Fatalf("holder %q, want %q; stops %+v", env.cluster.Holder(ref), want, env.stops())
			}
		})
	}
}

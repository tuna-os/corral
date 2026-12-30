package vdi

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Session tracking and conservative reclaim (#228). The broker counts the
// open consoles of each pool member and records presence on the member's
// Lease. Reconcile then applies the reclaim policy:
//
//   - An explicit release reclaims at once (BeginRelease).
//   - The last console closing starts DisconnectGrace, or the grace time of
//     the pool (grace.go). A reconnect within it cancels the reclaim.
//   - MaxSession, when set, ends a session that old, connected or not.
//   - A pool can have an idle time, which closes the consoles; see idle.go.
//
// Only an ephemeral desktop goes back to its pool then. A persistent one has the
// files of its person: it stops, and stays claimed until somebody releases it
// (release.go). When it starts again, the policy counts anew.
//
// Presence is not activity: an open console does not prove that anyone
// types, and the broker never treats the age of a websocket as idleness.
// A claim whose console never opened is never reclaimed for disconnect;
// its user may connect with a native client the broker cannot see.

// Reclaim reasons, as AuditEvent.Reason and Desktop.ReclaimReason report them.
const (
	ReclaimDisconnected = "disconnect-grace"
	ReclaimMaxDuration  = "max-duration"
	// ReclaimUnfinished and ReclaimUnfinishedStop take up a release or a stop
	// that a broker process began and did not end.
	ReclaimUnfinished     = "unfinished-release"
	ReclaimUnfinishedStop = "unfinished-stop"
)

// What the policy does with a desktop, as Desktop.ReclaimAction reports it.
const (
	ActionStop    = "stop"
	ActionRelease = "release"
	// ActionUpdate is in the mark of a program that updates the desktop while its
	// holder is away (docs/vdi.md). The policy never does it. When the program
	// died, the broker stops the desktop.
	ActionUpdate = "update"
)

// ReclaimActor is the AuditEvent.Actor of a reclaim.
const ReclaimActor = "corral-vdi/broker"

const (
	annoConnectedAt    = "corral.dev/vdi-connected-at"
	annoDisconnectedAt = "corral.dev/vdi-disconnected-at"
	annoStartedAt      = "corral.dev/vdi-started-at"
	annoStoppedAt      = "corral.dev/vdi-stopped-at"
)

// presence is this process's view of a member's consoles.
type presence struct {
	conns          int
	connectedAt    time.Time // start of the current connected period
	disconnectedAt time.Time // when conns last fell to zero
	openedAt       time.Time // when a console last opened
	startedAt      time.Time // SessionMarks.StartedAt, until it is on the Lease
	stoppedAt      time.Time // SessionMarks.StoppedAt, until it is on the Lease
	idlePresence
}

func presenceKey(namespace, member string) string { return namespace + "/" + member }

// ConsoleOpened records a console that opened on member and returns the
// function to call when it closes. Calling that function more than once
// counts once. Consoles of members outside the served namespaces are
// ignored.
//
// It is OpenConsole for a console that nobody measures.
func (b *Broker) ConsoleOpened(namespace, member string) (closed func()) {
	return b.OpenConsole(namespace, member, Console{})
}

// OpenConsole is ConsoleOpened for a console that can say when it was used.
func (b *Broker) OpenConsole(namespace, member string, c Console) (closed func()) {
	if !b.serves(namespace) {
		return func() {}
	}
	key := presenceKey(namespace, member)
	b.mu.Lock()
	p := b.presence[key]
	if p == nil {
		p = &presence{}
		b.presence[key] = p
	}
	if p.conns == 0 {
		p.connectedAt, p.disconnectedAt = b.now().UTC(), time.Time{}
	}
	p.conns++
	p.openedAt = b.now().UTC()
	p.opened(&c, b.now())
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if p.conns == 0 {
				return
			}
			p.conns--
			p.closed(&c, b.now())
			if p.conns == 0 {
				p.disconnectedAt = b.now().UTC()
			}
		})
	}
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// began is when the policy started to count for c: at the claim, or at the last
// start after a stop.
func (c MemberClaim) began() time.Time { return latest(c.AcquiredAt, c.Session.StartedAt) }

// sessionMarks merges this process's presence with the marks on the Lease.
// Presence from before the claim, or from before the last start, says nothing
// about the desktop now and is ignored. A claim the Lease shows as connected,
// with no console open here, was connected under an earlier broker process: its
// grace period starts when this broker started, so a restart neither reclaims
// it at once nor keeps it forever.
func (b *Broker) sessionMarks(c MemberClaim) (SessionMarks, bool) {
	b.mu.Lock()
	var p presence
	if live := b.presence[presenceKey(c.Member.Namespace, c.Member.Name)]; live != nil {
		p = *live
	}
	b.mu.Unlock()
	marks := c.Session
	marks.StartedAt = latest(marks.StartedAt, p.startedAt)
	stoppedAt := latest(marks.StoppedAt, p.stoppedAt)
	if opened := latest(p.openedAt, marks.ConnectedAt); !stoppedAt.IsZero() && opened.After(stoppedAt) {
		// Somebody started the desktop without the broker, and uses it.
		marks.StartedAt = latest(marks.StartedAt, opened)
	}
	c.Session = marks
	began := c.began()
	if !marks.StartedAt.After(c.AcquiredAt) {
		marks.StartedAt = time.Time{}
	}
	marks.StoppedAt = time.Time{}
	if stoppedAt.After(began) {
		marks.StoppedAt = stoppedAt
	}
	switch {
	case p.conns > 0:
		connectedAt := latest(p.connectedAt, began)
		if !marks.ConnectedAt.IsZero() && marks.DisconnectedAt.IsZero() && marks.ConnectedAt.Before(connectedAt) {
			connectedAt = latest(marks.ConnectedAt, began)
		}
		marks.ConnectedAt, marks.DisconnectedAt = connectedAt, time.Time{}
		return marks, true
	case !p.disconnectedAt.IsZero() && !p.disconnectedAt.Before(began):
		marks.ConnectedAt, marks.DisconnectedAt = latest(p.connectedAt, began), p.disconnectedAt
	case !marks.ConnectedAt.IsZero() && marks.DisconnectedAt.IsZero():
		marks.DisconnectedAt = latest(b.started, marks.ConnectedAt)
	}
	if marks.DisconnectedAt.Before(began) {
		marks.ConnectedAt, marks.DisconnectedAt = time.Time{}, time.Time{}
	}
	return marks, false
}

// noteStart records that c was started just now, so the policy counts from here.
func (b *Broker) noteStart(c MemberClaim) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.presenceOf(c).startedAt = b.now().UTC()
}

// noteStop records that the policy stopped c just now.
func (b *Broker) noteStop(c MemberClaim) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.presenceOf(c).stoppedAt = b.now().UTC()
}

// presenceOf needs b.mu.
func (b *Broker) presenceOf(c MemberClaim) *presence {
	key := presenceKey(c.Member.Namespace, c.Member.Name)
	if b.presence[key] == nil {
		b.presence[key] = &presence{}
	}
	return b.presence[key]
}

// reclaimAt reports when the policy ends the session of c, and why; reason is
// empty when no rule applies, as for a desktop that it stopped already.
func (b *Broker) reclaimAt(c MemberClaim, marks SessionMarks, connected bool) (time.Time, string) {
	var at time.Time
	reason := ""
	if !marks.StoppedAt.IsZero() {
		return at, reason
	}
	if b.maxSession > 0 {
		c.Session = marks
		at, reason = c.began().Add(b.maxSession), ReclaimMaxDuration
	}
	if !connected && !marks.DisconnectedAt.IsZero() {
		grace := b.graceOf(c)
		if graceAt := marks.DisconnectedAt.Add(grace); grace > 0 && (reason == "" || graceAt.Before(at)) {
			at, reason = graceAt, ReclaimDisconnected
		}
	}
	return at, reason
}

// Reconcile applies the reclaim policy to every claim once, and waits for the
// questions, stops and releases that it started. It ends the session of claims whose
// disconnect grace or maximum duration has run out, takes up work that stopped
// half way, records console presence on the remaining claims, and renews their
// Leases so that they do not expire while the broker runs. A stop or release that
// fails keeps the claim and is retried by the next Reconcile.
func (b *Broker) Reconcile() error {
	started, err := b.pass()
	b.waitForDisplays()
	errs := []error{err}
	for _, j := range started {
		errs = append(errs, reclaimError(j.wait()))
	}
	return errors.Join(errs...)
}

// pass is Reconcile without the wait. It returns the jobs that it started.
func (b *Broker) pass() (started []*job, err error) {
	b.reconcileMu.Lock()
	defer b.reconcileMu.Unlock()
	now := b.now().UTC()
	var errs []error
	seen := map[string]bool{}
	for _, ns := range b.namespaces {
		claims, err := b.cluster.Claims(ns)
		if err != nil {
			errs = append(errs, fmt.Errorf("list claims in ns/%s: %w", ns, err))
			// Keep this namespace's presence: the claims are unknown.
			for key := range b.presenceSnapshot() {
				seen[key] = true
			}
			continue
		}
		if err := b.readIdleTimes(ns); err != nil {
			errs = append(errs, err)
		}
		read := map[PoolRef]bool{}
		for _, c := range claims {
			seen[presenceKey(ns, c.Member.Name)] = true
			if pool := c.poolRef(); !read[pool] {
				read[pool] = true
				if err := b.readGrace(pool); err != nil {
					errs = append(errs, err)
				}
			}
			j, err := b.reconcileClaim(c, now)
			if err != nil {
				errs = append(errs, err)
			}
			if j != nil {
				started = append(started, j)
			}
		}
		unfinished, err := b.cluster.UnfinishedReleases(ns)
		if err != nil {
			errs = append(errs, fmt.Errorf("list unfinished releases in ns/%s: %w", ns, err))
		}
		for _, c := range unfinished {
			if j, mine := b.startUnfinished(c); mine {
				started = append(started, j)
			}
		}
	}
	b.mu.Lock()
	for key, p := range b.presence {
		// A claim from after the list, with a console that closed already, is not
		// in seen. Its marks count.
		if p.conns == 0 && !seen[key] && p.openedAt.Before(now) {
			delete(b.presence, key)
		}
	}
	for key := range b.modes {
		if !seen[key] {
			delete(b.modes, key)
		}
	}
	b.mu.Unlock()
	sizes, err := b.scalePass()
	return append(started, sizes...), errors.Join(append(errs, err)...)
}

func (b *Broker) presenceSnapshot() map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	keys := make(map[string]bool, len(b.presence))
	for key := range b.presence {
		keys[key] = true
	}
	return keys
}

// reconcileClaim starts the stop or release of a claim that is due, or renews
// the claim. It does not touch one whose job runs, here or in another process.
func (b *Broker) reconcileClaim(c MemberClaim, now time.Time) (*job, error) {
	state := b.jobs.state(c.Member.ID())
	if state == jobRunning || b.elsewhere(c) {
		return nil, nil
	}
	b.applyIdle(c, now)
	if state == jobNone && b.due(c) {
		if j, mine := b.startReclaim(c); mine {
			return j, nil
		}
		return nil, nil
	}
	marks, _ := b.sessionMarks(c)
	if !sameMarks(marks, c.Session) || c.Duration <= 0 || now.Sub(c.RenewedAt) >= c.Duration/2 {
		c.Session, c.RenewedAt = marks, now
		if c.Duration <= 0 {
			c.Duration = claimDuration
		}
		if _, err := b.cluster.UpdateClaim(c); err != nil {
			return nil, fmt.Errorf("renew %s: %w", c.Member.ID(), err)
		}
	}
	return nil, nil
}

func sameMarks(a, b SessionMarks) bool {
	return a.ConnectedAt.Equal(b.ConnectedAt) && a.DisconnectedAt.Equal(b.DisconnectedAt) &&
		a.StartedAt.Equal(b.StartedAt) && a.StoppedAt.Equal(b.StoppedAt)
}

// Run applies the policy every interval until ctx ends, and passes each error to
// onError, one at a time. It does not wait for a stop or release before the next
// pass. When ctx ends, Run starts no other one, and returns when the running ones
// are done. A process that ends earlier leaves them to the next broker.
func (b *Broker) Run(ctx context.Context, interval time.Duration, onError func(error)) {
	var mu sync.Mutex
	report := func(err error) {
		if err != nil && onError != nil {
			mu.Lock()
			defer mu.Unlock()
			onError(err)
		}
	}
	var reports sync.WaitGroup
	defer reports.Wait()
	defer b.jobs.stop()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		started, err := b.pass()
		report(err)
		for _, j := range started {
			reports.Go(func() { report(reclaimError(j.wait())) })
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-b.scaled.kick: // the size of a pool may have to change
		}
	}
}

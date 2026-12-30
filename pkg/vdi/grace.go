package vdi

import (
	"fmt"
	"sync"
	"time"
)

// The grace time of a pool (#1058): how long a desktop runs on after its last
// console closed. A pool without one has that of the server, which is
// CORRAL_VDI_DISCONNECT_GRACE. Without that too, it depends on the desktop, because
// people close the lid and go to a meeting:
//
//   - A persistent desktop runs on, with all that is open in it.
//   - An ephemeral one goes back to its pool after DefaultDisconnectGrace, because
//     its place is for other people too.
//
// A doubt lets the desktop run.

// DefaultDisconnectGrace is how long an ephemeral desktop waits for its person if
// neither the pool nor the server says it: a working day.
const DefaultDisconnectGrace = 8 * time.Hour

// A grace time is at least graceMin, so that a page that loads again does not
// end a session. graceMax finds typing errors.
const (
	graceMin = time.Minute
	graceMax = 7 * 24 * time.Hour
)

// GraceTime reads the setting DisconnectGrace. set is false for a pool without
// one. A time of 0 means that a disconnected desktop runs on.
func (s PoolSettings) GraceTime() (after time.Duration, set bool, err error) {
	if s.DisconnectGrace == "" {
		return 0, false, nil
	}
	after, err = time.ParseDuration(s.DisconnectGrace)
	if err != nil || after != 0 && (after < graceMin || after > graceMax) {
		return 0, false, fmt.Errorf("the grace time %q must be 0, or a time from 1m to 168h, such as 4h", s.DisconnectGrace)
	}
	return after, true, nil
}

// PoolGrace reads the grace time of a pool from its settings. CT pools have no
// such setting.
func PoolGrace(pool PoolRef) (after time.Duration, set bool, err error) {
	if pool.Kind != PoolKindVM {
		return 0, false, nil
	}
	c, err := SettingsOf(pool.Namespace, pool.Name)
	if err != nil {
		return 0, false, err
	}
	return c.Settings.GraceTime()
}

// poolGraces is what the broker last read about the grace times.
type poolGraces struct {
	read func(PoolRef) (time.Duration, bool, error) // nil: no pool has one

	mu    sync.Mutex
	after map[PoolRef]*time.Duration // nil: the pool has none
	said  map[PoolRef]string         // the last error of each pool
}

// readGrace reads the grace time of pool again. If that fails, the last one
// stays. A pool that was never read has none then, and no disconnect ends a
// session in it: its time can be longer than the default. It returns an error
// once and not at each pass.
func (b *Broker) readGrace(pool PoolRef) error {
	if b.graces.read == nil {
		return nil
	}
	var own *time.Duration
	after, set, err := b.graces.read(pool)
	if set {
		own = &after
	}
	g := &b.graces
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.after == nil {
		g.after, g.said = map[PoolRef]*time.Duration{}, map[PoolRef]string{}
	}
	if err == nil {
		g.after[pool] = own
		delete(g.said, pool)
		return nil
	}
	if _, known := g.after[pool]; !known {
		g.after[pool] = new(time.Duration)
	}
	if g.said[pool] == err.Error() {
		return nil
	}
	g.said[pool] = err.Error()
	return fmt.Errorf("read the grace time of pool %s: %w", pool.ID(), err)
}

// graceOf returns the grace time of c, or 0 if no disconnect ends the session.
func (b *Broker) graceOf(c MemberClaim) time.Duration {
	if own := b.poolGrace(c.poolRef()); own != nil {
		return *own
	}
	if b.persistentRuns && !b.isEphemeral(c) {
		return 0
	}
	return b.grace
}

// poolGrace returns the pool's own grace time, or nil. Reconcile reads it again at
// each pass. Before the first one, this reads it, and leaves the error to the pass.
func (b *Broker) poolGrace(pool PoolRef) *time.Duration {
	if b.graces.read == nil {
		return nil
	}
	g := &b.graces
	g.mu.Lock()
	after, known := g.after[pool]
	g.mu.Unlock()
	if known {
		return after
	}
	err := b.readGrace(pool)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		delete(g.said, pool) // the pass says it
	}
	return g.after[pool]
}

// isEphemeral reports a desktop that is surely an ephemeral one. What it is does
// not change during a claim, so the cluster is asked once for each.
func (b *Broker) isEphemeral(c MemberClaim) bool {
	if c.Member.Kind == PoolKindCT {
		return true
	}
	key := presenceKey(c.Member.Namespace, c.Member.Name)
	b.mu.Lock()
	known, ok := b.modes[key]
	b.mu.Unlock()
	if ok && known.session == c.SessionID() {
		return known.ephemeral
	}
	state, err := b.cluster.MemberState(c)
	if err != nil {
		return false
	}
	b.noteMode(c, state)
	return state.Ephemeral
}

func (b *Broker) noteMode(c MemberClaim, state MemberState) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.modes[presenceKey(c.Member.Namespace, c.Member.Name)] = claimMode{c.SessionID(), state.Ephemeral}
}

type claimMode struct {
	session   string
	ephemeral bool
}

package vdi

import (
	"fmt"
	"sync"
	"time"
)

// The grace time of a pool (#1058): how long a desktop runs on after its last
// console closed. A pool without one has BrokerConfig.DisconnectGrace.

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
	after map[PoolRef]time.Duration
	said  map[PoolRef]string // the last error of each pool
}

// readGrace reads the grace time of pool again. If that fails, the last one
// stays. A pool that was never read has none then, and no disconnect ends a
// session in it: its time can be longer than the default. It returns an error
// once and not at each pass.
func (b *Broker) readGrace(pool PoolRef) error {
	if b.graces.read == nil {
		return nil
	}
	after, set, err := b.graces.read(pool)
	if !set {
		after = b.grace
	}
	g := &b.graces
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.after == nil {
		g.after, g.said = map[PoolRef]time.Duration{}, map[PoolRef]string{}
	}
	if err == nil {
		g.after[pool] = after
		delete(g.said, pool)
		return nil
	}
	if _, known := g.after[pool]; !known {
		g.after[pool] = 0
	}
	if g.said[pool] == err.Error() {
		return nil
	}
	g.said[pool] = err.Error()
	return fmt.Errorf("read the grace time of pool %s: %w", pool.ID(), err)
}

// graceOf returns the grace time of c's pool, or 0 if no disconnect ends the
// session. Reconcile reads it again at each pass. Before the first one, this
// reads it, and leaves the error to the pass.
func (b *Broker) graceOf(c MemberClaim) time.Duration {
	if b.graces.read == nil {
		return b.grace
	}
	pool := c.poolRef()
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

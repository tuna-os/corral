package vdi

import (
	"fmt"
	"maps"
	"sync"
	"time"
)

// What happens to a desktop after its last console closed. People close the lid
// and go to a meeting, so that is no wish to turn the desktop off:
//
//   - A persistent desktop runs on, with all that is open in it.
//   - An ephemeral one goes back to its pool after DefaultDisconnectGrace, because
//     its place is for other people too. That ends the work that is open in it.
//
// CORRAL_VDI_DISCONNECT_GRACE is one time for all pools of a server, and the
// setting Disconnect of a pool wins over it.
//
// Every doubt lets the desktop run: settings that nobody could read yet, and a
// member of which the cluster does not say what it is.

// DefaultDisconnectGrace is how long an ephemeral desktop waits for its person if
// neither the pool nor the server says it: a working day.
const DefaultDisconnectGrace = 8 * time.Hour

// DisconnectNever is the value of PoolSettings.Disconnect for a pool whose desktops
// run on after a disconnect.
const DisconnectNever = "never"

// A disconnect time is at least disconnectMin, because a network that is gone for
// a moment closes consoles too. disconnectMax finds typing errors.
const (
	disconnectMin = time.Minute
	disconnectMax = 90 * 24 * time.Hour
)

// DisconnectTime reads the setting Disconnect. It is nil for a pool without one,
// and 0 for DisconnectNever.
func (s PoolSettings) DisconnectTime() (*time.Duration, error) {
	if s.Disconnect == "" {
		return nil, nil
	}
	if s.Disconnect == DisconnectNever {
		return new(time.Duration), nil
	}
	after, err := time.ParseDuration(s.Disconnect)
	if err != nil || after < disconnectMin || after > disconnectMax {
		return nil, fmt.Errorf("the disconnect time %q must be %s, or a time from 1m to 2160h, such as 8h", s.Disconnect, DisconnectNever)
	}
	return &after, nil
}

// PoolTimes are the times of one pool.
type PoolTimes struct {
	// Idle is the idle time, or 0 for none. See idle.go.
	Idle time.Duration
	// Disconnect is how long a desktop runs on after its last console closed. 0:
	// it runs on. Nil: what the server says.
	Disconnect *time.Duration
}

// ReadTimes returns the times of the pools of namespace. It must not leave out a
// pool that has settings: the broker takes such a pool for one that lost them. With
// an error, a map has what could be read, and no map means that nothing could.
type ReadTimes func(namespace string) (map[PoolRef]PoolTimes, error)

// PoolTimesOf reads the times from the settings of the VM pools. CT pools have no
// such settings. A pool whose settings cannot be read has no idle time and its
// desktops run on, so nobody loses anything because of a guess.
func PoolTimesOf(namespace string) (map[PoolRef]PoolTimes, error) {
	configs, unread, err := readAllSettings(runner, namespace)
	if configs == nil && unread == nil && err != nil {
		return nil, err
	}
	times := map[PoolRef]PoolTimes{}
	for _, c := range configs { // Validate has checked the times.
		idle, _ := c.Settings.IdleTime()
		disconnect, _ := c.Settings.DisconnectTime()
		times[PoolRef{Kind: PoolKindVM, Namespace: c.Namespace, Name: c.Name}] = PoolTimes{Idle: idle, Disconnect: disconnect}
	}
	for _, pool := range unread {
		times[pool] = PoolTimes{Disconnect: new(time.Duration)}
	}
	return times, err
}

// knownTimes is what the broker last read about the times of the pools.
type knownTimes struct {
	read ReadTimes // nil: no pool has any

	mu    sync.Mutex
	pools map[string]map[PoolRef]PoolTimes // by namespace
	said  map[string]string                // the last error of each namespace
}

// refresh reads the times of the pools in namespace. If that fails for all of them,
// the last ones stay. It returns an error once and not at each pass: a server that
// may not read the settings would fill its log.
func (k *knownTimes) refresh(namespace string) error {
	if k.read == nil {
		return nil
	}
	times, err := k.read(namespace)
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pools == nil {
		k.pools, k.said = map[string]map[PoolRef]PoolTimes{}, map[string]string{}
	}
	if err == nil || times != nil {
		if times == nil {
			times = map[PoolRef]PoolTimes{}
		}
		k.pools[namespace] = maps.Clone(times)
	}
	if err == nil {
		delete(k.said, namespace)
		return nil
	}
	if k.said[namespace] == err.Error() {
		return nil
	}
	k.said[namespace] = err.Error()
	return fmt.Errorf("read the times of the pools in ns/%s: %w", namespace, err)
}

// of returns the times of a claim's pool. sure is false until the settings of the
// namespace could be read, and for a pool that had settings and has none now.
func (k *knownTimes) of(c MemberClaim) (times PoolTimes, sure bool) {
	if k.read == nil {
		return PoolTimes{}, true
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	pools := k.pools[c.Member.Namespace]
	times, found := pools[c.poolRef()]
	return times, found || pools != nil && c.Settings == ""
}

// graceOf is how long the desktop of c runs on after its last console closed. 0:
// it runs on.
func (b *Broker) graceOf(c MemberClaim) time.Duration {
	times, sure := b.times.of(c)
	switch {
	case !sure:
		return 0
	case times.Disconnect != nil:
		return *times.Disconnect
	case b.persistentRuns && !b.isEphemeral(c):
		return 0
	}
	return b.grace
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

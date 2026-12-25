package vdi

import (
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"
)

// Idle time (#957). A console can tell the broker when a key or the mouse was
// last used. The relay of the console finds that out (pkg/consoleinput).
//
// If the pool has an idle time, and nobody used any console of a desktop for
// that long, the broker gives a notice, for IdleNotice. Any use cancels it.
// Then the broker closes the consoles, and DisconnectGrace starts as after any
// other disconnect (session.go).
//
// A console that cannot be measured keeps the desktop in use.

// IdleNotice is how long people see that the console will close.
const IdleNotice = 2 * time.Minute

// DisconnectIdle is the AuditEvent.Reason when the broker closed the consoles of
// a desktop that nobody used.
const DisconnectIdle = "idle"

// An idle time is at least idleMin, because a person who reads does not touch
// anything for a while. idleMax finds typing errors.
const (
	idleMin = time.Minute
	idleMax = 7 * 24 * time.Hour
)

// IdleTime reads the setting Idle. It is 0 for a pool without one.
func (s PoolSettings) IdleTime() (time.Duration, error) {
	if s.Idle == "" {
		return 0, nil
	}
	after, err := time.ParseDuration(s.Idle)
	if err != nil || after < idleMin || after > idleMax {
		return 0, fmt.Errorf("the idle time %q must be a time from 1m to 168h, such as 30m", s.Idle)
	}
	return after, nil
}

// PoolIdleTimes reads the idle times from the settings of the VM pools. CT pools
// have no such setting. A pool whose settings cannot be read is in the error and
// not in the map, so nobody loses a console because of a guess.
func PoolIdleTimes(namespace string) (map[PoolRef]time.Duration, error) {
	configs, err := ListPoolSettings(namespace)
	if configs == nil && err != nil {
		return nil, err
	}
	times := map[PoolRef]time.Duration{}
	for _, c := range configs {
		// Validate has checked it.
		if after, idleErr := c.Settings.IdleTime(); idleErr == nil && after > 0 {
			times[PoolRef{Kind: PoolKindVM, Namespace: c.Namespace, Name: c.Name}] = after
		}
	}
	return times, err
}

// IdleTimes returns the pools of namespace that have an idle time, and that
// time. A pool that is not in the map, or has zero, has none. With an error, a
// map has what could be read, and no map means that nothing could.
type IdleTimes func(namespace string) (map[PoolRef]time.Duration, error)

// Console is one open console of a desktop.
type Console struct {
	// LastInput returns when a key or the mouse was last used in it, or the zero
	// time if that has not happened. known is false for a console that cannot
	// be measured. The desktop then counts as used. Nil: never known.
	LastInput func() (at time.Time, known bool)
	// Close ends the console. It must not wait for that. The broker calls it
	// only for a console that can be measured.
	Close func()
}

func (c *Console) lastInput() (time.Time, bool) {
	if c.LastInput == nil {
		return time.Time{}, false
	}
	return c.LastInput()
}

// idlePresence is what presence knows about the use of a member's consoles.
type idlePresence struct {
	consoles map[*Console]struct{}
	// used is the last use that no open console reports: one of them opened, or
	// one closed that had a later input, or a page said that somebody is there.
	used time.Time
	// noticeAt is when the notice began. It is over when a use is later.
	noticeAt time.Time
	// closedIdle says that the broker closed the consoles, and none opened since.
	closedIdle bool
}

// opened counts as use: somebody asked for the console.
func (p *idlePresence) opened(c *Console, now time.Time) {
	if p.consoles == nil {
		p.consoles = map[*Console]struct{}{}
	}
	p.consoles[c] = struct{}{}
	p.used = latest(p.used, now.UTC())
	p.closedIdle = false
}

// closed keeps the last input of the console. One that could not be measured
// was in use until now.
func (p *idlePresence) closed(c *Console, now time.Time) {
	delete(p.consoles, c)
	at, known := c.lastInput()
	if !known {
		at = now
	}
	p.used = latest(p.used, at.UTC())
}

// lastUse is the latest use of all consoles of the member. known is false if
// one of the open ones cannot be measured.
func (p *idlePresence) lastUse() (at time.Time, known bool) {
	at = p.used
	for c := range p.consoles {
		input, known := c.lastInput()
		if !known {
			return time.Time{}, false
		}
		at = latest(at, input.UTC())
	}
	return at, true
}

// noticed reports whether the notice stands, for a desktop that was last used
// at used.
func (p *idlePresence) noticed(used time.Time) bool {
	return !p.noticeAt.IsZero() && !used.After(p.noticeAt)
}

// check starts, cancels or ends the notice. It returns what to close when the
// time is up.
func (p *idlePresence) check(claimed, now time.Time, after time.Duration) []func() {
	used, known := p.lastUse()
	used = latest(used, claimed)
	switch {
	case after <= 0 || !known || now.Before(used.Add(after)):
		p.noticeAt = time.Time{}
	case !p.noticed(used):
		p.noticeAt = now
	case !now.Before(p.noticeAt.Add(IdleNotice)):
		p.noticeAt, p.closedIdle = time.Time{}, true
		var all []func()
		for c := range p.consoles {
			if c.Close != nil {
				all = append(all, c.Close)
			}
		}
		return all
	}
	return nil
}

// idlePools is what the broker last read about the pools with an idle time.
type idlePools struct {
	times IdleTimes // nil: no pool has one

	mu    sync.Mutex
	after map[string]map[PoolRef]time.Duration // by namespace
	said  map[string]string                    // the last error of each namespace
}

// readIdleTimes reads the idle times of the pools in namespace. If that fails for
// all of them, the last ones stay. It returns an error once and not at each pass:
// a server that may not read the settings would fill its log.
func (b *Broker) readIdleTimes(namespace string) error {
	if b.idle.times == nil {
		return nil
	}
	times, err := b.idle.times(namespace)
	b.idle.mu.Lock()
	defer b.idle.mu.Unlock()
	if b.idle.after == nil {
		b.idle.after, b.idle.said = map[string]map[PoolRef]time.Duration{}, map[string]string{}
	}
	if err == nil || times != nil {
		b.idle.after[namespace] = maps.Clone(times)
	}
	if err == nil {
		delete(b.idle.said, namespace)
		return nil
	}
	if b.idle.said[namespace] == err.Error() {
		return nil
	}
	b.idle.said[namespace] = err.Error()
	return fmt.Errorf("read the idle times in ns/%s: %w", namespace, err)
}

// idleAfter returns the idle time of c's pool, or 0.
func (b *Broker) idleAfter(c MemberClaim) time.Duration {
	b.idle.mu.Lock()
	defer b.idle.mu.Unlock()
	return b.idle.after[c.Member.Namespace][PoolRef{Kind: c.Member.Kind, Namespace: c.Member.Namespace, Name: c.Pool}]
}

// applyIdle starts, cancels or ends the notice of c. At its end, the consoles
// close.
func (b *Broker) applyIdle(c MemberClaim, now time.Time) {
	after := b.idleAfter(c)
	b.mu.Lock()
	var consoles []func()
	if p := b.presence[presenceKey(c.Member.Namespace, c.Member.Name)]; p != nil && p.conns > 0 {
		consoles = p.check(c.AcquiredAt, now, after)
	}
	b.mu.Unlock()
	if len(consoles) > 0 {
		b.audit(AuditEvent{Action: "disconnect", Actor: ReclaimActor, Target: c.Member.ID(), Holder: c.Holder, Reason: DisconnectIdle})
	}
	for _, end := range consoles {
		end()
	}
}

// reportInput says in d when the desktop was last used, while it is connected.
func (b *Broker) reportInput(d *Desktop, c MemberClaim) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.presence[presenceKey(c.Member.Namespace, c.Member.Name)]
	if p == nil || p.conns == 0 {
		return
	}
	at, known := p.lastUse()
	if !known {
		d.InputUnknown = true
		return
	}
	at = latest(at, c.AcquiredAt)
	d.LastInputAt = &at
}

// IdleStatus is what a page with an open console needs to know. The times are
// in seconds from now, because the clock of a browser can be wrong.
type IdleStatus struct {
	// Desktop is false for a VM or CT that nobody claimed. The rest is then empty.
	Desktop bool `json:"desktop"`
	// After is the idle time of the pool, or 0.
	After float64 `json:"after"`
	// NoticeIn is when the notice comes if nobody uses the desktop. It is absent
	// if there is no idle time, no console, or one that cannot be measured.
	NoticeIn *float64 `json:"noticeIn,omitempty"`
	// ClosesIn is there during the notice: the consoles close then.
	ClosesIn *float64 `json:"closesIn,omitempty"`
	// Closed says that the consoles closed for this reason.
	Closed bool `json:"closed,omitempty"`
	// Grace is the time to come back after that. Then the desktop stops, or is
	// released if Released, which is there from the notice on. Grace 0: it runs on.
	Grace    float64 `json:"grace"`
	Released bool    `json:"released,omitempty"`
}

// Idle returns the idle status of a desktop, for its holder and the admins.
func (b *Broker) Idle(a Actor, ref MemberRef) (IdleStatus, error) {
	c, err := b.authorize(a, ref)
	if errors.Is(err, ErrNotFound) {
		return IdleStatus{}, nil
	}
	if err != nil {
		return IdleStatus{}, err
	}
	after := b.idleAfter(c)
	s := IdleStatus{Desktop: true, After: after.Seconds(), Grace: b.grace.Seconds()}
	if after <= 0 {
		return s, nil
	}
	b.readIdle(c, after, &s)
	if s.ClosesIn != nil || s.Closed { // a page asks often, and rarely needs this
		state, err := b.cluster.MemberState(c)
		s.Released = err == nil && state.Ephemeral
	}
	return s, nil
}

func (b *Broker) readIdle(c MemberClaim, after time.Duration, s *IdleStatus) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := b.presence[presenceKey(c.Member.Namespace, c.Member.Name)]
	if p == nil {
		return
	}
	s.Closed = p.closedIdle
	used, known := p.lastUse()
	if p.conns == 0 || !known {
		return
	}
	used = latest(used, c.AcquiredAt)
	from := func(at time.Time) *float64 {
		seconds := max(0, at.Sub(b.now()).Seconds())
		return &seconds
	}
	if p.noticed(used) {
		s.ClosesIn = from(p.noticeAt.Add(IdleNotice))
	} else {
		s.NoticeIn = from(used.Add(after))
	}
}

// Active says that somebody is at a page with a console of the desktop, for
// example because they answered the notice.
func (b *Broker) Active(a Actor, ref MemberRef) (IdleStatus, error) {
	if _, err := b.authorize(a, ref); err != nil {
		return IdleStatus{}, err
	}
	b.mu.Lock()
	if p := b.presence[presenceKey(ref.Namespace, ref.Name)]; p != nil && p.conns > 0 {
		// Later than the notice, also if both are in the same moment.
		p.used, p.noticeAt = latest(p.used, b.now().UTC()), time.Time{}
	}
	b.mu.Unlock()
	return b.Idle(a, ref)
}

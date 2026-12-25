package vdi

import "time"

// Idle time (#957). A console can tell the broker when a key or the mouse was
// last used. The relay of the console finds that out (pkg/consoleinput).

// Console is one open console of a desktop.
type Console struct {
	// LastInput returns when a key or the mouse was last used in it, or the zero
	// time if that has not happened. known is false for a console that cannot
	// be measured. The desktop then counts as used. Nil: never known.
	LastInput func() (at time.Time, known bool)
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
	// one closed that had a later input.
	used time.Time
}

// opened counts as use: somebody asked for the console.
func (p *idlePresence) opened(c *Console, now time.Time) {
	if p.consoles == nil {
		p.consoles = map[*Console]struct{}{}
	}
	p.consoles[c] = struct{}{}
	p.used = latest(p.used, now.UTC())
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

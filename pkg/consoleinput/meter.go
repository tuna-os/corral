// Package consoleinput finds out when a person last used a console. A Meter
// reads along with what a console's client sends to the guest, and notes the
// time of the last key or mouse event. It reads a copy: it never changes, delays
// or holds back what is relayed.
//
// A client also sends messages that nobody typed: requests for the next
// picture, acknowledgements, the state of Caps Lock when its window gets the
// focus. They do not count.
//
// A Meter that meets something it does not understand stops for good, and
// LastInput then says that it does not know. A caller must take that for a
// console in use. The other way round, a damaged stream would look like a
// person who is away.
package consoleinput

import (
	"sync"
	"time"
)

// maxPartial is how long a message may stay incomplete. A client sends a
// message in one go. If the rest does not come, the length was not what it
// seemed, and everything after it, keys too, would pass for its rest.
const maxPartial = time.Minute

// parser takes the next bytes of a stream, in pieces of any size.
type parser interface {
	// feed reads p. It returns false if it does not understand the stream.
	feed(m *Meter, p []byte) bool
	// partial reports that the last message is not complete.
	partial() bool
}

// Meter measures one console. It is an io.Writer that never fails, so that it
// can sit behind an io.TeeReader. It is safe for concurrent use.
type Meter struct {
	now func() time.Time

	mu     sync.Mutex
	parser parser // nil when the console cannot be measured
	last   time.Time
	began  time.Time // when the incomplete message began
	at     time.Time // the time of the current Write
}

func newMeter(now func() time.Time, p parser) *Meter { return &Meter{now: now, parser: p} }

// Write reads p, which the client sent. It always takes all of it.
func (m *Meter) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.parser == nil || len(p) == 0 {
		return len(p), nil
	}
	m.at = m.now()
	if m.stuck() || !m.feed(p) {
		m.parser = nil
		return len(p), nil
	}
	switch {
	case !m.parser.partial():
		m.began = time.Time{}
	case m.began.IsZero():
		m.began = m.at
	}
	return len(p), nil
}

// feed keeps a mistake in a parser from ending the server.
func (m *Meter) feed(p []byte) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return m.parser.feed(m, p)
}

func (m *Meter) stuck() bool { return !m.began.IsZero() && m.at.Sub(m.began) > maxPartial }

// input notes a key or mouse event, now.
func (m *Meter) input() { m.last = m.at }

// LastInput returns when a key or the mouse was last used; the time is zero if
// that has not happened yet. known is false if the console cannot be measured,
// and then stays false.
func (m *Meter) LastInput() (at time.Time, known bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.at = m.now()
	if m.parser == nil || m.stuck() {
		m.parser = nil
		return time.Time{}, false
	}
	if t, ok := m.parser.(*terminal); ok && t.since.After(m.last) {
		return t.since, true
	}
	return m.last, true
}

// collector gathers the bytes that a message needs, however they arrive.
type collector struct {
	buf  []byte
	skip int // bytes to pass over before the next message
}

// take moves bytes from p until buf has n of them. It returns the rest of p, and
// whether buf is complete.
func (c *collector) take(p []byte, n int) ([]byte, bool) {
	if k := min(n-len(c.buf), len(p)); k > 0 {
		c.buf = append(c.buf, p[:k]...)
		p = p[k:]
	}
	return p, len(c.buf) >= n
}

// pass goes over the bytes to skip, and returns what comes after them.
func (c *collector) pass(p []byte) []byte {
	k := min(c.skip, len(p))
	c.skip -= k
	return p[k:]
}

func (c *collector) partial() bool { return len(c.buf) > 0 || c.skip > 0 }

package consoleinput

import (
	"bytes"
	"encoding/binary"
	"time"
)

// NewRFB measures a VNC console (RFC 6143), with the extra messages that noVNC
// and QEMU know. The stream must start at the client's version.
//
// Only version 3.7 and later can be measured, without a password or with the
// classic one: with 3.3, the server alone decides what the client sends next,
// and the other kinds of sign-in may encrypt the rest.
func NewRFB(now func() time.Time) *Meter {
	return newMeter(now, &rfb{next: (*rfb).version, need: 12})
}

// maxCutText is the largest clipboard that a client is expected to send. A
// greater length is damage.
const maxCutText = 64 << 20

type rfb struct {
	collector
	need int
	// next reads buf, which has need bytes.
	next func(*rfb, *Meter) bool

	pointer    [5]byte // buttons and position of the last pointer event
	hasPointer bool
}

func (r *rfb) feed(m *Meter, p []byte) bool {
	for p = r.pass(p); len(p) > 0; p = r.pass(p) {
		var complete bool
		if p, complete = r.take(p, r.need); complete && !r.next(r, m) {
			return false
		}
	}
	return true
}

// expect ends the message in buf. The next thing has need bytes.
func (r *rfb) expect(need int, next func(*rfb, *Meter) bool) bool {
	r.buf, r.need, r.next = r.buf[:0], need, next
	return true
}

// want asks for more of the message in buf.
func (r *rfb) want(need int, next func(*rfb, *Meter) bool) bool {
	r.need, r.next = need, next
	return true
}

func (r *rfb) version(*Meter) bool {
	if !bytes.Equal(r.buf, []byte("RFB 003.008\n")) && !bytes.Equal(r.buf, []byte("RFB 003.007\n")) {
		return false
	}
	return r.expect(1, (*rfb).security)
}

func (r *rfb) security(*Meter) bool {
	switch r.buf[0] {
	case 1: // none
		return r.expect(1, (*rfb).clientInit)
	case 2: // the classic password: the answer to the server's challenge
		return r.expect(16, func(r *rfb, _ *Meter) bool { return r.expect(1, (*rfb).clientInit) })
	}
	return false
}

func (r *rfb) clientInit(*Meter) bool { return r.buf[0] <= 1 && r.message() }

func (r *rfb) message() bool { return r.expect(1, (*rfb).kind) }

// The rest of a message, after a head whose fields say how long it is.
func (r *rfb) rest(n int) bool {
	r.skip = n
	return r.message()
}

func (r *rfb) kind(*Meter) bool {
	switch r.buf[0] {
	case 0: // SetPixelFormat
		return r.rest(19)
	case 2: // SetEncodings
		return r.want(4, func(r *rfb, _ *Meter) bool { return r.rest(4 * int(binary.BigEndian.Uint16(r.buf[2:]))) })
	case 3: // FramebufferUpdateRequest
		return r.rest(9)
	case 4: // KeyEvent
		return r.want(8, (*rfb).key)
	case 5: // PointerEvent
		return r.want(6, (*rfb).pointerEvent)
	case 6: // ClientCutText
		return r.want(8, (*rfb).cutText)
	case 150: // EnableContinuousUpdates
		return r.rest(9)
	case 248: // ClientFence
		return r.want(9, func(r *rfb, _ *Meter) bool { return r.buf[8] <= 64 && r.rest(int(r.buf[8])) })
	case 250: // xvp
		return r.rest(3)
	case 251: // SetDesktopSize
		return r.want(8, func(r *rfb, _ *Meter) bool { return r.rest(16 * int(r.buf[6])) })
	case 255: // QEMU
		return r.want(2, (*rfb).qemu)
	}
	return false
}

func (r *rfb) key(m *Meter) bool {
	if r.buf[1] > 1 {
		return false
	}
	m.input()
	return r.message()
}

// pointerEvent counts a movement, a button or the wheel, which is a button. The
// same event again is not from a hand.
func (r *rfb) pointerEvent(m *Meter) bool {
	now := [5]byte(r.buf[1:])
	if !r.hasPointer || now != r.pointer {
		m.input()
	}
	r.pointer, r.hasPointer = now, true
	return r.message()
}

// cutText is the clipboard. A negative length marks the extended format.
func (r *rfb) cutText(*Meter) bool {
	n := int64(int32(binary.BigEndian.Uint32(r.buf[4:])))
	if n < 0 {
		n = -n
	}
	return n <= maxCutText && r.rest(int(n))
}

func (r *rfb) qemu(*Meter) bool {
	switch r.buf[1] {
	case 0: // a key with its scan code
		return r.want(12, func(r *rfb, m *Meter) bool {
			if binary.BigEndian.Uint16(r.buf[2:]) > 1 {
				return false
			}
			m.input()
			return r.message()
		})
	case 1: // sound: on, off, or the format
		return r.want(4, func(r *rfb, _ *Meter) bool {
			switch binary.BigEndian.Uint16(r.buf[2:]) {
			case 0, 1:
				return r.message()
			case 2:
				return r.rest(6)
			}
			return false
		})
	}
	return false
}

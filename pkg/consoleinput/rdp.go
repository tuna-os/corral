package consoleinput

import (
	"encoding/binary"
	"time"
)

// NewRDP measures an RDP console ([MS-RDPBCGR]). The stream is what the client
// sends inside TLS, from its first byte: the sign-in of network level
// authentication, if there is one, and then the MCS connect request. Corral has
// that only for RDP in the browser, where it ends TLS itself (docs/adr/0002).
//
// Input comes in two forms. IronRDP uses fast-path; the older slow-path is an
// ordinary message on the session's own channel. RDP's old encryption, and
// compression, end the measuring. So does anything on a dynamic channel that is
// not about the picture: touch and pen come that way, and would not be seen.
func NewRDP(now func() time.Time) *Meter { return newMeter(now, &rdp{need: 2}) }

type rdp struct {
	collector
	need  int
	phase rdpPhase

	io       uint16          // the channel of the session itself
	channels map[uint16]bool // the others, and whether each is drdynvc
	mouse    [4]byte         // the last position of the mouse
	hasMouse bool
}

type rdpPhase int

const (
	rdpSignIn   rdpPhase = iota // network level authentication, or nothing
	rdpConnect                  // MCS channels, until the client says who it is
	rdpSettings                 // licence and capabilities
	rdpActive                   // the session runs
)

// maxSignIn is the largest message of network level authentication. A Kerberos
// ticket can be some tens of kilobytes.
const maxSignIn = 128 << 10

func (r *rdp) feed(m *Meter, p []byte) bool {
	for len(p) > 0 {
		var complete bool
		if p, complete = r.take(p, r.need); !complete {
			return true
		}
		size, ok := r.size()
		if !ok {
			return false
		}
		if size > len(r.buf) {
			r.need = size
			continue
		}
		if !r.packet(m, r.buf) {
			return false
		}
		r.buf, r.need = r.buf[:0], 2
	}
	return true
}

// size is how many bytes buf needs: the size of the packet, or of a longer head
// that says it.
func (r *rdp) size() (int, bool) {
	b := r.buf
	switch {
	case r.phase == rdpSignIn && b[0] == 0x30: // a DER sequence
		n := int(b[1])
		if n < 0x80 {
			return 2 + n, true
		}
		k := n & 0x7f
		if k == 0 || k > 3 {
			return 0, false
		}
		if len(b) < 2+k {
			return 2 + k, true
		}
		n = 0
		for _, c := range b[2 : 2+k] {
			n = n<<8 | int(c)
		}
		return 2 + k + n, n <= maxSignIn
	case b[0] == 3: // TPKT
		if len(b) < 4 {
			return 4, true
		}
		n := int(binary.BigEndian.Uint16(b[2:]))
		return n, n > 4+3
	case b[0]&3 == 0 && r.phase == rdpActive: // fast-path
		if b[1]&0x80 == 0 {
			return int(b[1]), b[1] > 2
		}
		if len(b) < 3 {
			return 3, true
		}
		n := int(b[1]&0x7f)<<8 | int(b[2])
		return n, n > 3
	}
	return 0, false
}

func (r *rdp) packet(m *Meter, b []byte) bool {
	switch {
	case b[0] == 0x30 && r.phase == rdpSignIn:
		return true
	case b[0] != 3:
		return r.fastPath(m, b)
	}
	// X.224 data: a header of two bytes, and the end mark.
	if b[4] != 2 || b[5] != 0xf0 || b[6] != 0x80 {
		return false
	}
	return r.mcs(m, b[7:])
}

func (r *rdp) mcs(m *Meter, b []byte) bool {
	if r.phase == rdpSignIn { // Connect-Initial
		r.phase = rdpConnect
		return len(b) > 2 && b[0] == 0x7f && b[1] == 0x65
	}
	if len(b) == 0 {
		return false
	}
	switch b[0] >> 2 {
	case 1, 10, 14: // erect domain, attach user, join a channel
		return r.phase == rdpConnect
	case 8: // disconnect
		return true
	case 25: // send data
		return r.sendData(m, b)
	}
	return false
}

// sendData unpacks a message on a channel: 64, initiator, channel, priority,
// and the length in one or two bytes.
func (r *rdp) sendData(m *Meter, b []byte) bool {
	if len(b) < 7 {
		return false
	}
	channel, size, data := binary.BigEndian.Uint16(b[3:]), int(b[6]), b[7:]
	if size&0x80 != 0 {
		if size&0x40 != 0 || len(data) == 0 { // in fragments, which nobody sends
			return false
		}
		size, data = size&0x3f<<8|int(data[0]), data[1:]
	}
	if size != len(data) {
		return false
	}
	switch {
	case r.phase == rdpConnect: // the first message says who the client is
		r.io, r.phase = channel, rdpSettings
		flags, ok := securityFlags(data)
		return ok && flags&secInfo != 0
	case channel == r.io:
		return r.session(m, data)
	}
	return r.channel(channel, data)
}

// The flags of a basic security header.
const (
	secTransport  = 0x0004 // the answer about a second connection over UDP
	secEncrypt    = 0x0008
	secInfo       = 0x0040
	secLicence    = 0x0080
	secAutoDetect = 0x2000 // the answer to a measurement of the network
)

// securityFlags reads the header that some messages have in front. ok is false
// if the message is encrypted.
func securityFlags(b []byte) (flags uint16, ok bool) {
	if len(b) < 4 {
		return 0, false
	}
	flags = binary.LittleEndian.Uint16(b)
	return flags, flags&secEncrypt == 0
}

// session reads a message on the session's own channel.
func (r *rdp) session(m *Meter, b []byte) bool {
	const confirmActive, data = 0x13, 0x17
	if len(b) >= 6 && int(binary.LittleEndian.Uint16(b)) == len(b) {
		switch binary.LittleEndian.Uint16(b[2:]) & 0xff {
		case confirmActive:
			r.phase = rdpActive
			return true
		case data:
			return r.phase == rdpActive && r.slowPath(m, b)
		}
	}
	flags, ok := securityFlags(b)
	return ok && flags&(secLicence|secAutoDetect|secTransport) != 0 && flags&secInfo == 0
}

// slowPath reads a share data message. Most of them the client sends by itself.
func (r *rdp) slowPath(m *Meter, b []byte) bool {
	const compressed = 0x20
	if len(b) < 18 || b[15]&compressed != 0 {
		return false
	}
	switch b[14] {
	case 20, 31, 39: // control, synchronize, fonts: the start of the session
	case 33, 35, 36: // draw again, stop drawing, end the session
	case 43, 44, 46, 48, 49: // caches of pictures
	case 56: // frame acknowledgement
	case 28:
		return r.slowInput(m, b[18:])
	default:
		return false
	}
	return true
}

func (r *rdp) slowInput(m *Meter, b []byte) bool {
	const size = 12
	if len(b) < 4 || len(b) != 4+size*int(binary.LittleEndian.Uint16(b)) {
		return false
	}
	for b = b[4:]; len(b) > 0; b = b[size:] {
		switch binary.LittleEndian.Uint16(b[4:]) { // after the time
		case 0, 2: // the state of Caps Lock and its like, and nothing
		case 4, 5, 0x8002: // key, character, more mouse buttons
			m.input()
		case 0x8001:
			r.mouseEvent(m, b[6:12])
		case 0x8004:
			relativeMouse(m, b[6:12])
		default:
			return false
		}
	}
	return true
}

// fastPathSizes has the size of each kind of event: key, mouse, more mouse
// buttons, synchronize, character, relative mouse, and the time of a picture.
var fastPathSizes = [...]int{1, 6, 6, 0, 2, 6, 4}

func (r *rdp) fastPath(m *Meter, b []byte) bool {
	const encrypted = 0xc0
	if b[0]&encrypted != 0 {
		return false
	}
	head := 2
	if b[1]&0x80 != 0 {
		head = 3
	}
	events := int(b[0]>>2) & 0xf
	if events == 0 {
		events, head = int(b[head]), head+1
	}
	b = b[head:]
	for ; events > 0; events-- {
		if len(b) == 0 {
			return false
		}
		code := b[0] >> 5
		if int(code) >= len(fastPathSizes) || len(b) < 1+fastPathSizes[code] {
			return false
		}
		size := fastPathSizes[code]
		event := b[1 : 1+size]
		switch code {
		case 0, 2, 4: // key, more mouse buttons, character
			m.input()
		case 1:
			r.mouseEvent(m, event)
		case 5:
			relativeMouse(m, event)
		}
		// The rest is not from a person: the state of Caps Lock and its like,
		// and the times of pictures.
		b = b[1+size:]
	}
	return len(b) == 0
}

const mouseMoved = 0x0800

// mouseEvent counts a button, the wheel, and a movement to another place. A
// browser also reports a movement when only the page has changed.
func (r *rdp) mouseEvent(m *Meter, b []byte) {
	at := [4]byte(b[2:6])
	if binary.LittleEndian.Uint16(b) != mouseMoved || !r.hasMouse || at != r.mouse {
		m.input()
	}
	r.mouse, r.hasMouse = at, true
}

func relativeMouse(m *Meter, b []byte) {
	if binary.LittleEndian.Uint16(b) != mouseMoved || binary.LittleEndian.Uint32(b[2:]) != 0 {
		m.input()
	}
}

// channel reads a message on another channel than the session's own: clipboard,
// sound, files, and drdynvc, which carries more channels inside. Only on those
// can there be input.
func (r *rdp) channel(id uint16, b []byte) bool {
	const maxChannels = 64
	dynamic, seen := r.channels[id]
	if !seen {
		if len(r.channels) >= maxChannels {
			return false
		}
		if r.channels == nil {
			r.channels = map[uint16]bool{}
		}
		// The client's first message on drdynvc is always its version, and no
		// other channel begins with these bytes.
		dynamic = len(b) == 12 && binary.LittleEndian.Uint32(b) == 4 && b[8] == 0x50 && b[9] == 0 && b[11] == 0
		r.channels[id] = dynamic
	}
	return !dynamic || r.dynamic(b)
}

// dynamic reads a message on drdynvc.
func (r *rdp) dynamic(b []byte) bool {
	const whole, compressed = 3, 0x00200000
	if len(b) < 9 {
		return false
	}
	flags, b := binary.LittleEndian.Uint32(b[4:]), b[8:]
	if flags&whole != whole || flags&compressed != 0 {
		return false
	}
	switch b[0] >> 4 {
	case 1, 4, 5, 9: // open, close, version, and the answer about UDP
		return true
	case 3:
		idSize := 1 << (b[0] & 3) // 1, 2 or 4 bytes
		return idSize <= 4 && len(b) > 1+idSize && aboutPicture(b[1+idSize:])
	}
	return false
}

// aboutPicture reports whether a message on a dynamic channel is one that
// belongs to the picture: a new size of the desktop, or one of the client's
// messages of the graphics channel.
func aboutPicture(b []byte) bool {
	if len(b) < 8 || int64(binary.LittleEndian.Uint32(b[4:])) != int64(len(b)) {
		return false
	}
	switch binary.LittleEndian.Uint32(b) & 0xffff {
	case 2: // DISPLAYCONTROL_PDU_TYPE_MONITOR_LAYOUT
		return b[2] == 0 && b[3] == 0
	case 0x0d, 0x10, 0x12, 0x16: // acknowledgements, cached pictures, versions
		return true
	}
	return false
}

package consoleinput

import (
	"bytes"
	"time"
)

// NewTerminal measures a terminal. What it sends is what somebody types, with
// one exception: xterm.js answers a program that asks for the position of the
// cursor, the colours or the kind of terminal, and it reports the focus of the
// window if the program wants that. A program can ask every second.
//
// Every stream can be measured: what is not such an answer is input.
func NewTerminal(now func() time.Time) *Meter { return newMeter(now, &terminal{}) }

const (
	// maxAnswer is longer than each answer of xterm.js.
	maxAnswer = 256
	// answerTime is how long an answer may take to arrive. After Alt+] a person
	// can type for an hour before something ends the "answer".
	answerTime = 2 * time.Second

	esc = 0x1b
	bel = 0x07
)

type terminal struct {
	// buf is what may be the beginning of an answer. It counts as input, at
	// since, until it turns out to be one.
	buf          []byte
	began, since time.Time
}

func (t *terminal) partial() bool { return false } // LastInput looks at since

func (t *terminal) feed(m *Meter, p []byte) bool {
	for _, b := range p {
		if len(t.buf) == 0 && b != esc {
			m.input()
			continue
		}
		if len(t.buf) == 0 {
			t.began = m.at
		}
		t.buf = append(t.buf, b)
		t.since = m.at
		switch t.look(m.at) {
		case answer:
			t.buf, t.since = t.buf[:0], time.Time{}
		case typed:
			m.input()
			t.buf, t.since = t.buf[:0], time.Time{}
			if b == esc { // it may begin an answer of its own
				t.buf, t.began, t.since = append(t.buf, b), m.at, m.at
			}
		}
	}
	return true
}

type verdict int

const (
	unclear verdict = iota
	typed
	answer
)

// look decides what buf is, after each byte.
func (t *terminal) look(now time.Time) verdict {
	if len(t.buf) > maxAnswer || now.Sub(t.began) > answerTime {
		return typed
	}
	if len(t.buf) < 2 {
		return unclear
	}
	last := t.buf[len(t.buf)-1]
	switch t.buf[1] {
	case '[':
		switch {
		case len(t.buf) == 2 || last >= 0x20 && last < 0x40:
			return unclear
		case isReport(t.buf[2:len(t.buf)-1], last):
			return answer
		}
		return typed
	case ']', 'P': // a string, which ends with BEL or ESC \
		if last == bel || last == '\\' && t.buf[len(t.buf)-2] == esc {
			return answer
		}
		return unclear
	}
	return typed
}

// isReport reports whether ESC [ params final is an answer of the terminal and
// not a key.
func isReport(params []byte, final byte) bool {
	switch final {
	case 'I', 'O': // focus in, focus out
		return len(params) == 0
	case 'c', 'n', 't': // the kind of terminal, its status, its size
		return len(params) > 0
	case 'y': // a mode
		return bytes.HasSuffix(params, []byte("$"))
	case 'R': // the position of the cursor, or F3 with Shift, Alt or Ctrl
		isKey := len(params) == 3 && bytes.HasPrefix(params, []byte("1;")) && params[2] > '1'
		return bytes.IndexByte(params, ';') > 0 && !isKey
	}
	return false
}

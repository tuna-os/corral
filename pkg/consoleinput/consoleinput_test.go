package consoleinput

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type newFunc func(func() time.Time) *Meter

// piece is what came in one read, with the time since t0.
type piece struct {
	at   time.Duration
	data []byte
}

func recording(t testing.TB, name string) []piece {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var out []piece
	for line := range strings.Lines(string(raw)) {
		if strings.HasPrefix(line, "#") {
			continue
		}
		var ms int
		var text string
		if _, err := fmt.Sscanf(line, "%d %s", &ms, &text); err != nil {
			t.Fatalf("%s: %q: %v", name, line, err)
		}
		data, err := hex.DecodeString(text)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, piece{time.Duration(ms) * time.Millisecond, data})
	}
	return out
}

// inputs plays a stream and returns when the meter saw input, as milliseconds.
// Each piece is cut up by cut.
func inputs(t testing.TB, m *Meter, c *clock, stream []piece, cut func([]byte) [][]byte) []int {
	t.Helper()
	var out []int
	last, _ := m.LastInput()
	for _, p := range stream {
		c.t = t0.Add(p.at)
		for _, part := range cut(p.data) {
			if n, err := m.Write(part); n != len(part) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
		at, known := m.LastInput()
		if !known {
			t.Fatalf("not understood at %v: %x", p.at, p.data)
		}
		if !at.Equal(last) {
			out = append(out, int(at.Sub(t0).Milliseconds()))
			last = at
		}
	}
	return out
}

func whole(b []byte) [][]byte { return [][]byte{b} }

func single(b []byte) [][]byte {
	var out [][]byte
	for i := range b {
		out = append(out, b[i:i+1])
	}
	return out
}

func random(r *rand.Rand) func([]byte) [][]byte {
	return func(b []byte) (out [][]byte) {
		for len(b) > 0 {
			n := 1 + r.IntN(len(b))
			out, b = append(out, b[:n]), b[n:]
		}
		return out
	}
}

// recordings are what real clients sent, and when a person did something.
var recordings = []struct {
	file  string
	meter newFunc
	want  []int
}{
	{"novnc-qemu.txt", NewRFB, []int{3043, 3099, 3101, 3153, 3156, 3207, 4720, 4731, 4734, 4759}},
	{"ironrdp-xrdp.txt", NewRDP, []int{4103, 4186, 4187, 4268, 5777, 5793, 6298, 6301, 6308}},
	{"xterm.txt", NewTerminal, []int{5002, 5163, 5316, 5470, 5625, 5789, 5951, 6115, 6274, 6442}},
}

func TestRecordings_OnlyKeysAndMouseCount(t *testing.T) {
	for _, rec := range recordings {
		stream := recording(t, rec.file)
		cuts := map[string]func([]byte) [][]byte{"whole": whole, "single bytes": single}
		for seed := range uint64(50) {
			cuts[fmt.Sprintf("random %d", seed)] = random(rand.New(rand.NewPCG(seed, 1)))
		}
		for name, cut := range cuts {
			c := &clock{t: t0}
			if got := inputs(t, rec.meter(c.now), c, stream, cut); fmt.Sprint(got) != fmt.Sprint(rec.want) {
				t.Errorf("%s, %s: input at %v, want %v", rec.file, name, got, rec.want)
			}
		}
	}
}

// Several messages can also come in one read.
func TestRecordings_JoinedPieces(t *testing.T) {
	for _, rec := range recordings {
		r := rand.New(rand.NewPCG(7, 7))
		var all []byte
		for _, p := range recording(t, rec.file) {
			all = append(all, p.data...)
		}
		for range 100 {
			c := &clock{t: t0}
			m := rec.meter(c.now)
			got := inputs(t, m, c, []piece{{time.Second, all}}, random(r))
			if len(got) != 1 || got[0] != 1000 {
				t.Fatalf("%s: input at %v", rec.file, got)
			}
		}
	}
}

// The relay gets the same bytes, whatever the meter thinks of them.
func TestMeter_DoesNotChangeTheStream(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for _, rec := range recordings {
		var sent []byte
		for _, p := range recording(t, rec.file) {
			sent = append(sent, p.data...)
		}
		noise := make([]byte, 4096)
		for i := range noise {
			noise[i] = byte(r.Uint32())
		}
		for _, in := range [][]byte{sent, noise, append(bytes.Clone(sent), noise...)} {
			var relayed bytes.Buffer
			before := bytes.Clone(in)
			if _, err := io.Copy(&relayed, io.TeeReader(bytes.NewReader(in), rec.meter(time.Now))); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(relayed.Bytes(), before) {
				t.Fatalf("%s: the relayed bytes differ", rec.file)
			}
		}
	}
}

// A lost or a changed byte must never look like a person who is away: either
// the meter says that it does not know, or it still sees the keys that come.
func TestDamage_NeverHidesInput(t *testing.T) {
	keys := map[string][]byte{
		"novnc-qemu.txt":   unhex("ff0000010000006c00000026"),
		"ironrdp-xrdp.txt": unhex("0404001e"),
		"xterm.txt":        []byte("a"),
	}
	r := rand.New(rand.NewPCG(9, 9))
	for _, rec := range recordings {
		var all []byte
		for _, p := range recording(t, rec.file) {
			all = append(all, p.data...)
		}
		if rec.file == "ironrdp-xrdp.txt" {
			all = all[:len(all)-41] // without the end of the session
		}
		for i := range 3000 {
			damaged := bytes.Clone(all)
			at := r.IntN(len(damaged))
			if i%2 == 0 {
				damaged = append(damaged[:at], damaged[at+1:]...)
			} else {
				damaged[at] ^= byte(1 + r.IntN(255))
			}
			c := &clock{t: t0}
			m := rec.meter(c.now)
			_, _ = m.Write(damaged)
			// Somebody types for five minutes.
			var typed time.Time
			for range 300 {
				c.t = c.t.Add(time.Second)
				typed = c.t
				_, _ = m.Write(keys[rec.file])
			}
			last, known := m.LastInput()
			if known && typed.Sub(last) > maxPartial {
				t.Fatalf("%s: byte %d damaged: input at %v is not seen, the last is %v", rec.file, at, typed, last)
			}
		}
	}
}

func TestUnknown_IsForGood(t *testing.T) {
	c := &clock{t: t0}
	m := NewRFB(c.now)
	_, _ = m.Write([]byte("GET / HTTP/1.1\r\n"))
	if _, known := m.LastInput(); known {
		t.Fatal("measured something that is not VNC")
	}
	for _, p := range recording(t, "novnc-qemu.txt") {
		_, _ = m.Write(p.data)
	}
	if _, known := m.LastInput(); known {
		t.Fatal("the meter came back")
	}
}

func TestStuck_ALongMessageThatDoesNotEnd(t *testing.T) {
	for name, tail := range map[string]string{"clipboard": "0600000000100000", "half a key": "0401"} {
		c := &clock{t: t0}
		m := NewRFB(c.now)
		_, _ = m.Write(append([]byte("RFB 003.008\n\x01\x01"), unhex(tail)...))
		c.t = c.t.Add(maxPartial)
		if _, known := m.LastInput(); !known {
			t.Fatalf("%s: gave up too early", name)
		}
		c.t = c.t.Add(time.Second)
		if _, known := m.LastInput(); known {
			t.Fatalf("%s: what comes now can be keys, and nobody sees them", name)
		}
	}
}

func TestPanicInAParser_DoesNotReachTheRelay(t *testing.T) {
	m := newMeter(time.Now, broken{})
	if n, err := m.Write([]byte("abc")); n != 3 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if _, known := m.LastInput(); known {
		t.Fatal("a broken parser measures")
	}
}

type broken struct{}

func (broken) feed(*Meter, []byte) bool { panic("a mistake") }
func (broken) partial() bool            { return false }

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

type message struct {
	name  string
	data  []byte
	known bool
	input bool
}

// check sends each message to a fresh meter that has seen start.
func check(t *testing.T, meter newFunc, start []byte, messages []message) {
	t.Helper()
	for _, msg := range messages {
		c := &clock{t: t0}
		m := meter(c.now)
		_, _ = m.Write(start)
		if last, known := m.LastInput(); !known || !last.IsZero() {
			t.Fatalf("after the start: %v, %v", last, known)
		}
		c.t = c.t.Add(time.Second)
		_, _ = m.Write(msg.data)
		last, known := m.LastInput()
		if known != msg.known || known && last.IsZero() == msg.input {
			t.Errorf("%s: input at %v, known %v; want input %v, known %v", msg.name, last, known, msg.input, msg.known)
		}
		if known && m.parser.partial() {
			t.Errorf("%s: the message has no end", msg.name)
		}
	}
}

func TestRFB_Messages(t *testing.T) {
	start := []byte("RFB 003.008\n\x01\x01")
	check(t, NewRFB, start, []message{
		{"key", unhex("0401000000000061"), true, true},
		{"key up", unhex("0400000000000061"), true, true},
		{"pointer", unhex("050000100010"), true, true},
		{"QEMU key", unhex("ff00 0001 00000061 0000001e"), true, true},
		{"QEMU sound on", unhex("ff01 0000"), true, false},
		{"QEMU sound format", unhex("ff01 0002 03 02 0000ac44"), true, false},
		{"pixel format", append(unhex("00000000"), make([]byte, 16)...), true, false},
		{"encodings", unhex("02000002 00000000 00000001"), true, false},
		{"no encodings", unhex("02000000"), true, false},
		{"picture please", unhex("03010000000002d00190"), true, false},
		{"clipboard", append(unhex("06000000 00000005"), "\x04\x01\x05\x05\x05"...), true, false},
		{"extended clipboard", unhex("06000000 fffffffc 01020304"), true, false},
		{"huge clipboard", unhex("06000000 7fffffff"), false, false},
		{"lowest clipboard length", unhex("06000000 80000000"), false, false},
		{"continuous updates", unhex("96010000000002d00190"), true, false},
		{"fence", unhex("f8000000 00000001 02 abcd"), true, false},
		{"xvp", unhex("fa000102"), true, false},
		{"new size", append(unhex("fb00 0320 0258 01 00"), make([]byte, 16)...), true, false},
		{"old colour map", unhex("0100"), false, false},
		{"unknown", unhex("7b"), false, false},
		{"key with a strange flag", unhex("0407000000000061"), false, false},
	})
}

func TestRFB_Handshake(t *testing.T) {
	for _, tc := range []struct {
		name, start string
		known       bool
	}{
		{"3.8, no password", "RFB 003.008\n\x01\x01", true},
		{"3.7, no password", "RFB 003.007\n\x01\x00", true},
		{"classic password", "RFB 003.008\n\x020123456789abcdef\x01", true},
		{"3.3, where only the server says what comes", "RFB 003.003\n\x01", false},
		{"VeNCrypt", "RFB 003.008\n\x13", false},
		{"Tight", "RFB 003.008\n\x10", false},
		{"strange init", "RFB 003.008\n\x01\x09", false},
	} {
		m := NewRFB(func() time.Time { return t0 })
		_, _ = m.Write([]byte(tc.start))
		if last, known := m.LastInput(); known != tc.known || !last.IsZero() {
			t.Errorf("%s: known = %v, input at %v", tc.name, known, last)
		}
	}
}

func TestRFB_TheSamePointerEventAgainIsNotInput(t *testing.T) {
	c := &clock{t: t0}
	m := NewRFB(c.now)
	stream := []piece{
		{0, []byte("RFB 003.008\n\x01\x01")},
		{1 * time.Second, unhex("050000100010")},
		{2 * time.Second, unhex("050000100010")},
		{3 * time.Second, unhex("050000100011")},
		{4 * time.Second, unhex("050100100011")},
		{5 * time.Second, unhex("050100100011")},
	}
	if got := fmt.Sprint(inputs(t, m, c, stream, whole)); got != "[1000 3000 4000]" {
		t.Fatalf("input at %s", got)
	}
}

// rdpStart is the recorded session up to the point where it runs.
func rdpStart(t testing.TB) []byte {
	var out []byte
	for _, p := range recording(t, "ironrdp-xrdp.txt") {
		if p.at < time.Second {
			out = append(out, p.data...)
		}
	}
	return out
}

// on wraps data as a client does on a channel.
func on(channel uint16, data []byte) []byte {
	b := binary.BigEndian.AppendUint16([]byte{2, 0xf0, 0x80, 0x64, 0, 5}, channel)
	b = binary.BigEndian.AppendUint16(append(b, 0x70), uint16(len(data))|0x8000)
	b = append(b, data...)
	return append(binary.BigEndian.AppendUint16([]byte{3, 0}, uint16(len(b)+4)), b...)
}

// virtual wraps data as one message of a static channel.
func virtual(channel uint16, data []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(data)))
	return on(channel, append(binary.LittleEndian.AppendUint32(b, 3), data...))
}

// share is a share data message of the kind.
func share(kind, compression byte, body []byte) []byte {
	b := binary.LittleEndian.AppendUint16(nil, uint16(18+len(body)))
	b = append(b, 0x17, 0, 0xee, 3, 0xea, 3, 1, 0, 0, 1, 0, 0, kind, compression, 0, 0)
	return on(1003, append(b, body...))
}

func slowInput(events string) []byte {
	b := unhex(events)
	return share(28, 0, append([]byte{byte(len(b) / 12), 0, 0, 0}, b...))
}

func TestRDP_Messages(t *testing.T) {
	check(t, NewRDP, rdpStart(t), []message{
		{"fast-path key", unhex("0404001e"), true, true},
		{"fast-path key, long length", unhex("048005001e"), true, true},
		{"fast-path character", unhex("0405806100"), true, true},
		{"fast-path button", unhex("0409200010 10001000"), true, true},
		{"fast-path more buttons", unhex("0409400100 10001000"), true, true},
		{"fast-path relative", unhex("0409a00008 01000000"), true, true},
		{"fast-path relative, no movement", unhex("0409a00008 00000000"), true, false},
		{"fast-path synchronize", unhex("040360"), true, false},
		{"fast-path time of a picture", unhex("0407c001020304"), true, false},
		{"fast-path synchronize and key", unhex("08056000 1e"), true, true},
		{"fast-path with its own count", append(unhex("0013 10"), bytes.Repeat([]byte{0x60}, 16)...), true, false},
		{"fast-path, encrypted", unhex("8404001e"), false, false},
		{"fast-path, unknown event", unhex("0403e0"), false, false},
		{"fast-path, too short for its events", unhex("0804001e"), false, false},
		{"fast-path, bytes left", unhex("0405001e00"), false, false},
		{"fast-path without a length", unhex("0400"), false, false},

		{"slow-path key", slowInput("00000000 0400 0000 1e00 0000"), true, true},
		{"slow-path character", slowInput("00000000 0500 0000 6100 0000"), true, true},
		{"slow-path mouse", slowInput("00000000 0180 0008 1000 1000"), true, true},
		{"slow-path more buttons", slowInput("00000000 0280 0100 1000 1000"), true, true},
		{"slow-path relative", slowInput("00000000 0480 0008 0100 0000"), true, true},
		{"slow-path synchronize", slowInput("00000000 0000 0000 0200 0000"), true, false},
		{"slow-path synchronize and key", slowInput("00000000 0000 0000 0200 0000 00000000 0400 0000 1e00 0000"), true, true},
		{"slow-path unknown event", slowInput("00000000 0900 0000 0200 0000"), false, false},
		{"slow-path wrong count", share(28, 0, unhex("0200 0000 00000000 0400 0000 1e00 0000")), false, false},
		{"slow-path compressed", share(28, 0x20, make([]byte, 16)), false, false},

		{"draw again", share(33, 0, make([]byte, 12)), true, false},
		{"stop drawing", share(35, 0, make([]byte, 4)), true, false},
		{"frame acknowledgement", share(56, 0, make([]byte, 4)), true, false},
		{"unknown message", share(99, 0, make([]byte, 4)), false, false},
		{"network measurement", on(1003, unhex("0020 0000 06 01 0000 0000")), true, false},
		{"encrypted", on(1003, unhex("0800 0000 0123456789abcdef")), false, false},
		{"goodbye", unhex("0300000902f0802180"), true, false},

		{"clipboard", virtual(1006, make([]byte, 40)), true, false},
		{"an answer on the message channel", on(1007, unhex("0020 0000 06 01 0000 0000")), true, false},
		{"desktop size", virtual(1005, append(unhex("5000 0300"), 0)), true, false},
		{"broken TPKT", unhex("0300000500"), false, false},
		{"not X.224 data", unhex("0300000802e00000"), false, false},
		{"length of the channel message", unhex("0300000f02f08064000503eb700900"), false, false},
		{"unknown first byte", unhex("0100"), false, false},
	})
}

func TestRDP_DynamicChannels(t *testing.T) {
	// drdynvc gets known by its first message, whatever its number.
	start := append(rdpStart(t), virtual(1021, unhex("50000300"))...)
	sized := func(kind uint32, body int) []byte {
		b := binary.LittleEndian.AppendUint32(nil, kind)
		return append(binary.LittleEndian.AppendUint32(b, uint32(8+body)), make([]byte, body)...)
	}
	data := func(b []byte) []byte { return virtual(1021, append(unhex("3007"), b...)) }
	first := virtual(1021, append(unhex("20 07 10"), make([]byte, 16)...))
	touch := unhex("0300 1a000000 000000000000000000000000000000000000000000000000")
	check(t, NewRDP, start, []message{
		{"open", virtual(1021, unhex("1007 00000000")), true, false},
		{"close", virtual(1021, unhex("4007")), true, false},
		{"desktop size", data(sized(2, 48)), true, false},
		{"desktop size, long number", virtual(1021, append(unhex("31 0701"), sized(2, 48)...)), true, false},
		{"frame acknowledgement", data(sized(0x0d, 12)), true, false},
		{"graphics versions", data(sized(0x12, 30)), true, false},
		{"touch", data(touch), false, false},
		{"touch is ready", data(unhex("0200 10000000 00000000 00000300 0a00")), false, false},
		{"in parts", first, false, false},
		{"compressed", virtual(1021, unhex("7007 e004")), false, false},
		{"something else", data([]byte("hello, world")), false, false},
	})
}

func TestRDP_NetworkLevelAuthentication(t *testing.T) {
	signIn := func(n int) []byte {
		b := []byte{0x30, 0x82, byte(n >> 8), byte(n)}
		return append(b, bytes.Repeat([]byte{0x04}, n)...) // 04 is also the head of a key
	}
	stream := append([]byte{0x30, 3, 1, 2, 3}, signIn(1700)...)
	stream = append(stream, signIn(300)...)
	for _, cut := range []func([]byte) [][]byte{whole, single} {
		c := &clock{t: t0}
		m := NewRDP(c.now)
		got := inputs(t, m, c, []piece{{0, stream}, {0, rdpStart(t)}, {time.Second, unhex("0404001e")}}, cut)
		if fmt.Sprint(got) != "[1000]" {
			t.Fatalf("input at %v", got)
		}
	}
}

func TestRDP_NotFromTheStart(t *testing.T) {
	info := on(1003, append(unhex("4000 0000"), make([]byte, 40)...))
	for name, b := range map[string][]byte{
		"a key first":                   unhex("0404001e"),
		"RDP's first packet":            unhex("0300000b06e00000000000"),
		"TLS, that Corral does not end": unhex("1603010200010001fc0303"),
		"a huge sign-in":                unhex("3083ffffff"),
		"no connect request":            info,
	} {
		m := NewRDP(time.Now)
		_, _ = m.Write(b)
		if _, known := m.LastInput(); known {
			t.Errorf("%s: measured", name)
		}
	}
	// Keys before the session runs are damage.
	start := recording(t, "ironrdp-xrdp.txt")
	m := NewRDP(time.Now)
	for _, p := range start[:5] {
		_, _ = m.Write(p.data)
	}
	if _, known := m.LastInput(); !known {
		t.Fatal("the start of the session is not understood")
	}
	_, _ = m.Write(unhex("0404001e"))
	if _, known := m.LastInput(); known {
		t.Error("a key before the session runs")
	}
}

func TestRDP_TheSamePositionAgainIsNotInput(t *testing.T) {
	c := &clock{t: t0}
	m := NewRDP(c.now)
	got := inputs(t, m, c, []piece{
		{0, rdpStart(t)},
		{1 * time.Second, unhex("04092000 0810001000")},
		{2 * time.Second, unhex("04092000 0810001000")},
		{3 * time.Second, slowInput("00000000 0180 0008 1000 1000")},
		{4 * time.Second, unhex("04092000 0810001100")},
		{5 * time.Second, unhex("04092078 0210001100")}, // the wheel, without a movement
		{6 * time.Second, unhex("04092078 0210001100")},
	}, whole)
	if fmt.Sprint(got) != "[1000 4000 5000 6000]" {
		t.Fatalf("input at %v", got)
	}
}

func TestTerminal_AnAnswerThatDoesNotEndIsTyping(t *testing.T) {
	c := &clock{t: t0}
	m := NewTerminal(c.now)
	// Alt+], then a person types for ten minutes, and then Ctrl+G.
	stream := []piece{{0, []byte("\x1b]")}}
	for s := 1; s <= 600; s++ {
		stream = append(stream, piece{time.Duration(s) * time.Second, []byte("x")})
	}
	got := inputs(t, m, c, append(stream, piece{601 * time.Second, []byte{bel}}), whole)
	if last := got[len(got)-1]; last != 601_000 {
		t.Fatalf("the last input is at %d", last)
	}
	for i := 1; i < len(got); i++ {
		if got[i]-got[i-1] > 1000 {
			t.Fatalf("no input between %d and %d", got[i-1], got[i])
		}
	}
}

func TestTerminal_AnswersEverySecondAreNotInput(t *testing.T) {
	c := &clock{t: t0}
	m := NewTerminal(c.now)
	_, _ = m.Write([]byte("top\r"))
	r := rand.New(rand.NewPCG(1, 2))
	for range 600 {
		c.t = c.t.Add(time.Second)
		for _, part := range random(r)([]byte("\x1b[24;80R\x1b]11;rgb:0000/0000/0000\x1b\\\x1b[?1;2c")) {
			_, _ = m.Write(part)
		}
	}
	if last, known := m.LastInput(); !known || !last.Equal(t0) {
		t.Fatalf("input at %v, %v", last, known)
	}
}

func fuzz(f *testing.F, meter newFunc, file string, key []byte) {
	var all []byte
	for _, p := range recording(f, file) {
		all = append(all, p.data...)
	}
	f.Add(all, uint64(1))
	f.Add(all[:len(all)/2], uint64(2))
	f.Add([]byte{}, uint64(3))
	f.Fuzz(func(t *testing.T, stream []byte, seed uint64) {
		// The result does not depend on how the stream is cut.
		c := &clock{t: t0.Add(time.Second)}
		one, many := meter(c.now), meter(c.now)
		_, _ = one.Write(stream)
		for _, part := range random(rand.New(rand.NewPCG(seed, seed)))(stream) {
			_, _ = many.Write(part)
		}
		a, aKnown := one.LastInput()
		b, bKnown := many.LastInput()
		if aKnown != bKnown || !a.Equal(b) {
			t.Fatalf("whole: %v %v, in parts: %v %v", a, aKnown, b, bKnown)
		}
		// Whatever came before, somebody who types is not away.
		for range 200 {
			c.t = c.t.Add(time.Second)
			_, _ = many.Write(key)
		}
		if last, known := many.LastInput(); known && c.t.Sub(last) > maxPartial {
			t.Fatalf("typing until %v is not seen, the last is %v", c.t, last)
		}
	})
}

func FuzzRFB(f *testing.F) { fuzz(f, NewRFB, "novnc-qemu.txt", unhex("ff0000010000006c00000026")) }

func FuzzRDP(f *testing.F) { fuzz(f, NewRDP, "ironrdp-xrdp.txt", unhex("0404001e")) }

func FuzzTerminal(f *testing.F) { fuzz(f, NewTerminal, "xterm.txt", []byte("a")) }

package usbredir

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// testDescriptors is a device with a bulk pair and an interrupt endpoint on
// interface 0, and sound out and in on setting 1 of interface 1.
func testDescriptors() []byte {
	return slices.Concat(
		[]byte{18, 1, 0, 2, 0, 0, 0, 64, 0x50, 0x10, 0x07, 0x04, 0x34, 0x12, 1, 2, 3, 1},
		[]byte{9, 2, 0, 0, 2, 1, 0, 0x80, 50},
		[]byte{9, 4, 0, 0, 3, 3, 1, 2, 0},
		[]byte{7, 5, 0x81, 2, 0, 2, 0}, []byte{7, 5, 0x02, 2, 0, 2, 0}, []byte{7, 5, 0x83, 3, 8, 0, 10},
		[]byte{9, 4, 1, 0, 0, 1, 2, 0, 0},
		[]byte{9, 4, 1, 1, 2, 1, 2, 0, 0},
		[]byte{7, 5, 0x04, 1, 4, 0, 1}, []byte{7, 5, 0x85, 1, 4, 0, 1})
}

// fakeDevice remembers what it is asked. The test ends the transfers.
type fakeDevice struct {
	mu        sync.Mutex
	calls     []string
	submitted chan *Transfer
	cancelled chan *Transfer
	gone      chan struct{}
	closed    chan struct{}
}

func newFakeDevice() *fakeDevice {
	return &fakeDevice{submitted: make(chan *Transfer, 64), cancelled: make(chan *Transfer, 64),
		gone: make(chan struct{}), closed: make(chan struct{})}
}

func (d *fakeDevice) call(s string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, s)
	return nil
}

func (d *fakeDevice) Descriptors() []byte           { return testDescriptors() }
func (d *fakeDevice) Speed() uint8                  { return 2 }
func (d *fakeDevice) Configuration() (uint8, error) { return 1, nil }
func (d *fakeDevice) SetConfiguration(c uint8) error {
	if c != 1 {
		return errors.New("no such configuration")
	}
	return d.call("config")
}
func (d *fakeDevice) SetInterface(n, alt uint8) error { return d.call("alt " + string('0'+rune(alt))) }
func (d *fakeDevice) ClearHalt(uint8) error           { return d.call("clear halt") }
func (d *fakeDevice) Reset() error                    { return d.call("reset") }
func (d *fakeDevice) Submit(t *Transfer) error        { d.submitted <- t; return nil }
func (d *fakeDevice) Cancel(t *Transfer)              { d.cancelled <- t }
func (d *fakeDevice) Gone() <-chan struct{}           { return d.gone }
func (d *fakeDevice) Close() error                    { close(d.closed); return nil }

// finish ends the next transfer that the session gave to the device.
func (d *fakeDevice) finish(t *testing.T, status Status, data []byte) *Transfer {
	t.Helper()
	x := <-d.submitted
	at := 0
	if x.Kind == typeControl {
		at = setupSize
	}
	x.Status, x.Actual = status, copy(x.Buffer[at:], data)
	x.Done(x)
	return x
}

// guest is the other side: what QEMU does.
type guest struct {
	t *testing.T
	wire
	conn net.Conn
}

func (g *guest) expect(kind uint32, id uint64) []byte {
	g.t.Helper()
	m, err := g.read()
	if err != nil {
		g.t.Fatalf("waiting for message %d: %v", kind, err)
	}
	if m.kind != kind || m.id != id {
		g.t.Fatalf("got message %d of id %d, want %d of id %d", m.kind, m.id, kind, id)
	}
	return m.body
}

func (g *guest) say(kind uint32, id uint64, parts ...any) {
	g.t.Helper()
	if err := g.write(kind, id, parts...); err != nil {
		g.t.Fatal(err)
	}
}

func pair(t *testing.T) (ours, theirs net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if ours, err = net.Dial("tcp", l.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if theirs, err = l.Accept(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = ours.Close(), theirs.Close() })
	_ = theirs.SetDeadline(time.Now().Add(10 * time.Second))
	return ours, theirs
}

func start(t *testing.T) (*guest, *fakeDevice, *Session, context.CancelFunc) {
	t.Helper()
	ours, theirs := pair(t)
	dev, ctx := newFakeDevice(), context.Background()
	ctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	started := make(chan *Session, 1)
	go func() {
		s, err := Start(ctx, ours, dev)
		if err != nil {
			t.Error(err)
		}
		started <- s
	}()
	g := &guest{t: t, wire: wire{r: theirs, w: theirs}, conn: theirs}
	if err := g.hello(); err != nil {
		t.Fatal(err)
	}
	info := g.expect(msgInterfaceInfo, 0)
	if n := binary.LittleEndian.Uint32(info); n != 2 || info[4+32] != 3 || info[4+33] != 1 {
		t.Fatalf("interfaces: %v", info)
	}
	ep := g.expect(msgEPInfo, 0)
	if ep[17] != typeBulk || ep[2] != typeBulk || ep[19] != typeInterrupt || ep[4] != typeNone ||
		binary.LittleEndian.Uint16(ep[96+2*17:]) != 512 {
		t.Fatalf("endpoints: %v", ep)
	}
	if got, want := g.expect(msgDeviceConnect, 0), []byte{2, 0, 0, 0, 0x50, 0x10, 0x07, 0x04, 0x34, 0x12}; !bytes.Equal(got, want) {
		t.Fatalf("device = %v, want %v", got, want)
	}
	return g, dev, <-started, cancel
}

func TestControl(t *testing.T) {
	g, dev, _, _ := start(t)
	g.say(msgControl, 7, controlHeader{Endpoint: 0x80, Request: 6, RequestType: 0x80, Value: 0x100, Length: 18})
	x := dev.finish(t, StatusSuccess, []byte("descriptor"))
	if want := []byte{0x80, 6, 0, 1, 0, 0, 18, 0}; !bytes.Equal(x.Buffer[:8], want) {
		t.Errorf("setup = %v, want %v", x.Buffer[:8], want)
	}
	var h controlHeader
	data, err := decode(g.expect(msgControl, 7), &h)
	if err != nil || string(data) != "descriptor" || h.Length != 10 || h.Status != StatusSuccess {
		t.Errorf("answer %+v %q, %v", h, data, err)
	}
	// Data to the device comes with the request, and does not come back.
	g.say(msgControl, 8, controlHeader{Request: 9, RequestType: 0x21, Length: 2}, []byte("ab"))
	if x := dev.finish(t, StatusStall, nil); string(x.Buffer[8:]) != "ab" {
		t.Errorf("sent %q", x.Buffer[8:])
	}
	if data, err = decode(g.expect(msgControl, 8), &h); err != nil || len(data) != 0 || h.Status != StatusStall {
		t.Errorf("answer %+v %q, %v", h, data, err)
	}
	// The kernel must do this one itself.
	g.say(msgControl, 9, controlHeader{Request: clearFeature, RequestType: toEndpoint, Index: 0x81})
	g.expect(msgControl, 9)
	// A length that does not match the data.
	g.say(msgControl, 10, controlHeader{Request: 9, RequestType: 0x21, Length: 200}, []byte("ab"))
	if _, err := decode(g.expect(msgControl, 10), &h); err != nil || h.Status != StatusInvalid {
		t.Errorf("answer %+v, %v", h, err)
	}
	if !slices.Equal(dev.calls, []string{"clear halt"}) {
		t.Errorf("calls = %v", dev.calls)
	}
}

func TestBulk(t *testing.T) {
	g, dev, _, _ := start(t)
	const size = 70000 // more than 16 bits
	big := bytes.Repeat([]byte("x"), size)
	g.say(msgBulk, 1, bulkHeader{Endpoint: 0x02, Length: size & 0xffff}, uint16(size>>16), big)
	if x := dev.finish(t, StatusSuccess, big); len(x.Buffer) != size || x.Kind != typeBulk {
		t.Errorf("sent %d bytes", len(x.Buffer))
	}
	var h bulkHeader
	var high uint16
	rest, err := decode(g.expect(msgBulk, 1), &h)
	if err != nil {
		t.Fatal(err)
	}
	if rest, err = decode(rest, &high); err != nil || len(rest) != 0 || int(h.Length)|int(high)<<16 != size {
		t.Errorf("answer %+v %d, %v", h, high, err)
	}
	g.say(msgBulk, 2, bulkHeader{Endpoint: 0x81, Length: 512}, uint16(0))
	dev.finish(t, StatusSuccess, []byte("from the device"))
	if body := g.expect(msgBulk, 2); !strings.HasSuffix(string(body), "from the device") {
		t.Errorf("answer %q", body)
	}
	g.say(msgBulk, 3, bulkHeader{Endpoint: 0x81, Length: 512}, uint16(0))
	g.say(msgCancelData, 3)
	x := <-dev.cancelled
	x.Status, x.Actual = StatusCancelled, 0
	x.Done(x)
	if body := g.expect(msgBulk, 3); Status(body[1]) != StatusCancelled {
		t.Errorf("answer %v", body)
	}
	// Streams need a capability that we do not have.
	g.say(msgBulk, 4, bulkHeader{Endpoint: 0x81, Length: 512, Stream: 1}, uint16(0))
	if body := g.expect(msgBulk, 4); Status(body[1]) != StatusInvalid {
		t.Errorf("answer %v", body)
	}
}

func TestInterruptStream(t *testing.T) {
	g, dev, _, _ := start(t)
	g.say(msgStartInterrupt, 5, uint8(0x83))
	if got := g.expect(msgInterruptStatus, 5); !bytes.Equal(got, []byte{0, 0x83}) {
		t.Fatalf("status %v", got)
	}
	for i := range uint64(6) { // more than the transfers, so each goes again
		dev.finish(t, StatusSuccess, []byte{byte(i)})
		if got := g.expect(msgInterrupt, i); !bytes.Equal(got, []byte{0x83, 0, 1, 0, byte(i)}) {
			t.Fatalf("event %v", got)
		}
	}
	g.say(msgStopInterrupt, 6, uint8(0x83))
	g.expect(msgInterruptStatus, 6)
	for range interruptTransfers {
		<-dev.cancelled
	}
	// Endpoints that are not for events.
	for _, ep := range []uint8{0x81, 0x03, 0x8f} {
		g.say(msgStartInterrupt, 7, ep)
		if got := g.expect(msgInterruptStatus, 7); Status(got[0]) != StatusInvalid {
			t.Errorf("endpoint %#x: %v", ep, got)
		}
	}
	// A stall ends the stream, and the guest hears of it.
	for len(dev.submitted) > 0 {
		<-dev.submitted
	}
	g.say(msgStartInterrupt, 8, uint8(0x83))
	g.expect(msgInterruptStatus, 8)
	dev.finish(t, StatusStall, nil)
	if got := g.expect(msgInterruptStatus, 0); Status(got[0]) != StatusStall {
		t.Errorf("status %v", got)
	}
}

func TestIsoStreams(t *testing.T) {
	g, dev, _, _ := start(t)
	g.say(msgStartIso, 1, isoStart{0x04, 2, 4})
	if got := g.expect(msgIsoStatus, 1); Status(got[0]) != StatusInvalid {
		t.Fatalf("the endpoint is not in use yet: %v", got)
	}
	g.say(msgSetAltSetting, 2, []byte{1, 1})
	g.expect(msgInterfaceInfo, 0)
	g.expect(msgEPInfo, 0)
	if got := g.expect(msgAltSetting, 2); !bytes.Equal(got, []byte{0, 1, 1}) {
		t.Fatalf("setting %v", got)
	}
	g.say(msgStartIso, 3, isoStart{0x04, 2, 4})
	g.expect(msgIsoStatus, 3)
	for i := range uint64(4) {
		if len(dev.submitted) != 0 {
			t.Fatal("it must wait until half of the transfers have data")
		}
		g.say(msgIso, i, packetHeader{Endpoint: 4, Length: 3}, []byte{byte(i), byte(i), byte(i)})
	}
	first, second := <-dev.submitted, <-dev.submitted
	if string(first.Buffer) != "\x00\x00\x00\x01\x01\x01" || second.Buffer[0] != 2 || first.Packets[1].Length != 3 {
		t.Errorf("sent %v and %v", first.Buffer, second.Buffer)
	}
	g.say(msgStartIso, 4, isoStart{0x85, 2, 2})
	g.expect(msgIsoStatus, 4)
	in := <-dev.submitted
	copy(in.Buffer, "abcd")
	in.Buffer[4] = 'z' // the second packet has its own place
	in.Packets[0].Actual, in.Packets[1].Actual, in.Packets[1].Status = 3, 1, StatusIOError
	in.Done(in)
	if got := g.expect(msgIso, 0); string(got[4:]) != "abc" {
		t.Errorf("packet %v", got)
	}
	if got := g.expect(msgIso, 1); string(got[4:]) != "z" || Status(got[1]) != StatusIOError {
		t.Errorf("packet %v", got)
	}
}

func TestSettings(t *testing.T) {
	g, dev, _, _ := start(t)
	g.say(msgReset, 0)
	g.say(msgSetConfiguration, 1, uint8(1)) // It has this one already.
	g.expect(msgInterfaceInfo, 0)
	g.expect(msgEPInfo, 0)
	g.expect(msgConfiguration, 1)
	g.say(msgSetConfiguration, 2, uint8(9))
	g.expect(msgInterfaceInfo, 0)
	g.expect(msgEPInfo, 0)
	if got := g.expect(msgConfiguration, 2); !bytes.Equal(got, []byte{byte(StatusIOError), 1}) {
		t.Errorf("configuration %v", got)
	}
	g.say(msgGetAltSetting, 3, uint8(1))
	if got := g.expect(msgAltSetting, 3); !bytes.Equal(got, []byte{0, 1, 0}) {
		t.Errorf("setting %v", got)
	}
	if !slices.Equal(dev.calls, []string{"reset"}) {
		t.Errorf("calls = %v", dev.calls)
	}
}

func ended(t *testing.T, s *Session, dev *fakeDevice) error {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the session does not end")
	}
	<-dev.closed
	return s.Wait()
}

func TestSessionEnds(t *testing.T) {
	t.Run("the person takes it back", func(t *testing.T) {
		g, dev, s, cancel := start(t)
		cancel()
		g.expect(msgDeviceDisconnect, 0)
		if err := ended(t, s, dev); err != nil {
			t.Error(err)
		}
	})
	t.Run("unplugged", func(t *testing.T) {
		g, dev, s, _ := start(t)
		close(dev.gone)
		g.expect(msgDeviceDisconnect, 0)
		if err := ended(t, s, dev); !errors.Is(err, ErrUnplugged) {
			t.Error(err)
		}
	})
	t.Run("the VM stops", func(t *testing.T) {
		g, dev, s, _ := start(t)
		if err := g.conn.Close(); err != nil {
			t.Fatal(err)
		}
		if err := ended(t, s, dev); err == nil || !strings.Contains(err.Error(), "closed its USB port") {
			t.Error(err)
		}
	})
	for name, send := range map[string]func(*guest){
		"a message that is too long":  func(g *guest) { _, _ = g.w.Write(bytes.Repeat([]byte{0xff}, 16)) },
		"a message that is too short": func(g *guest) { g.say(msgBulk, 1, uint8(1)) },
	} {
		t.Run(name, func(t *testing.T) {
			g, dev, s, _ := start(t)
			send(g)
			if err := ended(t, s, dev); err == nil || !strings.Contains(err.Error(), "USB message") {
				t.Error(err)
			}
		})
	}
}

func TestStart_NotAUSBPort(t *testing.T) {
	ours, theirs := pair(t)
	dev := newFakeDevice()
	go func() { _, _ = theirs.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n")) }()
	if _, err := Start(context.Background(), ours, dev); err == nil {
		t.Fatal("this is not the USB protocol")
	}
	<-dev.closed
}

func TestDescriptors(t *testing.T) {
	d, err := parseDescriptors(testDescriptors())
	if err != nil || d.vendor != 0x1050 || d.product != 0x0407 || len(d.configs[1]) != 3 {
		t.Fatalf("%+v, %v", d, err)
	}
	if got := d.interfaces(1); !slices.Equal(got, []uint8{0, 1}) {
		t.Errorf("interfaces = %v", got)
	}
	if n := (endpoint{maxPacket: 0x1400}).packetSize(); n != 3*1024 {
		t.Errorf("a fast endpoint takes %d", n)
	}
	if _, err := parseDescriptors([]byte{1, 2, 3}); err == nil {
		t.Error("too short")
	}
}

func FuzzDescriptors(f *testing.F) {
	f.Add(testDescriptors())
	f.Fuzz(func(t *testing.T, raw []byte) {
		d, err := parseDescriptors(raw)
		if err != nil {
			return
		}
		for config := range d.configs {
			infoOf(d.active(config, nil))
		}
	})
}

func TestStatusLine(t *testing.T) {
	var b bytes.Buffer
	if err := WriteStatus(&b, nil); err != nil {
		t.Fatal(err)
	}
	b.WriteString("rest")
	if err := readStatus(&b); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(&b); err != nil || string(rest) != "rest" {
		t.Errorf("rest = %q, %v", rest, err)
	}
	if err := WriteStatus(&b, errors.New("no\nport")); err != nil {
		t.Fatal(err)
	}
	if err := readStatus(&b); err == nil || err.Error() != "no\nport" {
		t.Errorf("err = %v", err)
	}
	for _, bad := range []string{"", "x", "text\n", strings.Repeat("x", maxStatusLine+1)} {
		if err := readStatus(strings.NewReader(bad)); err == nil {
			t.Errorf("%.10q is not an answer", bad)
		}
	}
}

package usbredir

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/tuna-os/corral/pkg/logging"
)

// ErrUnplugged says that the device is gone.
var ErrUnplugged = errors.New("the USB device was unplugged")

// Transfer is one request to a device. Done runs when it ended, on the
// goroutine of the device, and may submit it again.
type Transfer struct {
	Kind     uint8 // of the endpoint
	Endpoint uint8
	// Buffer is the data. A control transfer has its 8 bytes of setup first.
	Buffer []byte
	// Packets are the parts of Buffer in an isochronous transfer.
	Packets []Packet
	Done    func(*Transfer)

	// Set when it ended.
	Status Status
	Actual int
}

// Packet is a part of an isochronous transfer.
type Packet struct {
	Length, Actual int
	Status         Status
}

// Device is an open USB device. Open makes one; tests have their own.
type Device interface {
	Descriptors() []byte
	Speed() uint8
	Configuration() (uint8, error)
	SetConfiguration(uint8) error
	SetInterface(number, alt uint8) error
	ClearHalt(endpoint uint8) error
	Reset() error
	Submit(*Transfer) error
	// Cancel asks to end a transfer early. Done still runs.
	Cancel(*Transfer)
	// Gone closes when the device was unplugged.
	Gone() <-chan struct{}
	// Close gives the device back to this computer.
	Close() error
}

const (
	helloTimeout = 20 * time.Second
	// maxTransfers limits what the other side can have open at once.
	maxTransfers = 256
	// interruptTransfers wait for a device's events at the same time, so
	// none is lost while one is on its way.
	interruptTransfers = 4
	maxStatusLine      = 4 << 10
)

// Session is a device that a VM has.
type Session struct {
	conn io.ReadWriteCloser
	dev  Device
	desc description
	done chan struct{}
	err  error

	writeMu sync.Mutex
	wire    wire

	mu       sync.Mutex
	config   uint8
	alts     map[uint8]uint8
	settings []setting
	open     map[uint64]*Transfer
	streams  map[uint8]*stream // by endpoint
	closed   bool
}

// Start gives dev to the VM at the other end of conn. It returns when the VM
// has answered. The session ends with ctx, with the connection, or when the
// device is unplugged. It closes conn and dev, also when Start fails.
func Start(ctx context.Context, conn io.ReadWriteCloser, dev Device) (*Session, error) {
	s := &Session{conn: conn, dev: dev, done: make(chan struct{}), wire: wire{r: conn, w: conn},
		alts: map[uint8]uint8{}, open: map[uint64]*Transfer{}, streams: map[uint8]*stream{}}
	err := s.connect(ctx)
	if err != nil {
		return nil, errors.Join(err, conn.Close(), dev.Close())
	}
	go s.run(ctx)
	return s, nil
}

func (s *Session) connect(ctx context.Context) error {
	var err error
	if s.desc, err = parseDescriptors(s.dev.Descriptors()); err != nil {
		return err
	}
	if s.desc.class == classHub {
		return errors.New("a USB hub cannot go to a VM")
	}
	if s.config, err = s.dev.Configuration(); err != nil {
		return fmt.Errorf("asking the USB device for its configuration: %w", err)
	}
	s.settings = s.desc.active(s.config, s.alts)

	ctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { logging.Close(s.conn) })
	err = s.wire.hello()
	if !stop() {
		return errors.New("the VM's USB port did not answer")
	}
	if err != nil {
		return fmt.Errorf("connecting to the VM's USB port: %w", err)
	}
	if err := s.sendInfo(); err != nil {
		return err
	}
	parts := []any{s.dev.Speed(), s.desc.class, s.desc.subclass, s.desc.protocol, s.desc.vendor, s.desc.product}
	if s.wire.common&capConnectVersion != 0 {
		parts = append(parts, s.desc.version)
	}
	return s.send(msgDeviceConnect, 0, parts...)
}

// Done closes when the session has ended.
func (s *Session) Done() <-chan struct{} { return s.done }

// Wait blocks until the session has ended, and says why. It returns nil if
// the caller's context ended it.
func (s *Session) Wait() error {
	<-s.done
	return s.err
}

func (s *Session) run(ctx context.Context) {
	defer close(s.done)
	ended := make(chan error, 1)
	go func() { ended <- s.serve() }()
	var err error
	select {
	case <-ctx.Done():
	case <-s.dev.Gone():
		err = ErrUnplugged
	case err = <-ended:
		ended = nil
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = errors.New("the VM closed its USB port")
		}
	}
	if ended != nil {
		// The VM sees that the port closes. This is only the polite way, so
		// a connection that takes no more data must not hold the device.
		slow := time.AfterFunc(time.Second, func() { logging.Close(s.conn) })
		if err := s.send(msgDeviceDisconnect, 0); err != nil {
			slog.Debug("telling the VM that the USB device leaves", "error", err)
		}
		slow.Stop()
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	logging.Close(s.conn)
	if ended != nil {
		<-ended
	}
	if closing := s.dev.Close(); closing != nil && err == nil {
		err = closing
	}
	s.err = err
}

func (s *Session) send(kind uint32, id uint64, parts ...any) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.wire.write(kind, id, parts...)
}

// answer sends from the device's goroutine, where nobody reads an error: a
// broken connection ends the session through serve.
func (s *Session) answer(kind uint32, id uint64, parts ...any) {
	if err := s.send(kind, id, parts...); err != nil {
		logging.Close(s.conn)
	}
}

func (s *Session) sendInfo() error {
	s.mu.Lock()
	ii, ep, sizes := infoOf(s.settings)
	s.mu.Unlock()
	if err := s.send(msgInterfaceInfo, 0, ii); err != nil {
		return err
	}
	if s.wire.common&capEPMaxPacketSize == 0 {
		return s.send(msgEPInfo, 0, ep)
	}
	return s.send(msgEPInfo, 0, ep, sizes)
}

// serve does what the VM asks, until the connection ends.
func (s *Session) serve() error {
	for {
		m, err := s.wire.read()
		if err != nil {
			return err
		}
		if err := s.handle(m); err != nil {
			return err
		}
	}
}

func (s *Session) handle(m message) error {
	var ep uint8
	switch m.kind {
	case msgReset:
		return s.reset()
	case msgSetConfiguration:
		if _, err := decode(m.body, &ep); err != nil {
			return err
		}
		return s.setConfiguration(m.id, ep)
	case msgGetConfiguration:
		s.mu.Lock()
		config := s.config
		s.mu.Unlock()
		return s.send(msgConfiguration, m.id, StatusSuccess, config)
	case msgSetAltSetting:
		var want struct{ Interface, Alt uint8 }
		if _, err := decode(m.body, &want); err != nil {
			return err
		}
		return s.setAlt(m.id, want.Interface, want.Alt)
	case msgGetAltSetting:
		if _, err := decode(m.body, &ep); err != nil {
			return err
		}
		s.mu.Lock()
		alt := s.alts[ep]
		s.mu.Unlock()
		return s.send(msgAltSetting, m.id, altStatus{StatusSuccess, ep, alt})
	case msgStartIso:
		var want isoStart
		if _, err := decode(m.body, &want); err != nil {
			return err
		}
		return s.send(msgIsoStatus, m.id, endpointStatus{s.startIso(want), want.Endpoint})
	case msgStartInterrupt:
		if _, err := decode(m.body, &ep); err != nil {
			return err
		}
		return s.send(msgInterruptStatus, m.id, endpointStatus{s.startInterrupt(ep), ep})
	case msgStopIso, msgStopInterrupt:
		if _, err := decode(m.body, &ep); err != nil {
			return err
		}
		s.stopStreams(func(e uint8) bool { return e == ep })
		reply := uint32(msgIsoStatus)
		if m.kind == msgStopInterrupt {
			reply = msgInterruptStatus
		}
		return s.send(reply, m.id, endpointStatus{StatusSuccess, ep})
	case msgCancelData:
		s.mu.Lock()
		t := s.open[m.id]
		s.mu.Unlock()
		if t != nil {
			s.dev.Cancel(t)
		}
		return nil
	case msgControl:
		return s.control(m)
	case msgBulk:
		return s.bulk(m)
	case msgInterrupt:
		return s.interruptOut(m)
	case msgIso:
		return s.isoOut(m)
	case msgDisconnectAck, msgFilterReject, msgFilterFilter:
		if m.kind == msgFilterReject {
			return errors.New("the VM does not accept this kind of USB device")
		}
		return nil
	default:
		// Anything else needs a capability that we did not offer.
		slog.Debug("ignored a USB message", "kind", m.kind)
		return nil
	}
}

func (s *Session) reset() error {
	s.stopStreams(func(uint8) bool { return true })
	if err := s.dev.Reset(); err != nil {
		return fmt.Errorf("resetting the USB device: %w", err)
	}
	s.mu.Lock()
	s.alts = map[uint8]uint8{}
	s.settings = s.desc.active(s.config, s.alts)
	s.mu.Unlock()
	return nil
}

func (s *Session) setConfiguration(id uint64, config uint8) error {
	s.mu.Lock()
	same := config == s.config
	s.mu.Unlock()
	status := StatusSuccess
	if !same {
		s.stopStreams(func(uint8) bool { return true })
		if err := s.dev.SetConfiguration(config); err != nil {
			slog.Debug("USB configuration", "config", config, "error", err)
			status = StatusIOError
		} else {
			s.mu.Lock()
			s.config, s.alts = config, map[uint8]uint8{}
			s.settings = s.desc.active(config, s.alts)
			s.mu.Unlock()
		}
	}
	if err := s.sendInfo(); err != nil {
		return err
	}
	s.mu.Lock()
	config = s.config
	s.mu.Unlock()
	return s.send(msgConfiguration, id, status, config)
}

func (s *Session) setAlt(id uint64, number, alt uint8) error {
	s.mu.Lock()
	var used []uint8
	for _, i := range s.settings {
		if i.number == number {
			for _, e := range i.endpoints {
				used = append(used, e.address)
			}
		}
	}
	s.mu.Unlock()
	s.stopStreams(func(e uint8) bool {
		for _, u := range used {
			if u == e {
				return true
			}
		}
		return false
	})
	status := StatusSuccess
	if err := s.dev.SetInterface(number, alt); err != nil {
		slog.Debug("USB interface", "interface", number, "alt", alt, "error", err)
		status = StatusIOError
	}
	s.mu.Lock()
	if status == StatusSuccess {
		s.alts[number] = alt
		s.settings = s.desc.active(s.config, s.alts)
	}
	alt = s.alts[number]
	s.mu.Unlock()
	if err := s.sendInfo(); err != nil {
		return err
	}
	return s.send(msgAltSetting, id, altStatus{status, number, alt})
}

// endpointOf finds an endpoint that is in use.
func (s *Session) endpointOf(address uint8) (endpoint, bool) {
	for _, i := range s.settings {
		for _, e := range i.endpoints {
			if e.address == address {
				return e, true
			}
		}
	}
	return endpoint{}, false
}

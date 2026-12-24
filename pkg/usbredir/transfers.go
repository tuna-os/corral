package usbredir

import (
	"encoding/binary"
	"log/slog"
)

// submit starts a transfer that the VM can cancel by its id. finish answers.
func (s *Session) submit(id uint64, t *Transfer, finish func(*Transfer)) {
	t.Done = func(t *Transfer) {
		s.mu.Lock()
		delete(s.open, id)
		s.mu.Unlock()
		finish(t)
	}
	s.mu.Lock()
	_, taken := s.open[id]
	full := taken || len(s.open) >= maxTransfers
	if !full {
		s.open[id] = t
	}
	s.mu.Unlock()
	if full {
		t.Status = StatusIOError
		finish(t)
		return
	}
	if err := s.dev.Submit(t); err != nil {
		slog.Debug("USB transfer", "endpoint", t.Endpoint, "bytes", len(t.Buffer), "error", err)
		t.Status, t.Actual = StatusIOError, 0
		t.Done(t)
	}
}

func isIn(endpoint uint8) bool { return endpoint&0x80 != 0 }

const (
	setupSize    = 8
	clearFeature = 1
	toEndpoint   = 2 // the request type: standard, to an endpoint
)

func (s *Session) control(m message) error {
	var h controlHeader
	data, err := decode(m.body, &h)
	if err != nil {
		return err
	}
	in := isIn(h.RequestType)
	if h.Endpoint&0x0f != 0 || (!in && len(data) != int(h.Length)) {
		h.Status, h.Length = StatusInvalid, 0
		return s.send(msgControl, m.id, h)
	}
	if h.RequestType == toEndpoint && h.Request == clearFeature && h.Value == 0 {
		// The kernel must know this, because it counts packets too.
		h.Status = StatusSuccess
		if err := s.dev.ClearHalt(uint8(h.Index)); err != nil {
			h.Status = StatusStall
		}
		return s.send(msgControl, m.id, h)
	}
	buf := make([]byte, setupSize+int(h.Length))
	buf[0], buf[1] = h.RequestType, h.Request
	binary.LittleEndian.PutUint16(buf[2:], h.Value)
	binary.LittleEndian.PutUint16(buf[4:], h.Index)
	binary.LittleEndian.PutUint16(buf[6:], h.Length)
	if !in {
		copy(buf[setupSize:], data)
	}
	s.submit(m.id, &Transfer{Kind: typeControl, Buffer: buf}, func(t *Transfer) {
		h.Status, h.Length = t.Status, uint16(t.Actual)
		var got []byte
		if in {
			got = buf[setupSize : setupSize+t.Actual]
		}
		s.answer(msgControl, m.id, h, got)
	})
	return nil
}

func (s *Session) bulk(m message) error {
	var h bulkHeader
	data, err := decode(m.body, &h)
	if err != nil {
		return err
	}
	length, wide := int(h.Length), s.wire.common&cap32BitBulk != 0
	if wide {
		var high uint16
		if data, err = decode(data, &high); err != nil {
			return err
		}
		length |= int(high) << 16
	}
	reply := func(status Status, actual int, got []byte) {
		h.Status, h.Length = status, uint16(actual)
		if wide {
			s.answer(msgBulk, m.id, h, uint16(actual>>16), got)
			return
		}
		s.answer(msgBulk, m.id, h, got)
	}
	in := isIn(h.Endpoint)
	if h.Stream != 0 || length > maxData || (!in && len(data) != length) {
		reply(StatusInvalid, 0, nil)
		return nil
	}
	if in {
		data = make([]byte, length)
	}
	s.submit(m.id, &Transfer{Kind: typeBulk, Endpoint: h.Endpoint, Buffer: data}, func(t *Transfer) {
		if in {
			reply(t.Status, t.Actual, data[:t.Actual])
			return
		}
		reply(t.Status, t.Actual, nil)
	})
	return nil
}

func (s *Session) interruptOut(m message) error {
	var h packetHeader
	data, err := decode(m.body, &h)
	if err != nil {
		return err
	}
	if isIn(h.Endpoint) || len(data) != int(h.Length) {
		h.Status, h.Length = StatusInvalid, 0
		return s.send(msgInterrupt, m.id, h)
	}
	s.submit(m.id, &Transfer{Kind: typeInterrupt, Endpoint: h.Endpoint, Buffer: data}, func(t *Transfer) {
		h.Status, h.Length = t.Status, uint16(t.Actual)
		s.answer(msgInterrupt, m.id, h)
	})
	return nil
}

// stream is an endpoint that runs without a request for each packet: events
// from a device, and sound or video either way.
type stream struct {
	ep        endpoint
	transfers []*Transfer
	next      uint64 // id of the next packet to the VM

	// For sound and video to the device: what is free, what has data and
	// waits for the start, and how many are with the device.
	free, ready []*Transfer
	filled      int // packets of free[0]
	running     int
	started     bool
	stopped     bool
}

// addStream replaces the stream of the same endpoint.
func (s *Session) addStream(st *stream) {
	s.stopStreams(func(e uint8) bool { return e == st.ep.address })
	s.mu.Lock()
	defer s.mu.Unlock()
	s.streams[st.ep.address] = st
}

func (s *Session) stopStreams(which func(endpoint uint8) bool) {
	var cancel []*Transfer
	s.mu.Lock()
	for address, st := range s.streams {
		if which(address) {
			st.stopped = true
			cancel = append(cancel, st.transfers...)
			delete(s.streams, address)
		}
	}
	s.mu.Unlock()
	for _, t := range cancel {
		s.dev.Cancel(t)
	}
}

// begin submits the transfers of a stream from the device.
func (s *Session) begin(st *stream) Status {
	s.addStream(st)
	for _, t := range st.transfers {
		if err := s.dev.Submit(t); err != nil {
			slog.Debug("USB stream", "endpoint", st.ep.address, "error", err)
			s.stopStreams(func(e uint8) bool { return e == st.ep.address })
			return StatusIOError
		}
	}
	return StatusSuccess
}

// again submits a transfer of a stream once more, unless the stream stopped.
func (s *Session) again(st *stream, t *Transfer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.stopped || s.closed {
		return nil
	}
	return s.dev.Submit(t)
}

// number counts the packets of a stream. ok is false when it has stopped.
func (s *Session) number(st *stream) (id uint64, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id = st.next
	st.next++
	return id, !st.stopped && !s.closed
}

func (s *Session) startInterrupt(address uint8) Status {
	s.mu.Lock()
	ep, ok := s.endpointOf(address)
	s.mu.Unlock()
	if !ok || ep.kind != typeInterrupt || !isIn(address) {
		return StatusInvalid
	}
	st := &stream{ep: ep}
	fail := func(status Status) {
		if _, ok := s.number(st); ok {
			s.stopStreams(func(e uint8) bool { return e == address })
			s.answer(msgInterruptStatus, 0, endpointStatus{status, address})
		}
	}
	for range interruptTransfers {
		st.transfers = append(st.transfers, &Transfer{Kind: typeInterrupt, Endpoint: address,
			Buffer: make([]byte, ep.packetSize()), Done: func(t *Transfer) {
				if t.Status != StatusSuccess {
					fail(t.Status)
					return
				}
				id, ok := s.number(st)
				if !ok {
					return
				}
				s.answer(msgInterrupt, id, packetHeader{address, StatusSuccess, uint16(t.Actual)}, t.Buffer[:t.Actual])
				if err := s.again(st, t); err != nil {
					fail(StatusIOError)
				}
			}})
	}
	return s.begin(st)
}

func (s *Session) startIso(want isoStart) Status {
	s.mu.Lock()
	ep, ok := s.endpointOf(want.Endpoint)
	s.mu.Unlock()
	size := ep.packetSize()
	if !ok || ep.kind != typeIso || size == 0 || want.Packets == 0 || want.Packets > 32 || want.Transfers == 0 || want.Transfers > 16 {
		return StatusInvalid
	}
	st := &stream{ep: ep}
	done := s.isoIn(st)
	if !isIn(want.Endpoint) {
		done = s.isoSent(st)
	}
	for range want.Transfers {
		t := &Transfer{Kind: typeIso, Endpoint: want.Endpoint, Buffer: make([]byte, size*int(want.Packets)),
			Packets: make([]Packet, want.Packets), Done: done}
		for i := range t.Packets {
			t.Packets[i].Length = size
		}
		st.transfers = append(st.transfers, t)
	}
	if isIn(want.Endpoint) {
		return s.begin(st)
	}
	st.free = append(st.free, st.transfers...)
	s.addStream(st)
	return StatusSuccess
}

func (s *Session) isoIn(st *stream) func(*Transfer) {
	return func(t *Transfer) {
		at := 0
		for _, p := range t.Packets {
			id, ok := s.number(st)
			if !ok {
				return
			}
			s.answer(msgIso, id, packetHeader{st.ep.address, p.Status, uint16(p.Actual)}, t.Buffer[at:at+p.Actual])
			at += p.Length
		}
		if err := s.again(st, t); err != nil {
			s.isoFailed(st)
		}
	}
}

func (s *Session) isoFailed(st *stream) {
	if _, ok := s.number(st); ok {
		s.stopStreams(func(e uint8) bool { return e == st.ep.address })
		s.answer(msgIsoStatus, 0, endpointStatus{StatusIOError, st.ep.address})
	}
}

// isoSent takes back a transfer that the device has played.
func (s *Session) isoSent(st *stream) func(*Transfer) {
	return func(t *Transfer) {
		s.mu.Lock()
		defer s.mu.Unlock()
		st.running--
		if st.running == 0 {
			st.started = false // Too late. Collect some before the next start.
		}
		st.free = append(st.free, t)
	}
}

// isoOut takes one packet of sound or video for the device. It starts when
// half of the transfers have data, so that a late packet is not heard.
func (s *Session) isoOut(m message) error {
	var h packetHeader
	data, err := decode(m.body, &h)
	if err != nil {
		return err
	}
	s.mu.Lock()
	st := s.streams[h.Endpoint]
	if st == nil || isIn(h.Endpoint) || len(st.free) == 0 || len(data) > st.ep.packetSize() {
		s.mu.Unlock()
		return nil // Late, or too much of it: a packet with no place is lost.
	}
	t := st.free[0]
	if st.filled == 0 {
		t.Buffer = t.Buffer[:0]
	}
	t.Buffer = append(t.Buffer, data...)
	t.Packets[st.filled].Length = len(data)
	st.filled++
	if st.filled == len(t.Packets) {
		st.filled = 0
		st.free = st.free[1:]
		st.ready = append(st.ready, t)
	}
	if st.started || len(st.ready)*2 >= len(st.transfers) {
		for _, t := range st.ready {
			if err = s.dev.Submit(t); err != nil {
				break
			}
			st.running++
			st.started = true
		}
		st.ready = nil
	}
	s.mu.Unlock()
	if err != nil {
		slog.Debug("USB stream", "endpoint", h.Endpoint, "error", err)
		s.isoFailed(st)
	}
	return nil
}

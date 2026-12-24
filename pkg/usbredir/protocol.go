// Package usbredir gives a USB device of this computer to a VM over a
// connection, with the usbredir protocol that QEMU and KubeVirt speak:
// https://gitlab.freedesktop.org/spice/usbredir/-/blob/main/docs/usb-redirection-protocol.md
//
// It is the side that has the device. It needs only a file descriptor of the
// device, so it works in a sandbox, where a portal opens the device.
package usbredir

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
)

// Kinds of messages.
const (
	msgHello             = 0
	msgDeviceConnect     = 1
	msgDeviceDisconnect  = 2
	msgReset             = 3
	msgInterfaceInfo     = 4
	msgEPInfo            = 5
	msgSetConfiguration  = 6
	msgGetConfiguration  = 7
	msgConfiguration     = 8
	msgSetAltSetting     = 9
	msgGetAltSetting     = 10
	msgAltSetting        = 11
	msgStartIso          = 12
	msgStopIso           = 13
	msgIsoStatus         = 14
	msgStartInterrupt    = 15
	msgStopInterrupt     = 16
	msgInterruptStatus   = 17
	msgAllocBulkStreams  = 18
	msgFreeBulkStreams   = 19
	msgBulkStreamsStatus = 20
	msgCancelData        = 21
	msgFilterReject      = 22
	msgFilterFilter      = 23
	msgDisconnectAck     = 24
	msgStartBulk         = 25
	msgStopBulk          = 26
	msgBulkStatus        = 27
	msgControl           = 100
	msgBulk              = 101
	msgIso               = 102
	msgInterrupt         = 103
)

// Status says how a transfer or a request ended. The values are those of the
// protocol.
type Status uint8

const (
	StatusSuccess Status = iota
	StatusCancelled
	StatusInvalid
	StatusIOError
	StatusStall
	StatusTimeout
	StatusBabble
)

// Capabilities, as bits of the hello message.
const (
	capConnectVersion  = 1 << 1
	capDisconnectAck   = 1 << 3
	capEPMaxPacketSize = 1 << 4
	cap64BitIDs        = 1 << 5
	cap32BitBulk       = 1 << 6

	ourCaps = capConnectVersion | capDisconnectAck | capEPMaxPacketSize | cap64BitIDs | cap32BitBulk
)

const (
	// maxData limits one transfer. The kernel allows 16 MiB for all of them.
	maxData    = 16 << 20
	maxMessage = maxData + 64
	helloText  = "corral"
)

type message struct {
	kind uint32
	id   uint64
	body []byte
}

// wire reads and writes messages. Both sides use short ids until each knows
// what the other one can do.
type wire struct {
	r      io.Reader
	w      io.Writer
	common uint32 // capabilities of both sides
}

func (w *wire) read() (message, error) {
	var head [16]byte
	size := 12
	if w.common&cap64BitIDs != 0 {
		size = 16
	}
	if _, err := io.ReadFull(w.r, head[:size]); err != nil {
		return message{}, err
	}
	m := message{kind: binary.LittleEndian.Uint32(head[:]), id: uint64(binary.LittleEndian.Uint32(head[8:]))}
	if size == 16 {
		m.id = binary.LittleEndian.Uint64(head[8:])
	}
	n := binary.LittleEndian.Uint32(head[4:])
	if n > maxMessage {
		return message{}, fmt.Errorf("a USB message of %d bytes is too large", n)
	}
	// Grows with what arrives, so a length alone does not take memory.
	var body bytes.Buffer
	if _, err := io.CopyN(&body, w.r, int64(n)); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return message{}, err
	}
	m.body = body.Bytes()
	return m, nil
}

// write sends one message in one call, made of fixed-size values and bytes.
func (w *wire) write(kind uint32, id uint64, parts ...any) error {
	var body []byte
	var err error
	for _, p := range parts {
		if data, ok := p.([]byte); ok {
			body = append(body, data...)
		} else if body, err = binary.Append(body, binary.LittleEndian, p); err != nil {
			return err
		}
	}
	out := make([]byte, 0, 16+len(body))
	out = binary.LittleEndian.AppendUint32(out, kind)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(body)))
	if w.common&cap64BitIDs != 0 {
		out = binary.LittleEndian.AppendUint64(out, id)
	} else {
		out = binary.LittleEndian.AppendUint32(out, uint32(id))
	}
	_, err = w.w.Write(append(out, body...))
	return err
}

// hello tells the other side what we can do and learns what it can do.
func (w *wire) hello() error {
	var version [64]byte
	copy(version[:], helloText)
	if err := w.write(msgHello, 0, version[:], uint32(ourCaps)); err != nil {
		return err
	}
	m, err := w.read()
	if err != nil {
		return err
	}
	if m.kind != msgHello || len(m.body) < 64 {
		return fmt.Errorf("the VM did not answer with the USB protocol")
	}
	if len(m.body) >= 68 { // The first version had no capabilities.
		w.common = ourCaps & binary.LittleEndian.Uint32(m.body[64:])
	}
	return nil
}

// decode reads a fixed-size header and returns what comes after it.
func decode(body []byte, header any) ([]byte, error) {
	n, err := binary.Decode(body, binary.LittleEndian, header)
	if err != nil {
		return nil, fmt.Errorf("a USB message is too short: %w", err)
	}
	return body[n:], nil
}

type controlHeader struct {
	Endpoint, Request, RequestType uint8
	Status                         Status
	Value, Index, Length           uint16
}

type bulkHeader struct {
	Endpoint uint8
	Status   Status
	Length   uint16
	Stream   uint32
}

type packetHeader struct {
	Endpoint uint8
	Status   Status
	Length   uint16
}

type isoStart struct{ Endpoint, Packets, Transfers uint8 }

type endpointStatus struct {
	Status   Status
	Endpoint uint8
}

type altStatus struct {
	Status         Status
	Interface, Alt uint8
}

package rfb

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// QEMU gives the clipboard of the guest only to a client that asks for the
// extended clipboard (vnc_server_cut_text_caps in QEMU's ui/vnc-clipboard.c),
// and takes text for the guest only in a cut text message. Both go from the
// client to the server, so the rule can hold on that side alone, and the
// picture passes untouched.

// encodingExtendedClipboard is the pseudo-encoding with which a client asks.
const encodingExtendedClipboard = 0xC0A1E5CE

const (
	msgSetPixelFormat = 0
	msgClientCutText  = 6
	msgXvp            = 250
	msgSetDesktopSize = 251
	msgQEMU           = 255
)

// ErrProtocol is returned for a client whose bytes the filter does not
// understand. It cannot say then what the server would make of them.
var ErrProtocol = errors.New("the VNC client says something that Corral does not know")

// WithoutClipboard reads what a VNC client sends to a QEMU server, and leaves
// out everything about the clipboard. It ends with ErrProtocol at the first
// message that it does not know.
func WithoutClipboard(client io.Reader) io.Reader {
	f := &clipboardFilter{from: bufio.NewReader(client)}
	f.next = f.version
	return f
}

type clipboardFilter struct {
	from *bufio.Reader
	next func() error // reads one message into out
	out  bytes.Buffer
	err  error
}

func (f *clipboardFilter) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for f.out.Len() == 0 {
		if f.err != nil {
			return 0, f.err
		}
		f.err = f.next()
	}
	return f.out.Read(p)
}

// take reads n bytes.
func (f *clipboardFilter) take(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := io.ReadFull(f.from, b)
	return b, err
}

// version accepts the versions in which the client names the security type. In
// 3.3 the server does, and the filter does not see it.
func (f *clipboardFilter) version() error {
	b, err := f.take(12)
	if err != nil {
		return err
	}
	if s := string(b); s != "RFB 003.007\n" && s != "RFB 003.008\n" {
		return fmt.Errorf("%w: version %q", ErrProtocol, s)
	}
	f.out.Write(b)
	f.next = f.security
	return nil
}

func (f *clipboardFilter) security() error {
	b, err := f.take(1)
	if err != nil {
		return err
	}
	if b[0] != securityNone {
		return fmt.Errorf("%w: security type %d", ErrProtocol, b[0])
	}
	f.out.Write(b)
	f.next = f.init
	return nil
}

func (f *clipboardFilter) init() error {
	b, err := f.take(1) // whether others may stay
	if err == nil {
		f.out.Write(b)
		f.next = f.message
	}
	return err
}

// message reads one message. The lengths are those of protocol_client_msg in
// QEMU's ui/vnc.c.
func (f *clipboardFilter) message() error {
	kind, err := f.from.ReadByte()
	if err != nil {
		return err
	}
	pass := func(n int) error {
		b, err := f.take(n)
		if err == nil {
			f.out.WriteByte(kind)
			f.out.Write(b)
		}
		return err
	}
	switch kind {
	case msgSetPixelFormat:
		return pass(19)
	case msgSetEncodings:
		return f.encodings()
	case msgFramebufferUpdateRequest:
		return pass(9)
	case msgKeyEvent:
		return pass(7)
	case msgPointerEvent:
		return pass(5)
	case msgXvp:
		return pass(3)
	case msgClientCutText:
		return f.cutText()
	case msgSetDesktopSize:
		b, err := f.from.Peek(7)
		if err != nil {
			return err
		}
		return pass(7 + 16*int(b[5]))
	case msgQEMU:
		b, err := f.from.Peek(3)
		if err != nil {
			return err
		}
		switch op := binary.BigEndian.Uint16(b[1:]); {
		case b[0] == 0: // a key with its scan code
			return pass(11)
		case b[0] == 1 && op <= 1: // sound on, off
			return pass(3)
		case b[0] == 1 && op == 2: // the format of the sound
			return pass(9)
		}
	}
	return fmt.Errorf("%w: message %d", ErrProtocol, kind)
}

func (f *clipboardFilter) encodings() error {
	head, err := f.take(3)
	if err != nil {
		return err
	}
	list, err := f.take(4 * int(binary.BigEndian.Uint16(head[1:])))
	if err != nil {
		return err
	}
	var kept []byte
	for ; len(list) > 0; list = list[4:] {
		if binary.BigEndian.Uint32(list) != encodingExtendedClipboard {
			kept = append(kept, list[:4]...)
		}
	}
	binary.BigEndian.PutUint16(head[1:], uint16(len(kept)/4))
	f.out.WriteByte(msgSetEncodings)
	f.out.Write(head)
	f.out.Write(kept)
	return nil
}

func (f *clipboardFilter) cutText() error {
	head, err := f.take(7)
	if err != nil {
		return err
	}
	// A negative length is that of an extended message.
	n := int64(int32(binary.BigEndian.Uint32(head[3:])))
	_, err = io.CopyN(io.Discard, f.from, max(n, -n))
	return err
}

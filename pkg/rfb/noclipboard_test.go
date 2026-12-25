package rfb

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"testing"
	"testing/iotest"
)

func TestWithoutClipboard(t *testing.T) {
	hello := []byte("RFB 003.008\n\x01\x01")
	message := func(kind byte, more int, set map[int]byte) []byte {
		b := make([]byte, more+1)
		for i := range b {
			b[i] = byte(i) // something that a wrong length would take for a message
		}
		b[0] = kind
		for i, v := range set {
			b[i] = v
		}
		return b
	}
	pass := [][]byte{
		message(0, 19, nil), message(3, 9, nil), message(4, 7, nil), message(5, 5, nil), message(250, 3, nil),
		message(251, 7+32, map[int]byte{6: 2}), message(255, 11, map[int]byte{1: 0}),
		message(255, 3, map[int]byte{1: 1, 2: 0, 3: 1}), message(255, 9, map[int]byte{1: 1, 2: 0, 3: 2}),
		{2, 0, 0, 1, 0, 0, 0, 7}, {2, 0, 0, 0},
	}
	for _, tt := range []struct{ in, want []byte }{
		{[]byte{2, 0, 0, 3, 0, 0, 0, 7, 0xC0, 0xA1, 0xE5, 0xCE, 0, 0, 0, 1}, []byte{2, 0, 0, 2, 0, 0, 0, 7, 0, 0, 0, 1}},
		{append([]byte{6, 0, 0, 0, 0, 0, 0, 6}, "secret"...), nil},
		{append([]byte{6, 0, 0, 0, 0xFF, 0xFF, 0xFF, 0xFA}, "secret"...), nil},
		{[]byte{6, 0, 0, 0, 0, 0, 0, 0}, nil},
		{slices.Concat(pass...), slices.Concat(pass...)},
	} {
		// The next message arrives whole, so the lengths fit.
		after := message(4, 7, nil)
		in := slices.Concat(hello, tt.in, after)
		for name, r := range map[string]io.Reader{"at once": bytes.NewReader(in), "byte by byte": iotest.OneByteReader(bytes.NewReader(in))} {
			got, err := io.ReadAll(WithoutClipboard(r))
			if want := slices.Concat(hello, tt.want, after); err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s: % x became % x, %v; want % x", name, in, got, err, want)
			}
		}
	}
}

// A client that says something unknown could hide a cut text in it.
func TestWithoutClipboard_EndsAtWhatItDoesNotKnow(t *testing.T) {
	for name, in := range map[string]string{
		"a version without a security type": "RFB 003.003\n\x01",
		"no version":                        "GET / HTTP/1.1\r\n",
		"a password":                        "RFB 003.008\n\x02",
		"a message":                         "RFB 003.008\n\x01\x01\x07",
		"a QEMU message":                    "RFB 003.008\n\x01\x01\xff\x02\x00\x00",
	} {
		if _, err := io.ReadAll(WithoutClipboard(bytes.NewReader([]byte(in + string(make([]byte, 64)))))); !errors.Is(err, ErrProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

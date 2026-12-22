package rfb

import (
	"bufio"
	"bytes"
	"testing"
)

// FuzzReadMessage feeds the client whatever a VNC peer might send after the
// handshake. A message that parses must be framed exactly: it still parses
// when nothing follows it, and does not when its last byte is missing.
// Losing that would make every later message on the connection garbage.
//
// Run longer with: go test ./pkg/rfb -run=^$ -fuzz=FuzzReadMessage -fuzztime=30s
func FuzzReadMessage(f *testing.F) {
	const bpp32 = 4
	rawUpdate := []byte{msgFramebufferUpdate, 0, 0, 1, 0, 0, 0, 0, 0, 2, 0, 1, 0, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8}
	// A pointer type report and a Raw rectangle in one update.
	mixedUpdate := append(pointerTypeUpdate(true), rawUpdate[4:]...)
	mixedUpdate[3] = 2

	for _, seed := range [][]byte{
		{},
		{msgBell},
		{msgBell, msgBell}, // a second message must stay unread
		{msgServerCutText, 0, 0, 0, 0, 0, 0, 3, 'a', 'b', 'c'},
		{msgServerCutText, 0, 0, 0, 0xff, 0xff, 0xff, 0xff}, // length far past the data
		{msgSetColourMapEntries, 0, 0, 0, 0, 1, 1, 2, 3, 4, 5, 6},
		{msgSetColourMapEntries, 0, 0, 0, 0xff, 0xff},
		{msgFramebufferUpdate, 0, 0, 0}, // no rectangles
		{msgFramebufferUpdate, 0, 0xff, 0xff},
		rawUpdate,
		rawUpdate[:len(rawUpdate)-1],
		{msgFramebufferUpdate, 0, 0, 1, 0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0}, // largest rectangle
		{msgFramebufferUpdate, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 1},             // CopyRect, not requested
		pointerTypeUpdate(true),
		pointerTypeUpdate(false),
		mixedUpdate,
		{0xff}, // unknown message type
	} {
		f.Add(seed, uint8(bpp32))
	}
	f.Add(rawUpdate, uint8(1))

	f.Fuzz(func(t *testing.T, data []byte, bytesPerPixel uint8) {
		// The handshake accepts 8 to 248 bits per pixel, in whole bytes.
		if bytesPerPixel < 1 || bytesPerPixel > 31 {
			t.Skip()
		}
		// read parses one message from b and reports how much of b it used.
		read := func(b []byte) (pixels bool, used int, mode pointerMode, err error) {
			src := bytes.NewReader(b)
			c := &Client{reader: bufio.NewReader(src), bytesPerPixel: int(bytesPerPixel)}
			pixels, err = c.readMessage()
			return pixels, len(b) - src.Len() - c.reader.Buffered(), c.pointerMode, err
		}

		pixels, used, mode, err := read(data)
		if err != nil {
			if pixels {
				t.Fatalf("readMessage(%v) reported pixels with error %v", data, err)
			}
			return
		}
		if used < 1 {
			t.Fatalf("readMessage(%v) succeeded without reading anything", data)
		}
		if data[0] != msgFramebufferUpdate && (pixels || mode != pointerUnknown) {
			t.Fatalf("message type %d reported pixels=%v, pointer mode %d; only an update may", data[0], pixels, mode)
		}

		message := data[:used]
		pixels2, used2, mode2, err := read(message)
		if err != nil || pixels2 != pixels || used2 != used || mode2 != mode {
			t.Fatalf("readMessage(%v) alone = pixels %v, %d bytes, mode %d, %v; with data after it: %v, %d, %d",
				message, pixels2, used2, mode2, err, pixels, used, mode)
		}
		if _, _, _, err := read(message[:used-1]); err == nil {
			t.Fatalf("readMessage(%v) accepted a message missing its last byte", message[:used-1])
		}
	})
}

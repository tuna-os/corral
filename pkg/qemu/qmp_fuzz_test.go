package qemu

import (
	"bytes"
	"image/color"
	"testing"
)

// A screendump is a file on disk that QEMU wrote, and a corrupt or truncated
// one is indistinguishable from hostile input. Decoding must return an error
// instead of panicking or handing back an empty image as if it had succeeded.
//
// Run longer with: go test ./pkg/qemu -run=^$ -fuzz=FuzzDecodePPM -fuzztime=30s
func FuzzDecodePPM(f *testing.F) {
	for _, seed := range [][]byte{
		makePPM(2, 2, color.RGBA{R: 10, G: 20, B: 30, A: 255}),
		[]byte("P6\n# a comment\n1 1\n255\n\x64\x96\xc8"),
		[]byte("P5\n1 1\n255\n\x00"),
		[]byte("P6\n1 1\n65535\n\x00\x00"),
		[]byte("P6\n2 2\n255\n\x01\x02\x03"),
		[]byte("P6\n-1 1\n255\n"),
		[]byte("P6\n1 -1\n255\n"),
		[]byte("P6\n0 1\n255\n"),
		[]byte("P6\n1 0\n255\n"),
		[]byte("P6\n20000 1\n255\n"),
		[]byte("P6\n4097 4097\n255\n"),
		[]byte("P6\n100000 100000\n255\n"),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		img, err := decodePPMReader(bytes.NewReader(data))
		if err != nil {
			return
		}
		if img == nil {
			t.Fatal("decodePPMReader returned a nil image with a nil error")
		}
		if b := img.Bounds(); b.Empty() {
			t.Fatalf("decodePPMReader returned empty bounds %v with a nil error", b)
		}
	})
}

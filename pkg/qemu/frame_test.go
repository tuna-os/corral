package qemu

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStdDev_BlankAndPainted(t *testing.T) {
	// A screen that never painted is uniform. This is the whole basis of the
	// blank verdict, so both ends of it are pinned here.
	black := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			black.SetRGBA(x, y, color.RGBA{A: 255})
		}
	}
	if got := stdDev(black); got != 0 {
		t.Errorf("an all-black frame has deviation %v, want 0", got)
	}

	grey := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			grey.SetRGBA(x, y, color.RGBA{R: 90, G: 90, B: 90, A: 255})
		}
	}
	if got := stdDev(grey); got != 0 {
		t.Errorf("a uniform grey frame has deviation %v, want 0 — flat is flat, whatever the colour", got)
	}

	// Half black, half white: as painted as a frame gets.
	painted := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			shade := uint8(0)
			if x > 31 {
				shade = 255
			}
			painted.SetRGBA(x, y, color.RGBA{R: shade, G: shade, B: shade, A: 255})
		}
	}
	if got := stdDev(painted); got <= BlankStdDev {
		t.Errorf("a painted frame has deviation %v, which reads as blank", got)
	}
}

func TestFrameBlank(t *testing.T) {
	if !(Frame{StdDev: 0}).Blank() {
		t.Error("a deviation of zero is blank")
	}
	if !(Frame{StdDev: BlankStdDev}).Blank() {
		t.Error("the threshold itself counts as blank")
	}
	if (Frame{StdDev: 0.3}).Blank() {
		t.Error("a painted frame is not blank")
	}
}

func TestCapture(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)

	vmDir := filepath.Join(VMHome(), "capturevm")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeQMPServer(t, filepath.Join(vmDir, "qmp.sock"))

	// A directory that does not exist yet: the frame recorder writes into
	// artifacts/frames, which nothing else creates.
	out := filepath.Join(tmp, "frames", "f000000.png")
	frame, err := Capture("capturevm", out)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if frame.Path != out {
		t.Errorf("path = %q", frame.Path)
	}
	// The fake server's screendump is one flat pixel.
	if frame.Width != 1 || frame.Height != 1 {
		t.Errorf("size = %dx%d, want 1x1", frame.Width, frame.Height)
	}
	if !frame.Blank() {
		t.Errorf("a single flat pixel should read as blank, deviation %v", frame.StdDev)
	}
	// The hash binds the frame to the file it wrote.
	if read, err := AnalyzePNG(out); err != nil || frame.SHA256 == "" || read != frame {
		t.Errorf("read back %+v (%v), want %+v", read, err, frame)
	}
}

func TestCapture_NoSocket(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, err := Capture("never-started", "")
	if err == nil || !strings.Contains(err.Error(), "QMP socket") {
		t.Errorf("expected a missing-socket error, got %v", err)
	}
}

// AnalyzePNG judges a PNG captured elsewhere (a KubeVirt VNC screenshot) with
// the same measurements Capture reports.
func TestAnalyzePNG(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for y := range 30 {
		for x := range 40 {
			if x >= 20 {
				img.Set(x, y, color.White)
			} else {
				img.Set(x, y, color.Black)
			}
		}
	}
	path := filepath.Join(t.TempDir(), "frame.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	frame, err := AnalyzePNG(path)
	if err != nil {
		t.Fatalf("AnalyzePNG: %v", err)
	}
	if frame.Path != path || frame.Width != 40 || frame.Height != 30 {
		t.Errorf("frame = %+v, want %s at 40x30", frame, path)
	}
	if frame.StdDev != stdDev(img) || frame.Blank() {
		t.Errorf("deviation %v: want %v and a painted verdict", frame.StdDev, stdDev(img))
	}

	if err := os.WriteFile(path, []byte("not a png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := AnalyzePNG(path); err == nil {
		t.Error("AnalyzePNG of a non-PNG should fail")
	}
}

func TestQcodesFor(t *testing.T) {
	for _, tc := range []struct {
		in   rune
		want []string
	}{
		{in: 'a', want: []string{"a"}},
		{in: 'Z', want: []string{"shift", "z"}},
		{in: '7', want: []string{"7"}},
		{in: ' ', want: []string{"spc"}},
		{in: '\n', want: []string{"ret"}},
		{in: '-', want: []string{"minus"}},
		{in: '_', want: []string{"shift", "minus"}},
		{in: '!', want: []string{"shift", "1"}},
	} {
		got, ok := qcodesFor(tc.in)
		if !ok {
			t.Errorf("%q has no mapping", tc.in)
			continue
		}
		if strings.Join(got, "+") != strings.Join(tc.want, "+") {
			t.Errorf("%q maps to %v, want %v", tc.in, got, tc.want)
		}
	}
	// A character with no US-keyboard mapping must be refused, not dropped: a
	// passphrase quietly missing a character fails like the guest's fault.
	if _, ok := qcodesFor('é'); ok {
		t.Error("é should have no mapping")
	}
}

func TestSendKeys_RefusesWhatItCannotType(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	err := SendKeys("gate", "påsswørd")
	if err == nil || !strings.Contains(err.Error(), "cannot type") {
		t.Errorf("expected a refusal naming the character, got %v", err)
	}
}

func TestSendKey_NoKeys(t *testing.T) {
	if err := SendKey("gate"); err == nil {
		t.Error("sending no keys is a programming error")
	}
}

package vmtest

import (
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/qemu"
)

// writeFrame writes a real PNG, painted or flat, and says what it is.
func writeFrame(t *testing.T, path string, painted bool) *qemu.Frame {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 32, 32))
	if painted {
		for y := range 32 {
			for x := range 16 {
				img.SetGray(x, y, color.Gray{Y: 255})
			}
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(png.Encode(f, img), f.Close()); err != nil {
		t.Fatal(err)
	}
	return &qemu.Frame{Path: path, Width: 32, Height: 32, StdDev: 0.5, SHA256: hashOf(t, path)}
}

func hashOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256Of(data)
}

// repaint replaces the frame at path with another painted one, as anything
// that can write to the artifact directory could.
func repaint(t *testing.T, path string) {
	t.Helper()
	writeFrame(t, path, true)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A PNG reader ignores what follows the image.
	mustWrite(t, path, string(data)+"another frame")
}

// A run that requires paint passes on a frame it can prove, and on nothing
// else. Every other outcome fails and names itself.
func TestRequirePaint(t *testing.T) {
	const bootA, bootB = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	type screen = func(t *testing.T, path string) (*qemu.Frame, error)
	painted := screen(func(t *testing.T, path string) (*qemu.Frame, error) { return writeFrame(t, path, true), nil })
	raw := func(data string) screen {
		return func(t *testing.T, path string) (*qemu.Frame, error) {
			if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
			return &qemu.Frame{Path: path, StdDev: 1, SHA256: sha256Of([]byte(data))}, nil
		}
	}
	for _, tc := range []struct {
		name    string
		screen  screen
		bootIDs []string
		want    CaptureStatus
	}{
		{name: "a painted frame", screen: painted, bootIDs: []string{bootA}, want: CaptureOK},
		{name: "a guest whose boot ID cannot be read", screen: painted, want: "unbound"},
		{name: "a boot ID that is only readable after the capture", screen: painted, bootIDs: []string{"", bootA}, want: "unbound"},
		{name: "a boot ID that is only readable before the capture", screen: painted, bootIDs: []string{bootA, ""}, want: "unbound"},
		{name: "a capture error", want: CaptureError,
			screen: func(*testing.T, string) (*qemu.Frame, error) { return nil, errors.New("no QMP socket") }},
		{name: "no frame and no error", want: CaptureMissing,
			screen: func(*testing.T, string) (*qemu.Frame, error) { return nil, nil }},
		{name: "a claimed frame that was never written", want: CaptureMissing,
			screen: func(_ *testing.T, path string) (*qemu.Frame, error) { return &qemu.Frame{Path: path, StdDev: 1}, nil }},
		{name: "an unsupported transport", want: CaptureUnsupported,
			screen: func(*testing.T, string) (*qemu.Frame, error) { return nil, ErrCaptureUnsupported }},
		// The claimed deviation says painted; the file says otherwise.
		{name: "a blank frame", want: CaptureBlank,
			screen: func(t *testing.T, path string) (*qemu.Frame, error) { return writeFrame(t, path, false), nil }},
		{name: "an empty file", screen: raw(""), want: CaptureEmpty},
		{name: "a file that is not an image", screen: raw("not a png"), want: CaptureUnreadable},
		{name: "a symlink", want: CaptureUnreadable,
			screen: func(t *testing.T, path string) (*qemu.Frame, error) {
				frame := writeFrame(t, filepath.Join(t.TempDir(), "elsewhere.png"), true)
				if err := os.Symlink(frame.Path, path); err != nil {
					t.Fatal(err)
				}
				return &qemu.Frame{Path: path, StdDev: 1}, nil
			}},
		{name: "a frame from another run's directory", want: CaptureStale,
			screen: func(t *testing.T, _ string) (*qemu.Frame, error) {
				return writeFrame(t, filepath.Join(t.TempDir(), "ready.png"), true), nil
			}},
		{name: "a frame older than the capture", want: CaptureStale,
			screen: func(t *testing.T, path string) (*qemu.Frame, error) {
				frame, old := writeFrame(t, path, true), time.Now().Add(-time.Hour)
				return frame, os.Chtimes(path, old, old)
			}},
		{name: "a capture that does not say what it wrote", want: CaptureUnbound,
			screen: func(t *testing.T, path string) (*qemu.Frame, error) {
				frame := writeFrame(t, path, true)
				frame.SHA256 = ""
				return frame, nil
			}},
		{name: "a guest that rebooted during the capture", screen: painted, bootIDs: []string{bootA, bootB}, want: CaptureStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			artifacts := t.TempDir()
			// An earlier run's good frame is lying around, and must never count.
			writeFrame(t, filepath.Join(artifacts, "ready.png"), true)
			host := &fakeHost{readyBy: readyBySSH, now: time.Unix(1_000_000, 0), bootIDs: tc.bootIDs,
				capture: func(path string) (*qemu.Frame, error) { return tc.screen(t, path) }}
			spec := &Spec{Name: "vt", Bootc: "img", Artifacts: artifacts, Screenshots: Screenshots{RequirePaint: true}}

			result, err := host.runner().Run(spec, nil)

			if result.Capture == nil || result.Capture.Status != tc.want || result.Capture.RunID != result.RunID {
				t.Fatalf("capture = %+v, want status %q bound to run %s", result.Capture, tc.want, result.RunID)
			}
			if tc.want == CaptureOK {
				if err != nil || result.ExitCode != ExitOK || result.Capture.SHA256 == "" {
					t.Errorf("a proven frame failed: %v, capture %+v", err, result.Capture)
				}
				return
			}
			if err == nil || result.ExitCode != ExitBlank || result.Status != "failed" {
				t.Fatalf("exit %d, status %q, err %v; want exit %d", result.ExitCode, result.Status, err, ExitBlank)
			}
			if tc.want != CaptureBlank && !strings.Contains(err.Error(), string(tc.want)) {
				t.Errorf("err = %v, want it to name %q", err, tc.want)
			}
			if got := paintAssertion(spec, result); got.Status != AssertionFailed || !got.Required {
				t.Errorf("assertion = %+v, want a failed required one", got)
			}
		})
	}
}

// The file can change once the capture has returned, and its new timestamp is as
// fresh as the capture's. Only the bytes that were captured are evidence.
func TestRequirePaint_RewrittenAfterCapture(t *testing.T) {
	for _, tc := range []struct {
		name    string
		painted bool
		rewrite func(t *testing.T, path string)
	}{
		{"a painted frame over a blank one", false, repaint},
		{"another painted frame", true, repaint},
		{"a blank frame over a painted one", true, func(t *testing.T, path string) { writeFrame(t, path, false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := captureFrame
			t.Cleanup(func() { captureFrame = original })
			captureFrame = func(_, path string) (qemu.Frame, error) {
				frame := *writeFrame(t, path, tc.painted)
				if !tc.painted {
					frame.StdDev = 0
				}
				return frame, nil
			}
			artifacts := t.TempDir()
			spec := &Spec{Name: "vt", Screenshots: Screenshots{RequirePaint: true}}
			result := &Result{RunID: "this"}
			reads := 0
			bootID := func() string {
				// The second read follows CaptureFinal.
				if reads++; reads == 2 {
					tc.rewrite(t, filepath.Join(artifacts, "ready.png"))
				}
				return "boot"
			}
			runner := &Runner{Evidence: hostEvidence{}, Clock: systemClock{}}

			runner.capture(spec, artifacts, labelReady, 0, result, nil, bootID)

			if c := result.Capture; c.Status != CaptureStale || c.SHA256 != "" {
				t.Errorf("capture = %+v, want it stale and with no hash", c)
			}
			if err := verdict(spec, result, true); err == nil || result.ExitCode != ExitBlank {
				t.Errorf("exit %d, err %v; want exit %d", result.ExitCode, err, ExitBlank)
			}
		})
	}
}

// A guest that never became ready still had its screen captured. The receipt
// names why that frame is no evidence, and a painted one proves nothing either.
// The run's own failure stays the readiness error.
func TestRequirePaint_NeverReady(t *testing.T) {
	type screen = func(t *testing.T, path string) (*qemu.Frame, error)
	raw := func(data string) screen {
		return func(t *testing.T, path string) (*qemu.Frame, error) {
			mustWrite(t, path, data)
			return &qemu.Frame{Path: path, StdDev: 1, SHA256: sha256Of([]byte(data))}, nil
		}
	}
	for _, tc := range []struct {
		name    string
		screen  screen
		capture CaptureStatus
		want    string
	}{
		{name: "a capture error", capture: CaptureError, want: AssertionFailed,
			screen: func(*testing.T, string) (*qemu.Frame, error) { return nil, errors.New("no QMP socket") }},
		{name: "no frame and no error", capture: CaptureMissing, want: AssertionFailed,
			screen: func(*testing.T, string) (*qemu.Frame, error) { return nil, nil }},
		{name: "a blank frame", capture: CaptureBlank, want: AssertionFailed,
			screen: func(t *testing.T, path string) (*qemu.Frame, error) { return writeFrame(t, path, false), nil }},
		{name: "an empty file", screen: raw(""), capture: CaptureEmpty, want: AssertionFailed},
		{name: "an unreadable file", screen: raw("not a png"), capture: CaptureUnreadable, want: AssertionFailed},
		{name: "a stale frame", capture: CaptureStale, want: AssertionFailed,
			screen: func(t *testing.T, path string) (*qemu.Frame, error) {
				frame, old := writeFrame(t, path, true), time.Now().Add(-time.Hour)
				return frame, os.Chtimes(path, old, old)
			}},
		{name: "a painted failure screen", capture: CaptureOK, want: AssertionNotRun,
			screen: func(t *testing.T, path string) (*qemu.Frame, error) { return writeFrame(t, path, true), nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readyErr := errors.New("timed out waiting for SSH")
			host := &fakeHost{readyErr: readyErr,
				capture: func(path string) (*qemu.Frame, error) { return tc.screen(t, path) }}
			spec := &Spec{Name: "vt", Bootc: "img", Artifacts: t.TempDir(), Screenshots: Screenshots{RequirePaint: true}}

			result, err := host.runner().Run(spec, nil)

			if !errors.Is(err, readyErr) || result.ExitCode != ExitNotReady || result.Failure != readyErr.Error() {
				t.Errorf("exit %d, failure %q, err %v; want exit %d and the readiness error", result.ExitCode, result.Failure, err, ExitNotReady)
			}
			if result.Capture == nil || result.Capture.Status != tc.capture {
				t.Fatalf("capture = %+v, want status %q", result.Capture, tc.capture)
			}
			got := paintAssertion(spec, result)
			if got.Status != tc.want || !got.Required {
				t.Errorf("assertion = %+v, want a required %q", got, tc.want)
			}
			detail := "(" + string(tc.capture) + ")"
			if tc.want == AssertionNotRun {
				detail = "not proof of paint"
			}
			if !strings.Contains(got.Detail, detail) {
				t.Errorf("detail = %q, want it to contain %q", got.Detail, detail)
			}
		})
	}
}

// A capture record that some other run made is not this run's evidence.
func TestRequirePaint_WrongRunOrMoment(t *testing.T) {
	for _, c := range []*Capture{
		{Label: labelReady, RunID: "other", Status: CaptureOK},
		{Label: labelFailure, RunID: "this", Status: CaptureOK},
	} {
		if err := paintFailure(&Result{RunID: "this", Capture: c}); err == nil || !strings.Contains(err.Error(), "stale") {
			t.Errorf("capture %+v: err = %v, want stale", c, err)
		}
	}
}

// A guest that is ready by its console says nothing about its boot. The frame is
// bound to one over SSH, or it is not evidence.
func TestRequirePaint_ConsoleMarkerIsBoundToTheBoot(t *testing.T) {
	const boot = "11111111-1111-1111-1111-111111111111"
	for _, tc := range []struct {
		name    string
		sshErr  error
		bootIDs []string
		want    CaptureStatus
	}{
		{"SSH gives the boot ID", nil, []string{boot}, CaptureOK},
		{"the guest rebooted", nil, []string{boot, "22222222-2222-2222-2222-222222222222"}, CaptureStale},
		{"SSH gives no boot ID", nil, nil, "unbound"},
		{"SSH never answers", errors.New("refused"), []string{boot}, "unbound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeHost{readyBy: readyByMarker, sshErr: tc.sshErr, bootIDs: tc.bootIDs,
				capture: func(path string) (*qemu.Frame, error) { return writeFrame(t, path, true), nil }}
			spec := &Spec{Name: "vt", Bootc: "img", Artifacts: t.TempDir(), Screenshots: Screenshots{RequirePaint: true}}
			result, err := host.runner().Run(spec, nil)
			if result.Capture == nil || result.Capture.Status != tc.want {
				t.Fatalf("capture = %+v, want %q", result.Capture, tc.want)
			}
			if tc.want == CaptureOK {
				if err != nil || result.Capture.BootID != boot || result.BootID != boot {
					t.Errorf("err %v, capture %+v, boot %q", err, result.Capture, result.BootID)
				}
			} else if err == nil || result.ExitCode != ExitBlank {
				t.Errorf("exit %d, err %v; want exit %d", result.ExitCode, err, ExitBlank)
			}
		})
	}
}

// Without the requirement a failed capture does not fail the run, and does not
// count as coverage either.
func TestOptionalPaint_IsNeverCoverage(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New("no QMP socket"), AssertionNotRequested},
		{ErrCaptureUnsupported, AssertionUnsupported},
	} {
		host := &fakeHost{readyBy: readyBySSH, capture: func(string) (*qemu.Frame, error) { return nil, tc.err }}
		spec := &Spec{Name: "vt", Bootc: "img", Artifacts: t.TempDir()}
		result, err := host.runner().Run(spec, nil)
		if err != nil {
			t.Fatalf("%v: optional capture failed the run: %v", tc.err, err)
		}
		if got := paintAssertion(spec, result); got.Status != tc.want || got.Required {
			t.Errorf("%v: assertion = %+v, want optional %q", tc.err, got, tc.want)
		}
	}
}

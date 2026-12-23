package vmtest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tuna-os/corral/pkg/qemu"
)

// The final frame, and whether it may stand as evidence for this run.

// CaptureStatus says what the final capture produced. Only CaptureOK can
// satisfy a required-paint assertion.
type CaptureStatus string

// Capture statuses, one per way a frame can fail to be evidence.
const (
	CaptureOK          CaptureStatus = "captured"
	CaptureBlank       CaptureStatus = "blank"
	CaptureMissing     CaptureStatus = "missing"
	CaptureError       CaptureStatus = "capture-error"
	CaptureUnreadable  CaptureStatus = "unreadable"
	CaptureEmpty       CaptureStatus = "empty"
	CaptureStale       CaptureStatus = "stale"
	CaptureUnsupported CaptureStatus = "unsupported"
	// CaptureUnbound is a frame that nothing ties to the tested boot, or to the
	// capture.
	CaptureUnbound CaptureStatus = "unbound"
)

// ErrCaptureUnsupported is what an EvidenceCollector returns when its transport
// cannot take a frame at all, as opposed to having tried and failed.
var ErrCaptureUnsupported = errors.New("this transport cannot capture the screen")

// Capture labels: which moment the final frame shows.
const (
	labelReady   = "ready"
	labelFailure = "failure"
)

// Capture is the record of the final frame, bound to the run and the boot it
// was taken in.
type Capture struct {
	Label  string        `json:"label"`
	Status CaptureStatus `json:"status"`
	// Detail says why Status is not "captured".
	Detail string `json:"detail,omitempty"`

	RunID string `json:"runId"`
	// BootID is the guest kernel's boot ID, read over SSH both before and after
	// the capture. Empty when either read failed.
	BootID     string    `json:"bootId,omitempty"`
	CapturedAt time.Time `json:"capturedAt"`

	// File is the frame's name inside the artifact directory. The frame is never
	// published, so in a receipt the hash is all that leaves the machine.
	File   string  `json:"file,omitempty"`
	SHA256 string  `json:"sha256,omitempty"`
	Width  int     `json:"width,omitempty"`
	Height int     `json:"height,omitempty"`
	StdDev float64 `json:"stddev"`
}

// mtimeSlack absorbs the coarse clock a filesystem stamps files with.
const mtimeSlack = 2 * time.Second

// capture takes the final frame and records whether it is evidence. budget is
// how long a blank screen may take to paint. bootID reads the guest's boot ID,
// or returns "" when nothing can.
func (r *Runner) capture(spec *Spec, artifacts, label string, budget time.Duration, result *Result, progress func(string), bootID func() string) {
	record := &Capture{Label: label, RunID: result.RunID, CapturedAt: r.Clock.Now()}
	result.Capture = record
	refuse := func(status CaptureStatus, format string, args ...any) {
		record.Status, record.Detail = status, fmt.Sprintf(format, args...)
		result.Note("the %s screenshot is not evidence (%s): %s", label, status, record.Detail)
	}

	want := filepath.Join(artifacts, label+".png")
	// Whatever is at this path is from an earlier run. Gone, it cannot be
	// mistaken for the frame this capture is about to write.
	if err := os.Remove(want); err != nil && !errors.Is(err, os.ErrNotExist) {
		refuse(CaptureError, "could not clear an earlier frame: %v", err)
		return
	}
	before, started := bootID(), time.Now()
	frame, err := r.Evidence.CaptureFinal(spec, artifacts, label, budget, result, progress)
	// Not when the wait for a first paint began, which can be minutes earlier.
	record.CapturedAt = r.Clock.Now()
	result.FinalFrame = frame
	switch {
	case errors.Is(err, ErrCaptureUnsupported):
		refuse(CaptureUnsupported, "%v", err)
		return
	case err != nil:
		refuse(CaptureError, "%v", err)
		return
	case frame == nil:
		refuse(CaptureMissing, "the capture reported no error and no frame")
		return
	case filepath.Clean(frame.Path) != want:
		refuse(CaptureStale, "the frame is %s, not this run's %s", frame.Path, want)
		return
	}
	after := bootID()
	switch {
	case before == after:
		record.BootID = after
	case before != "" && after != "":
		refuse(CaptureStale, "the guest rebooted during the capture (boot %s, then %s)", before, after)
		return
	}

	measured, status, err := inspectFrame(artifacts, filepath.Base(want), frame.SHA256, started)
	if err != nil {
		refuse(status, "%v", err)
		return
	}
	// The file is the evidence, so its own measurements are the ones that
	// count, not what the capture said about it.
	result.FinalFrame = &measured
	record.File, record.SHA256 = filepath.Base(want), measured.SHA256
	record.Width, record.Height, record.StdDev = measured.Width, measured.Height, measured.StdDev
	if measured.Blank() {
		refuse(CaptureBlank, "nothing was painted (framebuffer deviation %.4f, at or under %.2f)", measured.StdDev, qemu.BlankStdDev)
		return
	}
	// A guest that never became ready has no SSH to ask, and its frame is a
	// diagnostic, not proof of anything.
	if record.BootID == "" && label == labelReady {
		refuse(CaptureUnbound, "the guest's boot ID could not be read over SSH before and after the capture")
		return
	}
	record.Status = CaptureOK
}

// inspectFrame reads the frame back from disk, once, and accepts only the bytes
// that the capture says it wrote: a timestamp cannot tell those from a file that
// was replaced a moment later. An error comes with the status that names it.
func inspectFrame(artifacts, name, captured string, notBefore time.Time) (qemu.Frame, CaptureStatus, error) {
	root, err := os.OpenRoot(artifacts)
	if err != nil {
		return qemu.Frame{}, CaptureUnreadable, err
	}
	defer func() { _ = root.Close() }()
	data, info, err := readRegular(root, name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return qemu.Frame{}, CaptureMissing, fmt.Errorf("the capture reported success but wrote no file")
	case err != nil:
		return qemu.Frame{}, CaptureUnreadable, err
	case len(data) == 0:
		return qemu.Frame{}, CaptureEmpty, fmt.Errorf("%s is empty", name)
	case info.ModTime().Before(notBefore.Add(-mtimeSlack)):
		return qemu.Frame{}, CaptureStale, fmt.Errorf("%s was written before this capture started", name)
	case captured == "":
		return qemu.Frame{}, CaptureUnbound, fmt.Errorf("the capture did not report the hash of the frame that it wrote")
	case sha256Of(data) != captured:
		return qemu.Frame{}, CaptureStale, fmt.Errorf("%s changed after it was captured", name)
	}
	frame, err := qemu.AnalyzePNGData(filepath.Join(artifacts, name), data)
	if err != nil {
		return qemu.Frame{}, CaptureUnreadable, err
	}
	return frame, "", nil
}

func sha256Of(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// showsReadyGuest reports whether the capture is run's own, taken once the guest
// was ready.
func (c *Capture) showsReadyGuest(run string) bool {
	return c.RunID == run && c.Label == labelReady
}

// paintFailure reports why result does not prove that the ready guest painted,
// or nil when it does. No capture record is a failure: absence of evidence is
// what required paint exists to catch.
func paintFailure(result *Result) error {
	c := result.Capture
	switch {
	case c == nil:
		return fmt.Errorf("required paint is unproven (%s): no capture was recorded", CaptureMissing)
	case !c.showsReadyGuest(result.RunID):
		return fmt.Errorf("required paint is unproven (%s): the frame belongs to run %q, label %q", CaptureStale, c.RunID, c.Label)
	case c.Status == CaptureBlank:
		return fmt.Errorf("the guest booted but never painted anything (framebuffer deviation %.4f, at or under %.2f) — see %s",
			c.StdDev, qemu.BlankStdDev, c.File)
	case c.Status != CaptureOK:
		return fmt.Errorf("required paint is unproven (%s): %s", c.Status, c.Detail)
	}
	return nil
}

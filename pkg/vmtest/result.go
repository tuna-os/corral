package vmtest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tuna-os/corral/pkg/bootc"
	"github.com/tuna-os/corral/pkg/image/build"
	"github.com/tuna-os/corral/pkg/qemu"
)

// The run's verdict, as a file a later job step can read and an exit code a
// shell can branch on.
//
// One code per failure class, so a pipeline can tell "the image does not boot"
// from "this runner has no KVM" without parsing prose. The same distinction
// TunaOS's iso-e2e.sh makes with its own exit codes, and for the same reason: a
// gate that reports every failure as 1 gets ignored.
const (
	ExitOK = 0
	// ExitSpec is a spec that cannot run: no image, a bad regular expression.
	ExitSpec = 1
	// ExitHost is this machine's fault, not the image's — no podman, no KVM,
	// no qemu.
	ExitHost = 2
	// ExitLayer is a failure building the derived image: a package that does
	// not exist, a build script that failed.
	ExitLayer = 3
	// ExitBuild is a failure turning the image into a disk (bootc install).
	ExitBuild = 4
	// ExitStart is a failure creating or starting the VM.
	ExitStart = 5
	// ExitNotReady is the image's verdict: it never became ready in time.
	ExitNotReady = 6
	// ExitHook is a post-boot hook that ran and failed.
	ExitHook = 7
	// ExitCheck is an assertion that failed in a guest that did boot.
	ExitCheck = 8
	// ExitBlank is a guest that booted with no proof that it painted anything,
	// where the spec required paint: a blank frame, or no usable frame.
	ExitBlank = 9
	// ExitEvidence is a run that passed and could not publish the evidence for
	// it, where the spec asked for a publication directory.
	ExitEvidence = 10
)

// Result is the whole run, written to result.json.
type Result struct {
	Name    string  `json:"name"`
	Image   string  `json:"image"`
	Layer   Layered `json:"layer"`
	Backend string  `json:"backend"`

	// RunID is random per run, and binds the evidence to it.
	RunID string `json:"runId,omitempty"`
	// BootID is the guest kernel's ID for the boot under test, when SSH could
	// read it.
	BootID string `json:"bootId,omitempty"`
	// Original and Tested identify the image that was asked for and the one
	// that was installed. They differ when a layer was derived, and are empty
	// when container storage could not say.
	Original build.Identity `json:"original"`
	Tested   build.Identity `json:"tested"`
	// ImageSource is where the installed image came from. A registry reference
	// is no proof: a pull that fails falls back to the copy on this host.
	ImageSource bootc.ImageSource `json:"imageSource,omitempty"`

	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	// BootSeconds is from starting the VM to the guest being ready. The number
	// a pipeline graphs.
	BootSeconds float64 `json:"bootSeconds"`

	// Ready is the headline: did the guest come up.
	Ready bool `json:"ready"`
	// ReadyBy is "ssh" or "console-marker".
	ReadyBy string `json:"readyBy,omitempty"`
	// ReadyEvidence is the matched console line, when that was the gate.
	ReadyEvidence string `json:"readyEvidence,omitempty"`

	// SSH is how to reach the guest afterwards, so the caller can run its own
	// tests without repeating any of this.
	SSH SSHAccess `json:"ssh"`

	// Hook is the post-boot hook's outcome, when the image had one.
	Hook *HookResult `json:"hook,omitempty"`
	// Checks are the assertions, in order.
	Checks []CheckResult `json:"checks,omitempty"`

	// Frames are the captured screenshots, oldest first.
	Frames []qemu.Frame `json:"frames,omitempty"`
	// FinalFrame is the last capture, after the guest was ready.
	FinalFrame *qemu.Frame `json:"finalFrame,omitempty"`
	// Capture says whether FinalFrame is evidence for this run.
	Capture *Capture `json:"capture,omitempty"`
	// FinalFrameAttempts is how many captures FinalFrame took. More than one
	// means the guest was ready before it had painted.
	FinalFrameAttempts int `json:"finalFrameAttempts,omitempty"`
	// Video is the assembled timelapse, when ffmpeg was available.
	Video string `json:"video,omitempty"`
	// SerialLog is the guest console, copied into the artifacts.
	SerialLog string `json:"serialLog,omitempty"`
	// Artifacts is the directory holding all of the above.
	Artifacts string `json:"artifacts"`

	// Published is the directory of upload-safe evidence, once it is complete.
	Published string `json:"published,omitempty"`
	// Uploads are the files this run published, whether or not the run or the
	// publication then failed. A caller uploads these and not the directory:
	// corral may be unable to clear the directory of other content.
	Uploads []Upload `json:"uploads,omitempty"`

	// Kept reports whether the VM is still running.
	Kept bool `json:"kept"`
	// Cleanup is what became of the things the run created.
	Cleanup Cleanup `json:"cleanup"`

	// Status is "passed" or "failed", and Failure says what went wrong.
	Status   string `json:"status"`
	ExitCode int    `json:"exitCode"`
	Failure  string `json:"failure,omitempty"`
	// Notes are things a reader should know that are not failures: a skipped
	// video, a fallback generator.
	Notes []string `json:"notes,omitempty"`
}

// Upload is one published file. The file can change once corral has written it,
// so a caller copies it without following a symlink, and uploads the copy only
// when its hash is SHA256.
type Upload struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Cleanup outcomes. An empty one means the run never created the thing.
const (
	CleanupRemoved = "removed"
	CleanupKept    = "kept"
	CleanupFailed  = "failed"
)

// Cleanup is what became of the things the run created.
type Cleanup struct {
	VM           string `json:"vm,omitempty"`
	SSHIdentity  string `json:"sshIdentity,omitempty"`
	LayerContext string `json:"layerContext,omitempty"`
}

// SSHAccess is the guest's front door once the run is over.
type SSHAccess struct {
	User         string `json:"user"`
	Host         string `json:"host"`
	Port         int    `json:"port"`
	IdentityFile string `json:"identityFile"`
	// Command is a ready-to-paste ssh invocation.
	Command string `json:"command"`
}

// HookResult is what the post-boot hook reported.
type HookResult struct {
	// Ran reports whether a verdict was found at all. A hook that never
	// reported is not a passing hook.
	Ran      bool   `json:"ran"`
	ExitCode int    `json:"exitCode"`
	Log      string `json:"log,omitempty"`
	// Source is "status-file" (read over SSH) or "console" (the marker).
	Source string `json:"source,omitempty"`
}

// CheckResult is one assertion.
type CheckResult struct {
	Command string `json:"command"`
	Passed  bool   `json:"passed"`
	Output  string `json:"output,omitempty"`
	Error   string `json:"error,omitempty"`
}

// Note records something worth reading that is not a failure.
func (r *Result) Note(format string, args ...any) {
	r.Notes = append(r.Notes, fmt.Sprintf(format, args...))
}

// fail marks the result failed with a code, and returns the error so a caller
// can `return r.fail(...)` in one line.
func (r *Result) fail(code int, err error) error {
	r.Status = "failed"
	r.ExitCode = code
	r.Failure = err.Error()
	return err
}

// pass marks the result passed.
func (r *Result) pass() {
	r.Status = "passed"
	r.ExitCode = ExitOK
}

// ResultFile is the name of the JSON summary inside the artifact directory.
const ResultFile = "result.json"

// Write saves the result. Called even when the run failed — especially then.
func (r *Result) Write(dir string) (path string, retErr error) {
	r.Finished = time.Now()
	if r.Status == "" {
		// A run that neither passed nor failed crashed somewhere that did not
		// set a code. Say so rather than reporting a blank verdict.
		r.Status = "failed"
		if r.ExitCode == 0 {
			r.ExitCode = ExitSpec
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path = filepath.Join(dir, ResultFile)
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := f.Close(); err != nil && retErr == nil {
			retErr = err
		}
	}()
	// Keep the result private because it contains host-local identity paths.
	if err := f.Chmod(0o600); err != nil {
		return "", err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		return "", err
	}
	return path, nil
}

// ExitCodeOf reports the exit code a run should exit with. A nil result (the
// spec never parsed) is a spec error.
func ExitCodeOf(r *Result) int {
	if r == nil {
		return ExitSpec
	}
	return r.ExitCode
}

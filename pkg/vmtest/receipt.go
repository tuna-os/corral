package vmtest

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/tuna-os/corral/pkg/bootc"
	"github.com/tuna-os/corral/pkg/image/build"
)

// The receipt: what was tested, by what, and what each assertion found, in a
// form another repository can check without trusting the job log.

// ReceiptSchema names the receipt's shape. A change that breaks a reader gets
// a new version.
const ReceiptSchema = "corral.vmtest.receipt/v1"

// ReceiptFile is the receipt's name inside the publication directory.
const ReceiptFile = "receipt.json"

// HarnessVersion and HarnessCommit identify the corral that ran the test. The
// CLI sets them; empty is reported as missing.
var HarnessVersion, HarnessCommit string

// Assertion statuses. Only AssertionPassed is coverage.
const (
	AssertionPassed       = "passed"
	AssertionFailed       = "failed"
	AssertionNotRun       = "not-run"
	AssertionNotRequested = "not-requested"
	AssertionUnsupported  = "unsupported"
)

// Assertion is one thing the run did, or did not, establish.
type Assertion struct {
	ID       string `json:"id"`
	Required bool   `json:"required"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
}

// Receipt is the published summary of a run.
type Receipt struct {
	Schema  string         `json:"schema"`
	Harness ReceiptHarness `json:"harness"`
	Source  ReceiptSource  `json:"source"`
	Run     ReceiptRun     `json:"run"`
	Image   ReceiptImage   `json:"image"`

	Verdict    ReceiptVerdict `json:"verdict"`
	Assertions []Assertion    `json:"assertions"`
	// Checkpoint is the screen-painted assertion in the shared vocabulary.
	Checkpoint Checkpoint    `json:"checkpoint"`
	Capture    *Capture      `json:"capture,omitempty"`
	Files      []ReceiptItem `json:"files"`
	Cleanup    Cleanup       `json:"cleanup"`
	Warnings   []string      `json:"warnings,omitempty"`
	// Missing names every identity the run could not establish.
	Missing []string `json:"missing,omitempty"`
}

// ReceiptHarness is the corral that ran the test.
type ReceiptHarness struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Commit  string `json:"commit,omitempty"`
}

// ReceiptSource is the repository whose pipeline asked for the test.
type ReceiptSource struct {
	Repository string `json:"repository,omitempty"`
	Commit     string `json:"commit,omitempty"`
}

// ReceiptRun identifies the run, the CI attempt it was part of, and the boot.
type ReceiptRun struct {
	ID        string    `json:"id"`
	CIRun     string    `json:"ciRun,omitempty"`
	CIAttempt string    `json:"ciAttempt,omitempty"`
	VM        string    `json:"vm"`
	BootID    string    `json:"bootId,omitempty"`
	Started   time.Time `json:"started"`
	Finished  time.Time `json:"finished"`
}

// ReceiptImage separates the image that was asked for from the one that was
// booted.
type ReceiptImage struct {
	Requested string         `json:"requested"`
	Original  build.Identity `json:"original"`
	// TestedReference is empty when the run failed before an image was ready.
	TestedReference string         `json:"testedReference,omitempty"`
	Tested          build.Identity `json:"tested"`
	// TestedSource is where the installed image came from.
	TestedSource bootc.ImageSource `json:"testedSource,omitempty"`
	Derived      bool              `json:"derived"`
	// Modifications is everything that differs from the image as published.
	Modifications []string     `json:"modifications"`
	Shipped       ShippedClaim `json:"shippedImage"`
}

// ShippedClaim says whether this run may be cited as a test of the image as
// published. Any entry in Receipt.Missing disqualifies it. It is about identity
// only; the verdict is separate.
type ShippedClaim struct {
	Qualified bool   `json:"qualified"`
	Reason    string `json:"reason"`
}

// ReceiptVerdict is the gate's answer.
type ReceiptVerdict struct {
	Status   string `json:"status"`
	ExitCode int    `json:"exitCode"`
	Failure  string `json:"failure,omitempty"`
}

// ReceiptItem is one published file.
type ReceiptItem struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
	// Truncated reports that only the end of the original was published.
	Truncated bool `json:"truncated,omitempty"`
}

// Bounds on the receipt's free text.
const (
	maxDetail   = 4 << 10
	maxWarnings = 100
)

func newRunID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("creating a run ID: %w", err)
	}
	return hex.EncodeToString(id[:]), nil
}

// identify records what the original and the tested images resolved to, right
// after they were used. Not knowing is not a failure of the image, so it is a
// note here and a missing identity in the receipt.
func (r *Runner) identify(spec *Spec, result *Result) {
	resolve := func(image string) build.Identity {
		identity, err := r.Image.Identity(spec, image)
		if err != nil {
			result.Note("no complete image identity: %v", err)
		}
		return identity
	}
	result.Original = resolve(spec.Bootc)
	result.Tested = result.Original
	if result.Layer.Derived {
		result.Tested = resolve(result.Layer.Image)
	}
}

func newReceipt(spec *Spec, result *Result, redact redactor, files []ReceiptItem) *Receipt {
	clip := func(s string) string { return redact.clip(s, maxDetail) }
	receipt := &Receipt{
		Schema:  ReceiptSchema,
		Harness: ReceiptHarness{Name: "corral vmtest", Version: HarnessVersion, Commit: HarnessCommit},
		Source:  ReceiptSource{Repository: clip(os.Getenv("GITHUB_REPOSITORY")), Commit: clip(os.Getenv("GITHUB_SHA"))},
		Run: ReceiptRun{
			ID: result.RunID, CIRun: clip(os.Getenv("GITHUB_RUN_ID")), CIAttempt: clip(os.Getenv("GITHUB_RUN_ATTEMPT")),
			VM: clip(spec.Name), BootID: result.BootID, Started: result.Started, Finished: result.Finished,
		},
		Image: ReceiptImage{
			Requested: clip(spec.Bootc), Original: result.Original,
			TestedReference: clip(result.Layer.Image), Tested: result.Tested,
			TestedSource: result.ImageSource,
			Derived:      result.Layer.Derived, Modifications: modifications(spec, clip),
			Shipped: shippedClaim(spec, result),
		},
		Verdict:    ReceiptVerdict{Status: result.Status, ExitCode: result.ExitCode, Failure: clip(result.Failure)},
		Assertions: assertions(spec, result),
		Checkpoint: paintCheckpoint(spec, result),
		Files:      files,
		Cleanup:    result.Cleanup,
	}
	for i := range receipt.Assertions {
		receipt.Assertions[i].Detail = clip(receipt.Assertions[i].Detail)
	}
	receipt.Checkpoint.Detail = clip(receipt.Checkpoint.Detail)
	if result.Capture != nil {
		capture := *result.Capture
		capture.Detail = clip(capture.Detail)
		receipt.Capture = &capture
	}
	for i, note := range result.Notes {
		if i == maxWarnings {
			receipt.Warnings = append(receipt.Warnings, fmt.Sprintf("%d more warnings were dropped", len(result.Notes)-i))
			break
		}
		receipt.Warnings = append(receipt.Warnings, clip(note))
	}
	for _, identity := range []struct{ name, value string }{
		{"harness.version", receipt.Harness.Version},
		{"harness.commit", receipt.Harness.Commit},
		{"source.repository", receipt.Source.Repository},
		{"source.commit", receipt.Source.Commit},
		{"run.ciRun", receipt.Run.CIRun},
		{"run.ciAttempt", receipt.Run.CIAttempt},
		{"run.bootId", receipt.Run.BootID},
		{"image.original.id", receipt.Image.Original.ID},
		{"image.original.digest", receipt.Image.Original.Digest},
		{"image.tested.id", receipt.Image.Tested.ID},
		{"image.tested.digest", receipt.Image.Tested.Digest},
		{"image.testedSource", string(receipt.Image.TestedSource)},
	} {
		if identity.value == "" || identity.value == "unknown" {
			receipt.Missing = append(receipt.Missing, identity.name)
		}
	}
	if receipt.Image.Shipped.Qualified && len(receipt.Missing) > 0 {
		receipt.Image.Shipped = ShippedClaim{Reason: "required identity is missing: " + strings.Join(receipt.Missing, ", ")}
	}
	return receipt
}

// shippedClaim decides whether the run tested the image as published, from the
// image alone. newReceipt then disqualifies the claim if any identity is missing.
func shippedClaim(spec *Spec, result *Result) ShippedClaim {
	switch {
	case result.Layer.Derived || spec.needsLayer():
		return ShippedClaim{Reason: "a derived image was tested, not the published one"}
	case result.ImageSource == bootc.SourceLocal:
		return ShippedClaim{Reason: "the image came from local storage, not from a registry"}
	case result.Original.ID == "" || result.Original.Digest == "" || result.Tested != result.Original:
		return ShippedClaim{Reason: "the image's identity is missing or does not match"}
	case result.ImageSource != bootc.SourceRegistry:
		return ShippedClaim{Reason: "it is not known where the image came from"}
	}
	return ShippedClaim{Qualified: true, Reason: "the published image was installed with no derived layer"}
}

// modifications summarises what the run changed. Counts, not contents: scripts,
// files and kernel arguments are where recipes keep their credentials.
func modifications(spec *Spec, clip func(string) string) []string {
	out := []string{"install: the run's SSH key authorised for root", "install: kernel argument " + SerialKarg}
	count := func(n int, what string) {
		if n > 0 {
			out = append(out, fmt.Sprintf("%s: %d", what, n))
		}
	}
	count(len(spec.Kargs), "install: extra kernel arguments")
	if spec.Filesystem != "" {
		out = append(out, "install: root filesystem "+spec.Filesystem)
	}
	count(len(spec.Users), "layer: accounts")
	if spec.RootPassword != "" {
		out = append(out, "layer: root password set")
	}
	if len(spec.Packages) > 0 {
		out = append(out, "layer: packages "+clip(strings.Join(spec.Packages, " ")))
	}
	count(len(spec.ExtraRun), "layer: extra build commands")
	count(len(spec.Files), "layer: files")
	count(len(spec.imageScripts()), "layer: build scripts")
	count(len(spec.bootScripts()), "layer: post-boot scripts")
	return out
}

// assertions lists every assertion the spec made, including the ones the run
// never got to. An assertion nobody asked for says so and is not coverage.
func assertions(spec *Spec, result *Result) []Assertion {
	ready := Assertion{ID: "boot-ready", Required: true, Status: AssertionNotRun}
	switch {
	case result.Ready:
		ready.Status, ready.Detail = AssertionPassed, "by "+result.ReadyBy
	case result.ExitCode == ExitNotReady:
		ready.Status, ready.Detail = AssertionFailed, result.Failure
	}
	out := []Assertion{ready}

	if result.Hook != nil || len(spec.bootScripts()) > 0 {
		hook := Assertion{ID: "post-boot-hook", Required: true, Status: AssertionNotRun}
		switch {
		case result.Hook == nil:
		case !result.Hook.Ran:
			hook.Status, hook.Detail = AssertionFailed, "the hook never reported"
		case result.Hook.ExitCode != 0:
			hook.Status, hook.Detail = AssertionFailed, fmt.Sprintf("exit %d\n%s", result.Hook.ExitCode, result.Hook.Log)
		default:
			hook.Status = AssertionPassed
		}
		out = append(out, hook)
	}

	for i, command := range spec.Checks {
		check := Assertion{ID: fmt.Sprintf("check[%d]", i), Required: true, Status: AssertionNotRun, Detail: command}
		if i < len(result.Checks) {
			check.Status = AssertionPassed
			if got := result.Checks[i]; !got.Passed {
				check.Status = AssertionFailed
				check.Detail = fmt.Sprintf("%s\n%s\n%s", command, got.Error, got.Output)
			}
		}
		out = append(out, check)
	}
	return append(out, paintAssertion(spec, result))
}

func paintAssertion(spec *Spec, result *Result) Assertion {
	paint := Assertion{ID: "screen-painted", Required: spec.Screenshots.RequirePaint}
	switch {
	case !paint.Required && result.Capture != nil && result.Capture.Status == CaptureUnsupported:
		paint.Status, paint.Detail = AssertionUnsupported, result.Capture.Detail
	case !paint.Required:
		paint.Status = AssertionNotRequested
	case !result.Ready:
		paint.Status, paint.Detail = neverReadyPaint(result.Capture)
	default:
		paint.Status = AssertionPassed
		if err := paintFailure(result); err != nil {
			paint.Status, paint.Detail = AssertionFailed, err.Error()
		}
	}
	return paint
}

// neverReadyPaint is the required-paint outcome for a guest that never became
// ready, from the failure screen c, which is nil when the run ended before any
// capture. Such a frame can fail the assertion but never pass it.
func neverReadyPaint(c *Capture) (status, detail string) {
	switch {
	case c == nil:
		return AssertionNotRun, "the guest never became ready"
	case c.Status != CaptureOK:
		return AssertionFailed, fmt.Sprintf("required paint is unproven (%s): %s", c.Status, c.Detail)
	}
	return AssertionNotRun, "the guest never became ready; the failure screen is a diagnostic, not proof of paint"
}

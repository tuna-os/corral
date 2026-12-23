package vmtest

// The paint assertion in the vocabulary that tuna-os repositories share, so a
// reader of several harnesses does not need to know corral's own statuses.
//
// The vocabulary is the screen-checkpoint family of tuna-os/tunaOS, schema
// version 1, at commit fe6b38fd50384a8da2627b1aedea6afaee5c5a26:
// scripts/install-checkpoints.py and docs/INSTALL-PIPELINE-CHECKPOINTS.md.

// CheckpointContract is corral's name for that family. The family does not name
// itself.
const CheckpointContract = "tunaos.install-checkpoints"

// CheckpointSchemaVersion is the version of the shared contract, not of the
// receipt.
const CheckpointSchemaVersion = 1

// Shared outcomes. Only OutcomePassed is coverage.
const (
	OutcomePassed      = "passed"
	OutcomeFailed      = "failed"
	OutcomeBlocked     = "blocked"
	OutcomeNotRun      = "not-run"
	OutcomeUnsupported = "unsupported"
)

// Reasons. The ones that start with "corral." are not in the shared contract.
const (
	ReasonChecksHeld      = "checks-held"
	ReasonFrameMissing    = "frame-missing"
	ReasonFrameStale      = "frame-stale"
	ReasonFrameBlank      = "frame-blank"
	ReasonFrameUnreadable = "frame-unreadable"

	ReasonNotRequested         = "corral.not-requested"
	ReasonGuestNotReady        = "corral.guest-not-ready"
	ReasonFrameUnbound         = "corral.frame-unbound"
	ReasonCaptureUnsupported   = "corral.capture-unsupported"
	ReasonUnknownCaptureStatus = "corral.unknown-capture-status"
)

// Checkpoint is one record of the shared contract. It covers paint only: what
// the screen shows is for product adapters to assert.
type Checkpoint struct {
	Contract      string `json:"contract"`
	SchemaVersion int    `json:"schemaVersion"`
	ID            string `json:"id"`
	Required      bool   `json:"required"`
	Outcome       string `json:"outcome"`
	Reason        string `json:"reason"`
	Detail        string `json:"detail,omitempty"`
}

// paintCheckpoint restates paintAssertion, which alone decides whether the
// guest painted. The capture only tells one failure from another.
func paintCheckpoint(spec *Spec, result *Result) Checkpoint {
	paint := paintAssertion(spec, result)
	checkpoint := Checkpoint{
		Contract: CheckpointContract, SchemaVersion: CheckpointSchemaVersion,
		ID: paint.ID, Required: paint.Required, Detail: paint.Detail,
	}
	switch paint.Status {
	case AssertionPassed:
		checkpoint.Outcome, checkpoint.Reason = OutcomePassed, ReasonChecksHeld
	case AssertionUnsupported:
		checkpoint.Outcome, checkpoint.Reason = OutcomeUnsupported, ReasonCaptureUnsupported
	case AssertionNotRequested:
		checkpoint.Outcome, checkpoint.Reason = OutcomeNotRun, ReasonNotRequested
	case AssertionNotRun:
		checkpoint.Outcome, checkpoint.Reason = OutcomeNotRun, ReasonGuestNotReady
	default:
		checkpoint.Outcome, checkpoint.Reason = unprovenPaint(result)
	}
	return checkpoint
}

// unprovenPaint names why a required paint assertion failed. It has no way to
// say "passed".
func unprovenPaint(result *Result) (outcome, reason string) {
	c := result.Capture
	if c == nil {
		return OutcomeFailed, ReasonFrameMissing
	}
	// The failure screen of a guest that never became ready has its own label,
	// and is not stale for it.
	if result.Ready && !c.showsReadyGuest(result.RunID) {
		return OutcomeFailed, ReasonFrameStale
	}
	switch c.Status {
	case CaptureMissing, CaptureError:
		return OutcomeFailed, ReasonFrameMissing
	case CaptureBlank:
		return OutcomeFailed, ReasonFrameBlank
	case CaptureStale:
		return OutcomeFailed, ReasonFrameStale
	case CaptureEmpty, CaptureUnreadable:
		return OutcomeBlocked, ReasonFrameUnreadable
	case CaptureUnbound:
		return OutcomeBlocked, ReasonFrameUnbound
	case CaptureUnsupported:
		// Not OutcomeUnsupported: the shared contract does not enforce that one,
		// so a required checkpoint would be let through.
		return OutcomeBlocked, ReasonCaptureUnsupported
	}
	return OutcomeBlocked, ReasonUnknownCaptureStatus
}

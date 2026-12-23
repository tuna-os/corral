package vmtest

import (
	"errors"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/logging"
	"github.com/tuna-os/corral/pkg/qemu"
)

func TestPaintCheckpoint(t *testing.T) {
	const run = "this"
	ready := func(status CaptureStatus) *Capture { return &Capture{Label: labelReady, RunID: run, Status: status} }
	failure := func(status CaptureStatus) *Capture {
		return &Capture{Label: labelFailure, RunID: run, Status: status}
	}
	for _, tc := range []struct {
		name            string
		optional        bool
		neverReady      bool
		capture         *Capture
		outcome, reason string
	}{
		// Every capture status, required.
		{name: "captured", capture: ready(CaptureOK), outcome: "passed", reason: "checks-held"},
		{name: "blank", capture: ready(CaptureBlank), outcome: "failed", reason: "frame-blank"},
		{name: "missing", capture: ready(CaptureMissing), outcome: "failed", reason: "frame-missing"},
		{name: "capture error", capture: ready(CaptureError), outcome: "failed", reason: "frame-missing"},
		{name: "unreadable", capture: ready(CaptureUnreadable), outcome: "blocked", reason: "frame-unreadable"},
		{name: "empty", capture: ready(CaptureEmpty), outcome: "blocked", reason: "frame-unreadable"},
		{name: "stale", capture: ready(CaptureStale), outcome: "failed", reason: "frame-stale"},
		{name: "unsupported", capture: ready(CaptureUnsupported), outcome: "blocked", reason: "corral.capture-unsupported"},
		{name: "unbound", capture: ready(CaptureUnbound), outcome: "blocked", reason: "corral.frame-unbound"},

		{name: "no capture", outcome: "failed", reason: "frame-missing"},
		{name: "unknown status", capture: ready("new"), outcome: "blocked", reason: "corral.unknown-capture-status"},
		{name: "no status", capture: ready(""), outcome: "blocked", reason: "corral.unknown-capture-status"},
		{name: "wrong run", capture: &Capture{Label: labelReady, RunID: "other", Status: CaptureOK}, outcome: "failed", reason: "frame-stale"},
		{name: "wrong run, blank", capture: &Capture{Label: labelReady, RunID: "other", Status: CaptureBlank}, outcome: "failed", reason: "frame-stale"},
		{name: "wrong label", capture: failure(CaptureOK), outcome: "failed", reason: "frame-stale"},

		{name: "never ready, no capture", neverReady: true, outcome: "not-run", reason: "corral.guest-not-ready"},
		{name: "never ready, good frame", neverReady: true, capture: failure(CaptureOK), outcome: "not-run", reason: "corral.guest-not-ready"},
		{name: "never ready, blank", neverReady: true, capture: failure(CaptureBlank), outcome: "failed", reason: "frame-blank"},
		{name: "never ready, capture error", neverReady: true, capture: failure(CaptureError), outcome: "failed", reason: "frame-missing"},
		{name: "never ready, unreadable", neverReady: true, capture: failure(CaptureUnreadable), outcome: "blocked", reason: "frame-unreadable"},
		{name: "never ready, unknown status", neverReady: true, capture: failure("new"), outcome: "blocked", reason: "corral.unknown-capture-status"},

		{name: "optional, good frame", optional: true, capture: ready(CaptureOK), outcome: "not-run", reason: "corral.not-requested"},
		{name: "optional, blank", optional: true, capture: ready(CaptureBlank), outcome: "not-run", reason: "corral.not-requested"},
		{name: "optional, no capture", optional: true, outcome: "not-run", reason: "corral.not-requested"},
		{name: "optional, unsupported", optional: true, capture: ready(CaptureUnsupported), outcome: "unsupported", reason: "corral.capture-unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := &Spec{Screenshots: Screenshots{RequirePaint: !tc.optional}}
			result := &Result{RunID: run, Ready: !tc.neverReady, Capture: tc.capture}
			assertion := paintAssertion(spec, result)

			got := paintCheckpoint(spec, result)

			want := Checkpoint{Contract: "tunaos.install-checkpoints", SchemaVersion: 1, ID: "screen-painted",
				Required: !tc.optional, Outcome: tc.outcome, Reason: tc.reason, Detail: assertion.Detail}
			if got != want {
				t.Errorf("checkpoint = %+v, want %+v", got, want)
			}
			if (got.Outcome == "passed") != (assertion.Status == AssertionPassed) {
				t.Errorf("outcome %q disagrees with assertion %q", got.Outcome, assertion.Status)
			}
		})
	}
}

func TestPublish_Checkpoint(t *testing.T) {
	t.Run("a passing run", func(t *testing.T) {
		spec := publishSpec(t)
		spec.Screenshots.RequirePaint = true
		if _, err := publishHost(t).runner().Run(spec, nil); err != nil {
			t.Fatal(err)
		}
		want := Checkpoint{Contract: "tunaos.install-checkpoints", SchemaVersion: 1, ID: "screen-painted",
			Required: true, Outcome: "passed", Reason: "checks-held"}
		if got := readReceipt(t, spec).Checkpoint; got != want {
			t.Errorf("checkpoint = %+v, want %+v", got, want)
		}
	})
	t.Run("a capture error that holds a secret", func(t *testing.T) {
		spec, host := publishSpec(t), publishHost(t)
		spec.Screenshots.RequirePaint = true
		host.capture = func(string) (*qemu.Frame, error) {
			return nil, errors.New("no QMP socket, token=" + sentinelToken)
		}
		result, err := host.runner().Run(spec, nil)
		if err == nil || result.ExitCode != ExitBlank {
			t.Fatalf("exit %d, err %v; want exit %d", result.ExitCode, err, ExitBlank)
		}
		got := readReceipt(t, spec).Checkpoint
		if !got.Required || got.Outcome != "failed" || got.Reason != "frame-missing" {
			t.Errorf("checkpoint = %+v, want a required failed/frame-missing", got)
		}
		if !strings.Contains(got.Detail, "no QMP socket") || !strings.Contains(got.Detail, logging.Redacted) {
			t.Errorf("detail = %q, want the cause with the token redacted", got.Detail)
		}
		assertAbsent(t, spec.Publish, sentinelToken)
	})
}

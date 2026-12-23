package vmtest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tuna-os/corral/pkg/qemu"
)

// vmState points pkg/qemu at a throwaway VM home and creates one VM's
// directory, so the console and metadata readers have something to read.
func vmState(t *testing.T, name string) string {
	t.Helper()
	home := t.TempDir()
	qemu.SetStateDirs(home, t.TempDir())
	t.Cleanup(func() { qemu.SetStateDirs("", "") })
	dir := filepath.Join(home, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("creating the VM directory: %v", err)
	}
	return dir
}

func TestConsoleTail(t *testing.T) {
	dir := vmState(t, "gate")
	lines := []string{"one", "two", "three", "four", "five"}
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tail := consoleTail("gate", 2)
	if !strings.Contains(tail, "four") || !strings.Contains(tail, "five") {
		t.Errorf("the tail should be the last lines: %q", tail)
	}
	if strings.Contains(tail, "one") {
		t.Errorf("the tail should not include earlier lines: %q", tail)
	}
}

func TestConsoleTail_NoLog(t *testing.T) {
	vmState(t, "gate")
	// A VM whose unit predates console capture, or one that never started.
	if tail := consoleTail("gate", 5); !strings.Contains(tail, "no console log") {
		t.Errorf("tail = %q", tail)
	}
}

func TestConsoleTail_EmptyLog(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Silence is itself a diagnosis: the guest never reached the bootloader.
	if tail := consoleTail("gate", 5); !strings.Contains(tail, "said nothing") {
		t.Errorf("tail = %q", tail)
	}
}

func TestCopySerialLog(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("boot\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	artifacts := t.TempDir()
	path, err := copySerialLog("gate", artifacts)
	if err != nil {
		t.Fatalf("copySerialLog: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "boot\n" {
		t.Errorf("copied log = %q, %v", data, err)
	}
}

func TestHookOutcome_FromConsole(t *testing.T) {
	dir := vmState(t, "gate")
	spec := &Spec{Name: "gate"}
	spec.WithDefaults()

	for _, tc := range []struct {
		name     string
		log      string
		wantRan  bool
		wantCode int
	}{
		{name: "passed", log: "boot\n" + HookOKMarker + "\n" + ReadyMarker + "\n", wantRan: true},
		{name: "failed", log: HookFailMarker + " rc=7\n" + ReadyMarker + "\n", wantRan: true, wantCode: 7},
		{name: "failed without a code", log: HookFailMarker + "\n", wantRan: true, wantCode: 1},
		{name: "never reported", log: "just a boot\n"},
	} {
		if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(tc.log), 0o644); err != nil {
			t.Fatal(err)
		}
		// sshReachable false, so the console is the only source.
		hook := hookOutcome(spec, Keypair{}, false, nil)
		if hook.Ran != tc.wantRan {
			t.Errorf("%s: ran = %v, want %v", tc.name, hook.Ran, tc.wantRan)
		}
		if hook.ExitCode != tc.wantCode {
			t.Errorf("%s: exit = %d, want %d", tc.name, hook.ExitCode, tc.wantCode)
		}
		if tc.wantRan && hook.Source != "console" {
			t.Errorf("%s: source = %q, want console", tc.name, hook.Source)
		}
	}
}

func TestRunChecks(t *testing.T) {
	dir := vmState(t, "gate")
	// Exec needs a forwarded port, which comes from the VM's metadata.
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"),
		[]byte(`{"name":"gate","ssh_port":2242,"tailscale_ip":"127.0.0.1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	qemu.SetSSHRunner(func(bin string, args ...string) ([]byte, error) {
		command := args[len(args)-1]
		if strings.Contains(command, "fails") {
			return []byte("Unit not found"), errors.New("exit status 3")
		}
		return []byte("active"), nil
	})
	t.Cleanup(func() { qemu.SetSSHRunner(nil) })

	spec := &Spec{Name: "gate", Checks: []string{"systemctl is-active sshd", "systemctl is-active fails"}}
	spec.WithDefaults()
	results := runChecks(spec, Keypair{PrivatePath: "/tmp/key"}, nil)

	if len(results) != 2 {
		t.Fatalf("got %d results, want 2 — a failing check must not stop the rest", len(results))
	}
	if !results[0].Passed || results[0].Output != "active" {
		t.Errorf("first check = %+v", results[0])
	}
	if results[1].Passed {
		t.Error("the second check should have failed")
	}
	if !strings.Contains(results[1].Output, "Unit not found") {
		t.Errorf("a failing check should keep the guest's own output: %+v", results[1])
	}
}

func TestCollectDiagnostics(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"),
		[]byte(`{"name":"gate","ssh_port":2242,"tailscale_ip":"127.0.0.1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	qemu.SetSSHRunner(func(bin string, args ...string) ([]byte, error) {
		return []byte("collected: " + args[len(args)-1]), nil
	})
	t.Cleanup(func() { qemu.SetSSHRunner(nil) })

	artifacts := t.TempDir()
	spec := &Spec{Name: "gate"}
	spec.WithDefaults()
	collectDiagnostics(spec, Keypair{}, artifacts)

	for _, d := range diagnostics {
		path := filepath.Join(artifacts, "diagnostics", d.name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s was not collected: %v", d.name, err)
			continue
		}
		if !strings.Contains(string(data), "collected:") {
			t.Errorf("%s = %q", d.name, data)
		}
	}
}

func TestFrameRecorder_CaptureOff(t *testing.T) {
	vmState(t, "gate")
	spec := &Spec{Name: "gate", Screenshots: Screenshots{Interval: Duration(-1)}}
	recorder := newFrameRecorder(spec, t.TempDir())
	recorder.start()
	recorder.stop() // must not block when capture never started
	if frames := recorder.frames(); len(frames) != 0 {
		t.Errorf("expected no frames, got %d", len(frames))
	}
}

func TestFrameRecorder_SurvivesAMissingVM(t *testing.T) {
	// Before the VM starts there is no monitor socket. Capture has to keep
	// trying rather than give up or crash.
	vmState(t, "gate")
	spec := &Spec{Name: "gate", Screenshots: Screenshots{Interval: Duration(10 * time.Millisecond)}}
	recorder := newFrameRecorder(spec, t.TempDir())
	recorder.start()
	time.Sleep(50 * time.Millisecond)
	recorder.stop()
	if frames := recorder.frames(); len(frames) != 0 {
		t.Errorf("a VM with no monitor socket cannot produce frames, got %d", len(frames))
	}
	// Stopping twice is what the deferred stop in Run does.
	recorder.stop()
}

func TestAssembleVideo_Skipped(t *testing.T) {
	spec := &Spec{}
	if path, err := assembleVideo(spec, t.TempDir()); err != nil || path != "" {
		t.Errorf("no video requested should be a no-op: %q, %v", path, err)
	}

	fakeLookPath(t, nil)
	spec.Screenshots.Video = true
	if _, err := assembleVideo(spec, t.TempDir()); err == nil || !strings.Contains(err.Error(), "ffmpeg") {
		t.Errorf("a missing ffmpeg should say so: %v", err)
	}
}

func TestAssembleVideo_NoFrames(t *testing.T) {
	fakeLookPath(t, map[string]bool{"ffmpeg": true})
	spec := &Spec{Screenshots: Screenshots{Video: true}}
	if _, err := assembleVideo(spec, t.TempDir()); err == nil || !strings.Contains(err.Error(), "no frames") {
		t.Errorf("expected a no-frames error, got %v", err)
	}
}

func TestRun_RejectsABadSpecWithoutTouchingTheHost(t *testing.T) {
	fakeRunner(t)
	spec := &Spec{} // no image
	result, err := Run(spec, nil)
	if err == nil {
		t.Fatal("expected a spec error")
	}
	if ExitCodeOf(result) != ExitSpec {
		t.Errorf("exit code = %d, want %d", ExitCodeOf(result), ExitSpec)
	}
}

func TestWaitReady_MarkerGate(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("[   3.2] systemd: hello\n[   9.9] guest: ALL_GOOD now\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := &Spec{Name: "gate", ReadyMarker: "ALL_GOOD"}
	spec.WithDefaults()
	result := &Result{}
	if err := waitReady(spec, Keypair{}, result, func(string) {}); err != nil {
		t.Fatalf("waitReady: %v", err)
	}
	if result.ReadyBy != readyByMarker {
		t.Errorf("readyBy = %q, want %q", result.ReadyBy, readyByMarker)
	}
	// The whole line is kept, so the result shows what the guest said.
	if !strings.Contains(result.ReadyEvidence, "ALL_GOOD now") {
		t.Errorf("evidence = %q", result.ReadyEvidence)
	}
}

func TestWaitReady_MarkerTimeout(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("nothing useful\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := &Spec{Name: "gate", ReadyMarker: "NEVER", Timeout: Duration(10 * time.Millisecond)}
	spec.WithDefaults()
	spec.Timeout = Duration(10 * time.Millisecond)
	err := waitReady(spec, Keypair{}, &Result{}, func(string) {})
	if err == nil {
		t.Fatal("expected a timeout")
	}
	if !strings.Contains(err.Error(), "NEVER") {
		t.Errorf("the error should name what it waited for: %v", err)
	}
}

// The marker is matched against the whole console, not line by line, so one
// pattern can require two markers that a guest prints on separate lines and
// in either order. A gate that needs both a base and a desktop contract to
// pass relies on that.
func TestWaitReady_MarkerSpansTheWholeConsole(t *testing.T) {
	const both = `(?s)BASE_OK.*DESKTOP_OK|DESKTOP_OK.*BASE_OK`
	for _, tc := range []struct {
		name    string
		console string
		ready   bool
	}{
		{"base first", "BASE_OK\nnoise\nDESKTOP_OK\n", true},
		{"desktop first", "DESKTOP_OK\nnoise\nBASE_OK\n", true},
		{"only one", "DESKTOP_OK\nnoise\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := vmState(t, "gate")
			if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte(tc.console), 0o644); err != nil {
				t.Fatal(err)
			}
			spec := &Spec{Name: "gate", ReadyMarker: both}
			spec.WithDefaults()
			spec.Timeout = Duration(10 * time.Millisecond)
			err := waitReady(spec, Keypair{}, &Result{}, func(string) {})
			if tc.ready && err != nil {
				t.Errorf("waitReady: %v", err)
			}
			if !tc.ready && err == nil {
				t.Error("one marker of two should not count as ready")
			}
		})
	}
}

// A failure line on the console does not end the wait: the marker gate only
// knows what ready looks like, so a guest that reports its own failure is
// waited on until the timeout.
func TestWaitReady_MarkerGateWaitsOutAReportedFailure(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("Entering emergency mode\nCONTRACT_FAIL dbus\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := &Spec{Name: "gate", ReadyMarker: "CONTRACT_OK"}
	spec.WithDefaults()
	spec.Timeout = Duration(10 * time.Millisecond)
	err := waitReady(spec, Keypair{}, &Result{}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "did not appear") {
		t.Errorf("want the marker timeout, got %v", err)
	}
}

// The SSH gate is the default. When it times out, the error carries the tail
// of the console, because the console is the only witness to why.
func TestWaitReady_SSHTimeoutCarriesTheConsoleTail(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"name":"gate","ssh_port":2242}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("Kernel panic - not syncing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	qemu.SetSSHRunner(func(string, ...string) ([]byte, error) {
		return []byte("Connection refused"), errors.New("exit status 255")
	})
	t.Cleanup(func() { qemu.SetSSHRunner(nil) })

	spec := &Spec{Name: "gate"}
	spec.WithDefaults()
	spec.Timeout = Duration(time.Millisecond)
	result := &Result{}
	err := waitReady(spec, Keypair{PrivatePath: "/run/key"}, result, func(string) {})
	if err == nil {
		t.Fatal("expected an SSH timeout")
	}
	if !strings.Contains(err.Error(), "Kernel panic") {
		t.Errorf("the error should carry the console tail: %v", err)
	}
	if result.ReadyBy != "" {
		t.Errorf("readyBy = %q for a guest that never answered", result.ReadyBy)
	}
}

// A failure marker ends the wait the moment the console shows it, and is
// checked before the ready marker: a guest that printed both has failed.
func TestWaitReady_FailMarkerEndsTheWait(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "serial.log"),
		[]byte("DESKTOP_OK\nBASE_FAIL no system bus\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := &Spec{Name: "gate", ReadyMarker: "DESKTOP_OK", FailMarker: "BASE_FAIL|emergency mode"}
	spec.WithDefaults() // fifteen minutes: the test passes only if the wait ends early
	result := &Result{}
	err := waitReady(spec, Keypair{}, result, func(string) {})
	if err == nil {
		t.Fatal("a reported failure should fail the wait")
	}
	if !strings.Contains(err.Error(), "BASE_FAIL no system bus") {
		t.Errorf("the error should quote the failure line: %v", err)
	}
	if result.ReadyBy != "" {
		t.Errorf("readyBy = %q for a guest that reported a failure", result.ReadyBy)
	}
}

// With a failure marker that never appears, the ready marker decides exactly
// as it does on its own.
func TestWaitReady_FailMarkerAbsentLeavesTheReadyGate(t *testing.T) {
	pollInterval = time.Millisecond
	t.Cleanup(func() { pollInterval = 2 * time.Second })
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("boot\nDESKTOP_OK now\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := &Spec{Name: "gate", ReadyMarker: "DESKTOP_OK", FailMarker: "BASE_FAIL"}
	spec.WithDefaults()
	result := &Result{}
	if err := waitReady(spec, Keypair{}, result, func(string) {}); err != nil {
		t.Fatalf("waitReady: %v", err)
	}
	if result.ReadyBy != readyByMarker || !strings.Contains(result.ReadyEvidence, "DESKTOP_OK now") {
		t.Errorf("readyBy/evidence = %q/%q", result.ReadyBy, result.ReadyEvidence)
	}

	if err := os.WriteFile(filepath.Join(dir, "serial.log"), []byte("boot\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec.Timeout = Duration(10 * time.Millisecond)
	err := waitReady(spec, Keypair{}, &Result{}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "did not appear") {
		t.Errorf("want the marker timeout, got %v", err)
	}
}

// Without a ready marker, a failure marker still watches the console while
// the SSH probe decides readiness.
func TestWaitReady_FailMarkerWatchesAnSSHGate(t *testing.T) {
	pollInterval = time.Millisecond
	t.Cleanup(func() { pollInterval = 2 * time.Second })
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"name":"gate","ssh_port":2242}`), 0o644); err != nil {
		t.Fatal(err)
	}
	serial := filepath.Join(dir, "serial.log")
	if err := os.WriteFile(serial, []byte("booting\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	qemu.SetSSHRunner(func(string, ...string) ([]byte, error) {
		attempts++
		if attempts == 2 {
			if err := os.WriteFile(serial, []byte("booting\nYou are in emergency mode\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
		return []byte("Connection refused"), errors.New("exit status 255")
	})
	t.Cleanup(func() { qemu.SetSSHRunner(nil) })

	spec := &Spec{Name: "gate", FailMarker: "emergency mode"}
	spec.WithDefaults()
	err := waitReady(spec, Keypair{PrivatePath: "/run/key"}, &Result{}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "You are in emergency mode") {
		t.Errorf("want the failure marker, got %v", err)
	}

	// And a guest that answers is ready by SSH.
	if err := os.WriteFile(serial, []byte("booting\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	qemu.SetSSHRunner(func(string, ...string) ([]byte, error) { return nil, nil })
	result := &Result{}
	if err := waitReady(spec, Keypair{PrivatePath: "/run/key"}, result, func(string) {}); err != nil {
		t.Fatalf("waitReady: %v", err)
	}
	if result.ReadyBy != readyBySSH {
		t.Errorf("readyBy = %q, want %q", result.ReadyBy, readyBySSH)
	}
}

// With a failure marker the SSH probe is one attempt per round, and a client
// that hangs must not hold the run past its timeout.
func TestWaitReady_FailMarkerBoundsAHungSSH(t *testing.T) {
	dir := vmState(t, "gate")
	mustWrite(t, filepath.Join(dir, "metadata.json"), `{"name":"gate","ssh_port":2242}`)
	mustWrite(t, filepath.Join(dir, "serial.log"), "booting\n")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nexec sleep 8\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	spec := &Spec{Name: "gate", FailMarker: "emergency mode", Timeout: Duration(200 * time.Millisecond)}
	spec.WithDefaults()
	started := time.Now()
	err := waitReady(spec, Keypair{}, &Result{}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "not SSH-reachable within 200ms") {
		t.Errorf("err = %v, want the SSH timeout", err)
	}
	if took := time.Since(started); took > 4*time.Second {
		t.Errorf("a timeout of 200ms took %s", took)
	}
}

func TestOperatorKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := operatorKey(); got != "" {
		t.Errorf("a host with no key should give no key, got %q", got)
	}
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519.pub"), []byte("ssh-ed25519 AAAAoperator me@host\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := operatorKey(); got != "ssh-ed25519 AAAAoperator me@host" {
		t.Errorf("operatorKey = %q", got)
	}
}

// TestVerdict covers the precedence order verdict decides Run's outcome by,
// entirely off already-collected Result state — no VM, no SSH, no host.
func TestVerdict(t *testing.T) {
	blankFrame := &Capture{Label: labelReady, Status: CaptureBlank}
	paintedFrame := &Capture{Label: labelReady, Status: CaptureOK, StdDev: 1.0}

	for _, tc := range []struct {
		name          string
		spec          *Spec
		result        *Result
		sshReachable  bool
		wantExitCode  int
		wantStatus    string
		wantErrSubstr string
	}{
		{
			name:         "passes with nothing to report",
			spec:         &Spec{},
			result:       &Result{},
			sshReachable: true,
			wantExitCode: ExitOK,
			wantStatus:   "passed",
		},
		{
			name:          "a hook that never reported outranks a passing check",
			spec:          &Spec{Checks: []string{"true"}},
			result:        &Result{Hook: &HookResult{Ran: false}, Checks: []CheckResult{{Passed: true}}},
			sshReachable:  true,
			wantExitCode:  ExitHook,
			wantStatus:    "failed",
			wantErrSubstr: "never reported",
		},
		{
			name:          "a hook that ran and failed outranks a passing check",
			spec:          &Spec{Checks: []string{"true"}},
			result:        &Result{Hook: &HookResult{Ran: true, ExitCode: 3}, Checks: []CheckResult{{Passed: true}}},
			sshReachable:  true,
			wantExitCode:  ExitHook,
			wantStatus:    "failed",
			wantErrSubstr: "exit 3",
		},
		{
			name:          "a hook that ran and passed does not mask unreachable-SSH checks",
			spec:          &Spec{Checks: []string{"true"}},
			result:        &Result{Hook: &HookResult{Ran: true, ExitCode: 0}},
			sshReachable:  false,
			wantExitCode:  ExitCheck,
			wantStatus:    "failed",
			wantErrSubstr: "SSH never answered",
		},
		{
			name:         "unreachable SSH is not a failure when there are no checks to run",
			spec:         &Spec{},
			result:       &Result{},
			sshReachable: false,
			wantExitCode: ExitOK,
			wantStatus:   "passed",
		},
		{
			name:          "the first failing check wins, later checks notwithstanding",
			spec:          &Spec{Checks: []string{"a", "b", "c"}},
			result:        &Result{Checks: []CheckResult{{Command: "a", Passed: true}, {Command: "b", Passed: false}, {Command: "c", Passed: true}}},
			sshReachable:  true,
			wantExitCode:  ExitCheck,
			wantStatus:    "failed",
			wantErrSubstr: "check failed: b",
		},
		{
			name:         "a blank final frame fails only when RequirePaint asked for it",
			spec:         &Spec{Screenshots: Screenshots{RequirePaint: false}},
			result:       &Result{Capture: blankFrame},
			sshReachable: true,
			wantExitCode: ExitOK,
			wantStatus:   "passed",
		},
		{
			name:          "a blank final frame fails when RequirePaint is set",
			spec:          &Spec{Screenshots: Screenshots{RequirePaint: true}},
			result:        &Result{Capture: blankFrame},
			sshReachable:  true,
			wantExitCode:  ExitBlank,
			wantStatus:    "failed",
			wantErrSubstr: "never painted anything",
		},
		{
			name:         "a painted final frame passes even with RequirePaint set",
			spec:         &Spec{Screenshots: Screenshots{RequirePaint: true}},
			result:       &Result{Capture: paintedFrame},
			sshReachable: true,
			wantExitCode: ExitOK,
			wantStatus:   "passed",
		},
		{
			name:         "a passing check and a painted frame both clear",
			spec:         &Spec{Checks: []string{"a"}, Screenshots: Screenshots{RequirePaint: true}},
			result:       &Result{Checks: []CheckResult{{Command: "a", Passed: true}}, Capture: paintedFrame},
			sshReachable: true,
			wantExitCode: ExitOK,
			wantStatus:   "passed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := verdict(tc.spec, tc.result, tc.sshReachable)
			if tc.wantExitCode == ExitOK {
				if err != nil {
					t.Fatalf("verdict() = %v, want nil", err)
				}
			} else {
				if err == nil {
					t.Fatal("verdict() = nil, want an error")
				}
				if !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Errorf("verdict() error = %q, want it to contain %q", err.Error(), tc.wantErrSubstr)
				}
			}
			if tc.result.ExitCode != tc.wantExitCode {
				t.Errorf("result.ExitCode = %d, want %d", tc.result.ExitCode, tc.wantExitCode)
			}
			if tc.result.Status != tc.wantStatus {
				t.Errorf("result.Status = %q, want %q", tc.result.Status, tc.wantStatus)
			}
		})
	}
}

// TestRunner_CaptureFinal covers the wait for a guest that is ready before its
// compositor has painted. synctest makes the one-second retries instant.
func TestRunner_CaptureFinal(t *testing.T) {
	const blank, painted = false, true
	failed := errors.New("screendump failed")
	for _, tc := range []struct {
		name   string
		budget time.Duration
		// takes is how long each capture runs.
		takes time.Duration
		// shots are the captures in order (whether it painted, or an error); the
		// last one repeats.
		shots        []any
		wantAttempts int
		wantElapsed  time.Duration
		// wantShot is the capture, counted from 1, that ready.png and the
		// result must both hold. 0 is no frame.
		wantShot int
		wantExit int
		wantNote string
	}{
		{"painted at once", time.Minute, 0, []any{painted}, 1, 0, 1, ExitOK, ""},
		{"blank then painted", time.Minute, 0, []any{blank, blank, painted}, 3, 2 * time.Second, 3, ExitOK, ""},
		{"blank until the budget runs out", 2500 * time.Millisecond, 0, []any{blank}, 3, 2500 * time.Millisecond, 3, ExitBlank, "after 3 attempt(s)"},
		{"no capture starts at the deadline", 2 * time.Second, 0, []any{blank, blank, painted}, 2, 2 * time.Second, 2, ExitBlank, "after 2 attempt(s)"},
		{"a slow capture uses up the budget", 5 * time.Second, 2 * time.Second, []any{blank, blank, painted}, 2, 5 * time.Second, 2, ExitBlank, "after 2 attempt(s)"},
		{"no budget is a single shot", 0, 0, []any{blank, painted}, 1, 0, 1, ExitBlank, "after 1 attempt(s)"},
		{"an overspent budget is a single shot", -time.Second, 0, []any{blank, painted}, 1, 0, 1, ExitBlank, "after 1 attempt(s)"},
		{"a failed retry does not end the wait", time.Minute, 0, []any{blank, failed, painted}, 3, 2 * time.Second, 3, ExitOK, ""},
		{"failed retries keep the last good frame", 3 * time.Second, 0, []any{blank, failed}, 3, 3 * time.Second, 1, ExitBlank, "the last retry failed: screendump failed"},
		{"no frame at all is not retried", time.Minute, 0, []any{failed}, 1, 0, 0, ExitBlank, "capture-error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				artifacts := t.TempDir()
				ready := filepath.Join(artifacts, "ready.png")
				original := captureFrame
				defer func() { captureFrame = original }()
				calls := 0
				// Like qemu.Capture, this truncates its destination before it
				// can fail.
				captureFrame = func(name, path string) (qemu.Frame, error) {
					if name != "gate" {
						t.Errorf("captured %s", name)
					}
					time.Sleep(tc.takes)
					shot := tc.shots[min(calls, len(tc.shots)-1)]
					calls++
					err, isErr := shot.(error)
					if isErr {
						if err := os.WriteFile(path, nil, 0o644); err != nil {
							t.Error(err)
						}
						return qemu.Frame{}, err
					}
					writeFrame(t, path, shot.(bool))
					// A PNG reader ignores what follows the image, so this
					// tells the shots apart.
					data, err := os.ReadFile(path)
					if err != nil {
						t.Error(err)
					}
					if err := os.WriteFile(path, fmt.Appendf(data, "shot %d", calls), 0o644); err != nil {
						t.Error(err)
					}
					return qemu.AnalyzePNG(path)
				}

				spec := &Spec{Name: "gate", Screenshots: Screenshots{RequirePaint: true}}
				result := &Result{}
				started := time.Now()
				runner := &Runner{Evidence: hostEvidence{}, Clock: systemClock{}}
				runner.capture(spec, artifacts, labelReady, tc.budget, result, nil, func() string { return "boot" })

				if elapsed := time.Since(started); elapsed != tc.wantElapsed {
					t.Errorf("took %s, want %s", elapsed, tc.wantElapsed)
				}
				if at := result.Capture.CapturedAt.Sub(started); at != tc.wantElapsed {
					t.Errorf("capturedAt is %s into the wait, want %s", at, tc.wantElapsed)
				}
				if calls != tc.wantAttempts || result.FinalFrameAttempts != tc.wantAttempts {
					t.Errorf("captured %d times, recorded %d, want %d", calls, result.FinalFrameAttempts, tc.wantAttempts)
				}
				var wantFiles []string
				if tc.wantShot == 0 {
					if result.FinalFrame != nil {
						t.Errorf("frame = %+v, want none", result.FinalFrame)
					}
				} else {
					wantFiles = []string{"ready.png"}
					wantPaint := tc.shots[min(tc.wantShot, len(tc.shots))-1].(bool)
					if f := result.FinalFrame; f == nil || f.Path != ready || f.Blank() == wantPaint {
						t.Errorf("frame = %+v, want %s with painted = %t", f, ready, wantPaint)
					}
					data, err := os.ReadFile(ready)
					if err != nil || !strings.HasSuffix(string(data), fmt.Sprintf("shot %d", tc.wantShot)) {
						t.Errorf("ready.png is not shot %d (%v)", tc.wantShot, err)
					}
					if result.Capture.SHA256 != sha256Of(data) {
						t.Errorf("capture hash = %s, want that of ready.png", result.Capture.SHA256)
					}
				}
				entries, err := os.ReadDir(artifacts)
				if err != nil {
					t.Fatal(err)
				}
				var files []string
				for _, entry := range entries {
					files = append(files, entry.Name())
				}
				if !slices.Equal(files, wantFiles) {
					t.Errorf("artifacts = %v, want %v", files, wantFiles)
				}
				if notes := strings.Join(result.Notes, "\n"); !strings.Contains(notes, tc.wantNote) || (tc.wantNote == "" && notes != "") {
					t.Errorf("notes = %q, want %q", notes, tc.wantNote)
				}
				_ = verdict(spec, result, true)
				if result.ExitCode != tc.wantExit {
					t.Errorf("exit code = %d, want %d", result.ExitCode, tc.wantExit)
				}
			})
		})
	}
}

// TestRunner_CaptureReplacingCleanup pins what a failed capture says about the
// partial file: nothing when there is none, and an error when it stays behind.
func TestRunner_CaptureReplacingCleanup(t *testing.T) {
	failed := errors.New("screendump failed")
	for _, tc := range []struct {
		name string
		// leave is what the capture does to its destination before it fails.
		leave         func(path string) error
		wantRemoveErr bool
	}{
		{"nothing was written", func(string) error { return nil }, false},
		{"the partial file is removed", func(path string) error { return os.WriteFile(path, nil, 0o644) }, false},
		// A directory with something in it is a path os.Remove refuses, also
		// when the tests run as root.
		{"the partial file cannot be removed", func(path string) error {
			return os.MkdirAll(filepath.Join(path, "child"), 0o755)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := captureFrame
			defer func() { captureFrame = original }()
			captureFrame = func(_, path string) (qemu.Frame, error) {
				if err := tc.leave(path); err != nil {
					t.Error(err)
				}
				return qemu.Frame{}, failed
			}

			_, err := captureReplacing("gate", filepath.Join(t.TempDir(), "ready.png"))

			if !errors.Is(err, failed) {
				t.Errorf("error = %v, want it to wrap %v", err, failed)
			}
			var removeErr *os.PathError
			if got := errors.As(err, &removeErr); got != tc.wantRemoveErr {
				t.Errorf("error = %v, reports the cleanup: %t, want %t", err, got, tc.wantRemoveErr)
			}
		})
	}
}

// A guest that accepts the connection and then says nothing cannot hold the
// run: the client is stopped, and the boot stays unknown.
func TestGuestBootID_StopsAHungClient(t *testing.T) {
	dir := vmState(t, "gate")
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"name":"gate","ssh_port":2242}`), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n: > \"$0.ran\"\nexec sleep 8\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	original := bootIDTimeout
	t.Cleanup(func() { bootIDTimeout = original })
	bootIDTimeout = 200 * time.Millisecond

	started := time.Now()
	id := guestBootID(&Spec{Name: "gate", SSHUser: "root"}, Keypair{})
	took := time.Since(started)

	if id != "" {
		t.Errorf("boot ID = %q, want none from a client that never answered", id)
	}
	if took > 4*time.Second {
		t.Errorf("a read limited to 200ms took %s", took)
	}
	if _, err := os.Stat(filepath.Join(bin, "ssh.ran")); err != nil {
		t.Errorf("the hung client was never started: %v", err)
	}
}

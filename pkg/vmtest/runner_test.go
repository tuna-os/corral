package vmtest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tuna-os/corral/pkg/fleet"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/registry"
	"github.com/tuna-os/corral/pkg/types"
)

// fakeHost implements every Runner collaborator and records the calls that
// matter for sequencing and cleanup, so Runner.Run's invariants are tested
// with no VM, no bootc and no registry.
type fakeHost struct {
	calls    []string
	keyDir   string
	layerDir string

	preflightErr error
	keyErr       error
	layerErr     error
	derived      bool
	importErr    error
	startErr     error
	readyErr     error
	readyBy      string
	sshErr       error
	deleteErr    error
	hook         *HookResult
	checks       []CheckResult
	finalFrame   *qemu.Frame
	capture      func(path string) (qemu.Frame, error)

	framesStopped int
	now           time.Time
}

func (f *fakeHost) call(name string) { f.calls = append(f.calls, name) }

func (f *fakeHost) Preflight(*Spec) ([]string, error) {
	f.call("preflight")
	return []string{"a note"}, f.preflightErr
}
func (f *fakeHost) Keypair(dir string) (Keypair, error) {
	f.call("keypair")
	f.keyDir = dir
	return Keypair{PrivatePath: "/keys/id", PublicKey: "ssh-ed25519 AAAA"}, f.keyErr
}
func (f *fakeHost) Layer(spec *Spec, _, dir string, _ func(string)) (Layered, error) {
	f.call("layer")
	f.layerDir = dir
	return Layered{Image: spec.Bootc, Base: spec.Bootc, Derived: f.derived, ContextDir: dir}, f.layerErr
}
func (f *fakeHost) BuildAndImport(*Spec, Layered, Keypair, func(string)) error {
	f.call("import")
	return f.importErr
}
func (f *fakeHost) Start(string) error { f.call("start"); return f.startErr }
func (f *fakeHost) WaitReady(_ *Spec, _ Keypair, result *Result, _ func(string)) error {
	f.call("wait-ready")
	f.now = f.now.Add(42 * time.Second)
	if f.readyErr == nil {
		result.ReadyBy = f.readyBy
	}
	return f.readyErr
}
func (f *fakeHost) SSHEndpoint(string) (qemu.Endpoint, error) {
	return qemu.Endpoint{Host: "127.0.0.1", Port: 2222}, nil
}
func (f *fakeHost) WaitSSH(string, string, string, time.Duration) error {
	f.call("wait-ssh")
	return f.sshErr
}
func (f *fakeHost) Delete(string) error { f.call("delete"); return f.deleteErr }
func (f *fakeHost) Hook(*Spec, Keypair, bool, func(string)) *HookResult {
	f.call("hook")
	return f.hook
}
func (f *fakeHost) Checks(*Spec, Keypair, func(string)) []CheckResult {
	f.call("checks")
	return f.checks
}
func (f *fakeHost) Diagnostics(*Spec, Keypair, string) { f.call("diagnostics") }
func (f *fakeHost) StartFrames(*Spec, string) FrameSource {
	f.call("frames")
	return &fakeFrames{host: f}
}
func (f *fakeHost) CopySerialLog(string, string) (string, error) { return "", errors.New("no log") }
func (f *fakeHost) CaptureFrame(_, path string) (qemu.Frame, error) {
	f.call("capture-" + strings.TrimSuffix(filepath.Base(path), ".png"))
	if f.capture != nil {
		return f.capture(path)
	}
	if f.finalFrame == nil {
		return qemu.Frame{}, errors.New("no frame")
	}
	return *f.finalFrame, nil
}
func (f *fakeHost) AssembleVideo(*Spec, string) (string, error) { return "", nil }
func (f *fakeHost) Record(*Spec, io.Writer)                     { f.call("record") }
func (f *fakeHost) Now() time.Time                              { return f.now }
func (f *fakeHost) Sleep(d time.Duration)                       { f.now = f.now.Add(d) }

type fakeFrames struct {
	host    *fakeHost
	stopped bool
}

func (s *fakeFrames) stop() {
	if !s.stopped {
		s.stopped = true
		s.host.framesStopped++
	}
}
func (s *fakeFrames) frames() []qemu.Frame { return nil }

func (f *fakeHost) runner() *Runner {
	return &Runner{Image: f, VM: f, Probes: f, Evidence: f, Registry: f, Clock: f}
}

func TestRunner_Run(t *testing.T) {
	painted := &qemu.Frame{StdDev: 1}
	for _, tc := range []struct {
		name    string
		host    fakeHost
		keep    bool
		checks  []string
		want    int
		errText string
		// called and notCalled are call names that must, or must not, appear.
		called    []string
		notCalled []string
		// framesStopped is how often the frame capture must have been stopped
		// (0 when it never started).
		framesStopped int
	}{
		{
			name:      "host preflight failure touches nothing else",
			host:      fakeHost{preflightErr: errors.New("no qemu")},
			want:      ExitHost,
			errText:   "no qemu",
			notCalled: []string{"keypair", "layer", "import", "start", "delete"},
		},
		{
			name:      "key failure is a host failure",
			host:      fakeHost{keyErr: errors.New("no ssh-keygen")},
			want:      ExitHost,
			notCalled: []string{"layer", "import", "start"},
		},
		{
			name:      "layer failure stops before a disk is built",
			host:      fakeHost{layerErr: errors.New("podman build")},
			want:      ExitLayer,
			notCalled: []string{"import", "record", "start", "delete"},
		},
		{
			name:      "build failure is ExitBuild and records nothing",
			host:      fakeHost{importErr: errors.New("bootc install failed")},
			want:      ExitBuild,
			notCalled: []string{"record", "frames", "start"},
		},
		{
			name:      "an import that cannot create the VM is ExitStart",
			host:      fakeHost{importErr: fmt.Errorf("creating the VM: %w", errors.New("disk full"))},
			want:      ExitStart,
			notCalled: []string{"record", "start"},
		},
		{
			name:          "start failure keeps the VM for inspection and stops capture",
			host:          fakeHost{startErr: errors.New("qemu died")},
			want:          ExitStart,
			errText:       "starting the VM",
			called:        []string{"record", "frames", "start"},
			notCalled:     []string{"wait-ready", "delete"},
			framesStopped: 1,
		},
		{
			name:          "not ready captures a failure frame and keeps the VM",
			host:          fakeHost{readyErr: errors.New("timed out")},
			want:          ExitNotReady,
			called:        []string{"capture-failure"},
			notCalled:     []string{"capture-ready", "checks", "delete"},
			framesStopped: 1,
		},
		{
			name:          "a passing run deletes the VM",
			host:          fakeHost{readyBy: readyBySSH, checks: []CheckResult{{Command: "true", Passed: true}}, finalFrame: painted},
			checks:        []string{"true"},
			want:          ExitOK,
			called:        []string{"capture-ready", "diagnostics", "checks", "delete"},
			notCalled:     []string{"wait-ssh", "hook"},
			framesStopped: 1,
		},
		{
			name:          "keep leaves a passing VM behind",
			host:          fakeHost{readyBy: readyBySSH},
			keep:          true,
			want:          ExitOK,
			notCalled:     []string{"delete"},
			framesStopped: 1,
		},
		{
			name:          "a failing check still deletes the VM",
			host:          fakeHost{readyBy: readyBySSH, checks: []CheckResult{{Command: "false"}}},
			checks:        []string{"false"},
			want:          ExitCheck,
			errText:       "check failed: false",
			called:        []string{"delete"},
			framesStopped: 1,
		},
		{
			name:          "a delete failure does not change a passing verdict",
			host:          fakeHost{readyBy: readyBySSH, deleteErr: errors.New("busy")},
			want:          ExitOK,
			called:        []string{"delete"},
			framesStopped: 1,
		},
		{
			name:          "marker-ready guest with no SSH skips probes and fails the checks",
			host:          fakeHost{readyBy: readyByMarker, sshErr: errors.New("refused")},
			checks:        []string{"true"},
			want:          ExitCheck,
			errText:       "SSH never answered",
			called:        []string{"wait-ssh", "delete"},
			notCalled:     []string{"diagnostics", "checks"},
			framesStopped: 1,
		},
		{
			name:          "a derived image's failing hook is ExitHook",
			host:          fakeHost{readyBy: readyBySSH, derived: true, hook: &HookResult{Ran: true, ExitCode: 2}},
			want:          ExitHook,
			called:        []string{"hook", "delete"},
			framesStopped: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := tc.host
			host.now = time.Unix(1_000_000, 0)
			spec := &Spec{Name: "vt", Bootc: "quay.io/x/y:latest", Artifacts: t.TempDir(), Keep: tc.keep, Checks: tc.checks}

			result, err := host.runner().Run(spec, nil)

			if got := ExitCodeOf(result); got != tc.want {
				t.Errorf("exit code = %d, want %d (err %v, calls %v)", got, tc.want, err, host.calls)
			}
			if (err == nil) != (tc.want == ExitOK) {
				t.Errorf("err = %v, want failure %v", err, tc.want != ExitOK)
			}
			if tc.errText != "" && (err == nil || !strings.Contains(err.Error(), tc.errText)) {
				t.Errorf("err = %v, want it to mention %q", err, tc.errText)
			}
			for _, c := range tc.called {
				if !slices.Contains(host.calls, c) {
					t.Errorf("%s was not called; calls %v", c, host.calls)
				}
			}
			for _, c := range tc.notCalled {
				if slices.Contains(host.calls, c) {
					t.Errorf("%s was called; calls %v", c, host.calls)
				}
			}
			if host.framesStopped != tc.framesStopped {
				t.Errorf("frame capture stopped %d times, want %d", host.framesStopped, tc.framesStopped)
			}
			// The result file is written on every path.
			if _, statErr := os.Stat(filepath.Join(spec.Artifacts, ResultFile)); statErr != nil {
				t.Errorf("no result file: %v", statErr)
			}
			data, readErr := os.ReadFile(filepath.Join(spec.Artifacts, ResultFile))
			if readErr != nil {
				t.Errorf("reading result file: %v", readErr)
			} else if strings.Contains(string(data), `"contextDir"`) {
				t.Errorf("result file exposes the private layer context")
			}
			if host.keyDir != "" {
				rel, relErr := filepath.Rel(spec.Artifacts, host.keyDir)
				if relErr != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
					t.Errorf("SSH key directory %q is inside artifacts %q", host.keyDir, spec.Artifacts)
				}
				if tc.keep {
					if _, statErr := os.Stat(host.keyDir); statErr != nil {
						t.Errorf("kept SSH key directory %q: %v", host.keyDir, statErr)
					}
					t.Cleanup(func() { _ = os.RemoveAll(host.keyDir) })
				} else if _, statErr := os.Stat(host.keyDir); !os.IsNotExist(statErr) {
					t.Errorf("temporary SSH key directory %q still exists: %v", host.keyDir, statErr)
				}
			}
			if host.layerDir != "" {
				rel, relErr := filepath.Rel(spec.Artifacts, host.layerDir)
				if relErr != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
					t.Errorf("layer context %q is inside artifacts %q", host.layerDir, spec.Artifacts)
				}
				if _, statErr := os.Stat(host.layerDir); !os.IsNotExist(statErr) {
					t.Errorf("temporary layer context %q still exists: %v", host.layerDir, statErr)
				}
			}
		})
	}
}

func TestRunner_ReadyFrame(t *testing.T) {
	for _, tc := range []struct {
		name     string
		budget   time.Duration
		frames   []float64
		wantAt   []time.Duration
		wantLast int
		wantExit int
	}{
		{"painted on the first attempt", 3 * time.Second, []float64{1}, []time.Duration{0}, 0, ExitOK},
		{"blank then painted", 3 * time.Second, []float64{0, 1}, []time.Duration{0, time.Second}, 1, ExitOK},
		{"blank at the deadline", 2500 * time.Millisecond, []float64{0, .01, .01, .02},
			[]time.Duration{0, time.Second, 2 * time.Second, 2500 * time.Millisecond}, 3, ExitBlank},
		{"ready with no budget left", 0, []float64{0}, []time.Duration{0}, 0, ExitBlank},
		{"failed retry preserves the last frame", time.Second, []float64{0, -1},
			[]time.Duration{0, time.Second}, 0, ExitBlank},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Unix(0, 0)
			ready := start.Add(42 * time.Second) // fakeHost.WaitReady advances the clock.
			host := &fakeHost{readyBy: readyBySSH, now: start}
			spec := &Spec{
				Name:        "vt",
				Bootc:       "img",
				Artifacts:   t.TempDir(),
				Timeout:     Duration(ready.Sub(start) + tc.budget),
				Screenshots: Screenshots{RequirePaint: true},
			}
			var capturedAt []time.Duration
			host.capture = func(path string) (qemu.Frame, error) {
				i := len(capturedAt)
				capturedAt = append(capturedAt, host.now.Sub(ready))
				if i >= len(tc.frames) {
					t.Fatalf("unexpected capture at %v", host.now.Sub(ready))
				}
				if err := os.WriteFile(path, fmt.Appendf(nil, "frame %d", i), 0o644); err != nil {
					return qemu.Frame{}, err
				}
				if tc.frames[i] < 0 {
					return qemu.Frame{}, errors.New("partial capture")
				}
				return qemu.Frame{Path: path, StdDev: tc.frames[i]}, nil
			}

			result, err := host.runner().Run(spec, nil)
			if got := ExitCodeOf(result); got != tc.wantExit || (err == nil) != (tc.wantExit == ExitOK) {
				t.Fatalf("exit = %d, err = %v; want exit %d", got, err, tc.wantExit)
			}
			if !slices.Equal(capturedAt, tc.wantAt) {
				t.Errorf("capture times after readiness = %v, want %v", capturedAt, tc.wantAt)
			}
			if note := fmt.Sprintf("ready screenshot capture attempts: %d", len(tc.wantAt)); !slices.Contains(result.Notes, note) {
				t.Errorf("notes = %v, want %q", result.Notes, note)
			}
			path := filepath.Join(spec.Artifacts, "ready.png")
			wantFrame := qemu.Frame{Path: path, StdDev: tc.frames[tc.wantLast]}
			if result.FinalFrame == nil || *result.FinalFrame != wantFrame {
				t.Errorf("final frame = %+v, want %+v", result.FinalFrame, wantFrame)
			}
			data, err := os.ReadFile(path)
			if want := fmt.Sprintf("frame %d", tc.wantLast); err != nil || string(data) != want {
				t.Errorf("ready.png = %q, err = %v; want %q", data, err, want)
			}
		})
	}
}

// TestRunner_Order pins the lifecycle sequence of a passing run: the image is
// prepared and recorded before capture starts, capture starts before the VM,
// and the VM is deleted last.
func TestRunner_Order(t *testing.T) {
	host := &fakeHost{readyBy: readyBySSH, derived: true, hook: &HookResult{Ran: true}, now: time.Unix(0, 0)}
	spec := &Spec{Name: "vt", Bootc: "img", Artifacts: t.TempDir(), Checks: []string{"true"}}
	host.checks = []CheckResult{{Command: "true", Passed: true}}

	result, err := host.runner().Run(spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"preflight", "keypair", "layer", "import", "record", "frames", "start", "wait-ready",
		"capture-ready", "hook", "diagnostics", "checks", "delete"}
	if !slices.Equal(host.calls, want) {
		t.Errorf("calls = %v\nwant    %v", host.calls, want)
	}
	if result.BootSeconds != 42 {
		t.Errorf("BootSeconds = %v, want 42 from the injected clock", result.BootSeconds)
	}
	if result.SSH.Port != 2222 || !strings.Contains(result.SSH.Command, "-p 2222") {
		t.Errorf("SSH endpoint not recorded: %+v", result.SSH)
	}
}

func TestRecordInRegistryStoresLocalCredentialsWithoutOverwritingAnotherTarget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("KUBECONFIG", "")
	t.Setenv("CORRAL_KUBE_CONTEXT", "")
	t.Setenv("CORRAL_INCUS_REMOTE", "")
	t.Setenv("CORRAL_LIBVIRT_URI", "")
	t.Setenv("CORRAL_BACKEND", "qemu")
	store, err := registry.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := qemu.RecordCreating("vmtest", types.CreateOpts{}); err != nil {
		t.Fatal(err)
	}
	foreign := types.InstanceRef{Backend: "kubevirt", Context: "cluster", Namespace: "team", Name: "vmtest"}
	if err := store.SetRef(foreign, types.RegistryEntry{Password: "preserved"}); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	recordInRegistry(&Spec{Name: "vmtest", RootPassword: "local-test-secret"}, &output)
	if output.Len() != 0 {
		t.Fatalf("recording credentials failed: %s", output.String())
	}
	result := fleet.List(context.Background())
	if len(result.Errors) != 0 {
		t.Fatalf("actual local fleet lookup failed: %+v", result.Errors)
	}
	inventory := result.VMs
	if len(inventory) != 1 || inventory[0].Name != "vmtest" {
		t.Fatalf("expected the actual recorded local inventory, got %+v", inventory)
	}
	vm := inventory[0]
	ref := types.InstanceRef{Backend: vm.Backend, Context: vm.Context, Namespace: vm.Namespace, Name: vm.Name, Peer: vm.Peer}
	if entry, ok := store.GetRef(ref); !ok || entry.Password != "local-test-secret" {
		t.Fatalf("actual local writer did not persist scoped credentials: %+v (found %v)", entry, ok)
	}
	if entry, ok := store.GetRef(foreign); !ok || entry.Password != "preserved" {
		t.Fatalf("local writer overwrote another target's credentials: %+v (found %v)", entry, ok)
	}
	if err := store.RemoveRef(ref); err != nil {
		t.Fatal(err)
	}
	if entry, ok := store.GetRef(ref); ok {
		t.Fatalf("inventory-based retirement retained local credentials: %+v", entry)
	}
	if entry, ok := store.GetRef(foreign); !ok || entry.Password != "preserved" {
		t.Fatalf("inventory-based retirement removed another target: %+v (found %v)", entry, ok)
	}
}

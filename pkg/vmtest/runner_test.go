package vmtest

import (
	"cmp"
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

	"github.com/tuna-os/corral/pkg/bootc"
	"github.com/tuna-os/corral/pkg/fleet"
	"github.com/tuna-os/corral/pkg/image/build"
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
	// capture stands in for the screen: it is given the path to write.
	capture func(path string) (*qemu.Frame, error)
	// bootIDs are answered in order, and the last one repeats.
	bootIDs    []string
	identities map[string]build.Identity
	// layerImage is the derived image's tag; empty reuses the base's.
	layerImage  string
	imageSource bootc.ImageSource
	// diagnose writes what the guest's diagnostics would.
	diagnose func(artifacts string)

	framesStopped int
	now           time.Time
	// captureBudget is how long the last CaptureFinal was allowed to retry.
	captureBudget time.Duration
	// sshWaits are the timeouts WaitSSH was given.
	sshWaits []time.Duration
	// bootTime is how long WaitReady takes; 0 means 42 seconds.
	bootTime time.Duration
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
	image := spec.Bootc
	if f.layerImage != "" {
		image = f.layerImage
	}
	return Layered{Image: image, Base: spec.Bootc, Derived: f.derived, ContextDir: dir}, f.layerErr
}
func (f *fakeHost) BuildAndImport(*Spec, Layered, Keypair, func(string)) (bootc.ImageSource, error) {
	f.call("import")
	return f.imageSource, f.importErr
}
func (f *fakeHost) Start(string) error { f.call("start"); return f.startErr }
func (f *fakeHost) WaitReady(_ *Spec, _ Keypair, result *Result, _ func(string)) error {
	f.call("wait-ready")
	f.now = f.now.Add(cmp.Or(f.bootTime, 42*time.Second))
	if f.readyErr == nil {
		result.ReadyBy = f.readyBy
	}
	return f.readyErr
}
func (f *fakeHost) SSHEndpoint(string) (qemu.Endpoint, error) {
	return qemu.Endpoint{Host: "127.0.0.1", Port: 2222}, nil
}
func (f *fakeHost) WaitSSH(_, _, _ string, timeout time.Duration) error {
	f.call("wait-ssh")
	f.sshWaits = append(f.sshWaits, timeout)
	if f.sshErr != nil {
		f.now = f.now.Add(timeout)
	}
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
func (f *fakeHost) Diagnostics(_ *Spec, _ Keypair, artifacts string) {
	f.call("diagnostics")
	if f.diagnose != nil {
		f.diagnose(artifacts)
	}
}
func (f *fakeHost) StartFrames(*Spec, string) FrameSource {
	f.call("frames")
	return &fakeFrames{host: f}
}
func (f *fakeHost) CopySerialLog(string, string) (string, error) { return "", errors.New("no log") }
func (f *fakeHost) CaptureFinal(_ *Spec, artifacts, label string, budget time.Duration, _ *Result, _ func(string)) (*qemu.Frame, error) {
	f.call("capture-" + label)
	f.captureBudget = budget
	if f.capture != nil {
		return f.capture(filepath.Join(artifacts, label+".png"))
	}
	return f.finalFrame, nil
}
func (f *fakeHost) BootID(*Spec, Keypair) string {
	if len(f.bootIDs) == 0 {
		return ""
	}
	id := f.bootIDs[0]
	if len(f.bootIDs) > 1 {
		f.bootIDs = f.bootIDs[1:]
	}
	return id
}
func (f *fakeHost) Identity(_ *Spec, image string) (build.Identity, error) {
	if id, ok := f.identities[image]; ok {
		return id, nil
	}
	return build.Identity{}, errors.New("no such image: " + image)
}
func (f *fakeHost) AssembleVideo(*Spec, string) (string, error) { return "", nil }
func (f *fakeHost) Record(*Spec, io.Writer)                     { f.call("record") }
func (f *fakeHost) Now() time.Time                              { return f.now }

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

// TestRunner_CaptureBudget pins which capture may retry: ready.png gets what
// the boot left of the timeout, and failure.png is a single shot.
func TestRunner_CaptureBudget(t *testing.T) {
	for _, tc := range []struct {
		name     string
		readyErr error
		want     time.Duration
	}{
		{name: "ready", want: 18 * time.Second}, // the fake boot takes 42s
		{name: "failure", readyErr: errors.New("timed out"), want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeHost{readyBy: readyBySSH, readyErr: tc.readyErr, now: time.Unix(0, 0), captureBudget: -1}
			spec := &Spec{Name: "vt", Bootc: "img", Artifacts: t.TempDir(), Timeout: Duration(time.Minute)}
			_, _ = host.runner().Run(spec, nil)
			if !slices.Contains(host.calls, "capture-"+tc.name) {
				t.Fatalf("no %s capture; calls %v", tc.name, host.calls)
			}
			if host.captureBudget != tc.want {
				t.Errorf("capture budget = %s, want %s", host.captureBudget, tc.want)
			}
		})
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

// Only an operation that needs SSH is worth trying it, and the wait is part of
// --timeout. Even one attempt can take many seconds, so there is none when
// nothing needs SSH or when no time is left. A want of 0 is no attempt.
func TestRunner_MarkerReadySSHWait(t *testing.T) {
	const timeout = 5 * time.Minute
	for _, tc := range []struct {
		name     string
		alter    func(*Spec, *fakeHost)
		bootTime time.Duration
		want     time.Duration
	}{
		{name: "nothing needs SSH", want: 0},
		{name: "a check", want: time.Minute, alter: func(s *Spec, _ *fakeHost) { s.Checks = []string{"true"} }},
		{name: "a guest assertion", want: time.Minute, alter: func(s *Spec, _ *fakeHost) { s.GuestAssertions = &GuestAssertions{ID: "test"} }},
		{name: "required paint", want: time.Minute, alter: func(s *Spec, _ *fakeHost) { s.Screenshots.RequirePaint = true }},
		{name: "a derived image", want: time.Minute, alter: func(_ *Spec, h *fakeHost) { h.derived = true }},
		{name: "less than a minute left", bootTime: timeout - 10*time.Second, want: 10 * time.Second,
			alter: func(s *Spec, _ *fakeHost) { s.Checks = []string{"true"} }},
		{name: "no time left", bootTime: timeout + time.Second, want: 0,
			alter: func(s *Spec, _ *fakeHost) { s.Checks = []string{"true"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := &fakeHost{readyBy: readyByMarker, sshErr: errors.New("refused"), now: time.Unix(1_000_000, 0), bootTime: tc.bootTime}
			spec := &Spec{Name: "vt", Bootc: "img", Artifacts: t.TempDir(), Timeout: Duration(timeout)}
			if tc.alter != nil {
				tc.alter(spec, host)
			}

			result, err := host.runner().Run(spec, nil)

			var want []time.Duration
			if tc.want > 0 {
				want = []time.Duration{tc.want}
			}
			if !slices.Equal(host.sshWaits, want) {
				t.Errorf("SSH waits = %v, want %v", host.sshWaits, want)
			}
			// What the boot and the SSH wait used is not there for the paint.
			if want := timeout - cmp.Or(tc.bootTime, 42*time.Second) - tc.want; host.captureBudget != want {
				t.Errorf("paint budget = %v, want %v", host.captureBudget, want)
			}
			if tc.alter == nil && (err != nil || result.ExitCode != ExitOK) {
				t.Errorf("a marker-only run with no sshd: exit %d, err %v", result.ExitCode, err)
			}
		})
	}
}

// A run that never tried SSH says so, instead of leaving the reader to guess
// why there is no boot ID and there are no diagnostics.
func TestRunner_MarkerOnlyNeverTouchesSSH(t *testing.T) {
	host := &fakeHost{readyBy: readyByMarker, bootIDs: []string{"11111111-1111-1111-1111-111111111111"}}
	result, err := host.runner().Run(&Spec{Name: "vt", Bootc: "img", Artifacts: t.TempDir()}, nil)
	if err != nil || result.BootID != "" || slices.Contains(host.calls, "wait-ssh") || slices.Contains(host.calls, "diagnostics") {
		t.Errorf("err %v, boot %q, calls %v", err, result.BootID, host.calls)
	}
	if !strings.Contains(strings.Join(result.Notes, "\n"), "SSH was not tried") {
		t.Errorf("notes = %q", result.Notes)
	}
}

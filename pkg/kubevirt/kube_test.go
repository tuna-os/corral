package kubevirt

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

// scopeProbeRunner is a recording runner whose first context-bound call
// blocks. It lets a test hold a Kube operation open while another goroutine
// calls the package-level helper, which is exactly the window in which the
// old WithContext global swap leaked the scoped cluster.
type scopeProbeRunner struct {
	next    shell.Runner
	mu      sync.Mutex
	calls   [][]string
	blocked atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func newScopeProbeRunner() *scopeProbeRunner {
	return &scopeProbeRunner{
		next:    shell.NewFake(),
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (r *scopeProbeRunner) Run(name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	r.calls = append(r.calls, append([]string{name}, args...))
	r.mu.Unlock()
	if hasContextArg(args) && r.blocked.CompareAndSwap(false, true) {
		close(r.entered)
		<-r.release
	}
	return []byte(`{"items":[]}`), nil
}

func (r *scopeProbeRunner) RunStdin(stdin, name string, args ...string) ([]byte, error) {
	return r.Run(name, args...)
}

func (r *scopeProbeRunner) LookPath(name string) (string, error) { return r.next.LookPath(name) }

func (r *scopeProbeRunner) contextCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, call := range r.calls {
		if hasContextArg(call[1:]) {
			n++
		}
	}
	return n
}

func hasContextArg(args []string) bool {
	for _, a := range args {
		if a == "--context" || len(a) > len("--context=") && a[:len("--context=")] == "--context=" {
			return true
		}
	}
	return false
}

// TestKubeInContextDoesNotRetargetPackageHelpers fails against the old
// WithContext implementation: while a scoped operation is in flight, every
// package-level helper ran against the scoped cluster. A Kube value must
// instead leave the default helpers on the default cluster.
func TestKubeInContextDoesNotRetargetPackageHelpers(t *testing.T) {
	probe := newScopeProbeRunner()
	SetPackageRunner(probe)
	SetApplyRunner(probe)
	t.Cleanup(func() {
		SetPackageRunner(shell.DefaultKubectl)
		SetApplyRunner(shell.DefaultKubectl)
	})

	k := InContext("other")
	errCh := make(chan error, 1)
	go func() {
		_, err := k.ListDataVolumes()
		errCh <- err
	}()

	<-probe.entered // the context-bound operation is holding the old scope open

	if _, err := ListDataVolumes(); err != nil {
		t.Fatalf("default ListDataVolumes: %v", err)
	}
	close(probe.release)
	if err := <-errCh; err != nil {
		t.Fatalf("scoped ListDataVolumes: %v", err)
	}

	if got := probe.contextCalls(); got != 1 {
		t.Fatalf("context-bound calls = %d, want 1 (only the Kube operation); calls: %v", got, probe.calls)
	}
}

// TestCreateVMInContextDoesNotRetargetPackageHelpers drives the pre-existing
// create entry point. It compiles against the old API too, and fails there:
// the old WithContext swapped the package runners for the whole create, so
// the concurrent default-context list was sent to the other cluster.
func TestCreateVMInContextDoesNotRetargetPackageHelpers(t *testing.T) {
	probe := newScopeProbeRunner()
	SetPackageRunner(probe)
	SetApplyRunner(probe)
	t.Cleanup(func() {
		SetPackageRunner(shell.DefaultKubectl)
		SetApplyRunner(shell.DefaultKubectl)
	})

	done := make(chan error, 1)
	go func() {
		_, err := CreateVMInContext(types.CreateOpts{
			Name:          "scoped",
			Namespace:     "tailvm",
			ContainerDisk: "quay.io/containerdisks/fedora:42",
		}, "other")
		done <- err
	}()

	<-probe.entered // the scoped create is inside the old global swap

	if _, err := ListDataVolumes(); err != nil {
		t.Fatalf("default ListDataVolumes: %v", err)
	}
	close(probe.release)
	if err := <-done; err != nil {
		t.Fatalf("CreateVMInContext: %v", err)
	}

	// Every scoped call carries --context=other. The default helper must have
	// contributed exactly one unscoped call to the recording.
	probe.mu.Lock()
	defer probe.mu.Unlock()
	unscoped := 0
	for _, call := range probe.calls {
		if !hasContextArg(call[1:]) {
			unscoped++
		}
	}
	if unscoped != 1 {
		t.Fatalf("unscoped calls = %d, want only the concurrent default helper; calls: %v", unscoped, probe.calls)
	}
}

// TestWithContextPassesBoundKubeWithoutGlobalSwap covers the retained
// convenience wrapper: it must give fn the scoped Kube and leave concurrent
// package-level helpers on the default context.
func TestWithContextPassesBoundKubeWithoutGlobalSwap(t *testing.T) {
	probe := newScopeProbeRunner()
	SetPackageRunner(probe)
	SetApplyRunner(probe)
	t.Cleanup(func() {
		SetPackageRunner(shell.DefaultKubectl)
		SetApplyRunner(shell.DefaultKubectl)
	})

	probe.blocked.Store(true) // do not block the synchronous callback
	err := WithContext("other", func(k Kube) error {
		_, err := k.ListDataVolumes()
		return err
	})
	if err != nil {
		t.Fatalf("WithContext: %v", err)
	}
	if _, err := ListDataVolumes(); err != nil {
		t.Fatalf("default ListDataVolumes: %v", err)
	}
	if got := probe.contextCalls(); got != 1 {
		t.Fatalf("context-bound calls = %d, want 1; calls: %v", got, probe.calls)
	}
}

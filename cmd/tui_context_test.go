package cmd

// The TUI outlives its operations, so a create or clone on one cluster must not
// move the session's default to that cluster (#824).

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tuna-os/corral/pkg/backend"
	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/move"
	"github.com/tuna-os/corral/pkg/types"
)

// homeAndLab is the demo TUI on a host whose default cluster is home and which
// also has a lab cluster configured.
func homeAndLab(t *testing.T) tuiModel {
	t.Helper()
	m := demoModel(t)
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "corral"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := "kubevirt:\n  context: home\ncontexts:\n  - name: lab\n    backend: kubevirt\n    context: lab-ctx\n"
	if err := os.WriteFile(filepath.Join(dir, "corral", "config.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CORRAL_KUBE_CONTEXT", "home") // what root's PersistentPreRunE exports
	requireHomeDefault(t)
	return m
}

func requireHomeDefault(t *testing.T) {
	t.Helper()
	if got := os.Getenv("CORRAL_KUBE_CONTEXT"); got != "home" {
		t.Errorf("CORRAL_KUBE_CONTEXT = %q, want the session default home", got)
	}
	for _, c := range config.Contexts() {
		if c.Name == "kubevirt" && c.Context == "home" {
			return
		}
	}
	t.Errorf("config.Contexts() = %+v, want the kubevirt/home row", config.Contexts())
}

// labCreateForm fills the create form for a containerDisk VM on lab.
func labCreateForm(t *testing.T, name string) createModel {
	t.Helper()
	keepCreateVars(t)
	form := newCreateModel()
	for i, target := range form.targets {
		if target.Name == "lab" {
			form.targetIdx = i
		}
	}
	for i, kind := range form.sourceTypes() {
		if kind == "containerDisk" {
			form.stIdx = i
		}
	}
	if form.targets[form.targetIdx].Name != "lab" || form.sourceType() != "containerDisk" {
		t.Fatalf("form = %+v from %s, want a containerDisk on lab", form.targets[form.targetIdx], form.sourceType())
	}
	form.name.SetValue(name)
	form.source.SetValue("quay.io/containerdisks/fedora:latest")
	return form
}

func TestTUIContext_CreateKeepsTheSessionDefault(t *testing.T) {
	m := homeAndLab(t)
	m.create = labCreateForm(t, "lab-vm")

	msg := m.createCmd()().(createDoneMsg)
	if msg.err != nil {
		t.Fatal(msg.err)
	}
	requireHomeDefault(t)

	// The reload that came with the result has to have seen home as well.
	for _, item := range msg.fleet.items {
		if vi, ok := item.(vmItem); ok && vi.vm.Backend == "kubevirt" && vi.vm.Context == "home" {
			return
		}
	}
	t.Error("the fleet reloaded after the create has no VM from home")
}

func TestTUIContext_FailedCreateKeepsTheSessionDefault(t *testing.T) {
	m := homeAndLab(t)
	m.create = labCreateForm(t, "lab-vm")
	for i, kind := range m.create.sourceTypes() {
		if kind == "catalog" {
			m.create.stIdx = i
		}
	}
	m.create.catImages = append(m.create.catImages[:0:0], m.create.catImages...)
	m.create.catImages[m.create.catIdx].Name = "no-such-image" // refused after the context is activated

	if msg := m.createCmd()().(createDoneMsg); msg.err == nil {
		t.Fatal("the create should have failed")
	}
	requireHomeDefault(t)
}

func TestTUIContext_MoveKeepsTheSessionDefault(t *testing.T) {
	m := homeAndLab(t)
	saved := executeMove
	t.Cleanup(func() { executeMove = saved })
	executeMove = func(move.Plan) (move.Result, error) {
		backend.ActivateContext(types.InstanceRef{Backend: "kubevirt", Context: "lab-ctx"})
		return move.Result{}, nil
	}

	msg := m.moveCmd()().(moveDoneMsg)
	if msg.err != nil {
		t.Fatal(msg.err)
	}
	requireHomeDefault(t)
}

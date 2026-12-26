package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/sunshine"
	"github.com/tuna-os/corral/pkg/types"
)

// gameStreamHost is a computer with the sunshine plugin installed, a Corral
// context "prod" for the cluster admin@prod, and "lab" as the selected cluster.
// It returns the file the fake plugin records its arguments in.
func gameStreamHost(t *testing.T) (record string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	dir := t.TempDir()
	record = filepath.Join(dir, "record")
	for name, script := range map[string]string{
		"corral-sunshine": "printf '%s\\n' \"$@\" >" + record + "\n",
		"kubectl":         "echo current\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("CORRAL_PLUGIN_DIR", dir)
	t.Setenv("CORRAL_KUBE_CONTEXT", "lab")
	t.Setenv("CORRAL_DEFAULT_BACKEND", "")
	t.Setenv("KUBECONFIG", "")
	if err := config.AddContext(config.ContextConfig{Name: "prod", Backend: "kubevirt", Context: "admin@prod"}); err != nil {
		t.Fatal(err)
	}
	return record
}

func saveGameSettings(t *testing.T, kubeContext string, s sunshine.Settings) {
	t.Helper()
	path, err := sunshine.SettingsPath(kubeContext, "vms", "games")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

var gameSettings = sunshine.Settings{User: "corral", Password: "s3cret-password", Fingerprint: "AB:CD"}

func gameVM(kubeContext string) types.VM {
	vm := kubeVM("games")
	vm.Namespace, vm.Context, vm.IP = "vms", kubeContext, "10.0.0.5"
	return vm
}

func offersGameStream(vm types.VM) bool {
	return actionIDs(testModel(vm))["gamestream"]
}

func TestTUIGameStream_ShownOnlyWhenItCanStart(t *testing.T) {
	gameStreamHost(t)
	vm := gameVM("admin@prod")
	if offersGameStream(vm) {
		t.Error("offered before setup saved anything")
	}
	saveGameSettings(t, "admin@prod", sunshine.Settings{User: "corral", Password: "p"})
	if offersGameStream(vm) {
		t.Error("offered with an unfinished setup")
	}
	saveGameSettings(t, "admin@prod", gameSettings)
	if !offersGameStream(vm) {
		t.Fatal("not offered for a VM that is set up")
	}

	for name, change := range map[string]func(*types.VM){
		"peer":            func(v *types.VM) { v.Peer = "other" },
		"stopped":         func(v *types.VM) { v.Running, v.Status = false, "Stopped" },
		"paused":          func(v *types.VM) { v.Status = "Paused" },
		"no IP":           func(v *types.VM) { v.IP = "" },
		"not KubeVirt":    func(v *types.VM) { v.Backend = "libvirt" },
		"other VM":        func(v *types.VM) { v.Name = "work" },
		"other namespace": func(v *types.VM) { v.Namespace = "other" },
		"other cluster":   func(v *types.VM) { v.Context = "lab" },
	} {
		other := vm
		change(&other)
		if offersGameStream(other) {
			t.Errorf("%s: offered", name)
		}
	}

	// Saved settings, but no Corral context names their cluster.
	saveGameSettings(t, "gone", gameSettings)
	if offersGameStream(gameVM("gone")) {
		t.Error("offered for a cluster with no Corral context")
	}

	t.Setenv("CORRAL_PLUGIN_DIR", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	if offersGameStream(vm) {
		t.Error("offered without the plugin")
	}
}

func TestTUIGameStream_RunsThePlugin(t *testing.T) {
	for _, c := range []struct {
		name, vmContext, env, saved string
		extra                       []string
	}{
		{"named context", "admin@prod", "lab", "admin@prod", []string{"--context", "prod"}},
		{"selected context", "lab", "lab", "lab", []string{"--context", "kubevirt"}},
		// The plugin's default is then the cluster the VM was listed from.
		{"empty context", "", "lab", "lab", nil},
		{"kubectl's current context", "", "", "current", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			record := gameStreamHost(t)
			t.Setenv("CORRAL_KUBE_CONTEXT", c.env)
			saveGameSettings(t, c.saved, gameSettings)
			postQuitAction = nil
			t.Cleanup(func() { postQuitAction = nil })

			m := testModel(gameVM(c.vmContext))
			m.mode = ModeActions
			m = press(chooseAction(t, m, "gamestream"), "enter")
			if !m.quitting || postQuitAction == nil {
				t.Fatal("the action should quit and run afterwards")
			}
			postQuitAction()

			got, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			want := append([]string{"stream", "10.0.0.5", "--vm", "games", "--namespace", "vms"}, c.extra...)
			if args := strings.Split(strings.TrimSuffix(string(got), "\n"), "\n"); !slices.Equal(args, want) {
				t.Errorf("arguments = %q, want %q", args, want)
			}
		})
	}
}

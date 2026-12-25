package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/config"
	"github.com/tuna-os/corral/pkg/fleet"
	"github.com/tuna-os/corral/pkg/incus"
	"github.com/tuna-os/corral/pkg/kubevirt"
	"github.com/tuna-os/corral/pkg/qemu"
	"github.com/tuna-os/corral/pkg/shell"
)

const refused = "Unable to connect to the server: connection refused"

// A cluster that cannot be listed is not an empty cluster: every command that
// finds no VM has to say why.
func TestAFailedListingIsNotAnEmptyOne(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	kubeconfig := filepath.Join(home, "kubeconfig")
	if err := os.WriteFile(kubeconfig, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kubeconfig)
	// Demo-mode tests (demo.Enable) leave their fake fleet behind, which this
	// test would list. See remoteVMScratch.
	t.Setenv("CORRAL_INCUS_REMOTE", "")
	t.Setenv("CORRAL_LIBVIRT_URI", "")
	t.Setenv("CORRAL_KUBE_CONTEXT", "")
	qemu.SetStateDirs(t.TempDir(), t.TempDir())
	t.Cleanup(func() { qemu.SetStateDirs("", "") })
	config.SetForceKubevirtContext(false)
	fake := shell.NewFake()
	fake.AddPrefixResponse("kubectl get vms", "E1225 memcache.go: noise\n"+refused+"\n", errors.New("exit status 1"))
	kubevirt.SetDefaultRunner(fake)
	t.Cleanup(func() { kubevirt.SetDefaultRunner(nil) })

	t.Run("a named VM", func(t *testing.T) {
		_, err := resolveVM("desk")
		var notFound fleet.NotFoundError
		if !errors.As(err, &notFound) || !strings.Contains(err.Error(), refused) {
			t.Fatalf("resolveVM: %v", err)
		}
	})
	t.Run("no name", func(t *testing.T) {
		if _, err := requireOrPrompt(nil, "start"); err == nil || !strings.Contains(err.Error(), refused) {
			t.Fatalf("requireOrPrompt: %v", err)
		}
	})
	// Another context has VMs, so the prompt has names to show.
	t.Run("no name, one context fails", func(t *testing.T) {
		up := shell.NewFake()
		up.AddPrefixResponse("kubectl get vms", `{"items":[{"metadata":{"name":"web","namespace":"vms"}}]}`, nil)
		kubevirt.SetDefaultRunner(up)
		t.Cleanup(func() { kubevirt.SetDefaultRunner(fake) })
		down := shell.NewFake()
		down.AddPrefixResponse("incus", "", errors.New(refused))
		incus.SetRunner(down)
		t.Cleanup(func() { incus.SetRunner(shell.Real{}) })
		if err := config.AddContext(config.ContextConfig{Name: "down", Backend: "incus", Context: "down"}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = config.RemoveContext("down") })
		var err error
		out := captureStderr(t, func() { _, err = requireOrPrompt(nil, "start") })
		if err == nil || !strings.Contains(out, "web") || !strings.Contains(out, "context down unavailable") || !strings.Contains(out, refused) {
			t.Fatalf("requireOrPrompt: %v\n%s", err, out)
		}
	})
	for name, prefix := range map[string]string{"list": "", "filtered list": "web-"} {
		t.Run(name, func(t *testing.T) {
			listPrefix = prefix
			t.Cleanup(func() { listPrefix = "" })
			out := captureStdout(t, func() {
				if err := runList(); err != nil {
					t.Fatal(err)
				}
			})
			if !strings.Contains(out, refused) {
				t.Fatalf("corral list says:\n%s", out)
			}
		})
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	file, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = file
	defer func() { os.Stderr = old; _ = file.Close() }()
	fn()
	out, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

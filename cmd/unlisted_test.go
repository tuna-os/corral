package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/fleet"
	"github.com/tuna-os/corral/pkg/kubevirt"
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

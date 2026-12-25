package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/vdi"
)

func TestPoolUpdateCmd_FailedBuildChangesNothing(t *testing.T) {
	fake := shell.NewFake()
	list := []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", "corral.dev/vdi-pool=devpool"}
	fake.AddResponseKV("kubectl", list, `{"items":[{"metadata":{"name":"devpool-1","labels":{"corral.dev/vdi-mode":"ephemeral"},"annotations":{"corral.dev/vdi-golden":"devpool-golden"}}}]}`, nil)
	// devpool-golden-2 is left from an earlier try, so the next one is -3.
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-golden-2", "-n", "corral-vms", "-o", "name"}, "vm/devpool-golden-2", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-golden-3", "-n", "corral-vms", "-o", "name"}, "", errors.New("not found"))
	fake.AddPrefixResponse("kubectl get lease", `{"items":[]}`, nil)
	vdi.SetRunner(fake)
	t.Cleanup(func() { vdi.SetRunner(shell.Real{}) })
	oldRun, oldNamespace := corralRun, namespace
	t.Cleanup(func() { corralRun, namespace = oldRun, oldNamespace })
	namespace = "corral-vms"
	var built []string
	corralRun = func(args ...string) error { built = args; return errors.New("build broke") }

	root := rootCmd()
	root.PersistentPreRunE = nil
	root.SetArgs([]string{"pool", "update", "devpool", "--image", "bluefin"})
	if err := root.Execute(); err == nil {
		t.Fatal("want the build error")
	}
	if !slices.Contains(built, "devpool-golden-3") {
		t.Fatalf("built %v, want devpool-golden-3", built)
	}
	for _, c := range fake.Calls() {
		if c.Args[0] != "get" {
			t.Fatalf("a failed build changed the cluster: %v", c.Args)
		}
	}
}

func TestPoolUpdateCmd_PersistentPoolIsNotBuilt(t *testing.T) {
	fake := shell.NewFake()
	list := []string{"get", "vm", "-n", "corral-vms", "-o", "json", "-l", "corral.dev/vdi-pool=devpool"}
	fake.AddResponseKV("kubectl", list, `{"items":[{"metadata":{"name":"devpool-1"}}]}`, nil)
	fake.AddPrefixResponse("kubectl get lease", `{"items":[]}`, nil)
	vdi.SetRunner(fake)
	t.Cleanup(func() { vdi.SetRunner(shell.Real{}) })
	oldRun, oldNamespace := corralRun, namespace
	t.Cleanup(func() { corralRun, namespace = oldRun, oldNamespace })
	namespace = "corral-vms"
	corralRun = func(args ...string) error { t.Errorf("built %v", args); return nil }

	root := rootCmd()
	root.PersistentPreRunE = nil
	root.SetArgs([]string{"pool", "update", "devpool", "--image", "bluefin"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "persistent") {
		t.Fatalf("err = %v, want a refusal of the persistent pool", err)
	}
}

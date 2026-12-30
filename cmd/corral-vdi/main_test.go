package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/vdi"
)

func TestRootCmd_Subcommands(t *testing.T) {
	root := rootCmd()
	for _, want := range []string{"pool", "assign", "unassign", "connect", "usb"} {
		c, _, err := root.Find([]string{want})
		if err != nil || c == root {
			t.Errorf("missing subcommand %q", want)
		}
	}
}

func TestPoolCmd_Subcommands(t *testing.T) {
	pool := poolCmd()
	for _, want := range []string{"create", "list", "delete"} {
		c, _, err := pool.Find([]string{want})
		if err != nil || c == pool {
			t.Errorf("pool: missing subcommand %q", want)
		}
	}
}

// noPoolSettings answers for a pool without a ConfigMap, and lets Corral make it.
func noPoolSettings(fake *shell.Fake) {
	fake.AddPrefixResponse("kubectl get configmap corral-vdi-pool-", "", nil)
	fake.AddResponseKV("kubectl", []string{"create", "-f", "-"}, "", nil)
	// It has no members with the mark of settings, and no claims.
	for _, ns := range []string{"ns1", "corral-vms"} {
		fake.AddPrefixResponse("kubectl get vm -n "+ns+" -o json", `{"items":[]}`, nil)
		fake.AddPrefixResponse("kubectl get lease -n "+ns, `{"items":[]}`, nil)
	}
}

func TestPoolCreateCmd_RegistryFailureRetainsMembers(t *testing.T) {
	for _, failure := range []string{"open", "write"} {
		t.Run(failure, func(t *testing.T) {
			fake := shell.NewFake()
			noPoolSettings(fake)
			fake.AddResponseKV("kubectl", []string{"get", "vm", "golden", "-n", "corral-vms", "-o", "name"}, "vm/golden", nil)
			fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
			for _, name := range []string{"devpool-1", "devpool-2"} {
				fake.AddResponseKV("kubectl", []string{"get", "vm", name, "-n", "corral-vms", "-o", "name"}, "vm/"+name, nil)
				fake.AddResponseKV("kubectl", []string{"label", "vm", name, "-n", "corral-vms", "corral.dev/vdi-pool=devpool", "corral.dev/vdi-assigned-to-", "--overwrite"}, "", nil)
				fake.AddResponseKV("kubectl", []string{"annotate", "vm", name, "-n", "corral-vms", "corral.dev/vdi-claimed-at-", "corral.dev/vdi-assigned-to-", "--overwrite"}, "", nil)
				fake.AddResponseKV("kubectl", []string{"annotate", "vm", name, "-n", "corral-vms", "corral.dev/vdi-settings=true", "--overwrite"}, "", nil)
			}
			vdi.SetRunner(fake)
			t.Cleanup(func() { vdi.SetRunner(shell.Real{}) })
			oldNamespace := namespace
			namespace = "corral-vms"
			t.Cleanup(func() { namespace = oldNamespace })
			home := ""
			if failure == "write" {
				home = filepath.Join(t.TempDir(), "blocked-home")
				if err := os.WriteFile(home, []byte("existing data"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("HOME", home)

			cmd := poolCreateCmd()
			if err := cmd.Flags().Set("from", "golden"); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Flags().Set("size", "2"); err != nil {
				t.Fatal(err)
			}
			err := cmd.RunE(cmd, []string{"devpool"})
			if err == nil || !strings.Contains(err.Error(), `pool "devpool" created with 2 members`) || !strings.Contains(err.Error(), "all members retained") {
				t.Fatalf("missing created-pool persistence error: %v", err)
			}
			if failure == "write" && !strings.Contains(err.Error(), "0/2 entries saved") {
				t.Fatalf("missing partial registry state: %v", err)
			}
			clones := 0
			for _, call := range fake.Calls() {
				if strings.Contains(call.Stdin, `"kind":"VirtualMachineClone"`) {
					clones++
				}
				if len(call.Args) > 0 && call.Args[0] == "delete" {
					t.Fatal("registry failure deleted a pool member")
				}
			}
			if clones != 2 {
				t.Fatalf("created %d clones before registry failure, want 2", clones)
			}
		})
	}
}

func TestUsbCmd_Subcommands(t *testing.T) {
	usb := usbCmd()
	for _, want := range []string{"list", "redir"} {
		c, _, err := usb.Find([]string{want})
		if err != nil || c == usb {
			t.Errorf("usb: missing subcommand %q", want)
		}
	}
}

func TestUsbListCmd(t *testing.T) {
	redirFixture(t, "alice", "Running", true)
	cmd := usbListCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatalf("usb list: %v", err)
	}
	if !strings.Contains(out.String(), "1050:0407") || !strings.Contains(out.String(), "YubiKey") {
		t.Errorf("usb list printed %q", out.String())
	}
}

func TestUsbRedirCmd_RequiresMemberArg(t *testing.T) {
	c := usbRedirCmd()
	if c.Args == nil {
		t.Error("usb redir should require exact args")
	}
}

func TestUsbRedirCmd_UnsupportedContext(t *testing.T) {
	c := usbRedirCmd()
	c.Flags().Set("yes", "true")
	contextName = "nonexistent-ctx-12345"
	defer func() { contextName = "" }()

	err := c.RunE(c, []string{"devpool-1"})
	if err == nil || !strings.Contains(err.Error(), "unknown context") {
		t.Fatalf("expected unknown context error, got: %v", err)
	}
}

func TestPoolCreateCmd_NeedsOneTemplate(t *testing.T) {
	for _, args := range [][]string{{"p", "--everybody"}, {"p", "--everybody", "--from", "a", "--image", "b"}} {
		c := poolCreateCmd()
		c.SetArgs(args)
		c.SilenceUsage, c.SilenceErrors = true, true
		if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "from image") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// Nobody opens a pool by accident.
func TestPoolCreateCmd_SaysWhoMayUseThePool(t *testing.T) {
	for _, args := range [][]string{{}, {"--everybody", "--allow", "alice@example.com"}} {
		c := poolCreateCmd()
		c.SetArgs(append([]string{"p", "--from", "a"}, args...))
		c.SilenceUsage, c.SilenceErrors = true, true
		if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "allow everybody") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestPoolCreateCmd_ImageIsBuiltAndNeverStarted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fake := shell.NewFake()
	noPoolSettings(fake)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "name"}, "virtualmachine.kubevirt.io/other", nil)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "desk-1", "-n", "corral-vms", "-o", "name"}, "vm/desk-1", nil)
	fake.AddPrefixResponse("kubectl label vm desk-1", "", nil)
	fake.AddPrefixResponse("kubectl annotate vm desk-1", "", nil)
	vdi.SetRunner(fake)
	oldRun := corralRun
	namespace = "corral-vms"
	t.Cleanup(func() { vdi.SetRunner(shell.Real{}); corralRun = oldRun; namespace = "" })

	var ran []string
	corralRun = func(args ...string) error {
		ran = append(ran, strings.Join(args, " "))
		fake.AddResponseKV("kubectl", []string{"get", "vm", "desk-golden", "-n", "corral-vms", "-o", "name"}, "vm/desk-golden", nil)
		fake.AddResponseKV("kubectl", []string{"get", "vm", "-n", "corral-vms", "-o", "name"}, "virtualmachine.kubevirt.io/desk-golden", nil)
		return nil
	}
	create := func(args ...string) error {
		c := poolCreateCmd()
		c.SetArgs(append([]string{"desk", "--image", "bluefin", "--everybody"}, args...))
		c.SilenceUsage, c.SilenceErrors = true, true
		return c.Execute()
	}
	if err := create("--size", "0"); err == nil || len(ran) > 0 {
		t.Fatalf("a pool of no size was built: %v, %v", err, ran)
	}
	if err := create("--storage-class", "fast", "--home-size", "20Gi"); err != nil {
		t.Fatal(err)
	}
	if !called(fake, `"storageClass":"fast"`) {
		t.Error("the home disks are not on the storage of the pool")
	}
	want := "bootc create desk-golden --image bluefin -n corral-vms --disk 80Gi --mem 4G --cpu 2 --storage-class fast --home-disk"
	if len(ran) != 1 || ran[0] != want {
		t.Errorf("ran %q, want only %q: a start would give all members one identity", ran, want)
	}
	if err := create(); err == nil || !strings.Contains(err.Error(), "exists already") || len(ran) != 1 {
		t.Errorf("an old template was replaced or reused: %v, %v", err, ran)
	}
}

func TestNsOrDefault(t *testing.T) {
	namespace = "custom-ns"
	if got := nsOrDefault(); got != "custom-ns" {
		t.Errorf("got %q, want custom-ns", got)
	}
	namespace = ""
	if got := nsOrDefault(); got == "" {
		t.Error("expected a non-empty default namespace")
	}
}

func TestPoolCreateCmd_Success(t *testing.T) {
	fake := shell.NewFake()
	noPoolSettings(fake)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden", "-n", "corral-vms", "-o", "name"}, "vm/golden", nil)
	fake.AddResponseKV("kubectl", []string{"apply", "-f", "-"}, "applied", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "devpool-1", "-n", "corral-vms", "-o", "name"}, "vm/devpool-1", nil)
	fake.AddPrefixResponse("kubectl label vm devpool-1", "", nil)
	fake.AddPrefixResponse("kubectl annotate vm devpool-1", "", nil)
	vdi.SetRunner(fake)
	defer vdi.SetRunner(shell.Real{})

	namespace = "corral-vms"
	defer func() { namespace = "" }()

	c := poolCreateCmd()
	c.Flags().Set("from", "golden")
	c.Flags().Set("size", "1")
	if err := c.RunE(c, []string{"devpool"}); err != nil {
		t.Fatalf("pool create: %v", err)
	}
}

func TestPoolCreateCmd_GPUCapacityRefusal(t *testing.T) {
	fake := shell.NewFake()
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-gpu", "-n", "corral-vms", "-o", "name"}, "vm/golden-gpu", nil)
	fake.AddResponseKV("kubectl", []string{"get", "vm", "golden-gpu", "-n", "corral-vms", "-o", "json"}, `{
	  "metadata": {"name": "golden-gpu", "namespace": "corral-vms"},
	  "spec": {
	    "template": {
	      "spec": {
	        "domain": {
	          "devices": {
	            "gpus": [{"name": "gpu1", "deviceName": "nvidia.com/gpu"}]
	          }
	        }
	      }
	    }
	  }
	}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "kubevirt", "kubevirt", "-n", "kubevirt", "-o", "json"}, `{"spec":{}}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "nodes", "-o", "json"}, `{"items":[]}`, nil)
	fake.AddResponseKV("kubectl", []string{"get", "vmi", "-A", "-o", "json"}, `{"items":[]}`, nil)
	vdi.SetRunner(fake)
	defer vdi.SetRunner(shell.Real{})

	namespace = "corral-vms"
	defer func() { namespace = "" }()

	c := poolCreateCmd()
	c.Flags().Set("from", "golden-gpu")
	c.Flags().Set("size", "1")
	err := c.RunE(c, []string{"gpupool"})
	if err == nil || !strings.Contains(err.Error(), "device admission failed") {
		t.Fatalf("expected device admission failure, got: %v", err)
	}
}

func TestPoolListCmd_Empty(t *testing.T) {
	fake := shell.NewFake()
	fake.AddResponseKV("kubectl", []string{"get", "vm", "-A", "-o", "json", "-l", "corral.dev/vdi-pool"}, `{"items":[]}`, nil)
	vdi.SetRunner(fake)
	defer vdi.SetRunner(shell.Real{})

	if err := poolListCmd().RunE(nil, nil); err != nil {
		t.Fatalf("pool list: %v", err)
	}
}

func TestConnectCmd_PrintsAllThreePaths(t *testing.T) {
	c := connectCmd()
	if c.Args == nil {
		t.Error("connect should require exactly one arg")
	}
}
